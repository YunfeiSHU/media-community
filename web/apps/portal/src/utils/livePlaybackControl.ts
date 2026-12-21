/**
 * Pure live pause/resume playback control helpers.
 *
 * Live pause releases stale stream fetching/buffers so resume jumps back to
 * the latest live edge; VOD pause/resume stays untouched and keeps playing
 * from the paused position. Kept free of DOM / hls.js / mpegts.js runtime
 * imports so `node --test` can drive fake media/player objects.
 */

export type PlaybackMode = 'live' | 'vod';

export interface PlaybackRangeListLike {
  readonly length: number;
  start?(index: number): number;
  end(index: number): number;
}

export interface LivePlaybackVideoLike {
  currentTime: number;
  buffered: PlaybackRangeListLike;
  seekable?: PlaybackRangeListLike;
  pause(): void;
  play(): void | Promise<void>;
  addEventListener?(type: string, listener: (...args: unknown[]) => void): void;
  removeEventListener?(type: string, listener: (...args: unknown[]) => void): void;
}

export interface LiveHlsInstanceLike {
  liveSyncPosition?: number | null;
  currentLevel?: number;
  nextLevel?: number;
  stopLoad(): void;
  startLoad(startPosition?: number): void;
  on?(event: string, listener: (...args: unknown[]) => void): void;
  off?(event: string, listener: (...args: unknown[]) => void): void;
}

export interface LiveMpegtsPlayerLike {
  unload(): void;
  load(): void;
}

export interface LiveHlsResumeEvents {
  fragBuffered: string;
  levelUpdated: string;
}

export const DEFAULT_LIVE_HLS_RESUME_EVENTS: LiveHlsResumeEvents = {
  fragBuffered: 'hlsFragBuffered',
  levelUpdated: 'hlsLevelUpdated',
};

export const LIVE_HLS_SEEKABLE_TAIL_OFFSET_SEC = 0.5;
export const LIVE_FLV_BUFFERED_TAIL_OFFSET_SEC = 0.3;
export const LIVE_HLS_RESYNC_THRESHOLD_SEC = 2.5;
export const LIVE_HLS_STALE_THRESHOLD_SEC = 6;
export const LIVE_HLS_SEEKABLE_START_TOLERANCE_SEC = 0.25;

function positiveFiniteSeconds(value: unknown): number | null {
  return typeof value === 'number' && Number.isFinite(value) && value > 0
    ? value
    : null;
}

function normalizedOffset(value: unknown, fallback: number): number {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0
    ? value
    : fallback;
}

/**
 * Picks the latest live edge for HLS resume: prefer hls.js
 * `liveSyncPosition`, otherwise fall back to `seekable.end(last) - 0.5s`.
 */
export function resolveLiveHlsSeekTarget(
  video: Pick<LivePlaybackVideoLike, 'seekable'> | null | undefined,
  liveSyncPosition?: number | null,
  fallbackOffsetSec: number = LIVE_HLS_SEEKABLE_TAIL_OFFSET_SEC,
): number | null {
  const syncPosition = positiveFiniteSeconds(liveSyncPosition);
  if (syncPosition !== null) {
    return syncPosition;
  }
  const seekable = video?.seekable;
  if (!seekable || seekable.length <= 0) {
    return null;
  }
  const offset = normalizedOffset(fallbackOffsetSec, LIVE_HLS_SEEKABLE_TAIL_OFFSET_SEC);
  try {
    const end = seekable.end(seekable.length - 1);
    if (!Number.isFinite(end)) {
      return null;
    }
    return Math.max(0, end - offset);
  } catch {
    return null;
  }
}

/**
 * Returns true when live HLS playback has fallen off the live edge:
 * - `video.currentTime` lags `liveSyncPosition` by more than `thresholdSec`
 *   (defaults to 6s); or
 * - `video.seekable` is non-empty and `video.currentTime` fell before
 *   `seekable.start(0) - 0.25s`.
 */
