import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  LIVE_ABR_DERIVED_POLL_INTERVAL_MS,
  LIVE_ABR_DERIVED_POLL_TIMEOUT_MS,
  LIVE_ABR_RENEW_INTERVAL_MS,
  isLiveDerivedQualityReady,
  normalizeLiveDerivedQualityId,
  planLiveQualitySelection,
  resolveDerivedPollOutcome,
  shouldRefreshHlsMaster,
  shouldRenewLiveAbr,
} from '../lib/liveAbrStrategy.ts';

test('strategy C poll and keepalive constants match the contract', () => {
  assert.equal(LIVE_ABR_DERIVED_POLL_INTERVAL_MS, 1000);
  assert.equal(LIVE_ABR_DERIVED_POLL_TIMEOUT_MS, 15000);
  assert.equal(LIVE_ABR_RENEW_INTERVAL_MS, 30000);
});

test('derived quality ids normalize and match active SRS derivatives', () => {
  assert.equal(normalizeLiveDerivedQualityId('720p'), '720p');
  assert.equal(normalizeLiveDerivedQualityId('_480P'), '480p');
  assert.equal(normalizeLiveDerivedQualityId('360'), '360p');
  assert.equal(normalizeLiveDerivedQualityId('origin'), '');
  assert.equal(normalizeLiveDerivedQualityId('1080p'), '');

  assert.equal(isLiveDerivedQualityReady(['720p', '480p'], '720p'), true);
  assert.equal(isLiveDerivedQualityReady(['_480p'], '480P'), true);
  assert.equal(isLiveDerivedQualityReady(['480p'], '360p'), false);
  assert.equal(isLiveDerivedQualityReady([], 'origin'), false);
});

test('FLV manual rung not ready wakes on-demand transcode without forcing HLS', () => {
  const plan = planLiveQualitySelection({
    qualityId: '720p',
    effectiveProtocol: 'flv',
    activeDerivedQualities: [],
    abrMasterHlsUrl: '/api/v1/live/rooms/room_1/master.m3u8',
  });
  assert.equal(plan.action, 'flv-derived-pending');
  assert.equal(plan.derivedQuality, '720p');
  assert.equal(plan.shouldEnsure, true);
  assert.equal(plan.waitForDerived, true);
  assert.equal(plan.fallbackToHlsOnTimeout, true);

  const noMaster = planLiveQualitySelection({
    qualityId: '480p',
    effectiveProtocol: 'flv',
    activeDerivedQualities: [],
    abrMasterHlsUrl: '',
  });
  assert.equal(noMaster.action, 'flv-derived-pending');
  assert.equal(noMaster.fallbackToHlsOnTimeout, false);
});

test('FLV manual rung already active switches directly and renews', () => {
  const plan = planLiveQualitySelection({
    qualityId: '720p',
    effectiveProtocol: 'flv',
    activeDerivedQualities: ['720p', '480p'],
    abrMasterHlsUrl: '/api/v1/live/rooms/room_1/master.m3u8',
  });
  assert.equal(plan.action, 'flv-derived-ready');
  assert.equal(plan.shouldEnsure, true);
  assert.equal(plan.waitForDerived, false);
});

test('origin, auto ABR and HLS quality selections plan correctly', () => {
  assert.equal(
    planLiveQualitySelection({
      qualityId: 'origin',
      effectiveProtocol: 'flv',
      activeDerivedQualities: ['720p'],
    }).action,
    'origin',
  );
  const auto = planLiveQualitySelection({
    qualityId: 'auto',
    effectiveProtocol: 'flv',
    activeDerivedQualities: [],
    abrMasterHlsUrl: '/api/v1/live/rooms/room_1/master.m3u8',
  });
  assert.equal(auto.action, 'auto');
  assert.equal(auto.shouldEnsure, true);

  const hls = planLiveQualitySelection({
    qualityId: '720p',
    effectiveProtocol: 'hls',
    activeDerivedQualities: [],
    abrMasterHlsUrl: '/api/v1/live/rooms/room_1/master.m3u8',
  });
  assert.equal(hls.action, 'hls-quality');
  assert.equal(hls.waitForDerived, false);
});

test('derived poll outcome switches FLV, falls back to HLS on timeout, else keeps origin', () => {
  assert.equal(
    resolveDerivedPollOutcome({ ready: true, timedOut: false, hasAbrMaster: true }),
    'switch-flv',
  );
  assert.equal(
    resolveDerivedPollOutcome({ ready: false, timedOut: false, hasAbrMaster: true }),
    'wait',
  );
  assert.equal(
    resolveDerivedPollOutcome({ ready: false, timedOut: true, hasAbrMaster: true }),
    'fallback-hls',
  );
  assert.equal(
    resolveDerivedPollOutcome({ ready: false, timedOut: true, hasAbrMaster: false }),
    'keep-origin',
  );
});

test('keepalive renewal runs only for HLS, non-origin, or pending low clarity', () => {
  assert.equal(
    shouldRenewLiveAbr({
      isRoomLive: true,
      effectiveProtocol: 'flv',
      qualityId: 'origin',
      pendingDerivedQuality: null,
    }),
    false,
  );
  assert.equal(
    shouldRenewLiveAbr({
      isRoomLive: false,
      effectiveProtocol: 'hls',
      qualityId: '720p',
    }),
    false,
  );
  assert.equal(
    shouldRenewLiveAbr({
      isRoomLive: true,
      effectiveProtocol: 'hls',
      qualityId: 'origin',
    }),
    true,
  );
  assert.equal(
    shouldRenewLiveAbr({
      isRoomLive: true,
      effectiveProtocol: 'flv',
      qualityId: '480p',
    }),
    true,
  );
  assert.equal(
    shouldRenewLiveAbr({
      isRoomLive: true,
      effectiveProtocol: 'flv',
      qualityId: 'origin',
      pendingDerivedQuality: '720p',
    }),
    true,
  );
});

test('HLS cold-start master refresh triggers only with origin single level and ready derivatives', () => {
  assert.equal(
    shouldRefreshHlsMaster({
      effectiveProtocol: 'hls',
      hlsLevelCount: 1,
      hasDerivedStreams: true,
    }),
    true,
  );
  assert.equal(
    shouldRefreshHlsMaster({
      effectiveProtocol: 'hls',
      hlsLevelCount: 1,
      hasDerivedStreams: false,
    }),
    false,
  );
  assert.equal(
    shouldRefreshHlsMaster({
      effectiveProtocol: 'hls',
      hlsLevelCount: 2,
      hasDerivedStreams: true,
    }),
    false,
  );
  assert.equal(
    shouldRefreshHlsMaster({
      effectiveProtocol: 'flv',
      hlsLevelCount: 1,
      hasDerivedStreams: true,
    }),
    false,
  );
});
