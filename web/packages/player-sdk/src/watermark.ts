/**
 * Dynamic z-20 anti-screen-recording visible watermark for REQ-3.2.
 *
 * The module is intentionally DOM-free: it relies on structurally abstracted
 * canvas/container/observer interfaces so it can be unit-tested in Node and
 * also run against real browser Canvas / MutationObserver objects.
 */

import { Z_INDEX } from './types.ts';
import type { TimerScheduler } from './ui-controller.ts';

export const WATERMARK_Z_INDEX = Z_INDEX.WATERMARK;
export const WATERMARK_LAYER_CLASS = 'z-20';
export const WATERMARK_OPACITY_MIN = 0.08;
export const WATERMARK_OPACITY_MAX = 0.35;
export const WATERMARK_DEFAULT_OPACITY = 0.2;
export const WATERMARK_DEFAULT_FONT_SIZE = 14;
export const WATERMARK_DEFAULT_DRIFT_INTERVAL_MS = 3000;

export const WATERMARK_TAMPER_REASONS = [
  'node-removed',
  'display-none',
  'visibility-hidden',
  'opacity-zero',
  'z-index-lowered',
  'pointer-events-changed',
  'style-missing',
] as const;

export type WatermarkTamperReason =
  (typeof WATERMARK_TAMPER_REASONS)[number];

export interface WatermarkStyleLike {
  display?: string;
  visibility?: string;
  opacity?: string;
  zIndex?: string;
  pointerEvents?: string;
  position?: string;
}

export interface WatermarkNodeLike {
  style?: WatermarkStyleLike;
  className?: string;
  textContent?: string | null;
  isConnected?: boolean;
  parentNode?: unknown;
  setAttribute?(name: string, value: string): void;
  getAttribute?(name: string): string | null;
  remove?(): void;
}

export interface WatermarkContainerLike {
  style?: WatermarkStyleLike;
  contains?(node: unknown): boolean;
  appendChild?(node: WatermarkNodeLike): unknown;
  removeChild?(node: WatermarkNodeLike): unknown;
  clientWidth?: number;
  clientHeight?: number;
}

export interface WatermarkCanvasLike {
  width?: number;
  height?: number;
}

export interface WatermarkCanvasContextLike {
  canvas?: WatermarkCanvasLike | null;
  font?: string;
  fillStyle?: string;
  globalAlpha?: number;
  textAlign?: string;
  textBaseline?: string;
  save?(): void;
  restore?(): void;
  clearRect?(x: number, y: number, width: number, height: number): void;
  fillText(text: string, x: number, y: number): void;
  measureText?(text: string): { width: number };
}

export interface WatermarkObserveOptions {
  childList?: boolean;
  subtree?: boolean;
  attributes?: boolean;
  attributeFilter?: readonly string[];
  attributeOldValue?: boolean;
}

export interface WatermarkMutationRecordLike {
  type?: string;
  attributeName?: string | null;
  removedNodes?: ArrayLike<WatermarkNodeLike> | readonly WatermarkNodeLike[];
  addedNodes?: ArrayLike<WatermarkNodeLike> | readonly WatermarkNodeLike[];
  target?: unknown;
}

export interface DomObserverAdapter {
  observe(target: unknown, options: WatermarkObserveOptions): void;
  disconnect(): void;
  takeRecords?(): readonly WatermarkMutationRecordLike[];
}

export type MutationObserverLike = DomObserverAdapter;

export type MutationObserverFactory = (
  callback: (
    records: readonly WatermarkMutationRecordLike[],
    observer: DomObserverAdapter,
  ) => void,
) => DomObserverAdapter;

export interface WatermarkPlayerLike {
  pause(): Promise<void> | void;
}

export interface WatermarkTamperEvent {
  reason: WatermarkTamperReason;
  tamperCount: number;
  displayText: string;
  timestamp: string;
  renderedText: string | null;
}

export type WatermarkNowProvider = () => number | Date;

