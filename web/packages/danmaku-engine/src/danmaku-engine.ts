/**
 * High-performance Canvas danmaku engine (z-30 layer, pointer-events: none).
 *
 * The engine only talks to the abstract `CanvasRenderingContextLike` interface
 * so it can be driven deterministically from Node unit tests without any DOM.
 */

export const DANMAKU_Z_INDEX = 30;
export const DANMAKU_DEFAULT_COLOR = '#F8FAFC';
export const DANMAKU_STROKE_COLOR = 'rgba(0, 0, 0, 0.85)';
/** docs/07-ui-design-spec.md: default coverage is the top 0.35 ~ 0.50 of the viewport. */
export const DANMAKU_AREA_RATIO_MIN = 0.35;
export const DANMAKU_AREA_RATIO_MAX = 0.5;
export const DANMAKU_DEFAULT_AREA_RATIO = DANMAKU_AREA_RATIO_MIN;
export const DANMAKU_DEFAULT_PENDING_LIMIT = 200;
export const DANMAKU_DEFAULT_MAX_ACTIVE = 200;
export const DANMAKU_DEFAULT_FONT_SIZE = 24;
export const DANMAKU_DEFAULT_OPACITY = 1;
export const DANMAKU_DEFAULT_TRACK_GAP_PX = 24;
export const DANMAKU_DEFAULT_SCROLL_DURATION_MS = 8000;
export const DANMAKU_DEFAULT_TOP_DURATION_MS = 4000;
export const DANMAKU_FONT_FAMILY =
  "'Inter', 'PingFang SC', 'Hiragino Sans GB', 'Microsoft YaHei', 'Noto Sans SC', sans-serif";

export const DANMAKU_LAYER_STYLE = Object.freeze({
  zIndex: DANMAKU_Z_INDEX,
  pointerEvents: 'none' as const,
  areaRatioMin: DANMAKU_AREA_RATIO_MIN,
  areaRatioMax: DANMAKU_AREA_RATIO_MAX,
  defaultColor: DANMAKU_DEFAULT_COLOR,
});

export interface CanvasTextMetricsLike {
  width: number;
}

export interface CanvasRenderingContextLike {
  clearRect(x: number, y: number, width: number, height: number): void;
  fillText(text: string, x: number, y: number, maxWidth?: number): void;
  strokeText(text: string, x: number, y: number, maxWidth?: number): void;
  measureText(text: string): CanvasTextMetricsLike;
  save(): void;
  restore(): void;
  font: string;
  fillStyle: string;
  strokeStyle: string;
  globalAlpha: number;
  lineWidth: number;
  textBaseline: string;
}

export const DANMAKU_MODES = ['scroll', 'top'] as const;
export type DanmakuMode = (typeof DANMAKU_MODES)[number];

export interface DanmakuInput {
  id?: string;
  text: string;
  mode?: DanmakuMode;
  color?: string;
  fontSize?: number;
  opacity?: number;
  priority?: number;
  isVip?: boolean;
  isPaid?: boolean;
  /** Traversal duration for scroll mode, or stay duration for top mode. */
  durationMs?: number;
  /** Explicit scroll speed in px/ms; takes precedence over duration derivation. */
  speedPxPerMs?: number;
}

export interface CanvasDanmakuEngineOptions {
  context: CanvasRenderingContextLike;
  width?: number;
  height?: number;
  viewportWidth?: number;
  viewportHeight?: number;
  /** Clamped to [DANMAKU_AREA_RATIO_MIN, DANMAKU_AREA_RATIO_MAX]. */
  areaRatio?: number;
  fontSize?: number;
  lineHeight?: number;
  color?: string;
  opacity?: number;
  strokeColor?: string;
  strokeWidth?: number;
  pendingLimit?: number;
  maxActive?: number;
  trackGapPx?: number;
  scrollDurationMs?: number;
  topDurationMs?: number;
}

export interface DanmakuActiveEntry {
  id: string;
  text: string;
  mode: DanmakuMode;
  trackIndex: number;
  x: number;
  y: number;
  width: number;
  height: number;
  fontSize: number;
  color: string;
  opacity: number;
  priority: number;
  isVip: boolean;
  isPaid: boolean;
  elapsedMs: number;
  durationMs: number;
  speedPxPerMs: number;
}

