/**
 * Pure VOD watch-history logic shared by pages and `node --test`.
 * No React/DOM dependencies; storage is injectable for deterministic tests.
 */

import type { WatchHistoryItem } from './types.ts';
import { clamp, parseInt64 } from './format.ts';

export const WATCH_HISTORY_STORAGE_KEY = 'portal.vodWatchHistory.v1';
export const WATCH_HISTORY_MAX_ITEMS = 100;
export const WATCH_HISTORY_KEY = WATCH_HISTORY_STORAGE_KEY;
export const WATCH_HISTORY_MAX_LOCAL_ITEMS = WATCH_HISTORY_MAX_ITEMS;

export interface WatchHistoryStorageLike {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
  removeItem?(key: string): void;
}

export interface WatchHistoryUpsertInput {
  userUid?: string;
  videoId: string;
  episode?: number;
  positionSec?: number;
  durationSec?: number;
  progressPercent?: number;
  completed?: boolean;
  title?: string;
  coverPath?: string;
  watchedAtUnix?: number;
}

export interface WatchProgress {
  progressPercent: number;
  completed: boolean;
}

export interface WatchHistoryResumeLike {
  episode?: number;
  positionSec?: number;
  durationSec?: number;
  completed?: boolean;
}

export type WatchHistoryDateGroupLabel = '今天' | '昨天' | '更早';

export interface WatchHistoryGroup {
  label: WatchHistoryDateGroupLabel;
  items: WatchHistoryItem[];
}

function getSafeWatchHistoryStorage(): WatchHistoryStorageLike | null {
  try {
    const scope = globalThis as unknown as { localStorage?: WatchHistoryStorageLike };
    return scope.localStorage ?? null;
  } catch {
    return null;
  }
}

function isStorageLike(value: unknown): value is WatchHistoryStorageLike {
  return (
    Boolean(value) &&
    typeof value === 'object' &&
    typeof (value as WatchHistoryStorageLike).getItem === 'function' &&
    typeof (value as WatchHistoryStorageLike).setItem === 'function'
  );
}

function sortWatchHistory(items: WatchHistoryItem[]): WatchHistoryItem[] {
  return items.sort((left, right) => {
    if (right.watchedAtUnix !== left.watchedAtUnix) {
      return right.watchedAtUnix - left.watchedAtUnix;
    }
    if (left.videoId < right.videoId) {
      return -1;
    }
    if (left.videoId > right.videoId) {
      return 1;
    }
    return 0;
  });
}

function readStorageJson(storage: WatchHistoryStorageLike | null): unknown {
  if (!storage) {
    return [];
  }
  try {
    const raw = storage.getItem(WATCH_HISTORY_STORAGE_KEY);
    if (!raw) {
      return [];
    }
    return JSON.parse(raw) as unknown;
  } catch {
    return [];
  }
}

function writeStorageJson(storage: WatchHistoryStorageLike | null, items: WatchHistoryItem[]): void {
  if (!storage) {
    return;
  }
  try {
    storage.setItem(WATCH_HISTORY_STORAGE_KEY, JSON.stringify(items));
  } catch {
    // Quota / private browsing errors must never break playback.
  }
}

function sanitizeStoredItem(raw: unknown): WatchHistoryItem | null {
  if (!raw || typeof raw !== 'object') {
    return null;
  }
  const record = raw as Record<string, unknown>;
  const videoId = typeof record.videoId === 'string' ? record.videoId.trim() : '';
  if (videoId === '') {
    return null;
  }
  const episodeRaw = parseInt64(record.episode, 1);
  const durationSec = Math.max(0, parseInt64(record.durationSec, 0));
  let positionSec = Math.max(0, parseInt64(record.positionSec, 0));
  if (durationSec > 0 && positionSec > durationSec) {
    positionSec = durationSec;
  }
  const computed = computeWatchProgress(positionSec, durationSec);
  const rawProgress = record.progressPercent;
  const progressPercent =
    durationSec > 0
      ? computed.progressPercent
      : typeof rawProgress === 'number' && Number.isFinite(rawProgress)
        ? clamp(Math.round(rawProgress), 0, 100)
        : 0;
  const watchedAtUnix = Math.max(0, parseInt64(record.watchedAtUnix, 0));
  return {
    userUid:
      typeof record.userUid === 'string' && record.userUid.trim() !== ''
        ? record.userUid.trim()
        : 'guest',
    videoId,
    episode: episodeRaw >= 1 ? episodeRaw : 1,
    positionSec,
    durationSec,
    progressPercent,
    completed: record.completed === true || computed.completed,
    title: typeof record.title === 'string' ? record.title : '',
    coverPath: typeof record.coverPath === 'string' ? record.coverPath : '',
    watchedAtUnix,
  };
}