export interface DynamicWatermarkGuardOptions {
  /** Already-desensitized display text, e.g. `u-****-1`. */
  displayText: string;
  /** Player/container element that hosts the watermark canvas node. */
  container: WatermarkContainerLike;
  /** Watermark canvas/overlay node. Defaults to a minimal synthetic node. */
  node?: WatermarkNodeLike;
  /** Abstract 2D canvas context used for drift redraws. */
  context: WatermarkCanvasContextLike;
  /** Opacity clamped into [0.08, 0.35], defaults to 0.2. */
  opacity?: number;
  /** Font size in CSS pixels, defaults to 14. */
  fontSize?: number;
  /** Drift redraw interval in milliseconds, defaults to 3000. */
  driftIntervalMs?: number;
  scheduler?: TimerScheduler;
  now?: WatermarkNowProvider;
  random?: () => number;
  /** Observer factory; defaults to native MutationObserver when available. */
  observerFactory?: MutationObserverFactory;
  /** Bound player paused immediately when tampering is detected. */
  player?: WatermarkPlayerLike;
  /** Alternative pause callback used when no player is bound. */
  pauseCallback?: () => Promise<void> | void;
  onTamperDetected?: (event: WatermarkTamperEvent) => void;
}

export interface WatermarkGuardSnapshot {
  zIndex: typeof WATERMARK_Z_INDEX;
  layerClass: typeof WATERMARK_LAYER_CLASS;
  displayText: string;
  opacity: number;
  fontSize: number;
  driftIntervalMs: number;
  renderCount: number;
  lastRenderedText: string | null;
  lastPosition: { x: number; y: number } | null;
  tamperCount: number;
  lastTamperReason: WatermarkTamperReason | null;
  tamperReasons: readonly WatermarkTamperReason[];
  locked: boolean;
  destroyed: boolean;
}

const NO_TIMER = Symbol('watermark-no-timer');

const defaultScheduler: TimerScheduler = {
  setTimeout(handler: () => void, delayMs: number): unknown {
    return globalThis.setTimeout(handler, delayMs);
  },
  clearTimeout(handle: unknown): void {
    globalThis.clearTimeout(handle as ReturnType<typeof globalThis.setTimeout>);
  },
};

function clampUnit(value: number): number {
  if (!Number.isFinite(value) || value <= 0) {
    return 0;
  }
  if (value >= 1) {
    return 0.999999999;
  }
  return value;
}

export function clampWatermarkOpacity(value: number | undefined): number {
  if (typeof value !== 'number' || !Number.isFinite(value)) {
    return WATERMARK_DEFAULT_OPACITY;
  }
  return Math.min(
    WATERMARK_OPACITY_MAX,
    Math.max(WATERMARK_OPACITY_MIN, value),
  );
}

function maskPhoneDigits(raw: string): string {
  const digits = raw.replace(/\D/g, '');
  if (digits.length <= 4) {
    return 'u-****';
  }
  const headLength = Math.min(3, digits.length - 2);
  const head = digits.slice(0, headLength);
  const tail = digits.slice(-2);
  const stars = '*'.repeat(
    Math.max(4, digits.length - head.length - tail.length),
  );
  return `${head}${stars}${tail}`;
}

function maskGenericUid(value: string): string {
  const trimmed = value.trim();
  if (trimmed === '') {
    return 'u-****';
  }
  if (trimmed.includes('*')) {
    return trimmed;
  }
  const chars = Array.from(trimmed);
  if (chars.length <= 2) {
    return 'u-****';
  }
  const first = chars[0] ?? '';
  const last = chars[chars.length - 1] ?? '';
  return `${first}****${last}`;
}

function replacePhoneNumbers(value: string): string {
  return value.replace(
    /(?:\+?86[\s-]?)?1[3-9]\d{9}/g,
    (match) => maskPhoneDigits(match),
  );
}

/**
 * Mask a phone number or arbitrary UID so the full plaintext value is never
 * exposed in the visible watermark. Already-masked values such as `u-****-1`
 * are preserved.
 */
export function maskUserId(uid: string): string {
  const raw = typeof uid === 'string' ? uid.trim() : '';
  if (raw === '') {
    return 'u-****';
  }
  if (/^\+?[\d\s-]+$/.test(raw) && raw.replace(/\D/g, '').length >= 7) {
    return maskPhoneDigits(raw);
  }
  const phoneMasked = replacePhoneNumbers(raw);
  if (phoneMasked !== raw) {
    return maskGenericUid(phoneMasked);
  }
  return maskGenericUid(raw);
}

