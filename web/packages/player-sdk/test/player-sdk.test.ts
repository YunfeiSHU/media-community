import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import {
  BROWSER_PLATFORMS,
  DEFAULT_AUTO_HIDE_DELAY_MS,
  HlsAdapter,
  MpegtsAdapter,
  NativeHlsAdapter,
  PLAYER_STATES,
  PlayerSDKError,
  PlayerUIController,
  ShakaAdapter,
  STREAM_FORMATS,
  STREAM_MODES,
  UnifiedMediaPlayer,
  Z_INDEX,
  Z_INDEX_LAYERS,
  canTransition,
  createKernelAdapter,
  detectBrowserPlatform,
  isPlayerSDKError,
  selectPlayerKernel,
} from '../src/index.ts';
import type {
  AdapterEventMap,
  AdapterEventName,
  AdapterEventSink,
  BrowserPlatform,
  HlsEngineLike,
  HlsLevelLike,
  KernelAdapter,
  KernelAdapterFactory,
  KernelDriver,
  KernelSelection,
  LoadedEvent,
  MediaElementLike,
  MpegtsLibLike,
  MpegtsPlayerLike,
  PlayerEventMap,
  PlayerKernel,
  PlayerState,
  PlayerUIControllerOptions,
  QualityChangeEvent,
  ShakaPlayerLike,
  StreamFormat,
  StreamQuality,
  StreamSource,
  TimerScheduler,
  UnifiedMediaPlayerOptions,
} from '../src/index.ts';

function first<T>(items: readonly T[]): T {
  const value = items[0];
  if (value === undefined) {
    throw new Error('Expected at least one item');
  }
  return value;
}

function last<T>(items: readonly T[]): T {
  const value = items[items.length - 1];
  if (value === undefined) {
    throw new Error('Expected at least one item');
  }
  return value;
}

interface ScheduledTimer {
  id: number;
  at: number;
  handler: () => void;
  cleared: boolean;
}

class FakeScheduler implements TimerScheduler {
  now: number = 0;
  private nextId: number = 1;
  private timers: ScheduledTimer[] = [];

  setTimeout(handler: () => void, delayMs: number): unknown {
    const timer: ScheduledTimer = {
      id: this.nextId++,
      at: this.now + delayMs,
      handler,
      cleared: false,
    };
    this.timers.push(timer);
    return timer.id;
  }

  clearTimeout(handle: unknown): void {
    const timer = this.timers.find((candidate) => candidate.id === handle);
    if (timer) {
      timer.cleared = true;
    }
  }

  advance(ms: number): void {
    this.now += ms;
    let executed = true;
    while (executed) {
      executed = false;
      this.timers.sort((a, b) => a.at - b.at || a.id - b.id);
      const index = this.timers.findIndex(
        (candidate) => !candidate.cleared && candidate.at <= this.now,
      );
      if (index >= 0) {
        const timer = this.timers[index];
        this.timers.splice(index, 1);
        timer?.handler();
        executed = true;
      }
    }
    this.timers = this.timers.filter(
      (candidate) => !candidate.cleared && candidate.at > this.now,
    );
  }

  get pendingCount(): number {
    return this.timers.filter((candidate) => !candidate.cleared).length;
  }
}

class FakeMediaElement implements MediaElementLike {
  src: string = '';
  currentTime: number = 0;
  duration: number = 120;
  paused: boolean = true;
  error?: { message?: string; code?: number };
  playCalls: number = 0;
  pauseCalls: number = 0;
  loadCalls: number = 0;
  removedAttributes: string[] = [];
  private readonly listeners = new Map<
    string,
    Set<(event: unknown) => void>
  >();

  play(): void {
    this.playCalls += 1;
    this.paused = false;
  }

  pause(): void {
    this.pauseCalls += 1;
    this.paused = true;
  }

  load(): void {
    this.loadCalls += 1;
  }

  addEventListener(type: string, listener: (event: unknown) => void): void {
    let set = this.listeners.get(type);
    if (!set) {
      set = new Set();
      this.listeners.set(type, set);
    }
    set.add(listener);
  }

  removeEventListener(type: string, listener: (event: unknown) => void): void {
    this.listeners.get(type)?.delete(listener);
  }

  removeAttribute(name: string): void {
    this.removedAttributes.push(name);
    if (name === 'src') {
      this.src = '';
    }
  }

  emit(type: string, event: unknown = {}): void {
    for (const listener of [...(this.listeners.get(type) ?? [])]) {
      listener(event);
    }
  }

  totalListenerCount(): number {
    let count = 0;
    for (const set of this.listeners.values()) {
      count += set.size;
    }
    return count;
  }
}

class FakeDriver implements KernelDriver {
  loads: Array<{ source: StreamSource; route: KernelSelection }> = [];
  playCalls: number = 0;
  pauseCalls: number = 0;
  destroyCalls: number = 0;
  currentTime: number = 0;
  duration: number = 100;
  qualitySwitches: StreamQuality[] = [];
  loadError: unknown = null;
  playError: unknown = null;
  pauseError: unknown = null;
  switchError: unknown = null;
  private sink: AdapterEventSink | null = null;

  async load(source: StreamSource, route: KernelSelection): Promise<void> {
    this.loads.push({ source, route });
    if (this.loadError !== null) {
      throw this.loadError;
    }
  }

  async play(): Promise<void> {
    this.playCalls += 1;
    if (this.playError !== null) {
      throw this.playError;
    }
  }

  async pause(): Promise<void> {
    this.pauseCalls += 1;
    if (this.pauseError !== null) {
      throw this.pauseError;
    }
  }

  async switchQuality(quality: StreamQuality): Promise<void> {
    this.qualitySwitches.push(quality);
    if (this.switchError !== null) {
      throw this.switchError;
    }
  }

  destroy(): void {
    this.destroyCalls += 1;
  }

  getCurrentTime(): number {
    return this.currentTime;
  }

  getDuration(): number {
    return this.duration;
  }

  setEventSink(sink: AdapterEventSink): void {
    this.sink = sink;
  }

  emit<K extends AdapterEventName>(
    event: K,
    payload: AdapterEventMap[K],
  ): void {
    this.sink?.(event, payload);
  }
}

class FakeMpegtsPlayerImpl implements MpegtsPlayerLike {
  attachedMedia: MediaElementLike | null = null;
  loadCalls: number = 0;
  playCalls: number = 0;
  pauseCalls: number = 0;
  unloadCalls: number = 0;
  destroyCalls: number = 0;
  detached: boolean = false;
  private readonly listeners = new Map<
    string,
    Set<(...args: unknown[]) => void>
  >();

  attachMediaElement(media: MediaElementLike): void {
    this.attachedMedia = media;
  }

  detachMediaElement(): void {
    this.detached = true;
    this.attachedMedia = null;
  }

  load(): void {
    this.loadCalls += 1;
  }

  play(): void {
    this.playCalls += 1;
  }

  pause(): void {
    this.pauseCalls += 1;
  }

  unload(): void {
    this.unloadCalls += 1;
  }

  destroy(): void {
    this.destroyCalls += 1;
  }

  on(event: string, listener: (...args: unknown[]) => void): void {
    let set = this.listeners.get(event);
    if (!set) {
      set = new Set();
      this.listeners.set(event, set);
    }
    set.add(listener);
  }