export function isLiveHlsPlaybackStale(
  video: Pick<LivePlaybackVideoLike, 'currentTime' | 'seekable'> | null | undefined,
  liveSyncPosition?: number | null,
  thresholdSec: number = LIVE_HLS_STALE_THRESHOLD_SEC,
): boolean {
  if (!video) {
    return false;
  }
  const currentTime =
    typeof video.currentTime === 'number' && Number.isFinite(video.currentTime)
      ? video.currentTime
      : 0;
  const syncPosition = positiveFiniteSeconds(liveSyncPosition);
  if (syncPosition !== null) {
    const threshold = normalizedOffset(thresholdSec, LIVE_HLS_STALE_THRESHOLD_SEC);
    if (syncPosition - currentTime > threshold) {
      return true;
    }
  }
  const seekable = video.seekable;
  if (!seekable || seekable.length <= 0) {
    return false;
  }
  try {
    if (typeof seekable.start !== 'function') {
      return false;
    }
    const start = seekable.start(0);
    if (
      typeof start === 'number' &&
      Number.isFinite(start) &&
      currentTime < start - LIVE_HLS_SEEKABLE_START_TOLERANCE_SEC
    ) {
      return true;
    }
  } catch {
    return false;
  }
  return false;
}

/**
 * Picks the latest buffered FLV position: `buffered.end(last) - 0.3s`.
 */
export function resolveLiveFlvSeekTarget(
  video: Pick<LivePlaybackVideoLike, 'buffered'> | null | undefined,
  fallbackOffsetSec: number = LIVE_FLV_BUFFERED_TAIL_OFFSET_SEC,
): number | null {
  const buffered = video?.buffered;
  if (!buffered || buffered.length <= 0) {
    return null;
  }
  const offset = normalizedOffset(fallbackOffsetSec, LIVE_FLV_BUFFERED_TAIL_OFFSET_SEC);
  try {
    const end = buffered.end(buffered.length - 1);
    if (!Number.isFinite(end) || end <= 0) {
      return null;
    }
    return Math.max(0, end - offset);
  } catch {
    return null;
  }
}

function applySeek(video: LivePlaybackVideoLike, target: number | null): number | null {
  if (target === null || !Number.isFinite(target) || target < 0) {
    return null;
  }
  try {
    video.currentTime = target;
    return target;
  } catch {
    return null;
  }
}

function safePlay(video: LivePlaybackVideoLike): void {
  try {
    const attempt = video.play();
    if (attempt && typeof (attempt as Promise<void>).catch === 'function') {
      (attempt as Promise<void>).catch(() => undefined);
    }
  } catch {
    // Autoplay rejection is handled by the caller's policy fallback.
  }
}

export interface PauseLivePlaybackOptions {
  mode?: PlaybackMode;
  video: LivePlaybackVideoLike | null;
  hls?: LiveHlsInstanceLike | null;
  flvPlayer?: LiveMpegtsPlayerLike | null;
}

export interface PauseLivePlaybackResult {
  wasLivePaused: boolean;
  pausedVideo: boolean;
  stoppedHlsLoad: boolean;
  unloadedFlv: boolean;
}

/**
 * Pauses playback. In live mode it also stops HLS loading and unloads the FLV
 * player so stale segments/buffers cannot accumulate while paused. In VOD mode
 * it only pauses the `<video>` element (no stream side effects).
 */
export function pauseLivePlayback(
  options: PauseLivePlaybackOptions,
): PauseLivePlaybackResult {
  const mode = options.mode ?? 'live';
  const result: PauseLivePlaybackResult = {
    wasLivePaused: false,
    pausedVideo: false,
    stoppedHlsLoad: false,
    unloadedFlv: false,
  };
  const video = options.video;
  if (video) {
    try {
      video.pause();
      result.pausedVideo = true;
    } catch {
      // Ignore pause errors.
    }
  }
  if (mode !== 'live' || !video) {
    return result;
  }
  result.wasLivePaused = true;
  if (options.hls) {
    try {
      options.hls.stopLoad();
      result.stoppedHlsLoad = true;
    } catch {
      // Ignore stopLoad errors while tearing down.
    }
  }
  if (options.flvPlayer) {
    try {
      options.flvPlayer.unload();
      result.unloadedFlv = true;
    } catch {
      // Ignore unload errors while tearing down.
    }
  }
  return result;
}

export interface ResumeLivePlaybackOptions {
  mode?: PlaybackMode;
  wasLivePaused: boolean;
  video: LivePlaybackVideoLike | null;
  hls?: LiveHlsInstanceLike | null;
  flvPlayer?: LiveMpegtsPlayerLike | null;
  events?: Partial<LiveHlsResumeEvents>;
  resyncThresholdSec?: number;
  hlsSeekableTailOffsetSec?: number;
  flvBufferedTailOffsetSec?: number;
}

