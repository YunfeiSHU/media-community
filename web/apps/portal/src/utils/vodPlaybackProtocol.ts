/**
 * Pure helpers for VOD playback protocol selection and Shaka Player (DASH +
 * ClearKey EME) integration.
 *
 * Kept free of DOM / React / `shaka-player` runtime imports so the selection
 * matrix, ClearKey config builder and variant-track mapper can be unit tested
 * under `node --test`.
 */

import { buildClearKeyLicenseUrl } from './hlsQualitySwitch.ts';
import type { HlsClearKeyDrmConfig } from './hlsQualitySwitch.ts';
import type { HlsLevelInfo } from '../lib/qualityControl.ts';
import { normalizeDisplayHeight } from '../lib/qualityControl.ts';

export type VodPlaybackStreamType = 'dash' | 'hls';

export interface VodPlaybackSourceInput {
  dashUrl?: string | null;
  hlsUrl?: string | null;
  shakaSupported?: boolean;
  preferNativeHls?: boolean;
}

export interface VodPlaybackSource {
  streamType: VodPlaybackStreamType;
  url: string;
}

/**
 * Selects the VOD playback protocol:
 * - Safari / iOS native HLS prefers `.m3u8` directly;
 * - MSE-capable browsers prefer DASH (Shaka Player) when `.mpd` is available;
 * - otherwise fall back to HLS, finally an empty HLS source.
 */
export function selectVodPlaybackSource(
  input: VodPlaybackSourceInput,
): VodPlaybackSource {
  const dashUrl = typeof input.dashUrl === 'string' ? input.dashUrl.trim() : '';
  const hlsUrl = typeof input.hlsUrl === 'string' ? input.hlsUrl.trim() : '';

  if (input.preferNativeHls === true && hlsUrl !== '') {
    return { streamType: 'hls', url: hlsUrl };
  }
  if (input.shakaSupported === true && dashUrl !== '') {
    return { streamType: 'dash', url: dashUrl };
  }
  if (hlsUrl !== '') {
    return { streamType: 'hls', url: hlsUrl };
  }
  return { streamType: 'hls', url: '' };
}

export const SHAKA_CLEARKEY_KEY_SYSTEM = 'org.w3.clearkey';

export interface ShakaClearKeyConfig {
  enabled: boolean;
  keySystem: typeof SHAKA_CLEARKEY_KEY_SYSTEM;
  licenseUrl: string;
  headers: Record<string, string>;
  videoId: string;
  playToken: string;
}

/**
 * Builds the Shaka ClearKey license URL and request headers compatible with
 * the local `drm-license` HTTP contract (`/drm/v1/clearkey`).
 */
export function buildShakaClearKeyConfig(
  drmConfig?: HlsClearKeyDrmConfig | null,
): ShakaClearKeyConfig {
  const enabled = drmConfig?.enabled === true;
  const videoId = typeof drmConfig?.videoId === 'string' ? drmConfig.videoId.trim() : '';
  const playToken =
    typeof drmConfig?.playToken === 'string' ? drmConfig.playToken.trim() : '';
  const headers: Record<string, string> = {};
  if (enabled) {
    if (videoId !== '') {
      headers['X-Video-ID'] = videoId;
    }
    if (playToken !== '') {
      headers['X-Play-Token'] = playToken;
    }
  }
  const licenseUrl =
    enabled && videoId !== '' && playToken !== ''
      ? buildClearKeyLicenseUrl(videoId, playToken, drmConfig?.licenseEndpoint)
      : '';
  return {
    enabled,
    keySystem: SHAKA_CLEARKEY_KEY_SYSTEM,
    licenseUrl,
    headers,
    videoId,
    playToken,
  };
}

export interface ShakaVariantTrackLike {
  id?: number;
  active?: boolean;
  height?: number | null;
  width?: number | null;
  bandwidth?: number;
  videoBandwidth?: number | null;
  audioBandwidth?: number | null;
  videoCodec?: string | null;
  codecs?: string | null;
  label?: string | null;
  videoLabel?: string | null;
}

