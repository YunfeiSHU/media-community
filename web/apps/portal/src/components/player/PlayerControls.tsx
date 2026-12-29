/**
 * z-50 player controls bar, progress scrubber, sprite preview, quality/CDN/speed
 * popovers and autoplay mute hint (extracted from `PlayerStage.tsx` in REQ-12.3).
 */

import type {
  KeyboardEvent as ReactKeyboardEvent,
  MutableRefObject,
  PointerEvent as ReactPointerEvent,
  ReactNode,
} from 'react';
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
  RotateCcw,
  RotateCw,
  Sparkles,
  Volume2,
  VolumeX,
} from 'lucide-react';
import type { CoverSpec } from '../../lib/catalog.ts';
import { clamp, formatClock } from '../../lib/format.ts';
import { SpritePreview } from '../SpritePreview.tsx';
import { Spinner } from '../ui.tsx';
import {
  SPEED_OPTIONS,
  type LineOption,
  type OpenMenu,
  type QualityOption,
} from './playerStageTypes.ts';

export interface PlayerControlsProps {
  mode: 'live' | 'vod';
  cover: CoverSpec;
  seed: string;
  controlsVisible: boolean;
  playing: boolean;
  offlineMessage: string | null;
  onTogglePlay: () => void;
  onBack?: () => void;
  overlayTopLeft?: ReactNode;
  drmLabel?: string;
  qualityStatusLabel?: string;
  progressRef: MutableRefObject<HTMLDivElement | null>;
  popoverRef: MutableRefObject<HTMLDivElement | null>;
  currentTime: number;
  duration: number;
  progressRatio: number;
  hoverRatio: number | null;
  hoverFrame: number;
  hoverTimeSec: number;
  showSpritePreview: boolean;
  spriteUrl?: string;
  onSeekPointerDown: (event: ReactPointerEvent<HTMLDivElement>) => void;
  onSeekPointerMove: (event: ReactPointerEvent<HTMLDivElement>) => void;
  onSeekPointerUp: (event: ReactPointerEvent<HTMLDivElement>) => void;
  onProgressPointerLeave: () => void;
  onProgressKeyDown: (event: ReactKeyboardEvent<HTMLDivElement>) => void;
  onSeekBy: (delta: number) => void;
  effectiveMuted: boolean;
  volume: number;
  onMuteButton: () => void;
  onVolumeInput: (value: number) => void;
  activeLine?: LineOption;
  lines: readonly LineOption[];
  activeLineId: string;
  lineLoading: boolean;
  onSelectLine: (id: string) => void;
  playbackRate: number;
  onPlaybackRateChange: (rate: number) => void;
  activeQuality?: QualityOption;
  qualities: readonly QualityOption[];
  activeQualityId: string;
  qualityLoading: boolean;
  onSelectQuality: (id: string) => void;
  subtitleLabel?: string;
  onCycleSubtitle?: () => void;
  danmakuEnabled: boolean;
  onToggleDanmaku: () => void;
  effectsEnabled: boolean;
  onToggleEffects?: () => void;
  isFullscreen: boolean;
  onToggleFullscreen: () => void;
  openMenu: OpenMenu;
  setOpenMenu: (menu: OpenMenu) => void;
  normalizedVideoSrc: string;
  policyMuted: boolean;
}

