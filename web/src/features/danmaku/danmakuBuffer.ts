import type { DanmakuItem } from '../../entities/danmaku/api';

export interface DanmakuBufferOptions {
  /** 是否按 minGapMs 做密度闸门（直播开启，点播关闭：点播弹幕要按 timeMs 调度，不能丢） */
  throttle: boolean;
  /** 两条被接受的弹幕之间的最小间隔（毫秒） */
  minGapMs: number;
  /** 弹幕在屏幕上的存活时间（毫秒）；Infinity 表示不按时间淘汰 */
  lifetimeMs: number;
  /** 兜底上限，防止任何情况下无限增长 */
  maxItems: number;
}

interface Entry {
  item: DanmakuItem;
  at: number;
}

/**
 * 弹幕入站缓冲。
 *
 * 作用是把「WebSocket 每条消息一次 setState」改成「按固定频率批量提交」，
 * 同时用密度闸门保证屏幕上不会同时出现几百条：
 *
 * - 直播：约 6 条/秒（移动端 3 条/秒），超出的直接丢弃，而不是塞进来再挤掉旧的；
 * - 点播：不丢（弹幕有自己的 timeMs，交给 `useScheduledDanmaku` 调度），只做批量与上限。
 */
export class DanmakuBuffer {
  private entries: Entry[] = [];

  private lastAcceptedAt = Number.NEGATIVE_INFINITY;

  constructor(private readonly options: DanmakuBufferOptions) {}

  get size(): number {
    return this.entries.length;
  }

  /** 返回 false 表示被密度闸门丢弃；force=true 用于「自己发的弹幕」绕过闸门。 */
  accept(item: DanmakuItem, now: number, force = false): boolean {
    if (!force && this.options.throttle && now - this.lastAcceptedAt < this.options.minGapMs) {
      return false;
    }
    this.lastAcceptedAt = now;
    this.entries.push({ item, at: now });
    this.trim();
    return true;
  }

  /** 用历史弹幕重置缓冲；返回当前应渲染的列表。 */
  reset(items: DanmakuItem[], now: number): DanmakuItem[] {
    this.entries = items.map((item) => ({ item, at: now }));
    this.lastAcceptedAt = Number.NEGATIVE_INFINITY;
    this.trim();
    return this.items();
  }

  /** 取出当前应渲染的列表，并清理超过存活时间的条目。 */
  drain(now: number): DanmakuItem[] {
    this.prune(now);
    return this.items();
  }

  private trim(): void {
    const overflow = this.entries.length - this.options.maxItems;
    if (overflow > 0) {
      this.entries.splice(0, overflow);
    }
  }

  private prune(now: number): void {
    if (!Number.isFinite(this.options.lifetimeMs)) return;
    this.entries = this.entries.filter((entry) => now - entry.at < this.options.lifetimeMs);
  }

  private items(): DanmakuItem[] {
    return this.entries.map((entry) => entry.item);
  }
}
