/**
 * Pure quality / ABR helpers shared by PlayerStage, VOD and live pages.
 *
 * Kept free of DOM / React / hls.js runtime imports so the quality option
 * builders and hls.js level matchers can be tested under `node --test`.
 */

import {
  normalizeLiveMasterHlsUrl,
  resolveLiveQualityFlvUrl,
  resolveMinioAssetUrl,
} from './streamUrl.ts';

export interface QualityOption {
  id: string;
  label: string;
  detail?: string;
}

export interface HlsLevelInfo {
  levelIndex: number;
  height: number;
  width: number;
  bitrate: number;
  videoCodec?: string;
  name?: string;
  /** Stable player-native track id (e.g. Shaka VariantTrack.id) for seamless switching. */
  trackId?: number;
}

export interface ActiveHlsLevel {
  auto: boolean;
  levelIndex: number;
  height: number;
  bitrate: number;
}

export interface MediaProfileLike {
  quality: string;
  width: number;
  height: number;
  bitrateKbps: number;
  codec?: string;
  playlistPath?: string;
}

export interface LiveStreamQualityMeta {
  width?: number;
  height?: number;
  bitrateKbps?: number;
  videoCodec?: string;
}

export interface LiveDerivedStreamLike {
  quality: string;
  stream?: {
    width?: number;
    height?: number;
    bitrateKbps?: number;
    videoCodec?: string;
  } | null;
}

export interface LiveAbrQualityOptionsInput {
  profiles?: readonly MediaProfileLike[] | null;
  hlsLevels?: readonly HlsLevelInfo[] | null;
  derivedStreams?: readonly LiveDerivedStreamLike[] | null;
  hasAbrMaster?: boolean;
}

export interface LivePlaybackTargetInput {
  qualityId: string;
  liveProtocol: 'flv' | 'hls';
  abrMasterHlsUrl?: string | null;
  baseFlvUrl?: string | null;
  baseHlsUrl?: string | null;
  app?: string;
  streamName?: string;
  activeDerivedQualities?: readonly string[] | null;
  hasMultiQuality?: boolean;
}

export interface LivePlaybackTarget {
  url: string;
  streamType: 'flv' | 'hls';
  effectiveProtocol: 'flv' | 'hls';
}

export interface InitialLiveProtocolInput {
  flvSupported: boolean;
  hasFlvUrl: boolean;
  hasHlsUrl: boolean;
}

/**
 * Picks the initial live playback protocol.
 *
 * HTTP-FLV is the default whenever the browser supports MSE/FLV and an FLV
 * line exists. LL-HLS is only used as a fallback when FLV is unsupported or
 * unavailable.
 */
export function resolveInitialLiveProtocol(
  input: InitialLiveProtocolInput,
): 'flv' | 'hls' {
  if (input?.flvSupported === true && input?.hasFlvUrl === true) {
    return 'flv';
  }
  return 'hls';
}

function finitePositive(value: number | null | undefined): number {
  return typeof value === 'number' && Number.isFinite(value) && value > 0 ? value : 0;
}

/**
 * Normalizes a raw stream height for display and matching.
 *
 * H.264/CUDA hardware frames are often 16px/32px macroblock aligned, so a
 * nominal 1080p stream can report `1088`. Treat that height as `1080`, round
 * all other positive heights, and return `0` for missing/invalid values.
 */
export function normalizeDisplayHeight(height: number): number {
  if (typeof height !== 'number' || !Number.isFinite(height) || height <= 0) {
    return 0;
  }
  const rounded = Math.round(height);
  if (rounded <= 0) {
    return 0;
  }
  return rounded === 1088 ? 1080 : rounded;
}

function trimNumber(value: number): string {
  if (!Number.isFinite(value) || value <= 0) {
    return '';
  }
  return value.toFixed(2).replace(/\.?0+$/, '');
}

/** Formats a kbps value as a compact Mbps label (e.g. `2500` -> `2.5 Mbps`). */
export function formatBitrateMbpsFromKbps(kbps: number): string {
  const safe = finitePositive(kbps);
  if (safe === 0) {
    return '';
  }
  return `${trimNumber(safe / 1000)} Mbps`;
}

/** Formats an hls.js `level.bitrate` (bits/sec) as a Mbps label. */
export function formatBitrateFromBps(bps: number): string {
  const safe = finitePositive(bps);
  if (safe === 0) {
    return '';
  }
  return formatBitrateMbpsFromKbps(safe / 1000);
}

export function formatResolution(width: number, height: number): string {
  const safeWidth = finitePositive(width);
  const safeHeight = normalizeDisplayHeight(height);
  if (safeWidth > 0 && safeHeight > 0) {
    return `${Math.round(safeWidth)}×${safeHeight}`;
  }
  if (safeHeight > 0) {
    return `${safeHeight}p`;
  }
  if (safeWidth > 0) {
    return `${Math.round(safeWidth)}w`;
  }
  return '';
}

/** Returns the display label for a vertical resolution (`1080` -> `1080P`). */
export function qualityLabelForHeight(height: number): string {
  const safe = normalizeDisplayHeight(height);
  if (safe <= 0) {
    return '';
  }
  if (safe >= 4000) {
    return '8K';
  }
  if (safe >= 2000) {
    return '4K';
  }
  return `${safe}P`;
}

