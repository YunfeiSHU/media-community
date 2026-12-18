import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  buildFallbackLiveSession,
  buildFallbackVodSession,
  mapAuditStatus,
  mapCodec,
  mapLiveRoomStatus,
  mapVideoStatus,
  normalizeCompleteUpload,
  normalizeCreateLiveRoomResponse,
  normalizeDanmakuResult,
  normalizeClearWatchHistoryResponse,
  normalizeDeleteWatchHistoryResponse,
  normalizeEnterLiveRoomResponse,
  normalizeGiftResult,
  normalizeJoinLinkMic,
  normalizeListWatchHistoryResponse,
  normalizeListVodUploadParts,
  normalizeListVodVideos,
  normalizeLiveRoom,
  normalizeAbortVodUpload,
  normalizeRecordWatchHistoryResponse,
  normalizeSignVodUploadParts,
  normalizeSignedLines,
  normalizeUploadedParts,
  normalizeUploadSession,
  normalizeVideoAsset,
  normalizeVodPlayback,
  normalizeWatchHistoryItem,
  normalizeWatermarkConfig,
  normalizeWsToken,
  stripWatermarkPlaceholder,
} from '../lib/adapters.ts';

test('status and codec mappers normalize numeric and symbolic proto enums', () => {
  assert.equal(mapLiveRoomStatus(1), 'idle');
  assert.equal(mapLiveRoomStatus(2), 'live');
  assert.equal(mapLiveRoomStatus(3), 'linkMic');
  assert.equal(mapLiveRoomStatus(4), 'banned');
  assert.equal(mapLiveRoomStatus(99), 'unknown');
  assert.equal(mapLiveRoomStatus('ROOM_STATUS_LIVE'), 'live');
  assert.equal(mapLiveRoomStatus('ROOM_STATUS_LINK_MIC'), 'linkMic');
  assert.equal(mapLiveRoomStatus('ROOM_STATUS_BANNED'), 'banned');
  assert.equal(mapLiveRoomStatus('ROOM_STATUS_IDLE'), 'idle');
  assert.equal(mapLiveRoomStatus('something'), 'unknown');

  assert.equal(mapVideoStatus(1), 'uploading');
  assert.equal(mapVideoStatus(2), 'transcoding');
  assert.equal(mapVideoStatus(3), 'auditing');
  assert.equal(mapVideoStatus(4), 'ready');
  assert.equal(mapVideoStatus(5), 'blocked');
  assert.equal(mapVideoStatus(6), 'failed');
  assert.equal(mapVideoStatus(7), 'unknown');
  assert.equal(mapVideoStatus('VIDEO_STATUS_READY'), 'ready');
  assert.equal(mapVideoStatus('TRANSCODING'), 'transcoding');
  assert.equal(mapVideoStatus('nope'), 'unknown');

  assert.equal(mapAuditStatus(1), 'pending');
  assert.equal(mapAuditStatus(2), 'approved');
  assert.equal(mapAuditStatus(3), 'rejected');
  assert.equal(mapAuditStatus(9), 'unknown');
  assert.equal(mapAuditStatus('MEDIA_AUDIT_STATUS_APPROVED'), 'approved');
  assert.equal(mapAuditStatus('REJECTED'), 'rejected');
  assert.equal(mapAuditStatus(''), 'unknown');

  assert.equal(mapCodec(1), 'h264');
  assert.equal(mapCodec(2), 'h265');
  assert.equal(mapCodec(3), 'unknown');
  assert.equal(mapCodec('VIDEO_CODEC_H265'), 'h265');
  assert.equal(mapCodec('hevc'), 'h265');
  assert.equal(mapCodec('VIDEO_CODEC_H264'), 'h264');
  assert.equal(mapCodec('avc1'), 'h264');
  assert.equal(mapCodec(undefined), 'unknown');
});