function finitePositive(value: number | null | undefined): number {
  return typeof value === 'number' && Number.isFinite(value) && value > 0 ? value : 0;
}

function trackBandwidth(track: ShakaVariantTrackLike): number {
  const bandwidth = finitePositive(track.bandwidth);
  if (bandwidth > 0) {
    return Math.round(bandwidth);
  }
  const video = finitePositive(track.videoBandwidth);
  const audio = finitePositive(track.audioBandwidth);
  return Math.round(video + audio);
}

function trackVideoCodec(track: ShakaVariantTrackLike): string {
  const direct = typeof track.videoCodec === 'string' ? track.videoCodec.trim() : '';
  if (direct !== '') {
    return direct;
  }
  const codecs = typeof track.codecs === 'string' ? track.codecs.trim() : '';
  if (codecs === '') {
    return '';
  }
  return (codecs.split(',')[0] ?? '').trim();
}

/**
 * Maps Shaka `VariantTrack[]` into the unified `HlsLevelInfo[]` shape used by
 * the quality menu. Variants are sorted high-to-low, deduplicated by
 * height/bandwidth and keep a stable `trackId` + `levelIndex` so manual
 * switching can resolve the matching Shaka track.
 */
export function mapShakaVariantTracksToLevels(
  tracks: readonly ShakaVariantTrackLike[] | null | undefined,
): HlsLevelInfo[] {
  const mapped = (tracks ?? [])
    .map((track, sourceIndex) => ({ track, sourceIndex }))
    .filter(({ track }) => Boolean(track))
    .map(({ track, sourceIndex }) => {
      const height = normalizeDisplayHeight(track.height ?? 0);
      const width = Math.round(finitePositive(track.width));
      const bitrate = trackBandwidth(track);
      const rawId = track.id;
      const trackId =
        typeof rawId === 'number' && Number.isFinite(rawId) ? rawId : sourceIndex;
      const name = (
        (typeof track.label === 'string' ? track.label : '') ||
        (typeof track.videoLabel === 'string' ? track.videoLabel : '')
      ).trim();
      return {
        sourceIndex,
        trackId,
        height,
        width,
        bitrate,
        videoCodec: trackVideoCodec(track),
        name,
      };
    })
    .filter((level) => level.height > 0 || level.bitrate > 0)
    .sort(
      (left, right) =>
        right.height - left.height ||
        right.bitrate - left.bitrate ||
        left.sourceIndex - right.sourceIndex,
    );

  const seen = new Set<string>();
  const levels: HlsLevelInfo[] = [];
  for (const level of mapped) {
    const key = `${level.height}:${level.bitrate}`;
    if (seen.has(key)) {
      continue;
    }
    seen.add(key);
    levels.push({
      levelIndex: levels.length,
      trackId: level.trackId,
      height: level.height,
      width: level.width,
      bitrate: level.bitrate,
      videoCodec: level.videoCodec,
      name: level.name,
    });
  }
  return levels;
}

export interface ShakaStartTimeInput {
  pendingResumeTime?: number | null;
  initialPositionSec?: number | null;
  initialSeekApplied?: boolean;
}

export interface ShakaStartTimeResolution {
  startTime?: number;
  source: 'pending' | 'initial' | 'none';
}

function positiveFiniteNumber(value: number | null | undefined): number | null {
  return typeof value === 'number' && Number.isFinite(value) && value > 0
    ? value
    : null;
}

/**
 * Resolves the initial playback position to pass to `Shaka Player.load(src,
 * startTime)`. Pending resume (e.g. CDN line switch while remembering the
 * current position) takes priority over the one-shot initial resume position.
 */
export function resolveShakaStartTime(
  input: ShakaStartTimeInput,
): ShakaStartTimeResolution {
  const pending = positiveFiniteNumber(input?.pendingResumeTime);
  if (pending !== null) {
    return { startTime: pending, source: 'pending' };
  }
  if (input?.initialSeekApplied !== true) {
    const initial = positiveFiniteNumber(input?.initialPositionSec);
    if (initial !== null) {
      return { startTime: initial, source: 'initial' };
    }
  }
  return { startTime: undefined, source: 'none' };
}
