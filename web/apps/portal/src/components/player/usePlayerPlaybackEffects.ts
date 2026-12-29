import { useEffect } from 'react';
import type { Dispatch, MutableRefObject, SetStateAction } from 'react';
import type mpegts from 'mpegts.js';
import Hls from 'hls.js';
import type shaka from 'shaka-player';
import { observePlayback, saveSample } from '../../lib/playbackQoe.ts';
import { api } from '../../lib/api.ts';
import { clamp } from '../../lib/format.ts';
import { createPortalCdnFailoverBridge } from '../../lib/playerSdkBridge.ts';
import { applyHlsQualitySwitch } from '../../utils/hlsQualitySwitch.ts';
import type { LiveAbrHysteresisController } from '../../utils/liveAbrPolicy.ts';
import {
  isLiveHlsPlaybackStale,
  pauseLivePlayback,
  resumeLivePlayback,
} from '../../utils/livePlaybackControl.ts';
import type { HlsLevelInfo } from '../../lib/qualityControl.ts';
import { isAutoQualityId, resolveHlsLevelIndex } from '../../lib/qualityControl.ts';
import {
  LIVE_HLS_SWITCH_WATCHDOG_MS,
  type LineOption,
} from './playerStageTypes.ts';
import { applyShakaQualitySelection } from './shakaDashEngine.ts';
import { stabilizeUnloadedMpegtsPlayer } from './hlsFlvEngines.ts';

export function usePlayerQoeObserver(params: {
  videoRef: MutableRefObject<HTMLVideoElement | null>;
  normalizedVideoSrc: string;
  resourceId: string | undefined;
  provider: string;
}): void {
  const { videoRef, normalizedVideoSrc, resourceId, provider } = params;
  useEffect(() => {
    const video = videoRef.current;
    if (!video || !normalizedVideoSrc || !resourceId) return;
    const region = import.meta.env.VITE_QOE_REPORT_REGION?.trim();
    const enabled = Boolean(provider && region);
    let pending = 0;
    let failed = false;
    let summary: import('../../lib/api.ts').QoeReportEvent | undefined;
    const save = () => {
      if (summary) {
        saveSample({
          event: summary,
          status: !enabled ? 'local' : pending ? 'pending' : failed ? 'failed' : 'accepted',
        });
      }
    };
    const stop = observePlayback(
      video,
      resourceId,
      provider,
      (event) => {
        summary = { ...event, region: region ?? '' };
        save();
      },
      undefined,
      enabled
        ? (event) => {
            pending++;
            void api
              .reportQoe([{ ...event, region: region ?? '' }])
              .then(
                (result) => {
                  if (result.accepted !== 1) failed = true;
                },
                () => {
                  failed = true;
                },
              )
              .finally(() => {
                pending--;
                save();
              });
          }
        : undefined,
    );
    const leave = (event: PageTransitionEvent) => {
      if (!event.persisted) stop();
    };
    window.addEventListener('pagehide', leave);
    return () => {
      window.removeEventListener('pagehide', leave);
      stop();
    };
  }, [videoRef, normalizedVideoSrc, resourceId, provider]);
}

export function usePlayerCdnFailover(params: {
  lines: readonly LineOption[];
  activeLineId: string;
  mode: 'vod' | 'live';
  resolvedStreamType: 'flv' | 'hls' | 'dash' | 'mp4' | null;
  onSelectLineRef: MutableRefObject<(id: string) => void>;
  cdnFailoverRef: MutableRefObject<ReturnType<typeof createPortalCdnFailoverBridge>>;
}): void {
  const { lines, activeLineId, mode, resolvedStreamType, onSelectLineRef, cdnFailoverRef } = params;
  useEffect(() => {
    const validLines = lines
      .filter((line) => typeof line.url === 'string' && line.url.trim() !== '')
      .map((line, index) => ({
        provider: line.provider,
        priority: line.priority ?? index + 1,
        url: line.url!.trim(),
        expiresAtUnix: Math.floor(Date.now() / 1000) + 600,
        codec: 'VIDEO_CODEC_H264',
      }));
    if (validLines.length <= 1 || !resolvedStreamType || resolvedStreamType === 'mp4') {
      cdnFailoverRef.current?.destroy();
      cdnFailoverRef.current = null;
      return undefined;
    }
    const bridge = createPortalCdnFailoverBridge({
      lines: validLines,
      mode,
      format: resolvedStreamType,
      onSelectLine: (nextLine) => {
        const matched = lines.find(
          (item) => item.provider === nextLine.provider || item.url === nextLine.url,
        );
        if (matched && matched.id !== activeLineId) {
          onSelectLineRef.current(matched.id);
        }
      },
    });
    cdnFailoverRef.current = bridge;
    return () => {
      bridge?.destroy();
      if (cdnFailoverRef.current === bridge) {
        cdnFailoverRef.current = null;
      }
    };
  }, [activeLineId, cdnFailoverRef, lines, mode, onSelectLineRef, resolvedStreamType]);
}