export interface DanmakuStats {
  width: number;
  height: number;
  areaRatio: number;
  trackCount: number;
  activeCount: number;
  pendingCount: number;
  pendingLimit: number;
  maxActive: number;
  droppedCount: number;
  enqueuedCount: number;
  completedCount: number;
  /** Number of danmaku drawn in the most recent rendered frame. */
  renderedCount: number;
  paused: boolean;
  destroyed: boolean;
}

interface PendingDanmaku {
  id: string;
  seq: number;
  text: string;
  mode: DanmakuMode;
  color: string;
  fontSize: number;
  opacity: number;
  priority: number;
  isVip: boolean;
  isPaid: boolean;
  width: number;
  durationMs: number | null;
  speedPxPerMs: number | null;
}

interface ActiveDanmaku {
  id: string;
  text: string;
  mode: DanmakuMode;
  trackIndex: number;
  x: number;
  y: number;
  width: number;
  fontSize: number;
  color: string;
  opacity: number;
  priority: number;
  isVip: boolean;
  isPaid: boolean;
  elapsedMs: number;
  durationMs: number;
  speedPxPerMs: number;
}

function clamp(value: number, min: number, max: number): number {
  return Math.min(max, Math.max(min, value));
}

function buildFont(fontSize: number): string {
  return `600 ${fontSize}px ${DANMAKU_FONT_FAMILY}`;
}

function resolvePriority(input: DanmakuInput): number {
  const base = typeof input.priority === 'number' && Number.isFinite(input.priority) ? input.priority : 0;
  return base + (input.isPaid ? 2 : 0) + (input.isVip ? 1 : 0);
}

export class CanvasDanmakuEngine {
  private readonly context: CanvasRenderingContextLike;
  private readonly defaultFontSize: number;
  private readonly lineHeight: number;
  private readonly defaultColor: string;
  private readonly defaultOpacity: number;
  private readonly strokeColor: string;
  private readonly strokeWidth: number;
  private readonly pendingLimit: number;
  private readonly maxActive: number;
  private readonly trackGapPx: number;
  private readonly scrollDurationMs: number;
  private readonly topDurationMs: number;

  private width: number;
  private height: number;
  private areaRatio: number;
  private trackCount: number;

  private pending: PendingDanmaku[] = [];
  private active: ActiveDanmaku[] = [];

  private nextId: number = 0;
  private nextSeq: number = 0;
  private droppedCount: number = 0;
  private enqueuedCount: number = 0;
  private completedCount: number = 0;
  private lastRenderedCount: number = 0;

  private lastStepMs: number | null = null;
  private paused: boolean = false;
  private destroyed: boolean = false;

  constructor(options: CanvasDanmakuEngineOptions) {
    if (!options || !options.context) {
      throw new TypeError('CanvasDanmakuEngine requires a canvas rendering context');
    }
    const width = options.width ?? options.viewportWidth ?? 1280;
    const height = options.height ?? options.viewportHeight ?? 720;
    if (!Number.isFinite(width) || width <= 0 || !Number.isFinite(height) || height <= 0) {
      throw new RangeError('CanvasDanmakuEngine viewport dimensions must be positive numbers');
    }

    this.context = options.context;
    this.width = width;
    this.height = height;
    this.defaultFontSize =
      typeof options.fontSize === 'number' && Number.isFinite(options.fontSize) && options.fontSize > 0
        ? options.fontSize
        : DANMAKU_DEFAULT_FONT_SIZE;
    this.lineHeight =
      typeof options.lineHeight === 'number' && Number.isFinite(options.lineHeight) && options.lineHeight > 0
        ? options.lineHeight
        : Math.ceil(this.defaultFontSize * 1.5);
    this.areaRatio = clamp(
      typeof options.areaRatio === 'number' && Number.isFinite(options.areaRatio)
        ? options.areaRatio
        : DANMAKU_DEFAULT_AREA_RATIO,
      DANMAKU_AREA_RATIO_MIN,
      DANMAKU_AREA_RATIO_MAX,
    );
    this.defaultColor = options.color ?? DANMAKU_DEFAULT_COLOR;
    this.defaultOpacity = clamp(
      typeof options.opacity === 'number' && Number.isFinite(options.opacity)
        ? options.opacity
        : DANMAKU_DEFAULT_OPACITY,
      0,
      1,
    );
    this.strokeColor = options.strokeColor ?? DANMAKU_STROKE_COLOR;
    this.strokeWidth =
      typeof options.strokeWidth === 'number' && Number.isFinite(options.strokeWidth) && options.strokeWidth >= 0
        ? options.strokeWidth
        : 2;
    this.pendingLimit =
      typeof options.pendingLimit === 'number' && Number.isFinite(options.pendingLimit)
        ? Math.max(0, Math.floor(options.pendingLimit))
        : DANMAKU_DEFAULT_PENDING_LIMIT;
    this.maxActive =
      typeof options.maxActive === 'number' && Number.isFinite(options.maxActive)
        ? Math.max(0, Math.floor(options.maxActive))
        : DANMAKU_DEFAULT_MAX_ACTIVE;
    this.trackGapPx =
      typeof options.trackGapPx === 'number' && Number.isFinite(options.trackGapPx) && options.trackGapPx >= 0
        ? options.trackGapPx
        : DANMAKU_DEFAULT_TRACK_GAP_PX;
    this.scrollDurationMs =
      typeof options.scrollDurationMs === 'number' &&
      Number.isFinite(options.scrollDurationMs) &&
      options.scrollDurationMs > 0
        ? options.scrollDurationMs
        : DANMAKU_DEFAULT_SCROLL_DURATION_MS;
    this.topDurationMs =
      typeof options.topDurationMs === 'number' &&
      Number.isFinite(options.topDurationMs) &&
      options.topDurationMs > 0
        ? options.topDurationMs
        : DANMAKU_DEFAULT_TOP_DURATION_MS;

    this.trackCount = this.computeTrackCount();
  }