export interface ResumeLivePlaybackResult {
  resumed: boolean;
  protocol: 'hls' | 'flv' | null;
  seekTarget: number | null;
  startedHlsLoad: boolean;
  reloadedFlv: boolean;
  dispose: () => void;
}

/**
 * Resumes live playback after a live pause:
 * - HLS: `startLoad(-1)`, seek to the live edge, re-seek on the next
 *   FRAG_BUFFERED / LEVEL_UPDATED if still >2.5s behind `liveSyncPosition`.
 * - FLV: `mpegtsPlayer.load()`, seek to `buffered.end(last) - 0.3s` on
 *   `loadeddata` / `canplay`.
 * VOD / non-paused calls are a no-op (caller resumes VOD from pause position).
 */
export function resumeLivePlayback(
  options: ResumeLivePlaybackOptions,
): ResumeLivePlaybackResult {
  const noop = (): void => undefined;
  const mode = options.mode ?? 'live';
  const base: ResumeLivePlaybackResult = {
    resumed: false,
    protocol: null,
    seekTarget: null,
    startedHlsLoad: false,
    reloadedFlv: false,
    dispose: noop,
  };
  if (mode !== 'live' || !options.wasLivePaused) {
    return base;
  }
  const video = options.video;
  if (!video) {
    return base;
  }
  const resyncThreshold = normalizedOffset(
    options.resyncThresholdSec,
    LIVE_HLS_RESYNC_THRESHOLD_SEC,
  );

  const hls = options.hls;
  if (hls) {
    let started = false;
    try {
      hls.startLoad(-1);
      started = true;
    } catch {
      // Keep going: startLoad failure should not block seek/cleanup.
    }
    const seekTarget = applySeek(
      video,
      resolveLiveHlsSeekTarget(
        video,
        hls.liveSyncPosition,
        options.hlsSeekableTailOffsetSec,
      ),
    );
    const events: LiveHlsResumeEvents = {
      ...DEFAULT_LIVE_HLS_RESUME_EVENTS,
      ...(options.events ?? {}),
    };
    let disposed = false;
    let dispose = (): void => {
      disposed = true;
    };
    const cleanups: Array<() => void> = [];
    const onResumeEvent = (): void => {
      if (disposed) {
        return;
      }
      const syncPosition = positiveFiniteSeconds(hls.liveSyncPosition);
      if (syncPosition === null) {
        return;
      }
      const current = Number.isFinite(video.currentTime) ? video.currentTime : 0;
      if (syncPosition - current > resyncThreshold) {
        applySeek(video, syncPosition);
      }
      dispose();
    };
    if (typeof hls.on === 'function') {
      hls.on(events.fragBuffered, onResumeEvent);
      hls.on(events.levelUpdated, onResumeEvent);
      cleanups.push(() => {
        try {
          hls.off?.(events.fragBuffered, onResumeEvent);
        } catch {
          // Ignore listener cleanup errors.
        }
        try {
          hls.off?.(events.levelUpdated, onResumeEvent);
        } catch {
          // Ignore listener cleanup errors.
        }
      });
    }
    dispose = (): void => {
      if (disposed) {
        return;
      }
      disposed = true;
      while (cleanups.length > 0) {
        const cleanup = cleanups.pop();
        cleanup?.();
      }
    };
    safePlay(video);
    return {
      resumed: true,
      protocol: 'hls',
      seekTarget,
      startedHlsLoad: started,
      reloadedFlv: false,
      dispose,
    };
  }

  const flvPlayer = options.flvPlayer;
  if (flvPlayer) {
    let reloaded = false;
    try {
      flvPlayer.load();
      reloaded = true;
    } catch {
      // Keep going: reload failure should not block listener cleanup.
    }
    let disposed = false;
    let dispose = (): void => {
      disposed = true;
    };
    const cleanups: Array<() => void> = [];
    const onFlvReady = (): void => {
      if (disposed) {
        return;
      }
      const target = resolveLiveFlvSeekTarget(
        video,
        options.flvBufferedTailOffsetSec,
      );
      if (target === null) {
        return;
      }
      applySeek(video, target);
      safePlay(video);
      dispose();
    };
    if (typeof video.addEventListener === 'function') {
      video.addEventListener('loadeddata', onFlvReady);
      video.addEventListener('canplay', onFlvReady);
      cleanups.push(() => {
        try {
          video.removeEventListener?.('loadeddata', onFlvReady);
        } catch {
          // Ignore listener cleanup errors.
        }
        try {
          video.removeEventListener?.('canplay', onFlvReady);
        } catch {
          // Ignore listener cleanup errors.
        }
      });
    }
    dispose = (): void => {
      if (disposed) {
        return;
      }
      disposed = true;
      while (cleanups.length > 0) {
        const cleanup = cleanups.pop();
        cleanup?.();
      }
    };
    return {
      resumed: true,
      protocol: 'flv',
      seekTarget: null,
      startedHlsLoad: false,
      reloadedFlv: reloaded,
      dispose,
    };
  }
  return base;
}