export function formatCodecLabel(raw: string | null | undefined): string {
  const original = typeof raw === 'string' ? raw.trim() : '';
  if (original === '') {
    return '';
  }
  const value = original.toLowerCase();
  if (
    value === 'h264' ||
    value === 'avc' ||
    value.includes('avc1') ||
    value.includes('h264')
  ) {
    return 'H.264';
  }
  if (
    value === 'h265' ||
    value === 'hevc' ||
    value.includes('hvc1') ||
    value.includes('hev1') ||
    value.includes('h265') ||
    value.includes('hevc')
  ) {
    return 'H.265';
  }
  if (value.includes('vp09') || value.includes('vp9')) {
    return 'VP9';
  }
  if (value.includes('av01') || value.includes('av1')) {
    return 'AV1';
  }
  return original.toUpperCase();
}

type CodecFamily = 'h264' | 'hevc' | 'av1' | 'vp9' | '';

function codecFamily(raw: string | null | undefined): CodecFamily {
  const value = typeof raw === 'string' ? raw.trim().toLowerCase() : '';
  if (value === '') {
    return '';
  }
  if (
    value === 'h264' ||
    value === 'avc' ||
    value.includes('avc1') ||
    value.includes('h264')
  ) {
    return 'h264';
  }
  if (
    value === 'h265' ||
    value === 'hevc' ||
    value.includes('hvc1') ||
    value.includes('hev1') ||
    value.includes('h265') ||
    value.includes('hevc')
  ) {
    return 'hevc';
  }
  if (value.includes('av01') || value.includes('av1')) {
    return 'av1';
  }
  if (value.includes('vp09') || value.includes('vp9')) {
    return 'vp9';
  }
  return '';
}

function codecFromQualitySuffix(quality: string | null | undefined): CodecFamily {
  const value = typeof quality === 'string' ? quality.trim().toLowerCase() : '';
  const match = /(?:^|[_-])(hevc|h265|h264|avc|av1|vp9)$/i.exec(value);
  if (!match) {
    return '';
  }
  return codecFamily(match[1]);
}

function codecQualitySuffix(family: CodecFamily): string {
  switch (family) {
    case 'hevc':
      return 'hevc';
    case 'av1':
      return 'av1';
    case 'vp9':
      return 'vp9';
    case 'h264':
      return 'h264';
    default:
      return '';
  }
}

function codecDisplaySuffix(family: CodecFamily): string {
  switch (family) {
    case 'hevc':
      return 'HEVC';
    case 'av1':
      return 'AV1';
    case 'vp9':
      return 'VP9';
    case 'h264':
      return 'H.264';
    default:
      return '';
  }
}

function hasQualityCodecSuffix(quality: string | null | undefined): boolean {
  return codecFromQualitySuffix(quality) !== '';
}

function parseQualityCodecToken(
  raw: string,
): { height: number; family: CodecFamily } | null {
  const match = /^(\d{3,4})p[_-](hevc|h265|h264|avc|av1|vp9)$/i.exec(raw.trim());
  if (!match) {
    return null;
  }
  return { height: Number(match[1]), family: codecFamily(match[2]) };
}

export function isAutoQualityId(qualityId: string | null | undefined): boolean {
  const value = (qualityId ?? '').trim().toLowerCase();
  return (
    value === 'auto' ||
    value === 'abr' ||
    value === 'auto-abr' ||
    value === 'auto_abr' ||
    value === '自动 abr' ||
    value === '自动abr'
  );
}

function hlsLevelQualityId(level: HlsLevelInfo): string {
  const height = normalizeDisplayHeight(level.height);
  if (height > 0) {
    return `${height}p`;
  }
  const name = (level.name ?? '').trim().toLowerCase().replace(/\s+/g, '');
  if (name !== '') {
    return name;
  }
  return `level-${level.levelIndex}`;
}

function hlsLevelCodecFamily(level: HlsLevelInfo): CodecFamily {
  return codecFamily(level.videoCodec) || codecFromQualitySuffix(level.name);
}

function profileQualityId(profile: MediaProfileLike): string {
  const quality = (profile?.quality ?? '').trim().toLowerCase().replace(/\s+/g, '');
  if (quality !== '' && hasQualityCodecSuffix(quality)) {
    return quality;
  }
  const height = normalizeDisplayHeight(profile.height);
  if (height > 0) {
    return `${height}p`;
  }
  if (quality !== '') {
    return quality;
  }
  const kbps = finitePositive(profile.bitrateKbps);
  return kbps > 0 ? `${Math.round(kbps)}k` : '';
}

function profileCodecFamily(profile: MediaProfileLike): CodecFamily {
  return codecFamily(profile.codec) || codecFromQualitySuffix(profile.quality);
}

function autoOptionDetail(bitrates: readonly number[], count: number): string {
  const sorted = bitrates.filter((value) => value > 0).sort((left, right) => left - right);
  const parts = [`${count} 档自适应`];
  const min = sorted[0];
  const max = sorted[sorted.length - 1];
  if (min !== undefined && max !== undefined) {
    const minLabel = formatBitrateFromBps(min);
    const maxLabel = formatBitrateFromBps(max);
    if (minLabel !== '' && maxLabel !== '') {
      parts.push(min === max ? maxLabel : `${minLabel}–${maxLabel}`);
    }
  }
  return parts.join(' · ');
}

