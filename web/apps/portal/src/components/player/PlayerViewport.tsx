/**
 * Video viewport layer (z-10 `<video>` + offline/error masks) extracted from
 * `PlayerStage.tsx` in REQ-12.3.
 */

import type { MutableRefObject } from 'react';
import { Lock, RadioTower, RefreshCw } from 'lucide-react';

export interface PlayerViewportProps {
  mode: 'live' | 'vod';
  hostRef: MutableRefObject<HTMLDivElement | null>;
  videoRef: MutableRefObject<HTMLVideoElement | null>;
  normalizedVideoSrc: string;
  resolvedStreamType: 'flv' | 'hls' | 'dash' | 'mp4' | null;
  effectiveMuted: boolean;
  offlineMessage: string | null;
  offlineActionLabel: string;
  onOfflineAction?: () => void;
  streamErrorMessage: string | null;
  onClearStreamError: () => void;
  onTogglePlay: () => void;
  onToggleFullscreen: () => void;
  bufferingRef: MutableRefObject<boolean>;
  lastTimeRef: MutableRefObject<number>;
  restorePendingTime: (video: HTMLVideoElement) => boolean;
  applyInitialPosition: (video: HTMLVideoElement) => boolean;
  onVideoDuration?: (durationSec: number) => void;
  onVideoTimeUpdate?: (timeSec: number) => void;
  onVideoEnded?: () => void;
}

export function PlayerViewport(props: PlayerViewportProps) {
  const {
    mode,
    hostRef,
    videoRef,
    normalizedVideoSrc,
    resolvedStreamType,
    effectiveMuted,
    offlineMessage,
    offlineActionLabel,
    onOfflineAction,
    streamErrorMessage,
    onClearStreamError,
    onTogglePlay,
    onToggleFullscreen,
    bufferingRef,
    lastTimeRef,
    restorePendingTime,
    applyInitialPosition,
    onVideoDuration,
    onVideoTimeUpdate,
    onVideoEnded,
  } = props;

  return (
    <>
      <div
        ref={hostRef}
        className="player-layer layer-video z-10"
        onClick={() => {
          if (!offlineMessage) {
            onTogglePlay();
          }
        }}
        onDoubleClick={onToggleFullscreen}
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
            if (
              normalizedVideoSrc &&
              Number.isFinite(event.currentTarget.duration) &&
              event.currentTarget.duration > 0
            ) {
              onVideoDuration?.(event.currentTarget.duration);
            }
          }}
          onDurationChange={(event) => {
            if (
              normalizedVideoSrc &&
              Number.isFinite(event.currentTarget.duration) &&
              event.currentTarget.duration > 0
            ) {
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
            onClearStreamError();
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
    </>
  );
}
