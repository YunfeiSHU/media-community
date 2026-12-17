/**
 * Local MP4 streaming middleware for Vite dev/preview servers.
 *
 * - Serves `/media-local/manifest.json` (natural-sorted `.mp4` listing).
 * - Serves `/media-local/<filename>` with HTTP 206 Range streaming via
 *   `fs.createReadStream(filePath, { start, end })` — never buffers whole files.
 * - The directory defaults to `VITE_LOCAL_MEDIA_DIR || 'D:\\MakeHeroine_MP4'`.
 * - Missing directories degrade safely to `available: false` / HTTP 404.
 */

import { createReadStream } from 'node:fs';
import { readdir, stat } from 'node:fs/promises';
import path from 'node:path';
import type { IncomingMessage, ServerResponse } from 'node:http';

export const DEFAULT_LOCAL_MEDIA_DIR = 'D:\\MakeHeroine_MP4';
export const LOCAL_MEDIA_ROUTE_PREFIX = '/media-local/';
export const LOCAL_MEDIA_MANIFEST_PATH = '/media-local/manifest.json';

export interface LocalMediaFileEntry {
  name: string;
  episode: number;
  sizeBytes: number;
  url: string;
}

export interface LocalMediaManifestResponse {
  available: boolean;
  count: number;
  files: LocalMediaFileEntry[];
}

export type RangeParseResult =
  | { kind: 'full' }
  | { kind: 'range'; start: number; end: number }
  | { kind: 'invalid' };

export type MediaPathResolution =
  | { ok: true; fileName: string; filePath: string }
  | { ok: false; status: 400 | 404; reason: string };

export interface LocalMediaMiddlewareOptions {
  /** Override directory resolution (mainly for tests). */
  mediaDir?: string | (() => string);
  /** Environment source, defaults to `process.env`. */
  env?: NodeJS.ProcessEnv;
}

export type ConnectNext = (error?: unknown) => void;
export type LocalMediaMiddleware = (
  req: IncomingMessage,
  res: ServerResponse,
  next: ConnectNext,
) => void;

const SINGLE_MP4_FILENAME = /^[^/\\\0]+\.mp4$/i;

export function getLocalMediaDir(env: NodeJS.ProcessEnv = process.env): string {
  const configured = env.VITE_LOCAL_MEDIA_DIR;
  if (typeof configured === 'string' && configured.trim() !== '') {
    return configured.trim();
  }
  return DEFAULT_LOCAL_MEDIA_DIR;
}

export function resolveLocalMediaDir(options: LocalMediaMiddlewareOptions = {}): string {
  if (typeof options.mediaDir === 'function') {
    return options.mediaDir();
  }
  if (typeof options.mediaDir === 'string' && options.mediaDir.trim() !== '') {
    return options.mediaDir;
  }
  return getLocalMediaDir(options.env ?? process.env);
}

function isDigit(char: string): boolean {
  return char >= '0' && char <= '9';
}

/** Natural filename comparison (`2.mp4` sorts before `10.mp4`). */
export function naturalCompareFileNames(left: string, right: string): number {
  const a = left.toLowerCase();
  const b = right.toLowerCase();
  let i = 0;
  let j = 0;
  while (i < a.length && j < b.length) {
    const charA = a[i] ?? '';
    const charB = b[j] ?? '';
    if (isDigit(charA) && isDigit(charB)) {
      let nextI = i;
      while (nextI < a.length && isDigit(a[nextI] ?? '')) {
        nextI += 1;
      }
      let nextJ = j;
      while (nextJ < b.length && isDigit(b[nextJ] ?? '')) {
        nextJ += 1;
      }
      const numA = Number(a.slice(i, nextI));
      const numB = Number(b.slice(j, nextJ));
      if (numA !== numB) {
        return numA - numB;
      }
      const lengthA = nextI - i;
      const lengthB = nextJ - j;
      if (lengthA !== lengthB) {
        return lengthA - lengthB;
      }
      i = nextI;
      j = nextJ;
      continue;
    }
    if (charA !== charB) {
      return charA < charB ? -1 : 1;
    }
    i += 1;
    j += 1;
  }
  if (a.length !== b.length) {
    return a.length - b.length;
  }
  if (left === right) {
    return 0;
  }
  return left < right ? -1 : 1;
}