/**
 * Builds quality options from parsed hls.js variant levels.
 * Multi-variant streams prepend an `auto` (ABR) option; rungs are sorted high
 * to low and labelled with their real resolution / codec / bitrate.
 */
export function buildQualityOptionsFromHlsLevels(
  levels: readonly HlsLevelInfo[] | null | undefined,
): QualityOption[] {
  const sorted = (levels ?? [])
    .filter((level) => level && Number.isFinite(level.levelIndex) && level.levelIndex >= 0)
    .slice()
    .sort(
      (left, right) =>
        normalizeDisplayHeight(right.height) - normalizeDisplayHeight(left.height) ||
        finitePositive(right.bitrate) - finitePositive(left.bitrate) ||
        left.levelIndex - right.levelIndex,
    );
  if (sorted.length === 0) {
    return [];
  }

  const familiesByHeight = new Map<number, Set<CodecFamily>>();
  for (const level of sorted) {
    const height = normalizeDisplayHeight(level.height);
    const family = hlsLevelCodecFamily(level);
    if (height > 0 && family !== '') {
      const families = familiesByHeight.get(height) ?? new Set<CodecFamily>();
      families.add(family);
      familiesByHeight.set(height, families);
    }
  }

  const usedIds = new Set<string>();
  const rungs: QualityOption[] = sorted.map((level) => {
    const height = normalizeDisplayHeight(level.height);
    const family = hlsLevelCodecFamily(level);
    const collision = height > 0 && (familiesByHeight.get(height)?.size ?? 0) > 1;
    const baseId = hlsLevelQualityId(level);
    let id = baseId;
    if (usedIds.has(id)) {
      const suffix = codecQualitySuffix(family);
      if (suffix !== '' && !usedIds.has(`${baseId}_${suffix}`)) {
        id = `${baseId}_${suffix}`;
      } else {
        id = `${baseId}-l${level.levelIndex}`;
      }
    }
    usedIds.add(id);
    const baseLabel =
      qualityLabelForHeight(height) ||
      (level.name ?? '').trim() ||
      `档位 ${level.levelIndex + 1}`;
    const displaySuffix = codecDisplaySuffix(family);
    const label =
      displaySuffix !== '' &&
      (hasQualityCodecSuffix(level.name) ||
        (collision && (family !== 'h264' || id !== baseId)))
        ? `${baseLabel} ${displaySuffix}`
        : baseLabel;
    const detail = [
      formatResolution(level.width, level.height),
      formatCodecLabel(level.videoCodec),
      formatBitrateFromBps(level.bitrate),
    ]
      .filter((part) => part !== '')
      .join(' · ');
    return detail === '' ? { id, label } : { id, label, detail };
  });

  const options: QualityOption[] = [];
  if (rungs.length >= 2) {
    options.push({
      id: 'auto',
      label: '自动 ABR',
      detail: autoOptionDetail(
        sorted.map((level) => level.bitrate),
        rungs.length,
      ),
    });
  }
  options.push(...rungs);
  return options;
}

/**
 * Builds quality options from PostgreSQL `vod.video_profiles` rows when the
 * hls.js master manifest levels have not been parsed (or on native HLS).
 */
export function buildQualityOptionsFromProfiles(
  profiles: readonly MediaProfileLike[] | null | undefined,
): QualityOption[] {
  const valid = (profiles ?? []).filter(
    (profile) =>
      profile &&
      (finitePositive(profile.height) > 0 ||
        finitePositive(profile.bitrateKbps) > 0 ||
        (profile.quality ?? '').trim() !== ''),
  );
  const sorted = valid.slice().sort(
    (left, right) =>
      normalizeDisplayHeight(right.height) - normalizeDisplayHeight(left.height) ||
      finitePositive(right.bitrateKbps) - finitePositive(left.bitrateKbps),
  );
  if (sorted.length === 0) {
    return [];
  }

  const familiesByHeight = new Map<number, Set<CodecFamily>>();
  for (const profile of sorted) {
    const height = normalizeDisplayHeight(profile.height);
    const family = profileCodecFamily(profile);
    if (height > 0 && family !== '') {
      const families = familiesByHeight.get(height) ?? new Set<CodecFamily>();
      families.add(family);
      familiesByHeight.set(height, families);
    }
  }

  const usedIds = new Set<string>();
  const rungs: QualityOption[] = sorted.map((profile, index) => {
    const height = normalizeDisplayHeight(profile.height);
    const family = profileCodecFamily(profile);
    const collision = height > 0 && (familiesByHeight.get(height)?.size ?? 0) > 1;
    const plainHeightId = height > 0 ? `${height}p` : '';
    const baseId = profileQualityId(profile) || `profile-${index + 1}`;
    let id = baseId;
    if (usedIds.has(id)) {
      const suffix = codecQualitySuffix(family);
      if (
        suffix !== '' &&
        plainHeightId !== '' &&
        !usedIds.has(`${plainHeightId}_${suffix}`)
      ) {
        id = `${plainHeightId}_${suffix}`;
      } else {
        id = `${baseId}-p${index}`;
      }
    }
    usedIds.add(id);
    const baseLabel =
      qualityLabelForHeight(height) ||
      (profile.quality ?? '').trim() ||
      `档位 ${index + 1}`;
    const displaySuffix = codecDisplaySuffix(family);
    const shouldSuffix =
      displaySuffix !== '' &&
      (hasQualityCodecSuffix(profile.quality) ||
        (collision && (family !== 'h264' || id !== plainHeightId)));
    const label = shouldSuffix ? `${baseLabel} ${displaySuffix}` : baseLabel;
    const detail = [
      formatResolution(profile.width, profile.height),
      formatCodecLabel(profile.codec),
      formatBitrateMbpsFromKbps(profile.bitrateKbps),
    ]
      .filter((part) => part !== '')
      .join(' · ');
    return detail === '' ? { id, label } : { id, label, detail };
  });

  const options: QualityOption[] = [];
  if (rungs.length >= 2) {
    options.push({
      id: 'auto',
      label: '自动 ABR',
      detail: autoOptionDetail(
        sorted.map((profile) => profile.bitrateKbps * 1000),
        rungs.length,
      ),
    });
  }
  options.push(...rungs);
  return options;
}