test('normalizeSignedLines filters invalid entries and fills defaults', () => {
  const nowMs = 1_700_000_000_000;
  const lines = normalizeSignedLines(
    [
      { provider: ' aliyun ', priority: 2, url: ' https://a/', expiresAtUnix: '1800000000', codec: 'VIDEO_CODEC_HEVC' },
      { provider: '', url: 'https://bad/' },
      { provider: 'tencent', url: '' },
      null as never,
      { provider: 'wangsu', priority: 0, url: 'https://w/' },
    ],
    { nowMs, defaultTtlSeconds: 600 },
  );
  assert.equal(lines.length, 2);
  assert.deepEqual(lines[0], {
    provider: 'aliyun',
    priority: 2,
    url: 'https://a/',
    expiresAtUnix: 1_800_000_000,
    codec: 'VIDEO_CODEC_HEVC',
  });
  assert.deepEqual(lines[1], {
    provider: 'wangsu',
    priority: 5,
    url: 'https://w/',
    expiresAtUnix: Math.floor(nowMs / 1000) + 600,
    codec: 'VIDEO_CODEC_H264',
  });
  assert.deepEqual(normalizeSignedLines(undefined), []);
});

test('normalizeLiveRoom and create/enter adapters apply safe defaults', () => {
  const room = normalizeLiveRoom({
    roomId: 'room_1',
    title: 'Live',
    status: 'ROOM_STATUS_LINK_MIC',
    maxMicSlots: '20',
    activeMicUids: ['u1', 2 as never, 'u2'],
    startedAtUnix: '1700000000',
  });
  assert.equal(room.roomId, 'room_1');
  assert.equal(room.anchorUid, 'guest');
  assert.equal(room.title, 'Live');
  assert.equal(room.status, 'linkMic');
  assert.equal(room.srsApp, 'live');
  assert.equal(room.srsStream, '');
  assert.equal(room.maxMicSlots, 9);
  assert.deepEqual(room.activeMicUids, ['u1', 'u2']);
  assert.equal(room.startedAtUnix, 1_700_000_000);

  const empty = normalizeLiveRoom(undefined);
  assert.equal(empty.maxMicSlots, 9);
  assert.equal(empty.status, 'unknown');

  const created = normalizeCreateLiveRoomResponse({
    room: { roomId: 'room_2', title: 'Created', status: 2 },
    pushUrl: 'rtmp://localhost:1935/live/room_2',
  });
  assert.equal(created.room.roomId, 'room_2');
  assert.equal(created.room.status, 'live');
  assert.equal(created.pushUrl, 'rtmp://localhost:1935/live/room_2');

  assert.equal(normalizeWsToken(null), null);
  assert.equal(normalizeWsToken({}), null);
  assert.deepEqual(
    normalizeWsToken({ wsUrl: 'ws://x', token: 't', channels: ['a', 1 as never], expiresAtUnix: '99' }),
    { wsUrl: 'ws://x', token: 't', channels: ['a'], expiresAtUnix: 99 },
  );
});

test('normalizeEnterLiveRoomResponse keeps lines, ws and requested room mapping', () => {
  const session = normalizeEnterLiveRoomResponse(
    {
      room: { roomId: 'room_real', title: 'Real', status: 'ROOM_STATUS_LIVE' },
      flvLines: [{ provider: 'aliyun', url: 'https://flv', priority: 1 }],
      hlsLines: [{ provider: 'tencent', url: 'https://m3u8', priority: 2 }],
      ws: { wsUrl: 'ws://x', token: 'tok', channels: ['room_chat:1'] },
      degradedModules: ['im', 3 as never],
    },
    'room_requested',
  );
  assert.equal(session.room.roomId, 'room_real');
  assert.equal(session.flvLines.length, 1);
  assert.equal(session.hlsLines.length, 1);
  assert.equal(session.ws?.token, 'tok');
  assert.deepEqual(session.degradedModules, ['im']);
  assert.equal(session.source, 'backend');
  assert.equal(session.requestedRoomId, 'room_requested');

  const noRequested = normalizeEnterLiveRoomResponse({ room: { roomId: 'room_x' } });
  assert.equal(noRequested.requestedRoomId, 'room_x');
});

