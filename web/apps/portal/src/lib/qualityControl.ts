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

function profileQualityId(profile: MediaProfileLike): string {
  const height = Math.round(finitePositive(profile.height));
  if (height > 0) {
    return `${height}p`;
  }
  const quality = (profile.quality ?? '').trim().toLowerCase().replace(/\s+/g, '');
  if (quality !== '') {
    return quality;
  }
  const kbps = finitePositive(profile.bitrateKbps);
  return kbps > 0 ? `${Math.round(kbps)}k` : '';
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

  const usedIds = new Set<string>();
  const rungs: QualityOption[] = sorted.map((level) => {
    const baseId = hlsLevelQualityId(level);
    let id = baseId;
    if (usedIds.has(id)) {
      id = `${baseId}-l${level.levelIndex}`;
    }
    usedIds.add(id);
    const label =
      qualityLabelForHeight(level.height) ||
      (level.name ?? '').trim() ||
      `档位 ${level.levelIndex + 1}`;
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

  const usedIds = new Set<string>();
  const rungs: QualityOption[] = sorted.map((profile, index) => {
    const baseId = profileQualityId(profile) || `profile-${index + 1}`;
    let id = baseId;
    if (usedIds.has(id)) {
      id = `${baseId}-p${index}`;
    }
    usedIds.add(id);
    const label =
      qualityLabelForHeight(profile.height) ||
      (profile.quality ?? '').trim() ||
      `档位 ${index + 1}`;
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

  const byId = list.filter((profile) => profileQualityId(profile) === raw);
  if (byId.length > 0) {
    return best(byId);
  }
  const heightToken = /^(\d{3,4})p(?:-p\d+)?$/.exec(raw);
  if (heightToken) {
    const height = Number(heightToken[1]);
    const matches = list.filter(
      (profile) => Math.round(finitePositive(profile.height)) === height,
    );
    if (matches.length > 0) {
      return best(matches);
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
