import { test } from 'node:test';
import assert from 'node:assert/strict';
import { ApiError } from '../lib/api.ts';
import type { CreateLiveRoomBody, StreamParams } from '../lib/api.ts';
import {
  CREATED_ROOMS_KEY,
  DEMO_ROOM_MAP_KEY,
  DEMO_VOD_IDS,
  buildDurationLabel,
  episodeDurationFor,
  episodeTitleFor,
  readRememberedRooms,
  readRoomIdMap,
  rememberCreatedRoom,
  rememberRoomMapping,
  resolveLiveRoomSession,
  resolveVodDisplay,
  resolveVodSession,
} from '../lib/sessions.ts';
import type { StorageLike } from '../lib/sessions.ts';
import type {
  LiveRoom,
  RawCreateLiveRoomResponse,
  RawEnterLiveRoomResponse,
  RawGetVodPlaybackResponse,
} from '../lib/types.ts';

class MemoryStorage implements StorageLike {
  private readonly map = new Map<string, string>();
  getItem(key: string): string | null {
    return this.map.has(key) ? this.map.get(key) ?? null : null;
  }
  setItem(key: string, value: string): void {
    this.map.set(key, value);
  }
  removeItem(key: string): void {
    this.map.delete(key);
  }
  raw(key: string): string | undefined {
    return this.map.get(key);
  }
}

function sampleRoom(roomId: string, title = 'Live Demo'): LiveRoom {
  return {
    roomId,
    anchorUid: 'anchor_1',
    title,
    streamKey: `sk_${roomId}`,
    status: 'live',
    srsApp: 'live',
    srsStream: roomId,
    livekitRoomName: `lk_${roomId}`,
    egressId: '',
    dvrVideoId: '',
    maxMicSlots: 9,
    activeMicUids: ['anchor_1'],
    startedAtUnix: 1700000000,
  };
}

test('room map storage helpers read, write and ignore invalid entries', () => {
  const storage = new MemoryStorage();
  assert.deepEqual(readRoomIdMap(storage), {});
  storage.setItem(DEMO_ROOM_MAP_KEY, 'not-json');
  assert.deepEqual(readRoomIdMap(storage), {});
  storage.setItem(DEMO_ROOM_MAP_KEY, JSON.stringify({ a: 'room_1', b: '', c: 2 }));
  assert.deepEqual(readRoomIdMap(storage), { a: 'room_1' });

  rememberRoomMapping(storage, 'requested', 'actual');
  rememberRoomMapping(storage, '', 'ignored');
  rememberRoomMapping(storage, 'requested2', '');
  assert.deepEqual(readRoomIdMap(storage), { a: 'room_1', requested: 'actual' });
});

test('rememberCreatedRoom deduplicates, keeps newest first and caps at 12', () => {
  const storage = new MemoryStorage();
  assert.deepEqual(readRememberedRooms(storage), []);

  for (let index = 0; index < 14; index += 1) {
    rememberCreatedRoom(storage, sampleRoom(`room_${index}`, `Room ${index}`));
  }
  const rooms = readRememberedRooms(storage);
  assert.equal(rooms.length, 12);
  assert.equal(rooms[0]?.roomId, 'room_13');
  assert.equal(rooms[11]?.roomId, 'room_2');

  rememberCreatedRoom(storage, sampleRoom('room_13', 'Updated'));
  const updated = readRememberedRooms(storage);
  assert.equal(updated.length, 12);
  assert.equal(updated[0]?.title, 'Updated');

  storage.setItem(
    CREATED_ROOMS_KEY,
    JSON.stringify([
      null,
      { roomId: '' },
      { roomId: 'room_good', status: 'weird', maxMicSlots: '9', activeMicUids: ['a', 2] },
      { roomId: 'room_live', status: 'live', title: 'T', streamKey: 'k', maxMicSlots: 4 },
    ]),
  );
  const sanitized = readRememberedRooms(storage);
  assert.equal(sanitized.length, 2);
  assert.equal(sanitized[0]?.roomId, 'room_good');
  assert.equal(sanitized[0]?.status, 'idle');
  assert.equal(sanitized[0]?.title, '未命名直播间');
  assert.deepEqual(sanitized[0]?.activeMicUids, ['a']);
  assert.equal(sanitized[1]?.status, 'live');
  assert.equal(sanitized[1]?.maxMicSlots, 4);
});