  emit(event: string, ...args: unknown[]): void {
    for (const listener of [...(this.listeners.get(event) ?? [])]) {
      listener(...args);
    }
  }
}

class FakeHlsEngineImpl implements HlsEngineLike {
  sourceUrl: string = '';
  media: MediaElementLike | null = null;
  startLoadCalls: number = 0;
  destroyCalls: number = 0;
  currentLevel?: number;
  nextLevel?: number;
  levels: readonly HlsLevelLike[] = [
    { height: 720, bitrate: 1000 },
    { height: 1080, bitrate: 2000 },
  ];
  private readonly listeners = new Map<
    string,
    Set<(...args: unknown[]) => void>
  >();

  loadSource(url: string): void {
    this.sourceUrl = url;
  }

  attachMedia(media: MediaElementLike): void {
    this.media = media;
  }

  startLoad(): void {
    this.startLoadCalls += 1;
  }

  destroy(): void {
    this.destroyCalls += 1;
  }

  on(event: string, listener: (...args: unknown[]) => void): void {
    let set = this.listeners.get(event);
    if (!set) {
      set = new Set();
      this.listeners.set(event, set);
    }
    set.add(listener);
  }

  emit(event: string, ...args: unknown[]): void {
    for (const listener of [...(this.listeners.get(event) ?? [])]) {
      listener(...args);
    }
  }
}

class FakeShakaPlayerImpl implements ShakaPlayerLike {
  configs: Record<string, unknown>[] = [];
  loadedUrl: string = '';
  selectedTrack: unknown = null;
  unloadCalls: number = 0;
  destroyCalls: number = 0;
  playCalls: number = 0;
  pauseCalls: number = 0;
  tracks: Array<Record<string, unknown>> = [
    { height: 720, bandwidth: 1000 },
    { height: 1080, bandwidth: 2000 },
  ];

  configure(config: Record<string, unknown>): void {
    this.configs.push(config);
  }

  async load(url: string): Promise<void> {
    this.loadedUrl = url;
  }

  getVariantTracks(): Array<Record<string, unknown>> {
    return this.tracks;
  }

  selectVariantTrack(track: unknown): void {
    this.selectedTrack = track;
  }

  async play(): Promise<void> {
    this.playCalls += 1;
  }

  pause(): void {
    this.pauseCalls += 1;
  }

  async unload(): Promise<void> {
    this.unloadCalls += 1;
  }

  async destroy(): Promise<void> {
    this.destroyCalls += 1;
  }
}

function makeSource(overrides: Partial<StreamSource> = {}): StreamSource {
  return {
    url: 'https://cdn.example.com/stream.mpd',
    mode: 'vod',
    format: 'dash',
    ...overrides,
  };
}

function createAdapterFactory(): {
  factory: KernelAdapterFactory;
  drivers: FakeDriver[];
  adapters: KernelAdapter[];
  kernels: PlayerKernel[];
} {
  const drivers: FakeDriver[] = [];
  const adapters: KernelAdapter[] = [];
  const kernels: PlayerKernel[] = [];
  const factory: KernelAdapterFactory = (kernel) => {
    const driver = new FakeDriver();
    drivers.push(driver);
    kernels.push(kernel);
    const adapter = createKernelAdapter(kernel, { driver });
    adapters.push(adapter);
    return adapter;
  };
  return { factory, drivers, adapters, kernels };
}

function createPlayer(options: UnifiedMediaPlayerOptions = {}): {
  player: UnifiedMediaPlayer;
  scheduler: FakeScheduler;
} {
  const scheduler = new FakeScheduler();
  const uiOptions: PlayerUIControllerOptions = {
    scheduler,
    ...(options.uiOptions ?? {}),
  };
  const player = new UnifiedMediaPlayer({
    platform: 'pc-chromium',
    ...options,
    uiOptions,
  });
  return { player, scheduler };
}

function requireUI(player: UnifiedMediaPlayer): PlayerUIController {
  const ui = player.ui;
  if (!ui) {
    throw new Error('Expected player UI controller');
  }
  return ui;
}

describe('types, Z_INDEX and state machine', () => {
  it('exposes the six stacking layers from docs/07 (z-10 ~ z-60)', () => {
    assert.deepEqual(Z_INDEX, {
      VIDEO: 10,
      WATERMARK: 20,
      DANMAKU: 30,
      EFFECTS: 40,
      CONTROLS: 50,
      POPOVER: 60,
    });
    assert.equal(Z_INDEX_LAYERS.length, 6);
    assert.deepEqual(
      Z_INDEX_LAYERS.map((layer) => [layer.cssClass, layer.zIndex]),
      [
        ['z-10', 10],
        ['z-20', 20],
        ['z-30', 30],
        ['z-40', 40],
        ['z-50', 50],
        ['z-60', 60],
      ],
    );
  });

  it('defines the required states and enforces terminal/error transitions', () => {
    assert.deepEqual([...PLAYER_STATES], [
      'idle',
      'loading',
      'playing',
      'paused',
      'buffering',
      'switching',
      'error',
      'destroyed',
    ]);
    assert.equal(canTransition('idle', 'loading'), true);
    assert.equal(canTransition('idle', 'playing'), false);
    assert.equal(canTransition('loading', 'playing'), true);
    assert.equal(canTransition('playing', 'switching'), true);
    assert.equal(canTransition('switching', 'playing'), true);
    assert.equal(canTransition('error', 'loading'), true);
    assert.equal(canTransition('error', 'playing'), false);
    assert.equal(canTransition('destroyed', 'loading'), false);
  });

  it('creates typed PlayerSDKError instances', () => {
    const cause = new Error('network');
    const error = new PlayerSDKError('load failed', {
      code: 'LOAD_FAILED',
      fatal: true,
      cause,
      context: 'test',
    });
    assert.ok(error instanceof Error);
    assert.ok(isPlayerSDKError(error));
    assert.equal(error.name, 'PlayerSDKError');
    assert.equal(error.code, 'LOAD_FAILED');
    assert.equal(error.fatal, true);
    assert.equal(error.context, 'test');
    assert.equal(error.cause, cause);
  });
});

