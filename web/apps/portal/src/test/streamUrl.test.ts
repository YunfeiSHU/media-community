import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  mapLiveSignedUrlToSrsProxy,
  mapVodSignedUrlToMinioProxy,
  normalizeLiveMasterHlsUrl,
  resolveCentrifugoWsUrl,
  resolveLiveQualityFlvUrl,
  resolveLiveStreamSources,
  resolveMinioAssetUrl,
  resolveVodHlsUrl,
  selectFirstReadyVodVideo,
} from '../lib/streamUrl.ts';

test('mapLiveSignedUrlToSrsProxy maps FLV/HLS signed URLs and preserves query', () => {
  assert.equal(
    mapLiveSignedUrlToSrsProxy(
      'https://aliyun-cdn.test/live/room_75fee.flv?auth_key=1797520630-abc-guest-123',
    ),
    '/srs-live/live/room_75fee.flv?auth_key=1797520630-abc-guest-123',
  );
  assert.equal(
    mapLiveSignedUrlToSrsProxy(
      'https://aliyun-cdn.test/live/room_75fee.m3u8?auth_key=token',
    ),
    '/srs-live/live/room_75fee.m3u8?auth_key=token',
  );
  // CDN provider hash prefixes are dropped; `/live/...` path is preserved.
  assert.equal(
    mapLiveSignedUrlToSrsProxy(
      'https://tencent-cdn.test/6b23fcf6/94a753288d/live/room_75fee.flv',
    ),
    '/srs-live/live/room_75fee.flv',
  );
  assert.equal(
    mapLiveSignedUrlToSrsProxy('/srs-live/live/room_75fee.flv?auth_key=x'),
    '/srs-live/live/room_75fee.flv?auth_key=x',
  );
  assert.equal(mapLiveSignedUrlToSrsProxy('https://cdn.test/not-a-stream.mp4'), '');
  assert.equal(mapLiveSignedUrlToSrsProxy(''), '');
  assert.equal(mapLiveSignedUrlToSrsProxy('   '), '');
});

test('resolveLiveStreamSources maps GSLB lines and falls back to SRS app/stream', () => {
  const sources = resolveLiveStreamSources(
    [
      {
        provider: 'aliyun',
        url: 'https://aliyun-cdn.test/live/room_1.flv?auth_key=a',
      },
      {
        provider: 'tencent',
        url: 'https://tencent-cdn.test/hash/live/room_1.flv',
      },
      { provider: 'bad', url: '' },
    ],
    [
      {
        provider: 'aliyun',
        url: 'https://aliyun-cdn.test/live/room_1.m3u8?auth_key=b',
      },
    ],
    'live',
    'room_1',
  );
  assert.equal(sources.flvUrl, '/srs-live/live/room_1.flv?auth_key=a');
  assert.equal(sources.hlsUrl, '/srs-live/live/room_1.m3u8?auth_key=b');
  assert.deepEqual(sources.flvUrls, [
    '/srs-live/live/room_1.flv?auth_key=a',
    '/srs-live/live/room_1.flv',
  ]);
  assert.deepEqual(sources.hlsUrls, ['/srs-live/live/room_1.m3u8?auth_key=b']);

  const fallback = resolveLiveStreamSources([], [], 'live', 'room_2');
  assert.equal(fallback.flvUrl, '/srs-live/live/room_2.flv');
  assert.equal(fallback.hlsUrl, '/srs-live/live/room_2.m3u8');
  assert.deepEqual(fallback.flvUrls, ['/srs-live/live/room_2.flv']);
  assert.deepEqual(fallback.hlsUrls, ['/srs-live/live/room_2.m3u8']);

  const empty = resolveLiveStreamSources(undefined, null, 'live', '');
  assert.deepEqual(empty, { flvUrl: '', hlsUrl: '', flvUrls: [], hlsUrls: [] });
});

