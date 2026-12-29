import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  SRS_STREAMS_ENDPOINT,
  fetchSrsActiveStreams,
  findSrsAbrStreamsForRoom,
  findSrsStreamForRoom,
  formatSrsStreamMeta,
  parseDerivedSrsStreamName,
  parseSrsStreamsResponse,
  pickActiveRoomStream,
  srsStreamToLiveRoom,
  srsViewerCount,
} from '../lib/srsStreams.ts';

const SAMPLE_PAYLOAD = {
  code: 0,
  server: 'vid-test',
  streams: [
    {
      id: 'vid-1',
      name: 'room_75fee3fa2e32',
      app: 'live',
      url: '/live/room_75fee3fa2e32',
      live_ms: 1797520026588,
      recv_bytes: 58539161,
      kbps: { recv_30s: 2833, send_30s: 0 },
      clients: 11,
      publish: { active: true, cid: 'cid-1' },
      video: { codec: 'H264', width: 1920, height: 1080 },
      audio: { codec: 'AAC' },
    },
    {
      id: 'vid-2',
      name: 'room_5ec43fe7fffe',
      app: 'live',
      url: '/live/room_5ec43fe7fffe',
      kbps: { recv_30s: 2749, send_30s: 0 },
      publish: { active: true, cid: 'cid-2' },
      video: { codec: 'H264', width: 1920, height: 1080 },
    },
    {
      id: 'vid-3',
      name: 'room_offline',
      app: 'live',
      publish: { active: false },
    },
    {
      id: 'vid-4',
      name: '',
      app: 'live',
      publish: { active: true },
    },
  ],
};

test('parseSrsStreamsResponse keeps active streams with bitrate/resolution metadata', () => {
  const streams = parseSrsStreamsResponse(SAMPLE_PAYLOAD);
  assert.equal(streams.length, 2);
  assert.equal(streams[0]?.name, 'room_75fee3fa2e32');
  assert.equal(streams[0]?.app, 'live');
  assert.equal(streams[0]?.bitrateKbps, 2833);
  assert.equal(streams[0]?.width, 1920);
  assert.equal(streams[0]?.height, 1080);
  assert.equal(streams[0]?.videoCodec, 'H264');
  assert.equal(streams[0]?.roomId, 'room_75fee3fa2e32');
  assert.equal(streams[0]?.clients, 11);
  assert.equal(streams[1]?.audioCodec, '');
  assert.equal(streams[1]?.clients, 0);
  assert.equal(formatSrsStreamMeta(streams[0]!), '1920×1080 · 2833 kbps · H264');
  assert.deepEqual(parseSrsStreamsResponse(null), []);
  assert.deepEqual(parseSrsStreamsResponse({ code: 0, streams: 'bad' }), []);
});

test('srsViewerCount subtracts the active publisher and clamps at zero', () => {
  const streams = parseSrsStreamsResponse(SAMPLE_PAYLOAD);
  assert.equal(srsViewerCount(streams[0]), 10);
  assert.equal(
    srsViewerCount({ clients: 8, active: false }),
    8,
  );
  assert.equal(srsViewerCount({ clients: 1, active: true }), 0);
  assert.equal(srsViewerCount({ clients: 0, active: true }), 0);
  assert.equal(srsViewerCount({ clients: -4, active: false }), 0);
  assert.equal(srsViewerCount(null), 0);
  assert.equal(srsViewerCount(undefined), 0);
});

test('pickActiveRoomStream prefers active room_* in live app', () => {
  const streams = parseSrsStreamsResponse(SAMPLE_PAYLOAD);
  assert.equal(pickActiveRoomStream(streams)?.name, 'room_75fee3fa2e32');
  assert.equal(
    pickActiveRoomStream([
      { ...streams[0]!, name: 'non_room', app: 'live' },
      { ...streams[1]!, name: 'room_app_other', app: 'other' },
    ])?.name,
    'room_app_other',
  );
  assert.equal(pickActiveRoomStream([{ ...streams[0]!, name: 'camera_1' }]), null);
  assert.equal(pickActiveRoomStream([]), null);
});

test('findSrsStreamForRoom matches srsStream/roomId and app; srsStreamToLiveRoom maps fields', () => {
  const streams = parseSrsStreamsResponse(SAMPLE_PAYLOAD);
  assert.equal(
    findSrsStreamForRoom(streams, {
      roomId: 'room_5ec43fe7fffe',
      srsApp: 'live',
      srsStream: 'room_5ec43fe7fffe',
    })?.name,
    'room_5ec43fe7fffe',
  );
  assert.equal(
    findSrsStreamForRoom(streams, { roomId: 'room_missing' }),
    null,
  );
  assert.equal(findSrsStreamForRoom(streams, null), null);

  const room = srsStreamToLiveRoom(streams[0]!);
  assert.equal(room.roomId, 'room_75fee3fa2e32');
  assert.equal(room.srsApp, 'live');
  assert.equal(room.srsStream, 'room_75fee3fa2e32');
  assert.equal(room.status, 'live');
});

test('fetchSrsActiveStreams calls /srs-api/api/v1/streams/ and parses payload', async () => {
  const calls: Array<{ url: string; accept: string | null }> = [];
  const fetchImpl: typeof fetch = async (input) => {
    const headers = new Headers();
    headers.set('content-type', 'application/json');
    calls.push({
      url: String(input),
      accept: headers.get('accept'),
    });
    return new Response(JSON.stringify(SAMPLE_PAYLOAD), {
      status: 200,
      headers: { 'Content-Type': 'application/json' },
    });
  };
  const streams = await fetchSrsActiveStreams({ fetchImpl, timeoutMs: 500 });
  assert.equal(streams.length, 2);
  assert.equal(calls.length, 1);
  assert.equal(calls[0]?.url, SRS_STREAMS_ENDPOINT);
  assert.equal(SRS_STREAMS_ENDPOINT, '/srs-api/api/v1/streams/');
});

