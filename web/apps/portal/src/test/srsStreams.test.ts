import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  SRS_STREAMS_ENDPOINT,
  fetchSrsActiveStreams,
  findSrsStreamForRoom,
  formatSrsStreamMeta,
  parseSrsStreamsResponse,
  pickActiveRoomStream,
  srsStreamToLiveRoom,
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
  assert.equal(streams[1]?.audioCodec, '');
  assert.equal(formatSrsStreamMeta(streams[0]!), '1920×1080 · 2833 kbps · H264');
  assert.deepEqual(parseSrsStreamsResponse(null), []);
  assert.deepEqual(parseSrsStreamsResponse({ code: 0, streams: 'bad' }), []);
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
