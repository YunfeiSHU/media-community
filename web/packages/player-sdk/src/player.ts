import {
  PlayerSDKError,
  STREAM_FORMATS,
  STREAM_MODES,
  canTransition,
  type BrowserPlatform,
  type KernelSelection,
  type PlayerErrorCode,
  type PlayerEventMap,
  type PlayerEventName,
  type PlayerEventListener,
  type PlayerKernel,
  type PlayerState,
  type StreamQuality,
  type StreamSource,
} from './types.ts';
import { detectBrowserPlatform, selectPlayerKernel } from './matrix.ts';
import {
  createKernelAdapter,
  type AdapterEventMap,
  type AdapterEventName,
  type KernelAdapter,
  type KernelAdapterOptions,
} from './adapters.ts';
import {
  PlayerUIController,
  type PlayerUIControllerOptions,
} from './ui-controller.ts';

export type KernelAdapterFactory = (
  kernel: PlayerKernel,
  selection: KernelSelection,
  options?: KernelAdapterOptions,
) => KernelAdapter;

export interface UnifiedMediaPlayerOptions {
  /** Explicit platform override; auto-detected when omitted. */
  platform?: BrowserPlatform;
  /** User agent used for auto-detection (defaults to navigator.userAgent). */
  userAgent?: string;
  maxTouchPoints?: number;
  /** Global adapter factory override. */
  adapterFactory?: KernelAdapterFactory;
  /** Per-kernel adapter factories; takes precedence over the default factory. */
  adapters?: Partial<Record<PlayerKernel, KernelAdapterFactory>>;
  adapterOptions?: KernelAdapterOptions;
  /** Injected UI controller. When omitted, the player creates its own. */
  ui?: PlayerUIController;
  uiOptions?: PlayerUIControllerOptions;
  /** Set false to disable automatic UI controller creation. */
  createUI?: boolean;
}

export interface PlayerSnapshot {
  state: PlayerState;
  platform: BrowserPlatform;
  source: StreamSource | null;
  route: KernelSelection | null;
  url: string | null;
  currentQualityId: string | null;
  currentTime: number;
  duration: number;
}

function detectNavigator(): { userAgent?: string; maxTouchPoints?: number } | undefined {
  return (globalThis as unknown as {
    navigator?: { userAgent?: string; maxTouchPoints?: number };
  }).navigator;
}

function isStreamMode(value: unknown): value is StreamSource['mode'] {
  return (
    typeof value === 'string' &&
    (STREAM_MODES as readonly string[]).includes(value)
  );
}

function isStreamFormat(value: unknown): value is StreamSource['format'] {
  return (
    typeof value === 'string' &&
    (STREAM_FORMATS as readonly string[]).includes(value)
  );
}

export class UnifiedMediaPlayer {
  readonly platform: BrowserPlatform;
  readonly ui: PlayerUIController | null;

  private stateValue: PlayerState = 'idle';
  private adapter: KernelAdapter | null = null;
  private adapterUnsubscribers: Array<() => void> = [];
  private currentSourceValue: StreamSource | null = null;
  private currentRouteValue: KernelSelection | null = null;
  private activeUrlValue: string | null = null;
  private currentQualityIdValue: string | null = null;
  private urlIndex: number = 0;
  private operationToken: number = 0;
  private readonly adapterFactory: KernelAdapterFactory | null;
  private readonly adapterFactories: Partial<
    Record<PlayerKernel, KernelAdapterFactory>
  >;
  private readonly adapterOptions: KernelAdapterOptions;
  private readonly listeners = new Map<
    PlayerEventName,
    Set<(payload: never) => void>
  >();

  constructor(options: UnifiedMediaPlayerOptions = {}) {
    const navigatorLike = detectNavigator();
    const userAgent = options.userAgent ?? navigatorLike?.userAgent ?? '';
    const maxTouchPoints =
      options.maxTouchPoints ?? navigatorLike?.maxTouchPoints ?? 0;
    this.platform =
      options.platform ?? detectBrowserPlatform(userAgent, maxTouchPoints);
    this.adapterFactory = options.adapterFactory ?? null;
    this.adapterFactories = options.adapters ?? {};
    this.adapterOptions = options.adapterOptions ?? {};

    if (options.ui) {
      this.ui = options.ui;
    } else if (options.createUI === false) {
      this.ui = null;
    } else {
      this.ui = new PlayerUIController(options.uiOptions);
    }
  }

