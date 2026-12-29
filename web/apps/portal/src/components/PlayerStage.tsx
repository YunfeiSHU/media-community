import { observePlayback, saveSample } from '../lib/playbackQoe.ts';
import { api } from '../lib/api.ts';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { KeyboardEvent as ReactKeyboardEvent, PointerEvent as ReactPointerEvent, ReactNode } from 'react';
import {
  Captions,
  Check,
  ChevronLeft,
  Layers,
  Lock,
  Maximize,
  MessageSquare,
  Minimize,
  Pause,
  Play,
  RadioTower,
  RefreshCw,
  RotateCcw,
  RotateCw,
  Sparkles,
  Volume2,
  VolumeX,
} from 'lucide-react';
import mpegts from 'mpegts.js';
import Hls from 'hls.js';
import shaka from 'shaka-player';
import type { CoverSpec } from '../lib/catalog.ts';
import type { WatermarkConfig } from '../lib/types.ts';
import { clamp, formatClock } from '../lib/format.ts';
import { computePkProgress } from '@media/player-sdk';
import type { GiftEffectEntry } from '@media/danmaku-engine';
import { useDemoVideoStream } from '../hooks/useDemoVideoStream.ts';
import { DanmakuLayer } from './DanmakuLayer.tsx';
import type { DanmakuItem } from './DanmakuLayer.tsx';
import { WatermarkLayer } from './WatermarkLayer.tsx';
import { SpritePreview } from './SpritePreview.tsx';
import { Spinner } from './ui.tsx';
import { giftIconForKey } from './giftIcons.ts';
import { formatCompactK } from '../utils/misc.ts';
import { applyHlsQualitySwitch, buildHlsPlayerConfig } from '../utils/hlsQualitySwitch.ts';
import type { HlsClearKeyDrmConfig } from '../utils/hlsQualitySwitch.ts';
import { LiveAbrHysteresisController } from '../utils/liveAbrPolicy.ts';
import {
  isLiveHlsPlaybackStale,
  pauseLivePlayback,
  resumeLivePlayback,
} from '../utils/livePlaybackControl.ts';
import {
  buildShakaClearKeyConfig,
  mapShakaVariantTracksToLevels,
  resolveShakaStartTime,
} from '../utils/vodPlaybackProtocol.ts';
import type { ActiveHlsLevel, HlsLevelInfo, QualityOption } from '../lib/qualityControl.ts';
import { isAutoQualityId, resolveHlsLevelIndex } from '../lib/qualityControl.ts';

export type { QualityOption } from '../lib/qualityControl.ts';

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
  /** Local W3C EME ClearKey DRM playback configuration. */
  drmConfig?: HlsClearKeyDrmConfig | null;
  /** Live playback quality status tag shown in the top-right badge area. */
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
  /** Explicit player kernel; `auto` detects FLV/HLS/DASH from the URL extension. */
  streamType?: 'auto' | 'flv' | 'hls' | 'dash' | 'mp4';
  /** Shown over the stage when the live stream is offline / not publishing yet. */
  offlineMessage?: string | null;
  offlineActionLabel?: string;
  onOfflineAction?: () => void;
  /** Called when mpegts.js / hls.js reports a fatal playback error. */
  onStreamError?: (msg: string) => void;
  /** Stable media identity (videoId/episode or roomId) used to preserve currentTime across source reloads. */
  resumeKey?: string;
  /** Initial resume position (seconds) applied once after metadata is ready. */
  initialPositionSec?: number;
  /** Called once after the initial resume seek is applied. */
  onInitialPositionApplied?: (seconds: number) => void;
  /** Called after a manual progress-bar drag or seek finishes. */
  onSeekEnd?: (seconds: number) => void;
  /** Called when hls.js parses variant levels from the master playlist. */
  onHlsLevelsChange?: (levels: HlsLevelInfo[]) => void;
  /** Called when hls.js switches its active level (auto ABR or manual). */
  onActiveLevelChange?: (level: ActiveHlsLevel) => void;
  onVideoDuration?: (durationSec: number) => void;
  onVideoTimeUpdate?: (timeSec: number) => void;
  onVideoEnded?: () => void;
}

type OpenMenu = 'quality' | 'line' | 'speed' | null;

const SPEED_OPTIONS = [0.5, 0.75, 1, 1.25, 1.5, 2] as const;
const LIVE_HLS_SWITCH_WATCHDOG_MS = 3000;
const LIVE_HLS_STALL_RESYNC_COOLDOWN_MS = 4000;
const LIVE_HLS_RECOVERABLE_STALL_DETAILS = new Set([
  'bufferStalledError',
  'bufferNudgeOnStall',
  'fragLoadError',
  'fragLoadTimeOut',
]);

const FALLBACK_COVER: CoverSpec = {
  scene: 'stage',
  hue: 345,
  accent: '#E11D48',
  secondary: '#06B6D4',
  seed: 'player-stage',
};

interface MpegtsEngineInternals {
  _loading_controller?: unknown;
  _seeking_handler?: unknown;
}

function getMpegtsEngineInternals(
  player: ReturnType<typeof mpegts.createPlayer> | null | undefined,
): MpegtsEngineInternals | null {
  if (!player) {
    return null;
  }
  const engine = (player as unknown as { _player_engine?: MpegtsEngineInternals })
    ._player_engine;
  return engine ?? null;
}

/**
 * mpegts.js `unload()` nulls its loading/seeking controllers before closing
 * the transmuxer; a late chunk callback then throws
 * `Cannot read properties of null (reading 'notifyBufferedPositionChanged')`.
 * Restoring inert stubs after unload/destroy keeps pause/resume cleanup silent.
 */
function stabilizeMpegtsEngine(engine: MpegtsEngineInternals | null): void {
  if (!engine) {
    return;
  }
  if (engine._loading_controller === null || engine._loading_controller === undefined) {
    engine._loading_controller = {
      notifyBufferedPositionChanged: () => undefined,
      suspendTransmuxer: () => undefined,
      resumeTransmuxer: () => undefined,
      destroy: () => undefined,
    };
  }
  if (engine._seeking_handler === null || engine._seeking_handler === undefined) {
    engine._seeking_handler = {
      directSeek: () => undefined,
      seek: () => undefined,
      destroy: () => undefined,
    };
  }
}

function stabilizeUnloadedMpegtsPlayer(
  player: ReturnType<typeof mpegts.createPlayer> | null | undefined,
): void {
  stabilizeMpegtsEngine(getMpegtsEngineInternals(player));
}

function shakaTrackToActiveLevel(
  levels: readonly HlsLevelInfo[],
  track: shaka.extern.Track | undefined,
  auto: boolean,
): ActiveHlsLevel {
  const height =
    track && typeof track.height === 'number' && Number.isFinite(track.height)
      ? track.height
      : 0;
  const bitrate =
    track && typeof track.bandwidth === 'number' && Number.isFinite(track.bandwidth)
      ? track.bandwidth
      : 0;
  const matched =
    (track ? levels.find((level) => level.trackId === track.id) : undefined) ??
    levels.find(
      (level) =>
        Math.round(level.height) === Math.round(height) &&
        Math.round(level.bitrate) === Math.round(bitrate),
    ) ??
    levels[0];
  return {
    auto,
    levelIndex: matched?.levelIndex ?? -1,
    height: matched?.height ?? height,
    bitrate: matched?.bitrate ?? bitrate,
  };
}

function applyShakaQualitySelection(
  player: shaka.Player,
  levels: readonly HlsLevelInfo[],
  tracks: readonly shaka.extern.Track[],
  qualityId: string,
): void {
  const auto = qualityId === '' || isAutoQualityId(qualityId);
  try {
    if (auto) {
      player.configure({ abr: { enabled: true } });
      return;
    }
    const targetIndex = resolveHlsLevelIndex(levels, qualityId);
    const targetLevel = levels.find((level) => level.levelIndex === targetIndex);
    const targetTrack = targetLevel
      ? tracks.find((track) => track.id === targetLevel.trackId)
      : undefined;
    if (!targetTrack) {
      return;
    }
    player.configure({ abr: { enabled: false } });
    // Keep already-buffered segments for a smooth VOD quality switch.
    player.selectVariantTrack(targetTrack, false);
  } catch {
    // Ignore track switching errors before manifest load completes.
  }
}

function emitShakaActiveLevel(
  player: shaka.Player,
  levels: readonly HlsLevelInfo[],
  tracks: readonly shaka.extern.Track[],
  qualityId: string,
  callback: ((level: ActiveHlsLevel) => void) | undefined,
): void {
  if (!callback) {
    return;
  }
  let auto = qualityId === '' || isAutoQualityId(qualityId);
  try {
    const config = player.getConfiguration();
    if (config && config.abr && typeof config.abr.enabled === 'boolean') {
      auto = config.abr.enabled;
    }
  } catch {
    // Fall back to the requested quality id when config is unavailable.
  }
  let liveTracks: readonly shaka.extern.Track[] = tracks;
  try {
    const currentTracks = player.getVariantTracks();
    if (Array.isArray(currentTracks) && currentTracks.length > 0) {
      liveTracks = currentTracks;
    }
  } catch {
    // Fall back to cached tracks if player is tearing down.
  }
  const activeTrack = liveTracks.find((track) => track.active === true) ?? liveTracks[0];
  callback(shakaTrackToActiveLevel(levels, activeTrack, auto));
}

