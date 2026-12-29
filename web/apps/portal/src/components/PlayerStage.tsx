/**
 * Thin React shell assembling `@media/player-sdk` QoE observation, kernel
 * matrix routing, CDN failover bridge, Shaka/hls.js/mpegts.js engines and the
 * `PlayerViewport` / `PlayerOverlays` / `PlayerControls` views (REQ-12.3).
 */

import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type {
  KeyboardEvent as ReactKeyboardEvent,
  PointerEvent as ReactPointerEvent,
} from 'react';
import type mpegts from 'mpegts.js';
import type Hls from 'hls.js';
import type shaka from 'shaka-player';
import { clamp } from '../lib/format.ts';
import {
  createPortalCdnFailoverBridge,
  resolvePortalPlayerKernel,
} from '../lib/playerSdkBridge.ts';
import { useDemoVideoStream } from '../hooks/useDemoVideoStream.ts';
import type { LiveAbrHysteresisController } from '../utils/liveAbrPolicy.ts';
import type { HlsLevelInfo } from '../lib/qualityControl.ts';
import {
  FALLBACK_COVER,
  type LineOption,
  type OpenMenu,
  type PkOverlayData,
  type PlayerStageProps,
  type QualityOption,
} from './player/playerStageTypes.ts';
import { mountShakaDashEngine } from './player/shakaDashEngine.ts';
import {
  mountHlsStreamEngine,
  mountMpegtsFlvEngine,
} from './player/hlsFlvEngines.ts';
import {
  usePlayerCdnFailover,
  usePlayerQoeObserver,
  usePlayerQualitySync,
  usePlayerTransportSync,
} from './player/usePlayerPlaybackEffects.ts';
import { PlayerViewport } from './player/PlayerViewport.tsx';
import { PlayerOverlays } from './player/PlayerOverlays.tsx';
import { PlayerControls } from './player/PlayerControls.tsx';

