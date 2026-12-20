/**
 * Browser-facing URL mapping for the local media infrastructure:
 * - GSLB signed live URLs -> `/srs-live/<path>?<signature>`
 * - MinIO public VOD assets -> `/minio-vod/vod-media/...`
 *
 * Pure functions only (no DOM / React) so they can run under `node --test`.
 */

export const SRS_LIVE_PROXY_PREFIX = '/srs-live';
export const SRS_API_PROXY_PREFIX = '/srs-api';
export const MINIO_VOD_PROXY_PREFIX = '/minio-vod';
export const VOD_MEDIA_PREFIX = '/vod-media/';
export const CENTRIFUGO_WS_PROXY_PREFIX = '/centrifugo-ws';

export interface StreamLineUrlLike {
  url?: string;
  provider?: string;
  priority?: number | string;
}

export type StreamLineUrlInput = string | StreamLineUrlLike | null | undefined;

export interface LiveStreamSources {
  /** Preferred FLV URL mapped through the Vite `/srs-live` proxy. */
  flvUrl: string;
  /** Preferred HLS URL mapped through the Vite `/srs-live` proxy. */
  hlsUrl: string;
  /** All mapped FLV candidates (deduplicated, input priority order). */
  flvUrls: string[];
  /** All mapped HLS candidates (deduplicated, input priority order). */
  hlsUrls: string[];
}

export interface VodManifestLike {
  hlsManifestPath?: string;
  dashManifestPath?: string;
}

export interface ReadyVodLike {
  videoId?: string;
  status?: string | number;
  hlsManifestPath?: string;
  coverUrl?: string;
}

function extractUrl(line: StreamLineUrlInput): string {
  if (typeof line === 'string') {
    return line.trim();
  }
  if (line && typeof line === 'object' && typeof line.url === 'string') {
    return line.url.trim();
  }
  return '';
}

function parseUrl(rawUrl: string): URL | null {
  try {
    return new URL(rawUrl, 'http://portal.local');
  } catch {
    return null;
  }
}

function uniqueNonEmpty(values: readonly string[]): string[] {
  const seen = new Set<string>();
  const result: string[] = [];
  for (const value of values) {
    if (value === '' || seen.has(value)) {
      continue;
    }
    seen.add(value);
    result.push(value);
  }
  return result;
}

/**
 * Maps a CDN-signed live URL (path contains `/live/...flv` or `.m3u8`, possibly
 * behind a provider hash prefix) to the browser-accessible SRS proxy URL while
 * preserving the stream path and signed query string.
 */
export function mapLiveSignedUrlToSrsProxy(rawUrl: string): string {
  const trimmed = typeof rawUrl === 'string' ? rawUrl.trim() : '';
  if (trimmed === '') {
    return '';
  }
  if (trimmed.startsWith(`${SRS_LIVE_PROXY_PREFIX}/`)) {
    return trimmed;
  }

  const parsed = parseUrl(trimmed);
  if (!parsed) {
    return '';
  }
  let pathname = parsed.pathname || '';
  if (!pathname.startsWith('/')) {
    pathname = `/${pathname}`;
  }
  if (pathname.startsWith(`${SRS_LIVE_PROXY_PREFIX}/`)) {
    pathname = pathname.slice(SRS_LIVE_PROXY_PREFIX.length);
  }

  const liveIndex = pathname.indexOf('/live/');
  if (liveIndex >= 0) {
    // Drop CDN provider prefixes such as `/6b23fcf6/<hash>/` before `/live/`.
    pathname = pathname.slice(liveIndex);
  }

  if (!/\.(flv|m3u8)$/i.test(pathname)) {
    return '';
  }
  return `${SRS_LIVE_PROXY_PREFIX}${pathname}${parsed.search}`;
}

