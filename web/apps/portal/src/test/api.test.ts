import { test } from 'node:test';
import assert from 'node:assert/strict';
import { ApiError, PortalApiClient, buildQuery, isNotFoundError } from '../lib/api.ts';

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

test('buildQuery skips empty values and encodes params', () => {
  assert.equal(buildQuery({}), '');
  assert.equal(
    buildQuery({ 'page.page': 2, 'page.pageSize': 20, ownerUid: 'u 1', onlyReady: true, skip: undefined, nil: null, blank: '' }),
    '?page.page=2&page.pageSize=20&ownerUid=u+1&onlyReady=true',
  );
});

test('ApiError and isNotFoundError identify 404 / NOT_FOUND errors', () => {
  const error = new ApiError('missing room', { status: 404, reason: 'ROOM_NOT_FOUND', code: 5 });
  assert.equal(error.name, 'ApiError');
  assert.equal(error.status, 404);
  assert.equal(error.reason, 'ROOM_NOT_FOUND');
  assert.equal(error.code, 5);
  assert.equal(error.isNetworkError, false);
  assert.equal(isNotFoundError(error), true);
  assert.equal(isNotFoundError(new ApiError('timeout', { status: 0, isNetworkError: true })), false);
  assert.equal(isNotFoundError(new Error('boom')), false);
});

test('PortalApiClient calls all BFF and QoE endpoints with expected payloads', async () => {
  const calls: Array<{ url: string; init: RequestInit | undefined }> = [];
  const fetchImpl: typeof fetch = async (input, init) => {
    calls.push({ url: String(input), init });
    return jsonResponse({ ok: true });
  };
  const client = new PortalApiClient({ baseUrl: 'http://bff.test/', fetchImpl, timeoutMs: 2000 });

  await client.listVodVideos({ page: 2, pageSize: 50, ownerUid: 'uid_1', onlyReady: true });
  assert.equal(
    calls[0]?.url,
    'http://bff.test/api/v1/vod/videos?page.page=2&page.pageSize=50&ownerUid=uid_1&onlyReady=true',
  );
  assert.equal(calls[0]?.init?.method, undefined);
  assert.equal(new Headers(calls[0]?.init?.headers).get('accept'), 'application/json');

  await client.getVodPlayback('vod/1', { region: 'east', isp: 'telecom', hevcSupported: true });
  assert.equal(
    calls[1]?.url,
    'http://bff.test/api/v1/vod/videos/vod%2F1/playback?region=east&isp=telecom&hevcSupported=true',
  );

  await client.createVodUpload({
    title: 'Test',
    filename: 'a.mp4',
    sizeBytes: 1024,
    sha256: 'abc',
    enableDrm: true,
  });
  assert.equal(calls[2]?.url, 'http://bff.test/api/v1/vod/uploads');
  assert.equal(calls[2]?.init?.method, 'POST');
  assert.equal(new Headers(calls[2]?.init?.headers).get('content-type'), 'application/json');
  assert.deepEqual(JSON.parse(String(calls[2]?.init?.body)), {
    title: 'Test',
    filename: 'a.mp4',
    sizeBytes: 1024,
    sha256: 'abc',
    enableDrm: true,
  });

  await client.completeVodUpload('vod_1', 'raw/vod_1/a.mp4');
  assert.equal(calls[3]?.url, 'http://bff.test/api/v1/vod/videos/vod_1/complete');
  assert.deepEqual(JSON.parse(String(calls[3]?.init?.body)), { rawObjectKey: 'raw/vod_1/a.mp4' });

  await client.createLiveRoom({ title: 'Live', maxMicSlots: 9 });
  assert.equal(calls[4]?.url, 'http://bff.test/api/v1/live/rooms');
  assert.deepEqual(JSON.parse(String(calls[4]?.init?.body)), { title: 'Live', maxMicSlots: 9 });

  await client.enterLiveRoom('room_1', { region: 'east', isp: 'unicom', hevcSupported: false });
  assert.equal(
    calls[5]?.url,
    'http://bff.test/api/v1/live/rooms/room_1/enter?region=east&isp=unicom&hevcSupported=false',
  );

  await client.joinLinkMic('room_1');
  assert.equal(calls[6]?.url, 'http://bff.test/api/v1/live/rooms/room_1/link-mic/join');
  assert.equal(calls[6]?.init?.method, 'POST');

  await client.sendDanmaku('room_1', { content: 'hi', color: '#F8FAFC', mode: 1 });
  assert.equal(calls[7]?.url, 'http://bff.test/api/v1/interact/rooms/room_1/danmaku');
  assert.deepEqual(JSON.parse(String(calls[7]?.init?.body)), { content: 'hi', color: '#F8FAFC', mode: 1 });

  await client.sendGift('room_1', {
    receiverUid: 'anchor',
    giftId: 'heart',
    quantity: 1,
    idempotencyKey: 'key_1',
  });
  assert.equal(calls[8]?.url, 'http://bff.test/api/v1/interact/rooms/room_1/gifts');
  assert.deepEqual(JSON.parse(String(calls[8]?.init?.body)), {
    receiverUid: 'anchor',
    giftId: 'heart',
    quantity: 1,
    idempotencyKey: 'key_1',
  });

  const events = [
    {
      session_id: 's1',
      resource_id: 'r1',
      user_uid: 'u1',
      cdn_provider: 'aliyun',
      region: 'east',
      isp: 'telecom',
      player_kernel: 'shaka',
      codec: 'hevc',
      ttff_ms: 412,
      stall_count: 0,
      stall_duration_ms: 0,
      error_code: 0,
      switched_cdn: false,
      timestamp_ms: 1700000000000,
    },
  ];
  await client.reportQoe(events);
  assert.equal(calls[9]?.url, 'http://bff.test/qoe/v1/report');
  assert.deepEqual(JSON.parse(String(calls[9]?.init?.body)), { events });
});

