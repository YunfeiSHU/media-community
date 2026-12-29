/**
 * Shaka Player DASH + W3C EME ClearKey mount & track switching engine
 * (extracted from `PlayerStage.tsx` in REQ-12.3).
 */

import shaka from 'shaka-player';
import type { MutableRefObject } from 'react';
import {
  buildShakaClearKeyConfig,
  mapShakaVariantTracksToLevels,
  resolveShakaStartTime,
} from '../../utils/vodPlaybackProtocol.ts';
import type { ActiveHlsLevel, HlsLevelInfo } from '../../lib/qualityControl.ts';
import { isAutoQualityId, resolveHlsLevelIndex } from '../../lib/qualityControl.ts';

export function shakaTrackToActiveLevel(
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

export function applyShakaQualitySelection(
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
    player.selectVariantTrack(targetTrack, false);
  } catch {
    // Ignore track switching errors before manifest load completes.
  }
}

export function emitShakaActiveLevel(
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
    // Fall back to requested quality id when config is unavailable.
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

export function formatShakaErrorMessage(detail: unknown): string {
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

export interface MountShakaDashOptions {
  video: HTMLVideoElement;
  src: string;
  currentResumeKey: string;
  drmEnabled: boolean;
  drmVideoId: string;
  drmPlayToken: string;
  drmLicenseEndpoint?: string;
  shakaPlayerRef: MutableRefObject<shaka.Player | null>;
  shakaLevelsRef: MutableRefObject<HlsLevelInfo[]>;
  shakaTracksRef: MutableRefObject<shaka.extern.Track[]>;
  activeQualityIdRef: MutableRefObject<string>;
  pendingResumeRef: MutableRefObject<{ key: string; time: number } | null>;
  initialPositionRef: MutableRefObject<number>;
  initialSeekKeyRef: MutableRefObject<string>;
  lastTimeRef: MutableRefObject<number>;
  onHlsLevelsChangeRef: MutableRefObject<((levels: HlsLevelInfo[]) => void) | undefined>;
  onActiveLevelChangeRef: MutableRefObject<((level: ActiveHlsLevel) => void) | undefined>;
  onVideoTimeUpdateRef: MutableRefObject<((timeSec: number) => void) | undefined>;
  onInitialPositionAppliedRef: MutableRefObject<((seconds: number) => void) | undefined>;
  reportError: (message: string) => void;
}

export function mountShakaDashEngine(options: MountShakaDashOptions): () => void {
  const {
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
  } = options;

  if (drmEnabled && drmPlayToken.trim() === '') {
    reportError(
      '该视频已启用 DRM 加密，但未获取到播放授权 PlayToken，无法完成 ClearKey 解密播放。请刷新页面或重新获取播放许可。',
    );
    return () => undefined;
  }

  let cancelled = false;
  let shakaPlayer: shaka.Player | null = null;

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
            if (requestType !== shaka.net.NetworkingEngine.RequestType.LICENSE) {
              return;
            }
            const headers = request.headers ?? {};
            for (const [key, value] of Object.entries(clearKeyConfig.headers)) {
              headers[key] = value;
            }
            request.headers = headers;
          });
        }
      }

      player.addEventListener('error', (event: Event) => {
        const detail = (event as unknown as { detail?: unknown }).detail ?? event;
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
      applyShakaQualitySelection(player, levels, tracks, activeQualityIdRef.current);
      notifyActive();
    } catch (error) {
      reportError(
        `Shaka Player 初始化/加载 DASH 失败：${error instanceof Error ? error.message : String(error)}`,
      );
    }
  })();

  return () => {
    cancelled = true;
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
    shakaLevelsRef.current = [];
    shakaTracksRef.current = [];
  };
}