test('resolveLiveRoomSession enters an existing room', async () => {
  const storage = new MemoryStorage();
  const calls: Array<{ roomId: string; params?: StreamParams }> = [];
  const client = {
    async enterLiveRoom(roomId: string, params?: StreamParams): Promise<RawEnterLiveRoomResponse> {
      calls.push({ roomId, params });
      return {
        room: sampleRoom(roomId, 'Existing Room'),
        flvLines: [{ provider: 'aliyun', url: 'https://flv', priority: 1 }],
        hlsLines: [],
      };
    },
    async createLiveRoom(_body: CreateLiveRoomBody): Promise<RawCreateLiveRoomResponse> {
      throw new Error('create should not be called');
    },
  };
  const result = await resolveLiveRoomSession(client, 'room_direct', { storage });
  assert.equal(result.created, false);
  assert.equal(result.requestedRoomId, 'room_direct');
  assert.equal(result.effectiveRoomId, 'room_direct');
  assert.equal(result.session.source, 'backend');
  assert.equal(result.session.requestedRoomId, 'room_direct');
  assert.equal(calls.length, 1);
  assert.equal(calls[0]?.roomId, 'room_direct');
  assert.deepEqual(calls[0]?.params, { region: 'east', isp: 'telecom', hevcSupported: false });
});

test('resolveLiveRoomSession follows remembered demo-to-real room mapping', async () => {
  const storage = new MemoryStorage();
  rememberRoomMapping(storage, 'room_demo', 'room_real');
  const calls: string[] = [];
  const client = {
    async enterLiveRoom(roomId: string): Promise<RawEnterLiveRoomResponse> {
      calls.push(roomId);
      return { room: sampleRoom(roomId, 'Mapped Room') };
    },
    async createLiveRoom(): Promise<RawCreateLiveRoomResponse> {
      throw new Error('create should not be called');
    },
  };
  const result = await resolveLiveRoomSession(client, 'room_demo', { storage });
  assert.deepEqual(calls, ['room_real']);
  assert.equal(result.created, false);
  assert.equal(result.requestedRoomId, 'room_demo');
  assert.equal(result.effectiveRoomId, 'room_real');
  assert.equal(result.session.room.roomId, 'room_real');
  assert.equal(result.session.requestedRoomId, 'room_demo');
  assert.equal(readRememberedRooms(storage)[0]?.roomId, 'room_real');
});

test('resolveLiveRoomSession falls back to requested when mapped room returns 404', async () => {
  const storage = new MemoryStorage();
  rememberRoomMapping(storage, 'room_demo', 'room_stale');
  const calls: string[] = [];
  const client = {
    async enterLiveRoom(roomId: string): Promise<RawEnterLiveRoomResponse> {
      calls.push(roomId);
      if (roomId === 'room_stale') {
        throw new ApiError('not found', { status: 404, reason: 'NOT_FOUND' });
      }
      return { room: sampleRoom(roomId, 'Fresh Room') };
    },
    async createLiveRoom(): Promise<RawCreateLiveRoomResponse> {
      throw new Error('create should not be called');
    },
  };
  const result = await resolveLiveRoomSession(client, 'room_demo', { storage });
  assert.deepEqual(calls, ['room_stale', 'room_demo']);
  assert.equal(result.effectiveRoomId, 'room_demo');
  assert.equal(result.created, false);
});

