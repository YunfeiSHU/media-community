/**
 * Gift effect queue for the z-40 effects layer.
 *
 * Features:
 * - Combo aggregation keyed by `${senderUid}:${giftId}` within an active window.
 * - Bounded concurrent slots (default 3 banners + 1 fullscreen high-value effect
 *   with 1 waiting slot).
 * - Reduced-motion / effects-disabled degradation: no fullscreen particles,
 *   banners render statically.
 */

export const GIFT_EFFECT_Z_INDEX = 40;
export const GIFT_ACCENT_COLOR = '#E11D48';
export const GIFT_SECONDARY_ACCENT_COLOR = '#06B6D4';
export const GIFT_TABULAR_NUMS = true;
export const GIFT_FONT_FAMILY =
  "'Inter', 'PingFang SC', 'Hiragino Sans GB', 'Microsoft YaHei', 'Noto Sans SC', sans-serif";

export const GIFT_DEFAULT_MAX_BANNERS = 3;
export const GIFT_DEFAULT_MAX_FULLSCREEN = 1;
export const GIFT_DEFAULT_MAX_FULLSCREEN_QUEUE = 1;
export const GIFT_DEFAULT_COMBO_WINDOW_MS = 3000;
export const GIFT_DEFAULT_BANNER_DURATION_MS = 4000;
export const GIFT_DEFAULT_FULLSCREEN_DURATION_MS = 5000;
export const GIFT_DEFAULT_HIGH_VALUE_THRESHOLD = 1000;

export const GIFT_EFFECT_STYLE = Object.freeze({
  zIndex: GIFT_EFFECT_Z_INDEX,
  pointerEvents: 'none' as const,
  accentColor: GIFT_ACCENT_COLOR,
  secondaryAccentColor: GIFT_SECONDARY_ACCENT_COLOR,
  tabularNums: GIFT_TABULAR_NUMS,
  fontFamily: GIFT_FONT_FAMILY,
});

export interface GiftInput {
  senderUid: string;
  senderName?: string;
  giftId: string;
  giftName?: string;
  /** Number of gifts in this event; defaults to 1. */
  count?: number;
  /** Total gift value used to detect high-value fullscreen effects. */
  value?: number;
  isHighValue?: boolean;
  accentColor?: string;
}

export const GIFT_EFFECT_KINDS = ['banner', 'fullscreen'] as const;
export type GiftEffectKind = (typeof GIFT_EFFECT_KINDS)[number];

export const GIFT_EFFECT_STATUSES = ['active', 'queued'] as const;
export type GiftEffectStatus = (typeof GIFT_EFFECT_STATUSES)[number];

export interface GiftEffectEntry {
  id: string;
  key: string;
  kind: GiftEffectKind;
  status: GiftEffectStatus;
  senderUid: string;
  senderName: string;
  giftId: string;
  giftName: string;
  comboCount: number;
  value: number;
  accentColor: string;
  /** False when reduced-motion / effects-disabled degradation is active. */
  animated: boolean;
  particles: boolean;
  /** True for static degraded banners; fullscreen effects are skipped instead. */
  staticDisplay: boolean;
  createdAtMs: number;
  updatedAtMs: number;
  comboExpiresAtMs: number;
  /** Null while a fullscreen effect is waiting in the queue. */
  expiresAtMs: number | null;
}

export interface GiftEffectQueueOptions {
  maxBanners?: number;
  maxFullscreen?: number;
  maxFullscreenQueue?: number;
  comboWindowMs?: number;
  bannerDurationMs?: number;
  fullscreenDurationMs?: number;
  highValueThreshold?: number;
  /** Corresponds to prefers-reduced-motion: banners static, fullscreen skipped. */
  reducedMotion?: boolean;
  /** User toggle: when false, effects degrade the same way as reduced motion. */
  effectsEnabled?: boolean;
}

export type GiftEnqueueReason =
  | 'accepted'
  | 'merged'
  | 'banner-slots-full'
  | 'fullscreen-queue-full'
  | 'reduced-motion'
  | 'effects-disabled'
  | 'destroyed'
  | 'invalid';

