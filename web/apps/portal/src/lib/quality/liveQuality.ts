/**
 * Live ABR quality option builder and FLV/HLS target resolver
 * (extracted from `qualityControl.ts` in REQ-12.3).
 */

import {
  normalizeLiveMasterHlsUrl,
  resolveLiveQualityFlvUrl,
} from '../streamUrl.ts';
import {
  autoOptionDetail,
  finitePositive,
  formatBitrateMbpsFromKbps,
  formatCodecLabel,
  formatResolution,
  isAutoQualityId,
  qualityLabelForHeight,
  type LiveAbrQualityOptionsInput,
  type LivePlaybackTarget,
  type LivePlaybackTargetInput,
  type LiveStreamQualityMeta,
  type QualityOption,
} from './common.ts';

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
  const autoDetailParts = [autoOptionDetail(bitratesBps, rungs.length + 1)];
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
