import { test } from 'node:test';
import assert from 'node:assert/strict';
import { resolveVodDashUrl } from '../lib/streamUrl.ts';
import {
  buildQualityOptionsFromHlsLevels,
  resolveHlsLevelIndex,
} from '../lib/qualityControl.ts';
import {
  buildShakaClearKeyConfig,
  mapShakaVariantTracksToLevels,
  resolveShakaStartTime,
  selectVodPlaybackSource,
} from '../utils/vodPlaybackProtocol.ts';

test('resolveVodDashUrl prefers /vod-media dashManifestPath and maps signed dash lines', () => {
  assert.equal(
    resolveVodDashUrl(
      { dashManifestPath: '/vod-media/vid_abc/cmaf/manifest.mpd' },
      [{ url: 'https://cdn.test/vod-media/vid_other/cmaf/manifest.mpd?auth_key=x' }],
    ),
    '/minio-vod/vod-media/vid_abc/cmaf/manifest.mpd',
  );
  assert.equal(
    resolveVodDashUrl({ dashManifestPath: 'vod-media/vid_rel/cmaf/manifest.mpd' }, []),
    '/minio-vod/vod-media/vid_rel/cmaf/manifest.mpd',
  );
  assert.equal(
    resolveVodDashUrl(
      { dashManifestPath: '' },
      [
        { url: 'https://cdn.test/noise/vod-media/vid_signed/cmaf/manifest.mpd?auth_key=x' },
      ],
    ),
    '/minio-vod/vod-media/vid_signed/cmaf/manifest.mpd',
  );
  assert.equal(
    resolveVodDashUrl(null, [
      'https://cdn.test/vod-media/vid_2/cmaf/manifest.mpd?auth_key=y',
    ]),
    '/minio-vod/vod-media/vid_2/cmaf/manifest.mpd',
  );
  // Signed HLS lines are ignored for the DASH resolver.
  assert.equal(
    resolveVodDashUrl(
      { dashManifestPath: '' },
      [{ url: 'https://cdn.test/vod-media/vid_hls/master.m3u8?auth_key=x' }],
    ),
    '',
  );
  assert.equal(resolveVodDashUrl({ dashManifestPath: '/dash/manifest.mpd' }, []), '');
  assert.equal(resolveVodDashUrl(null, null), '');
});

test('selectVodPlaybackSource picks DASH on Shaka/MSE browsers and native HLS on Safari', () => {
  const dashUrl = '/minio-vod/vod-media/vid_1/cmaf/manifest.mpd';
  const hlsUrl = '/minio-vod/vod-media/vid_1/master.m3u8';

  // Chrome / Edge / Firefox (MSE + Shaka supported) prefer DASH.
  assert.deepEqual(
    selectVodPlaybackSource({
      dashUrl,
      hlsUrl,
      shakaSupported: true,
      preferNativeHls: false,
    }),
    { streamType: 'dash', url: dashUrl },
  );

  // Safari / iOS native HLS takes priority even if DASH exists.
  assert.deepEqual(
    selectVodPlaybackSource({
      dashUrl,
      hlsUrl,
      shakaSupported: true,
      preferNativeHls: true,
    }),
    { streamType: 'hls', url: hlsUrl },
  );

  // Safari prefers HLS only when an HLS URL is actually available.
  assert.deepEqual(
    selectVodPlaybackSource({
      dashUrl,
      hlsUrl: '',
      shakaSupported: true,
      preferNativeHls: true,
    }),
    { streamType: 'dash', url: dashUrl },
  );

  // No MPD (or Shaka unsupported) falls back to HLS.
  assert.deepEqual(
    selectVodPlaybackSource({
      dashUrl: '',
      hlsUrl,
      shakaSupported: true,
      preferNativeHls: false,
    }),
    { streamType: 'hls', url: hlsUrl },
  );
  assert.deepEqual(
    selectVodPlaybackSource({
      dashUrl,
      hlsUrl,
      shakaSupported: false,
      preferNativeHls: false,
    }),
    { streamType: 'hls', url: hlsUrl },
  );
  assert.deepEqual(
    selectVodPlaybackSource({
      dashUrl: '   ',
      hlsUrl: ` ${hlsUrl} `,
      shakaSupported: true,
      preferNativeHls: false,
    }),
    { streamType: 'hls', url: hlsUrl },
  );
  assert.deepEqual(
    selectVodPlaybackSource({
      dashUrl: '',
      hlsUrl: '',
      shakaSupported: true,
      preferNativeHls: true,
    }),
    { streamType: 'hls', url: '' },
  );
  assert.deepEqual(
    selectVodPlaybackSource({
      dashUrl,
      hlsUrl: '',
      shakaSupported: false,
      preferNativeHls: false,
    }),
    { streamType: 'hls', url: '' },
  );
});