export interface VodQualityOptionsInput {
  hlsLevels?: readonly HlsLevelInfo[] | null;
  profiles?: readonly MediaProfileLike[] | null;
  /** True only for the offline/synthetic demo player (no real `videoSrc`). */
  offlineDemo?: boolean;
  offlineFallback?: readonly QualityOption[] | null;
}

/**
 * Chooses VOD quality options: hls.js parsed levels first, then PostgreSQL
 * MediaProfiles, and the hardcoded demo list only when no real source exists.
 */
export function buildVodQualityOptions(input: VodQualityOptionsInput): QualityOption[] {
  if (input.offlineDemo === true) {
    return [...(input.offlineFallback ?? [])];
  }
  const fromHls = buildQualityOptionsFromHlsLevels(input.hlsLevels);
  if (fromHls.length > 0) {
    return fromHls;
  }
  const fromProfiles = buildQualityOptionsFromProfiles(input.profiles);
  if (fromProfiles.length > 0) {
    return fromProfiles;
  }
  return [{ id: 'auto', label: '自动 ABR', detail: '等待 HLS 主清单解析' }];
}

/** Picks the default quality: `auto` for multi-variant streams, else the top rung. */
export function pickDefaultQualityId(
  options: readonly QualityOption[] | null | undefined,
  fallback = '',
): string {
  const list = options ?? [];
  if (list.some((option) => option.id === 'auto')) {
    return 'auto';
  }
  return list[0]?.id ?? fallback;
}

/**
 * Resolves a UI quality id (e.g. `'720p'`, `'1080p'`, `'level-2'`, `'4k'`,
 * `'1280x720'`, `'1080'`) to the matching hls.js level index.
 * Returns `-1` for `auto` / unknown ids.
 */
export function resolveHlsLevelIndex(
  levels: readonly HlsLevelInfo[] | null | undefined,
  qualityId: string | null | undefined,
): number {
  const list = (levels ?? []).filter(
    (level) => level && Number.isFinite(level.levelIndex) && level.levelIndex >= 0,
  );
  if (list.length === 0) {
    return -1;
  }
  const raw = (qualityId ?? '').trim().toLowerCase();
  if (raw === '' || isAutoQualityId(raw)) {
    return -1;
  }
  const byIndex = (index: number): number => {
    const match = list.find((level) => level.levelIndex === index);
    return match ? match.levelIndex : -1;
  };
  const byHeight = (height: number): number => {
    const target = normalizeDisplayHeight(height);
    const matches = list
      .filter((level) => normalizeDisplayHeight(level.height) === target)
      .sort(
        (left, right) =>
          finitePositive(right.bitrate) - finitePositive(left.bitrate),
      );
    return matches[0]?.levelIndex ?? -1;
  };

  const duplicateToken = /^(\d{3,4})p-l(\d+)$/.exec(raw);
  if (duplicateToken) {
    return byIndex(Number(duplicateToken[2]));
  }
  const levelToken = /^(?:hls-)?level-(\d+)$/.exec(raw);
  if (levelToken) {
    return byIndex(Number(levelToken[1]));
  }
  if (raw === '4k' || raw === 'uhd' || raw === '2160p') {
    const exact = byHeight(2160);
    if (exact >= 0) {
      return exact;
    }
    const ultraHd = list
      .filter((level) => finitePositive(level.height) >= 2000)
      .sort(
        (left, right) =>
          finitePositive(right.height) - finitePositive(left.height) ||
          finitePositive(right.bitrate) - finitePositive(left.bitrate),
      )[0];
    return ultraHd?.levelIndex ?? -1;
  }
  const codecToken = parseQualityCodecToken(raw);
  if (codecToken) {
    const targetHeight = normalizeDisplayHeight(codecToken.height);
    const matches = list
      .filter(
        (level) =>
          normalizeDisplayHeight(level.height) === targetHeight &&
          hlsLevelCodecFamily(level) === codecToken.family,
      )
      .sort(
        (left, right) =>
          finitePositive(right.bitrate) - finitePositive(left.bitrate) ||
          left.levelIndex - right.levelIndex,
      );
    if (matches.length > 0) {
      return matches[0]!.levelIndex;
    }
  }
  const heightToken = /^(\d{3,4})p$/.exec(raw);
  if (heightToken) {
    return byHeight(Number(heightToken[1]));
  }
  const dimensionToken = /^(\d{2,5})[x×](\d{2,5})$/.exec(raw);
  if (dimensionToken) {
    const width = Number(dimensionToken[1]);
    const height = normalizeDisplayHeight(Number(dimensionToken[2]));
    const exactMatches = list.filter(
      (level) =>
        Math.round(finitePositive(level.width)) === width &&
        normalizeDisplayHeight(level.height) === height,
    );
    if (exactMatches.length > 0) {
      const h264Match = exactMatches.find(
        (level) => hlsLevelCodecFamily(level) === 'h264',
      );
      return (h264Match ?? exactMatches[0]!).levelIndex;
    }
    return byHeight(height);
  }
  const byName = list.find(
    (level) => (level.name ?? '').trim().toLowerCase() === raw,
  );
  if (byName) {
    return byName.levelIndex;
  }
  if (/^\d+$/.test(raw)) {
    const numeric = Number(raw);
    const heightMatch = byHeight(numeric);
    if (heightMatch >= 0) {
      return heightMatch;
    }
    return byIndex(numeric);
  }
  return -1;
}