test('video asset and DRM/watermark normalization', () => {
  const video = normalizeVideoAsset({
    videoId: 'vod_1',
    title: 'Movie',
    description: 'Desc',
    status: 'VIDEO_STATUS_READY',
    auditStatus: 2,
    durationMs: '3520000',
    coverUrl: 'https://cover',
    spriteUrl: 'https://sprite',
    dashManifestPath: '/dash.mpd',
    hlsManifestPath: '/hls.m3u8',
    drmEnabled: true,
    watermarkSeed: 'seed',
    createdAtUnix: '1700000000',
    profiles: [
      { quality: '4K', width: '3840', height: 2160, bitrateKbps: '12000', codec: 'VIDEO_CODEC_H265', playlistPath: '/4k.mpd' },
      null as never,
    ],
  });
  assert.equal(video.videoId, 'vod_1');
  assert.equal(video.status, 'ready');
  assert.equal(video.auditStatus, 'approved');
  assert.equal(video.durationMs, 3_520_000);
  assert.equal(video.drmEnabled, true);
  assert.equal(video.createdAtUnix, 1_700_000_000);
  assert.equal(video.profiles.length, 1);
  assert.deepEqual(video.profiles[0], {
    quality: '4K',
    width: 3840,
    height: 2160,
    bitrateKbps: 12000,
    codec: 'h265',
    playlistPath: '/4k.mpd',
  });

  const empty = normalizeVideoAsset(undefined);
  assert.equal(empty.ownerUid, 'guest');
  assert.equal(empty.status, 'unknown');
  assert.equal(empty.auditStatus, 'unknown');
  assert.deepEqual(empty.profiles, []);

  assert.equal(stripWatermarkPlaceholder('UID {timestamp} 8829', 'fallback'), 'UID 8829');
  assert.equal(stripWatermarkPlaceholder('{timestamp}', 'fallback'), 'fallback');
  assert.equal(stripWatermarkPlaceholder(undefined, 'fallback'), 'fallback');

  const wm = normalizeWatermarkConfig(
    { displayText: 'UID {timestamp}', opacity: 0.9, fontSizePx: 99, driftIntervalMs: 100 },
  );
  assert.equal(wm.displayText, 'UID');
  assert.equal(wm.opacity, 0.35);
  assert.equal(wm.fontSizePx, 40);
  assert.equal(wm.driftIntervalMs, 1000);

  const wmLow = normalizeWatermarkConfig({ opacity: 0.01, fontSizePx: 2, driftIntervalMs: 999999 }, 'u-****-1');
  assert.equal(wmLow.displayText, 'u-****-1');
  assert.equal(wmLow.opacity, 0.08);
  assert.equal(wmLow.fontSizePx, 10);
  assert.equal(wmLow.driftIntervalMs, 15000);
});

test('VOD playback and list responses normalize lines, DRM play token and page', () => {
  const playback = normalizeVodPlayback({
    video: { videoId: 'vod_1', title: 'T', ownerUid: 'owner_882941', status: 'VIDEO_STATUS_READY' },
    dashLines: [{ provider: 'aliyun', url: 'https://dash', priority: 1 }],
    hlsLines: [{ provider: 'tencent', url: 'https://hls', priority: 2 }],
    drm: {
      playToken: 'token_1',
      watermark: { displayText: 'UID 8829***', opacity: 0.2, fontSizePx: 16, driftIntervalMs: 4000 },
    },
    hevcEnabled: true,
    degradedModules: ['anti_leech'],
  });
  assert.equal(playback.video?.videoId, 'vod_1');
  assert.equal(playback.dashLines.length, 1);
  assert.equal(playback.hlsLines.length, 1);
  assert.equal(playback.drmPlayToken, 'token_1');
  assert.equal(playback.watermark?.displayText, 'UID 8829***');
  assert.equal(playback.watermark?.opacity, 0.2);
  assert.equal(playback.hevcEnabled, true);
  assert.deepEqual(playback.degradedModules, ['anti_leech']);
  assert.equal(playback.source, 'backend');

  const noDrm = normalizeVodPlayback({ video: { videoId: 'v2' } });
  assert.equal(noDrm.drmPlayToken, null);
  assert.equal(noDrm.watermark, null);
  assert.equal(noDrm.hevcEnabled, false);
  assert.equal(noDrm.video?.videoId, 'v2');

  const list = normalizeListVodVideos({
    videos: [{ videoId: 'a' }, { videoId: 'b', status: 'VIDEO_STATUS_TRANSCODING' }],
    page: { page: 2, pageSize: 10, total: '55' },
  });
  assert.equal(list.videos.length, 2);
  assert.equal(list.videos[1]?.status, 'transcoding');
  assert.deepEqual(list.page, { page: 2, pageSize: 10, total: 55 });
  const emptyList = normalizeListVodVideos({});
  assert.deepEqual(emptyList.page, { page: 1, pageSize: 20, total: 0 });
});

