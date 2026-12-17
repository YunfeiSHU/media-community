import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import {
  CdnFailoverController,
  PlayerSDKError,
  PlayerUIController,
  QOE_REPORT_ENDPOINT,
  QOE_REPORT_INTERVAL_MS,
  QoeReporter,
  UnifiedMediaPlayer,
  createKernelAdapter,
} from '../src/index.ts';
import type {
  AdapterEventSink,
  KernelAdapterFactory,
  KernelDriver,
  KernelSelection,
  QoeReportBatchRequest,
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
  now: number = BASE_NOW_MS;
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

  activeTimerCount(): number {
    return this.timers.filter((candidate) => !candidate.cleared).length;
  }
}

class FakeQoeDriver implements KernelDriver {
  private sink: AdapterEventSink | null = null;
  loadCalls: number = 0;

  setEventSink(sink: AdapterEventSink): void {
    this.sink = sink;
  }

  async load(_source: StreamSource, _route: KernelSelection): Promise<void> {
    this.loadCalls += 1;
  }

  async play(): Promise<void> {
    this.sink?.('playing', undefined);
    this.sink?.('timeupdate', { currentTime: 0.1, duration: 60 });
  }

  async pause(): Promise<void> {
    // no-op for fake playback
  }

  destroy(): void {
    // no-op for fake playback
  }

  getCurrentTime(): number {
    return 0.1;
  }

  getDuration(): number {
    return 60;
  }

  emitWaiting(): void {
    this.sink?.('waiting', undefined);
  }

  emitPlaying(): void {
    this.sink?.('playing', undefined);
  }

  emitError(error: PlayerSDKError): void {
    this.sink?.('error', error);
  }
}

interface SendRecord {
  endpoint: string;
  payload: QoeReportBatchRequest;
}

async function flushAsync(): Promise<void> {
  await Promise.resolve();
  await new Promise<void>((resolve) => {
    setImmediate(resolve);
  });
}

function makeLines(): SignedStreamLine[] {
  return [
    {
      provider: 'aliyun',
      priority: 1,
      url: 'https://aliyun-cdn.test/live/master.m3u8?auth_key=a',
      expiresAtUnix: BASE_SEC + 600,
      codec: 'H264',
    },
    {
      provider: 'tencent',
      priority: 2,
      url: 'https://tencent-cdn.test/live/master.m3u8?auth_key=b',
      expiresAtUnix: BASE_SEC + 600,
      codec: 'H264',
    },
    {
      provider: 'wangsu',
      priority: 3,
      url: 'https://wangsu-cdn.test/live/master.m3u8?auth_key=c',
      expiresAtUnix: BASE_SEC + 600,
      codec: 'H264',
    },
  ];
}

interface IntegrationHarness {
  scheduler: FakeScheduler;
  ui: PlayerUIController;
  player: UnifiedMediaPlayer;
  controller: CdnFailoverController;
  drivers: FakeQoeDriver[];
  sends: SendRecord[];
  errors: unknown[];
  reporter: QoeReporter;
}

function setupIntegration(
  transportFailure: boolean = false,
): IntegrationHarness {
  const scheduler = new FakeScheduler();
  const ui = new PlayerUIController({
    scheduler,
    autoHideDelayMs: 60000,
    reducedMotion: true,
  });
  const sends: SendRecord[] = [];
  const errors: unknown[] = [];
  const drivers: FakeQoeDriver[] = [];
  const factory: KernelAdapterFactory = (kernel) => {
    const driver = new FakeQoeDriver();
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
    lines: makeLines(),
    source: {
      id: 'live-qoe-1',
      mode: 'live',
      format: 'hls',
      qualities: [{ id: 'hd', label: 'HD', codec: 'h264' }],
    },
    ui,
    scheduler,
    now: () => scheduler.now,
  });
  const reporter = new QoeReporter({
    scheduler,
    now: () => scheduler.now,
    player,
    failover: controller,
    region: 'cn-east',
    isp: 'telecom',
    userUid: 'u-qoe-1',
    playerKernel: 'mpegts',
    transport: (endpoint, payload) => {
      sends.push({ endpoint, payload });
      if (transportFailure) {
        throw new Error('report endpoint unreachable');
      }
    },
    onError: (error) => {
      errors.push(error);
    },
  });
  return { scheduler, ui, player, controller, drivers, sends, errors, reporter };
}

