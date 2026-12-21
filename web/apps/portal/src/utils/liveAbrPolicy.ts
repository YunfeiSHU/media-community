/**
 * Conservative live ABR hysteresis policy.
 *
 * Pure TypeScript (no DOM / hls.js runtime imports) so it can be unit-tested
 * under `node --test`. The controller is intentionally biased toward fast
 * downgrades and slow, stable upgrades:
 * - downgrade immediately when measured bandwidth drops below 0.95x the current
 *   bitrate or when the forward buffer is below 1.2s;
 * - only allow a single-level upgrade after 3 consecutive stable fragments
 *   with >= 1.35x next-level bandwidth headroom and >= 2.0s forward buffer.
 */

export const LIVE_ABR_UPGRADE_STABLE_FRAGMENTS = 3;
export const LIVE_ABR_UPGRADE_HYSTERESIS_RATIO = 1.35;
export const LIVE_ABR_DOWNGRADE_RATIO = 0.95;
export const LIVE_ABR_MIN_UPGRADE_BUFFER_SEC = 2.0;
export const LIVE_ABR_DOWNGRADE_BUFFER_SEC = 1.2;

export interface LiveAbrLevel {
  /** Variant bitrate in bits per second. */
  bitrate: number;
  height?: number;
  width?: number;
  levelIndex?: number;
}

export interface LiveAbrFragmentSample {
  currentLevel: number;
  bandwidthBps: number;
  forwardBufferSec: number;
}

export type LiveAbrAction = 'hold' | 'downgrade' | 'upgrade';

export interface LiveAbrEvaluation {
  action: LiveAbrAction;
  cappedMaxLevel: number;
  targetLevel?: number;
}

interface NormalizedLevel {
  bitrate: number;
  originalIndex: number;
}

function finiteNonNegative(value: number): number {
  return typeof value === 'number' && Number.isFinite(value) && value > 0 ? value : 0;
}

function belowThreshold(value: number, threshold: number): boolean {
  const epsilon = Math.max(1e-6, Math.abs(threshold) * 1e-9);
  return value < threshold - epsilon;
}

function meetsThreshold(value: number, threshold: number): boolean {
  const epsilon = Math.max(1e-6, Math.abs(threshold) * 1e-9);
  return value >= threshold - epsilon;
}

export class LiveAbrHysteresisController {
  private levels: NormalizedLevel[] = [];
  private autoEnabled = true;
  private cappedPosition = -1;
  private stableUpgradeCount = 0;

  setLevels(levels: readonly LiveAbrLevel[] | null | undefined): void {
    const normalized: NormalizedLevel[] = [];
    const source = Array.isArray(levels) ? levels : [];
    for (let index = 0; index < source.length; index += 1) {
      const level = source[index];
      if (!level) {
        continue;
      }
      normalized.push({
        bitrate: finiteNonNegative(level.bitrate),
        originalIndex: index,
      });
    }
    normalized.sort(
      (left, right) =>
        left.bitrate - right.bitrate || left.originalIndex - right.originalIndex,
    );
    this.levels = normalized;
    this.stableUpgradeCount = 0;
    this.cappedPosition = normalized.length > 0 ? normalized.length - 1 : -1;
  }

  setAutoEnabled(enabled: boolean): void {
    const next = enabled === true;
    if (next !== this.autoEnabled) {
      this.stableUpgradeCount = 0;
    }
    this.autoEnabled = next;
  }

  reset(): void {
    this.stableUpgradeCount = 0;
    this.cappedPosition = this.levels.length > 0 ? this.levels.length - 1 : -1;
  }

  getCappedMaxLevel(): number {
    if (this.levels.length === 0 || this.cappedPosition < 0) {
      return -1;
    }
    const index = Math.min(this.cappedPosition, this.levels.length - 1);
    return this.levels[index]?.originalIndex ?? -1;
  }

  getStableUpgradeCount(): number {
    return this.stableUpgradeCount;
  }

