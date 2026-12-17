/**
 * SRS HTTP API v1 stream probing and pure selection helpers.
 *
 * The portal Vite proxy maps `/srs-api/*` to SRS HTTP API `http://127.0.0.1:1985/*`.
 * Endpoint used: `GET /srs-api/api/v1/streams/`.
 */

import type { LiveRoom } from './types.ts';

export const SRS_STREAMS_ENDPOINT = '/srs-api/api/v1/streams/';

export interface SrsActiveStream {
  name: string;
  app: string;
  url: string;
  roomId: string;
  active: boolean;
  bitrateKbps: number;
  width: number;
  height: number;
  videoCodec: string;
  audioCodec: string;
  liveMs: number;
  recvBytes: number;
}

function asRecord(value: unknown): Record<string, unknown> | null {
  if (value && typeof value === 'object' && !Array.isArray(value)) {
    return value as Record<string, unknown>;
  }
  return null;
}

function asFiniteNumber(value: unknown, fallback = 0): number {
  if (typeof value === 'number' && Number.isFinite(value)) {
    return value;
  }
  if (typeof value === 'string' && value.trim() !== '') {
    const parsed = Number(value);
    if (Number.isFinite(parsed)) {
      return parsed;
    }
  }
  return fallback;
}

function asTrimmedString(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}

/**
 * Parses `GET /api/v1/streams/` payload into active publishing streams.
 * Entries missing `name` or explicitly `publish.active === false` are ignored.
 */
export function parseSrsStreamsResponse(payload: unknown): SrsActiveStream[] {
  const root = asRecord(payload);
  const rawStreams = Array.isArray(root?.streams) ? root.streams : [];
  const streams: SrsActiveStream[] = [];
  for (const item of rawStreams) {
    const record = asRecord(item);
    if (!record) {
      continue;
    }
    const name = asTrimmedString(record.name);
    if (name === '') {
      continue;
    }
    const publish = asRecord(record.publish);
    if (publish && publish.active === false) {
      continue;
    }
    const app = asTrimmedString(record.app) || 'live';
    const url = asTrimmedString(record.url) || `/${app}/${name}`;
    const kbps = asRecord(record.kbps);
    const video = asRecord(record.video);
    const audio = asRecord(record.audio);
    const bitrateKbps =
      asFiniteNumber(kbps?.recv_30s) ||
      asFiniteNumber(kbps?.send_30s) ||
      asFiniteNumber(record.bitrate_kbps);
    streams.push({
      name,
      app,
      url,
      roomId: name.startsWith('room_') ? name : '',
      active: publish ? publish.active !== false : true,
      bitrateKbps,
      width: asFiniteNumber(video?.width),
      height: asFiniteNumber(video?.height),
      videoCodec: asTrimmedString(video?.codec),
      audioCodec: asTrimmedString(audio?.codec),
      liveMs: asFiniteNumber(record.live_ms),
      recvBytes: asFiniteNumber(record.recv_bytes),
    });
  }
  return streams;
}

/**
 * Picks the first active real live room stream (`room_*`) for automatic entry.
 * Prefers the `live` app, falling back to any active app.
 */
export function pickActiveRoomStream(
  streams: readonly SrsActiveStream[] | null | undefined,
  preferredApp = 'live',
): SrsActiveStream | null {
  const active = (streams ?? []).filter((stream) => stream.active !== false);
  const roomStreams = active.filter((stream) => stream.name.startsWith('room_'));
  if (roomStreams.length === 0) {
    return null;
  }
  const app = preferredApp.trim().toLowerCase();
  if (app !== '') {
    const inApp = roomStreams.find((stream) => stream.app.toLowerCase() === app);
    if (inApp) {
      return inApp;
    }
  }
  return roomStreams[0] ?? null;
}

export interface LiveRoomStreamIdentity {
  roomId?: string;
  srsApp?: string;
  srsStream?: string;
}

/**
 * Finds the SRS active stream that matches a BFF live room
 * (`srsApp` + `srsStream`, falling back to `roomId`).
 */
