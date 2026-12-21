import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  DEFAULT_LIVE_HLS_RESUME_EVENTS,
  LIVE_FLV_BUFFERED_TAIL_OFFSET_SEC,
  LIVE_HLS_RESYNC_THRESHOLD_SEC,
  LIVE_HLS_SEEKABLE_TAIL_OFFSET_SEC,
  LIVE_HLS_STALE_THRESHOLD_SEC,
  isLiveHlsPlaybackStale,
  pauseLivePlayback,
  resyncLiveHlsToEdge,
  resolveLiveFlvSeekTarget,
  resolveLiveHlsSeekTarget,
  resumeLivePlayback,
} from '../utils/livePlaybackControl.ts';
import type {
  LiveHlsInstanceLike,
  LiveMpegtsPlayerLike,
  LivePlaybackVideoLike,
} from '../utils/livePlaybackControl.ts';

interface FakeVideo extends LivePlaybackVideoLike {
  pausedState: boolean;
  playCalls: number;
  pauseCalls: number;
  seekHistory: number[];
  listeners: Map<string, Set<(...args: unknown[]) => void>>;
  emit(type: string): void;
  setRanges(seekableRanges: Array<[number, number]>, bufferedRanges?: Array<[number, number]>): void;
}

function makeRangeList(ranges: Array<[number, number]>) {
  return {
    get length() {
      return ranges.length;
    },
    start(index: number) {
      const range = ranges[index];
      if (!range) {
        throw new RangeError(`no range at ${index}`);
      }
      return range[0];
    },
    end(index: number) {
      const range = ranges[index];
      if (!range) {
        throw new RangeError(`no range at ${index}`);
      }
      return range[1];
    },
  };
}

function makeVideo(options: {
  currentTime?: number;
  seekable?: Array<[number, number]>;
  buffered?: Array<[number, number]>;
} = {}): FakeVideo {
  let currentTime = options.currentTime ?? 0;
  const seekHistory: number[] = [];
  const listeners = new Map<string, Set<(...args: unknown[]) => void>>();
  const video: FakeVideo = {
    get currentTime() {
      return currentTime;
    },
    set currentTime(value: number) {
      currentTime = value;
      seekHistory.push(value);
    },
    pausedState: true,
    playCalls: 0,
    pauseCalls: 0,
    seekHistory,
    listeners,
    seekable: makeRangeList(options.seekable ?? []),
    buffered: makeRangeList(options.buffered ?? []),
    pause() {
      video.pausedState = true;
      video.pauseCalls += 1;
    },
    play() {
      video.pausedState = false;
      video.playCalls += 1;
      return Promise.resolve();
    },
    addEventListener(type, listener) {
      const set = listeners.get(type) ?? new Set();
      set.add(listener);
      listeners.set(type, set);
    },
    removeEventListener(type, listener) {
      listeners.get(type)?.delete(listener);
    },
    emit(type) {
      const set = listeners.get(type);
      if (!set) {
        return;
      }
      for (const listener of [...set]) {
        listener();
      }
    },
    setRanges(seekableRanges, bufferedRanges) {
      video.seekable = makeRangeList(seekableRanges);
      video.buffered = makeRangeList(bufferedRanges ?? []);
    },
  };
  return video;
}

interface FakeHls extends LiveHlsInstanceLike {
  liveSyncPosition: number | null;
  currentLevel: number;
  nextLevel: number;
  stopCalls: number;
  startCalls: Array<number | undefined>;
  listeners: Map<string, Set<(...args: unknown[]) => void>>;
  emit(type: string): void;
}

