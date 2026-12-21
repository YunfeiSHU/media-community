/**
 * Pure hls.js quality-switch and player-config helpers.
 *
 * Both VOD and live manual switches use `nextLevel` only so already buffered
 * segments stay usable and the player switches smoothly at the next segment
 * boundary without flushing the active buffer (BUG-001). Returning to auto
 * ABR clears `nextLevel` without touching `currentLevel`.
 */

import { isAutoQualityId } from '../lib/qualityControl.ts';

export type PlayerMode = 'live' | 'vod';

export interface HlsLevelSwitchTarget {
  currentLevel: number;
  nextLevel: number;
}

export interface HlsQualitySwitchOptions {
  mode: PlayerMode;
  qualityId: string;
  targetIndex: number;
}

export interface HlsPlayerConfigOptions {
  enableWorker: boolean;
  lowLatencyMode: boolean;
  backBufferLength: number;
  maxBufferLength?: number;
  maxMaxBufferLength?: number;
  liveSyncDurationCount?: number;
  liveMaxLatencyDurationCount?: number;
  abrEwmaFastLive?: number;
  abrEwmaSlowLive?: number;
  abrBandWidthFactor?: number;
  abrBandWidthUpFactor?: number;
  abrMaxWithRealBitrate?: boolean;
  emeEnabled?: boolean;
  drmSystems?: Record<string, { licenseUrl: string }>;
}

export const VOD_MAX_BUFFER_LENGTH_SEC = 30;
export const VOD_MAX_MAX_BUFFER_LENGTH_SEC = 60;
export const LIVE_BACK_BUFFER_LENGTH_SEC = 0;
export const LIVE_SYNC_DURATION_COUNT = 2;
export const LIVE_MAX_LATENCY_DURATION_COUNT = 4;
export const LIVE_ABR_EWMA_FAST = 2.0;
export const LIVE_ABR_EWMA_SLOW = 9.0;
export const LIVE_ABR_BANDWIDTH_FACTOR = 0.85;
export const LIVE_ABR_BANDWIDTH_UP_FACTOR = 0.65;
export const DEFAULT_CLEARKEY_LICENSE_ENDPOINT = '/drm/v1/clearkey';

export interface HlsClearKeyDrmConfig {
  enabled: boolean;
  videoId: string;
  playToken?: string;
  licenseEndpoint?: string;
}

export function buildClearKeyLicenseUrl(
  videoId: string,
  playToken: string,
  endpoint?: string,
): string {
  const base = (endpoint ?? '').trim() || DEFAULT_CLEARKEY_LICENSE_ENDPOINT;
  const query = `video_id=${encodeURIComponent(videoId)}&play_token=${encodeURIComponent(playToken)}`;
  return `${base}${base.includes('?') ? '&' : '?'}${query}`;
}

export function buildHlsPlayerConfig(
  mode: PlayerMode,
  drm?: HlsClearKeyDrmConfig | null,
): HlsPlayerConfigOptions {
  const base: HlsPlayerConfigOptions = mode === 'live' ? {
    enableWorker: true,
    lowLatencyMode: true,
    backBufferLength: LIVE_BACK_BUFFER_LENGTH_SEC,
    liveSyncDurationCount: LIVE_SYNC_DURATION_COUNT,
    liveMaxLatencyDurationCount: LIVE_MAX_LATENCY_DURATION_COUNT,
    abrEwmaFastLive: LIVE_ABR_EWMA_FAST,
    abrEwmaSlowLive: LIVE_ABR_EWMA_SLOW,
    abrBandWidthFactor: LIVE_ABR_BANDWIDTH_FACTOR,
    abrBandWidthUpFactor: LIVE_ABR_BANDWIDTH_UP_FACTOR,
    abrMaxWithRealBitrate: true,
  } : {
    enableWorker: true,
    lowLatencyMode: false,
    backBufferLength: Number.POSITIVE_INFINITY,
    maxBufferLength: VOD_MAX_BUFFER_LENGTH_SEC,
    maxMaxBufferLength: VOD_MAX_MAX_BUFFER_LENGTH_SEC,
  };
  const videoId = (drm?.videoId ?? '').trim();
  const playToken = (drm?.playToken ?? '').trim();
  if (mode === 'vod' && drm?.enabled === true && videoId !== '' && playToken !== '') {
    return {
      ...base,
      emeEnabled: true,
      drmSystems: {
        'org.w3.clearkey': {
          licenseUrl: buildClearKeyLicenseUrl(videoId, playToken, drm.licenseEndpoint),
        },
      },
    };
  }
  return {
    ...base,
    emeEnabled: false,
  };
}

export function applyHlsQualitySwitch(
  target: HlsLevelSwitchTarget,
  options: HlsQualitySwitchOptions,
): boolean {
  const { qualityId, targetIndex } = options;
  const rawQuality = (qualityId ?? '').trim();
  const auto = rawQuality === '' || isAutoQualityId(rawQuality);
  if (auto) {
    // Only clear the next-level override; keep currentLevel untouched so the
    // existing buffer is not flushed on returning to auto ABR.
    target.nextLevel = -1;
    return true;
  }
  if (!Number.isFinite(targetIndex) || targetIndex < 0) {
    return false;
  }
  // Smooth switch at the next segment boundary without flushing the active
  // buffer, for both VOD and low-latency live playback.
  target.nextLevel = targetIndex;
  return true;
}