test('fetchSrsActiveStreams surfaces HTTP errors', async () => {
  const failingFetch: typeof fetch = async () =>
    new Response('nope', { status: 502 });
  await assert.rejects(
    () => fetchSrsActiveStreams({ fetchImpl: failingFetch }),
    /SRS 活跃流探测失败：HTTP 502/,
  );
  const networkFetch: typeof fetch = async () => {
    throw new Error('connect ECONNREFUSED');
  };
  await assert.rejects(
    () => fetchSrsActiveStreams({ fetchImpl: networkFetch }),
    /connect ECONNREFUSED/,
  );
});

test('parseDerivedSrsStreamName recognizes only 720p/480p/360p MOT suffixes', () => {
  assert.deepEqual(parseDerivedSrsStreamName('room_75fee3fa2e32_720p'), {
    baseStream: 'room_75fee3fa2e32',
    quality: '720p',
  });
  assert.deepEqual(parseDerivedSrsStreamName('room_abc_480P'), {
    baseStream: 'room_abc',
    quality: '480p',
  });
  assert.deepEqual(parseDerivedSrsStreamName('room_abc_360p'), {
    baseStream: 'room_abc',
    quality: '360p',
  });
  assert.equal(parseDerivedSrsStreamName('room_abc'), null);
  assert.equal(parseDerivedSrsStreamName('room_abc_1080p'), null);
  assert.equal(parseDerivedSrsStreamName('room_abc_720p_extra'), null);
  assert.equal(parseDerivedSrsStreamName('_720p'), null);
  assert.equal(parseDerivedSrsStreamName(''), null);
});

test('findSrsAbrStreamsForRoom returns origin and active derivatives sorted high-to-low', () => {
  const streams = parseSrsStreamsResponse({
    code: 0,
    streams: [
      {
        name: 'room_abc',
        app: 'live',
        kbps: { recv_30s: 4000 },
        publish: { active: true },
        video: { codec: 'H264', width: 1920, height: 1080 },
      },
      {
        name: 'room_abc_360p',
        app: 'live',
        kbps: { recv_30s: 600 },
        publish: { active: true },
        video: { codec: 'H264', width: 640, height: 360 },
      },
      {
        name: 'room_abc_720p',
        app: 'live',
        kbps: { recv_30s: 2500 },
        publish: { active: true },
        video: { codec: 'H264', width: 1280, height: 720 },
      },
      {
        name: 'room_abc_480p',
        app: 'live',
        kbps: { recv_30s: 1000 },
        publish: { active: true },
        video: { codec: 'H264', width: 854, height: 480 },
      },
      {
        name: 'room_abc_1080p',
        app: 'live',
        publish: { active: true },
      },
      {
        name: 'room_other_720p',
        app: 'live',
        publish: { active: true },
      },
      {
        name: 'room_abc_720p',
        app: 'other',
        publish: { active: true },
      },
    ],
  });
  assert.equal(
    streams.find((stream) => stream.name === 'room_abc_720p')?.roomId,
    '',
  );
  const abr = findSrsAbrStreamsForRoom(streams, {
    roomId: 'room_abc',
    srsApp: 'live',
    srsStream: 'room_abc',
  });
  assert.equal(abr.origin?.name, 'room_abc');
  assert.deepEqual(
    abr.derived.map((item) => item.quality),
    ['720p', '480p', '360p'],
  );
  assert.deepEqual(
    abr.derived.map((item) => item.stream.name),
    ['room_abc_720p', 'room_abc_480p', 'room_abc_360p'],
  );

  const withoutOrigin = findSrsAbrStreamsForRoom(
    streams.filter((stream) => stream.name !== 'room_abc'),
    { roomId: 'room_abc', srsApp: 'live', srsStream: 'room_abc' },
  );
  assert.equal(withoutOrigin.origin, null);
  assert.deepEqual(
    withoutOrigin.derived.map((item) => item.quality),
    ['720p', '480p', '360p'],
  );
  assert.deepEqual(findSrsAbrStreamsForRoom(streams, null), {
    origin: null,
    derived: [],
  });
});

test('pickActiveRoomStream and findSrsStreamForRoom ignore MOT derivatives', () => {
  const streams = parseSrsStreamsResponse({
    streams: [
      { name: 'room_abc_720p', app: 'live', publish: { active: true } },
      { name: 'room_abc_480p', app: 'live', publish: { active: true } },
    ],
  });
  assert.equal(pickActiveRoomStream(streams), null);
  assert.equal(
    findSrsStreamForRoom(streams, {
      roomId: 'room_abc',
      srsApp: 'live',
      srsStream: 'room_abc',
    }),
    null,
  );

  const withOrigin = parseSrsStreamsResponse({
    streams: [
      { name: 'room_abc_720p', app: 'live', publish: { active: true } },
      { name: 'room_abc', app: 'live', publish: { active: true } },
    ],
  });
  assert.equal(pickActiveRoomStream(withOrigin)?.name, 'room_abc');
  assert.equal(
    findSrsStreamForRoom(withOrigin, {
      roomId: 'room_abc',
      srsApp: 'live',
      srsStream: 'room_abc',
    })?.name,
    'room_abc',
  );
});

test('SRS failures must not be treated as an empty live list', async () => {
  for (const data of ['invalid', '{}', '{"code":100,"streams":[]}']) {
    await assert.rejects(fetchSrsActiveStreams({ fetchImpl: async () => new Response(data) }), /有效的推流列表/);
  }
});