describe('detectBrowserPlatform', () => {
  const cases: Array<{
    name: string;
    ua: string;
    touch: number;
    expected: BrowserPlatform;
  }> = [
    {
      name: 'Windows Chrome',
      ua: 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36',
      touch: 0,
      expected: 'pc-chromium',
    },
    {
      name: 'Windows Edge',
      ua: 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36 Edg/126.0.0.0',
      touch: 0,
      expected: 'pc-chromium',
    },
    {
      name: 'Windows Firefox',
      ua: 'Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:128.0) Gecko/20100101 Firefox/128.0',
      touch: 0,
      expected: 'pc-firefox',
    },
    {
      name: 'Linux Chrome',
      ua: 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36',
      touch: 0,
      expected: 'pc-chromium',
    },
    {
      name: 'macOS Safari',
      ua: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Safari/605.1.15',
      touch: 0,
      expected: 'safari-macos',
    },
    {
      name: 'macOS Chrome',
      ua: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36',
      touch: 0,
      expected: 'pc-chromium',
    },
    {
      name: 'macOS Firefox',
      ua: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:128.0) Gecko/20100101 Firefox/128.0',
      touch: 0,
      expected: 'pc-firefox',
    },
    {
      name: 'iPhone Safari',
      ua: 'Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Mobile/15E148 Safari/604.1',
      touch: 5,
      expected: 'safari-ios',
    },
    {
      name: 'iPad legacy UA',
      ua: 'Mozilla/5.0 (iPad; CPU OS 12_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/12.1 Mobile/15E148 Safari/604.1',
      touch: 5,
      expected: 'safari-ios',
    },
    {
      name: 'iPadOS desktop UA + touch',
      ua: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Safari/605.1.15',
      touch: 5,
      expected: 'safari-ios',
    },
    {
      name: 'iOS Chrome (CriOS, WebKit/FairPlay)',
      ua: 'Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/126.0.0.0 Mobile/15E148 Safari/604.1',
      touch: 5,
      expected: 'safari-ios',
    },
    {
      name: 'Android Chrome',
      ua: 'Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Mobile Safari/537.36',
      touch: 5,
      expected: 'android-webview',
    },
    {
      name: 'Android WebView',
      ua: 'Mozilla/5.0 (Linux; Android 13; Pixel 7 Build/TQ3A; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/126.0.0.0 Mobile Safari/537.36',
      touch: 5,
      expected: 'android-webview',
    },
    {
      name: 'Empty UA fallback',
      ua: '',
      touch: 0,
      expected: 'pc-chromium',
    },
  ];

  for (const entry of cases) {
    it(`detects ${entry.name}`, () => {
      assert.equal(
        detectBrowserPlatform(entry.ua, entry.touch),
        entry.expected,
      );
    });
  }
});

describe('selectPlayerKernel routing matrix', () => {
  it('routes VOD to Shaka on PC/Android and HLS + FairPlay on Safari', () => {
    for (const platform of [
      'pc-chromium',
      'pc-firefox',
      'android-webview',
    ] as const) {
      assert.deepEqual(selectPlayerKernel(platform, 'vod', ['dash', 'hls']), {
        kernel: 'shaka',
        format: 'dash',
        drmSystem: 'widevine',
      });
      assert.deepEqual(selectPlayerKernel(platform, 'vod', ['hls']), {
        kernel: 'shaka',
        format: 'hls',
        drmSystem: 'widevine',
      });
    }

    for (const platform of ['safari-ios', 'safari-macos'] as const) {
      assert.deepEqual(selectPlayerKernel(platform, 'vod', ['dash', 'hls']), {
        kernel: 'shaka',
        format: 'hls',
        drmSystem: 'fairplay',
      });
      assert.deepEqual(selectPlayerKernel(platform, 'vod', ['hls']), {
        kernel: 'shaka',
        format: 'hls',
        drmSystem: 'fairplay',
      });
    }
  });

  it('routes PC live preferring mpegts/FLV, with hls.js/Shaka fallbacks', () => {
    for (const platform of ['pc-chromium', 'pc-firefox'] as const) {
      assert.deepEqual(selectPlayerKernel(platform, 'live', ['hls', 'flv']), {
        kernel: 'mpegts',
        format: 'flv',
        drmSystem: 'none',
      });
      assert.deepEqual(selectPlayerKernel(platform, 'live', ['hls']), {
        kernel: 'hls',
        format: 'hls',
        drmSystem: 'none',
      });
      assert.deepEqual(selectPlayerKernel(platform, 'live', ['dash']), {
        kernel: 'shaka',
        format: 'dash',
        drmSystem: 'none',
      });
    }
  });

  it('routes Android live preferring LL-HLS and Safari live to native HLS', () => {
    assert.deepEqual(
      selectPlayerKernel('android-webview', 'live', ['flv', 'hls']),
      { kernel: 'hls', format: 'hls', drmSystem: 'none' },
    );
    assert.deepEqual(
      selectPlayerKernel('android-webview', 'live', ['flv']),
      { kernel: 'mpegts', format: 'flv', drmSystem: 'none' },
    );
    for (const platform of ['safari-ios', 'safari-macos'] as const) {
      assert.deepEqual(
        selectPlayerKernel(platform, 'live', ['flv', 'hls']),
        { kernel: 'native-hls', format: 'hls', drmSystem: 'none' },
      );
    }
  });

  it('rejects incompatible Safari and VOD/Live format combinations', () => {
    for (const platform of ['safari-ios', 'safari-macos'] as const) {
      for (const mode of ['vod', 'live'] as const) {
        assert.throws(
          () => selectPlayerKernel(platform, mode, ['flv']),
          (error: unknown) =>
            error instanceof PlayerSDKError &&
            error.code === 'UNSUPPORTED_FORMAT',
        );
      }
    }
    assert.throws(
      () => selectPlayerKernel('safari-ios', 'vod', ['dash']),
      (error: unknown) =>
        error instanceof PlayerSDKError &&
        error.code === 'UNSUPPORTED_FORMAT',
    );
    assert.throws(
      () => selectPlayerKernel('pc-chromium', 'vod', ['flv']),
      (error: unknown) =>
        error instanceof PlayerSDKError &&
        error.code === 'UNSUPPORTED_FORMAT',
    );
    assert.throws(
      () => selectPlayerKernel('pc-chromium', 'live', []),
      (error: unknown) =>
        error instanceof PlayerSDKError &&
        error.code === 'UNSUPPORTED_FORMAT',
    );
  });

  it('covers the full platform x mode x format-subset permutation', () => {
    const subsets: StreamFormat[][] = [];
    for (let mask = 0; mask < 1 << STREAM_FORMATS.length; mask += 1) {
      const subset: StreamFormat[] = [];
      for (let bit = 0; bit < STREAM_FORMATS.length; bit += 1) {
        if ((mask & (1 << bit)) !== 0) {
          const format = STREAM_FORMATS[bit];
          if (format) {
            subset.push(format);
          }
        }
      }
      subsets.push(subset);
    }
    assert.equal(subsets.length, 8);

    let validRoutes = 0;
    for (const platform of BROWSER_PLATFORMS) {
      for (const mode of STREAM_MODES) {
        for (const subset of subsets) {
          const safari =
            platform === 'safari-ios' || platform === 'safari-macos';
          let selection: KernelSelection | null = null;
          try {
            selection = selectPlayerKernel(platform, mode, subset);
          } catch (error) {
            assert.ok(error instanceof PlayerSDKError);
            assert.equal(error.code, 'UNSUPPORTED_FORMAT');
            continue;
          }
          validRoutes += 1;
          assert.ok(subset.includes(selection.format));
          assert.ok(
            ['shaka', 'mpegts', 'hls', 'native-hls'].includes(
              selection.kernel,
            ),
          );

          if (selection.format === 'flv') {
            assert.equal(selection.kernel, 'mpegts');
          } else if (selection.format === 'dash') {
            assert.equal(selection.kernel, 'shaka');
          } else {
            assert.ok(
              ['shaka', 'hls', 'native-hls'].includes(selection.kernel),
            );
          }

          if (safari) {
            assert.notEqual(selection.kernel, 'mpegts');
            assert.notEqual(selection.format, 'flv');
            assert.equal(selection.format, 'hls');
          }
          if (mode === 'vod') {
            assert.equal(
              selection.drmSystem,
              safari ? 'fairplay' : 'widevine',
            );
          } else {
            assert.equal(selection.drmSystem, 'none');
            if (safari) {
              assert.equal(selection.kernel, 'native-hls');
            }
            if (
              (platform === 'pc-chromium' || platform === 'pc-firefox') &&
              subset.includes('flv')
            ) {
              assert.equal(selection.kernel, 'mpegts');
              assert.equal(selection.format, 'flv');
            }
          }
        }
      }
    }
    assert.ok(validRoutes > 0);
  });
});

