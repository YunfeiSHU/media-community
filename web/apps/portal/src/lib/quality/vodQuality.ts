/**
 * VOD quality option builders, level/profile matchers and active status formatter
 * (extracted from `qualityControl.ts` in REQ-12.3).
 */

import { resolveMinioAssetUrl } from '../streamUrl.ts';
import {
  autoOptionDetail,
  codecDisplaySuffix,
  codecFamily,
  codecFromQualitySuffix,
  codecQualitySuffix,
  finitePositive,
  formatBitrateFromBps,
  formatBitrateMbpsFromKbps,
  formatCodecLabel,
  formatResolution,
  hasQualityCodecSuffix,
  isAutoQualityId,
  normalizeDisplayHeight,
  parseQualityCodecToken,
  qualityLabelForHeight,
  type ActiveHlsLevel,
  type CodecFamily,
  type HlsLevelInfo,
  type MediaProfileLike,
  type QualityOption,
} from './common.ts';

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
  if (!playlistPath.startsWith('/') && !/^https?:\/\//i.test(playlistPath)) {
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
      qualityLabelForHeight(activeHeight) || activeOption?.label || '';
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
