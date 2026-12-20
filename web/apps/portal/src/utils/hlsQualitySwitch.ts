/**
 * Pure hls.js quality-switch and player-config helpers.
 *
 * VOD manual switches use `nextLevel` only so already buffered segments stay
 * usable and the player switches smoothly at the next segment boundary
 * (BUG-001). Live playback keeps immediate `currentLevel` switching to
 * preserve low-latency quality changes.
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
  emeEnabled?: boolean;
  drmSystems?: Record<string, { licenseUrl: string }>;
}

export const VOD_MAX_BUFFER_LENGTH_SEC = 30;
export const VOD_MAX_MAX_BUFFER_LENGTH_SEC = 60;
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
    backBufferLength: 90,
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
  const { mode, qualityId, targetIndex } = options;
  const rawQuality = (qualityId ?? '').trim();
  const auto = rawQuality === '' || isAutoQualityId(rawQuality);
  if (auto) {
    if (mode === 'vod') {
      // Only clear the next-level override; keep currentLevel untouched so the
      // existing buffer is not flushed on returning to auto ABR.
      target.nextLevel = -1;
      return true;
    }
    target.nextLevel = -1;
    target.currentLevel = -1;
    return true;
  }
  if (!Number.isFinite(targetIndex) || targetIndex < 0) {
    return false;
  }
  if (mode === 'vod') {
    // Smooth VOD switch at the next segment boundary without dropping buffer.
    target.nextLevel = targetIndex;
    return true;
  }
  // Live mode keeps immediate switching for low-latency manual changes.
  target.currentLevel = targetIndex;
  target.nextLevel = targetIndex;
  return true;
}