  private positionForCurrentLevel(currentLevel: number): number {
    const byOriginal = this.levels.findIndex(
      (level) => level.originalIndex === currentLevel,
    );
    if (byOriginal >= 0) {
      return byOriginal;
    }
    if (!Number.isFinite(currentLevel) || currentLevel <= 0) {
      return 0;
    }
    return Math.min(this.levels.length - 1, Math.floor(currentLevel));
  }

  private capToPosition(position: number): void {
    if (this.levels.length === 0) {
      this.cappedPosition = -1;
      return;
    }
    const safe = Math.max(0, Math.min(position, this.levels.length - 1));
    this.cappedPosition = safe;
  }

  private holdAtCurrent(position: number): LiveAbrEvaluation {
    // Never release an existing (lower) cap while holding the current level.
    const existing = this.cappedPosition < 0 ? this.levels.length - 1 : this.cappedPosition;
    this.capToPosition(Math.min(existing, position));
    return { action: 'hold', cappedMaxLevel: this.getCappedMaxLevel() };
  }

  evaluateFragment(sample: LiveAbrFragmentSample): LiveAbrEvaluation {
    if (this.levels.length === 0) {
      return { action: 'hold', cappedMaxLevel: -1 };
    }
    if (!this.autoEnabled) {
      return { action: 'hold', cappedMaxLevel: this.getCappedMaxLevel() };
    }

    const position = this.positionForCurrentLevel(sample.currentLevel);
    const current = this.levels[position];
    if (!current) {
      return { action: 'hold', cappedMaxLevel: this.getCappedMaxLevel() };
    }
    const bandwidthBps = finiteNonNegative(sample.bandwidthBps);
    const forwardBufferSec = finiteNonNegative(sample.forwardBufferSec);
    const lowBandwidth = belowThreshold(
      bandwidthBps,
      current.bitrate * LIVE_ABR_DOWNGRADE_RATIO,
    );
    const lowBuffer = forwardBufferSec < LIVE_ABR_DOWNGRADE_BUFFER_SEC;

    if (lowBandwidth || lowBuffer) {
      this.stableUpgradeCount = 0;
      if (position === 0) {
        this.capToPosition(0);
        return { action: 'hold', cappedMaxLevel: this.getCappedMaxLevel() };
      }
      // Highest lower rung that the measured bandwidth can carry.
      let affordablePosition = 0;
      for (let index = position - 1; index >= 0; index -= 1) {
        if ((this.levels[index]?.bitrate ?? 0) <= bandwidthBps) {
          affordablePosition = index;
          break;
        }
      }
      const existing =
        this.cappedPosition < 0 ? this.levels.length - 1 : this.cappedPosition;
      const nextCap = Math.min(existing, affordablePosition);
      this.capToPosition(nextCap);
      const target = this.levels[this.cappedPosition];
      return {
        action: 'downgrade',
        cappedMaxLevel: this.getCappedMaxLevel(),
        targetLevel: target ? target.originalIndex : 0,
      };
    }

    const next = this.levels[position + 1];
    if (!next) {
      // Already on the top rung: hold steady at the top.
      this.stableUpgradeCount = 0;
      return this.holdAtCurrent(position);
    }

    const upgradeReady =
      meetsThreshold(
        bandwidthBps,
        next.bitrate * LIVE_ABR_UPGRADE_HYSTERESIS_RATIO,
      ) &&
      forwardBufferSec >= LIVE_ABR_MIN_UPGRADE_BUFFER_SEC - 1e-9;
    if (!upgradeReady) {
      // Hysteresis dead-zone or insufficient buffer: reset stability and hold.
      this.stableUpgradeCount = 0;
      return this.holdAtCurrent(position);
    }

    this.stableUpgradeCount += 1;
    if (this.stableUpgradeCount >= LIVE_ABR_UPGRADE_STABLE_FRAGMENTS) {
      this.stableUpgradeCount = 0;
      const targetPosition = position + 1;
      this.capToPosition(targetPosition);
      return {
        action: 'upgrade',
        cappedMaxLevel: this.getCappedMaxLevel(),
        targetLevel: next.originalIndex,
      };
    }
    return this.holdAtCurrent(position);
  }
}