describe('QoeReporter', () => {
  it('sends a heartbeat every 10 seconds with proto wire fields', async () => {
    const scheduler = new FakeScheduler();
    const sends: SendRecord[] = [];
    const reporter = new QoeReporter({
      scheduler,
      now: () => scheduler.now,
      sessionId: 'sess-heartbeat',
      resourceId: 'vid-1',
      userUid: 'u-1',
      cdnProvider: 'aliyun',
      region: 'cn-east',
      isp: 'telecom',
      playerKernel: 'shaka',
      codec: 'h264',
      transport: (endpoint, payload) => {
        sends.push({ endpoint, payload });
      },
    });

    assert.equal(QOE_REPORT_INTERVAL_MS, 10000);
    assert.equal(sends.length, 0);

    scheduler.advance(9999);
    await flushAsync();
    assert.equal(sends.length, 0);

    scheduler.advance(1);
    await flushAsync();
    assert.equal(sends.length, 1);
    const first = sends[0];
    assert.equal(first?.endpoint, QOE_REPORT_ENDPOINT);
    assert.equal(first?.endpoint, '/qoe/v1/report');
    assert.equal(first?.payload.events.length, 1);
    const event = first?.payload.events[0];
    assert.equal(event?.session_id, 'sess-heartbeat');
    assert.equal(event?.resource_id, 'vid-1');
    assert.equal(event?.user_uid, 'u-1');
    assert.equal(event?.cdn_provider, 'aliyun');
    assert.equal(event?.region, 'cn-east');
    assert.equal(event?.isp, 'telecom');
    assert.equal(event?.player_kernel, 'shaka');
    assert.equal(event?.codec, 'h264');
    assert.equal(event?.timestamp_ms, BASE_NOW_MS + 10000);
    assert.equal(event?.stall_count, 0);
    assert.equal(event?.error_code, 0);
    assert.equal(event?.switched_cdn, false);

    scheduler.advance(10000);
    await flushAsync();
    assert.equal(sends.length, 2);
    assert.equal(
      sends[1]?.payload.events[0]?.timestamp_ms,
      BASE_NOW_MS + 20000,
    );

    await reporter.destroy();
  });

  it('batches recordEvent calls and never rejects when reporting fails', async () => {
    const scheduler = new FakeScheduler();
    const sends: SendRecord[] = [];
    const errors: unknown[] = [];
    let attempts = 0;
    const reporter = new QoeReporter({
      scheduler,
      now: () => scheduler.now,
      sessionId: 'sess-batch',
      resourceId: 'vid-2',
      cdnProvider: 'aliyun',
      region: 'cn-east',
      transport: (endpoint, payload) => {
        attempts += 1;
        sends.push({ endpoint, payload });
        if (attempts === 1) {
          throw new Error('network down');
        }
      },
      onError: (error) => {
        errors.push(error);
      },
    });

    reporter.recordEvent({
      ttffMs: 123,
      stallCount: 1,
      stallDurationMs: 400,
    });
    reporter.recordEvent({
      ttffMs: 456,
      switchedCdn: true,
      cdnProvider: 'tencent',
    });

    await reporter.flush();
    assert.equal(sends.length, 1);
    assert.equal(sends[0]?.payload.events.length, 2);
    const first = sends[0]?.payload.events[0];
    const second = sends[0]?.payload.events[1];
    assert.equal(first?.ttff_ms, 123);
    assert.equal(first?.stall_count, 1);
    assert.equal(first?.stall_duration_ms, 400);
    assert.equal(second?.ttff_ms, 456);
    assert.equal(second?.cdn_provider, 'tencent');
    assert.equal(second?.switched_cdn, true);
    assert.equal(errors.length, 1);

    // A later report succeeds normally despite the earlier failure.
    await reporter.reportNow();
    assert.equal(sends.length, 2);
    assert.equal(errors.length, 1);
    await reporter.destroy();
  });

  it('pushes immediately on buffering, error and CDN switch via player/failover linkage', async () => {
    const harness = setupIntegration();
    await harness.controller.start();
    await flushAsync();
    assert.equal(harness.reporter.currentProvider, 'aliyun');
    assert.equal(harness.sends.length, 0);

    // Buffering/stall is an abnormal moment -> immediate report.
    harness.drivers[0]?.emitWaiting();
    await flushAsync();
    assert.equal(harness.sends.length, 1);
    const stallEvent = harness.sends[0]?.payload.events[0];
    assert.equal(stallEvent?.cdn_provider, 'aliyun');
    assert.equal(stallEvent?.resource_id, 'live-qoe-1');
    assert.equal(stallEvent?.region, 'cn-east');
    assert.equal(stallEvent?.stall_count, 1);
    assert.equal(stallEvent?.switched_cdn, false);
    assert.ok((stallEvent?.ttff_ms ?? 0) >= 0);

    // End buffering so subsequent switch/error events are clean.
    harness.drivers[0]?.emitPlaying();
    await flushAsync();

    // CDN failover switch -> immediate report with switched_cdn=true and new provider.
    await harness.controller.reportHttpStatus(403);
    await flushAsync();
    assert.equal(harness.controller.activeProvider, 'tencent');
    assert.equal(harness.reporter.currentProvider, 'tencent');
    assert.equal(harness.sends.length, 2);
    const switchEvent = harness.sends[1]?.payload.events[0];
    assert.equal(switchEvent?.cdn_provider, 'tencent');
    assert.equal(switchEvent?.switched_cdn, true);

    // Player error -> immediate report with non-zero error_code.
    harness.drivers[1]?.emitError(
      new PlayerSDKError('media decode failed', { code: 'MEDIA_ERROR' }),
    );
    await flushAsync();
    assert.equal(harness.sends.length, 3);
    const errorEvent = harness.sends[2]?.payload.events[0];
    assert.ok((errorEvent?.error_code ?? 0) > 0);
    assert.equal(errorEvent?.cdn_provider, 'tencent');

    // Regular heartbeat still fires after 10 seconds.
    harness.scheduler.advance(10000);
    await flushAsync();
    assert.equal(harness.sends.length, 4);
    assert.equal(
      harness.sends[3]?.payload.events[0]?.timestamp_ms,
      BASE_NOW_MS + 10000,
    );

    await harness.reporter.destroy();
  });

  it('never throws or interrupts playback when the report transport fails', async () => {
    const harness = setupIntegration(true);
    await harness.controller.start();
    await flushAsync();

    harness.drivers[0]?.emitWaiting();
    await flushAsync();
    assert.equal(harness.controller.activeProvider, 'aliyun');
    assert.equal(harness.errors.length, 1);

    await harness.controller.reportHttpStatus(403);
    await flushAsync();
    assert.equal(harness.controller.activeProvider, 'tencent');
    assert.equal(harness.controller.lastError, null);
    assert.equal(harness.errors.length, 2);

    harness.scheduler.advance(10000);
    await flushAsync();
    assert.equal(harness.errors.length, 3);

    await harness.reporter.destroy();
    assert.equal(harness.reporter.isDestroyed, true);
  });

  it('destroy() flushes the trailing batch and clears the heartbeat timer', async () => {
    const scheduler = new FakeScheduler();
    const sends: SendRecord[] = [];
    const reporter = new QoeReporter({
      scheduler,
      now: () => scheduler.now,
      sessionId: 'sess-destroy',
      resourceId: 'vid-3',
      cdnProvider: 'aliyun',
      region: 'cn-east',
      transport: (endpoint, payload) => {
        sends.push({ endpoint, payload });
      },
    });

    scheduler.advance(10000);
    await flushAsync();
    assert.equal(sends.length, 1);

    reporter.recordEvent({ ttffMs: 777, stallCount: 2 });
    await reporter.destroy();
    assert.equal(reporter.isDestroyed, true);
    assert.equal(sends.length, 2);
    const tail = sends[1]?.payload.events[0];
    assert.equal(tail?.ttff_ms, 777);
    assert.equal(tail?.stall_count, 2);
    assert.equal(tail?.timestamp_ms, BASE_NOW_MS + 10000);

    assert.equal(scheduler.activeTimerCount(), 0);
    scheduler.advance(30000);
    await flushAsync();
    assert.equal(sends.length, 2);

    // destroy() and flush() after teardown are safe no-ops.
    await reporter.destroy();
    reporter.recordEvent({ ttffMs: 999 });
    await reporter.flush();
    assert.equal(sends.length, 2);
  });
});