export interface GiftEnqueueResult {
  accepted: boolean;
  merged: boolean;
  degraded: boolean;
  skipped: boolean;
  queued: boolean;
  kind: GiftEffectKind | null;
  reason: GiftEnqueueReason;
  entry: GiftEffectEntry | null;
}

export interface GiftQueueStats {
  activeBannerCount: number;
  activeFullscreenCount: number;
  pendingFullscreenCount: number;
  maxBanners: number;
  maxFullscreen: number;
  maxFullscreenQueue: number;
  droppedCount: number;
  skippedFullscreenCount: number;
  comboMergedCount: number;
  enqueuedCount: number;
  reducedMotion: boolean;
  effectsEnabled: boolean;
  degradedMotion: boolean;
  destroyed: boolean;
}

function sanitizeNonNegativeInteger(value: number | undefined, fallback: number): number {
  if (typeof value !== 'number' || !Number.isFinite(value)) {
    return fallback;
  }
  return Math.max(0, Math.floor(value));
}

function sanitizePositiveMs(value: number | undefined, fallback: number): number {
  if (typeof value !== 'number' || !Number.isFinite(value) || value <= 0) {
    return fallback;
  }
  return value;
}

export class GiftEffectQueue {
  private readonly maxBanners: number;
  private readonly maxFullscreen: number;
  private readonly maxFullscreenQueue: number;
  private readonly comboWindowMs: number;
  private readonly bannerDurationMs: number;
  private readonly fullscreenDurationMs: number;
  private readonly highValueThreshold: number;

  private reducedMotion: boolean;
  private effectsEnabled: boolean;

  private activeBanners: GiftEffectEntry[] = [];
  private activeFullscreen: GiftEffectEntry[] = [];
  private fullscreenQueue: GiftEffectEntry[] = [];

  private sequence: number = 0;
  private clockMs: number = 0;
  private droppedCount: number = 0;
  private skippedFullscreenCount: number = 0;
  private comboMergedCount: number = 0;
  private enqueuedCount: number = 0;
  private destroyed: boolean = false;

  constructor(options: GiftEffectQueueOptions = {}) {
    this.maxBanners = sanitizeNonNegativeInteger(options.maxBanners, GIFT_DEFAULT_MAX_BANNERS);
    this.maxFullscreen = sanitizeNonNegativeInteger(options.maxFullscreen, GIFT_DEFAULT_MAX_FULLSCREEN);
    this.maxFullscreenQueue = sanitizeNonNegativeInteger(
      options.maxFullscreenQueue,
      GIFT_DEFAULT_MAX_FULLSCREEN_QUEUE,
    );
    this.comboWindowMs = sanitizePositiveMs(options.comboWindowMs, GIFT_DEFAULT_COMBO_WINDOW_MS);
    this.bannerDurationMs = sanitizePositiveMs(options.bannerDurationMs, GIFT_DEFAULT_BANNER_DURATION_MS);
    this.fullscreenDurationMs = sanitizePositiveMs(
      options.fullscreenDurationMs,
      GIFT_DEFAULT_FULLSCREEN_DURATION_MS,
    );
    this.highValueThreshold = sanitizePositiveMs(
      options.highValueThreshold,
      GIFT_DEFAULT_HIGH_VALUE_THRESHOLD,
    );
    this.reducedMotion = options.reducedMotion === true;
    this.effectsEnabled = options.effectsEnabled !== false;
  }

