import { memo, useEffect, useState } from 'react';

import type { DanmakuItem } from '@/entities/danmaku/api';
import { hashDanmaku, laneOf } from '@/features/danmaku/lane';

interface Props {
  items: DanmakuItem[];
  /** 同屏最多显示多少条，超出丢弃旧的（低优先级）。不传则按视口宽度取默认值 */
  maxVisible?: number;
}

const MOBILE_QUERY = '(max-width: 768px)';
/** 直播约 6 条/秒、存活 10s → 60 条；留足余量，避免把正在滚的弹幕切掉 */
const DESKTOP_LIMIT = 60;
/** 移动端约 3 条/秒、存活 10s → 30 条 */
const MOBILE_LIMIT = 30;

function defaultLimit(): number {
  if (typeof window === 'undefined') return DESKTOP_LIMIT;
  return window.matchMedia(MOBILE_QUERY).matches ? MOBILE_LIMIT : DESKTOP_LIMIT;
}

interface SpanProps {
  item: DanmakuItem;
  paused: boolean;
}

/**
 * 单条弹幕。memo 之后，父级因 status / 错误提示重渲染时，已经在屏幕上的节点不会重新 reconcile。
 *
 * 轨道、动画时长、延迟都由「内容键哈希」决定，而不是数组下标：
 * 列表裁剪时下标会整体前移，用下标会导致整屏弹幕上下跳轨、动画时长突然改变。
 */
const DanmakuSpan = memo(function DanmakuSpan({ item, paused }: SpanProps) {
  const animationPlayState = paused ? 'paused' : 'running';

  if (item.position === 'TOP' || item.position === 'BOTTOM') {
    return (
      <span
        className={`danmaku-fixed ${item.position === 'TOP' ? 'top-4' : 'bottom-16'}`}
        style={{ color: item.color, animationPlayState }}
      >
        {item.content}
      </span>
    );
  }

  const seed = hashDanmaku(item);
  return (
    <span
      className="danmaku-scroll"
      style={{
        top: `${10 + laneOf(item) * 9}%`,
        color: item.color,
        // 每条时长/延迟略有差异，避免整屏同步移动看起来像闪烁；
        // 8–10s 与 useDanmaku 的 10s 存活时间对齐，避免动画没跑完就被淘汰
        animationDuration: `${8 + (seed % 3)}s`,
        animationDelay: `${(seed % 5) * 0.15}s`,
        animationPlayState,
      }}
    >
      {item.content}
    </span>
  );
});

/**
 * 弹幕层（轻量 DOM 版）。
 *
 * 入站节流与批量提交在 `useDanmaku` 里完成（约 10 次 render/秒），这里只负责渲染
 * 当前存活的弹幕：桌面最多 60 条、移动端 30 条，CSS 动画交给合成器。
 * 等真的需要几百上千条同屏时再换 Canvas。
 *
 * 两条性能边界：
 *  - 视口 ≤768px 时自动降到 30 条（`MOBILE_LIMIT`）；
 *  - 页面切到后台时暂停动画（`visibilitychange`），不再白白合成。
 */
export function DanmakuLayer({ items, maxVisible }: Props) {
  const [limit, setLimit] = useState(() => maxVisible ?? defaultLimit());
  const [pageHidden, setPageHidden] = useState(
    () => typeof document !== 'undefined' && document.hidden,
  );

  useEffect(() => {
    if (maxVisible) {
      setLimit(maxVisible);
      return;
    }
    const query = window.matchMedia(MOBILE_QUERY);
    const sync = () => setLimit(query.matches ? MOBILE_LIMIT : DESKTOP_LIMIT);
    sync();
    query.addEventListener('change', sync);
    return () => query.removeEventListener('change', sync);
  }, [maxVisible]);

  useEffect(() => {
    const sync = () => setPageHidden(document.hidden);
    document.addEventListener('visibilitychange', sync);
    return () => document.removeEventListener('visibilitychange', sync);
  }, []);

  const visible = items.slice(-limit);

  return (
    <div
      className="pointer-events-none absolute inset-0 overflow-hidden"
      // 弹幕层与页面其余部分互不影响：布局/绘制隔离，避免整页 reflow
      style={{ contain: 'layout paint' }}
      aria-hidden
    >
      {visible.map((item, index) => (
        <DanmakuSpan
          key={item.clientMsgId || (item.danmakuId ? `id:${item.danmakuId}` : `idx:${index}`)}
          item={item}
          paused={pageHidden}
        />
      ))}
    </div>
  );
}