/** Reads the local mirrored history (newest first, capped at 100 items). */
export function readLocalWatchHistory(
  storage: WatchHistoryStorageLike | null = getSafeWatchHistoryStorage(),
): WatchHistoryItem[] {
  const parsed = readStorageJson(storage);
  if (!Array.isArray(parsed)) {
    return [];
  }
  const items: WatchHistoryItem[] = [];
  for (const entry of parsed) {
    const item = sanitizeStoredItem(entry);
    if (item) {
      items.push(item);
    }
  }
  return sortWatchHistory(items).slice(0, WATCH_HISTORY_MAX_ITEMS);
}

/** Upserts one item into the local mirror and returns the updated list. */
export function upsertLocalWatchHistory(
  storage: WatchHistoryStorageLike | null | undefined,
  input: WatchHistoryUpsertInput,
): WatchHistoryItem[];
export function upsertLocalWatchHistory(
  input: WatchHistoryUpsertInput,
  storage?: WatchHistoryStorageLike | null,
): WatchHistoryItem[];
export function upsertLocalWatchHistory(
  first: WatchHistoryStorageLike | null | undefined | WatchHistoryUpsertInput,
  second?: WatchHistoryStorageLike | null | WatchHistoryUpsertInput,
): WatchHistoryItem[] {
  let storage: WatchHistoryStorageLike | null;
  let input: WatchHistoryUpsertInput;
  if (isStorageLike(first)) {
    storage = first;
    input = second as WatchHistoryUpsertInput;
  } else if (first === null && second !== undefined && !isStorageLike(second)) {
    storage = null;
    input = second as WatchHistoryUpsertInput;
  } else if (first === undefined && second !== undefined && !isStorageLike(second)) {
    storage = getSafeWatchHistoryStorage();
    input = second as WatchHistoryUpsertInput;
  } else if (isStorageLike(second)) {
    input = first as WatchHistoryUpsertInput;
    storage = second;
  } else if (second === null) {
    input = first as WatchHistoryUpsertInput;
    storage = null;
  } else {
    input = first as WatchHistoryUpsertInput;
    storage = getSafeWatchHistoryStorage();
  }
  if (!input || typeof input !== 'object') {
    return readLocalWatchHistory(storage);
  }
  const videoId = typeof input.videoId === 'string' ? input.videoId.trim() : '';
  if (videoId === '') {
    return readLocalWatchHistory(storage);
  }

  const current = readLocalWatchHistory(storage);
  const existing = current.find((item) => item.videoId === videoId);
  const episodeRaw =
    input.episode === undefined
      ? (existing?.episode ?? 1)
      : Number.isFinite(input.episode)
        ? Math.trunc(input.episode)
        : 1;
  const episode = episodeRaw >= 1 ? episodeRaw : 1;
  const durationRaw =
    input.durationSec === undefined ? (existing?.durationSec ?? 0) : input.durationSec;
  const durationSec =
    Number.isFinite(durationRaw) && durationRaw > 0 ? Math.trunc(durationRaw) : 0;
  const positionRaw =
    input.positionSec === undefined ? (existing?.positionSec ?? 0) : input.positionSec;
  let positionSec = Number.isFinite(positionRaw) && positionRaw > 0 ? Math.trunc(positionRaw) : 0;
  if (durationSec > 0 && positionSec > durationSec) {
    positionSec = durationSec;
  }
  const computed = computeWatchProgress(positionSec, durationSec);
  const progressPercent =
    durationSec > 0
      ? computed.progressPercent
      : typeof input.progressPercent === 'number' && Number.isFinite(input.progressPercent)
        ? clamp(Math.round(input.progressPercent), 0, 100)
        : 0;
  const completed = computed.completed || input.completed === true;
  const watchedRaw = input.watchedAtUnix;
  const watchedAtUnix =
    typeof watchedRaw === 'number' && Number.isFinite(watchedRaw) && watchedRaw > 0
      ? Math.trunc(watchedRaw)
      : Math.floor(Date.now() / 1000);
  const title =
    (typeof input.title === 'string' ? input.title.trim() : '') || existing?.title || '';
  const coverPath =
    (typeof input.coverPath === 'string' ? input.coverPath.trim() : '') ||
    existing?.coverPath ||
    '';
  const userUid =
    (typeof input.userUid === 'string' ? input.userUid.trim() : '') ||
    existing?.userUid ||
    'guest';

  const nextItem: WatchHistoryItem = {
    userUid,
    videoId,
    episode,
    positionSec,
    durationSec,
    progressPercent,
    completed,
    title,
    coverPath,
    watchedAtUnix,
  };
  const merged = current.filter((item) => item.videoId !== videoId);
  merged.push(nextItem);
  const next = sortWatchHistory(merged).slice(0, WATCH_HISTORY_MAX_ITEMS);
  writeStorageJson(storage, next);
  return next;
}

