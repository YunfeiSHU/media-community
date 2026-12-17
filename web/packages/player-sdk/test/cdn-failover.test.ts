import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import {
  CdnFailoverController,
  CdnFailoverError,
  PlayerSDKError,
  PlayerUIController,
  UnifiedMediaPlayer,
  createKernelAdapter,
  isCdnFailoverError,
} from '../src/index.ts';
import type {
  AdapterEventSink,
  CdnSwitchEvent,
  KernelAdapterFactory,
  KernelDriver,
  KernelSelection,
  SignedStreamLine,
  StreamSource,
  TimerScheduler,
} from '../src/index.ts';

const BASE_NOW_MS = 1_700_000_000_000;
const BASE_SEC = Math.floor(BASE_NOW_MS / 1000);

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
}

class FakeCdnDriver implements KernelDriver {
  loads: StreamSource[] = [];
  playCalls: number = 0;
  pauseCalls: number = 0;
  destroyCalls: number = 0;
  emitPlayingOnPlay: boolean = true;
  loadError: unknown = null;
  private sink: AdapterEventSink | null = null;

  setEventSink(sink: AdapterEventSink): void {
    this.sink = sink;
  }

  async load(source: StreamSource, _route: KernelSelection): Promise<void> {
    this.loads.push(source);
    if (this.loadError !== null) {
      throw this.loadError;
    }
  }

  async play(): Promise<void> {
    this.playCalls += 1;
    if (this.emitPlayingOnPlay) {
      this.sink?.('playing', undefined);
      this.sink?.('timeupdate', { currentTime: 0.1, duration: 60 });
    }
  }

  async pause(): Promise<void> {
    this.pauseCalls += 1;
  }

  destroy(): void {
    this.destroyCalls += 1;
  }

  getCurrentTime(): number {
    return 0;
  }

  getDuration(): number {
    return 60;
  }

  emitError(error: PlayerSDKError): void {
    this.sink?.('error', error);
  }
}

function makeLines(
  expiryOffsetSeconds: number = 600,
  suffix: string = '',
): SignedStreamLine[] {
  return [
    {
      provider: 'aliyun',
      priority: 1,
      url: `https://aliyun-cdn.test/vod/master.m3u8?auth_key=a${suffix}`,
      expiresAtUnix: BASE_SEC + expiryOffsetSeconds,
      codec: 'H264',
    },
    {
      provider: 'tencent',
      priority: 2,
      url: `https://tencent-cdn.test/abc/def/vod/master.m3u8${suffix}`,
      expiresAtUnix: BASE_SEC + expiryOffsetSeconds,
      codec: 'H264',
    },
    {
      provider: 'wangsu',
      priority: 3,
      url: `https://wangsu-cdn.test/abc/def/vod/master.m3u8${suffix}`,
      expiresAtUnix: BASE_SEC + expiryOffsetSeconds,
      codec: 'H264',
    },
  ];
}

interface SetupOptions {
  lines?: readonly SignedStreamLine[];
  emitPlayingOnPlay?: boolean;
  loadError?: unknown;
  onRefreshLines?: () =>
    | Promise<readonly SignedStreamLine[]>
    | readonly SignedStreamLine[];
  onSwitch?: (event: CdnSwitchEvent) => void;
}

interface Harness {
  scheduler: FakeScheduler;
  ui: PlayerUIController;
  player: UnifiedMediaPlayer;
  drivers: FakeCdnDriver[];
  controller: CdnFailoverController;
  loadingStates: boolean[];
}

function setupHarness(options: SetupOptions = {}): Harness {
  const scheduler = new FakeScheduler();
  scheduler.now = BASE_NOW_MS;
  const ui = new PlayerUIController({
    scheduler,
    autoHideDelayMs: 60000,
    reducedMotion: true,
  });
  const loadingStates: boolean[] = [];
  ui.on('loadingchange', (state) => {
    loadingStates.push(state.routeLoading);
  });
  const drivers: FakeCdnDriver[] = [];
  const factory: KernelAdapterFactory = (kernel) => {
    const driver = new FakeCdnDriver();
    driver.emitPlayingOnPlay = options.emitPlayingOnPlay ?? true;
    if (options.loadError !== undefined) {
      driver.loadError = options.loadError;
    }
    drivers.push(driver);
    return createKernelAdapter(kernel, { driver });
  };
  const player = new UnifiedMediaPlayer({
    platform: 'pc-chromium',
    adapterFactory: factory,
    ui,
  });
  const controller = new CdnFailoverController({
    player,
    lines: options.lines ?? makeLines(),
    source: { id: 'live-1', mode: 'live', format: 'hls', title: 'test' },
    ui,
    scheduler,
    now: () => scheduler.now,
    onRefreshLines: options.onRefreshLines,
    onSwitch: options.onSwitch,
  });
  return { scheduler, ui, player, drivers, controller, loadingStates };
}