function buildLocalLiveUrl(
  app: string | undefined,
  stream: string | undefined,
  extension: 'flv' | 'm3u8',
): string {
  const safeApp = (app ?? '').trim() || 'live';
  const safeStream = (stream ?? '').trim();
  if (safeStream === '') {
    return '';
  }
  return `${SRS_LIVE_PROXY_PREFIX}/${encodeURIComponent(safeApp.replace(/^\/+|\/+$/g, '') || 'live')}/${encodeURIComponent(safeStream)}.${extension}`;
}

/**
 * Resolves live playback sources for the portal:
 * 1. Maps every GSLB FLV/HLS line onto `/srs-live/live/...` (preserving queries).
 * 2. Falls back to the current SRS app/stream when no signed line maps cleanly.
 */
export function resolveLiveStreamSources(
  flvLines: readonly StreamLineUrlInput[] | null | undefined,
  hlsLines: readonly StreamLineUrlInput[] | null | undefined,
  srsApp?: string,
  srsStream?: string,
): LiveStreamSources {
  const flvUrls = uniqueNonEmpty(
    (flvLines ?? []).map((line) => mapLiveSignedUrlToSrsProxy(extractUrl(line))),
  );
  const hlsUrls = uniqueNonEmpty(
    (hlsLines ?? []).map((line) => mapLiveSignedUrlToSrsProxy(extractUrl(line))),
  );

  const fallbackFlv = buildLocalLiveUrl(srsApp, srsStream, 'flv');
  const fallbackHls = buildLocalLiveUrl(srsApp, srsStream, 'm3u8');
  if (flvUrls.length === 0 && fallbackFlv !== '') {
    flvUrls.push(fallbackFlv);
  }
  if (hlsUrls.length === 0 && fallbackHls !== '') {
    hlsUrls.push(fallbackHls);
  }

  return {
    flvUrl: flvUrls[0] ?? '',
    hlsUrl: hlsUrls[0] ?? '',
    flvUrls,
    hlsUrls,
  };
}

const LIVE_DERIVED_QUALITIES = new Set(['720p', '480p', '360p']);

function isOriginOrAutoLiveQuality(raw: string): boolean {
  const value = raw.trim().toLowerCase();
  return (
    value === '' ||
    value === 'origin' ||
    value === 'auto' ||
    value === 'abr' ||
    value === 'auto-abr' ||
    value === 'auto_abr' ||
    value === '自动 abr' ||
    value === '自动abr'
  );
}

