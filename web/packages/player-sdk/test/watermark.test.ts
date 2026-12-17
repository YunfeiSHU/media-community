import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import {
  DynamicWatermarkGuard,
  UnifiedMediaPlayer,
  WATERMARK_DEFAULT_OPACITY,
  WATERMARK_LAYER_CLASS,
  WATERMARK_OPACITY_MAX,
  WATERMARK_OPACITY_MIN,
  WATERMARK_Z_INDEX,
  Z_INDEX,
  clampWatermarkOpacity,
  createKernelAdapter,
  formatWatermarkTimestamp,
  maskUserId,
} from '../src/index.ts';
import type {
  DomObserverAdapter,
  DynamicWatermarkGuardOptions,
  KernelAdapterFactory,
  KernelDriver,
  KernelSelection,
  MutationObserverFactory,
  StreamSource,
  TimerScheduler,
  WatermarkCanvasContextLike,
  WatermarkContainerLike,
  WatermarkMutationRecordLike,
  WatermarkNodeLike,
  WatermarkObserveOptions,
  WatermarkStyleLike,
  WatermarkTamperEvent,
} from '../src/index.ts';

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

class FakeCanvasContext implements WatermarkCanvasContextLike {
  canvas = { width: 800, height: 450 };
  font?: string;
  fillStyle?: string;
  globalAlpha?: number;
  textAlign?: string;
  textBaseline?: string;
  clearCalls: number = 0;
  saveCalls: number = 0;
  restoreCalls: number = 0;
  draws: Array<{
    text: string;
    x: number;
    y: number;
    font?: string;
    globalAlpha?: number;
  }> = [];

  clearRect(x: number, y: number, width: number, height: number): void {
    void x;
    void y;
    void width;
    void height;
    this.clearCalls += 1;
  }

  save(): void {
    this.saveCalls += 1;
  }

  restore(): void {
    this.restoreCalls += 1;
  }

  fillText(text: string, x: number, y: number): void {
    const entry: {
      text: string;
      x: number;
      y: number;
      font?: string;
      globalAlpha?: number;
    } = { text, x, y };
    if (this.font !== undefined) {
      entry.font = this.font;
    }
    if (this.globalAlpha !== undefined) {
      entry.globalAlpha = this.globalAlpha;
    }
    this.draws.push(entry);
  }

  measureText(text: string): { width: number } {
    return { width: Array.from(text).length * 8 };
  }
}

class FakeNode implements WatermarkNodeLike {
  style: WatermarkStyleLike = {};
  className: string = '';
  textContent: string | null = null;
  isConnected: boolean = true;
  parentNode: unknown = null;
  attributes = new Map<string, string>();

  setAttribute(name: string, value: string): void {
    this.attributes.set(name, value);
  }

  getAttribute(name: string): string | null {
    return this.attributes.get(name) ?? null;
  }

  remove(): void {
    const parent = this.parentNode as
      | { removeChild?: (node: WatermarkNodeLike) => unknown }
      | null;
    parent?.removeChild?.(this);
    this.parentNode = null;
    this.isConnected = false;
  }
}

class FakeContainer implements WatermarkContainerLike {
  style: WatermarkStyleLike = {};
  clientWidth: number = 800;
  clientHeight: number = 450;
  nodes: WatermarkNodeLike[] = [];

  contains(node: unknown): boolean {
    return this.nodes.includes(node as WatermarkNodeLike);
  }

  appendChild(node: WatermarkNodeLike): unknown {
    if (!this.contains(node)) {
      this.nodes.push(node);
      node.parentNode = this;
      node.isConnected = true;
    }
    return node;
  }

  removeChild(node: WatermarkNodeLike): unknown {
    const index = this.nodes.indexOf(node);
    if (index >= 0) {
      this.nodes.splice(index, 1);
    }
    node.parentNode = null;
    node.isConnected = false;
    return node;
  }

  remove(node: WatermarkNodeLike): void {
    this.removeChild(node);
  }
}

class FakeObserver implements DomObserverAdapter {
  observeCalls: Array<{ target: unknown; options: WatermarkObserveOptions }> =
    [];
  disconnectCalls: number = 0;
  records: WatermarkMutationRecordLike[][] = [];
  private readonly callback: (
    records: readonly WatermarkMutationRecordLike[],
    observer: DomObserverAdapter,
  ) => void;

  constructor(
    callback: (
      records: readonly WatermarkMutationRecordLike[],
      observer: DomObserverAdapter,
    ) => void,
  ) {
    this.callback = callback;
  }