test('resolveVodHlsUrl prefers /vod-media manifest and maps signed hls lines', () => {
  assert.equal(
    resolveVodHlsUrl(
      { hlsManifestPath: '/vod-media/vid_abc/master.m3u8' },
      [
        {
          url: 'https://aliyun-cdn.test/vod-media/vid_other/master.m3u8?auth_key=x',
        },
      ],
    ),
    '/minio-vod/vod-media/vid_abc/master.m3u8',
  );
  assert.equal(
    resolveVodHlsUrl(
      { hlsManifestPath: '' },
      [
        { url: 'https://cdn.test/noise/vod-media/vid_signed/master.m3u8?auth_key=x' },
      ],
    ),
    '/minio-vod/vod-media/vid_signed/master.m3u8',
  );
  assert.equal(
    resolveVodHlsUrl(null, [
      'https://cdn.test/other/vid_signed/master.m3u8',
    ]),
    '',
  );
  assert.equal(resolveVodHlsUrl({ hlsManifestPath: '/dash/manifest.mpd' }, []), '');
});

test('resolveMinioAssetUrl maps cover and hls asset paths to /minio-vod', () => {
  assert.equal(
    resolveMinioAssetUrl('/vod-media/vid_1/cover.jpg'),
    '/minio-vod/vod-media/vid_1/cover.jpg',
  );
  assert.equal(
    resolveMinioAssetUrl('/minio-vod/vod-media/vid_1/cover.jpg'),
    '/minio-vod/vod-media/vid_1/cover.jpg',
  );
  assert.equal(
    resolveMinioAssetUrl('http://127.0.0.1:9000/vod-media/vid_1/cover.jpg'),
    '/minio-vod/vod-media/vid_1/cover.jpg',
  );
  assert.equal(resolveMinioAssetUrl(''), '');
  assert.equal(resolveMinioAssetUrl(null), '');
  assert.equal(resolveMinioAssetUrl('/other/path.jpg'), '/other/path.jpg');
  assert.equal(
    mapVodSignedUrlToMinioProxy('/vod-media/vid_1/master.m3u8'),
    '/minio-vod/vod-media/vid_1/master.m3u8',
  );
});

test('selectFirstReadyVodVideo picks first ready MinIO asset and ignores non-ready', () => {
  assert.equal(selectFirstReadyVodVideo([]), null);
  assert.equal(
    selectFirstReadyVodVideo([
      { videoId: 'transcoding', status: 'transcoding' },
      { videoId: 'failed', status: 'failed' },
    ]),
    null,
  );
  const selected = selectFirstReadyVodVideo([
    { videoId: 'auditing', status: 'auditing' },
    { videoId: 'ready_no_manifest', status: 'ready', hlsManifestPath: '' },
    {
      videoId: 'ready_minio',
      status: 'ready',
      hlsManifestPath: '/vod-media/vid_123/master.m3u8',
    },
  ]);
  assert.equal(selected?.videoId, 'ready_minio');
  const rawSelected = selectFirstReadyVodVideo([
    { videoId: 'raw_ready', status: 'VIDEO_STATUS_READY' },
  ]);
  assert.equal(rawSelected?.videoId, 'raw_ready');
});

test('resolveCentrifugoWsUrl maps absolute and relative WS endpoints to proxy path', () => {
  assert.equal(
    resolveCentrifugoWsUrl('ws://localhost:8100/connection/websocket'),
    '/centrifugo-ws/connection/websocket',
  );
  assert.equal(
    resolveCentrifugoWsUrl('/connection/websocket'),
    '/centrifugo-ws/connection/websocket',
  );
  assert.equal(
    resolveCentrifugoWsUrl('ws://localhost:8100/centrifugo-ws/connection/websocket'),
    '/centrifugo-ws/connection/websocket',
  );
  assert.equal(
    resolveCentrifugoWsUrl('ws://localhost:8100/connection/websocket?format=json'),
    '/centrifugo-ws/connection/websocket?format=json',
  );
  assert.equal(resolveCentrifugoWsUrl(''), '');
  assert.equal(resolveCentrifugoWsUrl('   '), '');

  assert.equal(
    resolveCentrifugoWsUrl('ws://localhost:8100/connection/websocket', {
      protocol: 'http:',
      host: '127.0.0.1:5173',
    }),
    'ws://127.0.0.1:5173/centrifugo-ws/connection/websocket',
  );
  assert.equal(
    resolveCentrifugoWsUrl('/connection/websocket', {
      protocol: 'https:',
      host: 'portal.example.com',
    }),
    'wss://portal.example.com/centrifugo-ws/connection/websocket',
  );
});

