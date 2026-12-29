/**
 * Synthetic offline fallback sessions used when local BFF/SRS backends are
 * unreachable (extracted from `adapters.ts` in REQ-12.3).
 */

import type { LiveRoomSession, SignedStreamLine, VodPlaybackSession } from './types.ts';
import { maskUidLabel } from './format.ts';

/** Fallback live session used when the local backend is unavailable. */
export function buildFallbackLiveSession(
  roomId: string,
  title = 'STREAMING 演示直播间',
): LiveRoomSession {
  const nowMs = Date.now();
  const expires = Math.floor(nowMs / 1000) + 600;
  const lines = (suffix: string): SignedStreamLine[] => [
    {
      provider: 'aliyun',
      priority: 1,
      url: `https://aliyun-cdn.demo/live/${roomId}.${suffix}`,
      expiresAtUnix: expires,
      codec: 'VIDEO_CODEC_H264',
    },
    {
      provider: 'tencent',
      priority: 2,
      url: `https://tencent-cdn.demo/live/${roomId}.${suffix}`,
      expiresAtUnix: expires,
      codec: 'VIDEO_CODEC_H264',
    },
    {
      provider: 'wangsu',
      priority: 3,
      url: `https://wangsu-cdn.demo/live/${roomId}.${suffix}`,
      expiresAtUnix: expires,
      codec: 'VIDEO_CODEC_H264',
    },
  ];
  return {
    room: {
      roomId,
      anchorUid: 'anchor_demo',
      title,
      streamKey: `sk_demo_${roomId.replace(/[^a-z0-9]/gi, '').slice(-8)}`,
      status: 'live',
      srsApp: 'live',
      srsStream: roomId,
      livekitRoomName: `lk_${roomId}`,
      egressId: '',
      dvrVideoId: '',
      maxMicSlots: 9,
      activeMicUids: ['anchor_demo', 'guest_demo'],
      startedAtUnix: Math.floor(nowMs / 1000) - 5075,
    },
    flvLines: lines('flv'),
    hlsLines: lines('m3u8'),
    ws: {
      wsUrl: 'ws://localhost:8000/connection/websocket',
      token: 'demo-ws-token',
      channels: [`room_chat:${roomId}`, `room_gift:${roomId}`, `room_sys:${roomId}`],
      expiresAtUnix: expires,
    },
    degradedModules: [],
    abrMasterHlsUrl: '',
    abrProfiles: [],
    abrMode: '',
    source: 'demo',
    requestedRoomId: roomId,
  };
}

/** Fallback VOD session (no uploaded asset or backend unreachable). */
export function buildFallbackVodSession(
  videoId: string,
  displayText = `UID ${maskUidLabel('guest-882941')}`,
): VodPlaybackSession {
  const nowSec = Math.floor(Date.now() / 1000);
  const expires = nowSec + 600;
  const build = (provider: string, priority: number, suffix: string): SignedStreamLine => ({
    provider,
    priority,
    url: `https://${provider}-cdn.demo/vod/${videoId}.${suffix}`,
    expiresAtUnix: expires,
    codec: 'VIDEO_CODEC_H265',
  });
  const providers = [
    ['aliyun', 1] as const,
    ['tencent', 2] as const,
    ['wangsu', 3] as const,
  ];
  return {
    video: null,
    dashLines: providers.map(([provider, priority]) => build(provider, priority, 'mpd')),
    hlsLines: providers.map(([provider, priority]) => build(provider, priority, 'm3u8')),
    drmPlayToken: videoId.startsWith('vod_demo_') ? 'demo-play-token' : null,
    watermark: {
      displayText,
      opacity: 0.2,
      fontSizePx: 16,
      driftIntervalMs: 4000,
    },
    hevcEnabled: false,
    degradedModules: [],
    source: 'demo',
  };
}