test('resolveLiveRoomSession auto-creates a default demo room on 404', async () => {
  const storage = new MemoryStorage();
  const enterCalls: string[] = [];
  const createBodies: CreateLiveRoomBody[] = [];
  const client = {
    async enterLiveRoom(roomId: string): Promise<RawEnterLiveRoomResponse> {
      enterCalls.push(roomId);
      if (roomId === 'room_882941') {
        throw new ApiError('missing room', { status: 404, reason: 'LIVE_ROOM_NOT_FOUND' });
      }
      return {
        room: sampleRoom(roomId, roomId === 'room_created' ? '' : 'Created'),
        flvLines: [{ provider: 'aliyun', url: 'https://flv', priority: 1 }],
      };
    },
    async createLiveRoom(body: CreateLiveRoomBody): Promise<RawCreateLiveRoomResponse> {
      createBodies.push(body);
      return {
        room: { roomId: 'room_created', title: body.title, maxMicSlots: body.maxMicSlots, status: 'ROOM_STATUS_LIVE' },
        pushUrl: 'rtmp://localhost:1935/live/room_created',
      };
    },
  };
  const result = await resolveLiveRoomSession(client, 'room_882941', { storage });
  assert.deepEqual(enterCalls, ['room_882941', 'room_created']);
  assert.equal(createBodies.length, 1);
  assert.equal(createBodies[0]?.maxMicSlots, 9);
  assert.equal(createBodies[0]?.title, '深夜巅峰连麦 · 声优PK对决');
  assert.equal(result.created, true);
  assert.equal(result.requestedRoomId, 'room_882941');
  assert.equal(result.effectiveRoomId, 'room_created');
  assert.equal(result.session.source, 'created');
  assert.equal(result.session.room.title, '深夜巅峰连麦 · 声优PK对决');
  assert.equal(readRoomIdMap(storage).room_882941, 'room_created');
  assert.equal(readRememberedRooms(storage)[0]?.roomId, 'room_created');
});

test('resolveLiveRoomSession defaults to the curated demo room id and validates empty responses', async () => {
  const storage = new MemoryStorage();
  const entered: string[] = [];
  const client = {
    async enterLiveRoom(roomId: string): Promise<RawEnterLiveRoomResponse> {
      entered.push(roomId);
      return { room: sampleRoom(roomId, 'Default Demo') };
    },
    async createLiveRoom(): Promise<RawCreateLiveRoomResponse> {
      throw new Error('create should not be called');
    },
  };
  const result = await resolveLiveRoomSession(client, '   ', { storage });
  assert.equal(entered[0], 'room_882941');
  assert.equal(result.requestedRoomId, 'room_882941');
  assert.equal(result.effectiveRoomId, 'room_882941');

  const emptyClient = {
    async enterLiveRoom(): Promise<RawEnterLiveRoomResponse> {
      return { room: {} };
    },
    async createLiveRoom(): Promise<RawCreateLiveRoomResponse> {
      throw new Error('not called');
    },
  };
  await assert.rejects(
    () => resolveLiveRoomSession(emptyClient, 'room_empty', { storage }),
    (error: unknown) => {
      assert.ok(error instanceof ApiError);
      assert.equal(error.reason, 'EMPTY_LIVE_ROOM');
      return true;
    },
  );

  const emptyCreateClient = {
    async enterLiveRoom(): Promise<RawEnterLiveRoomResponse> {
      throw new ApiError('missing', { status: 404, reason: 'NOT_FOUND' });
    },
    async createLiveRoom(): Promise<RawCreateLiveRoomResponse> {
      return { room: {} };
    },
  };
  await assert.rejects(
    () => resolveLiveRoomSession(emptyCreateClient, 'room_404', { storage }),
    (error: unknown) => {
      assert.ok(error instanceof ApiError);
      assert.equal(error.reason, 'EMPTY_CREATED_ROOM');
      return true;
    },
  );
});

test('resolveLiveRoomSession propagates non-404 network errors', async () => {
  const storage = new MemoryStorage();
  const client = {
    async enterLiveRoom(): Promise<RawEnterLiveRoomResponse> {
      throw new ApiError('network down', {
        status: 0,
        reason: 'NETWORK_ERROR',
        isNetworkError: true,
      });
    },
    async createLiveRoom(): Promise<RawCreateLiveRoomResponse> {
      throw new Error('create should not be called');
    },
  };
  await assert.rejects(
    () => resolveLiveRoomSession(client, 'room_net', { storage }),
    (error: unknown) => error instanceof ApiError && error.isNetworkError,
  );
});