  observe(target: unknown, options: WatermarkObserveOptions): void {
    this.observeCalls.push({ target, options });
  }

  disconnect(): void {
    this.disconnectCalls += 1;
  }

  emit(records: readonly WatermarkMutationRecordLike[]): void {
    this.records.push([...records]);
    this.callback(records, this);
  }
}

function createObserverFactory(): {
  observers: FakeObserver[];
  factory: MutationObserverFactory;
} {
  const observers: FakeObserver[] = [];
  const factory: MutationObserverFactory = (callback) => {
    const observer = new FakeObserver(callback);
    observers.push(observer);
    return observer;
  };
  return { observers, factory };
}

function sequenceRandom(values: readonly number[]): () => number {
  let index = 0;
  return () => {
    const value = values[index % values.length] ?? 0;
    index += 1;
    return value;
  };
}

interface GuardFixture {
  guard: DynamicWatermarkGuard;
  scheduler: FakeScheduler;
  context: FakeCanvasContext;
  node: FakeNode;
  container: FakeContainer;
  observers: FakeObserver[];
  events: WatermarkTamperEvent[];
  nowRef: { value: Date };
  pauseCalls: { count: number };
}

function createFixture(
  overrides: Partial<DynamicWatermarkGuardOptions> = {},
): GuardFixture {
  const scheduler = new FakeScheduler();
  const context = new FakeCanvasContext();
  const node = new FakeNode();
  const container = new FakeContainer();
  const observerState = createObserverFactory();
  const events: WatermarkTamperEvent[] = [];
  const nowRef = { value: new Date(2026, 0, 1, 18, 0, 0) };
  const pauseCalls = { count: 0 };
  const guard = new DynamicWatermarkGuard({
    displayText: 'u-****-1',
    container,
    node,
    context,
    scheduler,
    observerFactory: observerState.factory,
    now: () => nowRef.value,
    random: sequenceRandom([0.1, 0.2, 0.8, 0.9]),
    onTamperDetected: (event) => {
      events.push(event);
    },
    pauseCallback: () => {
      pauseCalls.count += 1;
    },
    ...overrides,
  });
  return {
    guard,
    scheduler,
    context,
    node,
    container,
    observers: observerState.observers,
    events,
    nowRef,
    pauseCalls,
  };
}

class FakePlayerDriver implements KernelDriver {
  loadCalls: number = 0;
  playCalls: number = 0;
  pauseCalls: number = 0;
  destroyCalls: number = 0;

  async load(_source: StreamSource, _route: KernelSelection): Promise<void> {
    this.loadCalls += 1;
  }

