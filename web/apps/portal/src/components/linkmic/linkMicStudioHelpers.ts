import type { JoinLinkMicResult } from '../../lib/types.ts';
import type { LiveRoomUiState } from '../../lib/liveState.ts';
import { getSafeStorage, readRememberedRooms } from '../../lib/sessions.ts';
import {
  fetchSrsActiveStreams,
  parseDerivedSrsStreamName,
  pickActiveRoomStream,
} from '../../lib/srsStreams.ts';
import type { LinkMicRtcSnapshot } from '../../lib/linkMicRtc.ts';
import type { RoomOption } from './LinkMicStudioPanels.tsx';

export async function discoverLinkMicRooms(routeRoomId: string): Promise<{
  options: RoomOption[];
  defaultRoomId: string;
}> {
  let streams: Awaited<ReturnType<typeof fetchSrsActiveStreams>> = [];
  try {
    streams = await fetchSrsActiveStreams();
  } catch {
    streams = [];
  }
  const remembered = readRememberedRooms(getSafeStorage());
  const options: RoomOption[] = [];
  const seen = new Set<string>();
  const add = (roomId: string, title: string, live: boolean): void => {
    const id = roomId.trim();
    if (id === '' || seen.has(id)) return;
    seen.add(id);
    options.push({ roomId: id, title, live });
  };
  if (routeRoomId !== '') {
    add(routeRoomId, '', true);
  }
  for (const stream of streams) {
    if (stream.active === false) continue;
    if (parseDerivedSrsStreamName(stream.name) !== null) continue;
    add(stream.name, `真实直播间 · ${stream.name.replace(/^room_/, '')}`, true);
  }
  for (const room of remembered) {
    add(room.roomId, room.title, false);
  }
  const activeRoom = pickActiveRoomStream(streams)?.name ?? '';
  const fallbackRoom = remembered[0]?.roomId ?? options[0]?.roomId ?? '';
  return {
    options,
    defaultRoomId: activeRoom || fallbackRoom,
  };
}

export function deriveLinkMicUiView(params: {
  rtcSnapshot: LinkMicRtcSnapshot;
  credential: JoinLinkMicResult | null;
  liveState: LiveRoomUiState;
  selfMicUid: string;
}) {
  const { rtcSnapshot, credential, liveState, selfMicUid } = params;
  const selfSeated = liveState.seats.some((seat) => seat.uid === selfMicUid);
  const pendingApplicants = liveState.applicants.filter((item) => item.status === 'pending');
  const hasCredential =
    credential !== null &&
    credential.livekitRoomName.trim() !== '' &&
    credential.rtcToken.trim() !== '';
  const rtcStatusActive =
    rtcSnapshot.status === 'connected' ||
    rtcSnapshot.status === 'connecting' ||
    rtcSnapshot.status === 'reconnecting';
  const rtcStatusLabel =
    rtcSnapshot.status === 'connected'
      ? '已连接'
      : rtcSnapshot.status === 'connecting' || rtcSnapshot.status === 'reconnecting'
        ? '连接中'
        : '未连接';
  const localPublishLabel = rtcSnapshot.localMuted
    ? '已闭麦'
    : rtcSnapshot.publishingSource === 'microphone'
      ? '麦克风实时采集'
      : rtcSnapshot.publishingSource === 'file'
        ? `正在推流：${rtcSnapshot.publishingLabel || '本地音频'}`
        : '待采集';
  const isMicPublishing = rtcSnapshot.publishingSource === 'microphone';
  const isFilePublishing = rtcSnapshot.publishingSource === 'file';
  const remoteVolumePercent = Math.round(rtcSnapshot.remoteVolume * 100);

  return {
    selfSeated,
    pendingApplicants,
    hasCredential,
    rtcStatusActive,
    rtcStatusLabel,
    localPublishLabel,
    isMicPublishing,
    isFilePublishing,
    remoteVolumePercent,
  };
}