function formatShakaErrorMessage(detail: unknown): string {
  const info =
    detail && typeof detail === 'object'
      ? (detail as { category?: unknown; code?: unknown; data?: unknown })
      : {};
  const category = typeof info.category === 'number' ? info.category : -1;
  const code = typeof info.code === 'number' ? info.code : -1;
  const dataText =
    info.data === undefined
      ? ''
      : (() => {
          try {
            return JSON.stringify(info.data);
          } catch {
            return String(info.data);
          }
        })();
  const suffix = dataText ? `（${dataText}）` : '';
  if (category === shaka.util.Error.Category.DRM) {
    return `DRM 解密/许可获取失败（Shaka ClearKey ${code}）：请确认 PlayToken 未过期且未被使用，并检查 drm-license 的 /drm/v1/clearkey 服务与 X-Video-ID / X-Play-Token 请求头是否有效。${suffix}`;
  }
  if (category === shaka.util.Error.Category.NETWORK) {
    return `DASH 资源网络加载失败（Shaka ${code}）：请检查 .mpd 清单与分片地址是否可访问。${suffix}`;
  }
  if (category === shaka.util.Error.Category.MANIFEST) {
    return `DASH 清单解析失败（Shaka ${code}）：请确认 manifest.mpd 格式正确且分片可读。${suffix}`;
  }
  if (category === shaka.util.Error.Category.MEDIA) {
    return `DASH 媒体解码/播放失败（Shaka ${code}）：当前浏览器可能不支持该视频编码。${suffix}`;
  }
  return `Shaka Player 播放失败（category=${category}, code=${code}）${suffix}`;
}