export interface ResyncLiveHlsToEdgeOptions {
  video: LivePlaybackVideoLike;
  hls: LiveHlsInstanceLike;
  /** Explicit level index to force, or -1 for auto ABR. Omit to keep levels unchanged. */
  targetLevel?: number | null;
  events?: Partial<LiveHlsResumeEvents>;
  hlsSeekableTailOffsetSec?: number;
}

/**
 * Force-resyncs live HLS playback to the latest live slice. Used both after a
 * stall recovery and as the quality-switch watchdog fallback when a smooth
 * `nextLevel` switch cannot land (e.g. origin vs derived PTS/sequence reset):
 * 1. `stopLoad()` -> optionally pin `currentLevel`/`nextLevel` -> `startLoad(-1)`;
 * 2. immediately seek `<video>` to `liveSyncPosition` (or `seekable.end - 0.5s`)
 *    and call `play()`;
 * 3. listen once for `LEVEL_UPDATED` / `FRAG_BUFFERED`, recalibrate to the newest
 *    live edge, play again, and clean up.
 *
 * Returns a `dispose()` cleanup function for aborted switches/unmounts.
 */
export function resyncLiveHlsToEdge(
  options: ResyncLiveHlsToEdgeOptions,
): () => void {
  const noop = (): void => undefined;
  const video = options?.video;
  const hls = options?.hls;
  if (!video || !hls) {
    return noop;
  }
  try {
    hls.stopLoad();
  } catch {
    // Continue: stopLoad failure must not block forced level/seek recovery.
  }
  const targetLevel = options.targetLevel;
  if (typeof targetLevel === 'number' && Number.isFinite(targetLevel)) {
    try {
      hls.currentLevel = targetLevel;
      hls.nextLevel = targetLevel;
    } catch {
      // Ignore level assignment errors while tearing down.
    }
  }
  try {
    hls.startLoad(-1);
  } catch {
    // Ignore startLoad errors; seek may still recover playback.
  }

  const seekToEdge = (): void => {
    const target = resolveLiveHlsSeekTarget(
      video,
      hls.liveSyncPosition,
      options.hlsSeekableTailOffsetSec,
    );
    applySeek(video, target);
    safePlay(video);
  };
  seekToEdge();

  const events: LiveHlsResumeEvents = {
    ...DEFAULT_LIVE_HLS_RESUME_EVENTS,
    ...(options.events ?? {}),
  };
  let disposed = false;
  const cleanups: Array<() => void> = [];
  let dispose = (): void => {
    disposed = true;
  };
  const onResyncEvent = (): void => {
    if (disposed) {
      return;
    }
    seekToEdge();
    dispose();
  };
  if (typeof hls.on === 'function') {
    hls.on(events.levelUpdated, onResyncEvent);
    hls.on(events.fragBuffered, onResyncEvent);
    cleanups.push(() => {
      try {
        hls.off?.(events.levelUpdated, onResyncEvent);
      } catch {
        // Ignore listener cleanup errors.
      }
      try {
        hls.off?.(events.fragBuffered, onResyncEvent);
      } catch {
        // Ignore listener cleanup errors.
      }
    });
  }
  dispose = (): void => {
    if (disposed) {
      return;
    }
    disposed = true;
    while (cleanups.length > 0) {
      const cleanup = cleanups.pop();
      cleanup?.();
    }
  };
  return dispose;
}