  enqueue(input: DanmakuInput): boolean {
    if (this.destroyed) {
      return false;
    }
    if (typeof input?.text !== 'string' || input.text.length === 0) {
      return false;
    }
    const mode: DanmakuMode = input.mode ?? 'scroll';
    if (mode !== 'scroll' && mode !== 'top') {
      return false;
    }

    const fontSize =
      typeof input.fontSize === 'number' && Number.isFinite(input.fontSize) && input.fontSize > 0
        ? input.fontSize
        : this.defaultFontSize;
    const width = this.measureTextWidth(input.text, fontSize);
    this.nextSeq += 1;
    this.nextId += 1;
    const item: PendingDanmaku = {
      id: input.id ?? `danmaku-${this.nextId}`,
      seq: this.nextSeq,
      text: input.text,
      mode,
      color: input.color ?? this.defaultColor,
      fontSize,
      opacity: clamp(
        typeof input.opacity === 'number' && Number.isFinite(input.opacity) ? input.opacity : this.defaultOpacity,
        0,
        1,
      ),
      priority: resolvePriority(input),
      isVip: input.isVip === true,
      isPaid: input.isPaid === true,
      width,
      durationMs:
        typeof input.durationMs === 'number' && Number.isFinite(input.durationMs) && input.durationMs > 0
          ? input.durationMs
          : null,
      speedPxPerMs:
        typeof input.speedPxPerMs === 'number' &&
        Number.isFinite(input.speedPxPerMs) &&
        input.speedPxPerMs > 0
          ? input.speedPxPerMs
          : null,
    };

    if (this.pending.length < this.pendingLimit) {
      this.pending.push(item);
      this.enqueuedCount += 1;
      return true;
    }

    // Queue is full: privileged danmaku may evict the lowest-priority pending item.
    if (item.priority > 0) {
      let lowestIndex = -1;
      let lowestPriority = Number.POSITIVE_INFINITY;
      for (let index = 0; index < this.pending.length; index += 1) {
        const candidate = this.pending[index];
        if (candidate === undefined) {
          continue;
        }
        if (candidate.priority < lowestPriority) {
          lowestPriority = candidate.priority;
          lowestIndex = index;
        }
      }
      if (lowestIndex >= 0 && lowestPriority < item.priority) {
        this.pending.splice(lowestIndex, 1);
        this.pending.push(item);
        this.droppedCount += 1;
        this.enqueuedCount += 1;
        return true;
      }
    }

    this.droppedCount += 1;
    return false;
  }

