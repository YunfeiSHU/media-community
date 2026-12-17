/**
 * Browser-side helper for the local MP4 manifest served by Vite middleware
 * (`/media-local/manifest.json`). Responses are cached for the session.
 */

import { hashString } from './format.ts';

export const LOCAL_MEDIA_MANIFEST_URL = '/media-local/manifest.json';
export const LOCAL_MEDIA_SERIES_ID = 'vod_demo_makeine';

export interface LocalMediaFile {
  name: string;
  episode: number;
  sizeBytes: number;
  url: string;
}

export interface LocalMediaManifest {
  available: boolean;
  count: number;
  files: LocalMediaFile[];
}

function emptyManifest(): LocalMediaManifest {
  return { available: false, count: 0, files: [] };
}

let cachedManifest: LocalMediaManifest | null = null;
let cachedManifestPromise: Promise<LocalMediaManifest> | null = null;

export function clearLocalMediaCache(): void {
  cachedManifest = null;
  cachedManifestPromise = null;
}

export function normalizeLocalMediaManifest(raw: unknown): LocalMediaManifest {
  if (!raw || typeof raw !== 'object') {
    return emptyManifest();
  }
  const record = raw as Record<string, unknown>;
  if (record.available !== true) {
    return emptyManifest();
  }
  const rawFiles = Array.isArray(record.files) ? record.files : [];
  const seen = new Set<string>();
  const files: LocalMediaFile[] = [];
  for (const item of rawFiles) {
    if (!item || typeof item !== 'object') {
      continue;
    }
    const file = item as Record<string, unknown>;
    const name = typeof file.name === 'string' ? file.name.trim() : '';
    if (name === '' || seen.has(name)) {
      continue;
    }
    const fallbackUrl = `/media-local/${encodeURIComponent(name)}`;
    const url =
      typeof file.url === 'string' && file.url.trim() !== '' ? file.url.trim() : fallbackUrl;
    seen.add(name);
    const episodeRaw =
      typeof file.episode === 'number' && Number.isFinite(file.episode)
        ? file.episode
        : Number.parseInt(name, 10);
    const episode = Number.isFinite(episodeRaw) ? Math.max(0, Math.floor(episodeRaw)) : 0;
    const sizeBytes =
      typeof file.sizeBytes === 'number' && Number.isFinite(file.sizeBytes)
        ? Math.max(0, file.sizeBytes)
        : 0;
    files.push({ name, episode, sizeBytes, url });
  }
  return { available: true, count: files.length, files };
}

export interface FetchLocalMediaManifestOptions {
  force?: boolean;
  fetchImpl?: typeof fetch;
}

export function fetchLocalMediaManifest(
  options: FetchLocalMediaManifestOptions = {},
): Promise<LocalMediaManifest> {
  const fetchImpl =
    options.fetchImpl ?? (typeof globalThis.fetch === 'function' ? globalThis.fetch : undefined);
  if (!fetchImpl) {
    return Promise.resolve(emptyManifest());
  }
  if (options.force) {
    clearLocalMediaCache();
  }
  if (cachedManifest) {
    return Promise.resolve(cachedManifest);
  }
  if (cachedManifestPromise) {
    return cachedManifestPromise;
  }
  let request: Promise<LocalMediaManifest>;
  request = (async (): Promise<LocalMediaManifest> => {
    try {
      const response = await fetchImpl(LOCAL_MEDIA_MANIFEST_URL, {
        cache: 'no-store',
        headers: { Accept: 'application/json' },
      });
      if (!response.ok) {
        return emptyManifest();
      }
      const data: unknown = await response.json();
      const manifest = normalizeLocalMediaManifest(data);
      cachedManifest = manifest;
      return manifest;
    } catch {
      return emptyManifest();
    }
  })().finally(() => {
    if (cachedManifestPromise === request) {
      cachedManifestPromise = null;
    }
  });
  cachedManifestPromise = request;
  return request;
}

/**
 * Picks the local MP4 file for a VOD episode:
 * - `vod_demo_makeine`: exact `1.mp4`..`12.mp4` match for episodes 1..12;
 * - other sources: `(episode - 1) % files.length` for demo playback.
 */
export function resolveLocalMediaEpisodeFile(
  manifest: LocalMediaManifest | null | undefined,
  sourceId: string,
  episode: number,
): LocalMediaFile | null {
  if (!manifest || !manifest.available || manifest.files.length === 0) {
    return null;
  }
  const files = manifest.files;
  const safeEpisode =
    typeof episode === 'number' && Number.isFinite(episode) && episode >= 1
      ? Math.floor(episode)
      : 1;
  if (sourceId === LOCAL_MEDIA_SERIES_ID) {
    const expectedName = `${safeEpisode}.mp4`;
    return files.find((file) => file.name.toLowerCase() === expectedName) ?? null;
  }
  const index = (safeEpisode - 1) % files.length;
  return files[index] ?? null;
}

/** Deterministically maps a live room id to one of the local MP4 files. */
export function pickLocalMediaFileForRoom(
  manifest: LocalMediaManifest | null | undefined,
  roomId: string,
): LocalMediaFile | null {
  if (!manifest || !manifest.available || manifest.files.length === 0) {
    return null;
  }
  const files = manifest.files;
  const index = hashString(roomId || 'room') % files.length;
  return files[index] ?? null;
}
