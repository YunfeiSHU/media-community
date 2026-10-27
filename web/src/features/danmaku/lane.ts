import type { DanmakuItem } from '../../entities/danmaku/api';

/** 滚动弹幕的默认轨道数（8 行，与 `top: 10 + lane * 9%` 对应）。 */
export const DANMAKU_LANES = 8;

/**
 * 稳定哈希：同一条弹幕在多次 render、列表裁剪后得到的值不变。
 *
 * 之前轨道用数组下标（`index % 8`），一旦最早一条被移除，所有条目的 top 都会跳一行；
 * 改成按内容键哈希后，弹幕粘在自己的轨道上，列表怎么变都不会上下跳。
 */
export function hashDanmaku(item: DanmakuItem): number {
  const key =
    item.clientMsgId ||
    (item.danmakuId ? `id:${item.danmakuId}` : item.content);

  let hash = 0;
  for (let index = 0; index < key.length; index += 1) {
    hash = (Math.imul(31, hash) + key.charCodeAt(index)) | 0;
  }
  return Math.abs(hash);
}

export function laneOf(item: DanmakuItem, lanes = DANMAKU_LANES): number {
  return hashDanmaku(item) % lanes;
}
