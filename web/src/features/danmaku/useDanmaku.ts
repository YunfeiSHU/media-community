import { useCallback, useEffect, useRef, useState } from 'react';
import { fetchRoomHistory, fetchVideoHistory, type DanmakuItem } from '@/entities/danmaku/api';
import { useAuthStore } from '@/features/auth/store';
import { DanmakuSocket, type SocketStatus } from '@/shared/ws/DanmakuSocket';
import { DanmakuBuffer, type DanmakuBufferOptions } from './danmakuBuffer';

/** 点播最多保留的历史条数（要覆盖整个播放进度，不能按存活时间丢） */
const VOD_MAX_ITEMS = 500;
/** 批量提交间隔：入站再快也只有 ~10 次 render/秒 */
const FLUSH_MS = 100;
/** 直播弹幕在屏幕上的存活时间，与 DanmakuLayer 的 CSS 动画时长对齐 */
const LIVE_LIFETIME_MS = 10_000;

/**
 * 直播弹幕的密度预算：约 6 条/秒（移动端 3 条/秒），最多 60 / 30 条同屏。
 *
 * 超出的消息直接在入口丢弃，而不是“先塞进数组再挤掉旧的”——后者会把正在滚动的
 * 弹幕从屏幕中间删掉（看起来像闪一下就没了），也会让 DOM 节点数随流量无限增长。
 */
function liveBufferOptions(): DanmakuBufferOptions {
  const compact =
    typeof window !== 'undefined' && window.matchMedia('(max-width: 768px)').matches;
  return compact
    ? { throttle: true, minGapMs: 340, lifetimeMs: LIVE_LIFETIME_MS, maxItems: 30 }
    : { throttle: true, minGapMs: 170, lifetimeMs: LIVE_LIFETIME_MS, maxItems: 60 };
}

const VOD_BUFFER_OPTIONS: DanmakuBufferOptions = {
  throttle: false,
  minGapMs: 0,
  lifetimeMs: Number.POSITIVE_INFINITY,
  maxItems: VOD_MAX_ITEMS,
};

export interface DanmakuError {
  code: number;
  message: string;
  retryAfterMs?: number;
}

/** 弹幕目标：直播房间与点播视频二选一。 */
export interface DanmakuTarget {
  roomId?: string;
  videoId?: string;
}

export interface SendOptions {
  timeMs?: number;
  color?: string;
  position?: 'SCROLL' | 'TOP' | 'BOTTOM';
}

function payloadToItem(data: Record<string, unknown>): DanmakuItem | null {
  const content = typeof data.content === 'string' ? data.content : '';
  if (!content) return null;
  return {
    danmakuId: Number(data.danmakuId ?? 0),
    clientMsgId: String(data.clientMsgId ?? ''),
    content,
    uid: String(data.uid ?? ''),
    nickname: String(data.nickname ?? ''),
    color: typeof data.color === 'string' ? data.color : '#ffffff',
    position: (data.position as DanmakuItem['position']) ?? 'SCROLL',
    timeMs: Number(data.timeMs ?? 0),
    sentAt: null,
  };
}

/**
 * 弹幕连接：先拉历史，再连 WS；断线重连由 DanmakuSocket 负责。
 *
 * 直播和点播共用同一套协议，区别只有：
 * - 历史接口：/rooms/:id/history vs /videos/:id/history
 * - 发送时点播要带 timeMs（对齐播放进度）
 */
