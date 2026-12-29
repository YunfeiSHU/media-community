import { randomToken } from '../utils/misc.ts';
import type { QoeReportEvent } from './api.ts';

export type Sample = {
  event: QoeReportEvent;
  status: 'pending' | 'accepted' | 'failed' | 'local';
};
export const QOE_KEY = 'portal.playbackQoe.v1';
export const QOE_CHANGE = 'portal-qoe-change';

let memory: Sample[] = [];
let useMemory = false;
export function readSamples(): Sample[] {
  if (useMemory) return memory;
  try {
    const rows: Sample[] = JSON.parse(localStorage.getItem(QOE_KEY) ?? '[]');
    return rows.filter(row => typeof row?.event?.session_id === 'string'
      && typeof row.event.resource_id === 'string' && Number.isFinite(row.event.timestamp_ms));
  } catch { return memory; }
}

export function saveSample(sample: Sample) {
  memory = [sample, ...readSamples().filter(row => row.event.session_id !== sample.event.session_id)]
    .sort((a,b) => b.event.timestamp_ms - a.event.timestamp_ms).slice(0, 50);
  try { localStorage.setItem(QOE_KEY, JSON.stringify(memory)); } catch { useMemory = true; }
  window.dispatchEvent(new Event(QOE_CHANGE));
}

// One observation per source. Waiting during startup, pauses and seeking is excluded.
export function observePlayback(video: HTMLVideoElement, resource: string, provider: string,
  finish: (event: QoeReportEvent) => void, now = () => performance.now(),
  onInterval?: (event: QoeReportEvent) => void) {
  const session = randomToken('qoe');
  let sequence = 0;
  let running = false;
  let cursor = now();
  let played = 0;
  let stalled = 0;
  let intervalCount = 0;
  let sentFirst = false;
  let timer: ReturnType<typeof setInterval> | undefined;
  const advance = () => {
    const t = now();
    const delta = Math.max(0, t - cursor);
    cursor = t;
    if (!running || delta > 60000) return;
    if (waiting !== null) stalled += delta;
    else played += delta;
  };
  const flush = () => {
    if (!onInterval) return;
    advance();
    const error = video.error?.code ?? 0;
    if (!played && !stalled && !error && (first === null || sentFirst)) return;
    onInterval({
      kind: 'interval', event_id: session + '-' + (++sequence), session_id: session,
      resource_id: resource, cdn_provider: provider, region: '', isp: '', user_uid: '',
      player_kernel: '', codec: '', switched_cdn: false,
      ttff_ms: !sentFirst && first !== null && start !== null ? Math.round(first - start) : 0,
      play_ms: Math.round(played), stall_duration_ms: Math.round(stalled),
      stall_count: intervalCount, timestamp_ms: Date.now(), error_code: error,
    });
    sentFirst ||= first !== null;
    played = stalled = intervalCount = 0;
  };
  let start: number | null = null;
  let first: number | null = null;
  let waiting: number | null = null;
  let stalls = 0;
  let duration = 0;
  let done = false;
  let seeking = false;
  const play = () => { start ??= now(); };
  const closeWait = () => {
    if (waiting === null) return;
    duration += now() - waiting;
    waiting = null;
  };
  const playing = () => {
    advance();
    running = true;
    if (onInterval && !timer && !done) timer = setInterval(flush, 10000);
    play();
    first ??= now();
    closeWait();
    seeking = false;
  };
  const wait = () => {
    if (first === null || waiting !== null || video.paused || video.seeking || seeking) return;
    advance();
    intervalCount++;
    waiting = now();
    stalls++;
  };
  const pause = () => { advance(); running = false; closeWait(); };
  const seek = () => { pause(); seeking = true; };
  const end = () => {
    if (done) return;
    done = true;
    clearInterval(timer);
    flush();
    closeWait();
    const error = video.error?.code ?? 0;
    if (first === null && !error) return;
    finish({
      session_id: session, resource_id: resource, cdn_provider: provider,
      user_uid: '', region: '', isp: '', player_kernel: '', codec: '',
      ttff_ms: first === null || start === null ? 0 : Math.round(first - start),
      stall_count: stalls, stall_duration_ms: Math.round(duration),
      error_code: error, switched_cdn: false, timestamp_ms: Date.now(),
    });
  };
  const handlers = { play, playing, waiting: wait, pause, seeking: seek, ended: end, error: end };
  for (const [name, fn] of Object.entries(handlers)) video.addEventListener(name, fn);
  return () => {
    for (const [name, fn] of Object.entries(handlers)) video.removeEventListener(name, fn);
    end();
  };
}