describe('kernel adapters', () => {
  it('creates all four adapters through the factory', () => {
    const expectedClasses = {
      shaka: ShakaAdapter,
      mpegts: MpegtsAdapter,
      hls: HlsAdapter,
      'native-hls': NativeHlsAdapter,
    } as const;
    for (const kernel of Object.keys(expectedClasses) as PlayerKernel[]) {
      const adapter = createKernelAdapter(kernel, {
        driver: new FakeDriver(),
      });
      assert.ok(adapter instanceof expectedClasses[kernel]);
      assert.equal(adapter.kernel, kernel);
      adapter.destroy();
    }
  });

  it('delegates driver hooks and lifecycle for a custom adapter', async () => {
    const driver = new FakeDriver();
    const adapter = new ShakaAdapter({ driver });
    const source = makeSource();
    const route = selectPlayerKernel('pc-chromium', 'vod', ['dash']);
    const events: string[] = [];
    adapter.on('ready', () => events.push('ready'));
    adapter.on('playing', () => events.push('playing'));
    adapter.on('timeupdate', () => events.push('timeupdate'));

    await adapter.load(source, route);
    assert.equal(driver.loads.length, 1);
    assert.deepEqual(first(driver.loads).source, source);
    assert.deepEqual(first(driver.loads).route, route);
    assert.deepEqual(events, ['ready']);

    driver.emit('playing', undefined);
    driver.currentTime = 8;
    driver.emit('timeupdate', { currentTime: 8, duration: 100 });
    assert.deepEqual(events, ['ready', 'playing', 'timeupdate']);

    await adapter.play();
    await adapter.pause();
    assert.equal(driver.playCalls, 1);
    assert.equal(driver.pauseCalls, 1);

    const quality: StreamQuality = {
      id: '1080p',
      label: '1080P',
      height: 1080,
    };
    await adapter.switchQuality(quality, source);
    assert.deepEqual(driver.qualitySwitches, [quality]);
    assert.equal(adapter.getCurrentTime(), 8);
    assert.equal(adapter.getDuration(), 100);

    let timeUpdates = 0;
    const off = adapter.on('timeupdate', () => {
      timeUpdates += 1;
    });
    driver.emit('timeupdate', { currentTime: 9, duration: 100 });
    off();
    driver.emit('timeupdate', { currentTime: 10, duration: 100 });
    assert.equal(timeUpdates, 1);

    adapter.destroy();
    assert.equal(driver.destroyCalls, 1);
    adapter.destroy();
    assert.equal(driver.destroyCalls, 1);
    await assert.rejects(
      () => adapter.load(source, route),
      (error: unknown) =>
        error instanceof PlayerSDKError && error.code === 'DESTROYED',
    );
  });

  it('reports unsupported quality switching when a driver lacks the hook', async () => {
    const driver: KernelDriver = {
      load() {},
      play() {},
      pause() {},
    };
    const adapter = new NativeHlsAdapter({ driver });
    const source = makeSource({ mode: 'live', format: 'hls' });
    const quality: StreamQuality = {
      id: '720p',
      label: '720P',
      url: 'https://cdn.example.com/720p.m3u8',
    };
    await assert.rejects(
      () => adapter.switchQuality(quality, source),
      (error: unknown) =>
        error instanceof PlayerSDKError &&
        error.code === 'QUALITY_SWITCH_FAILED' &&
        error.fatal === false,
    );
    adapter.destroy();
  });

  it('NativeHlsAdapter drives an injected media element without DOM', async () => {
    const video = new FakeMediaElement();
    const adapter = new NativeHlsAdapter({ video });
    const source = makeSource({
      url: 'https://cdn.example.com/vod.m3u8',
      format: 'hls',
    });
    const route = selectPlayerKernel('safari-ios', 'vod', ['hls']);
    const events: string[] = [];
    let readyDuration = -1;
    adapter.on('ready', (payload) => {
      readyDuration = payload.duration;
    });
    adapter.on('playing', () => events.push('playing'));
    adapter.on('paused', () => events.push('paused'));
    adapter.on('timeupdate', () => events.push('timeupdate'));
    adapter.on('ended', () => events.push('ended'));
    adapter.on('error', () => events.push('error'));

    await adapter.load(source, route);
    assert.equal(video.src, source.url);
    assert.equal(video.loadCalls, 1);
    assert.equal(readyDuration, video.duration);

    video.emit('playing');
    video.emit('pause');
    video.emit('timeupdate');
    video.emit('ended');
    video.error = { message: 'decode failure', code: 3 };
    video.emit('error');
    assert.deepEqual(events, [
      'playing',
      'paused',
      'timeupdate',
      'ended',
      'error',
    ]);

    await adapter.play();
    await adapter.pause();
    assert.equal(video.playCalls, 1);
    assert.equal(video.pauseCalls, 1);

    const nextQuality: StreamQuality = {
      id: '1080p',
      label: '1080P',
      url: 'https://cdn.example.com/vod-1080p.m3u8',
    };
    await adapter.switchQuality(nextQuality, source);
    assert.equal(video.src, nextQuality.url);
    await assert.rejects(
      () =>
        adapter.switchQuality({ id: 'no-url', label: 'No URL' }, source),
      (error: unknown) =>
        error instanceof PlayerSDKError &&
        error.code === 'QUALITY_SWITCH_FAILED',
    );

    adapter.destroy();
    assert.equal(video.totalListenerCount(), 0);
    assert.ok(video.removedAttributes.includes('src'));
    assert.equal(video.src, '');
    await assert.rejects(
      () => adapter.load(source, route),
      (error: unknown) =>
        error instanceof PlayerSDKError && error.code === 'DESTROYED',
    );
  });

  it('MpegtsAdapter creates mpegts.js player with FLV live config', async () => {
    const video = new FakeMediaElement();
    const players: FakeMpegtsPlayerImpl[] = [];
    const configs: Array<Record<string, unknown>> = [];
    const mpegtsLib: MpegtsLibLike = {
      createPlayer(config) {
        configs.push(config);
        const player = new FakeMpegtsPlayerImpl();
        players.push(player);
        return player;
      },
      Events: { ERROR: 'mpegtsError' },
    };
    const adapter = new MpegtsAdapter({ video, mpegts: mpegtsLib });
    const source = makeSource({
      url: 'https://cdn.example.com/live.flv',
      mode: 'live',
      format: 'flv',
    });
    const route = selectPlayerKernel('pc-chromium', 'live', ['flv', 'hls']);
    const errors: PlayerSDKError[] = [];
    adapter.on('error', (error) => errors.push(error));

    await adapter.load(source, route);
    const player = first(players);
    assert.equal(first(configs).type, 'flv');
    assert.equal(first(configs).url, source.url);
    assert.equal(first(configs).isLive, true);
    assert.equal(player.attachedMedia, video);
    assert.equal(player.loadCalls, 1);

    player.emit('mpegtsError', 'NetworkError', 'network status=403');
    assert.equal(errors.length, 1);
    assert.equal(first(errors).code, 'MEDIA_ERROR');

    await adapter.play();
    await adapter.pause();
    assert.equal(player.playCalls, 1);
    assert.equal(player.pauseCalls, 1);

    adapter.destroy();
    assert.equal(player.destroyCalls, 1);
    assert.equal(player.detached, true);
  });

  it('HlsAdapter attaches media, switches levels and handles fatal errors', async () => {
    const video = new FakeMediaElement();
    const engines: FakeHlsEngineImpl[] = [];
    const adapter = new HlsAdapter({
      video,
      hlsFactory: () => {
        const engine = new FakeHlsEngineImpl();
        engines.push(engine);
        return engine;
      },
    });
    const source = makeSource({
      url: 'https://cdn.example.com/live.m3u8',
      mode: 'live',
      format: 'hls',
    });
    const route = selectPlayerKernel('pc-chromium', 'live', ['hls']);
    const errors: PlayerSDKError[] = [];
    adapter.on('error', (error) => errors.push(error));

    await adapter.load(source, route);
    const engine = first(engines);
    assert.equal(engine.sourceUrl, source.url);
    assert.equal(engine.media, video);
    assert.equal(engine.startLoadCalls, 1);

    engine.emit('hlsError', {}, { fatal: false, details: 'bufferStalledError' });
    assert.equal(errors.length, 0);
    engine.emit('hlsError', {}, { fatal: true, details: 'manifestLoadError' });
    assert.equal(errors.length, 1);
    assert.equal(first(errors).code, 'MEDIA_ERROR');

    await adapter.play();
    await adapter.pause();
    assert.equal(video.playCalls, 1);
    assert.equal(video.pauseCalls, 1);

    await adapter.switchQuality(
      { id: '1080p', label: '1080P', height: 1080 },
      source,
    );
    assert.equal(engine.currentLevel, 1);
    assert.equal(engine.nextLevel, 1);
    await adapter.switchQuality(
      {
        id: 'alt',
        label: 'ALT',
        url: 'https://cdn.example.com/alt.m3u8',
      },
      source,
    );
    assert.equal(engine.sourceUrl, 'https://cdn.example.com/alt.m3u8');

    adapter.destroy();
    assert.equal(engine.destroyCalls, 1);
  });

  it('ShakaAdapter configures Widevine/FairPlay DRM and selects variants', async () => {
    const engine = new FakeShakaPlayerImpl();
    const adapter = new ShakaAdapter({ shakaPlayer: engine });
    const source = makeSource({
      drm: {
        system: 'widevine',
        licenseServerUrl: 'https://license.example.com/widevine',
        playToken: 'short-lived-token',
      },
    });
    const route = selectPlayerKernel('pc-chromium', 'vod', ['dash']);

    await adapter.load(source, route);
    assert.equal(engine.loadedUrl, source.url);
    assert.deepEqual(first(engine.configs), {
      drm: {
        servers: {
          'com.widevine.alpha': 'https://license.example.com/widevine',
        },
      },
    });

    await adapter.play();
    await adapter.pause();
    assert.equal(engine.playCalls, 1);
    assert.equal(engine.pauseCalls, 1);

    await adapter.switchQuality(
      { id: '1080p', label: '1080P', height: 1080 },
      source,
    );
    assert.equal(engine.selectedTrack, engine.tracks[1]);

    adapter.destroy();
    assert.equal(engine.unloadCalls, 1);
    assert.equal(engine.destroyCalls, 1);

    const fairplayEngine = new FakeShakaPlayerImpl();
    const fairplayAdapter = new ShakaAdapter({
      shakaPlayer: fairplayEngine,
    });
    const fairplaySource = makeSource({
      url: 'https://cdn.example.com/vod.m3u8',
      format: 'hls',
      drm: {
        system: 'fairplay',
        licenseServerUrl: 'https://license.example.com/fps',
        serverCertificateUrl: 'https://license.example.com/fps/cert',
      },
    });
    const fairplayRoute = selectPlayerKernel('safari-ios', 'vod', ['hls']);
    await fairplayAdapter.load(fairplaySource, fairplayRoute);
    assert.deepEqual(first(fairplayEngine.configs), {
      drm: {
        servers: {
          'com.apple.fps': 'https://license.example.com/fps',
        },
        advanced: {
          'com.apple.fps': {
            serverCertificateUri: 'https://license.example.com/fps/cert',
          },
        },
      },
    });
    fairplayAdapter.destroy();
  });

  it('rejects ShakaAdapter load when no driver/library is available', async () => {
    const adapter = new ShakaAdapter();
    const source = makeSource();
    const route = selectPlayerKernel('pc-chromium', 'vod', ['dash']);
    await assert.rejects(
      () => adapter.load(source, route),
      (error: unknown) =>
        error instanceof PlayerSDKError &&
        error.code === 'ADAPTER_NOT_CONFIGURED',
    );
    adapter.destroy();
  });
});