/**
 * Finds the `vod.video_profiles` row matching a UI quality id.
 */
export function resolveProfileForQuality(
  profiles: readonly MediaProfileLike[] | null | undefined,
  qualityId: string | null | undefined,
): MediaProfileLike | null {
  const list = (profiles ?? []).filter((profile) => Boolean(profile));
  const raw = (qualityId ?? '').trim().toLowerCase();
  if (list.length === 0 || raw === '' || isAutoQualityId(raw)) {
    return null;
  }
  const best = (matches: readonly MediaProfileLike[]): MediaProfileLike | null =>
    matches
      .slice()
      .sort(
        (left, right) =>
          normalizeDisplayHeight(right.height) - normalizeDisplayHeight(left.height) ||
          finitePositive(right.bitrateKbps) - finitePositive(left.bitrateKbps),
      )[0] ?? null;

  const codecToken = parseQualityCodecToken(raw);
  if (codecToken) {
    const targetHeight = normalizeDisplayHeight(codecToken.height);
    const matches = list.filter((profile) => {
      if (
        (profile.quality ?? '').trim().toLowerCase() === raw &&
        (profileCodecFamily(profile) === '' ||
          profileCodecFamily(profile) === codecToken.family)
      ) {
        return true;
      }
      return (
        normalizeDisplayHeight(profile.height) === targetHeight &&
        profileCodecFamily(profile) === codecToken.family
      );
    });
    if (matches.length > 0) {
      return best(matches);
    }
    const exactQuality = list.filter(
      (profile) => (profile.quality ?? '').trim().toLowerCase() === raw,
    );
    return exactQuality.length > 0 ? best(exactQuality) : null;
  }
  const byId = list.filter((profile) => profileQualityId(profile) === raw);
  if (byId.length > 0) {
    const exact = byId.filter(
      (profile) =>
        (profile.quality ?? '').trim().toLowerCase() === raw ||
        profileCodecFamily(profile) === 'h264' ||
        profileCodecFamily(profile) === '',
    );
    return best(exact.length > 0 ? exact : byId);
  }
  const heightToken = /^(\d{3,4})p(?:-p\d+)?$/.exec(raw);
  if (heightToken) {
    const height = normalizeDisplayHeight(Number(heightToken[1]));
    const exactQuality = list.filter(
      (profile) =>
        (profile.quality ?? '').trim().toLowerCase() === raw &&
        normalizeDisplayHeight(profile.height) === height,
    );
    if (exactQuality.length > 0) {
      return best(exactQuality);
    }
    const matches = list.filter(
      (profile) => normalizeDisplayHeight(profile.height) === height,
    );
    if (matches.length > 0) {
      const h264Matches = matches.filter(
        (profile) => profileCodecFamily(profile) === 'h264',
      );
      return best(h264Matches.length > 0 ? h264Matches : matches);
    }
  }
  if (raw === '4k' || raw === 'uhd' || raw === '2160p') {
    const matches = list.filter(
      (profile) => Math.round(finitePositive(profile.height)) >= 2000,
    );
    if (matches.length > 0) {
      return best(matches);
    }
  }
  const dimensionToken = /^(\d{2,5})[x×](\d{2,5})$/.exec(raw);
  if (dimensionToken) {
    const width = Number(dimensionToken[1]);
    const height = normalizeDisplayHeight(Number(dimensionToken[2]));
    const exactMatches = list.filter(
      (profile) =>
        Math.round(finitePositive(profile.width)) === width &&
        normalizeDisplayHeight(profile.height) === height,
    );
    if (exactMatches.length > 0) {
      const h264Match = exactMatches.find(
        (profile) => profileCodecFamily(profile) === 'h264',
      );
      return h264Match ?? exactMatches[0]!;
    }
    const matches = list.filter(
      (profile) => normalizeDisplayHeight(profile.height) === height,
    );
    if (matches.length > 0) {
      return best(matches);
    }
  }
  const byQuality = list.filter(
    (profile) => (profile.quality ?? '').trim().toLowerCase() === raw,
  );
  return byQuality.length > 0 ? best(byQuality) : null;
}

