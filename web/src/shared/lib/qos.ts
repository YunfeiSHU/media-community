export type QoSKind = 'vod' | 'live';
export type QoSProtocol = 'hls' | 'flv' | 'native';

export interface PlayerQoSHandle {
  dispose: () => void;
}

/**
 * 绑定 HTMLVideoElement 生命周期，采集真实首帧耗时（TTFF）与播放期卡顿次数/时长，
 * 并在页面卸载或切换清晰度时通过 sendBeacon / keepalive 非阻塞上报。
 */
export function attachPlayerQoS(
  el: HTMLVideoElement,
  kind: QoSKind,
  protocol: QoSProtocol,
  targetId?: string,
): PlayerQoSHandle {
  if (import.meta.env.VITE_QOS_ENABLED === 'false') {
    return { dispose: () => {} };
  }

  const startedAt = performance.now();
  let ttffMs = 0;
  let firstPlayingSeen = false;
  let stallStartedAt: number | null = null;
  let rebufferCount = 0;
  let stallMs = 0;
  let flushed = false;

  const onPlaying = () => {
    const now = performance.now();
    if (!firstPlayingSeen) {
      firstPlayingSeen = true;
      ttffMs = Math.max(1, Math.round(now - startedAt));
      return;
    }
    if (stallStartedAt !== null) {
      stallMs += Math.max(0, Math.round(now - stallStartedAt));
      stallStartedAt = null;
    }
  };

  const onWaiting = () => {
    if (!firstPlayingSeen) return;
    if (stallStartedAt === null) {
      rebufferCount += 1;
      stallStartedAt = performance.now();
    }
  };

  el.addEventListener('playing', onPlaying);
  el.addEventListener('waiting', onWaiting);

  const flush = () => {
    if (flushed) return;
    flushed = true;
    if (stallStartedAt !== null) {
      stallMs += Math.max(0, Math.round(performance.now() - stallStartedAt));
      stallStartedAt = null;
    }
    if (ttffMs <= 0 && rebufferCount === 0) return;

    const apiBase = (import.meta.env.VITE_API_BASE || '/api/v1').replace(/\/+$/, '');
    const endpoint = `${apiBase}/${kind === 'live' ? 'live' : 'videos'}/qos`;
    const body = JSON.stringify({
      kind,
      targetId: targetId ?? '',
      protocol,
      ttffMs,
      rebufferCount,
      stallMs,
    });

    try {
      if (typeof navigator.sendBeacon === 'function') {
        const blob = new Blob([body], { type: 'application/json' });
        if (navigator.sendBeacon(endpoint, blob)) return;
      }
      void fetch(endpoint, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body,
        keepalive: true,
      }).catch(() => {});
    } catch {
      // QoS 上报绝不干扰正常播放体验
    }
  };

  return {
    dispose: () => {
      el.removeEventListener('playing', onPlaying);
      el.removeEventListener('waiting', onWaiting);
      flush();
    },
  };
}