test('PortalApiClient calls all four watch history endpoints', async () => {
  const calls: Array<{ url: string; init: RequestInit | undefined }> = [];
  const fetchImpl: typeof fetch = async (input, init) => {
    calls.push({ url: String(input), init });
    return jsonResponse({ ok: true });
  };
  const client = new PortalApiClient({ baseUrl: 'http://bff.test', fetchImpl, timeoutMs: 2000 });

  await client.recordVodWatchHistory('vod/1', {
    episode: 2,
    positionSec: 120,
    durationSec: 600,
    title: '影片',
    coverPath: '/vod-media/cover.jpg',
  });
  assert.equal(calls[0]?.url, 'http://bff.test/api/v1/vod/history/vod%2F1');
  assert.equal(calls[0]?.init?.method, 'PUT');
  assert.equal(new Headers(calls[0]?.init?.headers).get('content-type'), 'application/json');
  assert.deepEqual(JSON.parse(String(calls[0]?.init?.body)), {
    episode: 2,
    positionSec: 120,
    durationSec: 600,
    title: '影片',
    coverPath: '/vod-media/cover.jpg',
  });

  await client.listVodWatchHistory({ page: 2, pageSize: 50, onlyUnfinished: true });
  assert.equal(
    calls[1]?.url,
    'http://bff.test/api/v1/vod/history?page.page=2&page.pageSize=50&onlyUnfinished=true',
  );
  assert.equal(calls[1]?.init?.method, undefined);

  await client.listVodWatchHistory();
  assert.equal(
    calls[2]?.url,
    'http://bff.test/api/v1/vod/history?page.page=1&page.pageSize=100',
  );

  await client.deleteVodWatchHistory('vod/1');
  assert.equal(calls[3]?.url, 'http://bff.test/api/v1/vod/history/vod%2F1');
  assert.equal(calls[3]?.init?.method, 'DELETE');
  assert.equal(calls[3]?.init?.body, undefined);
  assert.equal(new Headers(calls[3]?.init?.headers).get('content-type'), null);

  await client.clearVodWatchHistory();
  assert.equal(calls[4]?.url, 'http://bff.test/api/v1/vod/history');
  assert.equal(calls[4]?.init?.method, 'DELETE');
});

test('PortalApiClient surfaces structured HTTP errors', async () => {
  const client = new PortalApiClient({
    fetchImpl: async () =>
      jsonResponse({ code: 5, reason: 'NOT_FOUND', message: 'room not found' }, 404),
  });
  await assert.rejects(
    () => client.enterLiveRoom('missing'),
    (error: unknown) => {
      assert.ok(error instanceof ApiError);
      assert.equal(error.status, 404);
      assert.equal(error.reason, 'NOT_FOUND');
      assert.equal(error.code, 5);
      assert.equal(error.message, 'room not found');
      assert.equal(isNotFoundError(error), true);
      return true;
    },
  );

  const plainClient = new PortalApiClient({
    fetchImpl: async () => new Response('upstream exploded', { status: 503 }),
  });
  await assert.rejects(
    () => plainClient.listVodVideos(),
    (error: unknown) => {
      assert.ok(error instanceof ApiError);
      assert.equal(error.status, 503);
      assert.equal(error.message, 'HTTP 503');
      assert.equal(error.body, null);
      return true;
    },
  );
});