test('upload, complete, link-mic, danmaku and gift response adapters', () => {
  const upload = normalizeUploadSession({
    videoId: 'vod_up',
    instantHit: true,
    uploadUrl: 'https://upload',
    tusEndpoint: 'https://tus',
    rawObjectKey: 'raw/a.mp4',
    expiresAtUnix: '1900000000',
  });
  assert.deepEqual(upload, {
    videoId: 'vod_up',
    instantHit: true,
    uploadUrl: 'https://upload',
    tusEndpoint: 'https://tus',
    rawObjectKey: 'raw/a.mp4',
    expiresAtUnix: 1_900_000_000,
    uploadMode: 'single',
    uploadId: '',
    partSizeBytes: 0,
    totalParts: 0,
    resumed: false,
    uploadedParts: [],
  });

  const complete = normalizeCompleteUpload({ workflowId: 'wf_1', status: 'VIDEO_STATUS_TRANSCODING' });
  assert.deepEqual(complete, { workflowId: 'wf_1', status: 'transcoding' });
  assert.deepEqual(normalizeCompleteUpload({}), { workflowId: '', status: 'unknown' });

  assert.deepEqual(normalizeJoinLinkMic({ livekitRoomName: 'lk', rtcToken: 'rtc' }), {
    livekitRoomName: 'lk',
    rtcToken: 'rtc',
  });

  assert.deepEqual(
    normalizeDanmakuResult({ accepted: true, throttled: false, moderated: false, messageId: 'm1' }),
    { accepted: true, throttled: false, moderated: false, messageId: 'm1' },
  );
  assert.deepEqual(normalizeDanmakuResult({}), {
    accepted: false,
    throttled: false,
    moderated: false,
    messageId: '',
  });

  assert.deepEqual(
    normalizeGiftResult({ ledgerId: 'l1', remainingBalanceCents: '4200', deduplicated: true }),
    { ledgerId: 'l1', remainingBalanceCents: 4200, deduplicated: true },
  );
  assert.deepEqual(normalizeGiftResult({}), {
    ledgerId: '',
    remainingBalanceCents: 0,
    deduplicated: false,
  });
});

test('fallback live and VOD sessions provide three CDN providers', () => {
  const live = buildFallbackLiveSession('room_882941', 'Demo Live');
  assert.equal(live.source, 'demo');
  assert.equal(live.room.roomId, 'room_882941');
  assert.equal(live.room.title, 'Demo Live');
  assert.equal(live.room.status, 'live');
  assert.equal(live.flvLines.length, 3);
  assert.equal(live.hlsLines.length, 3);
  assert.deepEqual(live.flvLines.map((line) => line.provider), ['aliyun', 'tencent', 'wangsu']);
  assert.equal(live.ws?.channels.length, 3);
  assert.ok(live.room.streamKey.startsWith('sk_demo_'));

  const vod = buildFallbackVodSession('vod_demo_star_03', 'UID 8829***');
  assert.equal(vod.source, 'demo');
  assert.equal(vod.video, null);
  assert.equal(vod.dashLines.length, 3);
  assert.equal(vod.hlsLines.length, 3);
  assert.equal(vod.drmPlayToken, 'demo-play-token');
  assert.equal(vod.watermark?.displayText, 'UID 8829***');
  assert.equal(vod.hevcEnabled, false);

  const noDrmVod = buildFallbackVodSession('vod_uploaded_1');
  assert.equal(noDrmVod.drmPlayToken, null);
  assert.match(noDrmVod.watermark?.displayText ?? '', /UID/);
});