/** Removes one entry from the local mirror and returns the updated list. */
export function removeLocalWatchHistory(
  storage: WatchHistoryStorageLike | null | undefined,
  videoId: string,
): WatchHistoryItem[];
export function removeLocalWatchHistory(
  videoId: string,
  storage?: WatchHistoryStorageLike | null,
): WatchHistoryItem[];
export function removeLocalWatchHistory(
  first: WatchHistoryStorageLike | null | undefined | string,
  second?: string | WatchHistoryStorageLike | null,
): WatchHistoryItem[] {
  let storage: WatchHistoryStorageLike | null;
  let videoId: string;
  if (typeof first === 'string') {
    videoId = first;
    storage = isStorageLike(second) || second === null ? second : getSafeWatchHistoryStorage();
  } else {
    storage = first ?? null;
    videoId = typeof second === 'string' ? second : '';
  }
  const current = readLocalWatchHistory(storage);
  if (videoId.trim() === '') {
    return current;
  }
  const next = current.filter((item) => item.videoId !== videoId.trim());
  writeStorageJson(storage, next);
  return next;
}

/** Clears the local mirror completely. */
export function clearLocalWatchHistory(
  storage: WatchHistoryStorageLike | null = getSafeWatchHistoryStorage(),
): WatchHistoryItem[] {
  if (storage) {
    writeStorageJson(storage, []);
    if (typeof storage.removeItem === 'function') {
      try {
        storage.removeItem(WATCH_HISTORY_STORAGE_KEY);
      } catch {
        // Ignore storage removal failures; the key is already overwritten.
      }
    }
  }
  return [];
}

/**
 * Merges remote and local histories by videoId, keeping the newest watchedAtUnix
 * and returning the result sorted newest-first.
 */
export function mergeWatchHistory(
  remote: readonly WatchHistoryItem[] | null | undefined,
  local: readonly WatchHistoryItem[] | null | undefined,
): WatchHistoryItem[] {
  const byVideoId = new Map<string, WatchHistoryItem>();
  const mergeOne = (item: WatchHistoryItem | null | undefined): void => {
    if (!item || typeof item !== 'object') {
      return;
    }
    const videoId = typeof item.videoId === 'string' ? item.videoId.trim() : '';
    if (videoId === '') {
      return;
    }
    const existing = byVideoId.get(videoId);
    if (!existing || item.watchedAtUnix > existing.watchedAtUnix) {
      byVideoId.set(videoId, { ...item, videoId });
    }
  };
  for (const item of remote ?? []) {
    mergeOne(item);
  }
  for (const item of local ?? []) {
    mergeOne(item);
  }
  return sortWatchHistory(Array.from(byVideoId.values()));
}

/** Groups history items into 今天 / 昨天 / 更早, omitting empty groups. */
export function groupWatchHistoryByDate(
  items: readonly WatchHistoryItem[] | null | undefined,
  nowMs: number = Date.now(),
): WatchHistoryGroup[] {
  const safeNowMs = Number.isFinite(nowMs) ? nowMs : Date.now();
  const now = new Date(safeNowMs);
  const todayStart = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime();
  const yesterdayStart = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1).getTime();
  const buckets: Record<WatchHistoryDateGroupLabel, WatchHistoryItem[]> = {
    今天: [],
    昨天: [],
    更早: [],
  };
  const sorted = sortWatchHistory(
    (items ?? []).filter(
      (item): item is WatchHistoryItem =>
        Boolean(item) && typeof item === 'object' && typeof item.videoId === 'string',
    ),
  );
  for (const item of sorted) {
    const watchedMs = item.watchedAtUnix * 1000;
    if (!Number.isFinite(watchedMs)) {
      buckets['更早'].push(item);
      continue;
    }
    if (watchedMs >= todayStart) {
      buckets['今天'].push(item);
    } else if (watchedMs >= yesterdayStart) {
      buckets['昨天'].push(item);
    } else {
      buckets['更早'].push(item);
    }
  }
  const order: WatchHistoryDateGroupLabel[] = ['今天', '昨天', '更早'];
  return order
    .filter((label) => buckets[label].length > 0)
    .map((label) => ({ label, items: buckets[label] }));
}

