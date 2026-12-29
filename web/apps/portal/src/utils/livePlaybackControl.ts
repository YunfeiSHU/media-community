/**
 * Re-export of `@media/player-sdk` live pause/resume & edge-catchup helpers
 * (REQ-12.3 single source of truth).
 */

export type {
  LiveHlsInstanceLike,
  LiveHlsResumeEvents,
  LiveMpegtsPlayerLike,
  LivePlaybackVideoLike,
  PauseLivePlaybackOptions,
  PauseLivePlaybackResult,
  PlaybackMode,
  PlaybackRangeListLike,
  ResumeLivePlaybackOptions,
  ResumeLivePlaybackResult,
  ResyncLiveHlsToEdgeOptions,
} from '../../../../packages/player-sdk/src/live-edge.ts';
export {
  DEFAULT_LIVE_HLS_RESUME_EVENTS,
  LIVE_FLV_BUFFERED_TAIL_OFFSET_SEC,
  LIVE_HLS_RESYNC_THRESHOLD_SEC,
  LIVE_HLS_SEEKABLE_START_TOLERANCE_SEC,
  LIVE_HLS_SEEKABLE_TAIL_OFFSET_SEC,
  LIVE_HLS_STALE_THRESHOLD_SEC,
  isLiveHlsPlaybackStale,
  pauseLivePlayback,
  resumeLivePlayback,
  resyncLiveHlsToEdge,
  resolveLiveFlvSeekTarget,
  resolveLiveHlsSeekTarget,
} from '../../../../packages/player-sdk/src/live-edge.ts';
