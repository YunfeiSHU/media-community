import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  VOD_MAX_BUFFER_LENGTH_SEC,
  VOD_MAX_MAX_BUFFER_LENGTH_SEC,
  applyHlsQualitySwitch,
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

test('live mode keeps immediate switching and auto reset behavior', () => {
  const manual = { currentLevel: 0, nextLevel: 0 };
  assert.equal(
    applyHlsQualitySwitch(manual, {
      mode: 'live',
      qualityId: '720p',
      targetIndex: 2,
    }),
    true,
  );
  assert.equal(manual.currentLevel, 2);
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
  assert.equal(auto.currentLevel, -1);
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
  assert.equal(live.backBufferLength, 90);
  assert.equal(live.maxBufferLength, undefined);
});