function urlPathname(raw: string): string {
  try {
    return new URL(raw, 'http://portal.local').pathname;
  } catch {
    return raw.split('?')[0] ?? raw;
  }
}

/**
 * Returns a direct variant playlist URL for native-HLS fallback when the
 * profile points at a different playlist than the master manifest URL.
 */
export function resolveVariantPlaylistUrl(
  masterUrl: string | null | undefined,
  profile: MediaProfileLike | null | undefined,
): string {
  const master = (masterUrl ?? '').trim();
  if (master === '' || !profile) {
    return '';
  }
  const playlistPath = (profile.playlistPath ?? '').trim();
  if (playlistPath === '') {
    return '';
  }
  let candidatePath = playlistPath;
  if (
    !playlistPath.startsWith('/') &&
    !/^https?:\/\//i.test(playlistPath)
  ) {
    const base = master.slice(0, master.lastIndexOf('/') + 1);
    candidatePath = `${base}${playlistPath}`;
  }
  const mapped = resolveMinioAssetUrl(candidatePath);
  if (mapped === '') {
    return '';
  }
  if (urlPathname(mapped) === urlPathname(master)) {
    return '';
  }
  return mapped;
}

export interface ActiveQualityStatusInput {
  activeQualityId: string;
  activeLevel?: ActiveHlsLevel | null;
  options?: readonly QualityOption[] | null;
  profiles?: readonly MediaProfileLike[] | null;
}

/**
 * Formats the top-right playback status tag from real playing state, e.g.
 * `自适应 ABR · 720P` or `720P · 2.5 Mbps`.
 */
export function formatActiveQualityStatus(input: ActiveQualityStatusInput): string {
  const rawId = (input.activeQualityId ?? '').trim();
  const activeOption = input.options?.find((option) => option.id === rawId);
  const auto = input.activeLevel?.auto === true || isAutoQualityId(rawId);
  if (
    input.activeLevel &&
    (finitePositive(input.activeLevel.height) > 0 ||
      finitePositive(input.activeLevel.bitrate) > 0)
  ) {
    const activeHeight = normalizeDisplayHeight(input.activeLevel.height);
    const heightLabel =
      qualityLabelForHeight(activeHeight) ||
      activeOption?.label ||
      '';
    const bitrateLabel = formatBitrateFromBps(input.activeLevel.bitrate);
    if (auto) {
      const parts = ['自适应 ABR'];
      if (heightLabel !== '') {
        parts.push(heightLabel);
      } else if (bitrateLabel !== '') {
        parts.push(bitrateLabel);
      }
      return parts.join(' · ');
    }
    return [heightLabel || '原画', bitrateLabel]
      .filter((part) => part !== '')
      .join(' · ');
  }
  if (auto) {
    return '自适应 ABR';
  }
  const profile = resolveProfileForQuality(input.profiles ?? [], rawId);
  if (profile) {
    const profileHeight = normalizeDisplayHeight(profile.height);
    const heightLabel =
      qualityLabelForHeight(profileHeight) ||
      (profile.quality ?? '').trim() ||
      activeOption?.label ||
      '';
    const bitrateLabel = formatBitrateMbpsFromKbps(profile.bitrateKbps);
    const status = [heightLabel, bitrateLabel]
      .filter((part) => part !== '')
      .join(' · ');
    if (status !== '') {
      return status;
    }
    const codecLabel = formatCodecLabel(profile.codec);
    if (codecLabel !== '') {
      return codecLabel;
    }
  }
  if (activeOption) {
    return activeOption.detail
      ? `${activeOption.label} · ${activeOption.detail}`
      : activeOption.label;
  }
  return rawId || '清晰度';
}

function buildLiveOriginOption(meta?: LiveStreamQualityMeta | null): QualityOption {
  const width = finitePositive(meta?.width);
  const height = finitePositive(meta?.height);
  const bitrate = finitePositive(meta?.bitrateKbps);
  const codec = (meta?.videoCodec ?? '').trim();
  const heightLabel = qualityLabelForHeight(height);
  const label = heightLabel === '' ? '原画' : `原画 ${heightLabel}`;
  const detailParts: string[] = [];
  if (width > 0 && height > 0) {
    detailParts.push(`${Math.round(width)}×${Math.round(height)}`);
  }
  if (bitrate > 0) {
    detailParts.push(`${Math.round(bitrate)} kbps`);
  }
  if (codec !== '') {
    detailParts.push(codec);
  }
  detailParts.push('SRS 源流');
  return { id: 'origin', label, detail: detailParts.join(' · ') };
}

const LIVE_ABR_HEIGHTS = [720, 480, 360] as const;

function liveAbrQualityIdFromHeight(height: number): string {
  const safe = Math.round(finitePositive(height));
  return (LIVE_ABR_HEIGHTS as readonly number[]).includes(safe) ? `${safe}p` : '';
}