describe('PlayerUIController', () => {
  it('auto-hides controls after 3s of inactivity by default', () => {
    const scheduler = new FakeScheduler();
    const ui = new PlayerUIController({ scheduler });
    const visibilityEvents: boolean[] = [];
    ui.on('visibilitychange', (payload) =>
      visibilityEvents.push(payload.visible),
    );
    assert.equal(ui.autoHideDelayMs, DEFAULT_AUTO_HIDE_DELAY_MS);
    assert.equal(ui.autoHideDelayMs, 3000);
    assert.equal(ui.controlsVisible, true);
    assert.equal(scheduler.pendingCount, 1);

    scheduler.advance(2999);
    assert.equal(ui.controlsVisible, true);
    scheduler.advance(1);
    assert.equal(ui.controlsVisible, false);
    assert.deepEqual(visibilityEvents, [false]);
    assert.equal(scheduler.pendingCount, 0);
  });

  it('resets the hide timer on activity and shows hidden controls again', () => {
    const scheduler = new FakeScheduler();
    const ui = new PlayerUIController({ scheduler });
    scheduler.advance(3000);
    assert.equal(ui.controlsVisible, false);

    ui.notifyActivity();
    assert.equal(ui.controlsVisible, true);
    scheduler.advance(2000);
    ui.handleUserActivity();
    scheduler.advance(2000);
    assert.equal(ui.controlsVisible, true);
    scheduler.advance(999);
    assert.equal(ui.controlsVisible, true);
    scheduler.advance(1);
    assert.equal(ui.controlsVisible, false);

    ui.showControls();
    ui.toggleControls();
    assert.equal(ui.controlsVisible, false);
    ui.toggleControls();
    assert.equal(ui.controlsVisible, true);
    ui.hideControls();
    assert.equal(ui.controlsVisible, false);
    assert.equal(scheduler.pendingCount, 0);
  });

  it('tracks quality/route loading and suppresses auto-hide while loading', async () => {
    const scheduler = new FakeScheduler();
    const ui = new PlayerUIController({ scheduler });
    const loadingEvents: boolean[] = [];
    ui.on('loadingchange', (payload) =>
      loadingEvents.push(payload.loading),
    );

    ui.setQualityLoading(true);
    assert.equal(ui.qualityLoading, true);
    assert.equal(ui.loading, true);
    assert.equal(ui.controlsVisible, true);
    assert.equal(scheduler.pendingCount, 0);
    scheduler.advance(5000);
    assert.equal(ui.controlsVisible, true);

    ui.setRouteLoading(true);
    assert.equal(ui.routeLoading, true);
    ui.setQualityLoading(false);
    assert.equal(ui.qualityLoading, false);
    assert.equal(ui.routeLoading, true);
    assert.equal(scheduler.pendingCount, 0);
    scheduler.advance(5000);
    assert.equal(ui.controlsVisible, true);

    ui.setRouteLoading(false);
    assert.equal(ui.loading, false);
    assert.equal(scheduler.pendingCount, 1);
    scheduler.advance(3000);
    assert.equal(ui.controlsVisible, false);
    assert.deepEqual(loadingEvents, [true, true, true, false]);

    let loadingDuringTask = false;
    const result = await ui.runWithLoading('quality', async () => {
      loadingDuringTask = ui.qualityLoading;
      return 42;
    });
    assert.equal(result, 42);
    assert.equal(loadingDuringTask, true);
    assert.equal(ui.qualityLoading, false);
    assert.equal(ui.controlsVisible, true);
  });

  it('supports prefers-reduced-motion detection and markers', () => {
    const scheduler = new FakeScheduler();
    const ui = new PlayerUIController({
      scheduler,
      matchMedia: (query) => ({
        matches: query === '(prefers-reduced-motion: reduce)',
      }),
    });
    assert.equal(ui.reducedMotion, true);
    assert.equal(ui.prefersReducedMotion, true);
    assert.equal(ui.getDataAttributes()['data-reduced-motion'], 'true');

    const reducedEvents: boolean[] = [];
    ui.on('reducedmotionchange', (payload) =>
      reducedEvents.push(payload.reducedMotion),
    );
    ui.setReducedMotion(false);
    assert.equal(ui.reducedMotion, false);
    assert.equal(ui.getDataAttributes()['data-reduced-motion'], 'false');
    assert.deepEqual(reducedEvents, [false]);
    ui.setReducedMotion(false);
    assert.deepEqual(reducedEvents, [false]);

    const explicit = new PlayerUIController({
      scheduler: new FakeScheduler(),
      reducedMotion: true,
    });
    assert.equal(explicit.reducedMotion, true);

    const fallback = new PlayerUIController({
      scheduler: new FakeScheduler(),
    });
    assert.equal(fallback.reducedMotion, false);
  });

  it('clears timers and becomes inert on destroy', () => {
    const scheduler = new FakeScheduler();
    let visibilityChanges = 0;
    const ui = new PlayerUIController({
      scheduler,
      onVisibilityChange: () => {
        visibilityChanges += 1;
      },
    });
    assert.equal(scheduler.pendingCount, 1);
    ui.destroy();
    assert.equal(ui.isDestroyed, true);
    assert.equal(ui.getState().destroyed, true);
    assert.equal(scheduler.pendingCount, 0);

    const stateAfterDestroy = ui.getState();
    scheduler.advance(5000);
    ui.showControls();
    ui.notifyActivity();
    ui.hideControls();
    ui.setQualityLoading(true);
    ui.setRouteLoading(true);
    ui.setReducedMotion(true);
    assert.deepEqual(ui.getState(), stateAfterDestroy);
    assert.equal(visibilityChanges, 0);

    ui.destroy();
    assert.equal(ui.isDestroyed, true);
  });
});

