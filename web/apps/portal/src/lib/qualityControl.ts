/**
 * Pure quality / ABR helpers shared by PlayerStage, VOD and live pages.
 *
 * Kept free of DOM / React / hls.js runtime imports so the quality option
 * builders and hls.js level matchers can be tested under `node --test`.
 */

import { resolveMinioAssetUrl } from './streamUrl.ts';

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

function finitePositive(value: number | null | undefined): number {
  return typeof value === 'number' && Number.isFinite(value) && value > 0 ? value : 0;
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
  const safeHeight = finitePositive(height);
  if (safeWidth > 0 && safeHeight > 0) {
    return `${Math.round(safeWidth)}×${Math.round(safeHeight)}`;
  }
  if (safeHeight > 0) {
    return `${Math.round(safeHeight)}p`;
  }
  if (safeWidth > 0) {
    return `${Math.round(safeWidth)}w`;
  }
  return '';
}

/** Returns the display label for a vertical resolution (`1080` -> `1080P`). */
export function qualityLabelForHeight(height: number): string {
  const safe = Math.round(finitePositive(height));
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
  const height = Math.round(finitePositive(level.height));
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
  const height = Math.round(finitePositive(profile.height));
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
        finitePositive(right.height) - finitePositive(left.height) ||
        finitePositive(right.bitrate) - finitePositive(left.bitrate) ||
        left.levelIndex - right.levelIndex,
    );
  if (sorted.length === 0) {
    return [];
  }

  const familiesByHeight = new Map<number, Set<CodecFamily>>();
  for (const level of sorted) {
    const height = Math.round(finitePositive(level.height));
    const family = hlsLevelCodecFamily(level);
    if (height > 0 && family !== '') {
      const families = familiesByHeight.get(height) ?? new Set<CodecFamily>();
      families.add(family);
      familiesByHeight.set(height, families);
    }
  }

  const usedIds = new Set<string>();
  const rungs: QualityOption[] = sorted.map((level) => {
    const height = Math.round(finitePositive(level.height));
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
      qualityLabelForHeight(level.height) ||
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
      finitePositive(right.height) - finitePositive(left.height) ||
      finitePositive(right.bitrateKbps) - finitePositive(left.bitrateKbps),
  );
  if (sorted.length === 0) {
    return [];
  }

  const familiesByHeight = new Map<number, Set<CodecFamily>>();
  for (const profile of sorted) {
    const height = Math.round(finitePositive(profile.height));
    const family = profileCodecFamily(profile);
    if (height > 0 && family !== '') {
      const families = familiesByHeight.get(height) ?? new Set<CodecFamily>();
      families.add(family);
      familiesByHeight.set(height, families);
    }
  }

  const usedIds = new Set<string>();
  const rungs: QualityOption[] = sorted.map((profile, index) => {
    const height = Math.round(finitePositive(profile.height));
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
      qualityLabelForHeight(profile.height) ||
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
    const matches = list
      .filter((level) => Math.round(finitePositive(level.height)) === height)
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
    const matches = list
      .filter(
        (level) =>
          Math.round(finitePositive(level.height)) === codecToken.height &&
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
    const height = Number(dimensionToken[2]);
    const exact = list.find(
      (level) =>
        Math.round(finitePositive(level.width)) === width &&
        Math.round(finitePositive(level.height)) === height,
    );
    if (exact) {
      return exact.levelIndex;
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
          finitePositive(right.height) - finitePositive(left.height) ||
          finitePositive(right.bitrateKbps) - finitePositive(left.bitrateKbps),
      )[0] ?? null;

  const codecToken = parseQualityCodecToken(raw);
  if (codecToken) {
    const matches = list.filter((profile) => {
      if (
        (profile.quality ?? '').trim().toLowerCase() === raw &&
        (profileCodecFamily(profile) === '' ||
          profileCodecFamily(profile) === codecToken.family)
      ) {
        return true;
      }
      return (
        Math.round(finitePositive(profile.height)) === codecToken.height &&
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
    const height = Number(heightToken[1]);
    const exactQuality = list.filter(
      (profile) =>
        (profile.quality ?? '').trim().toLowerCase() === raw &&
        Math.round(finitePositive(profile.height)) === height,
    );
    if (exactQuality.length > 0) {
      return best(exactQuality);
    }
    const matches = list.filter(
      (profile) => Math.round(finitePositive(profile.height)) === height,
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
    const height = Number(dimensionToken[2]);
    const exact = list.find(
      (profile) =>
        Math.round(finitePositive(profile.width)) === width &&
        Math.round(finitePositive(profile.height)) === height,
    );
    if (exact) {
      return exact;
    }
    const matches = list.filter(
      (profile) => Math.round(finitePositive(profile.height)) === height,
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
    const heightLabel =
      qualityLabelForHeight(input.activeLevel.height) ||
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
    const heightLabel =
      qualityLabelForHeight(profile.height) ||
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

/**
 * Builds the single honest SRS origin quality option from active stream
 * metadata (`width`/`height`/`kbps`/codec) reported by the SRS HTTP API.
 */
export function buildLiveQualityOptions(
  meta?: LiveStreamQualityMeta | null,
): QualityOption[] {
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
  return [{ id: 'origin', label, detail: detailParts.join(' · ') }];
}