test('buildShakaClearKeyConfig builds ClearKey license URL and contract headers', () => {
  const config = buildShakaClearKeyConfig({
    enabled: true,
    videoId: 'vid_123',
    playToken: 'tok+abc/def',
  });
  assert.equal(config.enabled, true);
  assert.equal(config.keySystem, 'org.w3.clearkey');
  assert.equal(
    config.licenseUrl,
    '/drm/v1/clearkey?video_id=vid_123&play_token=tok%2Babc%2Fdef',
  );
  assert.deepEqual(config.headers, {
    'X-Video-ID': 'vid_123',
    'X-Play-Token': 'tok+abc/def',
  });

  const custom = buildShakaClearKeyConfig({
    enabled: true,
    videoId: 'vid_9',
    playToken: 'token_9',
    licenseEndpoint: 'https://drm.example.test/license?region=east',
  });
  assert.equal(
    custom.licenseUrl,
    'https://drm.example.test/license?region=east&video_id=vid_9&play_token=token_9',
  );

  const disabled = buildShakaClearKeyConfig({
    enabled: false,
    videoId: 'vid_123',
    playToken: 'tok',
  });
  assert.equal(disabled.enabled, false);
  assert.equal(disabled.licenseUrl, '');
  assert.deepEqual(disabled.headers, {});

  const missingToken = buildShakaClearKeyConfig({
    enabled: true,
    videoId: 'vid_123',
    playToken: '',
  });
  assert.equal(missingToken.licenseUrl, '');
  assert.deepEqual(missingToken.headers, { 'X-Video-ID': 'vid_123' });
  assert.equal(buildShakaClearKeyConfig(null).enabled, false);
});

test('mapShakaVariantTracksToLevels sorts, deduplicates and keeps stable track ids', () => {
  const tracks = [
    {
      id: 3,
      height: 720,
      width: 1280,
      bandwidth: 2_000_000,
      videoCodec: 'avc1.4d401f',
      label: '720p',
    },
    {
      id: 1,
      height: 1080,
      width: 1920,
      bandwidth: 4_500_000,
      videoCodec: 'avc1.640028',
    },
    {
      // Duplicate height/bandwidth variant (e.g. another audio track).
      id: 2,
      height: 1080,
      width: 1920,
      bandwidth: 4_500_000,
      videoCodec: 'avc1.640028',
    },
    {
      id: 4,
      height: 480,
      width: 854,
      videoBandwidth: 800_000,
      audioBandwidth: 128_000,
      codecs: 'avc1.42e01e, mp4a.40.2',
    },
    {
      id: 5,
      height: null,
      width: null,
      bandwidth: 0,
    },
  ];

  const levels = mapShakaVariantTracksToLevels(tracks);
  assert.equal(levels.length, 3);
  assert.deepEqual(
    levels.map((level) => ({
      levelIndex: level.levelIndex,
      trackId: level.trackId,
      height: level.height,
      width: level.width,
      bitrate: level.bitrate,
      videoCodec: level.videoCodec,
      name: level.name,
    })),
    [
      {
        levelIndex: 0,
        trackId: 1,
        height: 1080,
        width: 1920,
        bitrate: 4_500_000,
        videoCodec: 'avc1.640028',
        name: '',
      },
      {
        levelIndex: 1,
        trackId: 3,
        height: 720,
        width: 1280,
        bitrate: 2_000_000,
        videoCodec: 'avc1.4d401f',
        name: '720p',
      },
      {
        levelIndex: 2,
        trackId: 4,
        height: 480,
        width: 854,
        bitrate: 928_000,
        videoCodec: 'avc1.42e01e',
        name: '',
      },
    ],
  );

  // Re-mapping yields the same stable ordering/indexes.
  assert.deepEqual(
    mapShakaVariantTracksToLevels(tracks).map((level) => [
      level.levelIndex,
      level.trackId,
    ]),
    [
      [0, 1],
      [1, 3],
      [2, 4],
    ],
  );
  assert.deepEqual(mapShakaVariantTracksToLevels(null), []);
});

