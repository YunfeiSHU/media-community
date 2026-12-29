import mpegts from 'mpegts.js';
import type { CoverSpec } from '../../lib/catalog.ts';
import type {
  LiveRoomSession,
  RawGetRoomContributionsResponse,
} from '../../lib/types.ts';
import type { ContributionEntry } from '../../lib/liveState.ts';
import type { SrsActiveStream } from '../../lib/srsStreams.ts';
import {
  normalizeLiveMasterHlsUrl,
  resolveLiveStreamSources,
} from '../../lib/streamUrl.ts';
import { resolveInitialLiveProtocol } from '../../lib/qualityControl.ts';
import type { CentrifugoConnectionStatus } from '../../lib/centrifugoClient.ts';
import { parseInt64 } from '../../lib/format.ts';
import { api } from '../../lib/api.ts';
import { getSafeStorage, resolveLiveRoomSession } from '../../lib/sessions.ts';
import {
  fetchSrsActiveStreams,
  findSrsStreamForRoom,
  pickActiveRoomStream,
} from '../../lib/srsStreams.ts';
import { errorText, providerLabel } from '../../utils/misc.ts';
import type { LineOption } from '../PlayerStage.tsx';

export const FALLBACK_COVER: CoverSpec = {
  scene: 'stage',
  hue: 345,
  accent: '#E11D48',
  secondary: '#06B6D4',
  seed: 'live-room-stage',
};

export function lineProtocolFor(line: Pick<LineOption, 'id' | 'url'>): 'flv' | 'hls' {
  const id = typeof line.id === 'string' ? line.id : '';
  const url = typeof line.url === 'string' ? line.url : '';
  if (
    id.startsWith('live-hls-') ||
    id === 'live-srs-hls' ||
    /\.m3u8(\?|$)/i.test(url)
  ) {
    return 'hls';
  }
  if (
    id.startsWith('live-flv-') ||
    id === 'live-srs-flv' ||
    /\.flv(\?|$)/i.test(url)
  ) {
    return 'flv';
  }
  return 'flv';
}

export function resolveSessionInitialProtocol(
  session: LiveRoomSession,
  matchedStream: SrsActiveStream | null,
): 'flv' | 'hls' {
  const app = matchedStream?.app || session.room.srsApp || 'live';
  const name =
    matchedStream?.name || session.room.srsStream || session.room.roomId || '';
  const sources = resolveLiveStreamSources(
    session.flvLines,
    session.hlsLines,
    app,
    name,
  );
  const master = normalizeLiveMasterHlsUrl(
    session.abrMasterHlsUrl,
    session.room.roomId || session.requestedRoomId,
  );
  return resolveInitialLiveProtocol({
    flvSupported: mpegts.isSupported(),
    hasFlvUrl: sources.flvUrl !== '',
    hasHlsUrl: master !== '' || sources.hlsUrl !== '',
  });
}

export function uidHue(uid: string): number {
  let hash = 0;
  for (let index = 0; index < uid.length; index += 1) {
    hash = (hash * 31 + uid.charCodeAt(index)) >>> 0;
  }
  return hash % 360;
}

export function contributionsFromRaw(
  raw: RawGetRoomContributionsResponse,
  selfUid: string,
  selfName: string,
): ContributionEntry[] {
  const entries = Array.isArray(raw?.entries) ? raw.entries : [];
  const result: ContributionEntry[] = [];
  for (const entry of entries) {
    const uid = typeof entry?.userUid === 'string' ? entry.userUid.trim() : '';
    const scoreCents = parseInt64(entry?.totalCents, 0);
    if (uid === '' || scoreCents <= 0) {
      continue;
    }
    result.push({
      uid,
      name: uid === selfUid ? selfName : uid,
      scoreCents,
      hue: uidHue(uid),
    });
  }
  return result.sort(
    (left, right) =>
      right.scoreCents - left.scoreCents || left.uid.localeCompare(right.uid),
  );
}

export function getWsStatusMeta(
  wsToken: string,
  wsStatus: CentrifugoConnectionStatus,
): { tone: string; label: string } {
  if (wsToken === '') {
    return { tone: 'idle', label: '实时互动未连接' };
  }
  switch (wsStatus) {
    case 'connected':
      return { tone: 'connected', label: '实时互动已连接' };
    case 'connecting':
      return { tone: 'connecting', label: '实时互动连接中' };
    case 'reconnecting':
      return { tone: 'reconnecting', label: '实时互动重连中' };
    case 'error':
      return { tone: 'error', label: '实时互动连接异常' };
    default:
      return { tone: 'disconnected', label: '实时互动已断开' };
  }
}