test('resolveVodSession returns backend data and falls back gracefully', async () => {
  const calls: Array<{ videoId: string; params?: StreamParams }> = [];
  const playbackClient = {
    async getVodPlayback(videoId: string, params?: StreamParams): Promise<RawGetVodPlaybackResponse> {
      calls.push({ videoId, params });
      if (videoId === 'vod_backend') {
        return {
          video: { videoId, title: 'Backend Movie', status: 'VIDEO_STATUS_READY', ownerUid: 'owner' },
          dashLines: [{ provider: 'aliyun', url: 'https://dash', priority: 1 }],
          drm: {
            playToken: 'play_token',
            watermark: { displayText: 'UID 8829***', opacity: 0.2, fontSizePx: 16, driftIntervalMs: 4000 },
          },
          hevcEnabled: true,
        };
      }
      if (videoId === 'vod_no_lines') {
        return { video: { videoId, title: 'Processing', status: 'VIDEO_STATUS_TRANSCODING' } };
      }
      if (videoId === 'vod_empty_video') {
        return { dashLines: [{ provider: 'aliyun', url: 'https://dash', priority: 1 }] };
      }
      throw new Error('not found');
    },
  };

  const backend = await resolveVodSession(playbackClient, 'vod_backend', {
    region: 'south',
    isp: 'unicom',
    hevcSupported: true,
  });
  assert.equal(backend.source, 'backend');
  assert.equal(backend.video?.title, 'Backend Movie');
  assert.equal(backend.dashLines.length, 1);
  assert.equal(backend.drmPlayToken, 'play_token');
  assert.equal(backend.hevcEnabled, true);
  assert.deepEqual(calls[0], {
    videoId: 'vod_backend',
    params: { region: 'south', isp: 'unicom', hevcSupported: true },
  });

  const noLines = await resolveVodSession(playbackClient, 'vod_no_lines');
  assert.equal(noLines.video?.videoId, 'vod_no_lines');
  assert.equal(noLines.dashLines.length, 3);
  assert.equal(noLines.hlsLines.length, 3);
  assert.ok(noLines.watermark);
  assert.equal(calls[1]?.params?.region, 'east');

  const emptyVideo = await resolveVodSession(playbackClient, 'vod_empty_video');
  assert.equal(emptyVideo.source, 'demo');
  assert.equal(emptyVideo.video, null);

  const failed = await resolveVodSession(playbackClient, 'vod_broken');
  assert.equal(failed.source, 'demo');
  assert.equal(failed.dashLines.length, 3);

  const blankId = await resolveVodSession(playbackClient, '  ');
  assert.equal(blankId.source, 'demo');
  assert.equal(blankId.dashLines[0]?.url.includes('unknown'), true);
  assert.equal(calls.length, 4);
});

test('resolveVodSession with allowFallback:false propagates errors and never injects mock lines', async () => {
  const playbackClient = {
    async getVodPlayback(videoId: string): Promise<RawGetVodPlaybackResponse> {
      if (videoId === 'vod_no_lines') {
        return { video: { videoId, title: 'Processing', status: 'VIDEO_STATUS_TRANSCODING' } };
      }
      if (videoId === 'vod_empty_video') {
        return {};
      }
      throw new ApiError('video is blocked', { status: 403, reason: 'VIDEO_BLOCKED' });
    },
  };

  await assert.rejects(
    () => resolveVodSession(playbackClient, '  ', { allowFallback: false }),
    /缺少点播视频 ID/,
  );

  await assert.rejects(
    () => resolveVodSession(playbackClient, 'vod_blocked', { allowFallback: false }),
    /video is blocked/,
  );

  await assert.rejects(
    () => resolveVodSession(playbackClient, 'vod_empty_video', { allowFallback: false }),
    /后端未返回有效的点播媒资信息/,
  );

  const noLines = await resolveVodSession(playbackClient, 'vod_no_lines', { allowFallback: false });
  assert.equal(noLines.source, 'backend');
  assert.equal(noLines.dashLines.length, 0);
  assert.equal(noLines.hlsLines.length, 0);
});

