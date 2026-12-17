import {
  PlayerSDKError,
  type KernelSelection,
  type PlayerKernel,
  type StreamQuality,
  type StreamSource,
} from './types.ts';

/**
 * Minimal media element contract used by the adapters. Real `<video>` elements
 * satisfy it, and tests can inject a small fake object without any DOM.
 */
export interface MediaElementLike {
  src?: string;
  currentTime?: number;
  duration?: number;
  paused?: boolean;
  readyState?: number;
  crossOrigin?: string | null;
  play(): Promise<void> | void;
  pause(): void;
  load?(): void;
  addEventListener?(type: string, listener: (event: unknown) => void): void;
  removeEventListener?(type: string, listener: (event: unknown) => void): void;
  setAttribute?(name: string, value: string): void;
  removeAttribute?(name: string): void;
}

export interface AdapterEventMap {
  ready: { duration: number };
  playing: undefined;
  paused: undefined;
  waiting: undefined;
  timeupdate: { currentTime: number; duration: number };
  ended: undefined;
  error: PlayerSDKError;
}

export type AdapterEventName = keyof AdapterEventMap;
export type AdapterEventListener<K extends AdapterEventName> = (
  payload: AdapterEventMap[K],
) => void;

export type AdapterEventSink = <K extends AdapterEventName>(
  event: K,
  payload: AdapterEventMap[K],
) => void;

/**
 * Low-level driver hook. Injected drivers can implement playback without a
 * browser DOM, or wrap a real Shaka / mpegts.js / hls.js instance.
 */
export interface KernelDriver {
  load(source: StreamSource, route: KernelSelection): Promise<void> | void;
  play(): Promise<void> | void;
  pause(): void | Promise<void>;
  switchQuality?(
    quality: StreamQuality,
    source: StreamSource,
  ): Promise<void> | void;
  destroy?(): void | Promise<void>;
  getCurrentTime?(): number;
  getDuration?(): number;
  setEventSink?(sink: AdapterEventSink): void;
}

export interface KernelAdapter {
  readonly kernel: PlayerKernel;
  on<K extends AdapterEventName>(
    event: K,
    listener: AdapterEventListener<K>,
  ): () => void;
  off<K extends AdapterEventName>(
    event: K,
    listener: AdapterEventListener<K>,
  ): void;
  load(source: StreamSource, route: KernelSelection): Promise<void>;
  play(): Promise<void>;
  pause(): Promise<void>;
  switchQuality(quality: StreamQuality, source: StreamSource): Promise<void>;
  destroy(): void;
  getCurrentTime(): number;
  getDuration(): number;
}

export interface ShakaPlayerLike {
  load(url: string, ...args: unknown[]): Promise<unknown> | unknown;
  configure?(config: Record<string, unknown>): void;
  unload?(): Promise<void> | void;
  destroy?(): Promise<void> | void;
  play?(): Promise<void> | void;
  pause?(): void;
  selectVariantTrack?(track: unknown, clearBuffer?: boolean): void;
  getVariantTracks?(): Array<Record<string, unknown>>;
}

export interface ShakaLibLike {
  Player: new (video?: MediaElementLike) => ShakaPlayerLike;
}

export interface MpegtsPlayerLike {
  attachMediaElement?(media: MediaElementLike): void;
  detachMediaElement?(): void;
  load?(): Promise<void> | void;
  play?(): Promise<void> | void;
  pause?(): void;
  unload?(): void;
  destroy?(): void;
  on?(event: string, listener: (...args: unknown[]) => void): void;
  off?(event: string, listener: (...args: unknown[]) => void): void;
}

export interface MpegtsLibLike {
  createPlayer?(
    config: Record<string, unknown>,
    options?: Record<string, unknown>,
  ): MpegtsPlayerLike;
  Events?: Record<string, string>;
}

export interface HlsLevelLike {
  height?: number;
  bitrate?: number;
  bandwidth?: number;
  name?: string;
}

export interface HlsEngineLike {
  loadSource(url: string): void;
  attachMedia(media: MediaElementLike): void;
  startLoad?(): void;
  stopLoad?(): void;
  destroy(): void;
  currentLevel?: number;
  nextLevel?: number;
  levels?: readonly HlsLevelLike[];
  on?(event: string, listener: (...args: unknown[]) => void): void;
  off?(event: string, listener: (...args: unknown[]) => void): void;
}

export interface HlsLibLike {
  new (config?: Record<string, unknown>): HlsEngineLike;
  Events?: Record<string, string>;
}

