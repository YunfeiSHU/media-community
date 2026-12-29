/**
 * Session orchestration helpers:
 * - live room fallback creation (enter 404 -> POST /api/v1/live/rooms -> enter)
 * - VOD playback fetch with curated demo fallback
 * - small localStorage helpers shared by lobby / studios
 */

import type {
  CompleteUploadResult,
  LiveRoom,
  LiveRoomSession,
  RawCreateLiveRoomResponse,
  RawEnterLiveRoomResponse,
  RawGetVodPlaybackResponse,
  VideoAsset,
  VodPlaybackSession,
} from './types.ts';
import type { CreateLiveRoomBody, CreateVodUploadBody, StreamParams } from './api.ts';
import { ApiError, isNotFoundError } from './api.ts';
import {
  buildFallbackLiveSession,
  buildFallbackVodSession,
  normalizeCreateLiveRoomResponse,
  normalizeEnterLiveRoomResponse,
  normalizeVodPlayback,
} from './adapters.ts';
import {
  DEFAULT_DEMO_ROOM_ID,
  DEMO_VOD_ASSETS,
  findDemoLiveRoom,
  findDemoVod,
  findHeroSlideByRoomId,
  getEpisodeDuration,
  videoStatusLabel,
} from './catalog.ts';
import type { CoverSpec, DemoVodAsset } from './catalog.ts';
import { formatDuration, hashString } from './format.ts';

export const DEMO_ROOM_MAP_KEY = 'portal.demoRoomMap.v1';
export const CREATED_ROOMS_KEY = 'portal.liveRooms.v1';
export const UPLOAD_DRAFT_KEY = 'portal.uploadDraft.v1';

export interface StorageLike {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
  removeItem?(key: string): void;
}

export function getSafeStorage(): StorageLike | null {
  try {
    const scope = globalThis as unknown as { localStorage?: StorageLike };
    return scope.localStorage ?? null;
  } catch {
    return null;
  }
}

function readJson<T>(storage: StorageLike | null, key: string, fallback: T): T {
  if (!storage) {
    return fallback;
  }
  try {
    const raw = storage.getItem(key);
    if (!raw) {
      return fallback;
    }
    const parsed: unknown = JSON.parse(raw);
    return (parsed as T) ?? fallback;
  } catch {
    return fallback;
  }
}

function writeJson(storage: StorageLike | null, key: string, value: unknown): void {
  if (!storage) {
    return;
  }
  try {
    storage.setItem(key, JSON.stringify(value));
  } catch {
    // Storage quota / private mode errors are non-fatal.
  }
}

export function readRoomIdMap(storage: StorageLike | null): Record<string, string> {
  const parsed = readJson<Record<string, unknown>>(storage, DEMO_ROOM_MAP_KEY, {});
  const result: Record<string, string> = {};
  if (parsed && typeof parsed === 'object') {
    for (const [key, value] of Object.entries(parsed)) {
      if (typeof value === 'string' && value !== '') {
        result[key] = value;
      }
    }
  }
  return result;
}

export function rememberRoomMapping(
  storage: StorageLike | null,
  requestedRoomId: string,
  actualRoomId: string,
): void {
  if (!requestedRoomId || !actualRoomId) {
    return;
  }
  const map = readRoomIdMap(storage);
  map[requestedRoomId] = actualRoomId;
  writeJson(storage, DEMO_ROOM_MAP_KEY, map);
}