describe('UnifiedMediaPlayer', () => {
  it('loads a source, routes to Shaka and transitions idle -> loading -> paused', async () => {
    const { factory, drivers } = createAdapterFactory();
    const { player } = createPlayer({ adapterFactory: factory });
    const stateEvents: PlayerEventMap['statechange'][] = [];
    const loadedEvents: LoadedEvent[] = [];
    player.on('statechange', (payload) => stateEvents.push(payload));
    player.on('loaded', (payload) => loadedEvents.push(payload));

    const source = makeSource({
      id: 'vod-1',
      qualities: [
        { id: '720p', label: '720P', height: 720 },
        { id: '1080p', label: '1080P', height: 1080 },
      ],
      defaultQualityId: '720p',
    });
    const loadPromise = player.load(source);
    assert.equal(player.state, 'loading');
    assert.equal(requireUI(player).routeLoading, true);

    await loadPromise;
    assert.equal(player.state, 'paused');
    assert.equal(requireUI(player).routeLoading, false);
    assert.deepEqual(
      stateEvents.map((event) => event.state),
      ['loading', 'paused'],
    );
    assert.deepEqual(last(stateEvents), {
      previousState: 'loading',
      state: 'paused',
    });
    assert.equal(loadedEvents.length, 1);
    assert.equal(first(loadedEvents).url, source.url);
    assert.deepEqual(first(loadedEvents).route, {
      kernel: 'shaka',
      format: 'dash',
      drmSystem: 'widevine',
    });
    assert.deepEqual(first(loadedEvents).source, source);
    assert.equal(player.currentQualityId, '720p');
    assert.deepEqual(player.route, {
      kernel: 'shaka',
      format: 'dash',
      drmSystem: 'widevine',
    });
    assert.equal(player.activeUrl, source.url);
    assert.equal(first(drivers).loads.length, 1);
    assert.equal(first(drivers).playCalls, 0);
    assert.equal(first(drivers).pauseCalls, 0);
  });

  it('drives play/pause state and events, with idempotent calls', async () => {
    const { factory, drivers } = createAdapterFactory();
    const { player } = createPlayer({ adapterFactory: factory });
    const source = makeSource();
    await player.load(source);
    const driver = first(drivers);
    const playEvents: number[] = [];
    const pauseEvents: number[] = [];
    player.on('play', () => playEvents.push(1));
    player.on('pause', () => pauseEvents.push(1));

    await player.play();
    assert.equal(player.state, 'playing');
    assert.equal(driver.playCalls, 1);
    assert.equal(playEvents.length, 1);
    await player.play();
    assert.equal(driver.playCalls, 1);
    assert.equal(playEvents.length, 1);

    await player.pause();
    assert.equal(player.state, 'paused');
    assert.equal(driver.pauseCalls, 1);
    assert.equal(pauseEvents.length, 1);
    await player.pause();
    assert.equal(driver.pauseCalls, 1);
    assert.equal(pauseEvents.length, 1);
  });

  it('forwards adapter buffering/timeupdate/ended events through the state machine', async () => {
    const { factory, drivers } = createAdapterFactory();
    const { player } = createPlayer({ adapterFactory: factory });
    await player.load(makeSource());
    const driver = first(drivers);
    driver.currentTime = 5;
    driver.duration = 120;
    await player.play(); // state: playing

    const bufferingEvents: PlayerEventMap['buffering'][] = [];
    const timeUpdates: PlayerEventMap['timeupdate'][] = [];
    const endedEvents: PlayerEventMap['ended'][] = [];
    player.on('buffering', (payload) => bufferingEvents.push(payload));
    player.on('timeupdate', (payload) => timeUpdates.push(payload));
    player.on('ended', (payload) => endedEvents.push(payload));

    driver.emit('waiting', undefined);
    assert.equal(player.state, 'buffering');
    assert.deepEqual(last(bufferingEvents), {
      buffering: true,
      currentTime: 5,
    });

    driver.emit('playing', undefined);
    assert.equal(player.state, 'playing');
    assert.deepEqual(last(bufferingEvents), {
      buffering: false,
      currentTime: 5,
    });

    driver.emit('timeupdate', { currentTime: 12.5, duration: 120 });
    assert.deepEqual(last(timeUpdates), {
      currentTime: 12.5,
      duration: 120,
    });

    driver.emit('ended', undefined);
    assert.equal(player.state, 'paused');
    assert.deepEqual(last(endedEvents), { state: 'paused' });
  });

  it('switches quality with switching state and loading flags', async () => {
    const { factory, drivers } = createAdapterFactory();
    const { player } = createPlayer({ adapterFactory: factory });
    const source = makeSource({
      qualities: [
        { id: '720p', label: '720P', height: 720 },
        {
          id: '1080p',
          label: '1080P',
          height: 1080,
          url: 'https://cdn.example.com/1080p.mpd',
        },
      ],
      defaultQualityId: '720p',
    });
    await player.load(source);
    const driver = first(drivers);
    const ui = requireUI(player);
    await player.play();

    const stateSeq: PlayerState[] = [];
    const qualityEvents: QualityChangeEvent[] = [];
    player.on('statechange', (payload) => stateSeq.push(payload.state));
    player.on('qualitychange', (payload) => qualityEvents.push(payload));

    const switchPromise = player.switchQuality('1080p');
    assert.equal(player.state, 'switching');
    assert.equal(ui.qualityLoading, true);
    await switchPromise;
    assert.equal(player.state, 'playing');
    assert.equal(ui.qualityLoading, false);
    assert.deepEqual(stateSeq, ['switching', 'playing']);
    assert.equal(driver.qualitySwitches.length, 1);
    assert.equal(first(driver.qualitySwitches).id, '1080p');
    assert.equal(player.currentQualityId, '1080p');
    assert.equal(qualityEvents.length, 1);
    assert.deepEqual(first(qualityEvents), {
      qualityId: '1080p',
      previousQualityId: '720p',
      quality: source.qualities?.[1],
    });

    const stateCountBefore = stateSeq.length;
    const switchCountBefore = driver.qualitySwitches.length;
    await player.switchQuality('1080p');
    assert.equal(driver.qualitySwitches.length, switchCountBefore);
    assert.equal(stateSeq.length, stateCountBefore);
    assert.equal(ui.qualityLoading, false);

    await player.switchQuality({ id: '720p', label: '720P', height: 720 });
    assert.equal(player.currentQualityId, '720p');
    assert.equal(player.state, 'playing');
    assert.equal(last(driver.qualitySwitches).id, '720p');

    await player.pause();
    await player.switchQuality('1080p');
    assert.equal(player.state, 'paused');
    assert.equal(player.currentQualityId, '1080p');
  });

  it('reports invalid quality as non-fatal without changing state', async () => {
    const { factory } = createAdapterFactory();
    const { player } = createPlayer({ adapterFactory: factory });
    const errors: PlayerSDKError[] = [];
    player.on('error', (error) => errors.push(error));
    await player.load(
      makeSource({
        qualities: [{ id: '720p', label: '720P', height: 720 }],
      }),
    );
    const stateBefore = player.state;
    await assert.rejects(
      () => player.switchQuality('4k'),
      (error: unknown) =>
        error instanceof PlayerSDKError &&
        error.code === 'QUALITY_NOT_FOUND' &&
        error.fatal === false,
    );
    assert.equal(player.state, stateBefore);
    assert.equal(errors.length, 1);
    assert.equal(first(errors).code, 'QUALITY_NOT_FOUND');
    assert.equal(requireUI(player).qualityLoading, false);
  });

  it('recovers playback state and emits a non-fatal error when quality switch fails', async () => {
    const { factory, drivers } = createAdapterFactory();
    const { player } = createPlayer({ adapterFactory: factory });
    const source = makeSource({
      qualities: [
        { id: '720p', label: '720P', height: 720 },
        { id: '1080p', label: '1080P', height: 1080 },
      ],
      defaultQualityId: '720p',
    });
    await player.load(source);
    const driver = first(drivers);
    await player.play();
    driver.switchError = new Error('network error');
    const errors: PlayerSDKError[] = [];
    player.on('error', (error) => errors.push(error));

    const switchPromise = player.switchQuality('1080p');
    assert.equal(player.state, 'switching');
    assert.equal(requireUI(player).qualityLoading, true);
    await assert.rejects(
      switchPromise,
      (error: unknown) =>
        error instanceof PlayerSDKError &&
        error.code === 'QUALITY_SWITCH_FAILED' &&
        error.fatal === false,
    );
    assert.equal(player.state, 'playing');
    assert.equal(player.currentQualityId, '720p');
    assert.equal(requireUI(player).qualityLoading, false);
    assert.equal(errors.length, 1);
    assert.equal(first(errors).fatal, false);
  });

  it('routes Safari live to native HLS and Safari VOD to HLS/FairPlay', async () => {
    const liveFactory = createAdapterFactory();
    const { player: livePlayer } = createPlayer({
      platform: 'safari-ios',
      adapterFactory: liveFactory.factory,
    });
    await livePlayer.load(
      makeSource({
        url: 'https://cdn.example.com/live.m3u8',
        mode: 'live',
        format: 'hls',
      }),
    );
    assert.deepEqual(liveFactory.kernels, ['native-hls']);
    assert.deepEqual(livePlayer.route, {
      kernel: 'native-hls',
      format: 'hls',
      drmSystem: 'none',
    });

    const vodFactory = createAdapterFactory();
    const { player: vodPlayer } = createPlayer({
      platform: 'safari-macos',
      adapterFactory: vodFactory.factory,
    });
    await vodPlayer.load(
      makeSource({
        url: 'https://cdn.example.com/vod.mpd',
        mode: 'vod',
        format: 'dash',
        availableFormats: ['dash', 'hls'],
        formatUrls: {
          hls: 'https://cdn.example.com/vod.m3u8',
        },
      }),
    );
    assert.deepEqual(vodFactory.kernels, ['shaka']);
    assert.deepEqual(vodPlayer.route, {
      kernel: 'shaka',
      format: 'hls',
      drmSystem: 'fairplay',
    });
    assert.equal(
      first(first(vodFactory.drivers).loads).source.url,
      'https://cdn.example.com/vod.m3u8',
    );
    assert.equal(vodPlayer.activeUrl, 'https://cdn.example.com/vod.m3u8');
  });

  it('never selects mpegts for Safari and emits UNSUPPORTED_FORMAT for FLV-only live', async () => {
    const { factory, kernels } = createAdapterFactory();
    const { player } = createPlayer({
      platform: 'safari-ios',
      adapterFactory: factory,
    });
    const errors: PlayerSDKError[] = [];
    const states: PlayerState[] = [];
    player.on('error', (error) => errors.push(error));
    player.on('statechange', (payload) => states.push(payload.state));

    await assert.rejects(
      () =>
        player.load(
          makeSource({
            url: 'https://cdn.example.com/live.flv',
            mode: 'live',
            format: 'flv',
          }),
        ),
      (error: unknown) =>
        error instanceof PlayerSDKError &&
        error.code === 'UNSUPPORTED_FORMAT',
    );
    assert.equal(kernels.length, 0);
    assert.equal(player.state, 'error');
    assert.deepEqual(states, ['loading', 'error']);
    assert.equal(errors.length, 1);
    assert.equal(first(errors).code, 'UNSUPPORTED_FORMAT');
    assert.equal(requireUI(player).routeLoading, false);
  });

  it('recovers from load failure via retry() and cycles backup CDN URLs', async () => {
    const drivers: FakeDriver[] = [];
    const factory: KernelAdapterFactory = (kernel) => {
      const driver = new FakeDriver();
      if (drivers.length === 0) {
        driver.loadError = new Error('primary CDN down');
      }
      drivers.push(driver);
      return createKernelAdapter(kernel, { driver });
    };
    const { player } = createPlayer({ adapterFactory: factory });
    const errors: PlayerSDKError[] = [];
    const loadedEvents: LoadedEvent[] = [];
    player.on('error', (error) => errors.push(error));
    player.on('loaded', (payload) => loadedEvents.push(payload));
    const source = makeSource({
      url: 'https://cdn1.example.com/vod.mpd',
      backupUrls: [
        'https://cdn2.example.com/vod.mpd',
        'https://cdn3.example.com/vod.mpd',
      ],
    });

    await assert.rejects(
      () => player.load(source),
      (error: unknown) =>
        error instanceof PlayerSDKError &&
        error.code === 'LOAD_FAILED' &&
        error.fatal === true,
    );
    assert.equal(player.state, 'error');
    assert.equal(errors.length, 1);
    assert.equal(first(errors).code, 'LOAD_FAILED');
    assert.equal(requireUI(player).routeLoading, false);
    assert.equal(first(drivers).destroyCalls, 0);

    await player.retry();
    assert.equal(player.state, 'paused');
    assert.equal(player.activeUrl, 'https://cdn2.example.com/vod.mpd');
    assert.equal(drivers.length, 2);
    assert.equal(first(drivers).destroyCalls, 1);
    assert.equal(last(loadedEvents).url, 'https://cdn2.example.com/vod.mpd');
    assert.equal(
      first(last(drivers).loads).source.url,
      'https://cdn2.example.com/vod.mpd',
    );

    await player.retry();
    assert.equal(player.activeUrl, 'https://cdn3.example.com/vod.mpd');
    assert.equal(drivers.length, 3);
    assert.equal(last(loadedEvents).url, 'https://cdn3.example.com/vod.mpd');

    await player.retry();
    assert.equal(player.activeUrl, 'https://cdn1.example.com/vod.mpd');
    assert.equal(drivers.length, 4);
    assert.equal(last(loadedEvents).url, 'https://cdn1.example.com/vod.mpd');
  });

  it('recovers from runtime adapter errors and failed play via retry()', async () => {
    const { factory, drivers } = createAdapterFactory();
    const { player } = createPlayer({ adapterFactory: factory });
    const errors: PlayerSDKError[] = [];
    player.on('error', (error) => errors.push(error));
    await player.load(makeSource());
    await player.play();
    first(drivers).emit(
      'error',
      new PlayerSDKError('segment failed', {
        code: 'MEDIA_ERROR',
        fatal: true,
      }),
    );
    assert.equal(player.state, 'error');
    assert.equal(errors.length, 1);
    assert.equal(requireUI(player).routeLoading, false);
    assert.equal(requireUI(player).qualityLoading, false);

    await player.retry();
    assert.equal(player.state, 'paused');
    assert.equal(drivers.length, 2);
    const secondDriver = last(drivers);
    secondDriver.playError = new Error('autoplay blocked');
    await assert.rejects(
      () => player.play(),
      (error: unknown) =>
        error instanceof PlayerSDKError && error.code === 'PLAY_FAILED',
    );
    assert.equal(player.state, 'error');
    assert.equal(last(errors).code, 'PLAY_FAILED');

    secondDriver.playError = null;
    await player.retry();
    assert.equal(player.state, 'paused');
    await player.play();
    assert.equal(player.state, 'playing');
  });

  it('validates sources and reports not-loaded/invalid-state errors', async () => {
    const { factory } = createAdapterFactory();
    const { player } = createPlayer({ adapterFactory: factory });
    await assert.rejects(
      () => player.play(),
      (error: unknown) =>
        error instanceof PlayerSDKError && error.code === 'NOT_LOADED',
    );
    await assert.rejects(
      () => player.switchQuality('720p'),
      (error: unknown) =>
        error instanceof PlayerSDKError && error.code === 'NOT_LOADED',
    );
    await assert.rejects(
      () => player.retry(),
      (error: unknown) =>
        error instanceof PlayerSDKError && error.code === 'NOT_LOADED',
    );
    assert.equal(await player.pause(), undefined);
    await assert.rejects(
      () => player.load(makeSource({ url: '   ' })),
      (error: unknown) =>
        error instanceof PlayerSDKError && error.code === 'INVALID_SOURCE',
    );
    // Invalid source validation leaves the player idle.
    const fresh = createPlayer({ adapterFactory: factory }).player;
    await assert.rejects(
      () =>
        fresh.load({
          url: '',
          mode: 'vod',
          format: 'dash',
        }),
      (error: unknown) =>
        error instanceof PlayerSDKError && error.code === 'INVALID_SOURCE',
    );
    assert.equal(fresh.state, 'idle');
  });

  it('supports on/off subscriptions and unsubscribe handles', async () => {
    const { factory } = createAdapterFactory();
    const { player } = createPlayer({ adapterFactory: factory });
    let count = 0;
    const listener = (): void => {
      count += 1;
    };
    const unsubscribe = player.on('statechange', listener);
    await player.load(makeSource());
    assert.equal(count, 2);
    unsubscribe();
    await player.play();
    assert.equal(count, 2);

    let playCount = 0;
    const playListener = (): void => {
      playCount += 1;
    };
    player.on('play', playListener);
    player.off('play', playListener);
    await player.pause();
    await player.play();
    assert.equal(playCount, 0);
  });

  it('destroys adapter, UI timers and listeners, and rejects later calls', async () => {
    const { factory, drivers } = createAdapterFactory();
    const { player, scheduler } = createPlayer({ adapterFactory: factory });
    const ui = requireUI(player);
    await player.load(
      makeSource({
        qualities: [{ id: '720p', label: '720P', height: 720 }],
      }),
    );
    const driver = first(drivers);
    const stateEvents: PlayerEventMap['statechange'][] = [];
    let destroyEvents = 0;
    player.on('statechange', (payload) => stateEvents.push(payload));
    player.on('destroy', () => {
      destroyEvents += 1;
    });
    assert.equal(scheduler.pendingCount, 1);

    player.destroy();
    assert.equal(player.state, 'destroyed');
    assert.equal(player.isDestroyed, true);
    assert.equal(driver.destroyCalls, 1);
    assert.equal(ui.isDestroyed, true);
    assert.equal(scheduler.pendingCount, 0);
    assert.equal(destroyEvents, 1);
    assert.deepEqual(last(stateEvents), {
      previousState: 'paused',
      state: 'destroyed',
    });
    assert.equal(player.currentSource, null);
    assert.equal(player.route, null);
    assert.equal(player.activeUrl, null);
    assert.equal(player.currentQualityId, null);

    let lateEvents = 0;
    player.on('statechange', () => {
      lateEvents += 1;
    });
    player.destroy();
    assert.equal(destroyEvents, 1);
    assert.equal(driver.destroyCalls, 1);
    assert.equal(lateEvents, 0);

    for (const action of [
      () => player.load(makeSource()),
      () => player.play(),
      () => player.pause(),
      () => player.retry(),
      () => player.switchQuality('720p'),
    ]) {
      await assert.rejects(
        action,
        (error: unknown) =>
          error instanceof PlayerSDKError && error.code === 'DESTROYED',
      );
    }
    assert.equal(lateEvents, 0);
  });
});
