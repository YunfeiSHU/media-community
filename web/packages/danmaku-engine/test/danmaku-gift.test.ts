import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import {
  CanvasDanmakuEngine,
  DANMAKU_AREA_RATIO_MAX,
  DANMAKU_AREA_RATIO_MIN,
  DANMAKU_DEFAULT_COLOR,
  DANMAKU_DEFAULT_PENDING_LIMIT,
  DANMAKU_LAYER_STYLE,
  DANMAKU_STROKE_COLOR,
  DANMAKU_Z_INDEX,
  GIFT_ACCENT_COLOR,
  GIFT_EFFECT_STYLE,
  GIFT_EFFECT_Z_INDEX,
  GIFT_SECONDARY_ACCENT_COLOR,
  GIFT_TABULAR_NUMS,
  GiftEffectQueue,
} from '../src/index.ts';
import type {
  CanvasRenderingContextLike,
  CanvasTextMetricsLike,
  GiftEffectEntry,
} from '../src/index.ts';

function at<T>(items: readonly T[], index: number): T {
  const value = items[index];
  if (value === undefined) {
    throw new Error(`Missing item at index ${index}`);
  }
  return value;
}

interface FillTextCall {
  text: string;
  x: number;
  y: number;
  color: string;
  alpha: number;
  font: string;
}

interface StrokeTextCall {
  text: string;
  x: number;
  y: number;
  color: string;
  lineWidth: number;
  font: string;
}

interface ClearRectCall {
  x: number;
  y: number;
  width: number;
  height: number;
}

class FakeCanvasContext implements CanvasRenderingContextLike {
  font: string = '';
  fillStyle: string = '';
  strokeStyle: string = '';
  globalAlpha: number = 1;
  lineWidth: number = 1;
  textBaseline: string = 'alphabetic';
  saveCalls: number = 0;
  restoreCalls: number = 0;
  clearRects: ClearRectCall[] = [];
  fillCalls: FillTextCall[] = [];
  strokeCalls: StrokeTextCall[] = [];
  private readonly widths: Map<string, number> = new Map();

  setWidth(text: string, width: number): void {
    this.widths.set(text, width);
  }

  measureText(text: string): CanvasTextMetricsLike {
    return { width: this.widths.get(text) ?? text.length * 12 };
  }

  clearRect(x: number, y: number, width: number, height: number): void {
    this.clearRects.push({ x, y, width, height });
  }

  fillText(text: string, x: number, y: number): void {
    this.fillCalls.push({
      text,
      x,
      y,
      color: this.fillStyle,
      alpha: this.globalAlpha,
      font: this.font,
    });
  }

  strokeText(text: string, x: number, y: number): void {
    this.strokeCalls.push({
      text,
      x,
      y,
      color: this.strokeStyle,
      lineWidth: this.lineWidth,
      font: this.font,
    });
  }

  save(): void {
    this.saveCalls += 1;
  }

  restore(): void {
    this.restoreCalls += 1;
  }
}