export function PlayerStage(props: PlayerStageProps) {
  const {
    mode,
    title,
    playing,
    onTogglePlay,
    currentTime,
    duration,
    onSeek,
    volume,
    muted,
    onToggleMute,
    onVolumeChange,
    playbackRate,
    onPlaybackRateChange,
    qualities,
    activeQualityId,
    qualityLoading,
    onSelectQuality,
    lines,
    activeLineId,
    lineLoading,
    onSelectLine,
    danmakuEnabled,
    onToggleDanmaku,
    danmakuItems,
    watermarkText,
    watermarkConfig,
    onWatermarkTamper,
    drmLabel,
    drmConfig,
    qualityStatusLabel,
    pk,
    giftBanners = [],
    giftFullscreen = null,
    effectsEnabled = true,
    onToggleEffects,
    reducedMotion,
    showSpritePreview = false,
    spriteUrl,
    subtitleLabel,
    onCycleSubtitle,
    overlayTopLeft,
    onBack,
    videoSrc,
    streamType = 'auto',
    offlineMessage = null,
    offlineActionLabel = '重新检测流',
    onOfflineAction,
    onStreamError,
    resumeKey = '',
    initialPositionSec = 0,
    onInitialPositionApplied,
    onSeekEnd,
    onHlsLevelsChange,
    onActiveLevelChange,
    onVideoDuration,
    onVideoTimeUpdate,
    onVideoEnded,
  } = props;

  const stageRef = useRef<HTMLDivElement | null>(null);
  const popoverRef = useRef<HTMLDivElement | null>(null);
  const progressRef = useRef<HTMLDivElement | null>(null);
  const draggingRef = useRef(false);
  const hideTimerRef = useRef<number | null>(null);

  const [controlsVisible, setControlsVisible] = useState(true);
  const [openMenu, setOpenMenu] = useState<OpenMenu>(null);
  const [isFullscreen, setIsFullscreen] = useState(false);
  const [hoverRatio, setHoverRatio] = useState<number | null>(null);
  const [policyMuted, setPolicyMuted] = useState(false);
  const [streamErrorMessage, setStreamErrorMessage] = useState<string | null>(null);
  const onStreamErrorRef = useRef(onStreamError);
  onStreamErrorRef.current = onStreamError;
  const onHlsLevelsChangeRef = useRef(onHlsLevelsChange);
  onHlsLevelsChangeRef.current = onHlsLevelsChange;
  const onActiveLevelChangeRef = useRef(onActiveLevelChange);
  onActiveLevelChangeRef.current = onActiveLevelChange;
  const onVideoTimeUpdateRef = useRef(onVideoTimeUpdate);
  onVideoTimeUpdateRef.current = onVideoTimeUpdate;
  const onInitialPositionAppliedRef = useRef(onInitialPositionApplied);
  onInitialPositionAppliedRef.current = onInitialPositionApplied;
  const onSeekEndRef = useRef(onSeekEnd);
  onSeekEndRef.current = onSeekEnd;
  const initialPositionRef = useRef(initialPositionSec);
  initialPositionRef.current = initialPositionSec;
  const initialSeekKeyRef = useRef('');
  const seekTargetRef = useRef(0);
  const [hlsReloadNonce, setHlsReloadNonce] = useState(0);
  const hlsInstanceRef = useRef<Hls | null>(null);
  const liveAbrControllerRef = useRef<LiveAbrHysteresisController | null>(null);
  const mpegtsPlayerRef = useRef<ReturnType<typeof mpegts.createPlayer> | null>(null);
  const wasLivePausedRef = useRef(false);
  const hlsLevelsRef = useRef<HlsLevelInfo[]>([]);
  const shakaPlayerRef = useRef<shaka.Player | null>(null);
  const shakaLevelsRef = useRef<HlsLevelInfo[]>([]);
  const shakaTracksRef = useRef<shaka.extern.Track[]>([]);
  const activeQualityIdRef = useRef(activeQualityId);
  activeQualityIdRef.current = activeQualityId;
  const resumeKeyRef = useRef(resumeKey);
  resumeKeyRef.current = resumeKey;
  const lastTimeRef = useRef(0);
  const bufferingRef = useRef(false);
  const hlsResyncDisposeRef = useRef<(() => void) | null>(null);
  const hlsSwitchWatchdogRef = useRef<number | null>(null);
  const hlsPendingSwitchRef = useRef<{ auto: boolean; targetIndex: number } | null>(null);
  const liveHlsStallResyncAtRef = useRef(0);
  const pendingResumeRef = useRef<{ key: string; time: number } | null>(null);
  const prevSourceRef = useRef<{ src: string; resumeKey: string } | null>(null);

  const cover = props.cover ?? FALLBACK_COVER;
  const seed = props.sceneSeed ?? title ?? 'player';
  const splitScene = props.splitScene ?? mode === 'live';
  const normalizedVideoSrc = typeof videoSrc === 'string' ? videoSrc.trim() : '';
  const syntheticEnabled = mode === 'vod' && normalizedVideoSrc === '' && !offlineMessage;
  const { videoRef, hostRef } = useDemoVideoStream({
    mode,
    cover,
    seed,
    split: splitScene,
    playing,
    reducedMotion,
    enabled: syntheticEnabled,
  });
  const effectiveMuted = muted || policyMuted;
  const provider = lines.find(line => line.url === normalizedVideoSrc)?.provider ||
    (normalizedVideoSrc.startsWith('/srs-live/') ? 'srs' :
      normalizedVideoSrc.startsWith('/minio-vod/') ? 'minio' : '');
  const resourceId = props.resourceId;
  useEffect(() => {
    const video = videoRef.current;
    if (!video || !normalizedVideoSrc || !resourceId) return;
    const region = import.meta.env.VITE_QOE_REPORT_REGION?.trim();
    const enabled = Boolean(provider && region);
    let pending = 0;
    let failed = false;
    let summary: import('../lib/api.ts').QoeReportEvent | undefined;
    const save = () => {
      if (summary) saveSample({ event: summary, status: !enabled ? 'local'
        : pending ? 'pending' : failed ? 'failed' : 'accepted' });
    };
    const stop = observePlayback(video, resourceId, provider, event => {
      summary = { ...event, region: region ?? '' };
      save();
    }, undefined, enabled ? event => {
      pending++;
      void api.reportQoe([{ ...event, region: region ?? '' }]).then(
        result => { if (result.accepted !== 1) failed = true; },
        () => { failed = true; },
      ).finally(() => { pending--; save(); });
    } : undefined);
    const leave = (event: PageTransitionEvent) => { if (!event.persisted) stop(); };
    window.addEventListener('pagehide', leave);
    return () => {
      window.removeEventListener('pagehide', leave);
      stop();
    };
  }, [videoRef, normalizedVideoSrc, resourceId, provider]);

  const resolvedStreamType = useMemo<'flv' | 'hls' | 'dash' | 'mp4' | null>(() => {
    if (normalizedVideoSrc === '') {
      return null;
    }
    if (streamType !== 'auto') {
      return streamType;
    }
    const path = normalizedVideoSrc.split('?')[0]?.toLowerCase() ?? '';
    if (path.endsWith('.flv')) {
      return 'flv';
    }
    if (path.endsWith('.m3u8')) {
      return 'hls';
    }
    if (path.endsWith('.mpd')) {
      return 'dash';
    }
    return 'mp4';
  }, [normalizedVideoSrc, streamType]);

  const activeQuality = qualities.find((item) => item.id === activeQualityId) ?? qualities[0];
  const activeLine = lines.find((item) => item.id === activeLineId) ?? lines[0];
  const anyLoading = qualityLoading || lineLoading;
  const drmEnabled = drmConfig?.enabled === true;
  const drmVideoId = drmConfig?.videoId ?? '';
  const drmPlayToken = drmConfig?.playToken ?? '';
  const drmLicenseEndpoint = drmConfig?.licenseEndpoint;

  const clearHideTimer = useCallback(() => {
    if (hideTimerRef.current !== null) {
      window.clearTimeout(hideTimerRef.current);
      hideTimerRef.current = null;
    }
  }, []);

  const clearHlsResync = useCallback(() => {
    const dispose = hlsResyncDisposeRef.current;
    hlsResyncDisposeRef.current = null;
    if (!dispose) {
      return;
    }
    try {
      dispose();
    } catch {
      // Ignore listener cleanup errors while tearing down.
    }
  }, []);

  const clearHlsSwitchWatchdog = useCallback(() => {
    if (hlsSwitchWatchdogRef.current !== null) {
      window.clearTimeout(hlsSwitchWatchdogRef.current);
      hlsSwitchWatchdogRef.current = null;
    }
    hlsPendingSwitchRef.current = null;
  }, []);

  const runLiveHlsResync = useCallback(
    (_instance: Hls, _video: HTMLVideoElement, _targetLevel?: number) => {
      clearHlsSwitchWatchdog();
      clearHlsResync();
      // Live SRS origin and MOT derived streams can carry disjoint initPTS and
      // EXT-X-MEDIA-SEQUENCE timelines (or fall outside the 10s live window
      // after a stall). Recreating the Hls instance resets MediaSource/initPTS
      // cleanly and starts directly at the newest live edge of the active rung.
      setHlsReloadNonce((prev) => prev + 1);
    },
    [clearHlsResync, clearHlsSwitchWatchdog],
  );

  const scheduleHide = useCallback(() => {
    clearHideTimer();
    if (!playing || openMenu !== null || anyLoading) {
      return;
    }
    hideTimerRef.current = window.setTimeout(() => {
      hideTimerRef.current = null;
      setControlsVisible(false);
    }, 3000);
  }, [anyLoading, clearHideTimer, mode, openMenu, playing]);

  const showControls = useCallback(() => {
    setControlsVisible(true);
    scheduleHide();
  }, [scheduleHide]);

  useEffect(() => {
    showControls();
    return () => clearHideTimer();
  }, [showControls, clearHideTimer]);

  useEffect(() => {
    if (openMenu === null) {
      return undefined;
    }
    const onPointerDown = (event: PointerEvent): void => {
      if (popoverRef.current && !popoverRef.current.contains(event.target as Node)) {
        setOpenMenu(null);
      }
    };
    const onKeyDown = (event: KeyboardEvent): void => {
      if (event.key === 'Escape') {
        setOpenMenu(null);
      }
    };
    document.addEventListener('pointerdown', onPointerDown);
    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('pointerdown', onPointerDown);
      document.removeEventListener('keydown', onKeyDown);
    };
  }, [openMenu]);

  useEffect(() => {
    const onChange = (): void => {
      setIsFullscreen(document.fullscreenElement === stageRef.current);
    };
    document.addEventListener('fullscreenchange', onChange);
    return () => document.removeEventListener('fullscreenchange', onChange);
  }, []);

  const restorePendingTime = useCallback(
    (video: HTMLVideoElement): boolean => {
      const pending = pendingResumeRef.current;
      if (!pending || pending.key !== resumeKeyRef.current) {
        return false;
      }
      pendingResumeRef.current = null;
      if (!Number.isFinite(pending.time) || pending.time <= 0) {
        return false;
      }
      const mediaDuration = video.duration;
      if (mode === 'live' && !(Number.isFinite(mediaDuration) && mediaDuration > 0)) {
        return false;
      }
      const maxTime =
        Number.isFinite(mediaDuration) && mediaDuration > 0
          ? Math.max(0, mediaDuration - 0.1)
          : pending.time;
      const target = Math.min(pending.time, maxTime);
      try {
        video.currentTime = target;
        lastTimeRef.current = target;
        onVideoTimeUpdateRef.current?.(target);
      } catch {
        // Ignore seek errors before metadata is ready.
      }
      return true;
    },
    [mode],
  );

  const applyInitialPosition = useCallback(
    (video: HTMLVideoElement): boolean => {
      if (normalizedVideoSrc === '') {
        return false;
      }
      const target = initialPositionRef.current;
      if (!Number.isFinite(target) || target <= 0) {
        return false;
      }
      const key = resumeKeyRef.current;
      if (initialSeekKeyRef.current === key) {
        return false;
      }
      initialSeekKeyRef.current = key;
      const mediaDuration = video.duration;
      const maxTime =
        Number.isFinite(mediaDuration) && mediaDuration > 0
          ? Math.max(0, mediaDuration - 0.25)
          : target;
      const resolved = Math.min(target, maxTime);
      if (resolved <= 0) {
        return false;
      }
      try {
        video.currentTime = resolved;
        lastTimeRef.current = resolved;
        onVideoTimeUpdateRef.current?.(resolved);
      } catch {
        // Ignore seek errors before metadata is ready.
      }
      onInitialPositionAppliedRef.current?.(resolved);
      return true;
    },
    [normalizedVideoSrc],
  );

  // Create / destroy the real playback kernel (mpegts.js for FLV, hls.js or
  // native HLS for .m3u8, native <video> for MP4).
  useEffect(() => {
    const video = videoRef.current;
    const src = normalizedVideoSrc;
    if (!video || src === '' || resolvedStreamType === null) {
      return undefined;
    }
    setStreamErrorMessage(null);
    let cancelled = false;
    wasLivePausedRef.current = false;
    liveHlsStallResyncAtRef.current = 0;
    let mpegtsPlayer: ReturnType<typeof mpegts.createPlayer> | null = null;
    let mpegtsUnloadListener: (() => void) | null = null;
    let hlsInstance: Hls | null = null;
    let liveAbrController: LiveAbrHysteresisController | null = null;
    let shakaPlayer: shaka.Player | null = null;
    let managedSource = false;
    const reportError = (message: string): void => {
      if (!cancelled) {
        setStreamErrorMessage(message);
        onStreamErrorRef.current?.(message);
      }
    };

    const currentResumeKey = resumeKeyRef.current;
    const previousSource = prevSourceRef.current;
    if (previousSource && previousSource.resumeKey !== currentResumeKey) {
      lastTimeRef.current = 0;
      pendingResumeRef.current = null;
    } else if (
      previousSource &&
      previousSource.src !== src &&
      currentResumeKey !== '' &&
      previousSource.resumeKey === currentResumeKey
    ) {
      const remembered = lastTimeRef.current;
      if (Number.isFinite(remembered) && remembered > 0.25) {
        pendingResumeRef.current = { key: currentResumeKey, time: remembered };
      }
    }
    prevSourceRef.current = { src, resumeKey: currentResumeKey };
    const handleLoadedMetadata = (): void => {
      // Shaka DASH applies its start position inside player.load(); touching
      // currentTime here would race with Shaka's Playhead initialization.
      if (resolvedStreamType === 'dash') {
        return;
      }
      const restored = restorePendingTime(video);
      if (!restored) {
        applyInitialPosition(video);
      }
    };
    video.addEventListener('loadedmetadata', handleLoadedMetadata);

    // A fresh source resets any stale buffering flag from the previous stream.
    bufferingRef.current = false;
    try {
      video.pause();
    } catch {
      // Ignore pause errors while resetting the element.
    }
    try {
      video.removeAttribute('src');
      video.srcObject = null;
      video.load();
    } catch {
      // Ignore reset errors.
    }

    if (resolvedStreamType === 'flv') {
      if (!mpegts.isSupported()) {
        reportError('当前浏览器不支持 MSE / HTTP-FLV 播放');
      } else {
        try {
          const player = mpegts.createPlayer(
            {
              type: 'flv',
              isLive: mode === 'live',
              url: src,
              cors: true,
            },
            {
              enableWorker: false,
              enableStashBuffer: false,
              stashInitialSize: 128,
              isLive: mode === 'live',
              liveBufferLatencyChasing: mode === 'live',
              liveBufferLatencyMaxLatency: 1.5,
              liveBufferLatencyMinRemain: 0.3,
              lazyLoad: false,
            },
          );
          mpegtsPlayer = player;
          mpegtsPlayerRef.current = player;
          const handlePageUnload = (): void => {
            cancelled = true;
            const engine = getMpegtsEngineInternals(player);
            try {
              player.pause();
            } catch {
              // Ignore unload errors.
            }
            try {
              player.unload();
            } catch {
              // Ignore unload errors.
            }
            stabilizeMpegtsEngine(engine);
          };
          window.addEventListener('beforeunload', handlePageUnload);
          window.addEventListener('pagehide', handlePageUnload);
          mpegtsUnloadListener = handlePageUnload;
          player.on(mpegts.Events.ERROR, (errorType, errorDetail, errorInfo) => {
            let detail = '';
            if (errorInfo && typeof errorInfo === 'object') {
              try {
                detail = JSON.stringify(errorInfo);
              } catch {
                detail = String(errorInfo);
              }
            } else if (errorInfo !== undefined && errorInfo !== null) {
              detail = String(errorInfo);
            }
            reportError(
              `mpegts.js 播放失败：${String(errorType)} / ${String(errorDetail)}${detail ? ` ${detail}` : ''}`,
            );
          });
          player.attachMediaElement(video);
          player.load();
        } catch (error) {
          reportError(
            `mpegts.js 初始化失败：${error instanceof Error ? error.message : String(error)}`,
          );
        }
      }
    } else if (resolvedStreamType === 'hls') {
      if (drmEnabled && drmPlayToken.trim() === '') {
        reportError(
          '该视频已启用 DRM 加密，但未获取到播放授权 PlayToken，无法完成 ClearKey 解密播放。请刷新页面或重新获取播放许可。',
        );
      } else if (Hls.isSupported()) {
        try {
          const baseHlsConfig = buildHlsPlayerConfig(mode, {
            enabled: drmEnabled,
            videoId: drmVideoId,
            playToken: drmPlayToken,
            licenseEndpoint: drmLicenseEndpoint,
          });
          const instance = new Hls(
            mode === 'live'
              ? { ...baseHlsConfig, autoStartLoad: false }
              : baseHlsConfig,
          );
          hlsInstance = instance;
          hlsInstanceRef.current = instance;
          if (mode === 'live') {
            liveAbrController = new LiveAbrHysteresisController();
            liveAbrControllerRef.current = liveAbrController;
          }
          hlsLevelsRef.current = [];
          const applyActiveQuality = (hls: Hls): void => {
            const requested = activeQualityIdRef.current;
            const auto = requested === '' || isAutoQualityId(requested);
            const targetIndex = auto
              ? -1
              : resolveHlsLevelIndex(hlsLevelsRef.current, requested);
            try {
              applyHlsQualitySwitch(hls, {
                mode: mode === 'live' ? 'live' : 'vod',
                qualityId: requested,
                targetIndex,
              });
            } catch {
              // Ignore level switch errors before manifest is ready.
            }
          };
          instance.on(Hls.Events.MANIFEST_PARSED, (_event, data) => {
            const parsedLevels: HlsLevelInfo[] = data.levels.map((level, index) => ({
              levelIndex: index,
              height: Number.isFinite(level.height) ? level.height : 0,
              width: Number.isFinite(level.width) ? level.width : 0,
              bitrate: Number.isFinite(level.bitrate) ? level.bitrate : 0,
              videoCodec: typeof level.videoCodec === 'string' ? level.videoCodec : '',
              name: typeof level.name === 'string' ? level.name : '',
            }));
            hlsLevelsRef.current = parsedLevels;
            onHlsLevelsChangeRef.current?.(parsedLevels);
            if (liveAbrController) {
              liveAbrController.setLevels(
                parsedLevels.map((level) => ({
                  bitrate: level.bitrate,
                  height: level.height,
                  width: level.width,
                  levelIndex: level.levelIndex,
                })),
              );
              const requested = activeQualityIdRef.current;
              const auto = requested === '' || isAutoQualityId(requested);
              liveAbrController.setAutoEnabled(auto);
              if (auto) {
                liveAbrController.reset();
                try {
                  instance.autoLevelCapping = liveAbrController.getCappedMaxLevel();
                } catch {
                  // Ignore capping errors before levels are ready.
                }
              } else {
                try {
                  instance.autoLevelCapping = -1;
                } catch {
                  // Ignore capping errors in manual mode.
                }
              }
            }
            if (mode === 'live') {
              const requested = activeQualityIdRef.current;
              const auto = requested === '' || isAutoQualityId(requested);
              const pinnedIndex = auto
                ? -1
                : resolveHlsLevelIndex(parsedLevels, requested);
              try {
                if (!auto && pinnedIndex >= 0) {
                  instance.startLevel = pinnedIndex;
                  instance.currentLevel = pinnedIndex;
                  instance.nextLevel = pinnedIndex;
                  instance.loadLevel = pinnedIndex;
                } else {
                  applyActiveQuality(instance);
                }
                instance.startLoad(-1);
              } catch {
                // Ignore level pinning/startLoad errors before media attaches.
              }
            } else {
              applyActiveQuality(instance);
            }
            const fallbackIndex =
              instance.currentLevel >= 0 ? instance.currentLevel : data.firstLevel;
            const activeLevel =
              parsedLevels[fallbackIndex] ??
              parsedLevels.find((item) => item.levelIndex === fallbackIndex) ??
              parsedLevels[0];
            onActiveLevelChangeRef.current?.({
              auto: instance.autoLevelEnabled,
              levelIndex:
                typeof activeLevel?.levelIndex === 'number'
                  ? activeLevel.levelIndex
                  : fallbackIndex,
              height: activeLevel?.height ?? 0,
              bitrate: activeLevel?.bitrate ?? 0,
            });
          });
          instance.on(Hls.Events.LEVEL_SWITCHED, (_event, data) => {
            const pending = hlsPendingSwitchRef.current;
            if (pending) {
              const landed = pending.auto
                ? instance.autoLevelEnabled
                : data.level === pending.targetIndex;
              if (landed) {
                clearHlsSwitchWatchdog();
              }
            }
            if (liveAbrController) {
              const requested = activeQualityIdRef.current;
              const auto = requested === '' || isAutoQualityId(requested);
              liveAbrController.setAutoEnabled(auto);
              try {
                if (auto) {
                  instance.autoLevelCapping = liveAbrController.getCappedMaxLevel();
                } else {
                  instance.autoLevelCapping = -1;
                }
              } catch {
                // Ignore capping errors while switching levels.
              }
            }
            const level =
              hlsLevelsRef.current.find((item) => item.levelIndex === data.level) ??
              hlsLevelsRef.current[data.level];
            onActiveLevelChangeRef.current?.({
              auto: instance.autoLevelEnabled,
              levelIndex: data.level,
              height: level?.height ?? 0,
              bitrate: level?.bitrate ?? 0,
            });
          });
          if (mode === 'live') {
            instance.on(Hls.Events.FRAG_LOADED, (_event, data) => {
              if (!liveAbrController) {
                return;
              }
              const requested = activeQualityIdRef.current;
              const auto = requested === '' || isAutoQualityId(requested);
              liveAbrController.setAutoEnabled(auto);
              if (!auto) {
                try {
                  instance.autoLevelCapping = -1;
                } catch {
                  // Ignore capping errors in manual mode.
                }
                return;
              }
              const fragLevel = Number.isFinite(data.frag.level)
                ? data.frag.level
                : instance.currentLevel;
              const currentLevel =
                fragLevel >= 0 ? fragLevel : instance.currentLevel;
              if (!Number.isFinite(currentLevel) || currentLevel < 0) {
                return;
              }
              let forwardBufferSec = 0;
              const bufferInfo = instance.mainForwardBufferInfo;
              if (bufferInfo && Number.isFinite(bufferInfo.len)) {
                forwardBufferSec = Math.max(0, bufferInfo.len);
              } else if (video) {
                try {
                  const now = video.currentTime;
                  const buffered = video.buffered;
                  for (let index = 0; index < buffered.length; index += 1) {
                    const start = buffered.start(index);
                    const end = buffered.end(index);
                    if (now >= start - 0.25 && now <= end + 0.25) {
                      forwardBufferSec = Math.max(0, end - now);
                      break;
                    }
                  }
                } catch {
                  forwardBufferSec = 0;
                }
              }
              let bandwidthBps = instance.bandwidthEstimate;
              if (!Number.isFinite(bandwidthBps) || bandwidthBps <= 0) {
                const stats = data.frag.stats as unknown as {
                  loadedBytes?: number;
                  loading?: { first?: number; end?: number };
                };
                const loadedBytes = Number(stats?.loadedBytes ?? 0);
                const first = Number(stats?.loading?.first ?? 0);
                const end = Number(stats?.loading?.end ?? 0);
                if (loadedBytes > 0 && end > first) {
                  bandwidthBps = (loadedBytes * 8) / ((end - first) / 1000);
                }
              }
              const decision = liveAbrController.evaluateFragment({
                currentLevel,
                bandwidthBps: Number.isFinite(bandwidthBps) ? bandwidthBps : 0,
                forwardBufferSec,
              });
              try {
                instance.autoLevelCapping = decision.cappedMaxLevel;
                if (
                  decision.action === 'downgrade' &&
                  typeof decision.targetLevel === 'number' &&
                  decision.targetLevel >= 0
                ) {
                  instance.nextLevel = decision.targetLevel;
                }
              } catch {
                // Ignore capping/switch errors before the next fragment.
              }
            });
          }
          let hlsRecoveryAttempts = 0;
          instance.on(Hls.Events.ERROR, (_event, data) => {
            const errorType = String(data.type ?? '');
            const errorDetails = String(data.details ?? '');
            const isKeySystemError =
              errorType === 'keySystemError' || errorType === Hls.ErrorTypes.KEY_SYSTEM_ERROR;
            const isKeyLoadError =
              errorDetails === 'keyLoadError' || errorDetails === 'keyLoadTimeOut';
            if (isKeySystemError || isKeyLoadError) {
              if (!data.fatal && !isKeyLoadError) {
                return;
              }
              reportError(
                isKeyLoadError
                  ? `DRM 密钥加载失败（${errorDetails}）：请检查播放清单是否包含 ClearKey 标签，以及 /drm 代理是否指向 drm-license 服务。`
                  : `DRM 解密/许可获取失败（${errorType} / ${errorDetails}）：请确认 PlayToken 未过期且未被使用，并检查 drm-license 的 /drm/v1/clearkey 服务是否可用。`,
              );
              return;
            }
            if (
              mode === 'live' &&
              LIVE_HLS_RECOVERABLE_STALL_DETAILS.has(errorDetails)
            ) {
              const stale = isLiveHlsPlaybackStale(
                video,
                instance.liveSyncPosition,
              );
              const sustainedStall =
                bufferingRef.current || video.readyState <= 2;
              const nowMs = Date.now();
              if (
                (stale || sustainedStall) &&
                nowMs - liveHlsStallResyncAtRef.current >=
                  LIVE_HLS_STALL_RESYNC_COOLDOWN_MS
              ) {
                liveHlsStallResyncAtRef.current = nowMs;
                const requested = activeQualityIdRef.current;
                const requestedAuto =
                  requested === '' || isAutoQualityId(requested);
                let targetLevel: number | undefined = -1;
                if (!requestedAuto) {
                  const resolvedIndex = resolveHlsLevelIndex(
                    hlsLevelsRef.current,
                    requested,
                  );
                  targetLevel = resolvedIndex >= 0 ? resolvedIndex : undefined;
                }
                runLiveHlsResync(instance, video, targetLevel);
                return;
              }
            }
            if (!data.fatal) {
              return;
            }
            if (
              hlsRecoveryAttempts < 1 &&
              data.type === Hls.ErrorTypes.NETWORK_ERROR
            ) {
              hlsRecoveryAttempts += 1;
              try {
                instance.startLoad();
                return;
              } catch {
                // Fall through to reporting the fatal error.
              }
            }
            if (
              hlsRecoveryAttempts < 1 &&
              data.type === Hls.ErrorTypes.MEDIA_ERROR
            ) {
              hlsRecoveryAttempts += 1;
              try {
                instance.recoverMediaError();
                return;
              } catch {
                // Fall through to reporting the fatal error.
              }
            }
            reportError(`hls.js 播放失败：${data.type} / ${data.details}`);
          });
          instance.attachMedia(video);
          instance.loadSource(src);
        } catch (error) {
          reportError(
            `hls.js 初始化失败：${error instanceof Error ? error.message : String(error)}`,
          );
        }
      } else if (video.canPlayType('application/vnd.apple.mpegurl') !== '') {
        managedSource = true;
        video.src = src;
        video.load();
      } else {
        reportError('当前浏览器不支持 HLS 播放');
      }
    } else if (resolvedStreamType === 'dash') {
      if (drmEnabled && drmPlayToken.trim() === '') {
        reportError(
          '该视频已启用 DRM 加密，但未获取到播放授权 PlayToken，无法完成 ClearKey 解密播放。请刷新页面或重新获取播放许可。',
        );
      } else {
        void (async () => {
          try {
            shaka.polyfill.installAll();
            if (!shaka.Player.isBrowserSupported()) {
              reportError(
                '当前浏览器不支持 Shaka Player DASH 播放（缺少 MSE / EME 支持）',
              );
              return;
            }
            if (cancelled) {
              return;
            }
            const player = new shaka.Player();
            shakaPlayer = player;
            shakaPlayerRef.current = player;
            shakaLevelsRef.current = [];
            shakaTracksRef.current = [];
            await player.attach(video);
            if (cancelled || shakaPlayer !== player) {
              try {
                await player.destroy();
              } catch {
                // Ignore destroy errors after unmount/source switch.
              }
              return;
            }

            const clearKeyConfig = buildShakaClearKeyConfig({
              enabled: drmEnabled,
              videoId: drmVideoId,
              playToken: drmPlayToken,
              licenseEndpoint: drmLicenseEndpoint,
            });
            if (drmEnabled) {
              if (clearKeyConfig.licenseUrl !== '') {
                player.configure({
                  drm: {
                    servers: {
                      [clearKeyConfig.keySystem]: clearKeyConfig.licenseUrl,
                    },
                  },
                });
              }
              const networkingEngine = player.getNetworkingEngine();
              if (networkingEngine) {
                networkingEngine.registerRequestFilter((requestType, request) => {
                  if (
                    requestType !== shaka.net.NetworkingEngine.RequestType.LICENSE
                  ) {
                    return;
                  }
                  const headers = request.headers ?? {};
                  for (const [key, value] of Object.entries(
                    clearKeyConfig.headers,
                  )) {
                    headers[key] = value;
                  }
                  request.headers = headers;
                });
              }
            }

            player.addEventListener('error', (event: Event) => {
              const detail =
                (event as unknown as { detail?: unknown }).detail ?? event;
              reportError(formatShakaErrorMessage(detail));
            });
            const notifyActive = (): void => {
              if (cancelled || shakaPlayer !== player) {
                return;
              }
              emitShakaActiveLevel(
                player,
                shakaLevelsRef.current,
                shakaTracksRef.current,
                activeQualityIdRef.current,
                onActiveLevelChangeRef.current,
              );
            };
            player.addEventListener('adaptation', notifyActive);
            player.addEventListener('variantchanged', notifyActive);

            let pendingResumeTime: number | null = null;
            const pendingResume = pendingResumeRef.current;
            if (pendingResume && pendingResume.key === currentResumeKey) {
              pendingResumeRef.current = null;
              pendingResumeTime = pendingResume.time;
            }
            const { startTime, source } = resolveShakaStartTime({
              pendingResumeTime,
              initialPositionSec: initialPositionRef.current,
              initialSeekApplied: initialSeekKeyRef.current === currentResumeKey,
            });
            if (startTime !== undefined) {
              await player.load(src, startTime);
            } else {
              await player.load(src);
            }
            if (cancelled || shakaPlayer !== player) {
              return;
            }
            if (startTime !== undefined && startTime > 0) {
              const mediaDuration = video.duration;
              const maxTime =
                Number.isFinite(mediaDuration) && mediaDuration > 0
                  ? Math.max(0, mediaDuration - 0.25)
                  : startTime;
              const clampedTarget = Math.min(startTime, maxTime);
              const currentTime = Number.isFinite(video.currentTime)
                ? video.currentTime
                : 0;
              if (clampedTarget > 0 && Math.abs(currentTime - clampedTarget) > 2) {
                try {
                  video.currentTime = clampedTarget;
                } catch {
                  // Ignore seek errors right after Shaka finishes loading.
                }
              }
              const applied =
                Number.isFinite(video.currentTime) && video.currentTime > 0
                  ? video.currentTime
                  : clampedTarget;
              lastTimeRef.current = applied;
              onVideoTimeUpdateRef.current?.(applied);
              if (source === 'initial') {
                initialSeekKeyRef.current = currentResumeKey;
                onInitialPositionAppliedRef.current?.(applied);
              }
            }
            const tracks = player.getVariantTracks();
            const levels = mapShakaVariantTracksToLevels(tracks);
            shakaTracksRef.current = tracks;
            shakaLevelsRef.current = levels;
            onHlsLevelsChangeRef.current?.(levels);
            applyShakaQualitySelection(
              player,
              levels,
              tracks,
              activeQualityIdRef.current,
            );
            notifyActive();
          } catch (error) {
            reportError(
              `Shaka Player 初始化/加载 DASH 失败：${error instanceof Error ? error.message : String(error)}`,
            );
          }
        })();
      }
    } else {
      managedSource = true;
      video.src = src;
      video.load();
    }

    return () => {
      cancelled = true;
      clearHlsSwitchWatchdog();
      clearHlsResync();
      liveHlsStallResyncAtRef.current = 0;
      if (mpegtsUnloadListener) {
        window.removeEventListener('beforeunload', mpegtsUnloadListener);
        window.removeEventListener('pagehide', mpegtsUnloadListener);
        mpegtsUnloadListener = null;
      }
      if (mpegtsPlayer) {
        const player = mpegtsPlayer;
        mpegtsPlayer = null;
        const engine = getMpegtsEngineInternals(player);
        if (mpegtsPlayerRef.current === player) {
          mpegtsPlayerRef.current = null;
        }
        try {
          player.pause();
        } catch {
          // Ignore destroy errors.
        }
        try {
          player.unload();
        } catch {
          // Ignore unload errors.
        }
        stabilizeMpegtsEngine(engine);
        try {
          player.detachMediaElement();
        } catch {
          // Ignore detach errors.
        }
        try {
          player.destroy();
        } catch {
          // Ignore destroy errors.
        }
        stabilizeMpegtsEngine(engine);
      }
      if (hlsInstance) {
        const instance = hlsInstance;
        hlsInstance = null;
        if (hlsInstanceRef.current === instance) {
          hlsInstanceRef.current = null;
        }
        if (liveAbrControllerRef.current === liveAbrController) {
          liveAbrControllerRef.current = null;
        }
        liveAbrController = null;
        try {
          instance.stopLoad();
        } catch {
          // Ignore stop errors.
        }
        try {
          instance.detachMedia();
        } catch {
          // Ignore detach errors.
        }
        try {
          instance.destroy();
        } catch {
          // Ignore destroy errors.
        }
      }
      if (shakaPlayer) {
        const player = shakaPlayer;
        shakaPlayer = null;
        if (shakaPlayerRef.current === player) {
          shakaPlayerRef.current = null;
        }
        try {
          const destruction = player.destroy();
          if (destruction && typeof destruction.catch === 'function') {
            destruction.catch(() => undefined);
          }
        } catch {
          // Ignore destroy errors.
        }
      }
      hlsLevelsRef.current = [];
      shakaLevelsRef.current = [];
      shakaTracksRef.current = [];
      video.removeEventListener('loadedmetadata', handleLoadedMetadata);
      if (managedSource) {
        try {
          video.pause();
        } catch {
          // Ignore pause errors.
        }
        try {
          video.removeAttribute('src');
          video.src = '';
          video.load();
        } catch {
          // Ignore reset errors.
        }
      }
    };
  }, [
    normalizedVideoSrc,
    resolvedStreamType,
    mode,
    videoRef,
    restorePendingTime,
    applyInitialPosition,
    drmEnabled,
    drmVideoId,
    drmPlayToken,
    drmLicenseEndpoint,
    clearHlsSwitchWatchdog,
    clearHlsResync,
    runLiveHlsResync,
    hlsReloadNonce,
  ]);

  // Apply quality changes directly onto the active hls.js instance without
  // recreating the player or resetting playback position.
  useEffect(() => {
    const instance = hlsInstanceRef.current;
    if (!instance || resolvedStreamType !== 'hls') {
      return;
    }
    const auto = activeQualityId === '' || isAutoQualityId(activeQualityId);
    const targetIndex = auto
      ? -1
      : resolveHlsLevelIndex(hlsLevelsRef.current, activeQualityId);
    const liveAbrController = liveAbrControllerRef.current;
    const syncLiveAbrPolicy = (): void => {
      if (mode !== 'live' || !liveAbrController) {
        return;
      }
      liveAbrController.setAutoEnabled(auto);
      try {
        if (auto) {
          liveAbrController.reset();
          instance.autoLevelCapping = liveAbrController.getCappedMaxLevel();
        } else {
          instance.autoLevelCapping = -1;
        }
      } catch {
        // Ignore capping errors before manifest is ready.
      }
    };

    if (mode === 'live') {
      const video = videoRef.current;
      if (!video) {
        syncLiveAbrPolicy();
        return;
      }
      if (hlsLevelsRef.current.length === 0) {
        // MANIFEST_PARSED applies the active quality once levels are known.
        syncLiveAbrPolicy();
        return;
      }
      const stalled =
        bufferingRef.current ||
        video.readyState <= 2 ||
        isLiveHlsPlaybackStale(video, instance.liveSyncPosition);
      if (stalled) {
        const resyncTarget = auto
          ? -1
          : targetIndex >= 0
            ? targetIndex
            : undefined;
        runLiveHlsResync(instance, video, resyncTarget);
        syncLiveAbrPolicy();
        return;
      }
      try {
        applyHlsQualitySwitch(instance, {
          mode: 'live',
          qualityId: activeQualityId,
          targetIndex,
        });
      } catch {
        // Ignore level switch errors before manifest is ready.
      }
      syncLiveAbrPolicy();
      clearHlsSwitchWatchdog();
      if (auto || targetIndex >= 0) {
        hlsPendingSwitchRef.current = { auto, targetIndex };
        hlsSwitchWatchdogRef.current = window.setTimeout(() => {
          hlsSwitchWatchdogRef.current = null;
          const pending = hlsPendingSwitchRef.current;
          hlsPendingSwitchRef.current = null;
          if (!pending) {
            return;
          }
          const current = hlsInstanceRef.current;
          const currentVideo = videoRef.current;
          if (!current || current !== instance || !currentVideo) {
            return;
          }
          if (pending.auto) {
            if (current.autoLevelEnabled) {
              return;
            }
          } else if (current.currentLevel === pending.targetIndex) {
            return;
          }
          const resyncTarget = pending.auto
            ? -1
            : pending.targetIndex >= 0
              ? pending.targetIndex
              : undefined;
          if (resyncTarget === undefined) {
            return;
          }
          runLiveHlsResync(current, currentVideo, resyncTarget);
          const activeAbrController = liveAbrControllerRef.current;
          if (activeAbrController) {
            activeAbrController.setAutoEnabled(pending.auto);
            try {
              current.autoLevelCapping = pending.auto
                ? activeAbrController.getCappedMaxLevel()
                : -1;
            } catch {
              // Ignore capping errors while forcing a live level switch.
            }
          }
        }, LIVE_HLS_SWITCH_WATCHDOG_MS);
      }
      return;
    }

    try {
      applyHlsQualitySwitch(instance, {
        mode: 'vod',
        qualityId: activeQualityId,
        targetIndex,
      });
    } catch {
      // Ignore level switch errors before manifest is ready.
    }
  }, [
    activeQualityId,
    mode,
    normalizedVideoSrc,
    resolvedStreamType,
    clearHlsSwitchWatchdog,
    runLiveHlsResync,
  ]);

  // Apply manual/auto quality changes onto the active Shaka Player instance
  // without recreating the player or flushing the buffer.
  useEffect(() => {
    const player = shakaPlayerRef.current;
    if (!player || resolvedStreamType !== 'dash') {
      return;
    }
    applyShakaQualitySelection(
      player,
      shakaLevelsRef.current,
      shakaTracksRef.current,
      activeQualityId,
    );
  }, [activeQualityId, normalizedVideoSrc, resolvedStreamType]);

  // Sync real <video> muted / volume / playbackRate from controlled props.
  useEffect(() => {
    if (!normalizedVideoSrc) {
      return;
    }
    const video = videoRef.current;
    if (!video) {
      return;
    }
    video.muted = muted || policyMuted;
    video.volume = clamp(volume, 0, 1);
    video.playbackRate = playbackRate;
  }, [normalizedVideoSrc, muted, volume, playbackRate, policyMuted, videoRef]);

  // Play/pause real <video>; retry muted when browser autoplay policy rejects sound.
  useEffect(() => {
    if (!normalizedVideoSrc) {
      return undefined;
    }
    const video = videoRef.current;
    if (!video) {
      return undefined;
    }
    if (!playing) {
      if (mode === 'live') {
        const flvPlayer = mpegtsPlayerRef.current;
        const result = pauseLivePlayback({
          mode: 'live',
          video,
          hls: hlsInstanceRef.current,
          flvPlayer,
        });
        if (result.unloadedFlv || flvPlayer) {
          stabilizeUnloadedMpegtsPlayer(flvPlayer);
        }
        wasLivePausedRef.current = result.wasLivePaused;
      } else {
        try {
          video.pause();
        } catch {
          // Ignore pause errors.
        }
      }
      return undefined;
    }
    let disposeLiveResume: (() => void) | null = null;
    if (mode === 'live' && wasLivePausedRef.current) {
      wasLivePausedRef.current = false;
      const resumed = resumeLivePlayback({
        mode: 'live',
        wasLivePaused: true,
        video,
        hls: hlsInstanceRef.current,
        flvPlayer: mpegtsPlayerRef.current,
        events: {
          fragBuffered: Hls.Events.FRAG_BUFFERED,
          levelUpdated: Hls.Events.LEVEL_UPDATED,
        },
      });
      disposeLiveResume = resumed.dispose;
    }
    if (video.ended) {
      try {
        video.currentTime = 0;
      } catch {
        // Ignore seek errors while ended.
      }
    }
    let cancelled = false;
    const attemptPlay = (): void => {
      if (cancelled || !video.paused) {
        return;
      }
      let attempt: Promise<void> | undefined;
      try {
        attempt = video.play();
      } catch {
        return;
      }
      if (attempt && typeof attempt.catch === 'function') {
        attempt.catch((error: unknown) => {
          if (cancelled || video.muted) {
            return;
          }
          const name =
            error && typeof error === 'object' && 'name' in error
              ? String((error as { name?: unknown }).name)
              : '';
          const message = error instanceof Error ? error.message : String(error);
          if (name === 'NotAllowedError' || /autoplay|not allowed/i.test(message)) {
            video.muted = true;
            setPolicyMuted(true);
            const retry = video.play();
            if (retry && typeof retry.catch === 'function') {
              retry.catch(() => undefined);
            }
          }
        });
      }
    };
    attemptPlay();
    video.addEventListener('canplay', attemptPlay);
    video.addEventListener('loadedmetadata', attemptPlay);
    return () => {
      cancelled = true;
      video.removeEventListener('canplay', attemptPlay);
      video.removeEventListener('loadedmetadata', attemptPlay);
      disposeLiveResume?.();
    };
  }, [normalizedVideoSrc, resolvedStreamType, playing, videoRef, mode, hlsReloadNonce]);

  useEffect(() => {
    if (normalizedVideoSrc && Number.isFinite(currentTime) && currentTime > 0) {
      lastTimeRef.current = currentTime;
    }
  }, [currentTime, normalizedVideoSrc]);

  const seekTo = useCallback(
    (seconds: number) => {
      if (!Number.isFinite(seconds)) {
        return;
      }
      const upper = Number.isFinite(duration) && duration > 0 ? duration : Math.max(0, seconds);
      seekTargetRef.current = clamp(seconds, 0, upper);
      const video = videoRef.current;
      if (normalizedVideoSrc && video) {
        try {
          const maxDuration =
            Number.isFinite(video.duration) && video.duration > 0 ? video.duration : duration;
          const target = clamp(seconds, 0, maxDuration);
          video.currentTime = target;
          lastTimeRef.current = target;
          seekTargetRef.current = target;
        } catch {
          // Ignore seek errors before metadata is ready.
        }
      }
      onSeek(seconds);
    },
    [normalizedVideoSrc, duration, onSeek, videoRef],
  );

  const seekBy = useCallback(
    (delta: number) => {
      const target = clamp(currentTime + delta, 0, duration);
      seekTo(target);
      onSeekEndRef.current?.(target);
    },
    [currentTime, duration, seekTo],
  );

  const handleMuteButton = (): void => {
    if (policyMuted) {
      if (videoRef.current) {
        videoRef.current.muted = false;
      }
      setPolicyMuted(false);
      if (muted) {
        onToggleMute();
      }
      return;
    }
    onToggleMute();
  };

  const handleVolumeInput = (value: number): void => {
    if (value > 0 && policyMuted) {
      if (videoRef.current) {
        videoRef.current.muted = false;
      }
      setPolicyMuted(false);
    }
    onVolumeChange(value);
  };

  const toggleFullscreen = useCallback(() => {
    const element = stageRef.current;
    if (!element) {
      return;
    }
    if (document.fullscreenElement) {
      void document.exitFullscreen?.().catch(() => undefined);
      return;
    }
    const request = element.requestFullscreen;
    if (typeof request === 'function') {
      void request.call(element).catch(() => undefined);
    }
  }, []);

  const ratioFromPointer = (event: ReactPointerEvent<HTMLDivElement>): number => {
    const target = progressRef.current ?? event.currentTarget;
    const rect = target.getBoundingClientRect();
    if (rect.width <= 0) {
      return 0;
    }
    return clamp((event.clientX - rect.left) / rect.width, 0, 1);
  };

  const handleSeekPointerDown = (event: ReactPointerEvent<HTMLDivElement>): void => {
    if (mode !== 'vod') {
      return;
    }
    event.currentTarget.setPointerCapture?.(event.pointerId);
    draggingRef.current = true;
    const ratio = ratioFromPointer(event);
    setHoverRatio(ratio);
    seekTo(ratio * duration);
    showControls();
  };

  const handleSeekPointerMove = (event: ReactPointerEvent<HTMLDivElement>): void => {
    if (mode !== 'vod') {
      return;
    }
    const ratio = ratioFromPointer(event);
    setHoverRatio(ratio);
    if (draggingRef.current) {
      seekTo(ratio * duration);
    }
  };

  const handleSeekPointerUp = (event: ReactPointerEvent<HTMLDivElement>): void => {
    if (mode !== 'vod') {
      return;
    }
    const wasDragging = draggingRef.current;
    draggingRef.current = false;
    if (event.currentTarget.hasPointerCapture?.(event.pointerId)) {
      event.currentTarget.releasePointerCapture(event.pointerId);
    }
    if (wasDragging) {
      onSeekEndRef.current?.(seekTargetRef.current);
    }
  };

  const handleProgressKeyDown = (event: ReactKeyboardEvent<HTMLDivElement>): void => {
    if (mode !== 'vod') {
      return;
    }
    if (event.key === 'ArrowLeft') {
      event.preventDefault();
      seekBy(-5);
      showControls();
    } else if (event.key === 'ArrowRight') {
      event.preventDefault();
      seekBy(5);
      showControls();
    }
  };

  const progressRatio = duration > 0 ? clamp(currentTime / duration, 0, 1) : 0;
  const hoverFrame = hoverRatio === null ? 0 : Math.floor(hoverRatio * 60);
  const hoverTimeSec = hoverRatio === null ? 0 : hoverRatio * duration;

  const pkProgress = useMemo(() => {
    if (!pk) {
      return null;
    }
    return computePkProgress(pk.homeScore, pk.awayScore);
  }, [pk]);

  const showControlsClass = controlsVisible ? 'is-visible' : 'is-hidden';

  return (
    <div
      ref={stageRef}
      className={`player-stage ${reducedMotion ? 'reduce-motion' : ''} ${isFullscreen ? 'is-fullscreen' : ''}`.trim()}
      onPointerMove={showControls}
      onKeyDown={showControls}
      aria-label={`${title} 播放器`}
    >
      {/* z-10: video render layer (real <video> fed by local Canvas captureStream) */}
      <div
        ref={hostRef}
        className="player-layer layer-video z-10"
        onClick={() => {
          if (!offlineMessage) {
            onTogglePlay();
          }
        }}
        onDoubleClick={toggleFullscreen}
      >
        <video
          key={normalizedVideoSrc || (mode === 'vod' ? 'demo-stream' : 'no-stream')}
          ref={videoRef}
          className="player-video"
          src={resolvedStreamType === 'mp4' ? normalizedVideoSrc : undefined}
          loop={mode === 'live'}
          playsInline
          muted={normalizedVideoSrc ? effectiveMuted : true}
          preload={normalizedVideoSrc ? 'metadata' : undefined}
          onLoadedMetadata={(event) => {
            const restored = restorePendingTime(event.currentTarget);
            if (!restored) {
              applyInitialPosition(event.currentTarget);
            }
            if (normalizedVideoSrc && Number.isFinite(event.currentTarget.duration) && event.currentTarget.duration > 0) {
              onVideoDuration?.(event.currentTarget.duration);
            }
          }}
          onDurationChange={(event) => {
            if (normalizedVideoSrc && Number.isFinite(event.currentTarget.duration) && event.currentTarget.duration > 0) {
              onVideoDuration?.(event.currentTarget.duration);
            }
          }}
          onWaiting={(event) => {
            bufferingRef.current = true;
            const mediaTime = event.currentTarget.currentTime;
            if (Number.isFinite(mediaTime)) {
              lastTimeRef.current = mediaTime;
            }
          }}
          onStalled={(event) => {
            bufferingRef.current = true;
            const mediaTime = event.currentTarget.currentTime;
            if (Number.isFinite(mediaTime)) {
              lastTimeRef.current = mediaTime;
            }
          }}
          onPlaying={() => {
            bufferingRef.current = false;
            setStreamErrorMessage(null);
          }}
          onCanPlay={() => {
            bufferingRef.current = false;
          }}
          onTimeUpdate={(event) => {
            if (!normalizedVideoSrc) {
              return;
            }
            const mediaTime = event.currentTarget.currentTime;
            if (!Number.isFinite(mediaTime)) {
              return;
            }
            // While waiting/stalled the media clock is authoritative and must
            // not advance; ignore duplicate/backward timeupdate events so a
            // quality-switch buffer never jumps the timeline (BUG-001).
            if (bufferingRef.current && mediaTime <= lastTimeRef.current) {
              return;
            }
            lastTimeRef.current = mediaTime;
            onVideoTimeUpdate?.(mediaTime);
          }}
          onEnded={(event) => {
            if (!normalizedVideoSrc) {
              return;
            }
            const video = event.currentTarget;
            // Guard against a transient buffering gap being reported as an
            // early end before the real end of the VOD timeline.
            if (
              bufferingRef.current &&
              Number.isFinite(video.duration) &&
              video.duration > 0 &&
              video.duration - video.currentTime > 0.5
            ) {
              return;
            }
            onVideoEnded?.();
          }}
        />
      </div>

      {offlineMessage ? (
        <div className="player-offline-mask z-20" role="status" aria-live="polite">
          <RadioTower size={36} aria-hidden="true" />
          <p className="player-offline-title">主播暂未推流</p>
          <p className="player-offline-message">{offlineMessage}</p>
          {onOfflineAction ? (
            <button
              type="button"
              className="btn btn-primary btn-sm player-offline-action"
              onClick={(event) => {
                event.stopPropagation();
                onOfflineAction();
              }}
            >
              <RefreshCw size={14} aria-hidden="true" />
              <span>{offlineActionLabel}</span>
            </button>
          ) : null}
        </div>
      ) : null}

      {streamErrorMessage && !offlineMessage ? (
        <div className="player-offline-mask z-20" role="alert" aria-live="assertive">
          <Lock size={36} aria-hidden="true" />
          <p className="player-offline-title">无法解密播放</p>
          <p className="player-offline-message">{streamErrorMessage}</p>
        </div>
      ) : null}

      {/* z-20: anti-screen-recording dynamic watermark */}
      <WatermarkLayer
        displayText={watermarkText}
        config={watermarkConfig}
        paused={!playing}
        onTamperDetected={(reason) => {
          if (onWatermarkTamper) {
            onWatermarkTamper(reason);
          }
        }}
      />

      {/* z-30: canvas danmaku layer */}
      <DanmakuLayer items={danmakuItems} enabled={danmakuEnabled} reducedMotion={reducedMotion} />

      {/* z-40: PK energy bar + gift effect queue */}
      <div className="player-layer layer-effects z-40" aria-hidden={!pk && giftBanners.length === 0 && !giftFullscreen}>
        {pk && pkProgress ? (
          <div className="pk-overlay" role="group" aria-label="连麦 PK 实时能量条">
            <div className="pk-head">
              <span className="pk-side pk-side-home">
                <span className="pk-name">{pk.homeName}</span>
                <span className="pk-score tabular-nums">{formatCompactK(pk.homeScore)}</span>
              </span>
              <span className="pk-vs-badge">
                <span>VS</span>
                <span className="tabular-nums">{formatClock(pk.countdownSeconds)}</span>
              </span>
              <span className="pk-side pk-side-away">
                <span className="pk-score tabular-nums">{formatCompactK(pk.awayScore)}</span>
                <span className="pk-name">{pk.awayName}</span>
              </span>
            </div>
            <div className="pk-track">
              <div
                className="pk-bar pk-bar-home"
                style={{ width: `${pkProgress.homePercent}%`, background: pkProgress.homeColor }}
              >
                <span className="tabular-nums">{Math.round(pkProgress.homePercent)}%</span>
              </div>
              <div
                className="pk-bar pk-bar-away"
                style={{ width: `${pkProgress.awayPercent}%`, background: pkProgress.awayColor }}
              >
                <span className="tabular-nums">{Math.round(pkProgress.awayPercent)}%</span>
              </div>
            </div>
          </div>
        ) : null}

        {giftBanners.length > 0 ? (
          <div className="gift-banners" aria-live="polite">
            {giftBanners.map((entry) => {
              const Icon = giftIconForKey(entry.giftId);
              return (
                <div
                  key={entry.id}
                  className={`gift-banner ${entry.animated && effectsEnabled ? 'is-animated' : 'is-static'}`}
                  style={{ borderColor: `${entry.accentColor}88` }}
                >
                  <span className="gift-banner-icon" style={{ background: `${entry.accentColor}26`, color: entry.accentColor }}>
                    <Icon size={16} aria-hidden="true" />
                  </span>
                  <span className="gift-banner-text">
                    <strong>{entry.senderName}</strong> 送出 {entry.giftName}
                  </span>
                  <span className="gift-banner-count tabular-nums">×{entry.comboCount}</span>
                </div>
              );
            })}
          </div>
        ) : null}

        {giftFullscreen ? (
          <div
            className={`gift-fullscreen ${giftFullscreen.animated && effectsEnabled ? 'is-animated' : 'is-static'}`}
            aria-live="polite"
          >
            <div className="gift-fullscreen-rings" aria-hidden="true" />
            <div
              className="gift-fullscreen-icon"
              style={{ background: `radial-gradient(circle at 30% 25%, ${giftFullscreen.accentColor}, #7f1d1d)`, color: '#fff' }}
            >
              {(() => {
                const Icon = giftIconForKey(giftFullscreen.giftId);
                return <Icon size={54} aria-hidden="true" />;
              })()}
            </div>
            <div className="gift-fullscreen-title">
              {giftFullscreen.senderName} 送出 {giftFullscreen.giftName}
            </div>
            <div className="gift-fullscreen-combo tabular-nums">×{giftFullscreen.comboCount}</div>
          </div>
        ) : null}
      </div>

      {/* z-50: top badges + bottom custom control bar */}
      <div className={`player-layer layer-controls z-50 ${showControlsClass}`.trim()} aria-hidden={!controlsVisible}>
        <div className="player-top-row">
          <div className="player-top-left">
            {onBack ? (
              <button type="button" className="player-back-btn" aria-label="返回" onClick={onBack}>
                <ChevronLeft size={18} aria-hidden="true" />
              </button>
            ) : null}
            {overlayTopLeft}
          </div>
          <div className="player-top-right">
            {drmLabel ? (
              <span className="player-badge player-badge-drm">
                <Lock size={13} aria-hidden="true" />
                <span>{drmLabel}</span>
              </span>
            ) : null}
            {qualityStatusLabel ? (
              <span className="player-badge player-badge-quality" role="status" aria-live="polite">
                <span>{qualityStatusLabel}</span>
              </span>
            ) : null}
          </div>
        </div>

        {!playing && !offlineMessage ? (
          <button
            type="button"
            className="center-play-button"
            aria-label="播放视频"
            onClick={(event) => {
              event.stopPropagation();
              onTogglePlay();
            }}
          >
            <Play size={28} aria-hidden="true" fill="currentColor" />
          </button>
        ) : null}

        <div className="player-controls-panel">
          <div
            ref={progressRef}
            className={`progress-track ${mode === 'live' ? 'is-live' : ''}`.trim()}
            role={mode === 'vod' ? 'slider' : undefined}
            tabIndex={mode === 'vod' ? 0 : -1}
            aria-label={mode === 'vod' ? '播放进度' : '直播进度'}
            aria-valuemin={mode === 'vod' ? 0 : undefined}
            aria-valuemax={mode === 'vod' ? Math.round(duration) : undefined}
            aria-valuenow={mode === 'vod' ? Math.round(currentTime) : undefined}
            aria-valuetext={mode === 'vod' ? `${formatClock(currentTime)} / ${formatClock(duration)}` : undefined}
            onPointerDown={handleSeekPointerDown}
            onPointerMove={handleSeekPointerMove}
            onPointerUp={handleSeekPointerUp}
            onPointerCancel={handleSeekPointerUp}
            onPointerLeave={() => {
              if (!draggingRef.current) {
                setHoverRatio(null);
              }
            }}
            onKeyDown={handleProgressKeyDown}
          >
            <div className="progress-rail" />
            <div className="progress-fill" style={{ width: `${progressRatio * 100}%` }} />
            <div className="progress-thumb" style={{ left: `${progressRatio * 100}%` }} />
            {mode === 'vod' && hoverRatio !== null && showSpritePreview ? (
              <div
                className="sprite-preview-pop"
                style={{ left: `${clamp(hoverRatio * 100, 8, 92)}%` }}
              >
                <SpritePreview
                  cover={cover}
                  seed={seed}
                  frameIndex={hoverFrame}
                  spriteUrl={spriteUrl}
                  timeSec={hoverTimeSec}
                />
                <span className="sprite-preview-time tabular-nums">{formatClock(hoverTimeSec)}</span>
              </div>
            ) : null}
          </div>

          <div className="controls-row">
            <div className="controls-left">
              <button
                type="button"
                className="control-btn control-btn-primary"
                aria-label={playing ? '暂停' : '播放'}
                onClick={onTogglePlay}
              >
                {playing ? <Pause size={20} aria-hidden="true" fill="currentColor" /> : <Play size={20} aria-hidden="true" fill="currentColor" />}
              </button>
              {mode === 'vod' ? (
                <>
                  <button
                    type="button"
                    className="control-btn control-skip-btn"
                    aria-label="后退 10 秒"
                    onClick={() => seekBy(-10)}
                  >
                    <RotateCcw size={17} aria-hidden="true" />
                    <span className="skip-num tabular-nums">10</span>
                  </button>
                  <button
                    type="button"
                    className="control-btn control-skip-btn"
                    aria-label="前进 10 秒"
                    onClick={() => seekBy(10)}
                  >
                    <RotateCw size={17} aria-hidden="true" />
                    <span className="skip-num tabular-nums">10</span>
                  </button>
                </>
              ) : null}
              <button type="button" className="control-btn" aria-label={effectiveMuted ? '取消静音' : '静音'} onClick={handleMuteButton}>
                {effectiveMuted || volume <= 0 ? <VolumeX size={19} aria-hidden="true" /> : <Volume2 size={19} aria-hidden="true" />}
              </button>
              <input
                type="range"
                className="volume-slider"
                min={0}
                max={1}
                step={0.05}
                value={effectiveMuted ? 0 : volume}
                aria-label="音量调节"
                onChange={(event) => handleVolumeInput(Number(event.target.value))}
              />
              <span className="time-display tabular-nums">
                {mode === 'vod'
                  ? `${formatClock(currentTime)} / ${formatClock(duration)}`
                  : formatClock(currentTime)}
              </span>
            </div>

            <div className="controls-right" ref={popoverRef}>
              {mode === 'vod' && activeLine ? (
                <button
                  type="button"
                  className="control-pill"
                  aria-label="切换 CDN 线路"
                  aria-expanded={openMenu === 'line'}
                  onClick={() => setOpenMenu(openMenu === 'line' ? null : 'line')}
                >
                  {lineLoading ? <Spinner size={14} /> : <Layers size={14} aria-hidden="true" />}
                  <span>{activeLine.label}</span>
                </button>
              ) : null}
              {mode === 'live' && activeLine ? (
                <button
                  type="button"
                  className="control-pill"
                  aria-label="切换 CDN 线路"
                  aria-expanded={openMenu === 'line'}
                  onClick={() => setOpenMenu(openMenu === 'line' ? null : 'line')}
                >
                  {lineLoading ? <Spinner size={14} /> : <Layers size={14} aria-hidden="true" />}
                  <span>{activeLine.label}</span>
                </button>
              ) : null}
              {mode === 'vod' ? (
                <button
                  type="button"
                  className="control-pill tabular-nums"
                  aria-label="切换播放倍速"
                  aria-expanded={openMenu === 'speed'}
                  onClick={() => setOpenMenu(openMenu === 'speed' ? null : 'speed')}
                >
                  {playbackRate}x
                </button>
              ) : null}
              <button
                type="button"
                className="control-pill"
                aria-label="切换清晰度"
                aria-expanded={openMenu === 'quality'}
                onClick={() => setOpenMenu(openMenu === 'quality' ? null : 'quality')}
              >
                {qualityLoading ? <Spinner size={14} /> : null}
                <span>{activeQuality?.label ?? '清晰度'}</span>
              </button>
              {onCycleSubtitle ? (
                <button
                  type="button"
                  className="control-pill"
                  aria-label="切换字幕"
                  onClick={onCycleSubtitle}
                >
                  <Captions size={15} aria-hidden="true" />
                  <span>{subtitleLabel ?? '中/英'}</span>
                </button>
              ) : null}
              {mode === 'live' ? (
                <button
                  type="button"
                  className={`control-pill ${danmakuEnabled ? 'is-active' : 'is-off'}`}
                  aria-label="开启或关闭弹幕"
                  aria-pressed={danmakuEnabled}
                  onClick={onToggleDanmaku}
                >
                  <MessageSquare size={14} aria-hidden="true" />
                  <span>弹幕 {danmakuEnabled ? 'ON' : 'OFF'}</span>
                </button>
              ) : null}
              {mode === 'live' && onToggleEffects ? (
                <button
                  type="button"
                  className={`control-pill ${effectsEnabled ? 'is-active' : 'is-off'}`}
                  aria-label="开启或关闭礼物特效"
                  aria-pressed={effectsEnabled}
                  onClick={onToggleEffects}
                >
                  <Sparkles size={14} aria-hidden="true" />
                  <span>特效 {effectsEnabled ? 'ON' : 'OFF'}</span>
                </button>
              ) : null}
              <button
                type="button"
                className="control-btn"
                aria-label={isFullscreen ? '退出全屏' : '进入全屏'}
                onClick={toggleFullscreen}
              >
                {isFullscreen ? <Minimize size={19} aria-hidden="true" /> : <Maximize size={19} aria-hidden="true" />}
              </button>

              {openMenu !== null ? (
                <div className="player-popover z-60" role="menu" aria-label={
                  openMenu === 'quality' ? '清晰度选择' : openMenu === 'line' ? 'CDN 线路选择' : '倍速选择'
                }>
                  {openMenu === 'quality' ? (
                    <>
                      <div className="popover-head">
                        <span>清晰度</span>
                        {qualityLoading ? <span className="popover-loading"><Spinner size={13} /> 切换中…</span> : null}
                      </div>
                      {qualities.map((option) => {
                        const active = option.id === activeQualityId;
                        return (
                          <button
                            key={option.id}
                            type="button"
                            role="menuitemradio"
                            aria-checked={active}
                            className={`popover-item ${active ? 'is-active' : ''}`.trim()}
                            disabled={qualityLoading}
                            onClick={() => {
                              setOpenMenu(null);
                              onSelectQuality(option.id);
                            }}
                          >
                            <span className="popover-item-main">
                              <span>{option.label}</span>
                              {option.detail ? <span className="popover-item-detail">{option.detail}</span> : null}
                            </span>
                            {active ? <Check size={16} aria-hidden="true" /> : null}
                          </button>
                        );
                      })}
                    </>
                  ) : null}

                  {openMenu === 'line' ? (
                    <>
                      <div className="popover-head">
                        <span>CDN 线路</span>
                        {lineLoading ? <span className="popover-loading"><Spinner size={13} /> 切换中…</span> : null}
                      </div>
                      {lines.length === 0 ? (
                        <div className="popover-empty">暂无可用线路</div>
                      ) : (
                        lines.map((line) => {
                          const active = line.id === activeLineId;
                          return (
                            <button
                              key={line.id}
                              type="button"
                              role="menuitemradio"
                              aria-checked={active}
                              className={`popover-item ${active ? 'is-active' : ''}`.trim()}
                              disabled={lineLoading}
                              onClick={() => {
                                setOpenMenu(null);
                                onSelectLine(line.id);
                              }}
                            >
                              <span className="popover-item-main">
                                <span>{line.label}</span>
                                <span className="popover-item-detail">{line.url ? line.url.replace(/^https?:\/\//, '').split('/')[0] : line.provider}</span>
                              </span>
                              {active ? <Check size={16} aria-hidden="true" /> : null}
                            </button>
                          );
                        })
                      )}
                    </>
                  ) : null}

                  {openMenu === 'speed' ? (
                    <>
                      <div className="popover-head">
                        <span>播放倍速</span>
                      </div>
                      {SPEED_OPTIONS.map((speed) => {
                        const active = speed === playbackRate;
                        return (
                          <button
                            key={speed}
                            type="button"
                            role="menuitemradio"
                            aria-checked={active}
                            className={`popover-item ${active ? 'is-active' : ''}`.trim()}
                            onClick={() => {
                              setOpenMenu(null);
                              onPlaybackRateChange(speed);
                            }}
                          >
                            <span>{speed}x</span>
                            {active ? <Check size={16} aria-hidden="true" /> : null}
                          </button>
                        );
                      })}
                    </>
                  ) : null}
                </div>
              ) : null}
            </div>
          </div>
        </div>
      </div>
      {normalizedVideoSrc && policyMuted ? (
        <div className="player-sound-hint z-50" role="status">
          <VolumeX size={14} aria-hidden="true" />
          <span>浏览器已静音自动播放，点击音量图标开启声音</span>
        </div>
      ) : null}
    </div>
  );
}