export function findSrsStreamForRoom(
  streams: readonly SrsActiveStream[] | null | undefined,
  room: LiveRoomStreamIdentity | null | undefined,
): SrsActiveStream | null {
  if (!room) {
    return null;
  }
  const candidates = [room.srsStream, room.roomId]
    .map((value) => (typeof value === 'string' ? value.trim() : ''))
    .filter((value) => value !== '');
  if (candidates.length === 0) {
    return null;
  }
  const app = typeof room.srsApp === 'string' ? room.srsApp.trim().toLowerCase() : '';
  const active = (streams ?? []).filter((stream) => stream.active !== false);
  for (const candidate of candidates) {
    const exact = active.find(
      (stream) =>
        stream.name === candidate &&
        (app === '' || stream.app.toLowerCase() === app),
    );
    if (exact) {
      return exact;
    }
    const byName = active.find((stream) => stream.name === candidate);
    if (byName) {
      return byName;
    }
  }
  return null;
}

/** Converts an active SRS stream into the normalized LiveRoom shape. */
export function srsStreamToLiveRoom(stream: SrsActiveStream): LiveRoom {
  const shortId = stream.name.replace(/^room_/, '');
  return {
    roomId: stream.name,
    anchorUid: 'anchor_srs',
    title: `真实直播间 · ${shortId}`,
    streamKey: '',
    status: 'live',
    srsApp: stream.app || 'live',
    srsStream: stream.name,
    livekitRoomName: '',
    egressId: '',
    dvrVideoId: '',
    maxMicSlots: 9,
    activeMicUids: [],
    startedAtUnix: 0,
  };
}

export interface FetchSrsStreamsOptions {
  baseUrl?: string;
  fetchImpl?: typeof fetch;
  timeoutMs?: number;
}

/**
 * Fetches currently publishing streams from SRS through `/srs-api`.
 * Throws on network / non-2xx failures so callers can decide how to degrade.
 */
export async function fetchSrsActiveStreams(
  options: FetchSrsStreamsOptions = {},
): Promise<SrsActiveStream[]> {
  const fetchImpl =
    options.fetchImpl ??
    (typeof globalThis.fetch === 'function' ? globalThis.fetch : undefined);
  if (!fetchImpl) {
    return [];
  }
  const baseUrl = (options.baseUrl ?? '').replace(/\/+$/, '');
  const timeoutMs =
    typeof options.timeoutMs === 'number' && options.timeoutMs > 0
      ? options.timeoutMs
      : 3000;
  const controller =
    typeof AbortController === 'function' ? new AbortController() : null;
  const timer = controller
    ? globalThis.setTimeout(() => controller.abort(), timeoutMs)
    : null;
  try {
    let response: Response;
    try {
      response = await fetchImpl(`${baseUrl}${SRS_STREAMS_ENDPOINT}`, {
        headers: { Accept: 'application/json' },
        signal: controller?.signal,
      });
    } catch (error) {
      const aborted =
        controller?.signal.aborted === true ||
        (error instanceof Error && error.name === 'AbortError');
      throw new Error(
        aborted
          ? `SRS 活跃流探测超时：${SRS_STREAMS_ENDPOINT}`
          : `SRS 活跃流探测失败：${error instanceof Error ? error.message : String(error)}`,
      );
    }
    if (!response.ok) {
      throw new Error(`SRS 活跃流探测失败：HTTP ${response.status}`);
    }
    let payload: unknown = null;
    try {
      payload = (await response.json()) as unknown;
    } catch {
      payload = null;
    }
    return parseSrsStreamsResponse(payload);
  } finally {
    if (timer !== null) {
      globalThis.clearTimeout(timer);
    }
  }
}

export function formatSrsStreamMeta(stream: SrsActiveStream): string {
  const parts: string[] = [];
  if (stream.width > 0 && stream.height > 0) {
    parts.push(`${Math.round(stream.width)}×${Math.round(stream.height)}`);
  }
  if (stream.bitrateKbps > 0) {
    parts.push(`${Math.round(stream.bitrateKbps)} kbps`);
  }
  if (stream.videoCodec !== '') {
    parts.push(stream.videoCodec);
  }
  return parts.join(' · ');
}