export function readRememberedRooms(storage: StorageLike | null): LiveRoom[] {
  const parsed = readJson<unknown>(storage, CREATED_ROOMS_KEY, []);
  if (!Array.isArray(parsed)) {
    return [];
  }
  const rooms: LiveRoom[] = [];
  for (const item of parsed) {
    if (!item || typeof item !== 'object') {
      continue;
    }
    const raw = item as Partial<LiveRoom>;
    if (typeof raw.roomId !== 'string' || raw.roomId === '') {
      continue;
    }
    rooms.push({
      roomId: raw.roomId,
      ...(typeof raw.pushBase === 'string' ? { pushBase: raw.pushBase } : {}),
      anchorUid: typeof raw.anchorUid === 'string' ? raw.anchorUid : 'guest',
      title: typeof raw.title === 'string' ? raw.title : '未命名直播间',
      streamKey: typeof raw.streamKey === 'string' ? raw.streamKey : '',
      status:
        raw.status === 'live' ||
        raw.status === 'linkMic' ||
        raw.status === 'banned' ||
        raw.status === 'idle'
          ? raw.status
          : 'idle',
      srsApp: typeof raw.srsApp === 'string' ? raw.srsApp : 'live',
      srsStream: typeof raw.srsStream === 'string' ? raw.srsStream : '',
      livekitRoomName: typeof raw.livekitRoomName === 'string' ? raw.livekitRoomName : '',
      egressId: typeof raw.egressId === 'string' ? raw.egressId : '',
      dvrVideoId: typeof raw.dvrVideoId === 'string' ? raw.dvrVideoId : '',
      maxMicSlots: typeof raw.maxMicSlots === 'number' ? raw.maxMicSlots : 9,
      activeMicUids: Array.isArray(raw.activeMicUids)
        ? raw.activeMicUids.filter((uid): uid is string => typeof uid === 'string')
        : [],
      startedAtUnix: typeof raw.startedAtUnix === 'number' ? raw.startedAtUnix : 0,
    });
  }
  return rooms;
}

export function rememberCreatedRoom(storage: StorageLike | null, room: LiveRoom): void {
  if (!room.roomId) {
    return;
  }
  const existing = readRememberedRooms(storage).filter((item) => item.roomId !== room.roomId);
  const next = [room, ...existing].slice(0, 12);
  writeJson(storage, CREATED_ROOMS_KEY, next);
}

export interface LiveRoomApiLike {
  enterLiveRoom(roomId: string, params?: StreamParams): Promise<RawEnterLiveRoomResponse>;
  createLiveRoom(body: CreateLiveRoomBody): Promise<RawCreateLiveRoomResponse>;
}

export interface ResolveLiveRoomOptions extends StreamParams {
  storage?: StorageLike | null;
  demoTitle?: string;
}

export interface ResolveLiveRoomResult {
  session: LiveRoomSession;
  created: boolean;
  effectiveRoomId: string;
  requestedRoomId: string;
}

export async function resolveLiveRoomSession(
  client: LiveRoomApiLike,
  requestedRoomId: string,
  options: ResolveLiveRoomOptions = {},
): Promise<ResolveLiveRoomResult> {
  const requested = requestedRoomId.trim() || DEFAULT_DEMO_ROOM_ID;
  const storage =
    options.storage === undefined ? getSafeStorage() : options.storage;
  const map = readRoomIdMap(storage);
  const mappedRoomId = map[requested];
  const streamParams: StreamParams = {
    region: options.region ?? 'east',
    isp: options.isp ?? 'telecom',
    hevcSupported: options.hevcSupported ?? false,
  };

  if (mappedRoomId && mappedRoomId !== requested) {
    try {
      const raw = await client.enterLiveRoom(mappedRoomId, streamParams);
      const session = normalizeEnterLiveRoomResponse(raw, requested);
      if (session.room.roomId !== '') {
        rememberCreatedRoom(storage, session.room);
        return {
          session,
          created: false,
          effectiveRoomId: mappedRoomId,
          requestedRoomId: requested,
        };
      }
    } catch (error) {
      if (!isNotFoundError(error)) {
        throw error;
      }
    }
  }

  try {
    const raw = await client.enterLiveRoom(requested, streamParams);
    const session = normalizeEnterLiveRoomResponse(raw, requested);
    if (session.room.roomId === '') {
      throw new ApiError('BFF 返回了空的直播间信息', {
        status: 500,
        reason: 'EMPTY_LIVE_ROOM',
      });
    }
    return {
      session,
      created: false,
      effectiveRoomId: session.room.roomId,
      requestedRoomId: requested,
    };
  } catch (error) {
    if (!isNotFoundError(error)) {
      throw error;
    }
    const demo = findDemoLiveRoom(requested);
    const hero = findHeroSlideByRoomId(requested);
    const title = options.demoTitle || demo?.title || hero?.title || 'STREAMING 直播房间';
    const createResp = await client.createLiveRoom({
      title,
      maxMicSlots: 9,
    });
    const created = normalizeCreateLiveRoomResponse(createResp);
    if (created.room.roomId === '') {
      throw new ApiError('创建直播间失败：返回的 roomId 为空', {
        status: 500,
        reason: 'EMPTY_CREATED_ROOM',
      });
    }
    if (!created.room.title) {
      created.room.title = title;
    }
    const enteredRaw = await client.enterLiveRoom(created.room.roomId, streamParams);
    const session = normalizeEnterLiveRoomResponse(enteredRaw, requested);
    if (!session.room.title) {
      session.room.title = title;
    }
    session.source = 'created';
    rememberRoomMapping(storage, requested, created.room.roomId);
    rememberCreatedRoom(storage, session.room);
    return {
      session,
      created: true,
      effectiveRoomId: created.room.roomId,
      requestedRoomId: requested,
    };
  }
}