test('resolveVodDisplay supports curated demos, backend videos and synthesized ids', () => {
  const demoSession = {
    video: null,
    dashLines: [],
    hlsLines: [],
    drmPlayToken: null,
    watermark: null,
    hevcEnabled: false,
    degradedModules: [],
    source: 'demo' as const,
  };
  const demoDisplay = resolveVodDisplay('vod_demo_star_03', demoSession);
  assert.equal(demoDisplay.title, '星际纪元：第03集 深渊回响');
  assert.equal(demoDisplay.episodes, 24);
  assert.equal(demoDisplay.defaultEpisode, 3);
  assert.equal(demoDisplay.demoAsset?.id, 'vod_demo_star_03');
  assert.equal(demoDisplay.statusLabel, '已上架');
  assert.ok(demoDisplay.durationSec > 0);
  assert.ok(demoDisplay.tags.length > 0);

  const backendDisplay = resolveVodDisplay('vod_real', {
    ...demoSession,
    source: 'backend',
    video: {
      videoId: 'vod_real',
      ownerUid: 'owner',
      title: 'AI 硬件发布会全程回放',
      description: '',
      status: 'ready',
      auditStatus: 'approved',
      durationMs: 4_200_000,
      coverUrl: '',
      spriteUrl: '',
      dashManifestPath: '/dash.mpd',
      hlsManifestPath: '',
      drmEnabled: true,
      watermarkSeed: '',
      profiles: [],
      createdAtUnix: 1_700_000_000,
    },
  });
  assert.equal(backendDisplay.videoId, 'vod_real');
  assert.equal(backendDisplay.title, 'AI 硬件发布会全程回放');
  assert.equal(backendDisplay.durationSec, 4200);
  assert.equal(backendDisplay.category, 'tech');
  assert.equal(backendDisplay.drm, true);
  assert.equal(backendDisplay.episodes, 1);
  assert.equal(backendDisplay.statusLabel, '已上架');
  assert.ok(backendDisplay.backendVideo);

  const unknownDisplay = resolveVodDisplay('mystery_video', demoSession);
  assert.equal(unknownDisplay.videoId, 'mystery_video');
  assert.match(unknownDisplay.title, /演示点播/);
  assert.equal(unknownDisplay.statusLabel, '演示资产');
  assert.equal(unknownDisplay.demoAsset, null);
  assert.equal(unknownDisplay.backendVideo, null);
});

test('episode helpers compute duration, titles and labels', () => {
  const session = {
    video: null,
    dashLines: [],
    hlsLines: [],
    drmPlayToken: null,
    watermark: null,
    hevcEnabled: false,
    degradedModules: [],
    source: 'demo' as const,
  };
  const display = resolveVodDisplay('vod_demo_star_03', session);
  assert.equal(episodeTitleFor(display, 3), '星际纪元：第03集');
  assert.equal(episodeTitleFor(display, 4), '星际纪元：第04集');
  const duration = episodeDurationFor(display, 4);
  assert.ok(duration >= 600);

  const singleDisplay = resolveVodDisplay('vod_demo_interstellar', session);
  assert.equal(singleDisplay.episodes, 1);
  assert.equal(episodeTitleFor(singleDisplay, 1), singleDisplay.title);
  assert.ok(Math.abs(episodeDurationFor(singleDisplay, 1) - singleDisplay.durationSec) <= 120);

  assert.equal(buildDurationLabel(125), '02:05');
  assert.equal(buildDurationLabel(3661), '01:01:01');
  assert.ok(DEMO_VOD_IDS.includes('vod_demo_star_03'));
});