  get state(): PlayerState {
    return this.stateValue;
  }

  get currentSource(): StreamSource | null {
    return this.currentSourceValue;
  }

  get route(): KernelSelection | null {
    return this.currentRouteValue;
  }

  get currentQualityId(): string | null {
    return this.currentQualityIdValue;
  }

  get activeUrl(): string | null {
    return this.activeUrlValue;
  }

  get isDestroyed(): boolean {
    return this.stateValue === 'destroyed';
  }

  on<K extends PlayerEventName>(
    event: K,
    listener: PlayerEventListener<K>,
  ): () => void {
    if (this.stateValue === 'destroyed') {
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

  off<K extends PlayerEventName>(
    event: K,
    listener: PlayerEventListener<K>,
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

  private emit<K extends PlayerEventName>(
    event: K,
    payload: PlayerEventMap[K],
  ): void {
    const set = this.listeners.get(event);
    if (!set) {
      return;
    }
    for (const listener of [...set]) {
      (listener as PlayerEventListener<K>)(payload);
    }
  }

  getState(): PlayerSnapshot {
    return {
      state: this.stateValue,
      platform: this.platform,
      source: this.currentSourceValue,
      route: this.currentRouteValue,
      url: this.activeUrlValue,
      currentQualityId: this.currentQualityIdValue,
      currentTime: this.getCurrentTime(),
      duration: this.getDuration(),
    };
  }

  getCurrentTime(): number {
    const value = this.adapter?.getCurrentTime() ?? 0;
    return typeof value === 'number' && Number.isFinite(value) ? value : 0;
  }

  getDuration(): number {
    const value = this.adapter?.getDuration() ?? 0;
    return typeof value === 'number' && Number.isFinite(value) ? value : 0;
  }

  async load(source: StreamSource): Promise<void> {
    this.assertNotDestroyed('load');
    this.validateSource(source);
    await this.startLoad(source, { resetUrlIndex: true });
  }

  /**
   * Error recovery: reload the current source, cycling through backupUrls when
   * available. Allowed from any non-destroyed state after a source was loaded.
   */
  async retry(): Promise<void> {
    this.assertNotDestroyed('retry');
    const source = this.currentSourceValue;
    if (!source) {
      throw new PlayerSDKError('No source loaded; call load() before retry()', {
        code: 'NOT_LOADED',
        fatal: false,
        context: 'retry',
      });
    }
    await this.startLoad(source, { resetUrlIndex: false, advanceUrl: true });
  }

  async play(): Promise<void> {
    this.assertNotDestroyed('play');
    const adapter = this.adapter;
    if (!adapter || !this.currentSourceValue) {
      throw new PlayerSDKError('No media loaded; call load() before play()', {
        code: 'NOT_LOADED',
        fatal: false,
        context: 'play',
      });
    }
    if (this.stateValue === 'playing') {
      return;
    }
    if (this.stateValue !== 'paused' && this.stateValue !== 'buffering') {
      throw new PlayerSDKError(
        `Cannot play from state "${this.stateValue}"`,
        { code: 'INVALID_STATE', fatal: false, context: 'play' },
      );
    }
    const token = this.operationToken;
    try {
      await adapter.play();
      if (token !== this.operationToken || this.isCurrentState('destroyed')) {
        return;
      }
      if (
        !this.isCurrentState('playing') &&
        canTransition(this.stateValue, 'playing')
      ) {
        this.transitionTo('playing');
      }
    } catch (error) {
      if (token !== this.operationToken || this.isCurrentState('destroyed')) {
        return;
      }
      const playerError = this.normalizeError(error, 'PLAY_FAILED', 'play');
      this.failWithError(playerError);
      throw playerError;
    }
  }

  async pause(): Promise<void> {
    this.assertNotDestroyed('pause');
    const adapter = this.adapter;
    if (!adapter) {
      if (this.stateValue === 'idle') {
        return;
      }
      throw new PlayerSDKError('No media loaded', {
        code: 'NOT_LOADED',
        fatal: false,
        context: 'pause',
      });
    }
    if (this.stateValue === 'paused' || this.stateValue === 'idle') {
      return;
    }
    if (this.stateValue !== 'playing' && this.stateValue !== 'buffering') {
      throw new PlayerSDKError(
        `Cannot pause from state "${this.stateValue}"`,
        { code: 'INVALID_STATE', fatal: false, context: 'pause' },
      );
    }
    const token = this.operationToken;
    try {
      await adapter.pause();
      if (token !== this.operationToken || this.isCurrentState('destroyed')) {
        return;
      }
      if (this.stateValue === 'playing' || this.stateValue === 'buffering') {
        this.transitionTo('paused');
      }
    } catch (error) {
      if (token !== this.operationToken || this.isCurrentState('destroyed')) {
        return;
      }
      const playerError = this.normalizeError(error, 'PAUSE_FAILED', 'pause');
      this.failWithError(playerError);
      throw playerError;
    }
  }

  /**
   * Stop playback and release the active kernel adapter while retaining the
   * current `StreamSource` so the player can be restored later with `load()`
   * and `play()`. Used when temporarily switching to an RTC session.
   */
  unload(): void {
    this.assertNotDestroyed('unload');
    if (!this.currentSourceValue) {
      return;
    }
    this.operationToken += 1;
    this.teardownAdapter();
    this.ui?.setRouteLoading(false);
    this.ui?.setQualityLoading(false);
    if (
      this.stateValue !== 'paused' &&
      this.stateValue !== 'idle' &&
      this.stateValue !== 'error' &&
      canTransition(this.stateValue, 'paused')
    ) {
      this.transitionTo('paused');
    }
  }

  async switchQuality(quality: string | StreamQuality): Promise<void> {
    this.assertNotDestroyed('switchQuality');
    const source = this.currentSourceValue;
    const adapter = this.adapter;
    if (!source || !adapter) {
      throw new PlayerSDKError('No media loaded', {
        code: 'NOT_LOADED',
        fatal: false,
        context: 'switchQuality',
      });
    }
    if (
      this.stateValue !== 'paused' &&
      this.stateValue !== 'playing' &&
      this.stateValue !== 'buffering'
    ) {
      throw new PlayerSDKError(
        `Cannot switch quality from state "${this.stateValue}"`,
        { code: 'INVALID_STATE', fatal: false, context: 'switchQuality' },
      );
    }

    let target: StreamQuality;
    try {
      target = this.resolveQuality(source, quality);
    } catch (error) {
      const playerError = this.normalizeNonFatal(
        error,
        'QUALITY_NOT_FOUND',
        'switchQuality',
      );
      this.emit('error', playerError);
      throw playerError;
    }

    if (this.currentQualityIdValue === target.id) {
      return;
    }

    const previousQualityId = this.currentQualityIdValue;
    const resumeState: PlayerState =
      this.stateValue === 'paused' ? 'paused' : 'playing';
    const token = this.operationToken;

    this.ui?.setQualityLoading(true);
    try {
      this.transitionTo('switching');
      await adapter.switchQuality(target, source);
      if (token !== this.operationToken || this.isCurrentState('destroyed')) {
        return;
      }
      this.currentQualityIdValue = target.id;
      this.emit('qualitychange', {
        qualityId: target.id,
        previousQualityId,
        quality: target,
      });
      if (this.isCurrentState('switching')) {
        this.transitionTo(resumeState);
      }
    } catch (error) {
      if (token !== this.operationToken || this.isCurrentState('destroyed')) {
        return;
      }
      const playerError = this.normalizeNonFatal(
        error,
        'QUALITY_SWITCH_FAILED',
        'switchQuality',
      );
      if (this.isCurrentState('switching')) {
        if (canTransition(this.stateValue, resumeState)) {
          this.transitionTo(resumeState);
        } else if (canTransition(this.stateValue, 'paused')) {
          this.transitionTo('paused');
        }
      }
      this.emit('error', playerError);
      throw playerError;
    } finally {
      if (token === this.operationToken) {
        this.ui?.setQualityLoading(false);
      }
    }
  }

  destroy(): void {
    if (this.stateValue === 'destroyed') {
      return;
    }
    this.operationToken += 1;
    this.teardownAdapter();
    this.currentSourceValue = null;
    this.currentRouteValue = null;
    this.activeUrlValue = null;
    this.currentQualityIdValue = null;
    this.urlIndex = 0;
    this.transitionTo('destroyed');
    this.emit('destroy', undefined);
    this.ui?.destroy();
    this.listeners.clear();
  }

  private assertNotDestroyed(action: string): void {
    if (this.stateValue === 'destroyed') {
      throw new PlayerSDKError(
        `Cannot call ${action}() on a destroyed player`,
        { code: 'DESTROYED', fatal: true, context: action },
      );
    }
  }

  private isCurrentState(...states: PlayerState[]): boolean {
    return states.includes(this.stateValue);
  }

  private validateSource(source: StreamSource): void {
    if (!source || typeof source !== 'object') {
      throw new PlayerSDKError('StreamSource must be an object', {
        code: 'INVALID_SOURCE',
        fatal: false,
        context: 'load',
      });
    }
    if (typeof source.url !== 'string' || source.url.trim() === '') {
      throw new PlayerSDKError('StreamSource.url must be a non-empty string', {
        code: 'INVALID_SOURCE',
        fatal: false,
        context: 'load',
      });
    }
    if (!isStreamMode(source.mode)) {
      throw new PlayerSDKError(
        `Invalid StreamSource.mode: ${String(source.mode)}`,
        { code: 'INVALID_SOURCE', fatal: false, context: 'load' },
      );
    }
    if (!isStreamFormat(source.format)) {
      throw new PlayerSDKError(
        `Invalid StreamSource.format: ${String(source.format)}`,
        { code: 'INVALID_SOURCE', fatal: false, context: 'load' },
      );
    }
  }

  private async startLoad(
    source: StreamSource,
    options: { resetUrlIndex: boolean; advanceUrl?: boolean },
  ): Promise<void> {
    const token = ++this.operationToken;
    this.teardownAdapter();
    this.currentSourceValue = source;
    this.currentRouteValue = null;
    this.currentQualityIdValue = this.pickDefaultQualityId(source);

    if (options.resetUrlIndex) {
      this.urlIndex = 0;
    } else if (options.advanceUrl) {
      const urls = this.collectUrls(source);
      this.urlIndex = urls.length > 0 ? (this.urlIndex + 1) % urls.length : 0;
    }
    this.activeUrlValue = this.resolveUrlForIndex(source, this.urlIndex);
    this.ui?.setQualityLoading(false);
    this.ui?.setRouteLoading(true);

    try {
      this.transitionTo('loading');
      const route = this.resolveRoute(source);
      if (token !== this.operationToken || this.isCurrentState('destroyed')) {
        return;
      }
      this.currentRouteValue = route;
      const adapterSource = this.resolveSourceForRoute(
        source,
        route,
        this.activeUrlValue,
      );
      this.activeUrlValue = adapterSource.url;

      const adapter = this.createAdapter(route);
      this.adapter = adapter;
      this.bindAdapter(adapter, token);

      await adapter.load(adapterSource, route);
      if (token !== this.operationToken || this.isCurrentState('destroyed')) {
        return;
      }
      if (this.stateValue === 'loading') {
        this.transitionTo('paused');
      }
      this.emit('loaded', { source, route, url: adapterSource.url });
    } catch (error) {
      if (token !== this.operationToken || this.stateValue === 'destroyed') {
        return;
      }
      const playerError = this.normalizeError(error, 'LOAD_FAILED', 'load');
      this.failWithError(playerError);
      throw playerError;
    } finally {
      if (token === this.operationToken) {
        this.ui?.setRouteLoading(false);
      }
    }
  }

  private resolveRoute(source: StreamSource): KernelSelection {
    const formats =
      source.availableFormats && source.availableFormats.length > 0
        ? source.availableFormats
        : [source.format];
    return selectPlayerKernel(this.platform, source.mode, formats);
  }

  private resolveSourceForRoute(
    source: StreamSource,
    route: KernelSelection,
    activeUrl: string | null,
  ): StreamSource {
    const url =
      route.format === source.format
        ? activeUrl
        : source.formatUrls?.[route.format];
    if (!url) {
      throw new PlayerSDKError(
        `Source does not provide a URL for selected format "${route.format}"`,
        {
          code: 'UNSUPPORTED_FORMAT',
          fatal: true,
          context: 'load',
        },
      );
    }
    return { ...source, url, format: route.format };
  }

  private createAdapter(route: KernelSelection): KernelAdapter {
    const factory =
      this.adapterFactory ??
      this.adapterFactories[route.kernel];
    if (factory) {
      return factory(route.kernel, route, this.adapterOptions);
    }
    return createKernelAdapter(route.kernel, this.adapterOptions);
  }

  private bindAdapter(adapter: KernelAdapter, token: number): void {
    const subscribe = <K extends AdapterEventName>(
      event: K,
      handler: (payload: AdapterEventMap[K]) => void,
    ): void => {
      this.adapterUnsubscribers.push(adapter.on(event, handler));
    };

    subscribe('playing', () => {
      if (token !== this.operationToken || this.stateValue === 'destroyed') {
        return;
      }
      if (
        this.stateValue !== 'playing' &&
        canTransition(this.stateValue, 'playing')
      ) {
        this.transitionTo('playing');
      }
    });
    subscribe('paused', () => {
      if (token !== this.operationToken || this.stateValue === 'destroyed') {
        return;
      }
      if (this.stateValue === 'playing' || this.stateValue === 'buffering') {
        this.transitionTo('paused');
      }
    });
    subscribe('waiting', () => {
      if (token !== this.operationToken || this.stateValue === 'destroyed') {
        return;
      }
      if (this.stateValue === 'playing' || this.stateValue === 'loading') {
        this.transitionTo('buffering');
      }
    });
    subscribe('timeupdate', (payload) => {
      if (token !== this.operationToken || this.stateValue === 'destroyed') {
        return;
      }
      this.emit('timeupdate', {
        currentTime: payload.currentTime,
        duration: payload.duration,
      });
    });
    subscribe('ended', () => {
      if (token !== this.operationToken || this.stateValue === 'destroyed') {
        return;
      }
      if (this.stateValue === 'error') {
        return;
      }
      if (
        this.stateValue !== 'paused' &&
        canTransition(this.stateValue, 'paused')
      ) {
        this.transitionTo('paused');
      }
      this.emit('ended', { state: this.stateValue });
    });
    subscribe('error', (error) => {
      if (token !== this.operationToken || this.stateValue === 'destroyed') {
        return;
      }
      const playerError = this.normalizeError(error, 'MEDIA_ERROR', 'adapter');
      this.failWithError(playerError);
    });
  }

  private teardownAdapter(): void {
    for (const unsubscribe of this.adapterUnsubscribers) {
      unsubscribe();
    }
    this.adapterUnsubscribers = [];
    const adapter = this.adapter;
    this.adapter = null;
    if (adapter) {
      try {
        adapter.destroy();
      } catch {
        // Cleanup errors must not prevent loading a new source.
      }
    }
  }

  private transitionTo(next: PlayerState): void {
    if (next === this.stateValue) {
      return;
    }
    if (!canTransition(this.stateValue, next)) {
      throw new PlayerSDKError(
        `Invalid player state transition: "${this.stateValue}" -> "${next}"`,
        { code: 'INVALID_STATE', fatal: false, context: 'stateMachine' },
      );
    }
    const previousState = this.stateValue;
    this.stateValue = next;
    this.emit('statechange', { previousState, state: next });
    if (next === 'destroyed') {
      return;
    }
    if (previousState === 'buffering' && next !== 'buffering') {
      this.emit('buffering', {
        buffering: false,
        currentTime: this.getCurrentTime(),
      });
    }
    if (next === 'buffering' && previousState !== 'buffering') {
      this.emit('buffering', {
        buffering: true,
        currentTime: this.getCurrentTime(),
      });
    }
    if (next === 'playing' && previousState !== 'playing') {
      this.emit('play', { state: next });
    }
    if (
      next === 'paused' &&
      (previousState === 'playing' || previousState === 'buffering')
    ) {
      this.emit('pause', { state: next });
    }
  }

  private failWithError(error: PlayerSDKError): void {
    if (this.stateValue === 'destroyed') {
      return;
    }
    if (
      this.stateValue !== 'error' &&
      canTransition(this.stateValue, 'error')
    ) {
      this.transitionTo('error');
    }
    this.ui?.setRouteLoading(false);
    this.ui?.setQualityLoading(false);
    this.emit('error', error);
  }

  private normalizeError(
    error: unknown,
    fallbackCode: PlayerErrorCode,
    context: string,
  ): PlayerSDKError {
    if (error instanceof PlayerSDKError) {
      return error;
    }
    const message =
      error instanceof Error
        ? error.message
        : typeof error === 'string' && error.length > 0
          ? error
          : 'Unknown player error';
    return new PlayerSDKError(message, {
      code: fallbackCode,
      fatal: true,
      cause: error,
      context,
    });
  }

  private normalizeNonFatal(
    error: unknown,
    fallbackCode: PlayerErrorCode,
    context: string,
  ): PlayerSDKError {
    const normalized = this.normalizeError(error, fallbackCode, context);
    if (!normalized.fatal) {
      return normalized;
    }
    return new PlayerSDKError(normalized.message, {
      code: normalized.code,
      fatal: false,
      cause: normalized,
      context,
    });
  }

  private resolveQuality(
    source: StreamSource,
    input: string | StreamQuality,
  ): StreamQuality {
    if (typeof input === 'string') {
      const found = source.qualities?.find((item) => item.id === input);
      if (!found) {
        throw new PlayerSDKError(`Quality "${input}" not found`, {
          code: 'QUALITY_NOT_FOUND',
          fatal: false,
          context: 'switchQuality',
        });
      }
      return found;
    }
    if (
      !input ||
      typeof input !== 'object' ||
      typeof input.id !== 'string' ||
      input.id.trim() === ''
    ) {
      throw new PlayerSDKError('Invalid quality descriptor', {
        code: 'QUALITY_NOT_FOUND',
        fatal: false,
        context: 'switchQuality',
      });
    }
    if (source.qualities && source.qualities.length > 0) {
      const found = source.qualities.find((item) => item.id === input.id);
      if (!found) {
        throw new PlayerSDKError(`Quality "${input.id}" not found`, {
          code: 'QUALITY_NOT_FOUND',
          fatal: false,
          context: 'switchQuality',
        });
      }
      return found;
    }
    return input;
  }

  private pickDefaultQualityId(source: StreamSource): string | null {
    if (!source.qualities || source.qualities.length === 0) {
      return null;
    }
    if (
      source.defaultQualityId &&
      source.qualities.some((quality) => quality.id === source.defaultQualityId)
    ) {
      return source.defaultQualityId;
    }
    return source.qualities[0]?.id ?? null;
  }

  private collectUrls(source: StreamSource): string[] {
    const urls: string[] = [];
    const candidates = [source.url, ...(source.backupUrls ?? [])];
    for (const candidate of candidates) {
      if (
        typeof candidate === 'string' &&
        candidate.length > 0 &&
        !urls.includes(candidate)
      ) {
        urls.push(candidate);
      }
    }
    return urls;
  }

  private resolveUrlForIndex(source: StreamSource, index: number): string {
    const urls = this.collectUrls(source);
    if (urls.length === 0) {
      return source.url;
    }
    return urls[index % urls.length] ?? source.url;
  }
}
