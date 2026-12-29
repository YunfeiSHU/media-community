/**
 * Stage overlay layers: z-20 watermark, z-30 canvas danmaku, and z-40 PK
 * energy bar & gift effects (extracted from `PlayerStage.tsx` in REQ-12.3).
 */

import { useMemo } from 'react';
import { computePkProgress } from '@media/player-sdk';
import type { GiftEffectEntry } from '@media/danmaku-engine';
import type { WatermarkConfig } from '../../lib/types.ts';
import { formatClock } from '../../lib/format.ts';
import { formatCompactK } from '../../utils/misc.ts';
import { DanmakuLayer, type DanmakuItem } from '../DanmakuLayer.tsx';
import { WatermarkLayer } from '../WatermarkLayer.tsx';
import { giftIconForKey } from '../giftIcons.ts';
import type { PkOverlayData } from './playerStageTypes.ts';

export interface PlayerOverlaysProps {
  playing: boolean;
  watermarkText: string;
  watermarkConfig?: WatermarkConfig | null;
  onWatermarkTamper?: (reason: string) => void;
  danmakuItems: readonly DanmakuItem[];
  danmakuEnabled: boolean;
  reducedMotion: boolean;
  pk?: PkOverlayData | null;
  giftBanners: readonly GiftEffectEntry[];
  giftFullscreen: GiftEffectEntry | null;
  effectsEnabled: boolean;
}

export function PlayerOverlays(props: PlayerOverlaysProps) {
  const {
    playing,
    watermarkText,
    watermarkConfig,
    onWatermarkTamper,
    danmakuItems,
    danmakuEnabled,
    reducedMotion,
    pk,
    giftBanners,
    giftFullscreen,
    effectsEnabled,
  } = props;

  const pkProgress = useMemo(() => {
    if (!pk) {
      return null;
    }
    return computePkProgress(pk.homeScore, pk.awayScore);
  }, [pk]);

  return (
    <>
      <WatermarkLayer
        displayText={watermarkText}
        config={watermarkConfig}
        paused={!playing}
        onTamperDetected={(reason) => {
          onWatermarkTamper?.(reason);
        }}
      />

      <DanmakuLayer
        items={danmakuItems}
        enabled={danmakuEnabled}
        reducedMotion={reducedMotion}
      />

      <div
        className="player-layer layer-effects z-40"
        aria-hidden={!pk && giftBanners.length === 0 && !giftFullscreen}
      >
        {pk && pkProgress ? (
          <div className="pk-overlay" role="group" aria-label="连麦 PK 实时能量条">
            <div className="pk-head">
              <span className="pk-side pk-side-home">
                <span className="pk-name">{pk.homeName}</span>
                <span className="pk-score tabular-nums">
                  {formatCompactK(pk.homeScore)}
                </span>
              </span>
              <span className="pk-vs-badge">
                <span>VS</span>
                <span className="tabular-nums">
                  {formatClock(pk.countdownSeconds)}
                </span>
              </span>
              <span className="pk-side pk-side-away">
                <span className="pk-score tabular-nums">
                  {formatCompactK(pk.awayScore)}
                </span>
                <span className="pk-name">{pk.awayName}</span>
              </span>
            </div>
            <div className="pk-track">
              <div
                className="pk-bar pk-bar-home"
                style={{
                  width: `${pkProgress.homePercent}%`,
                  background: pkProgress.homeColor,
                }}
              >
                <span className="tabular-nums">
                  {Math.round(pkProgress.homePercent)}%
                </span>
              </div>
              <div
                className="pk-bar pk-bar-away"
                style={{
                  width: `${pkProgress.awayPercent}%`,
                  background: pkProgress.awayColor,
                }}
              >
                <span className="tabular-nums">
                  {Math.round(pkProgress.awayPercent)}%
                </span>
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
                  <span
                    className="gift-banner-icon"
                    style={{
                      background: `${entry.accentColor}26`,
                      color: entry.accentColor,
                    }}
                  >
                    <Icon size={16} aria-hidden="true" />
                  </span>
                  <span className="gift-banner-text">
                    <strong>{entry.senderName}</strong> 送出 {entry.giftName}
                  </span>
                  <span className="gift-banner-count tabular-nums">
                    ×{entry.comboCount}
                  </span>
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
              style={{
                background: `radial-gradient(circle at 30% 25%, ${giftFullscreen.accentColor}, #7f1d1d)`,
                color: '#fff',
              }}
            >
              {(() => {
                const Icon = giftIconForKey(giftFullscreen.giftId);
                return <Icon size={54} aria-hidden="true" />;
              })()}
            </div>
            <div className="gift-fullscreen-title">
              {giftFullscreen.senderName} 送出 {giftFullscreen.giftName}
            </div>
            <div className="gift-fullscreen-combo tabular-nums">
              ×{giftFullscreen.comboCount}
            </div>
          </div>
        ) : null}
      </div>
    </>
  );
}