test('watch history adapters accept camelCase and snake_case payloads with safe defaults', () => {
  const camel = normalizeWatchHistoryItem({
    userUid: 'u_1',
    videoId: 'vid_camel',
    episode: '3',
    positionSec: '120',
    durationSec: '600',
    progressPercent: '20',
    completed: false,
    title: '影片',
    coverPath: '/vod-media/camel.jpg',
    watchedAtUnix: '1700000000',
  });
  assert.deepEqual(camel, {
    userUid: 'u_1',
    videoId: 'vid_camel',
    episode: 3,
    positionSec: 120,
    durationSec: 600,
    progressPercent: 20,
    completed: false,
    title: '影片',
    coverPath: '/vod-media/camel.jpg',
    watchedAtUnix: 1_700_000_000,
  });

  const snake = normalizeWatchHistoryItem({
    user_uid: 'u_2',
    video_id: 'vid_snake',
    episode: 2,
    position_sec: '30',
    duration_sec: '100',
    progress_percent: 30,
    completed: true,
    title: '蛇形',
    cover_path: '/vod-media/snake.jpg',
    watched_at_unix: '1700000001',
  });
  assert.equal(snake.userUid, 'u_2');
  assert.equal(snake.videoId, 'vid_snake');
  assert.equal(snake.episode, 2);
  assert.equal(snake.positionSec, 30);
  assert.equal(snake.durationSec, 100);
  assert.equal(snake.progressPercent, 30);
  assert.equal(snake.completed, true);
  assert.equal(snake.coverPath, '/vod-media/snake.jpg');
  assert.equal(snake.watchedAtUnix, 1_700_000_001);

  const fallback = normalizeWatchHistoryItem({});
  assert.equal(fallback.userUid, 'guest');
  assert.equal(fallback.videoId, '');
  assert.equal(fallback.episode, 1);
  assert.equal(fallback.positionSec, 0);
  assert.equal(fallback.durationSec, 0);
  assert.equal(fallback.progressPercent, 0);
  assert.equal(fallback.completed, false);
  assert.equal(fallback.watchedAtUnix, 0);

  const computedProgress = normalizeWatchHistoryItem({
    videoId: 'vid_progress',
    positionSec: 25,
    durationSec: 100,
  });
  assert.equal(computedProgress.progressPercent, 25);
  const clampedProgress = normalizeWatchHistoryItem({
    videoId: 'vid_clamped',
    positionSec: -5,
    durationSec: 100,
    progressPercent: 150,
    episode: 0,
  });
  assert.equal(clampedProgress.progressPercent, 100);
  assert.equal(clampedProgress.positionSec, 0);
  assert.equal(clampedProgress.episode, 1);

  assert.deepEqual(
    normalizeRecordWatchHistoryResponse({ item: { videoId: 'vid_1', title: 'T' } }).item?.videoId,
    'vid_1',
  );
  assert.equal(normalizeRecordWatchHistoryResponse({}).item, null);

  const list = normalizeListWatchHistoryResponse({
    items: [{ videoId: 'a' }, { video_id: 'b' }, null as never],
    page: { page: 2, pageSize: '10', total: '21' },
  });
  assert.deepEqual(
    list.items.map((item) => item.videoId),
    ['a', 'b'],
  );
  assert.deepEqual(list.page, { page: 2, pageSize: 10, total: 21 });
  const snakePageList = normalizeListWatchHistoryResponse({
    items: [],
    page: { page: '3', page_size: '5', total: 7 },
  });
  assert.deepEqual(snakePageList.page, { page: 3, pageSize: 5, total: 7 });
  const emptyList = normalizeListWatchHistoryResponse({});
  assert.deepEqual(emptyList.items, []);
  assert.deepEqual(emptyList.page, { page: 1, pageSize: 20, total: 0 });

  assert.deepEqual(normalizeDeleteWatchHistoryResponse({ deleted: true }), { deleted: true });
  assert.deepEqual(normalizeDeleteWatchHistoryResponse({}), { deleted: false });
  assert.deepEqual(normalizeClearWatchHistoryResponse({ deletedCount: '5' }), { deletedCount: 5 });
  assert.deepEqual(normalizeClearWatchHistoryResponse({ deleted_count: '3' }), { deletedCount: 3 });
  assert.deepEqual(normalizeClearWatchHistoryResponse({}), { deletedCount: 0 });
});