export interface VodSessionApiLike {
  getVodPlayback(videoId: string, params?: StreamParams): Promise<RawGetVodPlaybackResponse>;
}

export interface ResolveVodSessionOptions extends StreamParams {
  fallbackDisplayText?: string;
  /** When false, never fall back to demo/mock playback lines or sessions. */
  allowFallback?: boolean;
}

export async function resolveVodSession(
  client: VodSessionApiLike,
  videoId: string,
  options: ResolveVodSessionOptions = {},
): Promise<VodPlaybackSession> {
  const allowFallback = options.allowFallback !== false;
  if (!videoId.trim()) {
    if (!allowFallback) {
      throw new ApiError('缺少点播视频 ID', {
        status: 400,
        reason: 'INVALID_ARGUMENT',
      });
    }
    return buildFallbackVodSession('unknown', options.fallbackDisplayText);
  }
  try {
    const raw = await client.getVodPlayback(videoId, {
      region: options.region ?? 'east',
      isp: options.isp ?? 'telecom',
      hevcSupported: options.hevcSupported ?? false,
    });
    const session = normalizeVodPlayback(raw);
    if (!session.video || session.video.videoId === '') {
      if (!allowFallback) {
        throw new ApiError('后端未返回有效的点播媒资信息', {
          status: 404,
          reason: 'VIDEO_NOT_FOUND',
        });
      }
      return buildFallbackVodSession(videoId, options.fallbackDisplayText);
    }
    // Freshly uploaded assets may still be transcoding and have no manifest lines.
    if (allowFallback && session.dashLines.length === 0 && session.hlsLines.length === 0) {
      const fallback = buildFallbackVodSession(videoId, options.fallbackDisplayText);
      session.dashLines = fallback.dashLines;
      session.hlsLines = fallback.hlsLines;
      if (!session.watermark) {
        session.watermark = fallback.watermark;
      }
    }
    return session;
  } catch (error) {
    if (!allowFallback) {
      throw error;
    }
    return buildFallbackVodSession(videoId, options.fallbackDisplayText);
  }
}

export interface VodDisplayModel {
  videoId: string;
  title: string;
  description: string;
  durationSec: number;
  category: 'cinema' | 'tech' | 'music' | 'hot' | 'pk' | 'all';
  tags: string[];
  rating: number;
  year: number;
  views: number;
  resolution: string;
  drm: boolean;
  cover: CoverSpec;
  episodes: number;
  defaultEpisode: number;
  demoAsset: DemoVodAsset | null;
  backendVideo: VideoAsset | null;
  statusLabel: string;
}