  async play(): Promise<void> {
    this.playCalls += 1;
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
}

async function flushAsync(): Promise<void> {
  await new Promise<void>((resolve) => {
    setImmediate(resolve);
  });
}

describe('DynamicWatermarkGuard constants and masking', () => {
  it('uses the z-20 watermark layer and clamps opacity to 0.08~0.35', () => {
    assert.equal(WATERMARK_Z_INDEX, 20);
    assert.equal(WATERMARK_Z_INDEX, Z_INDEX.WATERMARK);
    assert.equal(WATERMARK_LAYER_CLASS, 'z-20');
    assert.equal(WATERMARK_OPACITY_MIN, 0.08);
    assert.equal(WATERMARK_OPACITY_MAX, 0.35);
    assert.equal(WATERMARK_DEFAULT_OPACITY, 0.2);
    assert.equal(clampWatermarkOpacity(undefined), 0.2);
    assert.equal(clampWatermarkOpacity(Number.NaN), 0.2);
    assert.equal(clampWatermarkOpacity(0.01), 0.08);
    assert.equal(clampWatermarkOpacity(-1), 0.08);
    assert.equal(clampWatermarkOpacity(0.2), 0.2);
    assert.equal(clampWatermarkOpacity(0.9), 0.35);

    const low = createFixture({ opacity: 0.01 });
    assert.equal(low.guard.opacity, 0.08);
    assert.equal(low.node.style.opacity, '0.08');
    assert.equal(low.node.style.zIndex, '20');
    assert.equal(low.node.style.pointerEvents, 'none');
    assert.equal(low.node.style.position, 'absolute');
    assert.ok(low.node.className.split(/\s+/).includes('z-20'));
    assert.equal(low.node.attributes.get('data-z-index'), '20');
    assert.equal(low.node.attributes.get('data-layer'), 'z-20');
    assert.equal(low.guard.zIndex, 20);
    assert.equal(low.guard.layerClass, 'z-20');
    low.guard.destroy();

    const high = createFixture({ opacity: 5 });
    assert.equal(high.guard.opacity, 0.35);
    assert.equal(high.node.style.opacity, '0.35');
    high.guard.destroy();
  });

  it('masks phone numbers and plaintext UIDs without leaking the full value', () => {
    assert.equal(maskUserId(''), 'u-****');
    assert.equal(maskUserId('   '), 'u-****');
    assert.equal(maskUserId('1'), 'u-****');

    const maskedPhone = maskUserId('13812345678');
    assert.notEqual(maskedPhone, '13812345678');
    assert.equal(maskedPhone.includes('13812345678'), false);
    assert.doesNotMatch(maskedPhone, /\d{11}/);
    assert.ok(maskedPhone.includes('*'));
    assert.equal(maskedPhone, '138******78');

    const maskedUid = maskUserId('user-987654');
    assert.notEqual(maskedUid, 'user-987654');
    assert.equal(maskedUid.includes('user-987654'), false);
    assert.equal(maskedUid.includes('987654'), false);
    assert.ok(maskedUid.includes('****'));
    assert.equal(maskUserId('u-****-1'), 'u-****-1');

    const embeddedPhone = maskUserId('user13812345678');
    assert.equal(embeddedPhone.includes('13812345678'), false);
    assert.equal(embeddedPhone.includes('user13812345678'), false);

    const fixture = createFixture({
      displayText: '13812345678',
      pauseCallback: undefined,
      onTamperDetected: undefined,
    });
    assert.equal(fixture.guard.displayText.includes('13812345678'), false);
    const rendered = fixture.guard.lastRenderedText ?? '';
    assert.equal(rendered.includes('13812345678'), false);
    assert.ok(rendered.includes('138******78'));
    fixture.guard.destroy();

    const uidFixture = createFixture({
      displayText: maskUserId('user-987654'),
      pauseCallback: undefined,
      onTamperDetected: undefined,
    });
    const uidRendered = uidFixture.guard.lastRenderedText ?? '';
    assert.equal(uidRendered.includes('user-987654'), false);
    assert.equal(uidRendered.includes('987654'), false);
    uidFixture.guard.destroy();
  });

  it('formats timestamps as HH:MM:SS', () => {
    assert.equal(formatWatermarkTimestamp(new Date(2026, 0, 1, 18, 0, 5)), '18:00:05');
    assert.equal(formatWatermarkTimestamp(new Date(2026, 0, 1, 9, 7, 3)), '09:07:03');
    assert.equal(formatWatermarkTimestamp(new Date('invalid')), '00:00:00');
  });
});

describe('DynamicWatermarkGuard drift rendering', () => {
  it('periodically redraws displayText + timestamp at random positions', () => {
    const fixture = createFixture({
      driftIntervalMs: 1500,
      fontSize: 16,
    });
    const { guard, scheduler, context, node } = fixture;
    assert.equal(guard.driftIntervalMs, 1500);
    assert.equal(guard.fontSize, 16);
    assert.equal(guard.renderCount, 1);
    assert.equal(context.draws.length, 1);
    assert.equal(context.clearCalls, 1);
    assert.equal(context.saveCalls, 1);
    assert.equal(context.restoreCalls, 1);

    const firstDraw = context.draws[0];
    assert.ok(firstDraw);
    assert.equal(firstDraw.text, 'u-****-1 18:00:00');
    assert.ok(firstDraw.font?.startsWith('16px'));
    assert.equal(firstDraw.globalAlpha, 1);
    assert.ok(context.fillStyle !== undefined);
    assert.equal(guard.lastRenderedText, 'u-****-1 18:00:00');
    assert.deepEqual(guard.lastPosition, {
      x: firstDraw.x,
      y: firstDraw.y,
    });
    assert.equal(scheduler.pendingCount, 1);
    assert.equal(node.style.opacity, '0.2');
    assert.equal(guard.tamperCount, 0);

    fixture.nowRef.value = new Date(2026, 0, 1, 18, 0, 7);
    scheduler.advance(1500);

    assert.equal(guard.renderCount, 2);
    assert.equal(context.draws.length, 2);
    const secondDraw = context.draws[1];
    assert.ok(secondDraw);
    assert.equal(secondDraw.text, 'u-****-1 18:00:07');
    assert.equal(guard.lastRenderedText, 'u-****-1 18:00:07');
    assert.notEqual(secondDraw.x, firstDraw.x);
    assert.notEqual(secondDraw.y, firstDraw.y);
    assert.equal(scheduler.pendingCount, 1);

    fixture.nowRef.value = new Date(2026, 0, 1, 18, 0, 10);
    scheduler.advance(1500);
    assert.equal(guard.renderCount, 3);
    const thirdDraw = context.draws[2];
    assert.ok(thirdDraw);
    assert.equal(thirdDraw.text, 'u-****-1 18:00:10');
    assert.equal(scheduler.pendingCount, 1);
    guard.destroy();
  });
});

describe('DynamicWatermarkGuard MutationObserver tamper detection', () => {
  it('observes childList and style attributes on the container subtree', () => {
    const fixture = createFixture();
    const observer = fixture.observers[0];
    assert.ok(observer);
    assert.equal(observer.observeCalls.length, 1);
    const call = observer.observeCalls[0];
    assert.ok(call);
    assert.equal(call.target, fixture.container);
    assert.equal(call.options.childList, true);
    assert.equal(call.options.subtree, true);
    assert.equal(call.options.attributes, true);
    assert.ok(call.options.attributeFilter?.includes('style'));
    assert.ok(call.options.attributeFilter?.includes('class'));
    assert.equal(fixture.container.contains(fixture.node), true);
    fixture.guard.destroy();
  });

  it('detects node removal and pauses playback', () => {
    const fixture = createFixture();
    fixture.container.remove(fixture.node);
    const observer = fixture.observers[0];
    assert.ok(observer);
    observer.emit([
      {
        type: 'childList',
        removedNodes: [fixture.node],
        target: fixture.container,
      },
    ]);
    assert.equal(fixture.events.length, 1);
    const event = fixture.events[0];
    assert.ok(event);
    assert.equal(event.reason, 'node-removed');
    assert.equal(event.tamperCount, 1);
    assert.equal(event.displayText, 'u-****-1');
    assert.equal(event.timestamp, '18:00:00');
    assert.equal(fixture.guard.tamperCount, 1);
    assert.equal(fixture.guard.lastTamperReason, 'node-removed');
    assert.deepEqual(fixture.guard.tamperReasons, ['node-removed']);
    assert.equal(fixture.guard.isLocked, true);
    assert.equal(fixture.pauseCalls.count, 1);
    fixture.guard.destroy();
  });

  it('detects display:none, visibility:hidden, opacity:0, zIndex and pointerEvents tampering', () => {
    const cases: Array<{
      name: string;
      mutate: (node: FakeNode) => void;
      reason: string;
    }> = [
      {
        name: 'display none',
        mutate: (node) => {
          node.style.display = 'none';
        },
        reason: 'display-none',
      },
      {
        name: 'visibility hidden',
        mutate: (node) => {
          node.style.visibility = 'hidden';
        },
        reason: 'visibility-hidden',
      },
      {
        name: 'opacity 0',
        mutate: (node) => {
          node.style.opacity = '0';
        },
        reason: 'opacity-zero',
      },
      {
        name: 'opacity lowered below minimum',
        mutate: (node) => {
          node.style.opacity = '0.05';
        },
        reason: 'opacity-zero',
      },
      {
        name: 'zIndex below 20',
        mutate: (node) => {
          node.style.zIndex = '10';
        },
        reason: 'z-index-lowered',
      },
      {
        name: 'zIndex removed',
        mutate: (node) => {
          delete node.style.zIndex;
        },
        reason: 'z-index-lowered',
      },
      {
        name: 'zIndex auto',
        mutate: (node) => {
          node.style.zIndex = 'auto';
        },
        reason: 'z-index-lowered',
      },
      {
        name: 'pointerEvents changed',
        mutate: (node) => {
          node.style.pointerEvents = 'auto';
        },
        reason: 'pointer-events-changed',
      },
    ];

    for (const testCase of cases) {
      const fixture = createFixture();
      testCase.mutate(fixture.node);
      const observer = fixture.observers[0];
      assert.ok(observer);
      observer.emit([
        {
          type: 'attributes',
          attributeName: 'style',
          target: fixture.node,
        },
      ]);
      assert.equal(fixture.guard.tamperCount, 1, testCase.name);
      assert.equal(
        fixture.guard.lastTamperReason,
        testCase.reason,
        testCase.name,
      );
      assert.equal(fixture.events.length, 1, testCase.name);
      assert.equal(fixture.events[0]?.reason, testCase.reason, testCase.name);
      assert.equal(fixture.pauseCalls.count, 1, testCase.name);

      // Locked after tamper: duplicate mutations must not re-trigger callbacks.
      observer.emit([
        {
          type: 'attributes',
          attributeName: 'style',
          target: fixture.node,
        },
      ]);
      assert.equal(fixture.guard.tamperCount, 1, testCase.name);
      assert.equal(fixture.events.length, 1, testCase.name);
      assert.equal(fixture.pauseCalls.count, 1, testCase.name);
      fixture.guard.destroy();
    }
  });

  it('detects tampering during the drift tick even without observer records', () => {
    const fixture = createFixture({ driftIntervalMs: 1000 });
    fixture.node.style.display = 'none';
    fixture.scheduler.advance(1000);
    assert.equal(fixture.guard.tamperCount, 1);
    assert.equal(fixture.guard.lastTamperReason, 'display-none');
    assert.equal(fixture.events.length, 1);
    assert.equal(fixture.pauseCalls.count, 1);
    assert.equal(fixture.guard.isLocked, true);
    assert.equal(fixture.scheduler.pendingCount, 0);
    fixture.guard.destroy();
  });

  it('can recover the protected layer and resume drifting after a tamper', () => {
    const fixture = createFixture();
    fixture.node.style.opacity = '0';
    assert.equal(fixture.guard.checkIntegrity(), 'opacity-zero');
    assert.equal(fixture.guard.isLocked, true);
    assert.equal(fixture.guard.tamperCount, 1);

    fixture.guard.recover();
    assert.equal(fixture.guard.isLocked, false);
    assert.equal(fixture.node.style.opacity, '0.2');
    assert.equal(fixture.node.style.zIndex, '20');
    assert.equal(fixture.node.style.pointerEvents, 'none');
    assert.equal(fixture.scheduler.pendingCount, 1);
    fixture.scheduler.advance(3000);
    assert.equal(fixture.guard.renderCount, 3);
    fixture.guard.destroy();
  });
});

describe('DynamicWatermarkGuard player integration and cleanup', () => {
  it('auto-pauses UnifiedMediaPlayer when the watermark is tampered with', async () => {
    const driver = new FakePlayerDriver();
    const factory: KernelAdapterFactory = (kernel) =>
      createKernelAdapter(kernel, { driver });
    const player = new UnifiedMediaPlayer({
      platform: 'pc-chromium',
      adapterFactory: factory,
      createUI: false,
    });
    const source: StreamSource = {
      id: 'vod-1',
      url: 'https://cdn.example.com/vod/manifest.mpd',
      mode: 'vod',
      format: 'dash',
    };
    await player.load(source);
    await player.play();
    assert.equal(player.state, 'playing');

    const events: WatermarkTamperEvent[] = [];
    const fixture = createFixture({
      player,
      pauseCallback: undefined,
      onTamperDetected: (event) => {
        events.push(event);
      },
      displayText: 'u-****-1',
    });
    const guard = fixture.guard;
    const observer = fixture.observers[0];
    assert.ok(observer);
    fixture.node.style.opacity = '0';
    observer.emit([
      {
        type: 'attributes',
        attributeName: 'style',
        target: fixture.node,
      },
    ]);
    assert.equal(events.length, 1);
    assert.equal(events[0]?.reason, 'opacity-zero');
    assert.equal(guard.tamperCount, 1);
    await flushAsync();
    await flushAsync();
    assert.equal(player.state, 'paused');
    assert.ok(driver.pauseCalls >= 1);

    guard.destroy();
    player.destroy();
  });

  it('cleans up MutationObserver and timers on destroy()', () => {
    const fixture = createFixture({ driftIntervalMs: 1000 });
    const observer = fixture.observers[0];
    assert.ok(observer);
    assert.equal(fixture.scheduler.pendingCount, 1);
    assert.equal(observer.disconnectCalls, 0);
    const rendersBeforeDestroy = fixture.guard.renderCount;

    fixture.guard.destroy();
    assert.equal(fixture.guard.isDestroyed, true);
    assert.equal(fixture.guard.isLocked, true);
    assert.equal(observer.disconnectCalls, 1);
    assert.equal(fixture.scheduler.pendingCount, 0);

    fixture.scheduler.advance(100000);
    assert.equal(fixture.guard.renderCount, rendersBeforeDestroy);

    fixture.node.style.opacity = '0';
    observer.emit([
      {
        type: 'attributes',
        attributeName: 'style',
        target: fixture.node,
      },
    ]);
    assert.equal(fixture.events.length, 0);
    assert.equal(fixture.pauseCalls.count, 0);
    assert.equal(fixture.guard.tamperCount, 0);

    fixture.guard.destroy();
    assert.equal(observer.disconnectCalls, 1);
  });
});
