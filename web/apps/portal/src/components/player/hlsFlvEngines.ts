/**
 * mpegts.js HTTP-FLV and hls.js LL-HLS / VOD HLS playback engines
 * (extracted from `PlayerStage.tsx` in REQ-12.3).
 */

import mpegts from 'mpegts.js';
import Hls from 'hls.js';
import type { MutableRefObject } from 'react';
import { applyHlsQualitySwitch, buildHlsPlayerConfig } from '../../utils/hlsQualitySwitch.ts';
import { LiveAbrHysteresisController } from '../../utils/liveAbrPolicy.ts';
import { isLiveHlsPlaybackStale } from '../../utils/livePlaybackControl.ts';
import type { ActiveHlsLevel, HlsLevelInfo } from '../../lib/qualityControl.ts';
import { isAutoQualityId, resolveHlsLevelIndex } from '../../lib/qualityControl.ts';
import {
  LIVE_HLS_RECOVERABLE_STALL_DETAILS,
  LIVE_HLS_STALL_RESYNC_COOLDOWN_MS,
} from './playerStageTypes.ts';

export interface MpegtsEngineInternals {
  _loading_controller?: unknown;
  _seeking_handler?: unknown;
}

export function getMpegtsEngineInternals(
  player: ReturnType<typeof mpegts.createPlayer> | null | undefined,
): MpegtsEngineInternals | null {
  if (!player) {
    return null;
  }
  const engine = (player as unknown as { _player_engine?: MpegtsEngineInternals })
    ._player_engine;
  return engine ?? null;
}

export function stabilizeMpegtsEngine(engine: MpegtsEngineInternals | null): void {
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

export function stabilizeUnloadedMpegtsPlayer(
  player: ReturnType<typeof mpegts.createPlayer> | null | undefined,
): void {
  stabilizeMpegtsEngine(getMpegtsEngineInternals(player));
}

export interface MountMpegtsFlvOptions {
  video: HTMLVideoElement;
  src: string;
  mode: 'live' | 'vod';
  mpegtsPlayerRef: MutableRefObject<ReturnType<typeof mpegts.createPlayer> | null>;
  reportError: (message: string) => void;
}

export function mountMpegtsFlvEngine(options: MountMpegtsFlvOptions): () => void {
  const { video, src, mode, mpegtsPlayerRef, reportError } = options;
  if (!mpegts.isSupported()) {
    reportError('当前浏览器不支持 MSE / HTTP-FLV 播放');
    return () => undefined;
  }
  let cancelled = false;
  let mpegtsPlayer: ReturnType<typeof mpegts.createPlayer> | null = null;
  let mpegtsUnloadListener: (() => void) | null = null;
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
      if (cancelled) {
        return;
      }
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

  return () => {
    cancelled = true;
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
  };
}

export interface MountHlsStreamOptions {
  video: HTMLVideoElement;
  src: string;
  mode: 'live' | 'vod';
  drmEnabled: boolean;
  drmVideoId: string;
  drmPlayToken: string;
  drmLicenseEndpoint?: string;
  hlsInstanceRef: MutableRefObject<Hls | null>;
  liveAbrControllerRef: MutableRefObject<LiveAbrHysteresisController | null>;
  hlsLevelsRef: MutableRefObject<HlsLevelInfo[]>;
  activeQualityIdRef: MutableRefObject<string>;
  hlsPendingSwitchRef: MutableRefObject<{ auto: boolean; targetIndex: number } | null>;
  bufferingRef: MutableRefObject<boolean>;
  liveHlsStallResyncAtRef: MutableRefObject<number>;
  onHlsLevelsChangeRef: MutableRefObject<((levels: HlsLevelInfo[]) => void) | undefined>;
  onActiveLevelChangeRef: MutableRefObject<((level: ActiveHlsLevel) => void) | undefined>;
  clearHlsSwitchWatchdog: () => void;
  runLiveHlsResync: (instance: Hls, video: HTMLVideoElement, targetLevel?: number) => void;
  reportError: (message: string) => void;
}

export function mountHlsStreamEngine(options: MountHlsStreamOptions): {
  cleanup: () => void;
  managedSource: boolean;
} {
  const {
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
  } = options;

  if (drmEnabled && drmPlayToken.trim() === '') {
    reportError(
      '该视频已启用 DRM 加密，但未获取到播放授权 PlayToken，无法完成 ClearKey 解密播放。请刷新页面或重新获取播放许可。',
    );
    return { cleanup: () => undefined, managedSource: false };
  }

  if (!Hls.isSupported()) {
    if (video.canPlayType('application/vnd.apple.mpegurl') !== '') {
      video.src = src;
      video.load();
      return { cleanup: () => undefined, managedSource: true };
    }
    reportError('当前浏览器不支持 HLS 播放');
    return { cleanup: () => undefined, managedSource: false };
  }

  let hlsInstance: Hls | null = null;
  let liveAbrController: LiveAbrHysteresisController | null = null;
  try {
    const baseHlsConfig = buildHlsPlayerConfig(mode, {
      enabled: drmEnabled,
      videoId: drmVideoId,
      playToken: drmPlayToken,
      licenseEndpoint: drmLicenseEndpoint,
    });
    const instance = new Hls(
      mode === 'live' ? { ...baseHlsConfig, autoStartLoad: false } : baseHlsConfig,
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
        try {
          if (auto) {
            liveAbrController.reset();
            instance.autoLevelCapping = liveAbrController.getCappedMaxLevel();
          } else {
            instance.autoLevelCapping = -1;
          }
        } catch {
          // Ignore capping errors before levels are ready.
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
          instance.autoLevelCapping = auto
            ? liveAbrController.getCappedMaxLevel()
            : -1;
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
        const currentLevel = fragLevel >= 0 ? fragLevel : instance.currentLevel;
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
      if (mode === 'live' && LIVE_HLS_RECOVERABLE_STALL_DETAILS.has(errorDetails)) {
        const stale = isLiveHlsPlaybackStale(video, instance.liveSyncPosition);
        const sustainedStall = bufferingRef.current || video.readyState <= 2;
        const nowMs = Date.now();
        if (
          (stale || sustainedStall) &&
          nowMs - liveHlsStallResyncAtRef.current >= LIVE_HLS_STALL_RESYNC_COOLDOWN_MS
        ) {
          liveHlsStallResyncAtRef.current = nowMs;
          const requested = activeQualityIdRef.current;
          const requestedAuto = requested === '' || isAutoQualityId(requested);
          let targetLevel: number | undefined = -1;
          if (!requestedAuto) {
            const resolvedIndex = resolveHlsLevelIndex(hlsLevelsRef.current, requested);
            targetLevel = resolvedIndex >= 0 ? resolvedIndex : undefined;
          }
          runLiveHlsResync(instance, video, targetLevel);
          return;
        }
      }
      if (!data.fatal) {
        return;
      }
      if (hlsRecoveryAttempts < 1 && data.type === Hls.ErrorTypes.NETWORK_ERROR) {
        hlsRecoveryAttempts += 1;
        try {
          instance.startLoad();
          return;
        } catch {
          // Fall through to reporting the fatal error.
        }
      }
      if (hlsRecoveryAttempts < 1 && data.type === Hls.ErrorTypes.MEDIA_ERROR) {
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

  return {
    managedSource: false,
    cleanup: () => {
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
      hlsLevelsRef.current = [];
    },
  };
}