  enqueue(gift: GiftInput, nowMs?: number): GiftEnqueueResult {
    if (this.destroyed) {
      return this.rejected('destroyed', null);
    }
    const time = typeof nowMs === 'number' && Number.isFinite(nowMs) ? nowMs : this.clockMs;
    this.clockMs = time;
    this.prune(time);

    if (
      !gift ||
      typeof gift.senderUid !== 'string' ||
      gift.senderUid.length === 0 ||
      typeof gift.giftId !== 'string' ||
      gift.giftId.length === 0
    ) {
      return this.rejected('invalid', null);
    }

    const senderUid = gift.senderUid;
    const giftId = gift.giftId;
    const key = `${senderUid}:${giftId}`;
    const value =
      typeof gift.value === 'number' && Number.isFinite(gift.value) && gift.value > 0 ? gift.value : 0;
    const count =
      typeof gift.count === 'number' && Number.isFinite(gift.count) && gift.count >= 1
        ? Math.floor(gift.count)
        : 1;
    const highValue = gift.isHighValue === true || value >= this.highValueThreshold;
    const degraded = this.isDegraded();

    const comboEntry = this.findComboEntry(key, time);
    if (comboEntry !== null) {
      comboEntry.comboCount += count;
      comboEntry.updatedAtMs = time;
      comboEntry.comboExpiresAtMs = time + this.comboWindowMs;
      if (comboEntry.status === 'active') {
        const durationMs =
          comboEntry.kind === 'fullscreen' ? this.fullscreenDurationMs : this.bannerDurationMs;
        const refreshedExpiry = time + durationMs;
        comboEntry.expiresAtMs =
          comboEntry.expiresAtMs === null
            ? refreshedExpiry
            : Math.max(comboEntry.expiresAtMs, refreshedExpiry);
      }
      this.comboMergedCount += 1;
      this.enqueuedCount += 1;
      return {
        accepted: true,
        merged: true,
        degraded,
        skipped: false,
        queued: comboEntry.status === 'queued',
        kind: comboEntry.kind,
        reason: 'merged',
        entry: { ...comboEntry },
      };
    }

    const kind: GiftEffectKind = highValue ? 'fullscreen' : 'banner';
    this.sequence += 1;
    const entry: GiftEffectEntry = {
      id: `gift-${this.sequence}`,
      key,
      kind,
      status: 'active',
      senderUid,
      senderName: gift.senderName ?? senderUid,
      giftId,
      giftName: gift.giftName ?? giftId,
      comboCount: count,
      value,
      accentColor:
        gift.accentColor ??
        (kind === 'fullscreen' ? GIFT_ACCENT_COLOR : GIFT_SECONDARY_ACCENT_COLOR),
      animated: !degraded,
      particles: kind === 'fullscreen' && !degraded,
      staticDisplay: degraded,
      createdAtMs: time,
      updatedAtMs: time,
      comboExpiresAtMs: time + this.comboWindowMs,
      expiresAtMs: null,
    };

    if (kind === 'banner') {
      if (this.activeBanners.length >= this.maxBanners) {
        this.droppedCount += 1;
        return this.rejected('banner-slots-full', null, kind);
      }
      entry.expiresAtMs = time + this.bannerDurationMs;
      this.activeBanners.push(entry);
      this.enqueuedCount += 1;
      return {
        accepted: true,
        merged: false,
        degraded,
        skipped: false,
        queued: false,
        kind,
        reason: 'accepted',
        entry: { ...entry },
      };
    }

    if (degraded) {
      this.skippedFullscreenCount += 1;
      return this.rejected(this.reducedMotion ? 'reduced-motion' : 'effects-disabled', null, kind);
    }
    if (this.activeFullscreen.length < this.maxFullscreen) {
      entry.status = 'active';
      entry.expiresAtMs = time + this.fullscreenDurationMs;
      this.activeFullscreen.push(entry);
      this.enqueuedCount += 1;
      return {
        accepted: true,
        merged: false,
        degraded,
        skipped: false,
        queued: false,
        kind,
        reason: 'accepted',
        entry: { ...entry },
      };
    }
    if (this.fullscreenQueue.length < this.maxFullscreenQueue) {
      entry.status = 'queued';
      entry.expiresAtMs = null;
      this.fullscreenQueue.push(entry);
      this.enqueuedCount += 1;
      return {
        accepted: true,
        merged: false,
        degraded,
        skipped: false,
        queued: true,
        kind,
        reason: 'accepted',
        entry: { ...entry },
      };
    }

    this.droppedCount += 1;
    return this.rejected('fullscreen-queue-full', null, kind);
  }

  step(nowMs: number): GiftQueueStats {
    if (this.destroyed || !Number.isFinite(nowMs)) {
      return this.getStats();
    }
    this.clockMs = nowMs;
    this.prune(nowMs);
    return this.getStats();
  }

  clear(): void {
    this.activeBanners = [];
    this.activeFullscreen = [];
    this.fullscreenQueue = [];
  }