  step(nowMs: number): DanmakuStats {
    if (this.destroyed || this.paused || !Number.isFinite(nowMs)) {
      return this.getStats();
    }

    let delta = 0;
    if (this.lastStepMs === null) {
      this.lastStepMs = nowMs;
    } else {
      delta = Math.max(0, nowMs - this.lastStepMs);
      this.lastStepMs = nowMs;
    }

    if (delta > 0) {
      for (const item of this.active) {
        item.elapsedMs += delta;
        if (item.mode === 'scroll') {
          item.x -= item.speedPxPerMs * delta;
        }
      }
    }

    this.pruneExpired();
    this.promotePending();
    this.render();
    return this.getStats();
  }

  resize(width: number, height: number): void {
    if (!Number.isFinite(width) || width <= 0 || !Number.isFinite(height) || height <= 0) {
      throw new RangeError('CanvasDanmakuEngine viewport dimensions must be positive numbers');
    }
    this.width = width;
    this.height = height;
    this.trackCount = this.computeTrackCount();
    const maxTrackIndex = Math.max(0, this.trackCount - 1);
    for (const item of this.active) {
      if (item.trackIndex > maxTrackIndex) {
        item.trackIndex = maxTrackIndex;
      }
      item.y = item.trackIndex * this.lineHeight;
      if (item.mode === 'top') {
        item.x = (this.width - item.width) / 2;
      }
    }
  }

  clear(): void {
    if (this.destroyed) {
      return;
    }
    this.active = [];
    this.pending = [];
    this.lastRenderedCount = 0;
    this.context.clearRect(0, 0, this.width, this.height);
  }

  pause(): void {
    if (this.destroyed) {
      return;
    }
    this.paused = true;
  }

  resume(): void {
    if (this.destroyed) {
      return;
    }
    this.paused = false;
    // Re-anchor on the next step so paused wall time does not jump animations.
    this.lastStepMs = null;
  }

  destroy(): void {
    if (this.destroyed) {
      return;
    }
    this.destroyed = true;
    this.paused = false;
    this.active = [];
    this.pending = [];
    this.lastRenderedCount = 0;
    this.lastStepMs = null;
    this.context.clearRect(0, 0, this.width, this.height);
  }

  getActiveItems(): readonly DanmakuActiveEntry[] {
    return this.active.map((item) => ({
      id: item.id,
      text: item.text,
      mode: item.mode,
      trackIndex: item.trackIndex,
      x: item.x,
      y: item.y,
      width: item.width,
      height: this.lineHeight,
      fontSize: item.fontSize,
      color: item.color,
      opacity: item.opacity,
      priority: item.priority,
      isVip: item.isVip,
      isPaid: item.isPaid,
      elapsedMs: item.elapsedMs,
      durationMs: item.durationMs,
      speedPxPerMs: item.speedPxPerMs,
    }));
  }

  getStats(): DanmakuStats {
    return {
      width: this.width,
      height: this.height,
      areaRatio: this.areaRatio,
      trackCount: this.trackCount,
      activeCount: this.active.length,
      pendingCount: this.pending.length,
      pendingLimit: this.pendingLimit,
      maxActive: this.maxActive,
      droppedCount: this.droppedCount,
      enqueuedCount: this.enqueuedCount,
      completedCount: this.completedCount,
      renderedCount: this.lastRenderedCount,
      paused: this.paused,
      destroyed: this.destroyed,
    };
  }

  private computeTrackCount(): number {
    return Math.max(0, Math.floor((this.height * this.areaRatio) / this.lineHeight));
  }

  private measureTextWidth(text: string, fontSize: number): number {
    this.context.font = buildFont(fontSize);
    const metrics = this.context.measureText(text);
    const width = typeof metrics?.width === 'number' && Number.isFinite(metrics.width) ? metrics.width : 0;
    return Math.max(1, width);
  }

  private pruneExpired(): void {
    const remaining: ActiveDanmaku[] = [];
    for (const item of this.active) {
      if (this.isExpired(item)) {
        this.completedCount += 1;
      } else {
        remaining.push(item);
      }
    }
    this.active = remaining;
  }

  private isExpired(item: ActiveDanmaku): boolean {
    if (item.elapsedMs >= item.durationMs) {
      return true;
    }
    if (item.mode === 'scroll') {
      return item.x + item.width <= 0;
    }
    return false;
  }