export function sortLocalMediaFileNames(names: readonly string[]): string[] {
  return [...names].sort(naturalCompareFileNames);
}

/** Extracts the numeric episode prefix, e.g. `12.mp4` -> 12, `trailer.mp4` -> 0. */
export function parseEpisodeFromFileName(name: string): number {
  const match = /^(\d+)/.exec(name);
  if (!match?.[1]) {
    return 0;
  }
  const value = Number.parseInt(match[1], 10);
  return Number.isSafeInteger(value) ? value : 0;
}

/**
 * Parses a single-range `Range: bytes=...` header.
 * Returns `{ kind: 'full' }` when no range header is present.
 */
export function parseRangeHeader(
  rangeHeader: string | undefined | null,
  fileSize: number,
): RangeParseResult {
  const header = typeof rangeHeader === 'string' ? rangeHeader.trim() : '';
  if (header === '') {
    return { kind: 'full' };
  }
  if (typeof rangeHeader !== 'string') {
    return { kind: 'invalid' };
  }
  if (!Number.isFinite(fileSize) || fileSize <= 0) {
    return { kind: 'invalid' };
  }
  const size = Math.floor(fileSize);
  const match = /^bytes=(\d*)-(\d*)$/i.exec(header);
  if (!match) {
    return { kind: 'invalid' };
  }
  const startRaw = match[1] ?? '';
  const endRaw = match[2] ?? '';
  if (startRaw === '' && endRaw === '') {
    return { kind: 'invalid' };
  }

  if (startRaw === '') {
    // Suffix range: `bytes=-N` -> last N bytes.
    const suffix = Number(endRaw);
    if (!Number.isSafeInteger(suffix) || suffix <= 0) {
      return { kind: 'invalid' };
    }
    const start = Math.max(0, size - suffix);
    return { kind: 'range', start, end: size - 1 };
  }

  const start = Number(startRaw);
  if (!Number.isSafeInteger(start) || start < 0 || start >= size) {
    return { kind: 'invalid' };
  }
  if (endRaw === '') {
    return { kind: 'range', start, end: size - 1 };
  }
  const end = Number(endRaw);
  if (!Number.isSafeInteger(end) || end < start) {
    return { kind: 'invalid' };
  }
  return { kind: 'range', start, end: Math.min(size - 1, end) };
}

/**
 * Validates a single-segment `.mp4` filename and resolves it inside `mediaDir`.
 * Rejects path traversal (`..`, `/`, `\`, encoded separators after decoding, etc.).
 */
export function resolveMediaFilePath(mediaDir: string, requestedName: string): MediaPathResolution {
  if (typeof requestedName !== 'string' || requestedName === '') {
    return { ok: false, status: 400, reason: 'Invalid media filename' };
  }
  if (
    requestedName.includes('/') ||
    requestedName.includes('\\') ||
    requestedName.includes('\0') ||
    requestedName.includes(':') ||
    requestedName === '.' ||
    requestedName === '..'
  ) {
    return { ok: false, status: 400, reason: 'Invalid media filename' };
  }
  const lowerName = requestedName.toLowerCase();
  if (
    lowerName.includes('%2f') ||
    lowerName.includes('%5c') ||
    lowerName.includes('%2e') ||
    lowerName.includes('%00')
  ) {
    return { ok: false, status: 400, reason: 'Encoded path traversal is not allowed' };
  }
  if (path.basename(requestedName) !== requestedName) {
    return { ok: false, status: 400, reason: 'Invalid media filename' };
  }
  if (!SINGLE_MP4_FILENAME.test(requestedName)) {
    return { ok: false, status: 400, reason: 'Only single .mp4 files are allowed' };
  }
  if (requestedName.slice(0, -4).trim() === '') {
    return { ok: false, status: 400, reason: 'Invalid media filename' };
  }
  const root = path.resolve(mediaDir);
  const filePath = path.resolve(root, requestedName);
  if (path.dirname(filePath) !== root) {
    return { ok: false, status: 400, reason: 'Path traversal is not allowed' };
  }
  return { ok: true, fileName: requestedName, filePath };
}