function sanitizeDisplayText(input: string): string {
  const raw = typeof input === 'string' ? input.trim() : '';
  if (raw === '') {
    return 'u-****';
  }
  if (/^\+?[\d\s-]+$/.test(raw) && raw.replace(/\D/g, '').length >= 7) {
    return maskPhoneDigits(raw);
  }
  return replacePhoneNumbers(raw);
}

export function formatWatermarkTimestamp(value: Date | number): string {
  const date = value instanceof Date ? value : new Date(value);
  if (Number.isNaN(date.getTime())) {
    return '00:00:00';
  }
  const pad = (part: number): string => String(part).padStart(2, '0');
  return `${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(
    date.getSeconds(),
  )}`;
}

function resolveNow(nowProvider?: WatermarkNowProvider): Date {
  const raw = nowProvider ? nowProvider() : Date.now();
  const date = raw instanceof Date ? raw : new Date(raw);
  return Number.isNaN(date.getTime()) ? new Date(0) : date;
}

function positiveNumber(value: number | undefined): number | undefined {
  return typeof value === 'number' && Number.isFinite(value) && value > 0
    ? value
    : undefined;
}

function toNodeArray(
  value:
    | ArrayLike<WatermarkNodeLike>
    | readonly WatermarkNodeLike[]
    | undefined,
): readonly WatermarkNodeLike[] {
  if (!value) {
    return [];
  }
  if (Array.isArray(value)) {
    return value as readonly WatermarkNodeLike[];
  }
  return Array.from(value as ArrayLike<WatermarkNodeLike>);
}

function getDefaultMutationObserverFactory():
  | MutationObserverFactory
  | undefined {
  const ctor = (
    globalThis as unknown as {
      MutationObserver?: new (
        callback: (
          records: readonly WatermarkMutationRecordLike[],
          observer: DomObserverAdapter,
        ) => void,
      ) => DomObserverAdapter;
    }
  ).MutationObserver;
  if (typeof ctor !== 'function') {
    return undefined;
  }
  return (callback) => new ctor(callback);
}

function swallowAsyncResult(result: unknown): void {
  if (
    result !== null &&
    result !== undefined &&
    typeof (result as PromiseLike<unknown>).then === 'function'
  ) {
    Promise.resolve(result).catch(() => undefined);
  }
}

export class DynamicWatermarkGuard {
  private readonly container: WatermarkContainerLike;
  private readonly nodeValue: WatermarkNodeLike;
  private readonly context: WatermarkCanvasContextLike;
  private readonly opacityValue: number;
  private readonly fontSizeValue: number;
  private readonly driftIntervalMsValue: number;
  private readonly scheduler: TimerScheduler;
  private readonly nowProvider: WatermarkNowProvider | undefined;
  private readonly randomProvider: () => number;
  private readonly observerFactory: MutationObserverFactory | undefined;
  private readonly onTamperDetected:
    | ((event: WatermarkTamperEvent) => void)
    | undefined;
  private readonly displayTextValue: string;
  private readonly tamperReasonsValue: WatermarkTamperReason[] = [];

  private observer: DomObserverAdapter | null = null;
  private timerHandle: unknown = NO_TIMER;
  private player: WatermarkPlayerLike | undefined;
  private pauseCallback: (() => Promise<void> | void) | undefined;
  private destroyedValue = false;
  private lockedValue = false;
  private tamperCountValue = 0;
  private lastTamperReasonValue: WatermarkTamperReason | null = null;
  private renderCountValue = 0;
  private lastRenderedTextValue: string | null = null;
  private lastPositionValue: { x: number; y: number } | null = null;

