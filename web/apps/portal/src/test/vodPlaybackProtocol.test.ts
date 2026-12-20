import { test } from 'node:test';
import assert from 'node:assert/strict';
import { resolveVodDashUrl } from '../lib/streamUrl.ts';
import {
  buildShakaClearKeyConfig,
  mapShakaVariantTracksToLevels,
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