async function scanLocalMedia(mediaDir: string): Promise<LocalMediaFileEntry[] | null> {
  let dirStat;
  try {
    dirStat = await stat(mediaDir);
  } catch {
    return null;
  }
  if (!dirStat.isDirectory()) {
    return null;
  }
  let entries;
  try {
    entries = await readdir(mediaDir, { withFileTypes: true });
  } catch {
    return null;
  }
  const names: string[] = [];
  for (const entry of entries) {
    if (!entry.isFile()) {
      continue;
    }
    if (!/\.mp4$/i.test(entry.name)) {
      continue;
    }
    const resolved = resolveMediaFilePath(mediaDir, entry.name);
    if (!resolved.ok) {
      continue;
    }
    names.push(entry.name);
  }
  names.sort(naturalCompareFileNames);
  const files: LocalMediaFileEntry[] = [];
  for (const name of names) {
    const resolved = resolveMediaFilePath(mediaDir, name);
    if (!resolved.ok) {
      continue;
    }
    try {
      const info = await stat(resolved.filePath);
      if (!info.isFile()) {
        continue;
      }
      files.push({
        name,
        episode: parseEpisodeFromFileName(name),
        sizeBytes: info.size,
        url: `${LOCAL_MEDIA_ROUTE_PREFIX}${encodeURIComponent(name)}`,
      });
    } catch {
      // Skip files removed while scanning.
    }
  }
  return files;
}

export async function listLocalMediaFiles(mediaDir: string): Promise<LocalMediaFileEntry[]> {
  const files = await scanLocalMedia(mediaDir);
  return files ?? [];
}

export async function buildLocalMediaManifest(
  mediaDir: string,
): Promise<LocalMediaManifestResponse> {
  const files = await scanLocalMedia(mediaDir);
  if (files === null) {
    return { available: false, count: 0, files: [] };
  }
  return { available: true, count: files.length, files };
}

function writeText(
  res: ServerResponse,
  statusCode: number,
  body: string,
  extraHeaders: Record<string, string> = {},
): void {
  res.statusCode = statusCode;
  res.setHeader('Content-Type', 'text/plain; charset=utf-8');
  res.setHeader('Content-Length', String(Buffer.byteLength(body)));
  for (const [key, value] of Object.entries(extraHeaders)) {
    res.setHeader(key, value);
  }
  res.end(body);
}

/**
 * Handles a local media request. Returns `true` when the request was handled,
 * or `false` when the request path is outside `/media-local/*`.
 */