export function useDanmaku(target: DanmakuTarget, enabled = true) {
  const user = useAuthStore((state) => state.user);
  const [items, setItems] = useState<DanmakuItem[]>([]);
  const [status, setStatus] = useState<SocketStatus>('closed');
  const [detail, setDetail] = useState<string | null>(null);
  const [error, setError] = useState<DanmakuError | null>(null);
  const [systemMessage, setSystemMessage] = useState<string | null>(null);
  const [onlineCount, setOnlineCount] = useState<number | null>(null);

  const socketRef = useRef<DanmakuSocket | null>(null);
  const flushTimerRef = useRef<number | null>(null);
  const roomId = target.roomId ?? '';
  const videoId = target.videoId ?? '';
  const targetKey = roomId || videoId;

  useEffect(() => {
    if (!targetKey || !enabled) return;

    let disposed = false;
    setItems([]);
    setError(null);

    // 入站先写缓冲，100ms 合并提交一次；直播还带密度闸门，点播只批量不丢
    const buffer = new DanmakuBuffer(roomId ? liveBufferOptions() : VOD_BUFFER_OPTIONS);

    const flush = () => {
      flushTimerRef.current = null;
      setItems(buffer.drain(performance.now()));
    };

    const scheduleFlush = () => {
      if (flushTimerRef.current !== null) return;
      flushTimerRef.current = window.setTimeout(flush, FLUSH_MS);
    };

    // 历史先到，避免进房/进播放页后空白几秒
    const historyPromise = roomId
      ? fetchRoomHistory(roomId, 50)
      : fetchVideoHistory(videoId, 200);
    void historyPromise
      .then((history) => {
        if (disposed) return;
        // 历史在前、实时在后；WS 若先到几条也不会被历史覆盖掉
        const now = performance.now();
        const pending = buffer.drain(now);
        setItems(buffer.reset([...history, ...pending], now));
      })
      .catch(() => {
        // 历史失败不影响实时弹幕
      });

    const socket = new DanmakuSocket(
      {
        roomId: roomId || undefined,
        videoId: videoId || undefined,
        uid: user?.uid,
        nickname: user?.nickname,
      },
      (frame) => {
        if (frame.type === 'welcome' && !Array.isArray(frame.data)) {
          const cnt = Number(frame.data.onlineCount);
          if (Number.isFinite(cnt) && cnt >= 0) setOnlineCount(cnt);
          return;
        }
        if (frame.type === 'danmaku' && !Array.isArray(frame.data)) {
          const item = payloadToItem(frame.data);
          if (!item) return;
          // 自己发的弹幕必须看到：绕过密度闸门；别人的超密消息直接丢
          const mine = user?.uid ? item.uid === user.uid : false;
          if (!buffer.accept(item, performance.now(), mine)) return;
          scheduleFlush();
          return;
        }
        if (frame.type === 'danmaku_batch' && Array.isArray(frame.data)) {
          let accepted = false;
          const now = performance.now();
          for (const rawItem of frame.data) {
            const item = payloadToItem(rawItem);
            if (!item) continue;
            const mine = user?.uid ? item.uid === user.uid : false;
            if (buffer.accept(item, now, mine)) accepted = true;
          }
          if (accepted) scheduleFlush();
          return;
        }
        if (frame.type === 'system' && !Array.isArray(frame.data)) {
          const data = frame.data as Record<string, unknown>;
          if (data.event === 'ROOM_STATS') {
            const cnt = Number(data.onlineCount);
            if (Number.isFinite(cnt) && cnt >= 0) setOnlineCount(cnt);
          }
          const message = String(data.message ?? '');
          if (message) setSystemMessage(message);
          return;
        }
        if (frame.type === 'error' && !Array.isArray(frame.data)) {
          const data = frame.data as Record<string, unknown>;
          setError({
            code: Number(data.code ?? 0),
            message: String(data.message ?? '发送失败'),
            retryAfterMs: data.retryAfterMs ? Number(data.retryAfterMs) : undefined,
          });
        }
      },
      (next, reason) => {
        setStatus(next);
        setDetail(reason ?? null);
      },
    );

    socketRef.current = socket;
    socket.connect();

    return () => {
      disposed = true;
      socket.close();
      socketRef.current = null;
      if (flushTimerRef.current !== null) {
        window.clearTimeout(flushTimerRef.current);
        flushTimerRef.current = null;
      }
    };
  }, [roomId, videoId, targetKey, enabled, user?.uid, user?.nickname]);

  const send = useCallback((content: string, options: SendOptions = {}) => {
    const trimmed = content.trim();
    if (!trimmed) return;
    setError(null);
    try {
      socketRef.current?.send(
        trimmed,
        options.color ?? '#FFFFFF',
        options.position ?? 'SCROLL',
        Math.max(0, Math.round(options.timeMs ?? 0)),
      );
    } catch (sendError) {
      setError({ code: 0, message: (sendError as Error).message });
    }
  }, []);

  return { items, status, detail, error, systemMessage, onlineCount, send, clearError: () => setError(null) };
}
