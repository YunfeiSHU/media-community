/**
 * Shared quality / ABR types and formatting helpers (REQ-12.3).
 */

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

export type CodecFamily = 'h264' | 'hevc' | 'av1' | 'vp9' | '';

export function resolveInitialLiveProtocol(
  input: InitialLiveProtocolInput,
): 'flv' | 'hls' {
  if (input?.flvSupported === true && input?.hasFlvUrl === true) {
    return 'flv';
  }
  return 'hls';
}

export function finitePositive(value: number | null | undefined): number {
  return typeof value === 'number' && Number.isFinite(value) && value > 0 ? value : 0;
}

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

export function formatBitrateMbpsFromKbps(kbps: number): string {
  const safe = finitePositive(kbps);
  if (safe === 0) {
    return '';
  }
  return `${trimNumber(safe / 1000)} Mbps`;
}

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

export function codecFamily(raw: string | null | undefined): CodecFamily {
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

export function codecFromQualitySuffix(quality: string | null | undefined): CodecFamily {
  const value = typeof quality === 'string' ? quality.trim().toLowerCase() : '';
  const match = /(?:^|[_-])(hevc|h265|h264|avc|av1|vp9)$/i.exec(value);
  if (!match) {
    return '';
  }
  return codecFamily(match[1]);
}

export function codecQualitySuffix(family: CodecFamily): string {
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

export function codecDisplaySuffix(family: CodecFamily): string {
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

export function hasQualityCodecSuffix(quality: string | null | undefined): boolean {
  return codecFromQualitySuffix(quality) !== '';
}

export function parseQualityCodecToken(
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

export function autoOptionDetail(bitrates: readonly number[], count: number): string {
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