function makeHls(liveSyncPosition: number | null = 12): FakeHls {
  const listeners = new Map<string, Set<(...args: unknown[]) => void>>();
  const hls: FakeHls = {
    liveSyncPosition,
    currentLevel: -1,
    nextLevel: -1,
    stopCalls: 0,
    startCalls: [],
    listeners,
    stopLoad() {
      hls.stopCalls += 1;
    },
    startLoad(startPosition?: number) {
      hls.startCalls.push(startPosition);
    },
    on(event, listener) {
      const set = listeners.get(event) ?? new Set();
      set.add(listener);
      listeners.set(event, set);
    },
    off(event, listener) {
      listeners.get(event)?.delete(listener);
    },
    emit(type) {
      const set = listeners.get(type);
      if (!set) {
        return;
      }
      for (const listener of [...set]) {
        listener();
      }
    },
  };
  return hls;
}

function makeFlvPlayer(): LiveMpegtsPlayerLike & { unloadCalls: number; loadCalls: number } {
  const player = {
    unloadCalls: 0,
    loadCalls: 0,
    unload() {
      player.unloadCalls += 1;
    },
    load() {
      player.loadCalls += 1;
    },
  };
  return player;
}

test('resolveLiveHlsSeekTarget prefers liveSyncPosition then seekable tail fallback', () => {
  const video = makeVideo({ seekable: [[0, 40]] });
  assert.equal(resolveLiveHlsSeekTarget(video, 33.25), 33.25);
  assert.equal(resolveLiveHlsSeekTarget(video, null), 40 - LIVE_HLS_SEEKABLE_TAIL_OFFSET_SEC);
  assert.equal(resolveLiveHlsSeekTarget(video, 0), 39.5);
  assert.equal(resolveLiveHlsSeekTarget(video, Number.NaN), 39.5);
  assert.equal(resolveLiveHlsSeekTarget(makeVideo(), 12), 12);
  assert.equal(resolveLiveHlsSeekTarget(makeVideo(), null), null);
  assert.equal(resolveLiveHlsSeekTarget(makeVideo({ seekable: [[0, 0.2]] }), null), 0);
});

test('resolveLiveFlvSeekTarget jumps to buffered tail minus 0.3s', () => {
  const video = makeVideo({ buffered: [[0, 10.5]] });
  assert.equal(resolveLiveFlvSeekTarget(video), 10.5 - LIVE_FLV_BUFFERED_TAIL_OFFSET_SEC);
  assert.equal(resolveLiveFlvSeekTarget(makeVideo()), null);
  assert.equal(resolveLiveFlvSeekTarget(makeVideo({ buffered: [[0, 0.1]] })), 0);
  assert.equal(resolveLiveFlvSeekTarget(null), null);
});

test('pauseLivePlayback live pauses video, stops HLS load and unloads FLV player', () => {
  const video = makeVideo();
  const hls = makeHls();
  const flv = makeFlvPlayer();
  const result = pauseLivePlayback({ mode: 'live', video, hls, flvPlayer: flv });
  assert.equal(result.wasLivePaused, true);
  assert.equal(result.pausedVideo, true);
  assert.equal(result.stoppedHlsLoad, true);
  assert.equal(result.unloadedFlv, true);
  assert.equal(video.pauseCalls, 1);
  assert.equal(hls.stopCalls, 1);
  assert.equal(flv.unloadCalls, 1);
});

test('pauseLivePlayback VOD only pauses video and leaves stream players untouched', () => {
  const video = makeVideo();
  const hls = makeHls();
  const flv = makeFlvPlayer();
  const result = pauseLivePlayback({ mode: 'vod', video, hls, flvPlayer: flv });
  assert.equal(result.wasLivePaused, false);
  assert.equal(result.pausedVideo, true);
  assert.equal(result.stoppedHlsLoad, false);
  assert.equal(result.unloadedFlv, false);
  assert.equal(video.pauseCalls, 1);
  assert.equal(hls.stopCalls, 0);
  assert.equal(flv.unloadCalls, 0);
});