export function buildLiveLines(
  session: LiveRoomSession | null,
  streamApp: string,
  streamName: string,
  liveSources: { flvUrl: string; hlsUrl: string },
): LineOption[] {
  if (!session) {
    return [];
  }
  const mergedLines: LineOption[] = [];
  const sortedFlv = session.flvLines
    .slice()
    .sort((left, right) => left.priority - right.priority);
  for (let index = 0; index < sortedFlv.length; index += 1) {
    const line = sortedFlv[index];
    if (!line) {
      continue;
    }
    const mapped = resolveLiveStreamSources([line], [], streamApp, streamName).flvUrl;
    if (mapped !== '') {
      mergedLines.push({
        id: `live-flv-${index}-${line.provider}`,
        provider: line.provider,
        label: `FLV 线路${index + 1} · ${providerLabel(line.provider)}`,
        url: mapped,
        priority: line.priority,
      });
    }
  }
  const sortedHls = session.hlsLines
    .slice()
    .sort((left, right) => left.priority - right.priority);
  for (let index = 0; index < sortedHls.length; index += 1) {
    const line = sortedHls[index];
    if (!line) {
      continue;
    }
    const mapped = resolveLiveStreamSources([], [line], streamApp, streamName).hlsUrl;
    if (mapped !== '') {
      mergedLines.push({
        id: `live-hls-${index}-${line.provider}`,
        provider: line.provider,
        label: `HLS 线路${index + 1} · ${providerLabel(line.provider)}`,
        url: mapped,
        priority: line.priority,
      });
    }
  }
  if (mergedLines.length > 0) {
    return mergedLines;
  }
  if (liveSources.flvUrl !== '') {
    return [
      {
        id: 'live-srs-flv',
        provider: 'srs',
        label: 'SRS HTTP-FLV',
        url: liveSources.flvUrl,
        priority: 1,
      },
    ];
  }
  if (liveSources.hlsUrl !== '') {
    return [
      {
        id: 'live-srs-hls',
        provider: 'srs',
        label: 'SRS HLS',
        url: liveSources.hlsUrl,
        priority: 1,
      },
    ];
  }
  return [];
}

export function buildFallbackLiveSession(
  targetRoomId: string,
  matched: SrsActiveStream | null,
): LiveRoomSession {
  return {
    room: {
      roomId: targetRoomId,
      anchorUid: '',
      title: 'STREAMING 直播间',
      streamKey: '',
      status: matched ? 'live' : 'idle',
      srsApp: matched?.app || 'live',
      srsStream: matched?.name || targetRoomId,
      livekitRoomName: '',
      egressId: '',
      dvrVideoId: '',
      maxMicSlots: 9,
      activeMicUids: [],
      startedAtUnix: 0,
    },
    flvLines: [],
    hlsLines: [],
    ws: null,
    degradedModules: [],
    abrMasterHlsUrl: '',
    abrProfiles: [],
    abrMode: '',
    source: 'backend',
    requestedRoomId: targetRoomId,
  };
}

export function colorLabel(value: string): string {
  switch (value) {
    case '#F8FAFC':
      return '白色';
    case '#FDE047':
      return '黄色';
    case '#F472B6':
      return '粉色';
    case '#22D3EE':
      return '青色';
    case '#A78BFA':
      return '紫色';
    case '#FB7185':
      return '绯红';
    default:
      return '默认';
  }
}

export async function probeAndResolveLiveRoom(params: {
  routeRoomId: string;
  fallbackRoomId?: string;
}): Promise<{
  srsList: SrsActiveStream[];
  srsProbeError: string;
  targetRoomId: string;
  resolved: Awaited<ReturnType<typeof resolveLiveRoomSession>> | null;
  matched: SrsActiveStream | null;
  resolveError: unknown;
}> {
  let srsList: SrsActiveStream[] = [];
  let srsProbeError = '';
  try {
    srsList = await fetchSrsActiveStreams();
  } catch (error) {
    srsProbeError = errorText(error, 'SRS 活跃流探测失败');
  }
  const targetRoomId =
    params.routeRoomId ||
    pickActiveRoomStream(srsList)?.name ||
    params.fallbackRoomId ||
    '';
  if (targetRoomId === '') {
    return { srsList, srsProbeError, targetRoomId: '', resolved: null, matched: null, resolveError: null };
  }
  try {
    const resolved = await resolveLiveRoomSession(api, targetRoomId, {
      storage: getSafeStorage(),
    });
    const matched =
      findSrsStreamForRoom(srsList, resolved.session.room) ??
      (resolved.session.room.roomId === targetRoomId
        ? srsList.find((stream) => stream.name === targetRoomId) ?? null
        : null);
    return { srsList, srsProbeError, targetRoomId, resolved, matched, resolveError: null };
  } catch (resolveError) {
    const matched =
      findSrsStreamForRoom(srsList, {
        roomId: targetRoomId,
        srsApp: 'live',
        srsStream: targetRoomId,
      }) ??
      srsList.find((stream) => stream.name === targetRoomId) ??
      null;
    return { srsList, srsProbeError, targetRoomId, resolved: null, matched, resolveError };
  }
}
