import { useEffect, useState } from 'react';

import type { DanmakuItem } from '@/entities/danmaku/api';

interface Props {
  items: DanmakuItem[];
  /** 同屏最多显示多少条，超出丢弃旧的（低优先级）。不传则按视口宽度取默认值 */
  maxVisible?: number;
}

const MOBILE_QUERY = '(max-width: 768px)';
const DESKTOP_LIMIT = 15;
/** 移动端屏幕小、GPU 弱，同屏 8 条足够，别让弹幕把播放器拖卡 */
const MOBILE_LIMIT = 8;

function defaultLimit(): number {
  if (typeof window === 'undefined') return DESKTOP_LIMIT;
  return window.matchMedia(MOBILE_QUERY).matches ? MOBILE_LIMIT : DESKTOP_LIMIT;
}

/**
 * 弹幕层（轻量 DOM 版）。
 *
 * 用 CSS 动画而不是逐帧 rAF 计算：同屏条数控制在个位数到十几条，
 * 浏览器合成器就能跑满帧；等真的需要几百条同屏时再换 Canvas。
 *
 * 两条性能边界：
 *  - 视口 ≤768px 时自动降到 8 条（`MOBILE_LIMIT`）；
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
  const animationPlayState = pageHidden ? 'paused' : 'running';

  return (
    <div
      className="pointer-events-none absolute inset-0 overflow-hidden"
      // 弹幕层与页面其余部分互不影响：布局/绘制隔离，避免整页 reflow
      style={{ contain: 'layout paint' }}
      aria-hidden
    >
      {visible.map((item, index) => {
        const key = item.clientMsgId || String(item.danmakuId) || `${index}`;
        if (item.position === 'TOP' || item.position === 'BOTTOM') {
          return (
            <span
              key={key}
              className={`danmaku-fixed ${item.position === 'TOP' ? 'top-4' : 'bottom-16'}`}
              style={{ color: item.color, animationPlayState }}
            >
              {item.content}
            </span>
          );
        }
        return (
          <span
            key={key}
            className="danmaku-scroll"
            style={{
              top: `${10 + (index % 8) * 9}%`,
              color: item.color,
              // 每条时长略有差异，避免整屏同步移动看起来像闪烁
              animationDuration: `${9 + (index % 4)}s`,
              animationDelay: `${(index % 5) * 0.15}s`,
              animationPlayState,
              willChange: 'transform',
            }}
          >
            {item.content}
          </span>
        );
      })}
    </div>
  );
}
