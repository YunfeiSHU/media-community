/**
 * DOM-free player UI state controller.
 * Handles control-bar visibility (3s inactivity auto-hide), quality/route
 * switching loading flags, and the prefers-reduced-motion marker.
 */

export const DEFAULT_AUTO_HIDE_DELAY_MS = 3000;
export const REDUCED_MOTION_QUERY = '(prefers-reduced-motion: reduce)';

export type LoadingKind = 'quality' | 'route';

export interface TimerScheduler {
  setTimeout(handler: () => void, delayMs: number): unknown;
  clearTimeout(handle: unknown): void;
}

export interface PlayerUILoadingState {
  qualityLoading: boolean;
  routeLoading: boolean;
  loading: boolean;
}

export interface PlayerUIEventMap {
  visibilitychange: { visible: boolean };
  loadingchange: PlayerUILoadingState;
  reducedmotionchange: { reducedMotion: boolean };
  destroy: undefined;
}

export type PlayerUIEventName = keyof PlayerUIEventMap;
export type PlayerUIEventListener<K extends PlayerUIEventName> = (
  payload: PlayerUIEventMap[K],
) => void;

export interface PlayerUIControllerOptions {
  /** Inactivity delay before controls hide. Defaults to 3000ms. */
  autoHideDelayMs?: number;
  /** Injectable timer scheduler, useful for deterministic unit tests. */
  scheduler?: TimerScheduler;
  /** Explicit reduced-motion flag; otherwise detected via matchMedia. */
  reducedMotion?: boolean;
  /** Injectable matchMedia implementation for non-browser environments. */
  matchMedia?: (query: string) => { matches: boolean };
  onVisibilityChange?: (visible: boolean) => void;
  onLoadingChange?: (state: PlayerUILoadingState) => void;
  onReducedMotionChange?: (reducedMotion: boolean) => void;
}

export interface PlayerUIState {
  controlsVisible: boolean;
  autoHideDelayMs: number;
  qualityLoading: boolean;
  routeLoading: boolean;
  loading: boolean;
  reducedMotion: boolean;
  prefersReducedMotion: boolean;
  destroyed: boolean;
  dataAttributes: Readonly<Record<string, string>>;
}

const defaultTimerScheduler: TimerScheduler = {
  setTimeout(handler: () => void, delayMs: number): unknown {
    return globalThis.setTimeout(handler, delayMs);
  },
  clearTimeout(handle: unknown): void {
    globalThis.clearTimeout(handle as ReturnType<typeof globalThis.setTimeout>);
  },
};

const NO_TIMER = Symbol('no-timer');

function detectReducedMotion(options: PlayerUIControllerOptions): boolean {
  if (typeof options.reducedMotion === 'boolean') {
    return options.reducedMotion;
  }
  try {
    const mediaQuery =
      options.matchMedia ??
      (globalThis as unknown as {
        matchMedia?: (query: string) => { matches: boolean };
      }).matchMedia;
    if (typeof mediaQuery === 'function') {
      return Boolean(mediaQuery.call(globalThis, REDUCED_MOTION_QUERY).matches);
    }
  } catch {
    // Non-browser environment or blocked matchMedia: default to no reduction.
  }
  return false;
}

export class PlayerUIController {
  private controlsVisibleValue: boolean = true;
  private qualityLoadingValue: boolean = false;
  private routeLoadingValue: boolean = false;
  private reducedMotionValue: boolean;
  private destroyedValue: boolean = false;
  private timerHandle: unknown = NO_TIMER;
  private readonly autoHideDelay: number;
  private readonly scheduler: TimerScheduler;
  private onVisibilityChange:
    | ((visible: boolean) => void)
    | undefined;
  private onLoadingChange:
    | ((state: PlayerUILoadingState) => void)
    | undefined;
  private onReducedMotionChange:
    | ((reducedMotion: boolean) => void)
    | undefined;
  private readonly listeners = new Map<
    PlayerUIEventName,
    Set<(payload: never) => void>
  >();

  constructor(options: PlayerUIControllerOptions = {}) {
    const delay = options.autoHideDelayMs ?? DEFAULT_AUTO_HIDE_DELAY_MS;
    if (!Number.isFinite(delay) || delay < 0) {
      throw new RangeError(
        `autoHideDelayMs must be a non-negative finite number, got ${String(delay)}`,
      );
    }
    this.autoHideDelay = delay;
    this.scheduler = options.scheduler ?? defaultTimerScheduler;
    this.reducedMotionValue = detectReducedMotion(options);
    this.onVisibilityChange = options.onVisibilityChange;
    this.onLoadingChange = options.onLoadingChange;
    this.onReducedMotionChange = options.onReducedMotionChange;

    // Controls start visible and auto-hide after 3s of inactivity.
    this.scheduleAutoHide();
  }

  get controlsVisible(): boolean {
    return this.controlsVisibleValue;
  }

  get qualityLoading(): boolean {
    return this.qualityLoadingValue;
  }

  get routeLoading(): boolean {
    return this.routeLoadingValue;
  }

  get loading(): boolean {
    return this.qualityLoadingValue || this.routeLoadingValue;
  }

  get reducedMotion(): boolean {
    return this.reducedMotionValue;
  }

  get prefersReducedMotion(): boolean {
    return this.reducedMotionValue;
  }

  get autoHideDelayMs(): number {
    return this.autoHideDelay;
  }

  get isDestroyed(): boolean {
    return this.destroyedValue;
  }

  on<K extends PlayerUIEventName>(
    event: K,
    listener: PlayerUIEventListener<K>,
  ): () => void {
    if (this.destroyedValue) {
      return () => undefined;
    }
    let set = this.listeners.get(event);
    if (!set) {
      set = new Set();
      this.listeners.set(event, set);
    }
    const stored = listener as (payload: never) => void;
    set.add(stored);
    return () => this.off(event, listener);
  }

