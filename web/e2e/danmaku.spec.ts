import { expect, test } from '@playwright/test';

import type { DanmakuItem } from '../src/entities/danmaku/api';
import { DanmakuBuffer } from '../src/features/danmaku/danmakuBuffer';
import { DANMAKU_LANES, laneOf } from '../src/features/danmaku/lane';

function item(id: number): DanmakuItem {
  return {
    danmakuId: id,
    clientMsgId: `c-${id}`,
    content: `弹幕 ${id}`,
    uid: '1001',
    nickname: '演示用户',
    color: '#ffffff',
    position: 'SCROLL',
    timeMs: 0,
    sentAt: null,
  };
}

test.describe('弹幕入站缓冲', () => {
  test('密度闸门：1000 条/秒只放行个位数，且都保留在缓冲里', () => {
    const buffer = new DanmakuBuffer({
      throttle: true,
      minGapMs: 160,
      lifetimeMs: 10_000,
      maxItems: 60,
    });

    let accepted = 0;
    for (let ms = 0; ms < 1000; ms += 1) {
      if (buffer.accept(item(ms), ms)) accepted += 1;
    }

    // 0, 160, 320, ... → 约 7 条；关键是远小于 1000
    expect(accepted).toBeGreaterThanOrEqual(6);
    expect(accepted).toBeLessThanOrEqual(7);
    expect(buffer.drain(999)).toHaveLength(accepted);
  });

  test('寿命淘汰：超过 10s 的弹幕在 drain 时清掉', () => {
    const buffer = new DanmakuBuffer({
      throttle: false,
      minGapMs: 0,
      lifetimeMs: 10_000,
      maxItems: 60,
    });

    buffer.accept(item(1), 0);
    expect(buffer.drain(9_999)).toHaveLength(1);
    expect(buffer.drain(10_000)).toHaveLength(0);
  });

  test('上限兜底：超出 maxItems 时丢最旧的，不无限增长', () => {
    const buffer = new DanmakuBuffer({
      throttle: false,
      minGapMs: 0,
      lifetimeMs: Number.POSITIVE_INFINITY,
      maxItems: 60,
    });

    for (let id = 0; id < 500; id += 1) {
      buffer.accept(item(id), 0);
    }

    const drained = buffer.drain(0);
    expect(drained).toHaveLength(60);
    // 保留最后 60 条（440..499）
    expect(drained[0].danmakuId).toBe(440);
    expect(drained[drained.length - 1].danmakuId).toBe(499);
  });

  test('自己的弹幕可以绕过密度闸门', () => {
    const buffer = new DanmakuBuffer({
      throttle: true,
      minGapMs: 160,
      lifetimeMs: 10_000,
      maxItems: 60,
    });

    expect(buffer.accept(item(1), 0)).toBe(true);
    // 50ms 后别人发的会被丢，自己发的必须保留
    expect(buffer.accept(item(2), 50)).toBe(false);
    expect(buffer.accept(item(3), 50, true)).toBe(true);
    expect(buffer.drain(50).map((entry) => entry.danmakuId)).toEqual([1, 3]);
  });

  test('点播不节流：全部保留，交给 timeMs 调度', () => {
    const buffer = new DanmakuBuffer({
      throttle: false,
      minGapMs: 0,
      lifetimeMs: Number.POSITIVE_INFINITY,
      maxItems: 500,
    });

    for (let id = 0; id < 200; id += 1) {
      buffer.accept(item(id), id);
    }

    expect(buffer.drain(200)).toHaveLength(200);
  });
});

test.describe('弹幕轨道', () => {
  test('同一条弹幕的轨道稳定，列表裁剪不会跳轨', () => {
    const danmaku = item(42);
    expect(laneOf(danmaku)).toBe(laneOf(danmaku));
  });

  test('轨道值落在 0..LANES-1 且不是全部挤在一起', () => {
    const lanes = new Set<number>();
    for (let id = 0; id < 200; id += 1) {
      const lane = laneOf(item(id));
      expect(lane).toBeGreaterThanOrEqual(0);
      expect(lane).toBeLessThan(DANMAKU_LANES);
      lanes.add(lane);
    }
    // 正常哈希应铺满全部 8 条轨道
    expect(lanes.size).toBe(DANMAKU_LANES);
  });
});
