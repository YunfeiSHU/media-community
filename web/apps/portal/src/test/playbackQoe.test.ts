import { test } from 'node:test';
import assert from 'node:assert/strict';
import { observePlayback } from '../lib/playbackQoe.ts';
import type { QoeReportEvent } from '../lib/api.ts';

function fixture() {
  const video = Object.assign(new EventTarget(), { paused: false, seeking: false, error: { code: 0 } });
  let time = 0;
  const events: QoeReportEvent[] = [];
  const stop = observePlayback(video as unknown as HTMLVideoElement, 'vod:test', 'minio',
    event => events.push(event), () => time);
  const emit = (name: string, at: number) => {
    time = at;
    video.dispatchEvent(new Event(name));
  };
  return { video, emit, stop, events };
}

test('QoE excludes startup, repeated waiting, paused and seeking events', () => {
  const { video, emit, stop, events } = fixture();
  emit('play', 0);
  emit('waiting', 5);
  emit('playing', 120);
  emit('waiting', 200);
  emit('waiting', 210);
  emit('playing', 300);
  emit('seeking', 400);
  emit('waiting', 420);
  emit('playing', 500);
  video.paused = true;
  emit('waiting', 600);
  emit('ended', 800);
  stop();
  assert.equal(events.length, 1);
  assert.equal(events[0]?.ttff_ms, 120);
  assert.equal(events[0]?.stall_count, 1);
  assert.equal(events[0]?.stall_duration_ms, 100);
});

test('QoE ignores abandoned startup and records actual media failures once', () => {
  const first = fixture();
  first.emit('play', 0);
  first.stop();
  assert.equal(first.events.length, 0);
  const { video, emit, events, stop } = fixture();
  video.error.code = 3;
  emit('error', 30);
  stop();
  assert.equal(events.length, 1);
  assert.equal(events[0]?.error_code, 3);
});

test('QoE closes a pending stall on pause and detaches listeners', () => {
  const { emit, events, stop } = fixture();
  emit('play', 0);
  emit('playing', 25);
  emit('waiting', 30);
  emit('pause', 45);
  stop();
  emit('ended', 600);
  assert.equal(events.length, 1);
  assert.equal(events[0]?.stall_duration_ms, 15);
});

test('QoE interval boundaries split duration but count a single stall once', t => {
  t.mock.timers.enable({ apis: ['setInterval'] });
  const video = Object.assign(new EventTarget(), { paused: false, seeking: false });
  let now = 0;
  const rows: QoeReportEvent[] = [];
  const stop = observePlayback(video as unknown as HTMLVideoElement, 'live:r', 'srs',
    () => {}, () => now, row => rows.push(row));
  video.dispatchEvent(new Event('play'));
  now = 200;
  video.dispatchEvent(new Event('playing'));
  now = 9400;
  video.dispatchEvent(new Event('waiting'));
  now = 10200;
  t.mock.timers.tick(10000);
  now = 11200;
  video.dispatchEvent(new Event('playing'));
  now = 13200;
  video.dispatchEvent(new Event('pause'));
  now = 20200;
  t.mock.timers.tick(10000);
  stop();
  assert.deepEqual(rows.map(e => [e.play_ms, e.stall_duration_ms, e.stall_count, e.ttff_ms]),
    [[9200, 800, 1, 200], [2000, 1000, 0, 0]]);
  assert.equal(rows[0]?.session_id, rows[1]?.session_id);
  assert.notEqual(rows[0]?.event_id, rows[1]?.event_id);
});
