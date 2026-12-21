/**
 * Pure Strategy C live ABR state helpers shared by LiveRoomPage and unit tests.
 *
 * Strategy C keeps room entry on original FLV (zero transcode) and lazily wakes
 * on-demand MOT transcoding only when a viewer selects a derived rendition or
 * HLS. Only derived/HLS viewers keep the transcode process alive.
 */

import { isAutoQualityId } from './qualityControl.ts';

export const LIVE_ABR_DERIVED_POLL_INTERVAL_MS = 1000;
export const LIVE_ABR_DERIVED_POLL_TIMEOUT_MS = 15000;
export const LIVE_ABR_RENEW_INTERVAL_MS = 30000;
export const LIVE_ABR_DERIVED_QUALITIES = ['720p', '480p', '360p'] as const;

export type LiveDerivedQualityId = (typeof LIVE_ABR_DERIVED_QUALITIES)[number];
export type LiveProtocol = 'flv' | 'hls';

export function normalizeLiveDerivedQualityId(
  qualityId: string | null | undefined,
): LiveDerivedQualityId | '' {
  const raw = (qualityId ?? '').trim().toLowerCase().replace(/^_+/, '');
  if (raw === '') {
    return '';
  }
  const heightMatch = /^(\d{3,4})p?(?:$|[_-])/.exec(raw);
  const height = heightMatch ? Number(heightMatch[1]) : Number.NaN;
  if (height === 720) {
    return '720p';
  }
  if (height === 480) {
    return '480p';
  }
  if (height === 360) {
    return '360p';
  }
  return '';
}

export function isLiveDerivedQualityReady(
  activeDerivedQualities: readonly string[] | null | undefined,
  qualityId: string | null | undefined,
): boolean {
  const target = normalizeLiveDerivedQualityId(qualityId);
  if (target === '') {
    return false;
  }
  return (activeDerivedQualities ?? []).some(
    (quality) => normalizeLiveDerivedQualityId(quality) === target,
  );
}

export type LiveQualitySelectionAction =
  | 'origin'
  | 'auto'
  | 'generic'
  | 'flv-derived-ready'
  | 'flv-derived-pending'
  | 'hls-quality';

export interface LiveQualitySelectionPlan {
  action: LiveQualitySelectionAction;
  qualityId: string;
  derivedQuality: LiveDerivedQualityId | '';
  shouldEnsure: boolean;
  waitForDerived: boolean;
  fallbackToHlsOnTimeout: boolean;
}

export interface LiveQualitySelectionInput {
  qualityId: string;
  effectiveProtocol: LiveProtocol;
  activeDerivedQualities?: readonly string[] | null;
  abrMasterHlsUrl?: string | null;
}

/**
 * Plans what clicking a live quality option should do.
 *
 * In FLV mode a manual derived rung either switches directly to the active
 * low-latency FLV substream (and renews) or waits on origin while waking
 * on-demand transcoding; it never immediately forces an HLS hop.
 */
export function planLiveQualitySelection(
  input: LiveQualitySelectionInput,
): LiveQualitySelectionPlan {
  const raw = typeof input.qualityId === 'string' ? input.qualityId.trim() : '';
  const normalized = raw.toLowerCase();
  const hasMaster = (input.abrMasterHlsUrl ?? '').trim() !== '';
  if (normalized === 'origin') {
    return {
      action: 'origin',
      qualityId: raw,
      derivedQuality: '',
      shouldEnsure: false,
      waitForDerived: false,
      fallbackToHlsOnTimeout: false,
    };
  }
  if (isAutoQualityId(raw)) {
    return {
      action: 'auto',
      qualityId: raw,
      derivedQuality: '',
      shouldEnsure: hasMaster,
      waitForDerived: false,
      fallbackToHlsOnTimeout: false,
    };
  }
  const derivedQuality = normalizeLiveDerivedQualityId(raw);
  if (derivedQuality === '') {
    return {
      action: 'generic',
      qualityId: raw,
      derivedQuality: '',
      shouldEnsure: false,
      waitForDerived: false,
      fallbackToHlsOnTimeout: false,
    };
  }
  if (input.effectiveProtocol === 'hls') {
    return {
      action: 'hls-quality',
      qualityId: raw,
      derivedQuality,
      shouldEnsure: true,
      waitForDerived: false,
      fallbackToHlsOnTimeout: false,
    };
  }
  if (isLiveDerivedQualityReady(input.activeDerivedQualities, derivedQuality)) {
    return {
      action: 'flv-derived-ready',
      qualityId: raw,
      derivedQuality,
      shouldEnsure: true,
      waitForDerived: false,
      fallbackToHlsOnTimeout: false,
    };
  }
  return {
    action: 'flv-derived-pending',
    qualityId: raw,
    derivedQuality,
    shouldEnsure: true,
    waitForDerived: true,
    fallbackToHlsOnTimeout: hasMaster,
  };
}

export interface LiveAbrRenewalInput {
  isRoomLive: boolean;
  effectiveProtocol: LiveProtocol;
  qualityId: string;
  pendingDerivedQuality?: string | null;
}

/**
 * Keepalive renews only while consuming HLS, a non-origin rendition, or while
 * waiting for a derived rendition. Origin FLV immediately stops renewal.
 */
export function shouldRenewLiveAbr(input: LiveAbrRenewalInput): boolean {
  if (!input.isRoomLive) {
    return false;
  }
  if (input.effectiveProtocol === 'hls') {
    return true;
  }
  if (
    typeof input.pendingDerivedQuality === 'string' &&
    input.pendingDerivedQuality.trim() !== '' &&
    normalizeLiveDerivedQualityId(input.pendingDerivedQuality) !== ''
  ) {
    return true;
  }
  const quality = (input.qualityId ?? '').trim().toLowerCase();
  return quality !== '' && quality !== 'origin';
}

export interface HlsMasterRefreshInput {
  effectiveProtocol: LiveProtocol;
  hlsLevelCount: number;
  hasDerivedStreams: boolean;
}

/**
 * During HLS cold start hls.js may parse only the origin single variant before
 * MOT derivatives appear. Refresh the master playlist once derivatives land so
 * multi-quality becomes smoothly available.
 */
export function shouldRefreshHlsMaster(input: HlsMasterRefreshInput): boolean {
  return (
    input.effectiveProtocol === 'hls' &&
    input.hlsLevelCount === 1 &&
    input.hasDerivedStreams
  );
}

export type DerivedPollOutcome = 'switch-flv' | 'fallback-hls' | 'keep-origin' | 'wait';

export function resolveDerivedPollOutcome(input: {
  ready: boolean;
  timedOut: boolean;
  hasAbrMaster: boolean;
}): DerivedPollOutcome {
  if (input.ready) {
    return 'switch-flv';
  }
  if (!input.timedOut) {
    return 'wait';
  }
  return input.hasAbrMaster ? 'fallback-hls' : 'keep-origin';
}
