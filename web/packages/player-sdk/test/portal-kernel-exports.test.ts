import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import {
  applyHlsQualitySwitch,
  buildClearKeyLicenseUrl,
  buildHlsPlayerConfig,
  isLiveHlsPlaybackStale,
  observePlayback,
  pauseLivePlayback,
  resumeLivePlayback,
  type PlaybackQoeVideoLike,
  type QoeWireEvent,
} from '../src/index.ts';

class FakeVideoElement implements PlaybackQoeVideoLike {
  paused = true;
  seeking = false;
  error: { code: number } | null = null;
  private listeners = new Map<string, Set<() => void>>();

  addEventListener(type: string, listener: () => void): void {
    let set = this.listeners.get(type);
    if (!set) {
      set = new Set();
      this.listeners.set(type, set);
    }
    set.add(listener);
  }

  removeEventListener(type: string, listener: () => void): void {
    this.listeners.get(type)?.delete(listener);
  }

  emit(type: string): void {
    for (const fn of this.listeners.get(type) ?? []) {
      fn();
    }
  }
}

describe('REQ-12.3 consolidated SDK playback utilities', () => {
  it('observePlayback tracks TTFF, excludes pause/seek stalls, and flushes interval + summary on stop', () => {
    const video = new FakeVideoElement();
    const summaries: QoeWireEvent[] = [];
    const periodic: QoeWireEvent[] = [];
    let now = 1_700_000_000_000;

    const stop = observePlayback(
      video,
      'vod:vid_demo',
      'minio',
      (evt) => summaries.push(evt),
      () => now,
      (evt) => periodic.push(evt),
    );

    video.emit('play');
    now += 320;
    video.paused = false;
    video.emit('playing');

    // Genuine mid-playback stall of 450ms
    now += 1000;
    video.emit('waiting');
    now += 450;
    video.emit('playing');

    // User seek should NOT be counted as a network stall
    now += 500;
    video.seeking = true;
    video.emit('seeking');
    video.emit('waiting');
    now += 600;
    video.seeking = false;
    video.emit('playing');

    // Final stop flushes interval sample + summary
    now += 1000;
    stop();

    assert.ok(periodic.length >= 1, 'expected at least one flushed interval event');
    assert.equal(periodic[0]?.kind, 'interval');
    assert.equal(periodic[0]?.resource_id, 'vod:vid_demo');
    assert.equal(periodic[0]?.cdn_provider, 'minio');
    assert.ok((periodic[0]?.play_ms ?? 0) > 0);

    const last = summaries.at(-1);
    assert.ok(last);
    assert.equal(last.ttff_ms, 320);
    assert.equal(last.stall_count, 1);
    assert.equal(last.stall_duration_ms, 450);
  });

  it('hls-quality builds ClearKey license URLs and switches VOD/live levels smoothly', () => {
    const licenseUrl = buildClearKeyLicenseUrl('vid-123', 'tok_abc');
    assert.match(licenseUrl, /video_id=vid-123/);
    assert.match(licenseUrl, /play_token=tok_abc/);

    const vodCfg = buildHlsPlayerConfig('vod', {
      enabled: true,
      videoId: 'vid-123',
      playToken: 'tok_abc',
    });
    assert.equal(vodCfg.lowLatencyMode, false);
    assert.equal(vodCfg.emeEnabled, true);
    assert.ok(vodCfg.drmSystems?.['org.w3.clearkey']?.licenseUrl.includes('tok_abc'));

    const liveCfg = buildHlsPlayerConfig('live');
    assert.equal(liveCfg.lowLatencyMode, true);

    const fakeHls = {
      currentLevel: 0,
      nextLevel: 0,
    };
    const autoApplied = applyHlsQualitySwitch(fakeHls, {
      mode: 'vod',
      qualityId: 'auto-abr',
      targetIndex: -1,
    });
    assert.equal(autoApplied, true);
    assert.equal(fakeHls.nextLevel, -1);

    const fixedApplied = applyHlsQualitySwitch(fakeHls, {
      mode: 'live',
      qualityId: '720p',
      targetIndex: 1,
    });
    assert.equal(fixedApplied, true);
    assert.equal(fakeHls.nextLevel, 1);
  });

  it('live-edge detects stale live playback and manages pause/resume safely', () => {
    assert.equal(
      isLiveHlsPlaybackStale(
        {
          currentTime: 10,
          seekable: { length: 1, start: () => 5, end: () => 25 },
        },
        40,
      ),
      true,
    );
    assert.equal(
      isLiveHlsPlaybackStale(
        {
          currentTime: 38,
          seekable: { length: 1, start: () => 30, end: () => 40 },
        },
        40,
      ),
      false,
    );

    let stoppedLoad = false;
    let pausedVideo = false;
    const emptyRanges = { length: 0, end: () => 0 };
    const pauseRes = pauseLivePlayback({
      mode: 'live',
      video: {
        currentTime: 10,
        buffered: emptyRanges,
        pause() {
          pausedVideo = true;
        },
        play() {},
      },
      hls: {
        stopLoad() {
          stoppedLoad = true;
        },
        startLoad() {},
        on() {},
        off() {},
      },
      flvPlayer: null,
    });
    assert.equal(pauseRes.wasLivePaused, true);
    assert.equal(stoppedLoad, true);
    assert.equal(pausedVideo, true);

    let startedLoad = false;
    const resumeRes = resumeLivePlayback({
      mode: 'live',
      wasLivePaused: true,
      video: {
        currentTime: 10,
        buffered: emptyRanges,
        pause() {},
        play() {},
      },
      hls: {
        liveSyncPosition: 42,
        stopLoad() {},
        startLoad() {
          startedLoad = true;
        },
        on() {},
        off() {},
      },
      flvPlayer: null,
    });
    assert.equal(startedLoad, true);
    resumeRes.dispose();
  });
});
