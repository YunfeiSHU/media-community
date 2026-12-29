/**
 * Pure quality / ABR barrel module shared by PlayerStage, VOD and live pages
 * (decomposed into `quality/{common,vodQuality,liveQuality}.ts` in REQ-12.3).
 */

export type {
  ActiveHlsLevel,
  HlsLevelInfo,
  InitialLiveProtocolInput,
  LiveAbrQualityOptionsInput,
  LiveDerivedStreamLike,
  LivePlaybackTarget,
  LivePlaybackTargetInput,
  LiveStreamQualityMeta,
  MediaProfileLike,
  QualityOption,
} from './quality/common.ts';
export {
  formatBitrateFromBps,
  formatBitrateMbpsFromKbps,
  formatCodecLabel,
  formatResolution,
  isAutoQualityId,
  normalizeDisplayHeight,
  qualityLabelForHeight,
  resolveInitialLiveProtocol,
} from './quality/common.ts';
export type {
  ActiveQualityStatusInput,
  VodQualityOptionsInput,
} from './quality/vodQuality.ts';
export {
  buildQualityOptionsFromHlsLevels,
  buildQualityOptionsFromProfiles,
  buildVodQualityOptions,
  formatActiveQualityStatus,
  pickDefaultQualityId,
  resolveHlsLevelIndex,
  resolveProfileForQuality,
  resolveVariantPlaylistUrl,
} from './quality/vodQuality.ts';
export {
  buildLiveQualityOptions,
  resolveLivePlaybackTarget,
} from './quality/liveQuality.ts';