export interface KernelAdapterOptions {
  /** Injected fake or real media element. */
  video?: MediaElementLike;
  /** Complete custom driver hook; takes precedence over library injection. */
  driver?: KernelDriver;
  // Shaka Player injection points
  shaka?: ShakaLibLike;
  shakaPlayer?: ShakaPlayerLike;
  shakaFactory?: (
    video: MediaElementLike | null,
    source: StreamSource,
    route: KernelSelection,
  ) => ShakaPlayerLike | Promise<ShakaPlayerLike>;
  // mpegts.js injection points
  mpegts?: MpegtsLibLike;
  mpegtsPlayer?: MpegtsPlayerLike;
  mpegtsFactory?: (
    video: MediaElementLike,
    source: StreamSource,
    route: KernelSelection,
  ) => MpegtsPlayerLike | Promise<MpegtsPlayerLike>;
  // hls.js injection points
  hls?: HlsLibLike;
  hlsEngine?: HlsEngineLike;
  hlsFactory?: (
    video: MediaElementLike,
    source: StreamSource,
    route: KernelSelection,
  ) => HlsEngineLike;
}

export function createKernelAdapter(
  kernel: PlayerKernel,
  options: KernelAdapterOptions = {},
): KernelAdapter {
  switch (kernel) {
    case 'shaka':
      return new ShakaAdapter(options);
    case 'mpegts':
      return new MpegtsAdapter(options);
    case 'hls':
      return new HlsAdapter(options);
    case 'native-hls':
      return new NativeHlsAdapter(options);
    default: {
      const unknownKernel: never = kernel;
      throw new PlayerSDKError(
        `Unsupported player kernel: ${String(unknownKernel)}`,
        {
          code: 'UNSUPPORTED_FORMAT',
          fatal: true,
          context: 'createKernelAdapter',
        },
      );
    }
  }
}

function getGlobal<T>(key: string): T | undefined {
  const scope = globalThis as unknown as Record<string, unknown>;
  return scope[key] as T | undefined;
}

function resolveDomVideo(): MediaElementLike | null {
  const doc = getGlobal<{ createElement?: (tag: string) => unknown }>('document');
  if (!doc || typeof doc.createElement !== 'function') {
    return null;
  }
  try {
    return doc.createElement('video') as MediaElementLike;
  } catch {
    return null;
  }
}

function ignoreAsync(value: unknown): void {
  if (
    value !== null &&
    value !== undefined &&
    typeof (value as PromiseLike<unknown>).then === 'function'
  ) {
    void Promise.resolve(value).catch(() => undefined);
  }
}

function adapterNotConfigured(kernel: PlayerKernel, message: string): PlayerSDKError {
  return new PlayerSDKError(message, {
    code: 'ADAPTER_NOT_CONFIGURED',
    fatal: true,
    context: kernel,
  });
}

/**
 * Shared event emitter / lifecycle implementation for all kernel adapters.
 * No DOM is touched unless a real/injected media element exposes its methods.
 */
export class BaseKernelAdapter implements KernelAdapter {
  readonly kernel: PlayerKernel;
  protected driver: KernelDriver | null = null;
  protected video: MediaElementLike | null;
  protected destroyed: boolean = false;
  private readyEmitted: boolean = false;
  private boundMedia: MediaElementLike | null = null;
  private mediaListeners: Array<{
    type: string;
    listener: (event: unknown) => void;
  }> = [];
  private readonly listeners = new Map<
    AdapterEventName,
    Set<(payload: never) => void>
  >();

  constructor(kernel: PlayerKernel, options: KernelAdapterOptions = {}) {
    this.kernel = kernel;
    this.video = options.video ?? resolveDomVideo();
  }

  protected installDriver(driver: KernelDriver | null): void {
    this.driver = driver;
    if (driver?.setEventSink) {
      driver.setEventSink(
        <K extends AdapterEventName>(
          event: K,
          payload: AdapterEventMap[K],
        ): void => {
          this.emit(event, payload);
        },
      );
    }
  }

  protected assertActive(): void {
    if (this.destroyed) {
      throw new PlayerSDKError(`Adapter "${this.kernel}" has been destroyed`, {
        code: 'DESTROYED',
        fatal: true,
        context: this.kernel,
      });
    }
  }

  private requireDriver(): KernelDriver {
    if (!this.driver) {
      throw adapterNotConfigured(
        this.kernel,
        `Adapter "${this.kernel}" has no driver configured`,
      );
    }
    return this.driver;
  }