test('resumeLivePlayback HLS starts latest load, seeks to liveSyncPosition and plays', () => {
  const video = makeVideo({ currentTime: 5, seekable: [[0, 30]] });
  const hls = makeHls(18);
  const result = resumeLivePlayback({
    mode: 'live',
    wasLivePaused: true,
    video,
    hls,
  });
  assert.equal(result.resumed, true);
  assert.equal(result.protocol, 'hls');
  assert.equal(result.startedHlsLoad, true);
  assert.equal(result.seekTarget, 18);
  assert.deepEqual(hls.startCalls, [-1]);
  assert.equal(video.currentTime, 18);
  assert.equal(video.playCalls, 1);
  assert.equal(hls.listeners.get(DEFAULT_LIVE_HLS_RESUME_EVENTS.fragBuffered)?.size, 1);
  assert.equal(hls.listeners.get(DEFAULT_LIVE_HLS_RESUME_EVENTS.levelUpdated)?.size, 1);
  result.dispose();
  assert.equal(hls.listeners.get(DEFAULT_LIVE_HLS_RESUME_EVENTS.fragBuffered)?.size, 0);
  assert.equal(hls.listeners.get(DEFAULT_LIVE_HLS_RESUME_EVENTS.levelUpdated)?.size, 0);
});

test('resumeLivePlayback HLS falls back to seekable end minus 0.5s when liveSyncPosition is absent', () => {
  const video = makeVideo({ currentTime: 2, seekable: [[0, 26]] });
  const hls = makeHls(null);
  const result = resumeLivePlayback({
    mode: 'live',
    wasLivePaused: true,
    video,
    hls,
  });
  assert.equal(result.seekTarget, 25.5);
  assert.equal(video.currentTime, 25.5);
  result.dispose();
});

test('resumeLivePlayback HLS resyncs once on FRAG_BUFFERED when still >2.5s behind liveSyncPosition', () => {
  const video = makeVideo({ currentTime: 4, seekable: [[0, 20]] });
  const hls = makeHls(20);
  resumeLivePlayback({
    mode: 'live',
    wasLivePaused: true,
    video,
    hls,
  });
  // Simulate playback still being far behind when the new fragment arrives.
  video.currentTime = 12;
  video.seekHistory.length = 0;
  hls.liveSyncPosition = 21;
  hls.emit(DEFAULT_LIVE_HLS_RESUME_EVENTS.fragBuffered);
  assert.equal(video.currentTime, 21);
  assert.deepEqual(video.seekHistory, [21]);
  assert.equal(hls.listeners.get(DEFAULT_LIVE_HLS_RESUME_EVENTS.fragBuffered)?.size, 0);
  assert.equal(hls.listeners.get(DEFAULT_LIVE_HLS_RESUME_EVENTS.levelUpdated)?.size, 0);
  // Further LEVEL_UPDATED events after the one-shot seek are ignored.
  video.seekHistory.length = 0;
  hls.liveSyncPosition = 30;
  hls.emit(DEFAULT_LIVE_HLS_RESUME_EVENTS.levelUpdated);
  assert.deepEqual(video.seekHistory, []);
});

test('resumeLivePlayback HLS LEVEL_UPDATED resyncs only when beyond threshold', () => {
  const within = makeVideo({ currentTime: 22 });
  const withinHls = makeHls(24);
  const withinResult = resumeLivePlayback({
    mode: 'live',
    wasLivePaused: true,
    video: within,
    hls: withinHls,
  });
  assert.equal(withinResult.seekTarget, 24);
  within.currentTime = 22;
  within.seekHistory.length = 0;
  withinHls.emit(DEFAULT_LIVE_HLS_RESUME_EVENTS.levelUpdated);
  // 24 - 22 = 2 <= 2.5, no redundant seek; listener disposed after check.
  assert.deepEqual(within.seekHistory, []);
  assert.equal(withinHls.listeners.get(DEFAULT_LIVE_HLS_RESUME_EVENTS.levelUpdated)?.size, 0);

  const behind = makeVideo({ currentTime: 10 });
  const behindHls = makeHls(20);
  resumeLivePlayback({
    mode: 'live',
    wasLivePaused: true,
    video: behind,
    hls: behindHls,
  });
  behind.currentTime = 20 - (LIVE_HLS_RESYNC_THRESHOLD_SEC + 0.01);
  behind.seekHistory.length = 0;
  behindHls.emit(DEFAULT_LIVE_HLS_RESUME_EVENTS.levelUpdated);
  assert.deepEqual(behind.seekHistory, [20]);
});