  private promotePending(): void {
    if (this.pending.length === 0 || this.active.length >= this.maxActive) {
      return;
    }
    const candidates = this.pending
      .slice()
      .sort((left, right) => right.priority - left.priority || left.seq - right.seq);
    const promoted = new Set<PendingDanmaku>();
    for (const item of candidates) {
      if (this.active.length >= this.maxActive) {
        break;
      }
      if (this.allocate(item)) {
        promoted.add(item);
      }
    }
    if (promoted.size > 0) {
      this.pending = this.pending.filter((item) => !promoted.has(item));
    }
  }

  private allocate(item: PendingDanmaku): boolean {
    if (this.trackCount <= 0) {
      return false;
    }
    if (item.mode === 'scroll') {
      let durationMs: number;
      let speedPxPerMs: number;
      if (item.speedPxPerMs !== null) {
        speedPxPerMs = item.speedPxPerMs;
        durationMs = item.durationMs ?? (this.width + item.width) / speedPxPerMs;
      } else {
        durationMs = item.durationMs ?? this.scrollDurationMs;
        speedPxPerMs = (this.width + item.width) / durationMs;
      }
      for (let trackIndex = 0; trackIndex < this.trackCount; trackIndex += 1) {
        if (!this.isScrollTrackAvailable(trackIndex, speedPxPerMs)) {
          continue;
        }
        const y = trackIndex * this.lineHeight;
        this.active.push({
          id: item.id,
          text: item.text,
          mode: item.mode,
          trackIndex,
          x: this.width,
          y,
          width: item.width,
          fontSize: item.fontSize,
          color: item.color,
          opacity: item.opacity,
          priority: item.priority,
          isVip: item.isVip,
          isPaid: item.isPaid,
          elapsedMs: 0,
          durationMs,
          speedPxPerMs,
        });
        return true;
      }
      return false;
    }

    const durationMs = item.durationMs ?? this.topDurationMs;
    for (let trackIndex = 0; trackIndex < this.trackCount; trackIndex += 1) {
      if (!this.isTrackEmpty(trackIndex)) {
        continue;
      }
      const y = trackIndex * this.lineHeight;
      this.active.push({
        id: item.id,
        text: item.text,
        mode: item.mode,
        trackIndex,
        x: (this.width - item.width) / 2,
        y,
        width: item.width,
        fontSize: item.fontSize,
        color: item.color,
        opacity: item.opacity,
        priority: item.priority,
        isVip: item.isVip,
        isPaid: item.isPaid,
        elapsedMs: 0,
        durationMs,
        speedPxPerMs: 0,
      });
      return true;
    }
    return false;
  }

  private isTrackEmpty(trackIndex: number): boolean {
    for (const existing of this.active) {
      if (existing.trackIndex === trackIndex) {
        return false;
      }
    }
    return true;
  }

  private isScrollTrackAvailable(trackIndex: number, newSpeedPxPerMs: number): boolean {
    const rightBoundary = this.width - this.trackGapPx;
    for (const existing of this.active) {
      if (existing.trackIndex !== trackIndex) {
        continue;
      }
      if (existing.mode === 'top') {
        return false;
      }
      const prevRight = existing.x + existing.width;
      // The previous danmaku must have fully entered with the configured gap.
      if (prevRight > rightBoundary) {
        return false;
      }
      // A faster newcomer must not catch the previous danmaku before it exits.
      if (newSpeedPxPerMs > existing.speedPxPerMs && existing.speedPxPerMs > 0) {
        const distanceToPreviousTail = this.width - existing.x;
        const catchUpTimeMs = distanceToPreviousTail / (newSpeedPxPerMs - existing.speedPxPerMs);
        const previousExitTimeMs = Math.max(0, prevRight) / existing.speedPxPerMs;
        if (catchUpTimeMs < previousExitTimeMs) {
          return false;
        }
      }
    }
    return true;
  }

  private render(): void {
    const context = this.context;
    context.clearRect(0, 0, this.width, this.height);
    let rendered = 0;
    for (const item of this.active) {
      const textY = item.trackIndex * this.lineHeight + this.lineHeight / 2;
      context.save();
      context.globalAlpha = item.opacity;
      context.font = buildFont(item.fontSize);
      context.fillStyle = item.color;
      context.strokeStyle = this.strokeColor;
      context.lineWidth = this.strokeWidth;
      context.textBaseline = 'middle';
      context.strokeText(item.text, item.x, textY);
      context.fillText(item.text, item.x, textY);
      context.restore();
      rendered += 1;
    }
    this.lastRenderedCount = rendered;
  }
}