/** Computes a clamped 0..100 progress percent and >=95% completion flag. */
export function computeWatchProgress(positionSec: number, durationSec: number): WatchProgress {
  if (!Number.isFinite(durationSec) || durationSec <= 0) {
    return { progressPercent: 0, completed: false };
  }
  let position = Number.isFinite(positionSec) && positionSec > 0 ? positionSec : 0;
  if (position > durationSec) {
    position = durationSec;
  }
  const progressPercent = clamp(Math.round((position * 100) / durationSec), 0, 100);
  return {
    progressPercent,
    completed: progressPercent >= 95,
  };
}

function parseQueryTimeSec(value: number | string | null | undefined): number {
  if (typeof value === 'number') {
    return Number.isFinite(value) && value > 0 ? Math.floor(value) : 0;
  }
  if (typeof value === 'string') {
    const trimmed = value.trim();
    if (trimmed === '') {
      return 0;
    }
    const parsed = Number.parseFloat(trimmed);
    return Number.isFinite(parsed) && parsed > 0 ? Math.floor(parsed) : 0;
  }
  return 0;
}

/**
 * Resolves the safe resume position when entering the VOD player:
 * 1. Explicit URL `?t=` wins; 2. otherwise same episode, unfinished and >=5s
 * resumes at the saved breakpoint; completed or <10s remaining starts at 0.
 */
export function resolveResumePosition(
  queryTimeSec: number | string | null | undefined,
  historyItem: WatchHistoryResumeLike | null | undefined,
  episode: number,
): number {
  const explicit = parseQueryTimeSec(queryTimeSec);
  if (explicit > 0) {
    return explicit;
  }
  if (!historyItem) {
    return 0;
  }
  const targetEpisode = Number.isFinite(episode) && episode >= 1 ? Math.trunc(episode) : 1;
  const itemEpisode =
    typeof historyItem.episode === 'number' && Number.isFinite(historyItem.episode)
      ? Math.trunc(historyItem.episode)
      : 1;
  if (itemEpisode !== targetEpisode) {
    return 0;
  }
  if (historyItem.completed === true) {
    return 0;
  }
  const position =
    typeof historyItem.positionSec === 'number' && Number.isFinite(historyItem.positionSec)
      ? Math.trunc(historyItem.positionSec)
      : 0;
  if (position < 5) {
    return 0;
  }
  const duration =
    typeof historyItem.durationSec === 'number' && Number.isFinite(historyItem.durationSec)
      ? Math.trunc(historyItem.durationSec)
      : 0;
  if (duration > 0) {
    if (position >= duration) {
      return 0;
    }
    if (duration - position < 10) {
      return 0;
    }
  }
  return position;
}

function pad2(value: number): string {
  return String(Math.max(0, Math.floor(value))).padStart(2, '0');
}

/** Formats a watch timestamp relative to now: 刚刚 / N 分钟前 / N 小时前 / 昨天 HH:mm / MM-DD HH:mm. */
export function formatRelativeWatchTime(
  watchedAtUnix: number,
  nowMs: number = Date.now(),
): string {
  if (!Number.isFinite(watchedAtUnix) || watchedAtUnix <= 0) {
    return '';
  }
  const safeNowMs = Number.isFinite(nowMs) ? nowMs : Date.now();
  const watchedMs = watchedAtUnix * 1000;
  const now = new Date(safeNowMs);
  const todayStart = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime();
  const yesterdayStart = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1).getTime();
  if (watchedMs >= todayStart) {
    const diffSec = Math.max(0, Math.floor((safeNowMs - watchedMs) / 1000));
    if (diffSec < 60) {
      return '刚刚';
    }
    if (diffSec < 3600) {
      return `${Math.floor(diffSec / 60)} 分钟前`;
    }
    return `${Math.floor(diffSec / 3600)} 小时前`;
  }
  const watched = new Date(watchedMs);
  const clock = `${pad2(watched.getHours())}:${pad2(watched.getMinutes())}`;
  if (watchedMs >= yesterdayStart) {
    return `昨天 ${clock}`;
  }
  return `${pad2(watched.getMonth() + 1)}-${pad2(watched.getDate())} ${clock}`;
}