  on<K extends AdapterEventName>(
    event: K,
    listener: AdapterEventListener<K>,
  ): () => void {
    if (this.destroyed) {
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

  off<K extends AdapterEventName>(
    event: K,
    listener: AdapterEventListener<K>,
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

  emit<K extends AdapterEventName>(event: K, payload: AdapterEventMap[K]): void {
    const set = this.listeners.get(event);
    if (!set) {
      return;
    }
    for (const listener of [...set]) {
      (listener as AdapterEventListener<K>)(payload);
    }
  }

  protected bindMediaElement(media: MediaElementLike): void {
    if (this.boundMedia === media) {
      return;
    }
    this.unbindMediaElement();
    if (typeof media.addEventListener !== 'function') {
      return;
    }
    this.boundMedia = media;

    const bind = (type: string, listener: (event: unknown) => void): void => {
      media.addEventListener?.(type, listener);
      this.mediaListeners.push({ type, listener });
    };

    bind('playing', () => this.emit('playing', undefined));
    bind('pause', () => this.emit('paused', undefined));
    bind('waiting', () => this.emit('waiting', undefined));
    bind('timeupdate', () => {
      this.emit('timeupdate', {
        currentTime: this.getCurrentTime(),
        duration: this.getDuration(),
      });
    });
    bind('ended', () => this.emit('ended', undefined));
    bind('error', () => {
      const mediaError = (media as { error?: { message?: string; code?: number } })
        .error;
      this.emit(
        'error',
        new PlayerSDKError(mediaError?.message ?? 'Media element playback error', {
          code: 'MEDIA_ERROR',
          fatal: true,
          context: this.kernel,
        }),
      );
    });
  }

  protected unbindMediaElement(): void {
    if (this.boundMedia) {
      for (const entry of this.mediaListeners) {
        this.boundMedia.removeEventListener?.(entry.type, entry.listener);
      }
    }
    this.mediaListeners = [];
    this.boundMedia = null;
  }

  async load(source: StreamSource, route: KernelSelection): Promise<void> {
    this.assertActive();
    const driver = this.requireDriver();
    if (this.video) {
      this.bindMediaElement(this.video);
    }
    this.readyEmitted = false;
    await driver.load(source, route);
    if (this.destroyed || this.readyEmitted) {
      return;
    }
    this.readyEmitted = true;
    this.emit('ready', { duration: this.getDuration() });
  }

  async play(): Promise<void> {
    this.assertActive();
    await this.requireDriver().play();
  }

  async pause(): Promise<void> {
    this.assertActive();
    await this.requireDriver().pause();
  }

  async switchQuality(
    quality: StreamQuality,
    source: StreamSource,
  ): Promise<void> {
    this.assertActive();
    const driver = this.requireDriver();
    if (!driver.switchQuality) {
      throw new PlayerSDKError(
        `Adapter "${this.kernel}" does not support quality switching`,
        {
          code: 'QUALITY_SWITCH_FAILED',
          fatal: false,
          context: this.kernel,
        },
      );
    }
    await driver.switchQuality(quality, source);
  }

  destroy(): void {
    if (this.destroyed) {
      return;
    }
    this.destroyed = true;
    this.unbindMediaElement();
    const driver = this.driver;
    this.driver = null;
    if (driver?.destroy) {
      try {
        ignoreAsync(driver.destroy());
      } catch {
        // Destroy must never break caller cleanup.
      }
    }
    this.listeners.clear();
  }

  getCurrentTime(): number {
    const value = this.driver?.getCurrentTime?.() ?? this.video?.currentTime ?? 0;
    return typeof value === 'number' && Number.isFinite(value) ? value : 0;
  }

  getDuration(): number {
    const value = this.driver?.getDuration?.() ?? this.video?.duration ?? 0;
    return typeof value === 'number' && Number.isFinite(value) ? value : 0;
  }
}

function createShakaDriver(
  video: MediaElementLike | null,
  options: KernelAdapterOptions,
): KernelDriver {
  let player: ShakaPlayerLike | null = options.shakaPlayer ?? null;
  let currentSource: StreamSource | null = null;
  let currentRoute: KernelSelection | null = null;

  async function ensurePlayer(): Promise<ShakaPlayerLike> {
    if (player) {
      return player;
    }
    if (options.shakaFactory) {
      if (!currentSource || !currentRoute) {
        throw new PlayerSDKError('Cannot create Shaka player before load()', {
          code: 'INVALID_STATE',
          fatal: false,
          context: 'shaka',
        });
      }
      player = await options.shakaFactory(video, currentSource, currentRoute);
    }
    if (player) {
      return player;
    }
    const lib = options.shaka ?? getGlobal<ShakaLibLike>('shaka');
    if (!lib?.Player) {
      throw adapterNotConfigured(
        'shaka',
        'ShakaAdapter requires an injected Shaka player, factory, library, or driver hook',
      );
    }
    player = new lib.Player(video ?? undefined);
    return player;
  }

  function configureDrm(
    target: ShakaPlayerLike,
    source: StreamSource,
    route: KernelSelection,
  ): void {
    if (typeof target.configure !== 'function' || !source.drm?.licenseServerUrl) {
      return;
    }
    const system = route.drmSystem !== 'none' ? route.drmSystem : source.drm.system;
    const key =
      system === 'widevine'
        ? 'com.widevine.alpha'
        : system === 'fairplay'
          ? 'com.apple.fps'
          : null;
    if (!key) {
      return;
    }
    const servers: Record<string, string> = {
      [key]: source.drm.licenseServerUrl,
    };
    const drmConfig: Record<string, unknown> = { servers };
    if (system === 'fairplay' && source.drm.serverCertificateUrl) {
      drmConfig.advanced = {
        [key]: { serverCertificateUri: source.drm.serverCertificateUrl },
      };
    }
    target.configure({ drm: drmConfig });
  }

  return {
    async load(source, route) {
      currentSource = source;
      currentRoute = route;
      const target = await ensurePlayer();
      configureDrm(target, source, route);
      await target.load(source.url);
    },
    async play() {
      const target = await ensurePlayer();
      if (typeof target.play === 'function') {
        await target.play();
        return;
      }
      if (!video) {
        throw adapterNotConfigured('shaka', 'ShakaAdapter requires a video element to play');
      }
      await video.play();
    },
    async pause() {
      const target = await ensurePlayer();
      if (typeof target.pause === 'function') {
        target.pause();
        return;
      }
      if (!video) {
        throw adapterNotConfigured('shaka', 'ShakaAdapter requires a video element to pause');
      }
      video.pause();
    },
    async switchQuality(quality) {
      const target = await ensurePlayer();
      if (
        typeof target.getVariantTracks === 'function' &&
        typeof target.selectVariantTrack === 'function'
      ) {
        const track = target.getVariantTracks().find((candidate) => {
          if (quality.height !== undefined && candidate.height === quality.height) {
            return true;
          }
          if (
            quality.bitrate !== undefined &&
            (candidate.bandwidth === quality.bitrate ||
              candidate.bitrate === quality.bitrate)
          ) {
            return true;
          }
          return false;
        });
        if (track) {
          target.selectVariantTrack(track, true);
          return;
        }
      }
      throw new PlayerSDKError(
        `Shaka could not select quality "${quality.id}"`,
        {
          code: 'QUALITY_SWITCH_FAILED',
          fatal: false,
          context: 'shaka',
        },
      );
    },
    destroy() {
      if (!player) {
        return;
      }
      const target = player;
      player = null;
      try {
        ignoreAsync(target.unload?.());
        ignoreAsync(target.destroy?.());
      } catch {
        // Ignore cleanup errors from third-party players.
      }
    },
  };
}

export class ShakaAdapter extends BaseKernelAdapter {
  constructor(options: KernelAdapterOptions = {}) {
    super('shaka', options);
    this.installDriver(options.driver ?? createShakaDriver(this.video, options));
  }
}

function createMpegtsDriver(
  video: MediaElementLike | null,
  options: KernelAdapterOptions,
  emit: AdapterEventSink,
): KernelDriver {
  let player: MpegtsPlayerLike | null = options.mpegtsPlayer ?? null;
  let currentSource: StreamSource | null = null;
  let currentRoute: KernelSelection | null = null;
  const lib = options.mpegts ?? getGlobal<MpegtsLibLike>('mpegts');

  function bindPlayerEvents(target: MpegtsPlayerLike): void {
    const errorEvent = lib?.Events?.ERROR ?? 'error';
    if (typeof target.on === 'function') {
      target.on(errorEvent, (_type: unknown, details: unknown) => {
        emit(
          'error',
          new PlayerSDKError(
            `mpegts playback error: ${String(details ?? 'unknown')}`,
            { code: 'MEDIA_ERROR', fatal: true, context: 'mpegts' },
          ),
        );
      });
    }
  }

  async function ensurePlayer(
    source: StreamSource,
    route: KernelSelection,
  ): Promise<MpegtsPlayerLike> {
    if (player) {
      return player;
    }
    if (options.mpegtsFactory) {
      if (!video) {
        throw adapterNotConfigured('mpegts', 'MpegtsAdapter requires a video element');
      }
      player = await options.mpegtsFactory(video, source, route);
      bindPlayerEvents(player);
      return player;
    }
    if (!lib?.createPlayer) {
      throw adapterNotConfigured(
        'mpegts',
        'MpegtsAdapter requires mpegts.js, an injected player/factory, or a driver hook',
      );
    }
    if (!video) {
      throw adapterNotConfigured('mpegts', 'MpegtsAdapter requires a video element');
    }
    player = lib.createPlayer(
      {
        type: 'flv',
        isLive: source.mode === 'live',
        url: source.url,
        hasAudio: true,
        hasVideo: true,
      },
      { enableWorker: false, enableStashBuffer: false },
    );
    bindPlayerEvents(player);
    return player;
  }

  function teardownPlayer(): void {
    if (!player) {
      return;
    }
    const target = player;
    player = null;
    try {
      target.unload?.();
      target.detachMediaElement?.();
      target.destroy?.();
    } catch {
      // Ignore cleanup errors from third-party players.
    }
  }

  return {
    async load(source, route) {
      currentSource = source;
      currentRoute = route;
      const target = await ensurePlayer(source, route);
      if (video && typeof target.attachMediaElement === 'function') {
        target.attachMediaElement(video);
      }
      await target.load?.();
    },
    async play() {
      const target = player;
      if (target && typeof target.play === 'function') {
        await target.play();
        return;
      }
      if (!video) {
        throw adapterNotConfigured('mpegts', 'MpegtsAdapter requires a video element to play');
      }
      await video.play();
    },
    async pause() {
      const target = player;
      if (target && typeof target.pause === 'function') {
        target.pause();
        return;
      }
      if (!video) {
        throw adapterNotConfigured('mpegts', 'MpegtsAdapter requires a video element to pause');
      }
      video.pause();
    },
    async switchQuality(quality) {
      if (!currentSource || !currentRoute) {
        throw new PlayerSDKError('Cannot switch quality before load()', {
          code: 'INVALID_STATE',
          fatal: false,
          context: 'mpegts',
        });
      }
      if (!quality.url) {
        throw new PlayerSDKError(
          `Quality "${quality.id}" has no URL for mpegts switching`,
          {
            code: 'QUALITY_SWITCH_FAILED',
            fatal: false,
            context: 'mpegts',
          },
        );
      }
      if (!options.mpegtsFactory && !lib?.createPlayer) {
        throw new PlayerSDKError(
          'Default mpegts quality switching requires mpegts.js or mpegtsFactory',
          {
            code: 'QUALITY_SWITCH_FAILED',
            fatal: false,
            context: 'mpegts',
          },
        );
      }
      teardownPlayer();
      const nextSource: StreamSource = { ...currentSource, url: quality.url };
      currentSource = nextSource;
      const target = await ensurePlayer(nextSource, currentRoute);
      if (video && typeof target.attachMediaElement === 'function') {
        target.attachMediaElement(video);
      }
      await target.load?.();
    },
    destroy() {
      teardownPlayer();
      currentSource = null;
      currentRoute = null;
    },
  };
}

export class MpegtsAdapter extends BaseKernelAdapter {
  constructor(options: KernelAdapterOptions = {}) {
    super('mpegts', options);
    this.installDriver(
      options.driver ??
        createMpegtsDriver(this.video, options, (event, payload) => {
          this.emit(event, payload);
        }),
    );
  }
}

function createHlsDriver(
  video: MediaElementLike | null,
  options: KernelAdapterOptions,
  emit: AdapterEventSink,
): KernelDriver {
  let engine: HlsEngineLike | null = options.hlsEngine ?? null;

  function bindEngineEvents(target: HlsEngineLike): void {
    const errorEvent = options.hls?.Events?.ERROR ?? 'hlsError';
    if (typeof target.on !== 'function') {
      return;
    }
    target.on(errorEvent, (_event: unknown, data: unknown) => {
      const info = data as
        | { fatal?: boolean; details?: string; type?: string }
        | undefined;
      if (info?.fatal === false) {
        return;
      }
      emit(
        'error',
        new PlayerSDKError(
          `hls.js playback error: ${info?.details ?? info?.type ?? 'unknown'}`,
          { code: 'MEDIA_ERROR', fatal: true, context: 'hls' },
        ),
      );
    });
  }

  function createEngine(
    source: StreamSource,
    route: KernelSelection,
  ): HlsEngineLike {
    if (!video) {
      throw adapterNotConfigured('hls', 'HlsAdapter requires a video element');
    }
    let created: HlsEngineLike;
    if (options.hlsFactory) {
      created = options.hlsFactory(video, source, route);
    } else {
      const ctor = options.hls ?? getGlobal<HlsLibLike>('Hls');
      if (!ctor) {
        throw adapterNotConfigured(
          'hls',
          'HlsAdapter requires hls.js, an injected engine/factory, or a driver hook',
        );
      }
      created = new ctor();
    }
    bindEngineEvents(created);
    return created;
  }

  function ensureEngine(
    source: StreamSource,
    route: KernelSelection,
  ): HlsEngineLike {
    if (!engine) {
      engine = createEngine(source, route);
    }
    return engine;
  }

  return {
    async load(source, route) {
      if (!video) {
        throw adapterNotConfigured('hls', 'HlsAdapter requires a video element');
      }
      const target = ensureEngine(source, route);
      target.attachMedia(video);
      target.loadSource(source.url);
      target.startLoad?.();
    },
    async play() {
      if (!video) {
        throw adapterNotConfigured('hls', 'HlsAdapter requires a video element to play');
      }
      await video.play();
    },
    async pause() {
      if (!video) {
        throw adapterNotConfigured('hls', 'HlsAdapter requires a video element to pause');
      }
      video.pause();
    },
    async switchQuality(quality) {
      if (!engine) {
        throw new PlayerSDKError('Cannot switch quality before load()', {
          code: 'INVALID_STATE',
          fatal: false,
          context: 'hls',
        });
      }
      if (quality.url) {
        engine.loadSource(quality.url);
        return;
      }
      if (Array.isArray(engine.levels)) {
        const index = engine.levels.findIndex((level) => {
          if (quality.height !== undefined && level.height === quality.height) {
            return true;
          }
          if (
            quality.bitrate !== undefined &&
            (level.bitrate === quality.bitrate ||
              level.bandwidth === quality.bitrate)
          ) {
            return true;
          }
          return false;
        });
        if (index >= 0) {
          engine.currentLevel = index;
          engine.nextLevel = index;
          return;
        }
      }
      throw new PlayerSDKError(
        `hls.js could not select quality "${quality.id}"`,
        {
          code: 'QUALITY_SWITCH_FAILED',
          fatal: false,
          context: 'hls',
        },
      );
    },
    destroy() {
      if (!engine) {
        return;
      }
      const target = engine;
      engine = null;
      try {
        target.destroy();
      } catch {
        // Ignore cleanup errors from third-party players.
      }
    },
  };
}

export class HlsAdapter extends BaseKernelAdapter {
  constructor(options: KernelAdapterOptions = {}) {
    super('hls', options);
    this.installDriver(
      options.driver ??
        createHlsDriver(this.video, options, (event, payload) => {
          this.emit(event, payload);
        }),
    );
  }
}

function createNativeHlsDriver(video: MediaElementLike | null): KernelDriver {
  const requireVideo = (): MediaElementLike => {
    if (!video) {
      throw adapterNotConfigured(
        'native-hls',
        'NativeHlsAdapter requires an injected video element',
      );
    }
    return video;
  };

  return {
    async load(source) {
      const element = requireVideo();
      element.src = source.url;
      element.load?.();
    },
    async play() {
      await requireVideo().play();
    },
    async pause() {
      requireVideo().pause();
    },
    async switchQuality(quality) {
      const element = requireVideo();
      if (!quality.url) {
        throw new PlayerSDKError(
          `Quality "${quality.id}" has no URL for native HLS switching`,
          {
            code: 'QUALITY_SWITCH_FAILED',
            fatal: false,
            context: 'native-hls',
          },
        );
      }
      element.src = quality.url;
      element.load?.();
    },
    destroy() {
      if (!video) {
        return;
      }
      try {
        if (typeof video.removeAttribute === 'function') {
          video.removeAttribute('src');
        } else {
          video.src = '';
        }
        video.load?.();
      } catch {
        // Ignore cleanup errors from media elements.
      }
    },
  };
}

export class NativeHlsAdapter extends BaseKernelAdapter {
  constructor(options: KernelAdapterOptions = {}) {
    super('native-hls', options);
    this.installDriver(options.driver ?? createNativeHlsDriver(this.video));
  }
}
