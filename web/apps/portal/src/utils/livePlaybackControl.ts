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