describe('CanvasDanmakuEngine', () => {
  it('exports z-30 layer constants aligned with docs/07-ui-design-spec.md', () => {
    assert.equal(DANMAKU_Z_INDEX, 30);
    assert.equal(DANMAKU_LAYER_STYLE.zIndex, 30);
    assert.equal(DANMAKU_LAYER_STYLE.pointerEvents, 'none');
    assert.equal(DANMAKU_LAYER_STYLE.defaultColor, '#F8FAFC');
    assert.equal(DANMAKU_DEFAULT_COLOR, '#F8FAFC');
    assert.equal(DANMAKU_AREA_RATIO_MIN, 0.35);
    assert.equal(DANMAKU_AREA_RATIO_MAX, 0.5);
    assert.equal(DANMAKU_DEFAULT_PENDING_LIMIT, 200);

    const context = new FakeCanvasContext();
    const engine = new CanvasDanmakuEngine({ context, width: 1000, height: 400, fontSize: 20 });
    const stats = engine.getStats();
    assert.equal(stats.areaRatio, 0.35);
    assert.equal(stats.trackCount, 4); // floor(400 * 0.35 / 30)
    assert.equal(stats.pendingLimit, 200);
    assert.equal(stats.activeCount, 0);
  });

  it('clamps areaRatio to 0.35~0.50 and recalculates tracks on resize', () => {
    const high = new CanvasDanmakuEngine({
      context: new FakeCanvasContext(),
      width: 800,
      height: 400,
      fontSize: 20,
      areaRatio: 0.9,
    });
    assert.equal(high.getStats().areaRatio, DANMAKU_AREA_RATIO_MAX);
    assert.equal(high.getStats().trackCount, 6); // floor(400 * 0.5 / 30)

    const low = new CanvasDanmakuEngine({
      context: new FakeCanvasContext(),
      width: 800,
      height: 400,
      fontSize: 20,
      areaRatio: 0.1,
    });
    assert.equal(low.getStats().areaRatio, DANMAKU_AREA_RATIO_MIN);
    assert.equal(low.getStats().trackCount, 4);

    high.resize(1000, 600);
    assert.equal(high.getStats().width, 1000);
    assert.equal(high.getStats().height, 600);
    assert.equal(high.getStats().trackCount, 10); // floor(600 * 0.5 / 30)
  });

  it('allocates scroll danmaku without horizontal overlap and respects track gap', () => {
    const context = new FakeCanvasContext();
    for (const text of ['m1', 'm2', 'm3', 'm4', 'm5', 'm6']) {
      context.setWidth(text, 48);
    }
    const engine = new CanvasDanmakuEngine({ context, width: 1000, height: 400, fontSize: 20 });
    for (let index = 1; index <= 6; index += 1) {
      assert.equal(engine.enqueue({ text: `m${index}`, speedPxPerMs: 0.2 }), true);
    }
    assert.equal(engine.getStats().pendingCount, 6);

    let stats = engine.step(0);
    assert.equal(stats.activeCount, 4);
    assert.equal(stats.pendingCount, 2);
    const initialTracks = engine
      .getActiveItems()
      .map((item) => item.trackIndex)
      .sort((left, right) => left - right);
    assert.deepEqual(initialTracks, [0, 1, 2, 3]);

    // At 300ms previous right edge = 1000 - 60 + 48 = 988 > 1000 - 24.
    stats = engine.step(300);
    assert.equal(stats.activeCount, 4);
    assert.equal(stats.pendingCount, 2);

    // At 360ms previous right edge = 976 <= 1000 - 24, so two pending items are promoted.
    stats = engine.step(360);
    assert.equal(stats.activeCount, 6);
    assert.equal(stats.pendingCount, 0);
    const active = engine.getActiveItems();
    assert.equal(active.filter((item) => item.trackIndex === 0).length, 2);
    assert.equal(active.filter((item) => item.trackIndex === 1).length, 2);
    for (let track = 0; track < 4; track += 1) {
      const onTrack = active
        .filter((item) => item.trackIndex === track)
        .sort((left, right) => left.x - right.x);
      for (let index = 1; index < onTrack.length; index += 1) {
        const previous = at(onTrack, index - 1);
        const current = at(onTrack, index);
        assert.ok(
          previous.x + previous.width <= current.x,
          `track ${track} overlaps: ${previous.x + previous.width} > ${current.x}`,
        );
      }
    }
  });

  it('blocks a faster scroll danmaku from catching up with a slower one', () => {
    const context = new FakeCanvasContext();
    context.setWidth('slow', 120);
    context.setWidth('fast', 120);
    const engine = new CanvasDanmakuEngine({ context, width: 1000, height: 100, fontSize: 20 });
    assert.equal(engine.getStats().trackCount, 1); // floor(100 * 0.35 / 30)

    assert.equal(engine.enqueue({ text: 'slow', speedPxPerMs: 0.05 }), true);
    engine.step(0);
    assert.equal(engine.enqueue({ text: 'fast', speedPxPerMs: 0.5 }), true);

    // 2880ms: slow right edge = 976 (entered with 24px gap), but fast catches
    // slow's tail in 320ms while slow needs 19520ms to leave the screen.
    let stats = engine.step(2880);
    assert.equal(stats.activeCount, 1);
    assert.equal(stats.pendingCount, 1);
    assert.equal(at(engine.getActiveItems(), 0).text, 'slow');

    // 22400ms: slow leaves the screen, then fast is promoted onto the track.
    stats = engine.step(22400);
    assert.equal(stats.activeCount, 1);
    assert.equal(stats.pendingCount, 0);
    assert.equal(at(engine.getActiveItems(), 0).text, 'fast');
  });

  it('allocates top danmaku on empty tracks and prevents top/scroll overlap', () => {
    const context = new FakeCanvasContext();
    const engine = new CanvasDanmakuEngine({
      context,
      width: 1000,
      height: 180,
      fontSize: 20,
      topDurationMs: 2000,
    });
    assert.equal(engine.getStats().trackCount, 2); // floor(180 * 0.35 / 30)

    engine.enqueue({ text: 'scroll-A', speedPxPerMs: 0.1 });
    engine.step(0);
    assert.equal(at(engine.getActiveItems(), 0).trackIndex, 0);

    engine.enqueue({ text: 'top-B', mode: 'top' });
    engine.step(0);
    engine.enqueue({ text: 'top-C', mode: 'top' });
    engine.step(0);

    let active = engine.getActiveItems();
    assert.equal(active.length, 2);
    const topEntry = at(
      active.filter((item) => item.mode === 'top'),
      0,
    );
    assert.equal(topEntry.trackIndex, 1);
    assert.equal(topEntry.x, (1000 - topEntry.width) / 2);
    assert.equal(engine.getStats().pendingCount, 1);

    const stats = engine.step(2000);
    assert.equal(stats.pendingCount, 0);
    active = engine.getActiveItems();
    const promoted = active.find((item) => item.text === 'top-C');
    assert.ok(promoted);
    assert.equal(promoted?.mode, 'top');
    assert.equal(active.filter((item) => item.mode === 'top').length, 1);
  });

  it('bounds the pending queue at 200 and preserves VIP/paid danmaku on overflow', () => {
    const context = new FakeCanvasContext();
    const engine = new CanvasDanmakuEngine({ context, width: 1000, height: 400, fontSize: 20 });
    assert.equal(engine.getStats().pendingLimit, 200);

    for (let index = 0; index < 205; index += 1) {
      assert.equal(engine.enqueue({ text: `normal-${index}` }), index < 200);
    }
    assert.equal(engine.getStats().pendingCount, 200);
    assert.equal(engine.getStats().droppedCount, 5);

    assert.equal(engine.enqueue({ text: 'vip', isVip: true }), true);
    assert.equal(engine.getStats().pendingCount, 200);
    assert.equal(engine.getStats().droppedCount, 6);

    assert.equal(engine.enqueue({ text: 'paid', isPaid: true }), true);
    assert.equal(engine.getStats().pendingCount, 200);
    assert.equal(engine.getStats().droppedCount, 7);

    assert.equal(engine.enqueue({ text: 'normal-extra' }), false);
    assert.equal(engine.getStats().droppedCount, 8);

    const stats = engine.step(0);
    assert.equal(stats.activeCount, 4);
    assert.equal(stats.pendingCount, 196);
    const activeTexts = engine.getActiveItems().map((item) => item.text);
    assert.ok(activeTexts.includes('paid'));
    assert.ok(activeTexts.includes('vip'));
  });

  it('renders default #F8FAFC, stroke contrast, opacity and font size', () => {
    const context = new FakeCanvasContext();
    const engine = new CanvasDanmakuEngine({ context, width: 1000, height: 400, fontSize: 20 });
    engine.enqueue({ text: 'default-style' });
    engine.enqueue({ text: 'custom-style', color: '#FFFFFF', fontSize: 30, opacity: 0.5, mode: 'top' });
    engine.step(0);

    const fillDefault = context.fillCalls.find((call) => call.text === 'default-style');
    const fillCustom = context.fillCalls.find((call) => call.text === 'custom-style');
    assert.ok(fillDefault);
    assert.ok(fillCustom);
    assert.equal(fillDefault?.color, '#F8FAFC');
    assert.equal(fillDefault?.alpha, 1);
    assert.ok(fillDefault?.font.includes('20px'));
    assert.equal(fillCustom?.color, '#FFFFFF');
    assert.equal(fillCustom?.alpha, 0.5);
    assert.ok(fillCustom?.font.includes('30px'));

    const strokeDefault = context.strokeCalls.find((call) => call.text === 'default-style');
    assert.ok(strokeDefault);
    assert.equal(strokeDefault?.color, DANMAKU_STROKE_COLOR);
    assert.ok((strokeDefault?.lineWidth ?? 0) > 0);
    assert.equal(context.saveCalls, 2);
    assert.equal(context.restoreCalls, 2);
    assert.deepEqual(at(context.clearRects, context.clearRects.length - 1), {
      x: 0,
      y: 0,
      width: 1000,
      height: 400,
    });
    assert.equal(engine.getStats().renderedCount, 2);
  });

  it('supports deterministic pause/resume, clear and destroy', () => {
    const context = new FakeCanvasContext();
    const engine = new CanvasDanmakuEngine({ context, width: 1000, height: 400, fontSize: 20 });
    engine.enqueue({ text: 'paused-item', speedPxPerMs: 0.1 });
    engine.step(0);
    engine.step(100);
    const xAt100 = at(engine.getActiveItems(), 0).x;
    assert.equal(xAt100, 990);

    engine.pause();
    assert.equal(engine.getStats().paused, true);
    engine.step(500);
    assert.equal(at(engine.getActiveItems(), 0).x, xAt100);

    engine.resume();
    assert.equal(engine.getStats().paused, false);
    engine.step(1000); // re-anchors without a time jump
    assert.equal(at(engine.getActiveItems(), 0).x, xAt100);
    engine.step(1100);
    assert.ok(Math.abs(at(engine.getActiveItems(), 0).x - (xAt100 - 10)) < 1e-9);

    engine.enqueue({ text: 'pending-item' });
    const clearCallsBeforeClear = context.clearRects.length;
    engine.clear();
    assert.equal(engine.getStats().activeCount, 0);
    assert.equal(engine.getStats().pendingCount, 0);
    assert.equal(engine.getActiveItems().length, 0);
    assert.equal(context.clearRects.length, clearCallsBeforeClear + 1);

    engine.enqueue({ text: 'pending-before-destroy' });
    assert.equal(engine.getStats().pendingCount, 1);
    const clearCallsBeforeDestroy = context.clearRects.length;
    engine.destroy();
    assert.equal(engine.getStats().destroyed, true);
    assert.equal(engine.getStats().activeCount, 0);
    assert.equal(engine.getStats().pendingCount, 0);
    assert.equal(context.clearRects.length, clearCallsBeforeDestroy + 1);

    assert.equal(engine.enqueue({ text: 'rejected' }), false);
    const clearCallsAfterDestroy = context.clearRects.length;
    engine.step(2000);
    engine.pause();
    engine.resume();
    engine.clear();
    engine.destroy();
    assert.equal(context.clearRects.length, clearCallsAfterDestroy);
  });
});

