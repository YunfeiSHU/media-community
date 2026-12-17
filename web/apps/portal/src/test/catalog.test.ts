import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  DEMO_LIVE_ROOMS,
  DEMO_VOD_ASSETS,
  mergeLiveCards,
  mergeVodCards,
} from '../lib/catalog.ts';
import type { LiveRoom, VideoAsset } from '../lib/types.ts';

function makeVideo(videoId: string, title: string, status: VideoAsset['status'] = 'ready'): VideoAsset {
  return {
    videoId,
    ownerUid: 'uid_me',
    title,
    description: '',
    status,
    auditStatus: 'approved',
    durationMs: 0,
    coverUrl: '',
    spriteUrl: '',
    dashManifestPath: '',
    hlsManifestPath: '',
    drmEnabled: false,
    watermarkSeed: '',
    profiles: [],
    createdAtUnix: 1_700_000_000,
  };
}

function makeRoom(roomId: string, title: string): LiveRoom {
  return {
    roomId,
    anchorUid: 'uid_host',
    title,
    streamKey: '',
    status: 'live',
    srsApp: 'live',
    srsStream: roomId,
    livekitRoomName: `lk_${roomId}`,
    egressId: '',
    dvrVideoId: '',
    maxMicSlots: 9,
    activeMicUids: [],
    startedAtUnix: 1_700_000_000,
  };
}

test('mergeVodCards deduplicates duplicate backend/uploaded videoIds (first wins)', () => {
  const uploaded = makeVideo('vod_uploaded_1', '本地缓存版本', 'transcoding');
  const backendSame = makeVideo('vod_uploaded_1', '后端接口版本', 'ready');
  const duplicateBackend = makeVideo('vod_backend_dup', '第一次出现', 'ready');
  const duplicateBackendAgain = makeVideo('vod_backend_dup', '第二次出现', 'failed');
  const demoCollision = makeVideo('vod_demo_star_03', '后端返回的星际纪元', 'ready');
  const emptyId = makeVideo('', '空 ID 应被忽略');

  const cards = mergeVodCards(
    [uploaded, backendSame, duplicateBackend, duplicateBackendAgain, demoCollision, emptyId],
    DEMO_VOD_ASSETS,
  );

  const ids = cards.map((card) => card.id);
  assert.equal(new Set(ids).size, ids.length, 'merged VOD card ids must be unique');
  assert.equal(ids.filter((id) => id === 'vod_uploaded_1').length, 1);
  assert.equal(ids.filter((id) => id === 'vod_backend_dup').length, 1);
  assert.equal(ids.filter((id) => id === 'vod_demo_star_03').length, 1);
  assert.equal(ids.includes(''), false);

  const uploadedCard = cards.find((card) => card.id === 'vod_uploaded_1');
  assert.equal(uploadedCard?.title, '本地缓存版本');
  assert.equal(uploadedCard?.status, 'transcoding');
  const dupCard = cards.find((card) => card.id === 'vod_backend_dup');
  assert.equal(dupCard?.title, '第一次出现');
  const demoCard = cards.find((card) => card.id === 'vod_demo_star_03');
  assert.equal(demoCard?.source, 'backend');
  assert.equal(demoCard?.title, '后端返回的星际纪元');

  // 3 unique backend/uploaded videos + 9 remaining demo assets.
  assert.equal(cards.length, 3 + (DEMO_VOD_ASSETS.length - 1));
});

test('mergeVodCards also deduplicates duplicate ids inside demoAssets', () => {
  const cards = mergeVodCards(
    [makeVideo('vod_backend_1', 'Backend 1')],
    [...DEMO_VOD_ASSETS, DEMO_VOD_ASSETS[0]!, DEMO_VOD_ASSETS[0]!],
  );
  const ids = cards.map((card) => card.id);
  assert.equal(new Set(ids).size, ids.length);
  assert.equal(cards.length, 1 + DEMO_VOD_ASSETS.length);
});

test('mergeLiveCards deduplicates duplicate backend/remembered roomIds (first wins)', () => {
  const remembered = makeRoom('room_882941', '本地记忆房间');
  const backendSame = makeRoom('room_882941', '后端重复房间');
  const created = makeRoom('room_created', '新创建房间');
  const createdAgain = makeRoom('room_created', '重复创建房间');
  const demoCollision = makeRoom('room_882942', '后端返回的音乐房');
  const emptyId = makeRoom('', '空 ID');

  const cards = mergeLiveCards(
    [remembered, backendSame, created, createdAgain, demoCollision, emptyId],
    DEMO_LIVE_ROOMS,
  );

  const roomIds = cards.map((card) => card.roomId);
  assert.equal(new Set(roomIds).size, roomIds.length, 'merged live roomIds must be unique');
  assert.equal(new Set(cards.map((card) => card.id)).size, cards.length);
  assert.equal(roomIds.filter((id) => id === 'room_882941').length, 1);
  assert.equal(roomIds.filter((id) => id === 'room_created').length, 1);
  assert.equal(roomIds.filter((id) => id === 'room_882942').length, 1);
  assert.equal(roomIds.includes(''), false);

  assert.equal(cards.find((card) => card.roomId === 'room_882941')?.title, '本地记忆房间');
  assert.equal(cards.find((card) => card.roomId === 'room_created')?.title, '新创建房间');
  const demoCollisionCard = cards.find((card) => card.roomId === 'room_882942');
  assert.equal(demoCollisionCard?.source, 'backend');
  assert.equal(demoCollisionCard?.title, '后端返回的音乐房');

  // 3 unique backend rooms + demo rooms not colliding with room_882941 / room_882942.
  assert.equal(cards.length, 3 + DEMO_LIVE_ROOMS.length - 2);
});

test('mergeLiveCards deduplicates duplicate demo roomIds', () => {
  const cards = mergeLiveCards(
    [makeRoom('room_backend_1', 'Backend Live')],
    [...DEMO_LIVE_ROOMS, DEMO_LIVE_ROOMS[0]!, DEMO_LIVE_ROOMS[0]!],
  );
  const roomIds = cards.map((card) => card.roomId);
  assert.equal(new Set(roomIds).size, roomIds.length);
  assert.equal(cards.length, 1 + DEMO_LIVE_ROOMS.length);
});