function liveAbrQualityIdFromToken(raw: string | null | undefined): string {
  const value = (raw ?? '').trim().toLowerCase().replace(/^_+/, '');
  if (value === '') {
    return '';
  }
  const match = /^(\d{3,4})p(?:$|[_-])/.exec(value);
  if (match) {
    return liveAbrQualityIdFromHeight(Number(match[1]));
  }
  if (/^\d{3,4}$/.test(value)) {
    return liveAbrQualityIdFromHeight(Number(value));
  }
  return '';
}

interface LiveAbrRung {
  id: string;
  height: number;
  width: number;
  bitrateKbps: number;
  codec: string;
}

function buildLiveAbrRungs(input: LiveAbrQualityOptionsInput): LiveAbrRung[] {
  const rungs = new Map<string, LiveAbrRung>();
  const add = (rung: LiveAbrRung): void => {
    if (rung.id === '') {
      return;
    }
    const existing = rungs.get(rung.id);
    if (!existing) {
      rungs.set(rung.id, { ...rung });
      return;
    }
    if (existing.width <= 0 && rung.width > 0) {
      existing.width = rung.width;
    }
    if (existing.height <= 0 && rung.height > 0) {
      existing.height = rung.height;
    }
    if (existing.bitrateKbps <= 0 && rung.bitrateKbps > 0) {
      existing.bitrateKbps = rung.bitrateKbps;
    }
    if (existing.codec === '' && rung.codec !== '') {
      existing.codec = rung.codec;
    }
  };

  for (const profile of input.profiles ?? []) {
    if (!profile) {
      continue;
    }
    const id =
      liveAbrQualityIdFromHeight(profile.height) ||
      liveAbrQualityIdFromToken(profile.quality);
    if (id === '') {
      continue;
    }
    add({
      id,
      height: finitePositive(profile.height) || Number(id.slice(0, -1)),
      width: finitePositive(profile.width),
      bitrateKbps: finitePositive(profile.bitrateKbps),
      codec: (profile.codec ?? '').trim(),
    });
  }

  for (const derived of input.derivedStreams ?? []) {
    if (!derived) {
      continue;
    }
    const id =
      liveAbrQualityIdFromToken(derived.quality) ||
      liveAbrQualityIdFromHeight(derived.stream?.height ?? 0);
    if (id === '') {
      continue;
    }
    const stream = derived.stream;
    add({
      id,
      height: finitePositive(stream?.height) || Number(id.slice(0, -1)),
      width: finitePositive(stream?.width),
      bitrateKbps: finitePositive(stream?.bitrateKbps),
      codec: (stream?.videoCodec ?? '').trim(),
    });
  }

  for (const level of input.hlsLevels ?? []) {
    if (!level) {
      continue;
    }
    const id = liveAbrQualityIdFromHeight(level.height);
    if (id === '') {
      continue;
    }
    add({
      id,
      height: finitePositive(level.height),
      width: finitePositive(level.width),
      bitrateKbps: finitePositive(level.bitrate) / 1000,
      codec: (level.videoCodec ?? '').trim(),
    });
  }

  return [...rungs.values()].sort(
    (left, right) =>
      right.height - left.height ||
      right.bitrateKbps - left.bitrateKbps ||
      left.id.localeCompare(right.id),
  );
}

/**
 * Builds live quality options.
 *
 * With a single argument (legacy call) it returns the honest single SRS origin
 * option. When the optional ABR input reports real multi-quality capabilities
 * (`hlsLevels.length > 1`, active derived streams, or >1 ABR profiles), it
 * prepends `auto` (ABR) and lists `origin` plus `720P / 480P / 360P` rungs.
 */
export function buildLiveQualityOptions(
  meta?: LiveStreamQualityMeta | null,
  input?: LiveAbrQualityOptionsInput | null,
): QualityOption[] {
  const originOption = buildLiveOriginOption(meta);
  if (!input) {
    return [originOption];
  }
  const profiles = input.profiles ?? [];
  const hlsLevels = input.hlsLevels ?? [];
  const derivedStreams = input.derivedStreams ?? [];
  const hasMultiQuality =
    hlsLevels.length > 1 || derivedStreams.length > 0 || profiles.length > 1;
  if (!hasMultiQuality) {
    return [originOption];
  }
  const rungs = buildLiveAbrRungs({ profiles, hlsLevels, derivedStreams });
  if (rungs.length === 0) {
    return [originOption];
  }
  const originBitrateBps = finitePositive(meta?.bitrateKbps) * 1000;
  const bitratesBps = [
    originBitrateBps,
    ...rungs.map((rung) => rung.bitrateKbps * 1000),
  ];
  const autoDetailParts = [
    autoOptionDetail(bitratesBps, rungs.length + 1),
  ];
  if (input.hasAbrMaster === true || hlsLevels.length > 1) {
    autoDetailParts.push('HLS 自动 ABR');
  }
  const options: QualityOption[] = [
    { id: 'auto', label: '自动 ABR', detail: autoDetailParts.join(' · ') },
    originOption,
  ];
  for (const rung of rungs) {
    const label = qualityLabelForHeight(rung.height) || rung.id.toUpperCase();
    const detail = [
      formatResolution(rung.width, rung.height),
      formatBitrateMbpsFromKbps(rung.bitrateKbps),
      formatCodecLabel(rung.codec),
    ]
      .filter((part) => part !== '')
      .join(' · ');
    options.push(detail === '' ? { id: rung.id, label } : { id: rung.id, label, detail });
  }
  return options;
}