describe('GiftEffectQueue', () => {
  it('exports z-40 layer style, accent colors and tabularNums marker', () => {
    assert.equal(GIFT_EFFECT_Z_INDEX, 40);
    assert.equal(GIFT_EFFECT_STYLE.zIndex, 40);
    assert.equal(GIFT_EFFECT_STYLE.pointerEvents, 'none');
    assert.equal(GIFT_EFFECT_STYLE.accentColor, '#E11D48');
    assert.equal(GIFT_EFFECT_STYLE.secondaryAccentColor, '#06B6D4');
    assert.equal(GIFT_EFFECT_STYLE.tabularNums, true);
    assert.equal(GIFT_TABULAR_NUMS, true);
    assert.equal(GIFT_ACCENT_COLOR, '#E11D48');
    assert.equal(GIFT_SECONDARY_ACCENT_COLOR, '#06B6D4');
  });

  it('merges combo counts for the same sender and gift within the active window', () => {
    const queue = new GiftEffectQueue({ bannerDurationMs: 4000, comboWindowMs: 3000 });
    const first = queue.enqueue(
      { senderUid: 'u1', senderName: 'Alice', giftId: 'rocket', giftName: '火箭', count: 1 },
      0,
    );
    assert.equal(first.accepted, true);
    assert.equal(first.merged, false);
    assert.equal(first.entry?.comboCount, 1);
    assert.equal(first.entry?.expiresAtMs, 4000);
    assert.equal(first.entry?.accentColor, GIFT_SECONDARY_ACCENT_COLOR);
    assert.equal(queue.getStats().activeBannerCount, 1);

    const second = queue.enqueue(
      { senderUid: 'u1', senderName: 'Alice', giftId: 'rocket', giftName: '火箭', count: 1 },
      1000,
    );
    assert.equal(second.accepted, true);
    assert.equal(second.merged, true);
    assert.equal(second.entry?.id, first.entry?.id);
    assert.equal(second.entry?.comboCount, 2);
    assert.equal(second.entry?.expiresAtMs, 5000);
    assert.equal(queue.getStats().activeBannerCount, 1);
    assert.equal(queue.getStats().comboMergedCount, 1);

    const third = queue.enqueue(
      { senderUid: 'u1', senderName: 'Alice', giftId: 'rocket', giftName: '火箭', count: 3 },
      2000,
    );
    assert.equal(third.merged, true);
    assert.equal(third.entry?.comboCount, 5);
    assert.equal(third.entry?.expiresAtMs, 6000);

    const otherSender = queue.enqueue({ senderUid: 'u2', giftId: 'rocket' }, 2000);
    assert.equal(otherSender.merged, false);
    assert.equal(otherSender.entry?.comboCount, 1);
    const otherGift = queue.enqueue({ senderUid: 'u1', giftId: 'heart' }, 2000);
    assert.equal(otherGift.merged, false);
    assert.equal(otherGift.entry?.comboCount, 1);
    assert.equal(queue.getStats().activeBannerCount, 3);

    queue.step(6000);
    assert.equal(queue.getStats().activeBannerCount, 0);
    const fresh = queue.enqueue({ senderUid: 'u1', giftId: 'rocket' }, 6000);
    assert.equal(fresh.merged, false);
    assert.equal(fresh.entry?.comboCount, 1);

    // Banner is still active at 9500ms, but the 3000ms combo window expired.
    const outsideComboWindow = queue.enqueue({ senderUid: 'u1', giftId: 'rocket' }, 9500);
    assert.equal(outsideComboWindow.merged, false);
    assert.equal(outsideComboWindow.entry?.comboCount, 1);
    assert.equal(queue.getStats().activeBannerCount, 2);
  });

  it('enforces 3 banner slots plus 1 queued fullscreen high-value effect', () => {
    const queue = new GiftEffectQueue({ fullscreenDurationMs: 5000 });
    for (let index = 0; index < 3; index += 1) {
      const result = queue.enqueue({ senderUid: `u${index}`, giftId: 'flower', value: 10 }, 0);
      assert.equal(result.accepted, true);
      assert.equal(result.kind, 'banner');
      assert.equal(result.queued, false);
    }
    assert.equal(queue.getStats().activeBannerCount, 3);

    const overflowBanner = queue.enqueue({ senderUid: 'u9', giftId: 'flower', value: 10 }, 0);
    assert.equal(overflowBanner.accepted, false);
    assert.equal(overflowBanner.reason, 'banner-slots-full');
    assert.equal(queue.getStats().droppedCount, 1);

    const firstFullscreen = queue.enqueue({ senderUid: 'v1', giftId: 'yacht', value: 5000 }, 0);
    assert.equal(firstFullscreen.accepted, true);
    assert.equal(firstFullscreen.kind, 'fullscreen');
    assert.equal(firstFullscreen.entry?.particles, true);
    assert.equal(firstFullscreen.entry?.accentColor, GIFT_ACCENT_COLOR);
    assert.equal(queue.getStats().activeFullscreenCount, 1);

    const queuedFullscreen = queue.enqueue({ senderUid: 'v2', giftId: 'yacht', value: 5000 }, 0);
    assert.equal(queuedFullscreen.accepted, true);
    assert.equal(queuedFullscreen.queued, true);
    assert.equal(queuedFullscreen.entry?.status, 'queued');
    assert.equal(queuedFullscreen.entry?.expiresAtMs, null);
    assert.equal(queue.getStats().pendingFullscreenCount, 1);

    const overflowFullscreen = queue.enqueue({ senderUid: 'v3', giftId: 'yacht', value: 5000 }, 0);
    assert.equal(overflowFullscreen.accepted, false);
    assert.equal(overflowFullscreen.reason, 'fullscreen-queue-full');
    assert.equal(queue.getStats().droppedCount, 2);

    const stats = queue.step(5000);
    assert.equal(stats.activeFullscreenCount, 1);
    assert.equal(stats.pendingFullscreenCount, 0);
    const activeFullscreen = queue.getActiveFullscreen();
    assert.equal(at(activeFullscreen, 0).senderUid, 'v2');
    assert.equal(at(activeFullscreen, 0).status, 'active');
    assert.equal(at(activeFullscreen, 0).expiresAtMs, 10000);
  });

  it('degrades under reducedMotion and effectsEnabled=false', () => {
    const reduced = new GiftEffectQueue({ reducedMotion: true });
    const banner = reduced.enqueue({ senderUid: 'u1', giftId: 'heart' }, 0);
    assert.equal(banner.accepted, true);
    assert.equal(banner.degraded, true);
    assert.equal(banner.entry?.animated, false);
    assert.equal(banner.entry?.staticDisplay, true);
    assert.equal(banner.entry?.particles, false);

    const fullscreen = reduced.enqueue({ senderUid: 'u2', giftId: 'yacht', value: 5000 }, 0);
    assert.equal(fullscreen.accepted, false);
    assert.equal(fullscreen.skipped, true);
    assert.equal(fullscreen.reason, 'reduced-motion');
    assert.equal(reduced.getStats().activeFullscreenCount, 0);
    assert.equal(reduced.getStats().skippedFullscreenCount, 1);
    assert.equal(reduced.getStats().degradedMotion, true);

    const combo = reduced.enqueue({ senderUid: 'u1', giftId: 'heart' }, 500);
    assert.equal(combo.merged, true);
    assert.equal(combo.entry?.comboCount, 2);
    assert.equal(combo.entry?.staticDisplay, true);

    const disabled = new GiftEffectQueue({ effectsEnabled: false });
    const disabledBanner = disabled.enqueue({ senderUid: 'u1', giftId: 'heart' }, 0);
    assert.equal(disabledBanner.accepted, true);
    assert.equal(disabledBanner.entry?.staticDisplay, true);
    assert.equal(disabledBanner.entry?.animated, false);

    const disabledFullscreen = disabled.enqueue(
      { senderUid: 'u2', giftId: 'yacht', value: 5000 },
      0,
    );
    assert.equal(disabledFullscreen.accepted, false);
    assert.equal(disabledFullscreen.reason, 'effects-disabled');
    assert.equal(disabledFullscreen.skipped, true);
    assert.equal(disabled.getStats().activeFullscreenCount, 0);
    assert.equal(disabled.getStats().skippedFullscreenCount, 1);

    const runtime = new GiftEffectQueue();
    const runtimeFullscreen = runtime.enqueue({ senderUid: 'u1', giftId: 'yacht', value: 5000 }, 0);
    assert.equal(runtimeFullscreen.entry?.particles, true);
    runtime.setReducedMotion(true);
    assert.equal(runtime.getStats().degradedMotion, true);
    assert.equal(runtime.getStats().activeFullscreenCount, 0);
    assert.equal(runtime.getStats().skippedFullscreenCount, 1);
    const afterToggle = runtime.enqueue({ senderUid: 'u3', giftId: 'heart' }, 100);
    assert.equal(afterToggle.entry?.staticDisplay, true);
  });

  it('clears and destroys the gift queue safely', () => {
    const queue = new GiftEffectQueue();
    queue.enqueue({ senderUid: 'u1', giftId: 'a' }, 0);
    queue.enqueue({ senderUid: 'u2', giftId: 'b', value: 5000 }, 0);
    queue.enqueue({ senderUid: 'u3', giftId: 'c', value: 5000 }, 0);
    assert.equal(queue.getStats().activeBannerCount, 1);
    assert.equal(queue.getStats().activeFullscreenCount, 1);
    assert.equal(queue.getStats().pendingFullscreenCount, 1);

    queue.clear();
    assert.equal(queue.getStats().activeBannerCount, 0);
    assert.equal(queue.getStats().activeFullscreenCount, 0);
    assert.equal(queue.getStats().pendingFullscreenCount, 0);
    assert.deepEqual(queue.getActiveBanners(), []);

    queue.enqueue({ senderUid: 'u1', giftId: 'a' }, 100);
    queue.destroy();
    assert.equal(queue.getStats().destroyed, true);
    assert.equal(queue.getStats().activeBannerCount, 0);
    const rejected = queue.enqueue({ senderUid: 'u1', giftId: 'a' }, 200);
    assert.equal(rejected.accepted, false);
    assert.equal(rejected.reason, 'destroyed');
    queue.step(300);
    assert.equal(queue.getStats().activeBannerCount, 0);

    const invalid = queue.enqueue({ senderUid: '', giftId: 'x' }, 300);
    assert.equal(invalid.accepted, false);
    assert.equal(invalid.reason, 'destroyed');

    const fresh = new GiftEffectQueue();
    const invalidFresh = fresh.enqueue({ senderUid: '', giftId: 'x' }, 0);
    assert.equal(invalidFresh.accepted, false);
    assert.equal(invalidFresh.reason, 'invalid');
    const invalidEntry: GiftEffectEntry | null = invalidFresh.entry;
    assert.equal(invalidEntry, null);
  });
});
