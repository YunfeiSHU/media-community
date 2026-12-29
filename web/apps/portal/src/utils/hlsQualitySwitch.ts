/**
 * Re-export of `@media/player-sdk` HLS quality-switch & ClearKey config helpers
 * (REQ-12.3 single source of truth).
 */

export type {
  HlsClearKeyDrmConfig,
  HlsLevelSwitchTarget,
  HlsPlayerConfigOptions,
  HlsPlayerMode as PlayerMode,
  HlsQualitySwitchOptions,
} from '../../../../packages/player-sdk/src/hls-quality.ts';
export {
  DEFAULT_CLEARKEY_LICENSE_ENDPOINT,
  LIVE_ABR_BANDWIDTH_FACTOR,
  LIVE_ABR_BANDWIDTH_UP_FACTOR,
  LIVE_ABR_EWMA_FAST,
  LIVE_ABR_EWMA_SLOW,
  LIVE_BACK_BUFFER_LENGTH_SEC,
  LIVE_MAX_LATENCY_DURATION_COUNT,
  LIVE_SYNC_DURATION_COUNT,
  VOD_MAX_BUFFER_LENGTH_SEC,
  VOD_MAX_MAX_BUFFER_LENGTH_SEC,
  applyHlsQualitySwitch,
  buildClearKeyLicenseUrl,
  buildHlsPlayerConfig,
} from '../../../../packages/player-sdk/src/hls-quality.ts';