  destroy(): void {
    if (this.destroyed) {
      return;
    }
    this.destroyed = true;
    this.clear();
  }

  setReducedMotion(enabled: boolean): void {
    if (this.reducedMotion === enabled) {
      return;
    }
    this.reducedMotion = enabled;
    this.applyMotionPreference();
  }

  setEffectsEnabled(enabled: boolean): void {
    if (this.effectsEnabled === enabled) {
      return;
    }
    this.effectsEnabled = enabled;
    this.applyMotionPreference();
  }

  getActiveBanners(): readonly GiftEffectEntry[] {
    return this.activeBanners.map((entry) => ({ ...entry }));
  }

  getActiveFullscreen(): readonly GiftEffectEntry[] {
    return this.activeFullscreen.map((entry) => ({ ...entry }));
  }

  getQueuedFullscreen(): readonly GiftEffectEntry[] {
    return this.fullscreenQueue.map((entry) => ({ ...entry }));
  }

  getStats(): GiftQueueStats {
    return {
      activeBannerCount: this.activeBanners.length,
      activeFullscreenCount: this.activeFullscreen.length,
      pendingFullscreenCount: this.fullscreenQueue.length,
      maxBanners: this.maxBanners,
      maxFullscreen: this.maxFullscreen,
      maxFullscreenQueue: this.maxFullscreenQueue,
      droppedCount: this.droppedCount,
      skippedFullscreenCount: this.skippedFullscreenCount,
      comboMergedCount: this.comboMergedCount,
      enqueuedCount: this.enqueuedCount,
      reducedMotion: this.reducedMotion,
      effectsEnabled: this.effectsEnabled,
      degradedMotion: this.isDegraded(),
      destroyed: this.destroyed,
    };
  }

  private isDegraded(): boolean {
    return this.reducedMotion || !this.effectsEnabled;
  }

  private rejected(
    reason: Exclude<GiftEnqueueReason, 'accepted' | 'merged'>,
    entry: GiftEffectEntry | null,
    kind: GiftEffectKind | null = null,
  ): GiftEnqueueResult {
    return {
      accepted: false,
      merged: false,
      degraded: this.isDegraded(),
      skipped: reason === 'reduced-motion' || reason === 'effects-disabled',
      queued: false,
      kind,
      reason,
      entry,
    };
  }

  private findComboEntry(key: string, nowMs: number): GiftEffectEntry | null {
    const lists: readonly GiftEffectEntry[][] = [
      this.activeBanners,
      this.activeFullscreen,
      this.fullscreenQueue,
    ];
    for (const list of lists) {
      for (const entry of list) {
        if (entry.key === key && nowMs <= entry.comboExpiresAtMs) {
          return entry;
        }
      }
    }
    return null;
  }

  private prune(nowMs: number): void {
    this.activeBanners = this.activeBanners.filter(
      (entry) => entry.expiresAtMs === null || nowMs < entry.expiresAtMs,
    );
    this.activeFullscreen = this.activeFullscreen.filter(
      (entry) => entry.expiresAtMs === null || nowMs < entry.expiresAtMs,
    );
    this.promoteFullscreenQueue(nowMs);
  }

  private promoteFullscreenQueue(nowMs: number): void {
    while (this.activeFullscreen.length < this.maxFullscreen) {
      const next = this.fullscreenQueue.shift();
      if (next === undefined) {
        break;
      }
      next.status = 'active';
      next.updatedAtMs = nowMs;
      next.expiresAtMs = nowMs + this.fullscreenDurationMs;
      next.comboExpiresAtMs = Math.max(next.comboExpiresAtMs, nowMs + this.comboWindowMs);
      this.activeFullscreen.push(next);
    }
  }

  private applyMotionPreference(): void {
    const degraded = this.isDegraded();
    for (const entry of this.activeBanners) {
      entry.animated = !degraded;
      entry.particles = false;
      entry.staticDisplay = degraded;
    }
    if (degraded) {
      this.skippedFullscreenCount += this.activeFullscreen.length + this.fullscreenQueue.length;
      this.activeFullscreen = [];
      this.fullscreenQueue = [];
    }
  }
}
