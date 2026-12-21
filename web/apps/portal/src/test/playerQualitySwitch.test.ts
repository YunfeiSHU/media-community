import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  VOD_MAX_BUFFER_LENGTH_SEC,
  VOD_MAX_MAX_BUFFER_LENGTH_SEC,
  applyHlsQualitySwitch,
  buildClearKeyLicenseUrl,
  buildHlsPlayerConfig,
} from '../utils/hlsQualitySwitch.ts';

test('VOD manual quality switch only writes nextLevel and preserves currentLevel', () => {
  const target = { currentLevel: 1, nextLevel: 1 };
  const applied = applyHlsQualitySwitch(target, {
    mode: 'vod',
    qualityId: '1080p',
    targetIndex: 0,
  });
  assert.equal(applied, true);
  assert.equal(target.nextLevel, 0);
  assert.equal(target.currentLevel, 1);
});

test('VOD returning to auto ABR clears nextLevel without touching currentLevel', () => {
  const target = { currentLevel: 2, nextLevel: 0 };
  const applied = applyHlsQualitySwitch(target, {
    mode: 'vod',
    qualityId: 'auto',
    targetIndex: -1,
  });
  assert.equal(applied, true);
  assert.equal(target.nextLevel, -1);
  assert.equal(target.currentLevel, 2);
});

test('VOD invalid manual target index is ignored without writing any level property', () => {
  const target = { currentLevel: 1, nextLevel: 0 };
  const applied = applyHlsQualitySwitch(target, {
    mode: 'vod',
    qualityId: '720p',
    targetIndex: -1,
  });
  assert.equal(applied, false);
  assert.equal(target.nextLevel, 0);
  assert.equal(target.currentLevel, 1);
});

test('live mode switches smoothly via nextLevel without flushing currentLevel', () => {
  const manual = { currentLevel: 0, nextLevel: 0 };
  assert.equal(
    applyHlsQualitySwitch(manual, {
      mode: 'live',
      qualityId: '720p',
      targetIndex: 2,
    }),
    true,
  );
  assert.equal(manual.currentLevel, 0);
  assert.equal(manual.nextLevel, 2);

  const auto = { currentLevel: 2, nextLevel: 2 };
  assert.equal(
    applyHlsQualitySwitch(auto, {
      mode: 'live',
      qualityId: '自动 ABR',
      targetIndex: -1,
    }),
    true,
  );
  assert.equal(auto.currentLevel, 2);
  assert.equal(auto.nextLevel, -1);
});

test('hls player config adds VOD buffer limits and preserves live low latency', () => {
  const vod = buildHlsPlayerConfig('vod');
  assert.equal(vod.lowLatencyMode, false);
  assert.equal(vod.maxBufferLength, 30);
  assert.equal(vod.maxMaxBufferLength, 60);
  assert.equal(vod.maxBufferLength, VOD_MAX_BUFFER_LENGTH_SEC);
  assert.equal(vod.maxMaxBufferLength, VOD_MAX_MAX_BUFFER_LENGTH_SEC);
  assert.equal(vod.backBufferLength, Number.POSITIVE_INFINITY);

  const live = buildHlsPlayerConfig('live');
  assert.equal(live.lowLatencyMode, true);
  assert.equal(live.backBufferLength, 0);
  assert.equal(live.liveSyncDurationCount, 2);
  assert.equal(live.liveMaxLatencyDurationCount, 4);
  assert.equal(live.maxBufferLength, undefined);
  assert.equal(live.maxMaxBufferLength, undefined);
  assert.equal(vod.emeEnabled, false);
  assert.equal(live.emeEnabled, false);
  assert.equal(vod.drmSystems, undefined);
});

test('ClearKey license URL defaults to /drm/v1/clearkey with encoded credentials', () => {
  assert.equal(
    buildClearKeyLicenseUrl('vid 1', 'pt_+token'),
    '/drm/v1/clearkey?video_id=vid%201&play_token=pt_%2Btoken',
  );
  assert.equal(
    buildClearKeyLicenseUrl('vid-2', 'pt-2', '/custom/drm?mode=local'),
    '/custom/drm?mode=local&video_id=vid-2&play_token=pt-2',
  );
});

test('VOD HLS config enables ClearKey EME when DRM and playToken are present', () => {
  const config = buildHlsPlayerConfig('vod', {
    enabled: true,
    videoId: 'vid_clearkey',
    playToken: 'pt_abc',
  });
  assert.equal(config.emeEnabled, true);
  assert.deepEqual(config.drmSystems, {
    'org.w3.clearkey': {
      licenseUrl: '/drm/v1/clearkey?video_id=vid_clearkey&play_token=pt_abc',
    },
  });
  assert.equal(config.lowLatencyMode, false);
  assert.equal(config.maxBufferLength, VOD_MAX_BUFFER_LENGTH_SEC);
});

test('VOD HLS config keeps EME disabled without DRM, token, or videoId', () => {
  for (const drm of [
    undefined,
    { enabled: false, videoId: 'vid_clearkey', playToken: 'pt_abc' },
    { enabled: true, videoId: 'vid_clearkey' },
    { enabled: true, videoId: 'vid_clearkey', playToken: '   ' },
    { enabled: true, videoId: '', playToken: 'pt_abc' },
  ]) {
    const config = buildHlsPlayerConfig('vod', drm);
    assert.equal(config.emeEnabled, false);
    assert.equal(config.drmSystems, undefined);
  }
});

test('live HLS config never enables ClearKey EME even when DRM options are passed', () => {
  const config = buildHlsPlayerConfig('live', {
    enabled: true,
    videoId: 'vid_clearkey',
    playToken: 'pt_abc',
  });
  assert.equal(config.emeEnabled, false);
  assert.equal(config.drmSystems, undefined);
  assert.equal(config.lowLatencyMode, true);
});

test('live HLS config adds conservative ABR params while preserving LL-HLS buffering', () => {
  const live = buildHlsPlayerConfig('live');
  assert.equal(live.abrEwmaFastLive, 2.0);
  assert.equal(live.abrEwmaSlowLive, 9.0);
  assert.equal(live.abrBandWidthFactor, 0.85);
  assert.equal(live.abrBandWidthUpFactor, 0.65);
  assert.equal(live.abrMaxWithRealBitrate, true);
  assert.equal(live.lowLatencyMode, true);
  assert.equal(live.backBufferLength, 0);
  assert.equal(live.liveSyncDurationCount, 2);
  assert.equal(live.liveMaxLatencyDurationCount, 4);

  const vod = buildHlsPlayerConfig('vod');
  assert.equal(vod.abrEwmaFastLive, undefined);
  assert.equal(vod.abrMaxWithRealBitrate, undefined);
});