test('normalizeEnterLiveRoomResponse parses live ABR camelCase and snake_case fields', () => {
  const camel = normalizeEnterLiveRoomResponse({
    room: { roomId: 'room_abr', title: 'ABR Live', status: 'ROOM_STATUS_LIVE' },
    abrMasterHlsUrl: '/api/v1/live/rooms/room_abr/master.m3u8',
    abrMode: 'pull_on_demand',
    abrProfiles: [
      {
        quality: 'origin',
        width: '1920',
        height: '1080',
        bitrateKbps: '4500',
        codec: 'VIDEO_CODEC_H264',
        playlistPath: '/srs-live/live/room_abr.m3u8',
      },
      {
        quality: '720p',
        width: 1280,
        height: 720,
        bitrateKbps: 2500,
        codec: 'h264',
        playlistPath: '/srs-live/live/room_abr_720p.m3u8',
      },
      {
        quality: '360p',
        width: 640,
        height: 360,
        bitrateKbps: 600,
        codec: 'VIDEO_CODEC_H264',
      },
      null as never,
    ],
  });
  assert.equal(camel.abrMasterHlsUrl, '/api/v1/live/rooms/room_abr/master.m3u8');
  assert.equal(camel.abrMode, 'pull_on_demand');
  assert.equal(camel.abrProfiles?.length, 3);
  assert.deepEqual(camel.abrProfiles?.[0], {
    quality: 'origin',
    width: 1920,
    height: 1080,
    bitrateKbps: 4500,
    codec: 'h264',
    playlistPath: '/srs-live/live/room_abr.m3u8',
  });
  assert.deepEqual(camel.abrProfiles?.[1], {
    quality: '720p',
    width: 1280,
    height: 720,
    bitrateKbps: 2500,
    codec: 'h264',
    playlistPath: '/srs-live/live/room_abr_720p.m3u8',
  });
  assert.equal(camel.abrProfiles?.[2]?.playlistPath, '');

  const snake = normalizeEnterLiveRoomResponse({
    room: { roomId: 'room_abr' },
    abr_master_hls_url:
      'http://127.0.0.1:18080/api/v1/live/rooms/room_abr/master.m3u8',
    abr_mode: 'push_eager',
    abr_profiles: [
      {
        quality: '480p',
        width: '854',
        height: '480',
        bitrate_kbps: '1000',
        codec: 'VIDEO_CODEC_H264',
        playlist_path: '/srs-live/live/room_abr_480p.m3u8',
      },
    ],
  });
  assert.equal(snake.abrMasterHlsUrl, '/api/v1/live/rooms/room_abr/master.m3u8');
  assert.equal(snake.abrMode, 'push_eager');
  assert.deepEqual(snake.abrProfiles, [
    {
      quality: '480p',
      width: 854,
      height: 480,
      bitrateKbps: 1000,
      codec: 'h264',
      playlistPath: '/srs-live/live/room_abr_480p.m3u8',
    },
  ]);

  const legacy = normalizeEnterLiveRoomResponse({ room: { roomId: 'room_old' } });
  assert.equal(legacy.abrMasterHlsUrl, '');
  assert.deepEqual(legacy.abrProfiles, []);
  assert.equal(legacy.abrMode, '');
});

test('fallback live session keeps ABR fields safely empty', () => {
  const live = buildFallbackLiveSession('room_demo_abr');
  assert.equal(live.abrMasterHlsUrl, '');
  assert.deepEqual(live.abrProfiles, []);
  assert.equal(live.abrMode, '');
});