test('PortalApiClient forwards X-LinkMic-Guest-ID only for valid guest_* ids', async () => {
  const calls: Array<{ url: string; init: RequestInit | undefined }> = [];
  const fetchImpl: typeof fetch = async (input, init) => {
    calls.push({ url: String(input), init });
    return jsonResponse({ status: 'ROOM_STATUS_LIVE', activeMicUids: [] });
  };
  const client = new PortalApiClient({ baseUrl: 'http://bff.test', fetchImpl, timeoutMs: 2000 });

  await client.joinLinkMic('room_1');
  assert.equal(new Headers(calls[0]?.init?.headers).get('x-linkmic-guest-id'), null);

  await client.joinLinkMic('room_1', { guestId: 'guest' });
  assert.equal(new Headers(calls[1]?.init?.headers).get('x-linkmic-guest-id'), null);

  await client.joinLinkMic('room_1', { guestId: 'guest_peer-2' });
  assert.equal(
    new Headers(calls[2]?.init?.headers).get('x-linkmic-guest-id'),
    'guest_peer-2',
  );

  await client.joinLinkMic('room_1', { guestId: 'anchor_1' });
  assert.equal(new Headers(calls[3]?.init?.headers).get('x-linkmic-guest-id'), null);

  await client.leaveLinkMic('room_1', {
    targetUid: 'guest_peer-2',
    guestId: 'guest_peer-2',
  });
  assert.equal(
    new Headers(calls[4]?.init?.headers).get('x-linkmic-guest-id'),
    'guest_peer-2',
  );
  assert.deepEqual(JSON.parse(String(calls[4]?.init?.body)), {
    targetUid: 'guest_peer-2',
  });

  await client.leaveLinkMic('room_1');
  assert.equal(new Headers(calls[5]?.init?.headers).get('x-linkmic-guest-id'), null);
});

test('PortalApiClient calls interact like, wallet, recharge and contribution endpoints', async () => {
  const calls: Array<{ url: string; init: RequestInit | undefined }> = [];
  const fetchImpl: typeof fetch = async (input, init) => {
    calls.push({ url: String(input), init });
    return jsonResponse({ ok: true });
  };
  const client = new PortalApiClient({ baseUrl: 'http://bff.test', fetchImpl, timeoutMs: 2000 });

  await client.sendLike('room/1', 3, { guestId: 'guest_peer-2' });
  assert.equal(calls[0]?.url, 'http://bff.test/api/v1/interact/rooms/room%2F1/likes');
  assert.equal(calls[0]?.init?.method, 'POST');
  assert.deepEqual(JSON.parse(String(calls[0]?.init?.body)), { count: 3 });
  assert.equal(new Headers(calls[0]?.init?.headers).get('x-linkmic-guest-id'), 'guest_peer-2');

  await client.getWalletBalance({ guestId: 'guest_peer-2' });
  assert.equal(calls[1]?.url, 'http://bff.test/api/v1/interact/wallet');
  assert.equal(calls[1]?.init?.method, undefined);
  assert.equal(new Headers(calls[1]?.init?.headers).get('x-linkmic-guest-id'), 'guest_peer-2');

  await client.rechargeWallet(10000, 'recharge-key', { guestId: 'guest_peer-2' });
  assert.equal(calls[2]?.url, 'http://bff.test/api/v1/interact/wallet/recharge');
  assert.equal(calls[2]?.init?.method, 'POST');
  assert.deepEqual(JSON.parse(String(calls[2]?.init?.body)), {
    amountCents: 10000,
    idempotencyKey: 'recharge-key',
  });
  assert.equal(new Headers(calls[2]?.init?.headers).get('x-linkmic-guest-id'), 'guest_peer-2');

  await client.getRoomContributions('room/1');
  assert.equal(calls[3]?.url, 'http://bff.test/api/v1/interact/rooms/room%2F1/contributions');
  assert.equal(calls[3]?.init?.method, undefined);

  await client.getRoomContributions('room_1', 5);
  assert.equal(calls[4]?.url, 'http://bff.test/api/v1/interact/rooms/room_1/contributions?limit=5');

  await client.sendDanmaku('room_1', { content: 'hi' }, { guestId: 'guest_peer2' });
  assert.equal(new Headers(calls[5]?.init?.headers).get('x-linkmic-guest-id'), 'guest_peer2');
  await client.sendDanmaku('room_1', { content: 'hi' }, { guestId: 'anchor_1' });
  assert.equal(new Headers(calls[6]?.init?.headers).get('x-linkmic-guest-id'), null);

  await client.sendGift('room_1', {
    receiverUid: 'anchor',
    giftId: 'heart',
    quantity: 1,
    unitPriceCents: 100,
    idempotencyKey: 'gift-key',
  }, { guestId: 'guest_peer2' });
  assert.equal(new Headers(calls[7]?.init?.headers).get('x-linkmic-guest-id'), 'guest_peer2');

  await client.getWalletBalance({ guestId: 'guest' });
  assert.equal(new Headers(calls[8]?.init?.headers).get('x-linkmic-guest-id'), null);
  await client.sendLike('room_1', 1, { guestId: 'guest' });
  assert.equal(new Headers(calls[9]?.init?.headers).get('x-linkmic-guest-id'), null);
});