test('resumeLivePlayback FLV reloads stream and seeks to buffered tail on loadeddata/canplay', () => {
  const video = makeVideo();
  const flv = makeFlvPlayer();
  const result = resumeLivePlayback({
    mode: 'live',
    wasLivePaused: true,
    video,
    flvPlayer: flv,
  });
  assert.equal(result.resumed, true);
  assert.equal(result.protocol, 'flv');
  assert.equal(result.reloadedFlv, true);
  assert.equal(flv.loadCalls, 1);
  assert.equal(video.playCalls, 0);
  assert.equal(video.listeners.get('loadeddata')?.size, 1);
  assert.equal(video.listeners.get('canplay')?.size, 1);

  // No buffered data yet: keep waiting.
  video.emit('loadeddata');
  assert.deepEqual(video.seekHistory, []);
  assert.equal(video.playCalls, 0);
  assert.equal(video.listeners.get('loadeddata')?.size, 1);

  // New stream data arrives: jump to buffered tail - 0.3s, play, then dispose.
  video.setRanges([], [[0, 12]]);
  video.emit('canplay');
  assert.equal(video.currentTime, 12 - LIVE_FLV_BUFFERED_TAIL_OFFSET_SEC);
  assert.equal(video.playCalls, 1);
  assert.equal(video.listeners.get('canplay')?.size, 0);
  assert.equal(video.listeners.get('loadeddata')?.size, 0);
});

test('resumeLivePlayback is a no-op for VOD or when live playback was not paused', () => {
  const video = makeVideo({ currentTime: 7 });
  const hls = makeHls(20);
  const flv = makeFlvPlayer();

  const vod = resumeLivePlayback({
    mode: 'vod',
    wasLivePaused: true,
    video,
    hls,
    flvPlayer: flv,
  });
  assert.equal(vod.resumed, false);
  assert.equal(vod.protocol, null);
  assert.equal(video.currentTime, 7);
  assert.equal(video.playCalls, 0);
  assert.deepEqual(hls.startCalls, []);
  assert.equal(flv.loadCalls, 0);

  const notPaused = resumeLivePlayback({
    mode: 'live',
    wasLivePaused: false,
    video,
    hls,
    flvPlayer: flv,
  });
  assert.equal(notPaused.resumed, false);
  assert.equal(video.currentTime, 7);
  assert.equal(video.playCalls, 0);
  assert.deepEqual(hls.startCalls, []);
  assert.equal(flv.loadCalls, 0);
});

test('resumeLivePlayback HLS still seeks when video.play rejects with autoplay policy error', () => {
  const video = makeVideo({ currentTime: 1, seekable: [[0, 10]] });
  video.play = () => Promise.reject(new Error('NotAllowedError'));
  const hls = makeHls(9);
  const result = resumeLivePlayback({
    mode: 'live',
    wasLivePaused: true,
    video,
    hls,
    flvPlayer: null,
  });
  assert.equal(result.resumed, true);
  assert.equal(result.protocol, 'hls');
  assert.deepEqual(hls.startCalls, [-1]);
  assert.equal(video.currentTime, 9);
  result.dispose();
});

test('resumeLivePlayback without any player instance is a safe no-op', () => {
  const video = makeVideo({ currentTime: 3 });
  const result = resumeLivePlayback({
    mode: 'live',
    wasLivePaused: true,
    video,
    hls: null,
    flvPlayer: null,
  });
  assert.equal(result.resumed, false);
  assert.equal(result.protocol, null);
  assert.equal(video.playCalls, 0);
  assert.equal(video.currentTime, 3);
});