  constructor(options: DynamicWatermarkGuardOptions) {
    if (!options || typeof options !== 'object') {
      throw new TypeError('DynamicWatermarkGuard options are required');
    }
    if (!options.context) {
      throw new TypeError('DynamicWatermarkGuard requires a canvas context');
    }
    if (!options.container) {
      throw new TypeError('DynamicWatermarkGuard requires a container');
    }
    this.container = options.container;
    this.nodeValue = options.node ?? {};
    this.context = options.context;
    this.displayTextValue = sanitizeDisplayText(options.displayText ?? '');
    this.opacityValue = clampWatermarkOpacity(options.opacity);
    this.fontSizeValue =
      positiveNumber(options.fontSize) ?? WATERMARK_DEFAULT_FONT_SIZE;
    this.driftIntervalMsValue =
      positiveNumber(options.driftIntervalMs) ??
      WATERMARK_DEFAULT_DRIFT_INTERVAL_MS;
    this.scheduler = options.scheduler ?? defaultScheduler;
    this.nowProvider = options.now;
    this.randomProvider = options.random ?? Math.random;
    this.observerFactory = options.observerFactory;
    this.player = options.player;
    this.pauseCallback = options.pauseCallback;
    this.onTamperDetected = options.onTamperDetected;

    this.mountNode();
    this.applyProtectedStyle();
    this.observeDom();
    this.drawFrame();
    this.scheduleNextDrift();
  }

  get zIndex(): typeof WATERMARK_Z_INDEX {
    return WATERMARK_Z_INDEX;
  }

  get layerClass(): typeof WATERMARK_LAYER_CLASS {
    return WATERMARK_LAYER_CLASS;
  }

  get displayText(): string {
    return this.displayTextValue;
  }

  get opacity(): number {
    return this.opacityValue;
  }

  get fontSize(): number {
    return this.fontSizeValue;
  }

  get driftIntervalMs(): number {
    return this.driftIntervalMsValue;
  }

  get watermarkNode(): WatermarkNodeLike {
    return this.nodeValue;
  }

  get tamperCount(): number {
    return this.tamperCountValue;
  }

  get lastTamperReason(): WatermarkTamperReason | null {
    return this.lastTamperReasonValue;
  }

  get tamperReasons(): readonly WatermarkTamperReason[] {
    return [...this.tamperReasonsValue];
  }

  get renderCount(): number {
    return this.renderCountValue;
  }

  get lastRenderedText(): string | null {
    return this.lastRenderedTextValue;
  }

  get lastPosition(): { x: number; y: number } | null {
    return this.lastPositionValue ? { ...this.lastPositionValue } : null;
  }

  get isLocked(): boolean {
    return this.lockedValue;
  }

  get isDestroyed(): boolean {
    return this.destroyedValue;
  }

  getState(): WatermarkGuardSnapshot {
    return {
      zIndex: WATERMARK_Z_INDEX,
      layerClass: WATERMARK_LAYER_CLASS,
      displayText: this.displayTextValue,
      opacity: this.opacityValue,
      fontSize: this.fontSizeValue,
      driftIntervalMs: this.driftIntervalMsValue,
      renderCount: this.renderCountValue,
      lastRenderedText: this.lastRenderedTextValue,
      lastPosition: this.lastPositionValue
        ? { ...this.lastPositionValue }
        : null,
      tamperCount: this.tamperCountValue,
      lastTamperReason: this.lastTamperReasonValue,
      tamperReasons: [...this.tamperReasonsValue],
      locked: this.lockedValue,
      destroyed: this.destroyedValue,
    };
  }

  bindPlayer(player: WatermarkPlayerLike | undefined): this {
    this.player = player;
    return this;
  }

  setPauseCallback(
    callback: (() => Promise<void> | void) | undefined,
  ): this {
    this.pauseCallback = callback;
    return this;
  }

  /** Run an immediate integrity check, reporting a tamper if detected. */
  checkIntegrity(): WatermarkTamperReason | null {
    if (this.destroyedValue) {
      return null;
    }
    if (this.lockedValue) {
      return this.lastTamperReasonValue;
    }
    const reason = this.detectTamperReason();
    if (reason) {
      this.handleTamper(reason);
    }
    return reason;
  }

  /** Restore the protected layer and resume drifting after a tamper lock. */
  recover(): void {
    if (this.destroyedValue) {
      return;
    }
    this.lockedValue = false;
    this.mountNode();
    this.applyProtectedStyle();
    this.drawFrame();
    this.scheduleNextDrift();
  }

  destroy(): void {
    if (this.destroyedValue) {
      return;
    }
    this.destroyedValue = true;
    this.lockedValue = true;
    this.clearDriftTimer();
    const observer = this.observer;
    this.observer = null;
    if (observer) {
      try {
        observer.disconnect();
      } catch {
        // Observer cleanup must never throw during teardown.
      }
    }
    this.player = undefined;
    this.pauseCallback = undefined;
  }