function normalizeLiveDerivedQualityToken(qualityId: string | null | undefined): string {
  const raw = (qualityId ?? '').trim().toLowerCase().replace(/^_+/, '');
  if (raw === '') {
    return '';
  }
  if (/^\d{3,4}$/.test(raw)) {
    return `${raw}p`;
  }
  return raw;
}

/**
 * Resolves the actual live playback URL and protocol for a quality selection.
 *
 * - `auto` with a usable ABR master: HLS master playlist (hls.js real ABR).
 * - Manual rung while in HLS mode: keep the master playlist and let
 *   `PlayerStage` switch `hls.currentLevel / nextLevel` seamlessly.
 * - Manual rung while in FLV mode: play the active derived FLV sub-stream,
 *   else fall back to the HLS master, else fall back to origin FLV.
 * - `origin`: play the origin according to the current protocol.
 */
export function resolveLivePlaybackTarget(
  input: LivePlaybackTargetInput,
): LivePlaybackTarget {
  const master = normalizeLiveMasterHlsUrl(input.abrMasterHlsUrl);
  const baseFlv = typeof input.baseFlvUrl === 'string' ? input.baseFlvUrl.trim() : '';
  const baseHls = typeof input.baseHlsUrl === 'string' ? input.baseHlsUrl.trim() : '';
  const protocol: 'flv' | 'hls' = input.liveProtocol === 'hls' ? 'hls' : 'flv';
  const rawQuality = typeof input.qualityId === 'string' ? input.qualityId.trim() : '';
  const quality = rawQuality.toLowerCase();
  const auto = rawQuality === '' || isAutoQualityId(rawQuality);
  const masterUsable = master !== '' && input.hasMultiQuality !== false;

  if (auto) {
    if (masterUsable) {
      return { url: master, streamType: 'hls', effectiveProtocol: 'hls' };
    }
    if (protocol === 'hls') {
      if (baseHls !== '') {
        return { url: baseHls, streamType: 'hls', effectiveProtocol: 'hls' };
      }
      if (baseFlv !== '') {
        return { url: baseFlv, streamType: 'flv', effectiveProtocol: 'flv' };
      }
      return { url: '', streamType: 'hls', effectiveProtocol: 'hls' };
    }
    if (baseFlv !== '') {
      return { url: baseFlv, streamType: 'flv', effectiveProtocol: 'flv' };
    }
    if (baseHls !== '') {
      return { url: baseHls, streamType: 'hls', effectiveProtocol: 'hls' };
    }
    return { url: '', streamType: 'flv', effectiveProtocol: 'flv' };
  }

  if (quality === 'origin') {
    if (protocol === 'hls') {
      return {
        url: master || baseHls,
        streamType: 'hls',
        effectiveProtocol: 'hls',
      };
    }
    if (baseFlv !== '') {
      return { url: baseFlv, streamType: 'flv', effectiveProtocol: 'flv' };
    }
    if (baseHls !== '') {
      return { url: baseHls, streamType: 'hls', effectiveProtocol: 'hls' };
    }
    return { url: '', streamType: 'flv', effectiveProtocol: 'flv' };
  }

  // Manual concrete quality rung (`720p` / `480p` / `360p` ...).
  if (protocol === 'hls') {
    if (master !== '') {
      return { url: master, streamType: 'hls', effectiveProtocol: 'hls' };
    }
    if (baseHls !== '') {
      return { url: baseHls, streamType: 'hls', effectiveProtocol: 'hls' };
    }
    if (baseFlv !== '') {
      return { url: baseFlv, streamType: 'flv', effectiveProtocol: 'flv' };
    }
    return { url: '', streamType: 'hls', effectiveProtocol: 'hls' };
  }

  const derivedQuality = normalizeLiveDerivedQualityToken(rawQuality);
  const activeDerived = new Set(
    (input.activeDerivedQualities ?? [])
      .map((qualityId) => normalizeLiveDerivedQualityToken(qualityId))
      .filter((qualityId) => qualityId !== ''),
  );
  if (derivedQuality !== '' && activeDerived.has(derivedQuality)) {
    const derivedUrl = resolveLiveQualityFlvUrl(
      baseFlv,
      input.app ?? '',
      input.streamName ?? '',
      derivedQuality,
    );
    const url = derivedUrl || baseFlv;
    if (url !== '') {
      return { url, streamType: 'flv', effectiveProtocol: 'flv' };
    }
  }
  if (master !== '') {
    return { url: master, streamType: 'hls', effectiveProtocol: 'hls' };
  }
  if (baseFlv !== '') {
    return { url: baseFlv, streamType: 'flv', effectiveProtocol: 'flv' };
  }
  if (baseHls !== '') {
    return { url: baseHls, streamType: 'hls', effectiveProtocol: 'hls' };
  }
  return { url: '', streamType: 'flv', effectiveProtocol: 'flv' };
}