  off<K extends PlayerUIEventName>(
    event: K,
    listener: PlayerUIEventListener<K>,
  ): void {
    const set = this.listeners.get(event);
    if (!set) {
      return;
    }
    set.delete(listener as (payload: never) => void);
    if (set.size === 0) {
      this.listeners.delete(event);
    }
  }

  private emit<K extends PlayerUIEventName>(
    event: K,
    payload: PlayerUIEventMap[K],
  ): void {
    const set = this.listeners.get(event);
    if (!set) {
      return;
    }
    for (const listener of [...set]) {
      (listener as PlayerUIEventListener<K>)(payload);
    }
  }

  /** Show controls and restart the 3s inactivity timer. */
  showControls(): void {
    if (this.destroyedValue) {
      return;
    }
    this.updateControlsVisible(true);
    this.scheduleAutoHide();
  }

  /** Alias for pointer / keyboard / touch activity handlers. */
  notifyActivity(): void {
    this.showControls();
  }

  handleUserActivity(): void {
    this.showControls();
  }

  hideControls(): void {
    if (this.destroyedValue) {
      return;
    }
    this.clearAutoHideTimer();
    this.updateControlsVisible(false);
  }

  toggleControls(): void {
    if (this.destroyedValue) {
      return;
    }
    if (this.controlsVisibleValue) {
      this.hideControls();
    } else {
      this.showControls();
    }
  }

  setQualityLoading(loading: boolean): void {
    this.setLoading('quality', loading);
  }

  setRouteLoading(loading: boolean): void {
    this.setLoading('route', loading);
  }

  setLoading(kind: LoadingKind, loading: boolean): void {
    if (this.destroyedValue) {
      return;
    }
    const previousQuality = this.qualityLoadingValue;
    const previousRoute = this.routeLoadingValue;
    if (kind === 'quality') {
      this.qualityLoadingValue = loading;
    } else {
      this.routeLoadingValue = loading;
    }
    if (
      previousQuality === this.qualityLoadingValue &&
      previousRoute === this.routeLoadingValue
    ) {
      return;
    }

    const wasLoading = previousQuality || previousRoute;
    const isLoading = this.loading;
    if (isLoading && !wasLoading) {
      // Keep controls visible while switching quality or route.
      this.clearAutoHideTimer();
      this.updateControlsVisible(true);
    } else if (!isLoading && wasLoading) {
      this.scheduleAutoHide();
    }

    const payload = this.getLoadingState();
    this.emit('loadingchange', payload);
    this.onLoadingChange?.(payload);
  }

  /** Run an async operation while exposing the given loading state. */
  async runWithLoading<T>(
    kind: LoadingKind,
    task: () => Promise<T> | T,
  ): Promise<T> {
    this.setLoading(kind, true);
    try {
      return await task();
    } finally {
      this.setLoading(kind, false);
    }
  }

  setReducedMotion(reducedMotion: boolean): void {
    if (this.destroyedValue || this.reducedMotionValue === reducedMotion) {
      return;
    }
    this.reducedMotionValue = reducedMotion;
    this.emit('reducedmotionchange', { reducedMotion });
    this.onReducedMotionChange?.(reducedMotion);
  }

  getLoadingState(): PlayerUILoadingState {
    return {
      qualityLoading: this.qualityLoadingValue,
      routeLoading: this.routeLoadingValue,
      loading: this.loading,
    };
  }

  getDataAttributes(): Readonly<Record<string, string>> {
    return {
      'data-controls-visible': String(this.controlsVisibleValue),
      'data-loading': String(this.loading),
      'data-quality-loading': String(this.qualityLoadingValue),
      'data-route-loading': String(this.routeLoadingValue),
      'data-reduced-motion': String(this.reducedMotionValue),
    };
  }

  getState(): PlayerUIState {
    return {
      controlsVisible: this.controlsVisibleValue,
      autoHideDelayMs: this.autoHideDelay,
      qualityLoading: this.qualityLoadingValue,
      routeLoading: this.routeLoadingValue,
      loading: this.loading,
      reducedMotion: this.reducedMotionValue,
      prefersReducedMotion: this.reducedMotionValue,
      destroyed: this.destroyedValue,
      dataAttributes: this.getDataAttributes(),
    };
  }

  destroy(): void {
    if (this.destroyedValue) {
      return;
    }
    this.clearAutoHideTimer();
    this.destroyedValue = true;
    this.emit('destroy', undefined);
    this.listeners.clear();
    this.onVisibilityChange = undefined;
    this.onLoadingChange = undefined;
    this.onReducedMotionChange = undefined;
  }

  private updateControlsVisible(visible: boolean): void {
    if (this.controlsVisibleValue === visible) {
      return;
    }
    this.controlsVisibleValue = visible;
    this.emit('visibilitychange', { visible });
    this.onVisibilityChange?.(visible);
  }

  private scheduleAutoHide(): void {
    this.clearAutoHideTimer();
    if (this.destroyedValue || this.loading || !this.controlsVisibleValue) {
      return;
    }
    this.timerHandle = this.scheduler.setTimeout(() => {
      this.timerHandle = NO_TIMER;
      if (this.destroyedValue || this.loading) {
        return;
      }
      this.updateControlsVisible(false);
    }, this.autoHideDelay);
  }

  private clearAutoHideTimer(): void {
    if (this.timerHandle !== NO_TIMER) {
      this.scheduler.clearTimeout(this.timerHandle);
      this.timerHandle = NO_TIMER;
    }
  }
}