test('PortalApiClient maps network failures and timeouts to ApiError', async () => {
  const networkClient = new PortalApiClient({
    fetchImpl: async () => {
      throw new Error('socket hang up');
    },
  });
  await assert.rejects(
    () => networkClient.listVodVideos(),
    (error: unknown) => {
      assert.ok(error instanceof ApiError);
      assert.equal(error.status, 0);
      assert.equal(error.reason, 'NETWORK_ERROR');
      assert.equal(error.isNetworkError, true);
      assert.match(error.message, /网络不可达/);
      return true;
    },
  );

  const timeoutClient = new PortalApiClient({
    timeoutMs: 15,
    fetchImpl: async (_input, init) =>
      await new Promise<Response>((_resolve, reject) => {
        const signal = init?.signal;
        if (!signal) {
          return;
        }
        const onAbort = (): void => {
          const abortError = new Error('aborted');
          abortError.name = 'AbortError';
          reject(abortError);
        };
        if (signal.aborted) {
          onAbort();
        } else {
          signal.addEventListener('abort', onAbort, { once: true });
        }
      }),
  });
  await assert.rejects(
    () => timeoutClient.listVodVideos(),
    (error: unknown) => {
      assert.ok(error instanceof ApiError);
      assert.equal(error.status, 0);
      assert.equal(error.reason, 'TIMEOUT');
      assert.equal(error.isNetworkError, true);
      assert.match(error.message, /请求超时/);
      return true;
    },
  );
});

test('PortalApiClient calls multipart sign, list, abort and extended complete endpoints', async () => {
  const calls: Array<{ url: string; init: RequestInit | undefined }> = [];
  const fetchImpl: typeof fetch = async (input, init) => {
    calls.push({ url: String(input), init });
    return jsonResponse({ ok: true });
  };
  const client = new PortalApiClient({ baseUrl: 'http://bff.test', fetchImpl, timeoutMs: 2000 });

  await client.signVodUploadParts('vod/1', 'up_1', [1, 2, 3]);
  assert.equal(calls[0]?.url, 'http://bff.test/api/v1/vod/uploads/vod%2F1/parts/sign');
  assert.equal(calls[0]?.init?.method, 'POST');
  assert.equal(new Headers(calls[0]?.init?.headers).get('content-type'), 'application/json');
  assert.deepEqual(JSON.parse(String(calls[0]?.init?.body)), {
    upload_id: 'up_1',
    part_numbers: [1, 2, 3],
  });

  await client.listVodUploadParts('vod/1', 'up_1');
  assert.equal(
    calls[1]?.url,
    'http://bff.test/api/v1/vod/uploads/vod%2F1/parts?upload_id=up_1',
  );
  assert.equal(calls[1]?.init?.method, undefined);
  assert.equal(new Headers(calls[1]?.init?.headers).get('content-type'), null);

  await client.abortVodUpload('vod/1', 'up_1');
  assert.equal(calls[2]?.url, 'http://bff.test/api/v1/vod/uploads/vod%2F1/abort');
  assert.equal(calls[2]?.init?.method, 'POST');
  assert.deepEqual(JSON.parse(String(calls[2]?.init?.body)), { upload_id: 'up_1' });

  await client.completeVodUpload('vod_1', 'raw/a.mp4', {
    uploadId: 'up_1',
    parts: [
      { partNumber: 2, etag: 'e2', sizeBytes: 10 },
      { partNumber: 1, etag: 'e1', sizeBytes: 20 },
    ],
  });
  assert.equal(calls[3]?.url, 'http://bff.test/api/v1/vod/videos/vod_1/complete');
  assert.equal(calls[3]?.init?.method, 'POST');
  assert.deepEqual(JSON.parse(String(calls[3]?.init?.body)), {
    rawObjectKey: 'raw/a.mp4',
    upload_id: 'up_1',
    parts: [
      { part_number: 2, etag: 'e2', size_bytes: 10 },
      { part_number: 1, etag: 'e1', size_bytes: 20 },
    ],
  });

  await client.completeVodUpload('vod_1', 'raw/a.mp4');
  assert.deepEqual(JSON.parse(String(calls[4]?.init?.body)), { rawObjectKey: 'raw/a.mp4' });
});