test('mapShakaVariantTracksToLevels normalizes 1088 heights to 1080 while preserving track ids', () => {
  const tracks = [
    {
      id: 7,
      height: 1088,
      width: 1920,
      bandwidth: 4_500_000,
      videoCodec: 'avc1.640028',
      label: '1080p',
    },
    {
      // Same normalized height/bandwidth as track 7 -> deduplicated.
      id: 8,
      height: 1080,
      width: 1920,
      bandwidth: 4_500_000,
      videoCodec: 'avc1.640028',
      label: '1080p',
    },
    {
      id: 9,
      height: 1088,
      width: 1920,
      bandwidth: 3_500_000,
      videoCodec: 'hvc1.1.6.L120.90',
      label: '1080p_hevc',
    },
    {
      id: 10,
      height: 720,
      width: 1280,
      bandwidth: 2_500_000,
      videoCodec: 'avc1.64001f',
    },
  ];

  const levels = mapShakaVariantTracksToLevels(tracks);
  assert.deepEqual(
    levels.map((level) => [level.levelIndex, level.trackId, level.height, level.width]),
    [
      [0, 7, 1080, 1920],
      [1, 9, 1080, 1920],
      [2, 10, 720, 1280],
    ],
  );
  const options = buildQualityOptionsFromHlsLevels(levels);
  assert.deepEqual(
    options.map((option) => option.id),
    ['auto', '1080p', '1080p_hevc', '720p'],
  );
  assert.equal(options[1]?.label, '1080P');
  assert.equal(options[1]?.detail, '1920×1080 · H.264 · 4.5 Mbps');
  assert.equal(resolveHlsLevelIndex(levels, '1080p'), 0);
  assert.equal(levels[resolveHlsLevelIndex(levels, '1080p')]?.trackId, 7);
  assert.equal(resolveHlsLevelIndex(levels, '1080p_hevc'), 1);
  assert.equal(levels[resolveHlsLevelIndex(levels, '1080p_hevc')]?.trackId, 9);
  assert.equal(resolveHlsLevelIndex(levels, '1920x1080'), 0);
  assert.equal(levels[resolveHlsLevelIndex(levels, '1920x1080')]?.trackId, 7);
});

test('resolveShakaStartTime prioritizes pending resume, then initial position, and rejects invalid values', () => {
  assert.deepEqual(resolveShakaStartTime({ pendingResumeTime: 625 }), {
    startTime: 625,
    source: 'pending',
  });
  // Pending resume (e.g. CDN line switch) wins over the initial resume position.
  assert.deepEqual(
    resolveShakaStartTime({ pendingResumeTime: 300, initialPositionSec: 625 }),
    { startTime: 300, source: 'pending' },
  );
  assert.deepEqual(resolveShakaStartTime({ initialPositionSec: 625 }), {
    startTime: 625,
    source: 'initial',
  });
  assert.deepEqual(
    resolveShakaStartTime({ initialPositionSec: 625, initialSeekApplied: false }),
    { startTime: 625, source: 'initial' },
  );
  // Initial resume is applied only once per resume key.
  assert.deepEqual(
    resolveShakaStartTime({ initialPositionSec: 625, initialSeekApplied: true }),
    { startTime: undefined, source: 'none' },
  );
  assert.deepEqual(
    resolveShakaStartTime({
      pendingResumeTime: 300,
      initialPositionSec: 625,
      initialSeekApplied: true,
    }),
    { startTime: 300, source: 'pending' },
  );
  for (const invalid of [
    0,
    -5,
    Number.NaN,
    Number.POSITIVE_INFINITY,
    Number.NEGATIVE_INFINITY,
    null,
    undefined,
  ]) {
    assert.deepEqual(
      resolveShakaStartTime({
        pendingResumeTime: invalid,
        initialPositionSec: invalid,
      }),
      { startTime: undefined, source: 'none' },
    );
  }
  // Invalid pending resume falls through to the initial resume position.
  assert.deepEqual(
    resolveShakaStartTime({ pendingResumeTime: 0, initialPositionSec: 625 }),
    { startTime: 625, source: 'initial' },
  );
});