test('isLiveHlsPlaybackStale returns false while playback is healthy near live edge', () => {
  const video = makeVideo({ currentTime: 18, seekable: [[10, 30]] });
  assert.equal(isLiveHlsPlaybackStale(video, 21), false);
  assert.equal(isLiveHlsPlaybackStale(video, null), false);
  assert.equal(isLiveHlsPlaybackStale(makeVideo({ currentTime: 5 }), 8), false);
  assert.equal(isLiveHlsPlaybackStale(null, 20), false);
});

test('isLiveHlsPlaybackStale detects lagging more than 6s behind liveSyncPosition', () => {
  const video = makeVideo({ currentTime: 10, seekable: [[0, 40]] });
  assert.equal(
    isLiveHlsPlaybackStale(video, 10 + LIVE_HLS_STALE_THRESHOLD_SEC),
    false,
  );
  assert.equal(
    isLiveHlsPlaybackStale(video, 10 + LIVE_HLS_STALE_THRESHOLD_SEC + 0.01),
    true,
  );
  assert.equal(isLiveHlsPlaybackStale(video, 24), true);
  // Custom threshold overrides the 6s default.
  assert.equal(isLiveHlsPlaybackStale(video, 13, 2), true);
  assert.equal(isLiveHlsPlaybackStale(video, 13, 4), false);
});

test('isLiveHlsPlaybackStale detects currentTime falling before seekable.start', () => {
  const video = makeVideo({ currentTime: 5, seekable: [[10, 30]] });
  // 5 is only 3s behind liveSyncPosition 8, but it fell out of seekable start (10 - 0.25).
  assert.equal(isLiveHlsPlaybackStale(video, 8), true);
  const boundary = makeVideo({ currentTime: 9.75, seekable: [[10, 30]] });
  assert.equal(isLiveHlsPlaybackStale(boundary, 12), false);
  const behindBoundary = makeVideo({ currentTime: 9.74, seekable: [[10, 30]] });
  assert.equal(isLiveHlsPlaybackStale(behindBoundary, 12), true);
});

test('resyncLiveHlsToEdge forces level, reloads at -1, seeks immediately and plays', () => {
  const video = makeVideo({ currentTime: 2, seekable: [[0, 30]] });
  const hls = makeHls(18);
  hls.currentLevel = 0;
  hls.nextLevel = 0;
  const dispose = resyncLiveHlsToEdge({ video, hls, targetLevel: 2 });

  assert.equal(hls.stopCalls, 1);
  assert.deepEqual(hls.startCalls, [-1]);
  assert.equal(hls.currentLevel, 2);
  assert.equal(hls.nextLevel, 2);
  assert.equal(video.currentTime, 18);
  assert.equal(video.playCalls, 1);
  assert.equal(hls.listeners.get(DEFAULT_LIVE_HLS_RESUME_EVENTS.levelUpdated)?.size, 1);
  assert.equal(hls.listeners.get(DEFAULT_LIVE_HLS_RESUME_EVENTS.fragBuffered)?.size, 1);
  dispose();
});

test('resyncLiveHlsToEdge auto target -1 clears level override and keeps auto ABR', () => {
  const video = makeVideo({ currentTime: 4, seekable: [[0, 20]] });
  const hls = makeHls(15);
  hls.currentLevel = 1;
  hls.nextLevel = 1;
  const dispose = resyncLiveHlsToEdge({ video, hls, targetLevel: -1 });
  assert.equal(hls.currentLevel, -1);
  assert.equal(hls.nextLevel, -1);
  assert.deepEqual(hls.startCalls, [-1]);
  assert.equal(video.currentTime, 15);
  dispose();
  assert.equal(hls.listeners.get(DEFAULT_LIVE_HLS_RESUME_EVENTS.levelUpdated)?.size, 0);
  assert.equal(hls.listeners.get(DEFAULT_LIVE_HLS_RESUME_EVENTS.fragBuffered)?.size, 0);
});