export function resolveVodDisplay(
  videoId: string,
  session: VodPlaybackSession,
): VodDisplayModel {
  const demo = findDemoVod(videoId);
  const video = session.video;
  if (demo) {
    return {
      videoId,
      title: demo.title,
      description: video?.description || demo.description,
      durationSec: demo.durationSec,
      category: demo.category,
      tags: demo.tags,
      rating: demo.rating,
      year: demo.year,
      views: demo.views,
      resolution: demo.resolution,
      drm: demo.drm || session.video?.drmEnabled === true,
      cover: demo.cover,
      episodes: demo.episodes,
      defaultEpisode: demo.defaultEpisode,
      demoAsset: demo,
      backendVideo: video,
      statusLabel: '已上架',
    };
  }

  if (video) {
    const seed = video.videoId || video.title || videoId;
    const hash = hashString(seed);
    const durationSec =
      video.durationMs > 0 ? Math.round(video.durationMs / 1000) : 3520 + (hash % 900);
    const statusLabel = videoStatusLabel(video.status, video.auditStatus);
    const topProfile = (video.profiles ?? [])
      .slice()
      .sort((left, right) => right.height - left.height || right.bitrateKbps - left.bitrateKbps)[0];
    const resolutionTag = topProfile
      ? topProfile.height >= 2000
        ? '4K UHD'
        : topProfile.height > 0
          ? `${topProfile.height}P`
          : '高清'
      : '高清';
    const codecTag = video.drmEnabled
      ? 'DRM加密'
      : topProfile && /265|hevc/i.test(topProfile.codec)
        ? 'H.265'
        : topProfile && /264|avc/i.test(topProfile.codec)
          ? 'H.264'
          : '';
    const tags = [resolutionTag, codecTag, statusLabel].filter((item) => item !== '');
    return {
      videoId: video.videoId || videoId,
      title: video.title || '未命名点播视频',
      description: video.description.trim(),
      durationSec,
      category: /AI|科技|发布会|评测/.test(video.title) ? 'tech' : 'cinema',
      tags,
      rating: 8.5 + (hash % 10) / 10,
      year: new Date((video.createdAtUnix || Math.floor(Date.now() / 1000)) * 1000).getFullYear() || 2026,
      views: 30000 + (hash % 500000),
      resolution: resolutionTag,
      drm: video.drmEnabled,
      cover: {
        scene: 'space',
        hue: 200 + (hash % 60),
        accent: '#06B6D4',
        secondary: '#6366F1',
        seed,
      },
      episodes: 1,
      defaultEpisode: 1,
      demoAsset: null,
      backendVideo: video,
      statusLabel,
    };
  }

  // Unknown id with no demo asset: synthesize a playable demo entry.
  const hash = hashString(videoId);
  return {
    videoId,
    title: `演示点播 · ${videoId}`,
    description: '未找到媒资记录，已自动回退至默认演示片源。',
    durationSec: 2400 + (hash % 1600),
    category: 'cinema',
    tags: ['4K HDR', 'H.265', '演示片源'],
    rating: 8.0,
    year: 2026,
    views: 12000 + (hash % 90000),
    resolution: '4K HDR',
    drm: false,
    cover: {
      scene: hash % 2 === 0 ? 'planet' : 'nebula',
      hue: hash % 360,
      accent: '#E11D48',
      secondary: '#06B6D4',
      seed: videoId,
    },
    episodes: 1,
    defaultEpisode: 1,
    demoAsset: null,
    backendVideo: null,
    statusLabel: '演示资产',
  };
}

export function episodeDurationFor(display: VodDisplayModel, episode: number): number {
  if (display.demoAsset) {
    return getEpisodeDuration(display.demoAsset, episode);
  }
  return display.durationSec;
}

export function episodeTitleFor(display: VodDisplayModel, episode: number): string {
  if (display.episodes <= 1) {
    return display.title;
  }
  const ep = String(episode).padStart(2, '0');
  return `${display.title.split('：')[0] ?? display.title}：第${ep}集`;
}

/** Handy re-export for pages that only need upload type hints. */
export type { CreateVodUploadBody, CompleteUploadResult };

export const DEMO_VOD_IDS = DEMO_VOD_ASSETS.map((item) => item.id);

export function buildDurationLabel(seconds: number): string {
  return formatDuration(seconds);
}