  private mountNode(): void {
    const { container, nodeValue } = this;
    if (
      typeof container.contains === 'function' &&
      container.contains(nodeValue)
    ) {
      return;
    }
    if (nodeValue.parentNode === container) {
      return;
    }
    if (typeof container.appendChild === 'function') {
      try {
        container.appendChild(nodeValue);
      } catch {
        // Keep running even if a test double rejects appending.
      }
    }
  }

  private applyProtectedStyle(): void {
    const node = this.nodeValue;
    let style = node.style;
    if (!style) {
      style = {};
      node.style = style;
    }
    style.position = 'absolute';
    style.display = 'block';
    style.visibility = 'visible';
    style.opacity = String(this.opacityValue);
    style.zIndex = String(WATERMARK_Z_INDEX);
    style.pointerEvents = 'none';

    const existingClasses =
      typeof node.className === 'string'
        ? node.className.split(/\s+/).filter((item) => item.length > 0)
        : [];
    if (!existingClasses.includes(WATERMARK_LAYER_CLASS)) {
      existingClasses.push(WATERMARK_LAYER_CLASS);
      node.className = existingClasses.join(' ');
    }
    try {
      node.setAttribute?.('data-z-index', String(WATERMARK_Z_INDEX));
      node.setAttribute?.('data-layer', WATERMARK_LAYER_CLASS);
    } catch {
      // Optional DOM attribute support.
    }
  }

  private observeDom(): void {
    const factory =
      this.observerFactory ?? getDefaultMutationObserverFactory();
    if (!factory) {
      return;
    }
    try {
      const observer = factory((records) => this.handleMutations(records));
      observer.observe(this.container, {
        childList: true,
        subtree: true,
        attributes: true,
        attributeFilter: ['style', 'class'],
        attributeOldValue: true,
      });
      this.observer = observer;
    } catch {
      this.observer = null;
    }
  }

  private handleMutations(
    records: readonly WatermarkMutationRecordLike[],
  ): void {
    if (this.destroyedValue || this.lockedValue) {
      return;
    }
    let reason: WatermarkTamperReason | null = null;
    for (const record of records) {
      if (!record || record.type !== 'childList') {
        continue;
      }
      const removed = toNodeArray(record.removedNodes);
      if (removed.includes(this.nodeValue)) {
        reason = 'node-removed';
        break;
      }
    }
    if (!reason) {
      reason = this.detectTamperReason();
    }
    if (reason) {
      this.handleTamper(reason);
    }
  }

  private isNodeDetached(): boolean {
    if (this.nodeValue.isConnected === false) {
      return true;
    }
    if (typeof this.container.contains === 'function') {
      return !this.container.contains(this.nodeValue);
    }
    if (this.nodeValue.parentNode === null) {
      return true;
    }
    if (
      this.nodeValue.parentNode !== undefined &&
      this.nodeValue.parentNode !== this.container
    ) {
      return true;
    }
    return false;
  }

  private detectTamperReason(): WatermarkTamperReason | null {
    if (this.isNodeDetached()) {
      return 'node-removed';
    }
    const style = this.nodeValue.style;
    if (!style) {
      return 'style-missing';
    }
    if ((style.display ?? '').trim().toLowerCase() === 'none') {
      return 'display-none';
    }
    const visibility = (style.visibility ?? '').trim().toLowerCase();
    if (visibility === 'hidden' || visibility === 'collapse') {
      return 'visibility-hidden';
    }
    const opacityRaw = style.opacity;
    if (opacityRaw !== undefined && opacityRaw !== '') {
      const opacity = Number(opacityRaw);
      if (
        !Number.isFinite(opacity) ||
        opacity <= 0 ||
        opacity < WATERMARK_OPACITY_MIN
      ) {
        return 'opacity-zero';
      }
    }
    const zIndexRaw = style.zIndex;
    const zIndex =
      typeof zIndexRaw === 'string' && zIndexRaw.trim() !== ''
        ? Number(zIndexRaw)
        : Number.NaN;
    if (!Number.isFinite(zIndex) || zIndex < WATERMARK_Z_INDEX) {
      return 'z-index-lowered';
    }
    if ((style.pointerEvents ?? '').trim().toLowerCase() !== 'none') {
      return 'pointer-events-changed';
    }
    return null;
  }