export type { LineOption, PkOverlayData, PlayerStageProps, QualityOption };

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
  const [hlsReloadNonce, setHlsReloadNonce] = useState(0);

  const onStreamErrorRef = useRef(onStreamError);
  onStreamErrorRef.current = onStreamError;
  const onSelectLineRef = useRef(onSelectLine);
  onSelectLineRef.current = onSelectLine;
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
  const cdnFailoverRef = useRef<ReturnType<typeof createPortalCdnFailoverBridge>>(null);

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
  const provider =
    lines.find((line) => line.url === normalizedVideoSrc)?.provider ||
    (normalizedVideoSrc.startsWith('/srs-live/')
      ? 'srs'
      : normalizedVideoSrc.startsWith('/minio-vod/')
        ? 'minio'
        : '');

  usePlayerQoeObserver({
    videoRef,
    normalizedVideoSrc,
    resourceId: props.resourceId,
    provider,
  });

  // Resolve playback kernel using `@media/player-sdk`'s platform/format matrix.
  const resolvedStreamType = useMemo<'flv' | 'hls' | 'dash' | 'mp4' | null>(() => {
    if (normalizedVideoSrc === '') return null;
    if (streamType !== 'auto') return streamType;
    const path = normalizedVideoSrc.split('?')[0]?.toLowerCase() ?? '';
    if (path.endsWith('.flv')) {
      const route = resolvePortalPlayerKernel(mode, ['flv']);
      return route.selection?.format === 'flv' ? 'flv' : 'flv';
    }
    if (path.endsWith('.m3u8')) {
      const route = resolvePortalPlayerKernel(mode, ['hls']);
      return route.selection?.format === 'hls' ? 'hls' : 'hls';
    }
    if (path.endsWith('.mpd')) {
      const route = resolvePortalPlayerKernel(mode, ['dash']);
      return route.selection?.format === 'dash' ? 'dash' : 'dash';
    }
    return 'mp4';
  }, [mode, normalizedVideoSrc, streamType]);

  usePlayerCdnFailover({
    lines,
    activeLineId,
    mode,
    resolvedStreamType,
    onSelectLineRef,
    cdnFailoverRef,
  });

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
    if (!dispose) return;
    try {
      dispose();
    } catch {
      // Ignore cleanup errors.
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
      setHlsReloadNonce((prev) => prev + 1);
    },
    [clearHlsResync, clearHlsSwitchWatchdog],
  );

  const scheduleHide = useCallback(() => {
    clearHideTimer();
    if (!playing || openMenu !== null || anyLoading) return;
    hideTimerRef.current = window.setTimeout(() => {
      hideTimerRef.current = null;
      setControlsVisible(false);
    }, 3000);
  }, [anyLoading, clearHideTimer, openMenu, playing]);

  const showControls = useCallback(() => {
    setControlsVisible(true);
    scheduleHide();
  }, [scheduleHide]);

  useEffect(() => {
    showControls();
    return () => clearHideTimer();
  }, [showControls, clearHideTimer]);

  useEffect(() => {
    if (openMenu === null) return undefined;
    const onPointerDown = (event: PointerEvent): void => {
      if (popoverRef.current && !popoverRef.current.contains(event.target as Node)) {
        setOpenMenu(null);
      }
    };
    const onKeyDown = (event: KeyboardEvent): void => {
      if (event.key === 'Escape') setOpenMenu(null);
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
      if (!pending || pending.key !== resumeKeyRef.current) return false;
      pendingResumeRef.current = null;
      if (!Number.isFinite(pending.time) || pending.time <= 0) return false;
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
      if (normalizedVideoSrc === '') return false;
      const target = initialPositionRef.current;
      if (!Number.isFinite(target) || target <= 0) return false;
      const key = resumeKeyRef.current;
      if (initialSeekKeyRef.current === key) return false;
      initialSeekKeyRef.current = key;
      const mediaDuration = video.duration;
      const maxTime =
        Number.isFinite(mediaDuration) && mediaDuration > 0
          ? Math.max(0, mediaDuration - 0.25)
          : target;
      const resolved = Math.min(target, maxTime);
      if (resolved <= 0) return false;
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

  // Mount / destroy the active stream engine (mpegts.js FLV, hls.js HLS, Shaka DASH, or MP4).
  useEffect(() => {
    const video = videoRef.current;
    const src = normalizedVideoSrc;
    if (!video || src === '' || resolvedStreamType === null) return undefined;
    setStreamErrorMessage(null);
    let cancelled = false;
    wasLivePausedRef.current = false;
    liveHlsStallResyncAtRef.current = 0;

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
      if (resolvedStreamType === 'dash') return;
      if (!restorePendingTime(video)) {
        applyInitialPosition(video);
      }
    };
    video.addEventListener('loadedmetadata', handleLoadedMetadata);

    bufferingRef.current = false;
    try {
      video.pause();
    } catch {
      // Ignore pause errors while resetting.
    }
    try {
      video.removeAttribute('src');
      video.srcObject = null;
      video.load();
    } catch {
      // Ignore reset errors.
    }

    let engineCleanup: () => void = () => undefined;
    let managedSource = false;

    if (resolvedStreamType === 'flv') {
      engineCleanup = mountMpegtsFlvEngine({
        video,
        src,
        mode,
        mpegtsPlayerRef,
        reportError,
      });
    } else if (resolvedStreamType === 'hls') {
      const mounted = mountHlsStreamEngine({
        video,
        src,
        mode,
        drmEnabled,
        drmVideoId,
        drmPlayToken,
        drmLicenseEndpoint,
        hlsInstanceRef,
        liveAbrControllerRef,
        hlsLevelsRef,
        activeQualityIdRef,
        hlsPendingSwitchRef,
        bufferingRef,
        liveHlsStallResyncAtRef,
        onHlsLevelsChangeRef,
        onActiveLevelChangeRef,
        clearHlsSwitchWatchdog,
        runLiveHlsResync,
        reportError,
      });
      engineCleanup = mounted.cleanup;
      managedSource = mounted.managedSource;
    } else if (resolvedStreamType === 'dash') {
      engineCleanup = mountShakaDashEngine({
        video,
        src,
        currentResumeKey,
        drmEnabled,
        drmVideoId,
        drmPlayToken,
        drmLicenseEndpoint,
        shakaPlayerRef,
        shakaLevelsRef,
        shakaTracksRef,
        activeQualityIdRef,
        pendingResumeRef,
        initialPositionRef,
        initialSeekKeyRef,
        lastTimeRef,
        onHlsLevelsChangeRef,
        onActiveLevelChangeRef,
        onVideoTimeUpdateRef,
        onInitialPositionAppliedRef,
        reportError,
      });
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
      engineCleanup();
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

  usePlayerQualitySync({
    mode,
    activeQualityId,
    normalizedVideoSrc,
    resolvedStreamType,
    videoRef,
    hlsInstanceRef,
    hlsLevelsRef,
    liveAbrControllerRef,
    bufferingRef,
    hlsPendingSwitchRef,
    hlsSwitchWatchdogRef,
    shakaPlayerRef,
    shakaLevelsRef,
    shakaTracksRef,
    clearHlsSwitchWatchdog,
    runLiveHlsResync,
  });

  usePlayerTransportSync({
    mode,
    normalizedVideoSrc,
    resolvedStreamType,
    playing,
    muted,
    policyMuted,
    setPolicyMuted,
    volume,
    playbackRate,
    currentTime,
    hlsReloadNonce,
    videoRef,
    hlsInstanceRef,
    mpegtsPlayerRef,
    wasLivePausedRef,
    lastTimeRef,
  });

  const seekTo = useCallback(
    (seconds: number) => {
      if (!Number.isFinite(seconds)) return;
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
      if (videoRef.current) videoRef.current.muted = false;
      setPolicyMuted(false);
      if (muted) onToggleMute();
      return;
    }
    onToggleMute();
  };

  const handleVolumeInput = (value: number): void => {
    if (value > 0 && policyMuted) {
      if (videoRef.current) videoRef.current.muted = false;
      setPolicyMuted(false);
    }
    onVolumeChange(value);
  };

  const toggleFullscreen = useCallback(() => {
    const element = stageRef.current;
    if (!element) return;
    if (document.fullscreenElement) {
      void document.exitFullscreen?.().catch(() => undefined);
      return;
    }
    void element.requestFullscreen?.().catch(() => undefined);
  }, []);

  const ratioFromPointer = (event: ReactPointerEvent<HTMLDivElement>): number => {
    const rect = (progressRef.current ?? event.currentTarget).getBoundingClientRect();
    return rect.width > 0 ? clamp((event.clientX - rect.left) / rect.width, 0, 1) : 0;
  };

  const handleSeekPointerDown = (event: ReactPointerEvent<HTMLDivElement>): void => {
    if (mode !== 'vod') return;
    event.currentTarget.setPointerCapture?.(event.pointerId);
    draggingRef.current = true;
    const ratio = ratioFromPointer(event);
    setHoverRatio(ratio);
    seekTo(ratio * duration);
    showControls();
  };

  const handleSeekPointerMove = (event: ReactPointerEvent<HTMLDivElement>): void => {
    if (mode !== 'vod') return;
    const ratio = ratioFromPointer(event);
    setHoverRatio(ratio);
    if (draggingRef.current) seekTo(ratio * duration);
  };

  const handleSeekPointerUp = (event: ReactPointerEvent<HTMLDivElement>): void => {
    if (mode !== 'vod') return;
    const wasDragging = draggingRef.current;
    draggingRef.current = false;
    if (event.currentTarget.hasPointerCapture?.(event.pointerId)) {
      event.currentTarget.releasePointerCapture(event.pointerId);
    }
    if (wasDragging) onSeekEndRef.current?.(seekTargetRef.current);
  };

  const handleProgressKeyDown = (event: ReactKeyboardEvent<HTMLDivElement>): void => {
    if (mode !== 'vod') return;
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

  return (
    <div
      ref={stageRef}
      className={`player-stage ${reducedMotion ? 'reduce-motion' : ''} ${isFullscreen ? 'is-fullscreen' : ''}`.trim()}
      onPointerMove={showControls}
      onKeyDown={showControls}
      aria-label={`${title} 播放器`}
    >
      <PlayerViewport
        mode={mode}
        hostRef={hostRef}
        videoRef={videoRef}
        normalizedVideoSrc={normalizedVideoSrc}
        resolvedStreamType={resolvedStreamType}
        effectiveMuted={effectiveMuted}
        offlineMessage={offlineMessage}
        offlineActionLabel={offlineActionLabel}
        onOfflineAction={onOfflineAction}
        streamErrorMessage={streamErrorMessage}
        onClearStreamError={() => setStreamErrorMessage(null)}
        onTogglePlay={onTogglePlay}
        onToggleFullscreen={toggleFullscreen}
        bufferingRef={bufferingRef}
        lastTimeRef={lastTimeRef}
        restorePendingTime={restorePendingTime}
        applyInitialPosition={applyInitialPosition}
        onVideoDuration={onVideoDuration}
        onVideoTimeUpdate={onVideoTimeUpdate}
        onVideoEnded={onVideoEnded}
      />

      <PlayerOverlays
        playing={playing}
        watermarkText={watermarkText}
        watermarkConfig={watermarkConfig}
        onWatermarkTamper={onWatermarkTamper}
        danmakuItems={danmakuItems}
        danmakuEnabled={danmakuEnabled}
        reducedMotion={reducedMotion}
        pk={pk}
        giftBanners={giftBanners}
        giftFullscreen={giftFullscreen}
        effectsEnabled={effectsEnabled}
      />

      <PlayerControls
        mode={mode}
        cover={cover}
        seed={seed}
        controlsVisible={controlsVisible}
        playing={playing}
        offlineMessage={offlineMessage}
        onTogglePlay={onTogglePlay}
        onBack={onBack}
        overlayTopLeft={overlayTopLeft}
        drmLabel={drmLabel}
        qualityStatusLabel={qualityStatusLabel}
        progressRef={progressRef}
        popoverRef={popoverRef}
        currentTime={currentTime}
        duration={duration}
        progressRatio={progressRatio}
        hoverRatio={hoverRatio}
        hoverFrame={hoverFrame}
        hoverTimeSec={hoverTimeSec}
        showSpritePreview={showSpritePreview}
        spriteUrl={spriteUrl}
        onSeekPointerDown={handleSeekPointerDown}
        onSeekPointerMove={handleSeekPointerMove}
        onSeekPointerUp={handleSeekPointerUp}
        onProgressPointerLeave={() => {
          if (!draggingRef.current) setHoverRatio(null);
        }}
        onProgressKeyDown={handleProgressKeyDown}
        onSeekBy={seekBy}
        effectiveMuted={effectiveMuted}
        volume={volume}
        onMuteButton={handleMuteButton}
        onVolumeInput={handleVolumeInput}
        activeLine={activeLine}
        lines={lines}
        activeLineId={activeLineId}
        lineLoading={lineLoading}
        onSelectLine={onSelectLine}
        playbackRate={playbackRate}
        onPlaybackRateChange={onPlaybackRateChange}
        activeQuality={activeQuality}
        qualities={qualities}
        activeQualityId={activeQualityId}
        qualityLoading={qualityLoading}
        onSelectQuality={onSelectQuality}
        subtitleLabel={subtitleLabel}
        onCycleSubtitle={onCycleSubtitle}
        danmakuEnabled={danmakuEnabled}
        onToggleDanmaku={onToggleDanmaku}
        effectsEnabled={effectsEnabled}
        onToggleEffects={onToggleEffects}
        isFullscreen={isFullscreen}
        onToggleFullscreen={toggleFullscreen}
        openMenu={openMenu}
        setOpenMenu={setOpenMenu}
        normalizedVideoSrc={normalizedVideoSrc}
        policyMuted={policyMuted}
      />
    </div>
  );
}