async function flushAsync(): Promise<void> {
  await new Promise<void>((resolve) => {
    setImmediate(resolve);
  });
}

function first<T>(items: readonly T[]): T {
  const value = items[0];
  if (value === undefined) {
    throw new Error('Expected at least one item');
  }
  return value;
}

describe('CdnFailoverController', () => {
  it('switches to backup CDN when the first frame exceeds 4000ms', async () => {
    const switchEvents: CdnSwitchEvent[] = [];
    const { scheduler, ui, player, drivers, controller, loadingStates } =
      setupHarness({
        emitPlayingOnPlay: false,
        onSwitch: (event) => {
          switchEvents.push(event);
        },
      });

    await controller.start();
    assert.equal(controller.activeProvider, 'aliyun');
    assert.equal(controller.activeLine?.url, makeLines()[0]?.url);
    assert.equal(player.activeUrl, makeLines()[0]?.url);
    assert.equal(switchEvents.length, 0);
    assert.equal(ui.routeLoading, false);

    // Exactly 4000ms is not enough: the requirement is "> 4000ms".
    scheduler.advance(4000);
    await flushAsync();
    assert.equal(controller.activeProvider, 'aliyun');
    assert.equal(switchEvents.length, 0);
    assert.equal(drivers.length, 1);

    scheduler.advance(1);
    await flushAsync();
    assert.equal(controller.activeProvider, 'tencent');
    assert.equal(controller.activeIndex, 1);
    assert.equal(player.activeUrl, makeLines()[1]?.url);
    assert.equal(drivers.length, 2);
    assert.equal(drivers[1]?.loads[0]?.url, makeLines()[1]?.url);
    assert.equal(controller.consecutiveFailures, 0);

    const event = first(switchEvents);
    assert.equal(event.reason, 'first-frame-timeout');
    assert.equal(event.previousProvider, 'aliyun');
    assert.equal(event.provider, 'tencent');
    assert.equal(event.lineIndex, 1);
    assert.equal(event.attempt, 2);
    assert.equal(ui.routeLoading, false);
    assert.equal(loadingStates.includes(true), true);
    assert.equal(loadingStates.at(-1), false);
  });

  it('switches after two consecutive segment failures and resets on success', async () => {
    const switchEvents: CdnSwitchEvent[] = [];
    const { player, controller } = setupHarness({
      onSwitch: (event) => {
        switchEvents.push(event);
      },
    });
    await controller.start();
    assert.equal(controller.activeProvider, 'aliyun');

    await controller.reportSegmentFailure();
    assert.equal(controller.consecutiveFailures, 1);
    assert.equal(controller.activeProvider, 'aliyun');
    assert.equal(switchEvents.length, 0);

    controller.reportSegmentSuccess();
    assert.equal(controller.consecutiveFailures, 0);

    await controller.reportSegmentFailure();
    assert.equal(controller.consecutiveFailures, 1);
    assert.equal(controller.activeProvider, 'aliyun');
    assert.equal(switchEvents.length, 0);

    await controller.reportSegmentFailure();
    assert.equal(controller.activeProvider, 'tencent');
    assert.equal(controller.consecutiveFailures, 0);
    assert.equal(player.activeUrl, makeLines()[1]?.url);
    const event = first(switchEvents);
    assert.equal(event.reason, 'segment-failure');
    assert.equal(event.previousProvider, 'aliyun');
    assert.equal(event.provider, 'tencent');
  });

  it('switches immediately on 403 and 5xx status codes with route loading linkage', async () => {
    const switchEvents: CdnSwitchEvent[] = [];
    const listenerEvents: CdnSwitchEvent[] = [];
    const { ui, player, controller, loadingStates } =
      setupHarness({
        onSwitch: (event) => {
          switchEvents.push(event);
        },
      });
    controller.on('switch', (event) => {
      listenerEvents.push(event);
    });
    await controller.start();
    assert.equal(controller.activeProvider, 'aliyun');

    const pending403 = controller.reportHttpStatus(403);
    assert.equal(ui.routeLoading, true);
    await pending403;
    assert.equal(ui.routeLoading, false);
    assert.equal(controller.activeProvider, 'tencent');
    assert.equal(player.activeUrl, makeLines()[1]?.url);
    assert.equal(first(switchEvents).reason, 'http-403');
    assert.equal(first(listenerEvents).provider, 'tencent');

    const pending502 = controller.reportHttpStatus(502);
    assert.equal(ui.routeLoading, true);
    await pending502;
    assert.equal(ui.routeLoading, false);
    assert.equal(controller.activeProvider, 'wangsu');
    assert.equal(player.activeUrl, makeLines()[2]?.url);
    assert.equal(switchEvents[1]?.reason, 'http-5xx');
    assert.equal(listenerEvents.length, 2);
    assert.equal(loadingStates.includes(true), true);

    // Non-403/5xx statuses must not switch.
    const switchCountBefore = switchEvents.length;
    await controller.reportHttpStatus(404);
    await controller.reportHttpStatus(429);
    assert.equal(switchEvents.length, switchCountBefore);
    assert.equal(controller.activeProvider, 'wangsu');

    // Player error events carrying a 5xx status also trigger failover.
    const secondHarness = setupHarness();
    await secondHarness.controller.start();
    const driver = first(secondHarness.drivers);
    driver.emitError(
      new PlayerSDKError('HTTP 503 upstream unavailable', {
        code: 'MEDIA_ERROR',
        fatal: true,
      }),
    );
    await flushAsync();
    assert.equal(secondHarness.controller.activeProvider, 'tencent');
  });

  it('reports CDN_ALL_LINES_FAILED when every line is exhausted', async () => {
    const lines = makeLines().slice(0, 2);
    const errors: CdnFailoverError[] = [];
    const { ui, controller } = setupHarness({ lines });
    controller.on('error', (error) => {
      errors.push(error);
    });
    await controller.start();
    assert.equal(controller.activeProvider, 'aliyun');

    await controller.reportHttpStatus(403);
    assert.equal(controller.activeProvider, 'tencent');

    await assert.rejects(
      () => controller.reportHttpStatus(503),
      (error: unknown) => {
        assert.equal(isCdnFailoverError(error), true);
        const failoverError = error as CdnFailoverError;
        assert.equal(failoverError.code, 'CDN_ALL_LINES_FAILED');
        assert.equal(failoverError.fatal, true);
        assert.deepEqual(failoverError.attemptedProviders, ['tencent']);
        return true;
      },
    );
    assert.equal(controller.lastError?.code, 'CDN_ALL_LINES_FAILED');
    assert.equal(errors.length, 1);
    assert.equal(errors[0]?.code, 'CDN_ALL_LINES_FAILED');
    assert.equal(ui.routeLoading, false);
    await assert.rejects(
      () => controller.reportSegmentFailure(),
      (error: unknown) =>
        error instanceof CdnFailoverError &&
        error.code === 'CDN_ALL_LINES_FAILED',
    );
  });

  it('fails with CDN_ALL_LINES_FAILED when all initial loads fail and CDN_NO_LINES when empty', async () => {
    const errors: CdnFailoverError[] = [];
    const { controller, loadingStates } = setupHarness({
      loadError: new Error('origin connection refused'),
    });
    controller.on('error', (error) => {
      errors.push(error);
    });
    await assert.rejects(
      () => controller.start(),
      (error: unknown) => {
        assert.equal(isCdnFailoverError(error), true);
        const failoverError = error as CdnFailoverError;
        assert.equal(failoverError.code, 'CDN_ALL_LINES_FAILED');
        assert.deepEqual(failoverError.attemptedProviders, [
          'aliyun',
          'tencent',
          'wangsu',
        ]);
        return true;
      },
    );
    assert.equal(errors.length, 1);
    assert.equal(errors[0]?.code, 'CDN_ALL_LINES_FAILED');
    assert.equal(loadingStates.includes(true), true);
    assert.equal(loadingStates.at(-1), false);

    const emptyHarness = setupHarness({ lines: [] });
    await assert.rejects(
      () => emptyHarness.controller.start(),
      (error: unknown) =>
        error instanceof CdnFailoverError && error.code === 'CDN_NO_LINES',
    );
    assert.equal(emptyHarness.controller.lastError?.code, 'CDN_NO_LINES');
  });

  it('silently refreshes lines when less than 120s remain without interrupting playback', async () => {
    const refreshEvents: Array<{ provider: string; expiry: number }> = [];
    const switchEvents: CdnSwitchEvent[] = [];
    let refreshCalls = 0;
    const refreshedLines = makeLines(1200, '&renewed=1');
    const { scheduler, ui, player, drivers, controller, loadingStates } =
      setupHarness({
        onRefreshLines: async () => {
          refreshCalls += 1;
          return refreshedLines;
        },
        onSwitch: (event) => {
          switchEvents.push(event);
        },
      });
    controller.on('refresh', (event) => {
      refreshEvents.push({
        provider: event.activeLine.provider,
        expiry: event.activeLine.expiresAtUnix,
      });
    });

    await controller.start();
    assert.equal(controller.activeProvider, 'aliyun');
    assert.equal(drivers.length, 1);
    const loadingCountBeforeRefresh = loadingStates.length;

    // Expiry is 600s away; refresh becomes due at 480s (120s before expiry).
    scheduler.advance(479999);
    await flushAsync();
    assert.equal(refreshCalls, 0);

    scheduler.advance(1);
    await flushAsync();
    assert.equal(refreshCalls, 1);
    assert.equal(controller.activeProvider, 'aliyun');
    assert.equal(controller.lines[0]?.url, refreshedLines[0]?.url);
    assert.equal(controller.activeLine?.url, refreshedLines[0]?.url);
    assert.equal(controller.activeLine?.expiresAtUnix, BASE_SEC + 1200);
    assert.equal(switchEvents.length, 0);
    // Silent refresh does not reload the player or show route loading.
    assert.equal(drivers.length, 1);
    assert.equal(player.activeUrl, makeLines()[0]?.url);
    assert.equal(loadingStates.length, loadingCountBeforeRefresh);
    assert.equal(ui.routeLoading, false);
    assert.deepEqual(first(refreshEvents), {
      provider: 'aliyun',
      expiry: BASE_SEC + 1200,
    });

    // The refresh timer is re-armed against the renewed expiry (+1080s from base).
    scheduler.advance(600000);
    await flushAsync();
    assert.equal(refreshCalls, 2);
    assert.equal(controller.activeLine?.expiresAtUnix, BASE_SEC + 1200);
  });

  it('triggers silent refresh immediately when already inside the 120s window', async () => {
    const switchEvents: CdnSwitchEvent[] = [];
    let refreshCalls = 0;
    const refreshedLines = makeLines(600, '&renewed=2');
    const { scheduler, controller } = setupHarness({
      lines: makeLines(100),
      onRefreshLines: () => {
        refreshCalls += 1;
        return refreshedLines;
      },
      onSwitch: (event) => {
        switchEvents.push(event);
      },
    });

    await controller.start();
    scheduler.advance(0);
    await flushAsync();
    assert.equal(refreshCalls, 1);
    assert.equal(controller.activeLine?.url, refreshedLines[0]?.url);
    assert.equal(controller.activeLine?.expiresAtUnix, BASE_SEC + 600);
    assert.equal(switchEvents.length, 0);
  });

  it('keeps old lines and emits a non-fatal error when refresh fails', async () => {
    const errors: CdnFailoverError[] = [];
    const { controller } = setupHarness({
      lines: makeLines(100),
      onRefreshLines: async () => {
        throw new Error('bff-web unavailable');
      },
    });
    controller.on('error', (error) => {
      errors.push(error);
    });
    await controller.start();
    await assert.rejects(
      () => controller.refreshLines(),
      (error: unknown) =>
        error instanceof CdnFailoverError &&
        error.code === 'CDN_REFRESH_FAILED' &&
        error.fatal === false,
    );
    assert.equal(controller.activeProvider, 'aliyun');
    assert.equal(controller.activeLine?.url, makeLines()[0]?.url);
    assert.equal(errors.length, 1);
    assert.equal(errors[0]?.code, 'CDN_REFRESH_FAILED');
  });

  it('rejects invalid options and cleans up on destroy', async () => {
    const harness = setupHarness();
    await harness.controller.start();
    harness.controller.destroy();
    assert.equal(harness.controller.isDestroyed, true);
    assert.equal(harness.ui.routeLoading, false);
    await assert.rejects(
      () => harness.controller.start(),
      (error: unknown) =>
        error instanceof CdnFailoverError && error.code === 'CDN_DESTROYED',
    );
    await assert.rejects(
      () => harness.controller.reportHttpStatus(403),
      (error: unknown) =>
        error instanceof CdnFailoverError && error.code === 'CDN_DESTROYED',
    );
    assert.equal(harness.controller.lines.length, 3);
  });
});