test('normalizeUploadSession supports multipart fields in camelCase and snake_case', () => {
  const camel = normalizeUploadSession({
    videoId: 'vod_mp',
    instantHit: false,
    uploadUrl: '',
    rawObjectKey: 'raw/owner/vod_mp.mp4',
    expiresAtUnix: '1900000000',
    uploadMode: 'multipart',
    uploadId: 'up_1',
    partSizeBytes: '8388608',
    totalParts: 12,
    resumed: true,
    uploadedParts: [
      { partNumber: 2, etag: '"etag-2"', sizeBytes: '8388608' },
      { partNumber: 1, etag: 'etag-1', sizeBytes: 8388608 },
      { partNumber: 0, etag: 'bad', sizeBytes: 1 },
    ],
  });
  assert.equal(camel.uploadMode, 'multipart');
  assert.equal(camel.uploadId, 'up_1');
  assert.equal(camel.partSizeBytes, 8_388_608);
  assert.equal(camel.totalParts, 12);
  assert.equal(camel.resumed, true);
  assert.deepEqual(camel.uploadedParts, [
    { partNumber: 1, etag: 'etag-1', sizeBytes: 8_388_608 },
    { partNumber: 2, etag: 'etag-2', sizeBytes: 8_388_608 },
  ]);

  const snake = normalizeUploadSession({
    video_id: 'vod_mp_snake',
    instant_hit: false,
    upload_url: '',
    raw_object_key: 'raw/owner/vod_mp_snake.mp4',
    expires_at_unix: '1900000001',
    upload_mode: 'multipart',
    upload_id: 'up_2',
    part_size_bytes: 5_242_880,
    total_parts: 3,
    resumed: true,
    uploaded_parts: [{ part_number: '1', etag: '"etag-s1"', size_bytes: '5242880' }],
  });
  assert.equal(snake.videoId, 'vod_mp_snake');
  assert.equal(snake.rawObjectKey, 'raw/owner/vod_mp_snake.mp4');
  assert.equal(snake.expiresAtUnix, 1_900_000_001);
  assert.equal(snake.uploadMode, 'multipart');
  assert.equal(snake.uploadId, 'up_2');
  assert.equal(snake.partSizeBytes, 5_242_880);
  assert.equal(snake.totalParts, 3);
  assert.equal(snake.resumed, true);
  assert.deepEqual(snake.uploadedParts, [
    { partNumber: 1, etag: 'etag-s1', sizeBytes: 5_242_880 },
  ]);

  const legacy = normalizeUploadSession({ videoId: 'vod_legacy' });
  assert.equal(legacy.uploadMode, 'single');
  assert.equal(legacy.uploadId, '');
  assert.equal(legacy.partSizeBytes, 0);
  assert.equal(legacy.totalParts, 0);
  assert.equal(legacy.resumed, false);
  assert.deepEqual(legacy.uploadedParts, []);
});

test('normalizeUploadedParts and part sign/list adapters normalize both wire styles', () => {
  assert.deepEqual(
    normalizeUploadedParts([
      { partNumber: '3', etag: ' W/"e3" ', sizeBytes: '100' },
      { part_number: 1, etag: '"e1"', size_bytes: 200 },
      null as never,
      { partNumber: 0, etag: 'bad' },
    ]),
    [
      { partNumber: 1, etag: 'e1', sizeBytes: 200 },
      { partNumber: 3, etag: 'e3', sizeBytes: 100 },
    ],
  );
  assert.deepEqual(normalizeUploadedParts(undefined), []);

  assert.deepEqual(
    normalizeSignVodUploadParts({
      videoId: 'vod_1',
      uploadId: 'up_1',
      parts: [
        {
          part_number: 2,
          upload_url: ' https://minio/part2 ',
          expires_at_unix: '1900000002',
        },
        { partNumber: 1, uploadUrl: 'https://minio/part1', expiresAtUnix: 1_900_000_001 },
        { partNumber: 3, uploadUrl: '' },
      ],
    }),
    [
      { partNumber: 1, uploadUrl: 'https://minio/part1', expiresAtUnix: 1_900_000_001 },
      { partNumber: 2, uploadUrl: 'https://minio/part2', expiresAtUnix: 1_900_000_002 },
    ],
  );

  assert.deepEqual(
    normalizeListVodUploadParts({
      video_id: 'vod_1',
      upload_id: 'up_1',
      part_size_bytes: '8388608',
      total_parts: 2,
      parts: [{ part_number: 1, etag: '"e1"', size_bytes: '8388608' }],
    }),
    [{ partNumber: 1, etag: 'e1', sizeBytes: 8_388_608 }],
  );
  assert.deepEqual(normalizeListVodUploadParts({}), []);
  assert.deepEqual(normalizeAbortVodUpload({ aborted: true }), { aborted: true });
  assert.deepEqual(normalizeAbortVodUpload({}), { aborted: false });
});