test('resyncLiveHlsToEdge recalibrates once on LEVEL_UPDATED to the newest live slice', () => {
  const video = makeVideo({ currentTime: 1, seekable: [[0, 30]] });
  const hls = makeHls(14);
  resyncLiveHlsToEdge({ video, hls, targetLevel: 1 });
  assert.equal(video.currentTime, 14);
  assert.equal(video.playCalls, 1);

  video.currentTime = 5;
  video.seekHistory.length = 0;
  hls.liveSyncPosition = 23.5;
  hls.emit(DEFAULT_LIVE_HLS_RESUME_EVENTS.levelUpdated);
  assert.equal(video.currentTime, 23.5);
  assert.deepEqual(video.seekHistory, [23.5]);
  assert.equal(video.playCalls, 2);
  // One-shot calibration disposes its listeners after recalibrating.
  assert.equal(hls.listeners.get(DEFAULT_LIVE_HLS_RESUME_EVENTS.levelUpdated)?.size, 0);
  assert.equal(hls.listeners.get(DEFAULT_LIVE_HLS_RESUME_EVENTS.fragBuffered)?.size, 0);

  video.seekHistory.length = 0;
  hls.liveSyncPosition = 30;
  hls.emit(DEFAULT_LIVE_HLS_RESUME_EVENTS.levelUpdated);
  assert.deepEqual(video.seekHistory, []);
});

test('resyncLiveHlsToEdge recalibrates on FRAG_BUFFERED with seekable tail fallback', () => {
  const video = makeVideo({ currentTime: 3, seekable: [[0, 24]] });
  const hls = makeHls(null);
  const dispose = resyncLiveHlsToEdge({
    video,
    hls,
    targetLevel: 0,
    events: { fragBuffered: 'FRAG_BUFFERED', levelUpdated: 'LEVEL_UPDATED' },
  });
  assert.equal(video.currentTime, 24 - LIVE_HLS_SEEKABLE_TAIL_OFFSET_SEC);
  assert.equal(hls.listeners.get('FRAG_BUFFERED')?.size, 1);
  assert.equal(hls.listeners.get('LEVEL_UPDATED')?.size, 1);

  video.currentTime = 6;
  video.seekHistory.length = 0;
  video.setRanges([[0, 28]]);
  hls.emit('FRAG_BUFFERED');
  assert.equal(video.currentTime, 28 - LIVE_HLS_SEEKABLE_TAIL_OFFSET_SEC);
  assert.deepEqual(video.seekHistory, [28 - LIVE_HLS_SEEKABLE_TAIL_OFFSET_SEC]);
  assert.equal(video.playCalls, 2);
  assert.equal(hls.listeners.get('FRAG_BUFFERED')?.size, 0);
  assert.equal(hls.listeners.get('LEVEL_UPDATED')?.size, 0);
  dispose();
});

test('resyncLiveHlsToEdge dispose removes pending listeners and is idempotent', () => {
  const video = makeVideo({ currentTime: 2, seekable: [[0, 20]] });
  const hls = makeHls(12);
  const dispose = resyncLiveHlsToEdge({ video, hls });
  assert.equal(hls.listeners.get(DEFAULT_LIVE_HLS_RESUME_EVENTS.levelUpdated)?.size, 1);
  assert.equal(hls.listeners.get(DEFAULT_LIVE_HLS_RESUME_EVENTS.fragBuffered)?.size, 1);
  dispose();
  dispose();
  assert.equal(hls.listeners.get(DEFAULT_LIVE_HLS_RESUME_EVENTS.levelUpdated)?.size, 0);
  assert.equal(hls.listeners.get(DEFAULT_LIVE_HLS_RESUME_EVENTS.fragBuffered)?.size, 0);
  video.seekHistory.length = 0;
  hls.liveSyncPosition = 19;
  hls.emit(DEFAULT_LIVE_HLS_RESUME_EVENTS.fragBuffered);
  assert.deepEqual(video.seekHistory, []);
});