export function usePlayerQualitySync(params: {
  mode: 'vod' | 'live';
  activeQualityId: string;
  normalizedVideoSrc: string;
  resolvedStreamType: 'flv' | 'hls' | 'dash' | 'mp4' | null;
  videoRef: MutableRefObject<HTMLVideoElement | null>;
  hlsInstanceRef: MutableRefObject<Hls | null>;
  hlsLevelsRef: MutableRefObject<HlsLevelInfo[]>;
  liveAbrControllerRef: MutableRefObject<LiveAbrHysteresisController | null>;
  bufferingRef: MutableRefObject<boolean>;
  hlsPendingSwitchRef: MutableRefObject<{ auto: boolean; targetIndex: number } | null>;
  hlsSwitchWatchdogRef: MutableRefObject<number | null>;
  shakaPlayerRef: MutableRefObject<shaka.Player | null>;
  shakaLevelsRef: MutableRefObject<HlsLevelInfo[]>;
  shakaTracksRef: MutableRefObject<shaka.extern.Track[]>;
  clearHlsSwitchWatchdog: () => void;
  runLiveHlsResync: (instance: Hls, video: HTMLVideoElement, targetLevel?: number) => void;
}): void {
  const {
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
  } = params;

  useEffect(() => {
    const instance = hlsInstanceRef.current;
    if (!instance || resolvedStreamType !== 'hls') return;
    const auto = activeQualityId === '' || isAutoQualityId(activeQualityId);
    const targetIndex = auto ? -1 : resolveHlsLevelIndex(hlsLevelsRef.current, activeQualityId);
    const liveAbrController = liveAbrControllerRef.current;
    const syncLiveAbrPolicy = (): void => {
      if (mode !== 'live' || !liveAbrController) return;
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
      if (!video || hlsLevelsRef.current.length === 0) {
        syncLiveAbrPolicy();
        return;
      }
      const stalled =
        bufferingRef.current ||
        video.readyState <= 2 ||
        isLiveHlsPlaybackStale(video, instance.liveSyncPosition);
      if (stalled) {
        runLiveHlsResync(instance, video, auto ? -1 : targetIndex >= 0 ? targetIndex : undefined);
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
        // Ignore level switch errors.
      }
      syncLiveAbrPolicy();
      clearHlsSwitchWatchdog();
      if (auto || targetIndex >= 0) {
        hlsPendingSwitchRef.current = { auto, targetIndex };
        hlsSwitchWatchdogRef.current = window.setTimeout(() => {
          hlsSwitchWatchdogRef.current = null;
          const pending = hlsPendingSwitchRef.current;
          hlsPendingSwitchRef.current = null;
          const current = hlsInstanceRef.current;
          const currentVideo = videoRef.current;
          if (!pending || !current || current !== instance || !currentVideo) return;
          if (pending.auto ? current.autoLevelEnabled : current.currentLevel === pending.targetIndex) {
            return;
          }
          const resyncTarget = pending.auto
            ? -1
            : pending.targetIndex >= 0
              ? pending.targetIndex
              : undefined;
          if (resyncTarget === undefined) return;
          runLiveHlsResync(current, currentVideo, resyncTarget);
          const activeAbr = liveAbrControllerRef.current;
          if (activeAbr) {
            activeAbr.setAutoEnabled(pending.auto);
            try {
              current.autoLevelCapping = pending.auto ? activeAbr.getCappedMaxLevel() : -1;
            } catch {
              // Ignore capping errors.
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
      // Ignore level switch errors.
    }
  }, [
    activeQualityId,
    bufferingRef,
    clearHlsSwitchWatchdog,
    hlsInstanceRef,
    hlsLevelsRef,
    hlsPendingSwitchRef,
    hlsSwitchWatchdogRef,
    liveAbrControllerRef,
    mode,
    normalizedVideoSrc,
    resolvedStreamType,
    runLiveHlsResync,
    videoRef,
  ]);

  useEffect(() => {
    const player = shakaPlayerRef.current;
    if (!player || resolvedStreamType !== 'dash') return;
    applyShakaQualitySelection(player, shakaLevelsRef.current, shakaTracksRef.current, activeQualityId);
  }, [activeQualityId, normalizedVideoSrc, resolvedStreamType, shakaLevelsRef, shakaPlayerRef, shakaTracksRef]);
}

export function usePlayerTransportSync(params: {
  mode: 'vod' | 'live';
  normalizedVideoSrc: string;
  resolvedStreamType: 'flv' | 'hls' | 'dash' | 'mp4' | null;
  playing: boolean;
  muted: boolean;
  policyMuted: boolean;
  setPolicyMuted: Dispatch<SetStateAction<boolean>>;
  volume: number;
  playbackRate: number;
  currentTime: number;
  hlsReloadNonce: number;
  videoRef: MutableRefObject<HTMLVideoElement | null>;
  hlsInstanceRef: MutableRefObject<Hls | null>;
  mpegtsPlayerRef: MutableRefObject<ReturnType<typeof mpegts.createPlayer> | null>;
  wasLivePausedRef: MutableRefObject<boolean>;
  lastTimeRef: MutableRefObject<number>;
}): void {
  const {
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
  } = params;

  useEffect(() => {
    if (!normalizedVideoSrc || !videoRef.current) return;
    videoRef.current.muted = muted || policyMuted;
    videoRef.current.volume = clamp(volume, 0, 1);
    videoRef.current.playbackRate = playbackRate;
  }, [normalizedVideoSrc, muted, volume, playbackRate, policyMuted, videoRef]);

  useEffect(() => {
    if (!normalizedVideoSrc || !videoRef.current) return undefined;
    const video = videoRef.current;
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
      disposeLiveResume = resumeLivePlayback({
        mode: 'live',
        wasLivePaused: true,
        video,
        hls: hlsInstanceRef.current,
        flvPlayer: mpegtsPlayerRef.current,
        events: {
          fragBuffered: Hls.Events.FRAG_BUFFERED,
          levelUpdated: Hls.Events.LEVEL_UPDATED,
        },
      }).dispose;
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
      if (cancelled || !video.paused) return;
      let attempt: Promise<void> | undefined;
      try {
        attempt = video.play();
      } catch {
        return;
      }
      if (attempt && typeof attempt.catch === 'function') {
        attempt.catch((error: unknown) => {
          if (cancelled || video.muted) return;
          const name =
            error && typeof error === 'object' && 'name' in error
              ? String((error as { name?: unknown }).name)
              : '';
          const message = error instanceof Error ? error.message : String(error);
          if (name === 'NotAllowedError' || /autoplay|not allowed/i.test(message)) {
            video.muted = true;
            setPolicyMuted(true);
            video.play()?.catch(() => undefined);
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
  }, [
    hlsInstanceRef,
    hlsReloadNonce,
    mode,
    mpegtsPlayerRef,
    normalizedVideoSrc,
    playing,
    resolvedStreamType,
    setPolicyMuted,
    videoRef,
    wasLivePausedRef,
  ]);

  useEffect(() => {
    if (normalizedVideoSrc && Number.isFinite(currentTime) && currentTime > 0) {
      lastTimeRef.current = currentTime;
    }
  }, [currentTime, lastTimeRef, normalizedVideoSrc]);
}
