/**
 * Shared types and constants for `PlayerStage` and its subcomponents
 * (extracted from `PlayerStage.tsx` in REQ-12.3).
 */

import type { ReactNode } from 'react';
import type { CoverSpec } from '../../lib/catalog.ts';
import type { WatermarkConfig } from '../../lib/types.ts';
import type { GiftEffectEntry } from '@media/danmaku-engine';
import type { DanmakuItem } from '../DanmakuLayer.tsx';
import type { HlsClearKeyDrmConfig } from '../../utils/hlsQualitySwitch.ts';
import type { ActiveHlsLevel, HlsLevelInfo, QualityOption } from '../../lib/qualityControl.ts';

export type { QualityOption } from '../../lib/qualityControl.ts';

export interface LineOption {
  id: string;
  provider: string;
  label: string;
  url?: string;
  priority?: number;
}

export interface PkOverlayData {
  homeName: string;
  awayName: string;
  homeScore: number;
  awayScore: number;
  countdownSeconds: number;
}

export interface PlayerStageProps {
  resourceId?: string;
  mode: 'live' | 'vod';
  title: string;
  cover?: CoverSpec;
  sceneSeed?: string;
  splitScene?: boolean;
  playing: boolean;
  onTogglePlay: () => void;
  currentTime: number;
  duration: number;
  onSeek: (seconds: number) => void;
  volume: number;
  muted: boolean;
  onToggleMute: () => void;
  onVolumeChange: (value: number) => void;
  playbackRate: number;
  onPlaybackRateChange: (rate: number) => void;
  qualities: readonly QualityOption[];
  activeQualityId: string;
  qualityLoading: boolean;
  onSelectQuality: (id: string) => void;
  lines: readonly LineOption[];
  activeLineId: string;
  lineLoading: boolean;
  onSelectLine: (id: string) => void;
  danmakuEnabled: boolean;
  onToggleDanmaku: () => void;
  danmakuItems: readonly DanmakuItem[];
  watermarkText: string;
  watermarkConfig?: WatermarkConfig | null;
  onWatermarkTamper?: (reason: string) => void;
  drmLabel?: string;
  drmConfig?: HlsClearKeyDrmConfig | null;
  qualityStatusLabel?: string;
  pk?: PkOverlayData | null;
  giftBanners?: readonly GiftEffectEntry[];
  giftFullscreen?: GiftEffectEntry | null;
  effectsEnabled?: boolean;
  onToggleEffects?: () => void;
  reducedMotion: boolean;
  showSpritePreview?: boolean;
  spriteUrl?: string;
  subtitleLabel?: string;
  onCycleSubtitle?: () => void;
  overlayTopLeft?: ReactNode;
  onBack?: () => void;
  eyebrow?: string;
  videoSrc?: string;
  streamType?: 'auto' | 'flv' | 'hls' | 'dash' | 'mp4';
  offlineMessage?: string | null;
  offlineActionLabel?: string;
  onOfflineAction?: () => void;
  onStreamError?: (msg: string) => void;
  resumeKey?: string;
  initialPositionSec?: number;
  onInitialPositionApplied?: (seconds: number) => void;
  onSeekEnd?: (seconds: number) => void;
  onHlsLevelsChange?: (levels: HlsLevelInfo[]) => void;
  onActiveLevelChange?: (level: ActiveHlsLevel) => void;
  onVideoDuration?: (durationSec: number) => void;
  onVideoTimeUpdate?: (timeSec: number) => void;
  onVideoEnded?: () => void;
}

export type OpenMenu = 'quality' | 'line' | 'speed' | null;

export const SPEED_OPTIONS = [0.5, 0.75, 1, 1.25, 1.5, 2] as const;
export const LIVE_HLS_SWITCH_WATCHDOG_MS = 3000;
export const LIVE_HLS_STALL_RESYNC_COOLDOWN_MS = 4000;
export const LIVE_HLS_RECOVERABLE_STALL_DETAILS = new Set([
  'bufferStalledError',
  'bufferNudgeOnStall',
  'fragLoadError',
  'fragLoadTimeOut',
]);

export const FALLBACK_COVER: CoverSpec = {
  scene: 'stage',
  hue: 345,
  accent: '#E11D48',
  secondary: '#06B6D4',
  seed: 'player-stage',
};
