/**
 * Portal QoE playback observer wrapper.
 *
 * Delegates interval observation (10s incremental heartbeats + pause/seek/startup
 * exclusion) to `@media/player-sdk`'s single-source `observePlayback` and keeps
 * only browser `localStorage` sample history in Portal (REQ-12.3).
 */

import {
  observePlayback as sdkObservePlayback,
  type PlaybackQoeVideoLike,
  type QoeWireEvent,
} from '../../../../packages/player-sdk/src/qoe-reporter.ts';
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
    return rows.filter(
      (row) =>
        typeof row?.event?.session_id === 'string' &&
        typeof row.event.resource_id === 'string' &&
        Number.isFinite(row.event.timestamp_ms),
    );
  } catch {
    return memory;
  }
}

export function saveSample(sample: Sample): void {
  memory = [
    sample,
    ...readSamples().filter((row) => row.event.session_id !== sample.event.session_id),
  ]
    .sort((a, b) => b.event.timestamp_ms - a.event.timestamp_ms)
    .slice(0, 50);
  try {
    localStorage.setItem(QOE_KEY, JSON.stringify(memory));
  } catch {
    useMemory = true;
  }
  window.dispatchEvent(new Event(QOE_CHANGE));
}

export function observePlayback(
  video: HTMLVideoElement | PlaybackQoeVideoLike,
  resource: string,
  provider: string,
  finish: (event: QoeReportEvent) => void,
  now?: () => number,
  onInterval?: (event: QoeReportEvent) => void,
): () => void {
  return sdkObservePlayback(
    video,
    resource,
    provider,
    (event: QoeWireEvent) => finish(event as QoeReportEvent),
    now,
    onInterval
      ? (event: QoeWireEvent) => onInterval(event as QoeReportEvent)
      : undefined,
  );
}