function parseLiveBaseStreamFromUrl(
  baseFlvUrl: string,
): { app: string; streamName: string } | null {
  if (baseFlvUrl === '') {
    return null;
  }
  const parsed = parseUrl(baseFlvUrl);
  if (!parsed) {
    return null;
  }
  const segments = parsed.pathname.split('/').filter((segment) => segment !== '');
  const file = segments[segments.length - 1] ?? '';
  const streamName = file.replace(/\.(flv|m3u8)$/i, '');
  if (streamName === '' || streamName === file) {
    return null;
  }
  const parent = segments[segments.length - 2] ?? '';
  const app = parent === '' || parent === SRS_LIVE_PROXY_PREFIX.replace(/^\//, '') ? 'live' : parent;
  return { app, streamName };
}

/**
 * Resolves the browser-facing FLV URL for a live quality selection.
 * - `origin` / `auto` (or an unknown rung) plays the origin FLV.
 * - `720p` / `480p` / `360p` targets the MOT derivative
 *   `/srs-live/<app>/<stream>_<quality>.flv`.
 */
export function resolveLiveQualityFlvUrl(
  baseFlvUrl: string,
  app: string,
  streamName: string,
  qualityId: string,
): string {
  const base = typeof baseFlvUrl === 'string' ? baseFlvUrl.trim() : '';
  const rawQuality = typeof qualityId === 'string' ? qualityId.trim() : '';
  if (isOriginOrAutoLiveQuality(rawQuality)) {
    return base;
  }
  const normalizedQuality = rawQuality.toLowerCase().replace(/^_+/, '');
  if (!LIVE_DERIVED_QUALITIES.has(normalizedQuality)) {
    return base;
  }

  let safeApp = typeof app === 'string' ? app.trim() : '';
  let safeStream = typeof streamName === 'string' ? streamName.trim() : '';
  if (safeApp === '' || safeStream === '') {
    const fromBase = parseLiveBaseStreamFromUrl(base);
    if (fromBase) {
      if (safeApp === '') {
        safeApp = fromBase.app;
      }
      if (safeStream === '') {
        safeStream = fromBase.streamName;
      }
    }
  }
  safeApp = safeApp.replace(/^\/+|\/+$/g, '') || 'live';
  if (safeStream === '') {
    return base;
  }
  const derivedStream = `${safeStream}_${normalizedQuality}`;
  return `${SRS_LIVE_PROXY_PREFIX}/${encodeURIComponent(safeApp)}/${encodeURIComponent(derivedStream)}.flv`;
}

/**
 * Normalizes the BFF live ABR master playlist URL to a same-origin path:
 * keeps `/api/v1/live/rooms/.../master.m3u8` (or another legal relative
 * `.m3u8` path) and strips an absolute BFF origin when present.
 */
export function normalizeLiveMasterHlsUrl(
  rawUrl: string | null | undefined,
  roomId?: string,
): string {
  const trimmed = typeof rawUrl === 'string' ? rawUrl.trim() : '';
  if (trimmed === '') {
    return '';
  }
  if (/^[a-z][a-z0-9+.-]*:/i.test(trimmed) && !/^https?:/i.test(trimmed)) {
    return '';
  }
  let pathWithQuery = '';
  if (/^https?:\/\//i.test(trimmed)) {
    const parsed = parseUrl(trimmed);
    if (!parsed) {
      return '';
    }
    pathWithQuery = `${parsed.pathname || ''}${parsed.search || ''}`;
  } else if (trimmed.startsWith('//')) {
    return '';
  } else {
    pathWithQuery = trimmed;
  }
  const hashIndex = pathWithQuery.indexOf('#');
  if (hashIndex >= 0) {
    pathWithQuery = pathWithQuery.slice(0, hashIndex);
  }
  if (pathWithQuery === '') {
    return '';
  }
  if (!pathWithQuery.startsWith('/')) {
    if (/^api\//i.test(pathWithQuery)) {
      pathWithQuery = `/${pathWithQuery}`;
    } else if (/^master\.m3u8(\?|$)/i.test(pathWithQuery) && roomId && roomId.trim() !== '') {
      const query = pathWithQuery.slice('master.m3u8'.length);
      pathWithQuery = `/api/v1/live/rooms/${encodeURIComponent(roomId.trim())}/master.m3u8${query}`;
    } else {
      return '';
    }
  }
  const pathname = pathWithQuery.split('?')[0] ?? '';
  if (/(^|\/)\.\.(\/|$)/.test(pathname)) {
    return '';
  }
  if (!/\.m3u8$/i.test(pathname)) {
    return '';
  }
  return pathWithQuery;
}

/**
 * Maps a signed CDN VOD URL (or `/vod-media/...` path) to the public MinIO
 * bucket proxy path `/minio-vod/vod-media/...`.
 */
export function mapVodSignedUrlToMinioProxy(rawUrl: string): string {
  const trimmed = typeof rawUrl === 'string' ? rawUrl.trim() : '';
  if (trimmed === '') {
    return '';
  }
  if (trimmed.startsWith(`${MINIO_VOD_PROXY_PREFIX}/`)) {
    return trimmed.split('?')[0] ?? trimmed;
  }

  const parsed = parseUrl(trimmed);
  if (!parsed) {
    return '';
  }
  const pathname = parsed.pathname || '';
  if (pathname.startsWith(`${MINIO_VOD_PROXY_PREFIX}/`)) {
    return pathname;
  }
  const markerIndex = pathname.lastIndexOf(VOD_MEDIA_PREFIX);
  if (markerIndex < 0) {
    return '';
  }
  const mappedPath = pathname.slice(markerIndex);
  return `${MINIO_VOD_PROXY_PREFIX}${mappedPath}`;
}

/**
 * Resolves the MinIO CMAF HLS manifest URL for a VOD asset.
 * Prefers `video.hlsManifestPath` when it points at `/vod-media/...`, otherwise
 * derives the mapping from the GSLB signed HLS lines.
 */
export function resolveVodHlsUrl(
  video: VodManifestLike | null | undefined,
  hlsLines?: readonly StreamLineUrlInput[] | null,
): string {
  const manifest = typeof video?.hlsManifestPath === 'string' ? video.hlsManifestPath.trim() : '';
  if (manifest !== '') {
    if (manifest.startsWith(VOD_MEDIA_PREFIX)) {
      return `${MINIO_VOD_PROXY_PREFIX}${manifest}`;
    }
    if (manifest.startsWith('vod-media/')) {
      return `${MINIO_VOD_PROXY_PREFIX}/${manifest}`;
    }
    const mappedManifest = mapVodSignedUrlToMinioProxy(manifest);
    if (mappedManifest !== '') {
      return mappedManifest;
    }
  }

  for (const line of hlsLines ?? []) {
    const mapped = mapVodSignedUrlToMinioProxy(extractUrl(line));
    if (mapped !== '') {
      return mapped;
    }
  }
  return '';
}

function isMpdPath(rawUrl: string): boolean {
  const parsed = parseUrl(rawUrl);
  const pathname = parsed?.pathname ?? rawUrl.split('?')[0] ?? rawUrl;
  return /\.mpd$/i.test(pathname);
}

/**
 * Resolves the MinIO CMAF DASH manifest URL for a VOD asset.
 * Prefers `video.dashManifestPath` when it maps to a `/vod-media/...` `.mpd`,
 * otherwise derives the mapping from the signed DASH lines.
 */
export function resolveVodDashUrl(
  video: VodManifestLike | null | undefined,
  dashLines?: readonly StreamLineUrlInput[] | null,
): string {
  const manifest =
    typeof video?.dashManifestPath === 'string' ? video.dashManifestPath.trim() : '';
  if (manifest !== '') {
    if (manifest.startsWith(VOD_MEDIA_PREFIX)) {
      const mapped = `${MINIO_VOD_PROXY_PREFIX}${manifest}`;
      if (isMpdPath(mapped)) {
        return mapped;
      }
    } else if (manifest.startsWith('vod-media/')) {
      const mapped = `${MINIO_VOD_PROXY_PREFIX}/${manifest}`;
      if (isMpdPath(mapped)) {
        return mapped;
      }
    } else {
      const mappedManifest = mapVodSignedUrlToMinioProxy(manifest);
      if (mappedManifest !== '' && isMpdPath(mappedManifest)) {
        return mappedManifest;
      }
    }
  }

  for (const line of dashLines ?? []) {
    const mapped = mapVodSignedUrlToMinioProxy(extractUrl(line));
    if (mapped !== '' && isMpdPath(mapped)) {
      return mapped;
    }
  }
  return '';
}

/**
 * Maps a MinIO asset path (`coverUrl`, poster, etc.) from `/vod-media/...` to
 * the browser proxy prefix `/minio-vod/vod-media/...`.
 */
export function resolveMinioAssetUrl(path: string | null | undefined): string {
  const trimmed = typeof path === 'string' ? path.trim() : '';
  if (trimmed === '') {
    return '';
  }
  if (trimmed.startsWith(`${MINIO_VOD_PROXY_PREFIX}/`)) {
    return trimmed;
  }
  if (trimmed.startsWith(VOD_MEDIA_PREFIX)) {
    return `${MINIO_VOD_PROXY_PREFIX}${trimmed}`;
  }
  if (trimmed.startsWith('vod-media/')) {
    return `${MINIO_VOD_PROXY_PREFIX}/${trimmed}`;
  }
  const mapped = mapVodSignedUrlToMinioProxy(trimmed);
  if (mapped !== '') {
    return mapped;
  }
  return trimmed;
}

export interface CentrifugoWsLocationLike {
  protocol?: string;
  host?: string;
}

function currentBrowserLocation(): CentrifugoWsLocationLike | null {
  const scope = globalThis as unknown as {
    location?: { protocol?: string; host?: string };
  };
  const location = scope.location;
  if (location && typeof location.host === 'string' && location.host !== '') {
    return location;
  }
  return null;
}

/**
 * Maps a Centrifugo WebSocket endpoint onto the browser-accessible
 * `/centrifugo-ws` proxy prefix. Absolute endpoints such as
 * `ws://localhost:8100/connection/websocket` and relative paths such as
 * `/connection/websocket` both become same-origin `ws(s)://<host>/centrifugo-ws/...`
 * URLs when a browser location is available; without a location the pure
 * relative proxy path is returned (useful for Node tests).
 */
export function resolveCentrifugoWsUrl(
  wsUrl: string,
  locationLike?: CentrifugoWsLocationLike,
): string {
  const trimmed = typeof wsUrl === 'string' ? wsUrl.trim() : '';
  if (trimmed === '') {
    return '';
  }

  let pathWithQuery = '';
  if (
    trimmed === CENTRIFUGO_WS_PROXY_PREFIX ||
    trimmed.startsWith(`${CENTRIFUGO_WS_PROXY_PREFIX}/`) ||
    trimmed.startsWith(`${CENTRIFUGO_WS_PROXY_PREFIX}?`)
  ) {
    pathWithQuery = trimmed;
  } else {
    const parsed = parseUrl(trimmed);
    if (!parsed) {
      return '';
    }
    pathWithQuery = `${parsed.pathname || '/'}${parsed.search || ''}`;
  }

  if (
    pathWithQuery !== CENTRIFUGO_WS_PROXY_PREFIX &&
    !pathWithQuery.startsWith(`${CENTRIFUGO_WS_PROXY_PREFIX}/`) &&
    !pathWithQuery.startsWith(`${CENTRIFUGO_WS_PROXY_PREFIX}?`)
  ) {
    if (!pathWithQuery.startsWith('/')) {
      pathWithQuery = `/${pathWithQuery}`;
    }
    pathWithQuery = `${CENTRIFUGO_WS_PROXY_PREFIX}${pathWithQuery}`;
  }

  const location = locationLike ?? currentBrowserLocation();
  if (!location || typeof location.host !== 'string' || location.host === '') {
    return pathWithQuery;
  }
  const protocol = (location.protocol ?? '').toLowerCase();
  const secure = protocol === 'https:' || protocol === 'https';
  return `${secure ? 'wss' : 'ws'}://${location.host}${pathWithQuery}`;
}

/**
 * Picks the first real MinIO READY VOD asset. When several are ready, prefers
 * one that already advertises a `/vod-media/` HLS manifest.
 */
export function selectFirstReadyVodVideo<T extends ReadyVodLike>(
  videos: readonly T[] | null | undefined,
): T | null {
  const ready: T[] = [];
  for (const video of videos ?? []) {
    if (!video || typeof video !== 'object') {
      continue;
    }
    const status =
      typeof video.status === 'string' ? video.status.toUpperCase() : video.status;
    if (
      status === 'READY' ||
      status === 'VIDEO_STATUS_READY' ||
      status === 4
    ) {
      ready.push(video);
    }
  }
  if (ready.length === 0) {
    return null;
  }
  const withMinioManifest = ready.find(
    (video) =>
      typeof video.hlsManifestPath === 'string' &&
      video.hlsManifestPath.trim().startsWith(VOD_MEDIA_PREFIX),
  );
  return withMinioManifest ?? ready[0] ?? null;
}