export async function handleLocalMediaRequest(
  req: IncomingMessage,
  res: ServerResponse,
  options: LocalMediaMiddlewareOptions = {},
): Promise<boolean> {
  const rawUrl = typeof req.url === 'string' ? req.url : '/';
  let url: URL;
  try {
    url = new URL(rawUrl, 'http://localhost');
  } catch {
    return false;
  }
  const pathname = url.pathname;
  if (pathname !== LOCAL_MEDIA_MANIFEST_PATH && !pathname.startsWith(LOCAL_MEDIA_ROUTE_PREFIX)) {
    return false;
  }

  const method = (req.method ?? 'GET').toUpperCase();
  if (method !== 'GET' && method !== 'HEAD') {
    writeText(res, 405, 'Method Not Allowed', { Allow: 'GET, HEAD' });
    return true;
  }

  const mediaDir = resolveLocalMediaDir(options);

  if (pathname === LOCAL_MEDIA_MANIFEST_PATH) {
    const manifest = await buildLocalMediaManifest(mediaDir);
    const body = JSON.stringify(manifest);
    res.statusCode = 200;
    res.setHeader('Content-Type', 'application/json; charset=utf-8');
    res.setHeader('Cache-Control', 'no-store');
    res.setHeader('Content-Length', String(Buffer.byteLength(body)));
    if (method === 'HEAD') {
      res.end();
    } else {
      res.end(body);
    }
    return true;
  }

  const rawSegment = pathname.slice(LOCAL_MEDIA_ROUTE_PREFIX.length);
  let decodedName: string;
  try {
    decodedName = decodeURIComponent(rawSegment);
  } catch {
    writeText(res, 400, 'Invalid media filename');
    return true;
  }
  if (rawSegment === '' || rawSegment.includes('/') || decodedName.includes('/')) {
    writeText(res, 400, 'Invalid media filename');
    return true;
  }

  const resolution = resolveMediaFilePath(mediaDir, decodedName);
  if (!resolution.ok) {
    writeText(res, resolution.status, resolution.reason);
    return true;
  }

  let fileStat;
  try {
    fileStat = await stat(resolution.filePath);
  } catch {
    writeText(res, 404, 'Media file not found');
    return true;
  }
  if (!fileStat.isFile()) {
    writeText(res, 404, 'Media file not found');
    return true;
  }

  const fileSize = fileStat.size;
  const rangeHeader = typeof req.headers.range === 'string' ? req.headers.range : undefined;
  const parsed = parseRangeHeader(rangeHeader, fileSize);
  if (parsed.kind === 'invalid') {
    res.statusCode = 416;
    res.setHeader('Accept-Ranges', 'bytes');
    res.setHeader('Content-Type', 'video/mp4');
    res.setHeader('Content-Range', `bytes */${fileSize}`);
    res.setHeader('Content-Length', '0');
    res.end();
    return true;
  }

  const isRange = parsed.kind === 'range';
  const start = parsed.kind === 'range' ? parsed.start : 0;
  const end = parsed.kind === 'range' ? parsed.end : Math.max(0, fileSize - 1);
  const contentLength = parsed.kind === 'range' ? end - start + 1 : fileSize;

  res.statusCode = isRange ? 206 : 200;
  res.setHeader('Content-Type', 'video/mp4');
  res.setHeader('Accept-Ranges', 'bytes');
  res.setHeader('Content-Length', String(contentLength));
  res.setHeader('Cache-Control', 'no-cache');
  if (isRange) {
    res.setHeader('Content-Range', `bytes ${start}-${end}/${fileSize}`);
  }

  if (method === 'HEAD' || fileSize === 0) {
    res.end();
    return true;
  }

  const stream = isRange
    ? createReadStream(resolution.filePath, { start, end })
    : createReadStream(resolution.filePath);

  let settled = false;
  const cleanup = (): void => {
    if (!stream.destroyed) {
      stream.destroy();
    }
  };
  stream.on('error', () => {
    if (settled) {
      return;
    }
    settled = true;
    if (!res.headersSent) {
      writeText(res, 500, 'Failed to read media file');
    } else {
      res.destroy();
    }
  });
  stream.on('end', () => {
    settled = true;
  });
  res.on('close', cleanup);
  stream.pipe(res);
  return true;
}

export function createLocalMediaMiddleware(
  options: LocalMediaMiddlewareOptions = {},
): LocalMediaMiddleware {
  return (req, res, next) => {
    const rawUrl = typeof req.url === 'string' ? req.url : '';
    if (rawUrl !== '/media-local' && !rawUrl.startsWith('/media-local/') && !rawUrl.startsWith('/media-local?')) {
      next();
      return;
    }
    void handleLocalMediaRequest(req, res, options)
      .then((handled) => {
        if (!handled) {
          next();
        }
      })
      .catch(() => {
        if (!res.headersSent) {
          writeText(res, 500, 'Internal Server Error');
        } else {
          res.destroy();
        }
      });
  };
}