test('PortalApiClient ensureLiveAbr posts to the on-demand ABR endpoint', async () => {
  const calls: Array<{ url: string; init: RequestInit | undefined }> = [];
  const fetchImpl: typeof fetch = async (input, init) => {
    calls.push({ url: String(input), init });
    return jsonResponse({
      mode: 'pull_on_demand',
      transcodingActive: true,
      srsApp: 'live',
      masterStream: 'room_1',
      readyQualities: ['720p'],
      profiles: [],
    });
  };
  const client = new PortalApiClient({ baseUrl: 'http://bff.test', fetchImpl, timeoutMs: 2000 });

  const result = await client.ensureLiveAbr('room/1', '720p');
  assert.equal(calls[0]?.url, 'http://bff.test/api/v1/live/rooms/room%2F1/abr/ensure');
  assert.equal(calls[0]?.init?.method, 'POST');
  assert.equal(new Headers(calls[0]?.init?.headers).get('content-type'), 'application/json');
  assert.deepEqual(JSON.parse(String(calls[0]?.init?.body)), { quality: '720p' });
  assert.equal(result.mode, 'pull_on_demand');
  assert.equal(result.transcodingActive, true);
  assert.deepEqual(result.readyQualities, ['720p']);

  await client.ensureLiveAbr('room_1');
  assert.equal(calls[1]?.url, 'http://bff.test/api/v1/live/rooms/room_1/abr/ensure');
  assert.equal(calls[1]?.init?.method, 'POST');
  assert.deepEqual(JSON.parse(String(calls[1]?.init?.body)), {});
});

test('PortalApiClient studioSnapshot, studioQuality and stopPublish normalize protojson int64 strings', async () => {
  const fetchImpl: typeof fetch = async (input) => {
    const url = String(input);
    if (url.endsWith('/snapshot')) {
      return jsonResponse({
        roomId: 'room_s1',
        status: 'ROOM_STATUS_LIVE',
        publishId: 'pub_1',
        stopping: false,
        observedAt: '1700000000500',
        activeMicUids: ['guest_a'],
        media: 'active',
        stream: {
          app: 'live',
          name: 'room_s1',
          active: true,
          clients: 5,
          width: 1920,
          height: 1080,
          bitrateKbps: 4200,
          audioCodec: 'AAC',
          videoCodec: 'H264',
          recvBytes: '987654321',
          liveMs: '65432',
        },
      });
    }
    if (url.endsWith('/quality')) {
      return jsonResponse({
        sessions: 2,
        errors: 1,
        playMs: '9200',
        stallMs: '800',
        latestMs: '1700000000900',
        source: 'memory',
        starts: 2,
        ttffSumMs: '640',
        windowSeconds: 180,
      });
    }
    return jsonResponse({ status: 'pending', pendingUntil: '1700000120' }, 202);
  };
  const client = new PortalApiClient({ baseUrl: 'http://bff.test', fetchImpl, timeoutMs: 2000 });

  const snap = await client.studioSnapshot('room_s1');
  assert.equal(snap.observedAt, 1_700_000_000_500);
  assert.equal(snap.stream?.recvBytes, 987_654_321);
  assert.equal(snap.stream?.liveMs, 65_432);
  assert.deepEqual(snap.activeMicUids, ['guest_a']);

  const quality = await client.studioQuality('room_s1');
  assert.equal(quality.playMs + quality.stallMs, 10_000);
  assert.equal(quality.ttffSumMs, 640);
  assert.equal(quality.latestMs, 1_700_000_000_900);

  const stopped = await client.stopPublish('room_s1', 'pub_1');
  assert.deepEqual(stopped, { status: 'pending', pendingUntil: 1_700_000_120 });
});