test('resolveLiveQualityFlvUrl switches origin/auto to origin FLV and rungs to derivative FLV', () => {
  const base = '/srs-live/live/room_abc.flv';
  assert.equal(
    resolveLiveQualityFlvUrl(base, 'live', 'room_abc', 'origin'),
    base,
  );
  assert.equal(
    resolveLiveQualityFlvUrl(base, 'live', 'room_abc', 'auto'),
    base,
  );
  assert.equal(
    resolveLiveQualityFlvUrl(base, 'live', 'room_abc', '720p'),
    '/srs-live/live/room_abc_720p.flv',
  );
  assert.equal(
    resolveLiveQualityFlvUrl(base, 'live', 'room_abc', '480P'),
    '/srs-live/live/room_abc_480p.flv',
  );
  assert.equal(
    resolveLiveQualityFlvUrl(base, 'live-app', 'room_abc', '_360p'),
    '/srs-live/live-app/room_abc_360p.flv',
  );
  assert.equal(
    resolveLiveQualityFlvUrl(base, 'live', 'room_abc', '1080p'),
    base,
  );
  // Missing app/stream can be recovered from the base SRS proxy URL.
  assert.equal(
    resolveLiveQualityFlvUrl('/srs-live/live/room_abc.flv?auth_key=x', '', '', '720p'),
    '/srs-live/live/room_abc_720p.flv',
  );
  assert.equal(resolveLiveQualityFlvUrl('', 'live', 'room_abc', 'origin'), '');
});

test('normalizeLiveMasterHlsUrl keeps same-origin API/relative paths and rejects junk', () => {
  assert.equal(
    normalizeLiveMasterHlsUrl(' /api/v1/live/rooms/room_1/master.m3u8 '),
    '/api/v1/live/rooms/room_1/master.m3u8',
  );
  assert.equal(
    normalizeLiveMasterHlsUrl(
      'http://127.0.0.1:18080/api/v1/live/rooms/room_1/master.m3u8?v=2',
    ),
    '/api/v1/live/rooms/room_1/master.m3u8?v=2',
  );
  assert.equal(
    normalizeLiveMasterHlsUrl('api/v1/live/rooms/room_1/master.m3u8'),
    '/api/v1/live/rooms/room_1/master.m3u8',
  );
  assert.equal(
    normalizeLiveMasterHlsUrl('master.m3u8', 'room_1'),
    '/api/v1/live/rooms/room_1/master.m3u8',
  );
  assert.equal(
    normalizeLiveMasterHlsUrl('/srs-live/live/room_1.m3u8#frag'),
    '/srs-live/live/room_1.m3u8',
  );
  assert.equal(normalizeLiveMasterHlsUrl(''), '');
  assert.equal(normalizeLiveMasterHlsUrl(null), '');
  assert.equal(normalizeLiveMasterHlsUrl(undefined), '');
  assert.equal(normalizeLiveMasterHlsUrl('javascript:alert(1)'), '');
  assert.equal(normalizeLiveMasterHlsUrl('//evil.test/api/v1/live/rooms/room_1/master.m3u8'), '');
  assert.equal(normalizeLiveMasterHlsUrl('/api/v1/../secret/master.m3u8'), '');
  assert.equal(normalizeLiveMasterHlsUrl('/api/v1/live/rooms/room_1/other.txt'), '');
  assert.equal(normalizeLiveMasterHlsUrl('master.m3u8'), '');
});