  private handleTamper(reason: WatermarkTamperReason): void {
    if (this.destroyedValue || this.lockedValue) {
      return;
    }
    this.lockedValue = true;
    this.tamperCountValue += 1;
    this.lastTamperReasonValue = reason;
    this.tamperReasonsValue.push(reason);
    this.clearDriftTimer();

    const event: WatermarkTamperEvent = {
      reason,
      tamperCount: this.tamperCountValue,
      displayText: this.displayTextValue,
      timestamp: formatWatermarkTimestamp(resolveNow(this.nowProvider)),
      renderedText: this.lastRenderedTextValue,
    };
    try {
      this.onTamperDetected?.(event);
    } catch {
      // Callback errors must not prevent pausing playback.
    }
    this.pauseBoundPlayer();
  }

  private pauseBoundPlayer(): void {
    if (this.player && typeof this.player.pause === 'function') {
      try {
        swallowAsyncResult(this.player.pause());
      } catch {
        // Ignore synchronous pause failures; the tamper event was still emitted.
      }
      return;
    }
    if (this.pauseCallback) {
      try {
        swallowAsyncResult(this.pauseCallback());
      } catch {
        // Ignore synchronous pause callback failures.
      }
    }
  }

  private resolveCanvasSize(): { width: number; height: number } {
    const canvas = this.context.canvas;
    const width =
      positiveNumber(canvas?.width) ??
      positiveNumber(this.container.clientWidth) ??
      640;
    const height =
      positiveNumber(canvas?.height) ??
      positiveNumber(this.container.clientHeight) ??
      360;
    return { width, height };
  }

  private drawFrame(): void {
    if (this.destroyedValue) {
      return;
    }
    const context = this.context;
    const { width, height } = this.resolveCanvasSize();
    const timestamp = formatWatermarkTimestamp(resolveNow(this.nowProvider));
    const text = `${this.displayTextValue} ${timestamp}`;
    const fontSize = this.fontSizeValue;
    let textWidth = Array.from(text).length * fontSize * 0.6;
    try {
      const measured = context.measureText?.(text);
      if (
        measured &&
        Number.isFinite(measured.width) &&
        measured.width > 0
      ) {
        textWidth = measured.width;
      }
    } catch {
      // Fallback to the approximate width above.
    }
    const maxX = Math.max(0, width - textWidth - 8);
    const maxY = Math.max(0, height - fontSize - 8);
    const randomX = clampUnit(this.randomProvider());
    const randomY = clampUnit(this.randomProvider());
    const x = Math.round(4 + randomX * maxX);
    const y = Math.round(4 + randomY * maxY);

    try {
      context.clearRect?.(0, 0, width, height);
      context.save?.();
      context.font = `${fontSize}px "Inter", "PingFang SC", "Microsoft YaHei", sans-serif`;
      context.fillStyle = '#F8FAFC';
      context.textAlign = 'left';
      context.textBaseline = 'top';
      context.globalAlpha = 1;
      context.fillText(text, x, y);
      context.restore?.();
    } catch {
      // Canvas drawing failures must not break playback.
    }

    this.renderCountValue += 1;
    this.lastRenderedTextValue = text;
    this.lastPositionValue = { x, y };
  }

  private scheduleNextDrift(): void {
    this.clearDriftTimer();
    if (this.destroyedValue || this.lockedValue) {
      return;
    }
    this.timerHandle = this.scheduler.setTimeout(() => {
      this.timerHandle = NO_TIMER;
      if (this.destroyedValue || this.lockedValue) {
        return;
      }
      const tamper = this.detectTamperReason();
      if (tamper) {
        this.handleTamper(tamper);
        return;
      }
      this.drawFrame();
      this.scheduleNextDrift();
    }, this.driftIntervalMsValue);
  }

  private clearDriftTimer(): void {
    if (this.timerHandle !== NO_TIMER) {
      this.scheduler.clearTimeout(this.timerHandle);
      this.timerHandle = NO_TIMER;
    }
  }
}