export function PlayerControls(props: PlayerControlsProps) {
  const {
    mode,
    cover,
    seed,
    controlsVisible,
    playing,
    offlineMessage,
    onTogglePlay,
    onBack,
    overlayTopLeft,
    drmLabel,
    qualityStatusLabel,
    progressRef,
    popoverRef,
    currentTime,
    duration,
    progressRatio,
    hoverRatio,
    hoverFrame,
    hoverTimeSec,
    showSpritePreview,
    spriteUrl,
    onSeekPointerDown,
    onSeekPointerMove,
    onSeekPointerUp,
    onProgressPointerLeave,
    onProgressKeyDown,
    onSeekBy,
    effectiveMuted,
    volume,
    onMuteButton,
    onVolumeInput,
    activeLine,
    lines,
    activeLineId,
    lineLoading,
    onSelectLine,
    playbackRate,
    onPlaybackRateChange,
    activeQuality,
    qualities,
    activeQualityId,
    qualityLoading,
    onSelectQuality,
    subtitleLabel,
    onCycleSubtitle,
    danmakuEnabled,
    onToggleDanmaku,
    effectsEnabled,
    onToggleEffects,
    isFullscreen,
    onToggleFullscreen,
    openMenu,
    setOpenMenu,
    normalizedVideoSrc,
    policyMuted,
  } = props;

  const showControlsClass = controlsVisible ? 'is-visible' : 'is-hidden';

  return (
    <>
      <div
        className={`player-layer layer-controls z-50 ${showControlsClass}`.trim()}
        aria-hidden={!controlsVisible}
      >
        <div className="player-top-row">
          <div className="player-top-left">
            {onBack ? (
              <button
                type="button"
                className="player-back-btn"
                aria-label="返回"
                onClick={onBack}
              >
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
              <span
                className="player-badge player-badge-quality"
                role="status"
                aria-live="polite"
              >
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
            aria-valuetext={
              mode === 'vod'
                ? `${formatClock(currentTime)} / ${formatClock(duration)}`
                : undefined
            }
            onPointerDown={onSeekPointerDown}
            onPointerMove={onSeekPointerMove}
            onPointerUp={onSeekPointerUp}
            onPointerCancel={onSeekPointerUp}
            onPointerLeave={onProgressPointerLeave}
            onKeyDown={onProgressKeyDown}
          >
            <div className="progress-rail" />
            <div
              className="progress-fill"
              style={{ width: `${progressRatio * 100}%` }}
            />
            <div
              className="progress-thumb"
              style={{ left: `${progressRatio * 100}%` }}
            />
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
                <span className="sprite-preview-time tabular-nums">
                  {formatClock(hoverTimeSec)}
                </span>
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
                {playing ? (
                  <Pause size={20} aria-hidden="true" fill="currentColor" />
                ) : (
                  <Play size={20} aria-hidden="true" fill="currentColor" />
                )}
              </button>
              {mode === 'vod' ? (
                <>
                  <button
                    type="button"
                    className="control-btn control-skip-btn"
                    aria-label="后退 10 秒"
                    onClick={() => onSeekBy(-10)}
                  >
                    <RotateCcw size={17} aria-hidden="true" />
                    <span className="skip-num tabular-nums">10</span>
                  </button>
                  <button
                    type="button"
                    className="control-btn control-skip-btn"
                    aria-label="前进 10 秒"
                    onClick={() => onSeekBy(10)}
                  >
                    <RotateCw size={17} aria-hidden="true" />
                    <span className="skip-num tabular-nums">10</span>
                  </button>
                </>
              ) : null}
              <button
                type="button"
                className="control-btn"
                aria-label={effectiveMuted ? '取消静音' : '静音'}
                onClick={onMuteButton}
              >
                {effectiveMuted || volume <= 0 ? (
                  <VolumeX size={19} aria-hidden="true" />
                ) : (
                  <Volume2 size={19} aria-hidden="true" />
                )}
              </button>
              <input
                type="range"
                className="volume-slider"
                min={0}
                max={1}
                step={0.05}
                value={effectiveMuted ? 0 : volume}
                aria-label="音量调节"
                onChange={(event) => onVolumeInput(Number(event.target.value))}
              />
              <span className="time-display tabular-nums">
                {mode === 'vod'
                  ? `${formatClock(currentTime)} / ${formatClock(duration)}`
                  : formatClock(currentTime)}
              </span>
            </div>

            <div className="controls-right" ref={popoverRef}>
              {activeLine ? (
                <button
                  type="button"
                  className="control-pill"
                  aria-label="切换 CDN 线路"
                  aria-expanded={openMenu === 'line'}
                  onClick={() => setOpenMenu(openMenu === 'line' ? null : 'line')}
                >
                  {lineLoading ? (
                    <Spinner size={14} />
                  ) : (
                    <Layers size={14} aria-hidden="true" />
                  )}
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
                onClick={onToggleFullscreen}
              >
                {isFullscreen ? (
                  <Minimize size={19} aria-hidden="true" />
                ) : (
                  <Maximize size={19} aria-hidden="true" />
                )}
              </button>

              {openMenu !== null ? (
                <div
                  className="player-popover z-60"
                  role="menu"
                  aria-label={
                    openMenu === 'quality'
                      ? '清晰度选择'
                      : openMenu === 'line'
                        ? 'CDN 线路选择'
                        : '倍速选择'
                  }
                >
                  {openMenu === 'quality' ? (
                    <>
                      <div className="popover-head">
                        <span>清晰度</span>
                        {qualityLoading ? (
                          <span className="popover-loading">
                            <Spinner size={13} /> 切换中…
                          </span>
                        ) : null}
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
                              {option.detail ? (
                                <span className="popover-item-detail">
                                  {option.detail}
                                </span>
                              ) : null}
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
                        {lineLoading ? (
                          <span className="popover-loading">
                            <Spinner size={13} /> 切换中…
                          </span>
                        ) : null}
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
                                <span className="popover-item-detail">
                                  {line.url
                                    ? line.url.replace(/^https?:\/\//, '').split('/')[0]
                                    : line.provider}
                                </span>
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
    </>
  );
}
