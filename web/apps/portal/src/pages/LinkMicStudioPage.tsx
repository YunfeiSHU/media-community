import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { ChangeEvent } from 'react';
import {
  ArrowLeft,
  Check,
  Copy,
  Mic,
  MicOff,
  PhoneOff,
  Square,
  TriangleAlert,
  Upload,
  Volume2,
} from 'lucide-react';
import type { RouteMatch } from '../lib/routes.ts';
import { buildLinkMicPath, buildLivePath } from '../lib/routes.ts';
import type { JoinLinkMicResult } from '../lib/types.ts';
import { api } from '../lib/api.ts';
import {
  normalizeEnterLiveRoomResponse,
  normalizeJoinLinkMic,
} from '../lib/adapters.ts';
import {
  applyForMic,
  formatMicSlotSummary,
  hydrateRoomUiStateFromBackend,
  ignoreApplicant,
} from '../lib/liveState.ts';
import type { LiveRoomUiState } from '../lib/liveState.ts';
import {
  getSafeStorage,
  readRememberedRooms,
  rememberCreatedRoom,
} from '../lib/sessions.ts';
import {
  fetchSrsActiveStreams,
  parseDerivedSrsStreamName,
  pickActiveRoomStream,
} from '../lib/srsStreams.ts';
import {
  LinkMicRtcController,
  createIdleLinkMicSnapshot,
  isLinkMicPeerGuestId,
  resolveLinkMicDisplayName,
  resolveLinkMicGuestId,
  resolveLinkMicStorageKey,
} from '../lib/linkMicRtc.ts';
import type {
  LinkMicAudioProcessingOptions,
  LinkMicRtcSnapshot,
} from '../lib/linkMicRtc.ts';
import { copyToClipboard } from '../utils/clipboard.ts';
import { errorText, randomToken } from '../utils/misc.ts';
import { Avatar } from '../components/Avatar.tsx';
import { ToastViewport, useToast } from '../components/Toast.tsx';

export interface LinkMicStudioPageProps {
  route: RouteMatch;
  navigate: (to: string, options?: { replace?: boolean }) => void;
  reducedMotion: boolean;
}

interface StoredLinkMicCredential extends JoinLinkMicResult {
  roomId: string;
}

interface RoomOption {
  roomId: string;
  title: string;
  live: boolean;
}

interface RoomMeta {
  roomId: string;
  title: string;
  anchorUid: string;
  maxMicSlots: number;
}

const AUDIO_PROCESSING_OPTIONS: ReadonlyArray<{
  key: keyof LinkMicAudioProcessingOptions;
  label: string;
}> = [
  { key: 'echoCancellation', label: '回声消除 AEC' },
  { key: 'noiseSuppression', label: '降噪 NS' },
  { key: 'autoGainControl', label: '自动增益 AGC' },
];

const DEFAULT_SELF_LINK_MIC_UID = 'guest';

function getSessionStorage(): Storage | null {
  try {
    return typeof window !== 'undefined' ? window.sessionStorage : null;
  } catch {
    return null;
  }
}

function linkMicStorageKey(
  roomId: string,
  guestId: string = DEFAULT_SELF_LINK_MIC_UID,
): string {
  const key = resolveLinkMicStorageKey(roomId, guestId);
  return key !== '' ? key : `media_portal_linkmic:${roomId.trim()}`;
}

function readStoredLinkMicCredential(
  roomId: string,
  guestId: string = DEFAULT_SELF_LINK_MIC_UID,
): StoredLinkMicCredential | null {
  const id = roomId.trim();
  const storage = getSessionStorage();
  if (id === '' || !storage) {
    return null;
  }
  try {
    const raw = storage.getItem(linkMicStorageKey(id, guestId));
    if (!raw) {
      return null;
    }
    const parsed = JSON.parse(raw) as Partial<StoredLinkMicCredential> | null;
    const livekitRoomName =
      typeof parsed?.livekitRoomName === 'string' ? parsed.livekitRoomName.trim() : '';
    const rtcToken = typeof parsed?.rtcToken === 'string' ? parsed.rtcToken.trim() : '';
    if (livekitRoomName === '' || rtcToken === '') {
      return null;
    }
    return {
      roomId:
        typeof parsed?.roomId === 'string' && parsed.roomId.trim() !== ''
          ? parsed.roomId
          : id,
      livekitRoomName,
      rtcToken,
    };
  } catch {
    return null;
  }
}

function writeStoredLinkMicCredential(
  roomId: string,
  credential: JoinLinkMicResult,
  guestId: string = DEFAULT_SELF_LINK_MIC_UID,
): void {
  const id = roomId.trim();
  const storage = getSessionStorage();
  if (id === '' || !storage) {
    return;
  }
  try {
    const payload: StoredLinkMicCredential = {
      roomId: id,
      livekitRoomName: credential.livekitRoomName,
      rtcToken: credential.rtcToken,
    };
    storage.setItem(linkMicStorageKey(id, guestId), JSON.stringify(payload));
  } catch {
    // Session storage errors (private mode / quota) are non-fatal.
  }
}

function removeStoredLinkMicCredential(
  roomId: string,
  guestId: string = DEFAULT_SELF_LINK_MIC_UID,
): void {
  const id = roomId.trim();
  const storage = getSessionStorage();
  if (id === '' || !storage) {
    return;
  }
  try {
    storage.removeItem(linkMicStorageKey(id, guestId));
  } catch {
    // Session storage errors (private mode / quota) are non-fatal.
  }
}

function LevelMeter({
  value,
  label,
  tone,
}: {
  value: number;
  label: string;
  tone: 'cyan' | 'emerald';
}) {
  const normalized = Number.isFinite(value)
    ? Math.max(0, Math.min(100, Math.round(value)))
    : 0;
  const segments = 24;
  const lit = Math.round((normalized / 100) * segments);
  return (
    <div
      className={`lms-meter lms-meter-${tone}`}
      role="meter"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={normalized}
    >
      {Array.from({ length: segments }, (_, index) => (
        <span
          key={index}
          className={`lms-meter-seg ${index < lit ? 'is-lit' : ''}`.trim()}
        />
      ))}
    </div>
  );
}

export function LinkMicStudioPage({ route, navigate }: LinkMicStudioPageProps) {
  const routeRoomId = (route.params.roomId ?? '').trim();
  const selfMicUid = useMemo(
    () => resolveLinkMicGuestId(route.query.micUid),
    [route.query.micUid],
  );
  const selfDisplayName = useMemo(
    () => resolveLinkMicDisplayName(selfMicUid),
    [selfMicUid],
  );
  const identityLabel =
    selfMicUid === 'guest' ? `${selfDisplayName} (guest)` : selfDisplayName;
  const { toasts, push, dismiss } = useToast();

  const [selectedRoomId, setSelectedRoomId] = useState(routeRoomId);
  const [roomOptions, setRoomOptions] = useState<RoomOption[]>(() =>
    routeRoomId !== ''
      ? [{ roomId: routeRoomId, title: '', live: true }]
      : [],
  );
  const [roomMeta, setRoomMeta] = useState<RoomMeta | null>(null);
  const [liveState, setLiveState] = useState<LiveRoomUiState>(() => ({
    seats: [],
    applicants: [],
  }));
  const [requireApproval, setRequireApproval] = useState(false);
  const [credential, setCredential] = useState<JoinLinkMicResult | null>(null);
  const [rtcSnapshot, setRtcSnapshot] = useState<LinkMicRtcSnapshot>(() =>
    createIdleLinkMicSnapshot(),
  );
  const [busy, setBusy] = useState(false);

  const rtcControllerRef = useRef<LinkMicRtcController | null>(null);
  const mountedRef = useRef(true);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      const controller = rtcControllerRef.current;
      rtcControllerRef.current = null;
      if (controller) {
        void controller.disconnect();
      }
    };
  }, []);

  const createController = useCallback(
    (next: JoinLinkMicResult): LinkMicRtcController => {
      const previous = rtcControllerRef.current;
      if (previous) {
        rtcControllerRef.current = null;
        void previous.disconnect();
      }
      let created: LinkMicRtcController | null = null;
      const controller = new LinkMicRtcController({
        roomName: next.livekitRoomName,
        token: next.rtcToken,
        onStateChange: (snapshot) => {
          if (mountedRef.current && rtcControllerRef.current === created) {
            setRtcSnapshot(snapshot);
          }
        },
      });
      created = controller;
      rtcControllerRef.current = controller;
      setRtcSnapshot(controller.getSnapshot());
      return controller;
    },
    [],
  );

  const refreshRoomState = useCallback(
    async (roomId: string, isCancelled: () => boolean): Promise<void> => {
      const id = roomId.trim();
      if (id === '') {
        return;
      }
      try {
        const raw = await api.enterLiveRoom(id);
        if (isCancelled()) {
          return;
        }
        const normalized = normalizeEnterLiveRoomResponse(raw, id);
        const room = normalized.room;
        if (room.roomId === '') {
          return;
        }
        setRoomMeta({
          roomId: room.roomId,
          title: room.title || room.roomId,
          anchorUid: room.anchorUid || 'anchor',
          maxMicSlots: room.maxMicSlots > 0 ? room.maxMicSlots : 9,
        });
        setLiveState(
          hydrateRoomUiStateFromBackend(
            {
              anchorUid: room.anchorUid,
              activeMicUids: room.activeMicUids ?? [],
              maxMicSlots: room.maxMicSlots,
            },
            { selfUid: selfMicUid, selfName: selfDisplayName },
          ),
        );
        rememberCreatedRoom(getSafeStorage(), room);
      } catch (error) {
        if (isCancelled()) {
          return;
        }
        setRoomMeta((prev) =>
          prev ?? { roomId: id, title: id, anchorUid: 'anchor', maxMicSlots: 9 },
        );
        setLiveState((prev) =>
          prev.seats.length > 0
            ? prev
            : hydrateRoomUiStateFromBackend(
                { anchorUid: 'anchor', activeMicUids: [], maxMicSlots: 9 },
                { selfUid: selfMicUid, selfName: selfDisplayName },
              ),
        );
        push({
          tone: 'warning',
          title: '直播间状态加载失败',
          message: errorText(error, '请确认 bff-web 与直播服务可用'),
        });
      }
    },
    [push, selfDisplayName, selfMicUid],
  );

  // Probe real SRS active streams and remembered rooms for the room selector.
  useEffect(() => {
    let cancelled = false;
    void (async () => {
      let streams: Awaited<ReturnType<typeof fetchSrsActiveStreams>> = [];
      try {
        streams = await fetchSrsActiveStreams();
      } catch {
        streams = [];
      }
      if (cancelled) {
        return;
      }
      const remembered = readRememberedRooms(getSafeStorage());
      const options: RoomOption[] = [];
      const seen = new Set<string>();
      const add = (roomId: string, title: string, live: boolean): void => {
        const id = roomId.trim();
        if (id === '' || seen.has(id)) {
          return;
        }
        seen.add(id);
        options.push({ roomId: id, title, live });
      };
      if (routeRoomId !== '') {
        add(routeRoomId, '', true);
      }
      for (const stream of streams) {
        if (stream.active === false) {
          continue;
        }
        if (parseDerivedSrsStreamName(stream.name) !== null) {
          continue;
        }
        add(stream.name, `真实直播间 · ${stream.name.replace(/^room_/, '')}`, true);
      }
      for (const room of remembered) {
        add(room.roomId, room.title, false);
      }
      setRoomOptions(options);
      if (routeRoomId === '') {
        const activeRoom = pickActiveRoomStream(streams)?.name ?? '';
        const fallbackRoom = remembered[0]?.roomId ?? options[0]?.roomId ?? '';
        setSelectedRoomId((prev) => (prev !== '' ? prev : activeRoom || fallbackRoom));
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [routeRoomId]);

  useEffect(() => {
    if (routeRoomId === '') {
      return;
    }
    setSelectedRoomId((prev) => (prev === routeRoomId ? prev : routeRoomId));
  }, [routeRoomId]);

  // Load the selected room's real backend state + any stored RTC credential.
  useEffect(() => {
    if (selectedRoomId === '') {
      return undefined;
    }
    let cancelled = false;
    const previous = rtcControllerRef.current;
    rtcControllerRef.current = null;
    if (previous) {
      void previous.disconnect();
    }
    setRtcSnapshot(createIdleLinkMicSnapshot());
    setCredential(null);
    setRoomMeta(null);
    setLiveState({ seats: [], applicants: [] });
    setRequireApproval(false);
    setBusy(false);
    const stored = readStoredLinkMicCredential(selectedRoomId, selfMicUid);
    if (stored) {
      const nextCredential: JoinLinkMicResult = {
        livekitRoomName: stored.livekitRoomName,
        rtcToken: stored.rtcToken,
      };
      setCredential(nextCredential);
      createController(nextCredential);
    }
    void refreshRoomState(selectedRoomId, () => cancelled || !mountedRef.current);
    return () => {
      cancelled = true;
      const current = rtcControllerRef.current;
      if (current) {
        rtcControllerRef.current = null;
        void current.disconnect();
      }
    };
  }, [createController, refreshRoomState, selectedRoomId, selfMicUid]);

  const effectiveRoomId = selectedRoomId || routeRoomId;
  const maxMicSlots = roomMeta?.maxMicSlots ?? 9;
  const selfSeated = liveState.seats.some((seat) => seat.uid === selfMicUid);
  const pendingApplicants = liveState.applicants.filter(
    (item) => item.status === 'pending',
  );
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
      : rtcSnapshot.status === 'connecting' ||
          rtcSnapshot.status === 'reconnecting'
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

  const selectableRooms = useMemo(() => {
    if (
      selectedRoomId === '' ||
      roomOptions.some((option) => option.roomId === selectedRoomId)
    ) {
      return roomOptions;
    }
    return [
      { roomId: selectedRoomId, title: '', live: true },
      ...roomOptions,
    ];
  }, [roomOptions, selectedRoomId]);

  const requireController = (): LinkMicRtcController | null => {
    const controller = rtcControllerRef.current;
    if (!controller) {
      push({
        tone: 'error',
        title: 'LiveKit 语音不可用',
        message: '请先上麦并接入 LiveKit 语音',
      });
      return null;
    }
    return controller;
  };

  const joinAndConnect = async (): Promise<void> => {
    if (busy) {
      return;
    }
    const roomId = effectiveRoomId;
    if (roomId === '') {
      push({ tone: 'warning', title: '请先选择直播间' });
      return;
    }
    setBusy(true);
    let result: JoinLinkMicResult;
    try {
      const raw = await api.joinLinkMic(roomId, { guestId: selfMicUid });
      result = normalizeJoinLinkMic(raw);
      if (result.livekitRoomName === '' || result.rtcToken === '') {
        throw new Error('BFF 返回了空的 RTC 凭证');
      }
    } catch (error) {
      if (mountedRef.current) {
        setBusy(false);
      }
      push({
        tone: 'error',
        title: '连麦申请失败',
        message: errorText(error, '无法获取 LiveKit RTC 凭证'),
      });
      return;
    }
    if (mountedRef.current) {
      setCredential(result);
    }
    writeStoredLinkMicCredential(roomId, result, selfMicUid);
    const fallbackAnchor =
      roomMeta?.anchorUid ||
      liveState.seats.find((seat) => seat.role === 'host')?.uid ||
      'anchor';
    const fallbackSlots = roomMeta?.maxMicSlots ?? 9;
    const activeUids = Array.from(
      new Set([
        ...liveState.seats
          .filter((seat) => seat.role !== 'host')
          .map((seat) => seat.uid),
        selfMicUid,
      ]),
    );
    if (mountedRef.current) {
      setLiveState(
        hydrateRoomUiStateFromBackend(
          {
            anchorUid: fallbackAnchor,
            activeMicUids: activeUids,
            maxMicSlots: fallbackSlots,
          },
          { selfUid: selfMicUid, selfName: selfDisplayName },
        ),
      );
    }
    await refreshRoomState(roomId, () => !mountedRef.current);
    if (!mountedRef.current) {
      return;
    }
    const controller = createController(result);
    try {
      await controller.connect();
      await controller.unlockAudioPlayback();
      push({
        tone: 'success',
        title: '已上麦并接入 LiveKit 语音',
        message: '已自动解锁远端音频播放，可与对方实时互听',
      });
    } catch (error) {
      push({
        tone: 'error',
        title: 'LiveKit 语音接入失败',
        message: errorText(error),
      });
    } finally {
      if (mountedRef.current) {
        setBusy(false);
      }
    }
  };

  const handleConnectExisting = async (): Promise<void> => {
    if (busy) {
      return;
    }
    const controller =
      rtcControllerRef.current ??
      (credential ? createController(credential) : null);
    if (!controller) {
      push({
        tone: 'error',
        title: 'LiveKit 语音不可用',
        message: '请先申请上麦获取 RTC 凭证',
      });
      return;
    }
    setBusy(true);
    try {
      await controller.connect();
      await controller.unlockAudioPlayback();
      push({
        tone: 'success',
        title: 'LiveKit 语音已接入',
        message: '已自动解锁远端音频播放',
      });
    } catch (error) {
      push({
        tone: 'error',
        title: 'LiveKit 语音接入失败',
        message: errorText(error),
      });
    } finally {
      if (mountedRef.current) {
        setBusy(false);
      }
    }
  };

  const handleApply = (): void => {
    if (selfMicUid === '') {
      return;
    }
    setLiveState((prev) =>
      applyForMic(prev, {
        uid: selfMicUid,
        name: selfDisplayName,
        level: 24,
        note: '观众申请连麦（待房主审批授权）',
      }),
    );
    push({
      tone: 'info',
      title: '已提交连麦申请',
      message: '等待房主审批授权后签发 RTC 凭证',
    });
  };

  const handleApproveApplicant = async (uid: string): Promise<void> => {
    if (busy) {
      return;
    }
    const applicant = liveState.applicants.find((item) => item.uid === uid);
    if (!applicant) {
      push({ tone: 'error', title: '审批失败', message: '未找到该连麦申请' });
      return;
    }
    await joinAndConnect();
  };

  const handleRejectApplicant = (uid: string): void => {
    setLiveState((prev) => ignoreApplicant(prev, uid));
    push({ tone: 'info', title: '已拒绝连麦申请' });
  };

  const handleLeaveLinkMic = async (targetUid?: string): Promise<void> => {
    if (busy) {
      return;
    }
    const roomId = effectiveRoomId;
    if (roomId === '') {
      return;
    }
    setBusy(true);
    const controller = rtcControllerRef.current;
    rtcControllerRef.current = null;
    if (controller) {
      try {
        await controller.disconnect();
      } catch {
        // RTC teardown errors must not block releasing the backend mic slot.
      }
    }
    let leaveError: unknown = null;
    try {
      await api.leaveLinkMic(
        roomId,
        targetUid
          ? { targetUid, guestId: selfMicUid }
          : { guestId: selfMicUid },
      );
    } catch (error) {
      leaveError = error;
    }
    removeStoredLinkMicCredential(roomId, selfMicUid);
    if (mountedRef.current) {
      setCredential(null);
      setRtcSnapshot(createIdleLinkMicSnapshot());
    }
    await refreshRoomState(roomId, () => !mountedRef.current);
    if (mountedRef.current) {
      setBusy(false);
    }
    if (leaveError) {
      push({
        tone: 'warning',
        title: '下麦请求失败',
        message: errorText(leaveError),
      });
    } else {
      push({ tone: 'success', title: '已下麦并断开 LiveKit 语音' });
    }
  };

  const handleToggleMicrophone = async (): Promise<void> => {
    const controller = requireController();
    if (!controller) {
      return;
    }
    const stopping = rtcSnapshot.publishingSource === 'microphone';
    try {
      await controller.setMicrophoneEnabled(!stopping);
      if (stopping) {
        push({
          tone: 'info',
          title: '麦克风已停止采集',
          message: '已释放麦克风硬件占用并保持 LiveKit 语音连接',
        });
      } else {
        push({
          tone: 'success',
          title: '麦克风已上麦',
          message: '麦克风实时采集已接入 LiveKit',
        });
      }
    } catch (error) {
      push({
        tone: 'error',
        title: stopping ? '停止麦克风失败' : '麦克风上麦失败',
        message: errorText(error),
      });
    }
  };

  const handleToggleMute = async (): Promise<void> => {
    const controller = requireController();
    if (!controller) {
      return;
    }
    try {
      const muted = await controller.toggleMute();
      push({ tone: 'info', title: muted ? '已闭麦' : '已开麦' });
    } catch (error) {
      push({ tone: 'error', title: '闭麦/开麦失败', message: errorText(error) });
    }
  };

  const handleSelectDevice = async (deviceId: string): Promise<void> => {
    const controller = requireController();
    if (!controller) {
      return;
    }
    try {
      await controller.selectAudioInputDevice(deviceId);
    } catch (error) {
      push({
        tone: 'error',
        title: '切换麦克风设备失败',
        message: errorText(error),
      });
    }
  };

  const handleToggleAudioProcessing = async (
    key: keyof LinkMicAudioProcessingOptions,
    enabled: boolean,
  ): Promise<void> => {
    const controller = requireController();
    if (!controller) {
      return;
    }
    try {
      await controller.setAudioProcessing({ [key]: enabled });
    } catch (error) {
      push({
        tone: 'error',
        title: '更新麦克风处理参数失败',
        message: errorText(error),
      });
    }
  };

  const handleToggleMonitor = (): void => {
    const controller = requireController();
    if (!controller) {
      return;
    }
    controller.setMonitorEnabled(!rtcSnapshot.monitorEnabled);
  };

  const handleFileChange = (event: ChangeEvent<HTMLInputElement>): void => {
    const file = event.target.files?.[0] ?? null;
    event.target.value = '';
    if (!file) {
      return;
    }
    const controller = requireController();
    if (!controller) {
      return;
    }
    void (async () => {
      try {
        await controller.publishAudioFile(file, file.name);
        push({
          tone: 'success',
          title: '本地音频已上麦',
          message: `正在推流：${file.name}，播完自动停止`,
        });
      } catch (error) {
        push({
          tone: 'error',
          title: '本地音频上麦失败',
          message: errorText(error),
        });
      }
    })();
  };

  const handleStopAudio = async (): Promise<void> => {
    const controller = requireController();
    if (!controller) {
      return;
    }
    try {
      await controller.stopAudioFile();
      push({ tone: 'success', title: '本地音频已停止推流' });
    } catch (error) {
      push({
        tone: 'error',
        title: '停止本地音频失败',
        message: errorText(error),
      });
    }
  };

  const handleUnlockAudio = async (): Promise<void> => {
    const controller = requireController();
    if (!controller) {
      return;
    }
    const ok = await controller.unlockAudioPlayback();
    if (ok) {
      push({ tone: 'success', title: '远端音频播放已解锁' });
    } else {
      push({
        tone: 'warning',
        title: '远端音频播放仍被浏览器拦截',
        message: '请再次点击“测试/解锁远端声音”',
      });
    }
  };

  const handleRemoteVolumeChange = (event: ChangeEvent<HTMLInputElement>): void => {
    const next = Number(event.target.value);
    if (!Number.isFinite(next)) {
      return;
    }
    rtcControllerRef.current?.setRemoteVolume(next / 100);
  };

  const handleCopyInviteLink = async (): Promise<void> => {
    if (effectiveRoomId === '') {
      push({ tone: 'warning', title: '请先选择直播间' });
      return;
    }
    const peerGuestId = randomToken('guest');
    const path = buildLinkMicPath(effectiveRoomId, peerGuestId);
    const origin = typeof window !== 'undefined' ? window.location.origin : '';
    const link = `${origin}${path}`;
    const copied = await copyToClipboard(link);
    push({
      tone: copied ? 'success' : 'error',
      title: copied ? '双人互麦邀请链接已复制' : '复制失败',
      message: copied ? link : '请手动复制当前房间地址',
    });
  };

  const handleSelectRoom = (event: ChangeEvent<HTMLSelectElement>): void => {
    const next = event.target.value.trim();
    if (next === '' || next === selectedRoomId) {
      return;
    }
    setSelectedRoomId(next);
    navigate(
      buildLinkMicPath(next, selfMicUid === 'guest' ? undefined : selfMicUid),
      { replace: true },
    );
  };

  const renderPrimaryAction = () => {
    if (hasCredential && !rtcStatusActive) {
      return (
        <button
          type="button"
          className="btn btn-primary btn-sm lms-main-action"
          onClick={() => void handleConnectExisting()}
          disabled={busy}
        >
          <span>接入 LiveKit 语音</span>
        </button>
      );
    }
    if (rtcStatusActive || (hasCredential && selfSeated)) {
      return (
        <button
          type="button"
          className="btn btn-danger btn-sm lms-main-action"
          onClick={() => void handleLeaveLinkMic(selfMicUid)}
          disabled={busy}
        >
          <PhoneOff size={14} aria-hidden="true" />
          <span>下麦并断开</span>
        </button>
      );
    }
    if (requireApproval) {
      return (
        <button
          type="button"
          className="btn btn-primary btn-sm lms-main-action"
          onClick={handleApply}
          disabled={busy}
        >
          <Mic size={14} aria-hidden="true" />
          <span>申请上麦</span>
        </button>
      );
    }
    return (
      <button
        type="button"
        className="btn btn-primary btn-sm lms-main-action"
        onClick={() => void joinAndConnect()}
        disabled={busy || effectiveRoomId === ''}
      >
        <Mic size={14} aria-hidden="true" />
        <span>一键上麦并接入语音</span>
      </button>
    );
  };

  return (
    <div className="page lms-page">
      <header className="lms-toolbar">
        <div className="lms-toolbar-title">
          <h1>LiveKit 实时语音连麦测试室</h1>
        </div>
        <div className="lms-toolbar-meta">
          <label className="lms-room-select-field">
            <span className="sr-only">选择连麦测试房间</span>
            <select
              className="lms-room-select"
              aria-label="选择连麦测试房间"
              value={selectedRoomId}
              onChange={handleSelectRoom}
            >
              {effectiveRoomId === '' ? (
                <option value="">正在探测活跃房间…</option>
              ) : null}
              {selectableRooms.map((option) => (
                <option key={option.roomId} value={option.roomId}>
                  {option.roomId}
                  {option.live ? ' (LIVE)' : ''}
                  {option.title ? ` · ${option.title}` : ''}
                </option>
              ))}
            </select>
          </label>
          <span
            className={`linkmic-rtc-status lms-status-pill is-${rtcSnapshot.status}`}
            role="status"
            aria-live="polite"
          >
            LiveKit 状态：{rtcStatusLabel}
          </span>
          <span className="lms-identity-pill">
            当前身份：{identityLabel}
          </span>
        </div>
        <div className="lms-toolbar-actions">
          <button
            type="button"
            className="btn btn-cyan btn-sm"
            onClick={() => void handleCopyInviteLink()}
          >
            <Copy size={14} aria-hidden="true" />
            <span>复制双人互麦邀请链接</span>
          </button>
          <button
            type="button"
            className="btn btn-secondary btn-sm"
            onClick={() => navigate(buildLivePath(effectiveRoomId || undefined))}
          >
            <ArrowLeft size={14} aria-hidden="true" />
            <span>返回直播间</span>
          </button>
        </div>
      </header>

      <div className="lms-layout">
        <aside className="lms-panel lms-panel-left" aria-label="连麦席位与审批控制">
          <h2 className="lms-panel-title">连麦席位与审批控制</h2>
          <div className="lms-seat-head">
            <span className="lms-seat-summary">
              连麦席位（{formatMicSlotSummary(liveState, maxMicSlots)}）
            </span>
            {renderPrimaryAction()}
          </div>

          <label className="approval-toggle lms-approval-toggle" htmlFor="linkmic-studio-approval">
            <input
              id="linkmic-studio-approval"
              type="checkbox"
              aria-label="需房主审批授权"
              checked={requireApproval}
              onChange={(event) => setRequireApproval(event.target.checked)}
            />
            <span>需房主审批授权</span>
            <span className="approval-toggle-state">
              {requireApproval ? '开启：申请后需房主同意' : '关闭：开放连麦'}
            </span>
          </label>

          <section className="lms-seat-section" aria-label="已上麦席位">
            <h3>已上麦席位</h3>
            <ul className="seat-list">
              {liveState.seats.map((seat) => (
                <li key={seat.uid} className="seat-row">
                  <Avatar
                    name={seat.name}
                    hue={seat.role === 'host' ? 345 : 200}
                    size={32}
                  />
                  <div className="seat-info">
                    <span className="seat-name">{seat.name}</span>
                    <span className="seat-role">
                      {seat.role === 'host' ? '房主' : '连麦嘉宾'}
                    </span>
                  </div>
                  <span className={`seat-mic ${seat.micEnabled ? 'is-on' : 'is-off'}`.trim()}>
                    {seat.micEnabled ? (
                      <Mic size={15} aria-label="麦克风开启" />
                    ) : (
                      <MicOff size={15} aria-label="已闭麦" />
                    )}
                  </span>
                  {seat.uid === selfMicUid ? (
                    <button
                      type="button"
                      className="btn btn-secondary btn-sm seat-leave-btn"
                      disabled={busy}
                      onClick={() => void handleLeaveLinkMic(seat.uid)}
                    >
                      下麦
                    </button>
                  ) : null}
                </li>
              ))}
            </ul>
          </section>

          <section className="lms-seat-section" aria-label="申请队列">
            <h3>申请队列（{pendingApplicants.length}）</h3>
            {liveState.applicants.length === 0 ? (
              <p className="queue-empty">暂无连麦申请</p>
            ) : (
              <ul className="applicant-list">
                {liveState.applicants.map((applicant) => (
                  <li key={applicant.uid} className="applicant-row">
                    <Avatar
                      name={applicant.name}
                      hue={(applicant.level * 37) % 360}
                      size={30}
                    />
                    <div className="applicant-info">
                      <span className="applicant-name">{applicant.name}</span>
                      {applicant.note ? (
                        <span className="applicant-note">{applicant.note}</span>
                      ) : null}
                    </div>
                    <span className={`applicant-status status-${applicant.status}`}>
                      {applicant.status === 'pending'
                        ? '待审批'
                        : applicant.status === 'approved'
                          ? '已同意'
                          : '已忽略'}
                    </span>
                    {applicant.status === 'pending' ? (
                      <div className="applicant-actions">
                        <button
                          type="button"
                          className="btn btn-primary btn-sm"
                          disabled={busy}
                          onClick={() => void handleApproveApplicant(applicant.uid)}
                        >
                          同意上麦（房主授权）
                        </button>
                        <button
                          type="button"
                          className="btn btn-secondary btn-sm"
                          disabled={busy}
                          onClick={() => handleRejectApplicant(applicant.uid)}
                        >
                          拒绝
                        </button>
                      </div>
                    ) : null}
                  </li>
                ))}
              </ul>
            )}
          </section>
        </aside>

        <section className="lms-panel lms-panel-center" aria-label="双端语音舞台与实时链路诊断">
          <h2 className="lms-panel-title">双端语音舞台与实时链路诊断</h2>

          {!rtcSnapshot.canPlaybackAudio ? (
            <div className="lms-playback-bar is-warning" role="alert">
              <TriangleAlert size={16} aria-hidden="true" />
              <span>浏览器拦截了远端音频自动播放，点击右侧按钮立即开启声音</span>
              <button
                type="button"
                className="btn btn-sm lms-unlock-btn"
                onClick={() => void handleUnlockAudio()}
              >
                点击开启远端声音
              </button>
            </div>
          ) : rtcSnapshot.status === 'connected' ? (
            <div className="lms-playback-bar is-ok" role="status">
              <Check size={16} aria-hidden="true" />
              <span>远端语音输出正常 · 已解锁自动播放</span>
            </div>
          ) : (
            <div className="lms-playback-bar is-idle" role="status">
              <Volume2 size={16} aria-hidden="true" />
              <span>接入 LiveKit 语音后将在此检测远端扬声器输出</span>
            </div>
          )}

          {isLinkMicPeerGuestId(selfMicUid) && rtcSnapshot.status !== 'connected' ? (
            <div className="lms-invite-guide" role="status">
              <span>
                受邀身份 <code>{selfMicUid}</code>：点击一键上麦并接入语音，即可实时收听对方声音
              </span>
            </div>
          ) : null}

          <div className="lms-voice-stage">
            <article
              className={`lms-voice-card lms-voice-card-self ${rtcSnapshot.localLevel > 5 ? 'is-speaking' : ''}`.trim()}
            >
              <div className="lms-voice-avatar-wrap">
                <span className="lms-voice-halo" aria-hidden="true" />
                <Avatar name={selfDisplayName} hue={200} size={64} />
              </div>
              <div className="lms-voice-name">我 · {selfDisplayName}（本端）</div>
              <span className="lms-voice-state" data-local-publish-state={rtcSnapshot.publishingSource}>
                {localPublishLabel}
              </span>
              <LevelMeter
                value={rtcSnapshot.localLevel}
                label="本端音量电平"
                tone="cyan"
              />
              <div className="lms-voice-level-row">
                <span className="tabular-nums">本地电平 {rtcSnapshot.localLevel}%</span>
              </div>
            </article>

            {rtcSnapshot.remoteMembers.length === 0 ? (
              <div className="lms-voice-waiting">
                <Volume2 size={22} aria-hidden="true" />
                <strong>等待远端成员接入</strong>
                <p>复制双人互麦邀请链接发给对方，在另一浏览器窗口打开并上麦，即可实时互听。</p>
              </div>
            ) : (
              rtcSnapshot.remoteMembers.map((member) => (
                <article
                  key={member.identity}
                  className={`lms-voice-card lms-voice-card-remote ${member.audioLevel > 5 ? 'is-speaking' : ''}`.trim()}
                  data-remote-identity={member.identity}
                >
                  <div className="lms-voice-avatar-wrap">
                    <span className="lms-voice-halo" aria-hidden="true" />
                    <Avatar name={member.identity} hue={150} size={64} />
                  </div>
                  <div className="lms-voice-name">远端成员 · {member.identity}</div>
                  <span className="lms-voice-state">
                    {member.muted ? '已闭麦' : '正在接收远端音频'}
                  </span>
                  <LevelMeter
                    value={member.audioLevel}
                    label={`${member.identity} 远端音量电平`}
                    tone="emerald"
                  />
                  <div className="lms-voice-level-row">
                    <span className="tabular-nums">远端电平 {member.audioLevel}%</span>
                    <Volume2 size={14} aria-hidden="true" />
                  </div>
                </article>
              ))
            )}
          </div>

          <div className="lms-diagnostics" aria-label="WebRTC 实时链路诊断">
            <div className="lms-diag-card">
              <span className="lms-diag-label">信令通道</span>
              <strong className="lms-diag-value" data-linkmic-diagnostic="signaling">
                /livekit-ws
              </strong>
            </div>
            <div className="lms-diag-card">
              <span className="lms-diag-label">远端订阅轨</span>
              <strong className="lms-diag-value tabular-nums">
                <span data-linkmic-diagnostic="subscribed-tracks">
                  {rtcSnapshot.subscribedAudioTracks}
                </span>{' '}
                路
              </strong>
            </div>
            <div className="lms-diag-card">
              <span className="lms-diag-label">上行音频包</span>
              <strong className="lms-diag-value tabular-nums" data-linkmic-diagnostic="outbound-packets">
                {rtcSnapshot.outboundAudioPackets}
              </strong>
            </div>
            <div className="lms-diag-card">
              <span className="lms-diag-label">下行接收包</span>
              <strong className="lms-diag-value tabular-nums" data-linkmic-diagnostic="inbound-packets">
                {rtcSnapshot.inboundAudioPackets}
              </strong>
            </div>
          </div>
        </section>

        <aside className="lms-panel lms-panel-right" aria-label="音频输入、3A 处理与输出控制台">
          <h2 className="lms-panel-title">音频输入、3A 处理与输出控制台</h2>

          <section className="lms-card" aria-label="麦克风实时采集">
            <h3>麦克风实时采集</h3>
            <label className="lms-field">
              <span>麦克风输入设备</span>
              <select
                className="lms-device-select"
                aria-label="选择麦克风设备"
                value={rtcSnapshot.selectedDeviceId}
                onChange={(event) => void handleSelectDevice(event.target.value)}
              >
                <option value="">系统默认麦克风</option>
                {rtcSnapshot.audioInputDevices.map((device) => (
                  <option key={device.deviceId} value={device.deviceId}>
                    {device.label}
                  </option>
                ))}
              </select>
            </label>

            <div
              className="lms-3a-row"
              role="group"
              aria-label="麦克风 3A 音频处理"
            >
              {AUDIO_PROCESSING_OPTIONS.map((option) => {
                const checked = rtcSnapshot.audioProcessing[option.key];
                return (
                  <label
                    key={option.key}
                    className={`lms-chip ${checked ? 'is-on' : ''}`.trim()}
                  >
                    <input
                      type="checkbox"
                      aria-label={option.label}
                      checked={checked}
                      onChange={(event) =>
                        void handleToggleAudioProcessing(option.key, event.target.checked)
                      }
                    />
                    <span>{option.label}</span>
                    {checked ? <Check size={12} aria-hidden="true" /> : null}
                  </label>
                );
              })}
            </div>

            <div className="lms-mic-actions">
              <button
                type="button"
                className={`btn btn-sm ${isMicPublishing ? 'btn-danger' : 'btn-primary'}`.trim()}
                onClick={() => void handleToggleMicrophone()}
              >
                {isMicPublishing ? (
                  <Square size={13} aria-hidden="true" />
                ) : (
                  <Mic size={14} aria-hidden="true" />
                )}
                <span>{isMicPublishing ? '停止麦克风' : '麦克风上麦'}</span>
              </button>
              <button
                type="button"
                className="btn btn-secondary btn-sm"
                onClick={() => void handleToggleMute()}
              >
                {rtcSnapshot.localMuted ? (
                  <Mic size={14} aria-hidden="true" />
                ) : (
                  <MicOff size={14} aria-hidden="true" />
                )}
                <span>{rtcSnapshot.localMuted ? '开麦' : '闭麦'}</span>
              </button>
            </div>

            <div className="lms-monitor-row">
              <div className="lms-monitor-text">
                <strong>本地监听（耳返）：{rtcSnapshot.monitorEnabled ? '开' : '关'}</strong>
                <p>麦克风默认关耳返防啸叫，戴耳机可开启试音</p>
              </div>
              <button
                type="button"
                className={`lms-switch ${rtcSnapshot.monitorEnabled ? 'is-on' : ''}`.trim()}
                aria-label="本地监听开/关"
                aria-pressed={rtcSnapshot.monitorEnabled}
                onClick={handleToggleMonitor}
              >
                <span className="lms-switch-knob" aria-hidden="true" />
              </button>
            </div>
          </section>

          <section className="lms-card" aria-label="本地音频单次推流">
            <h3>本地音频单次推流</h3>
            <div className="lms-file-actions">
              <label className="btn btn-secondary btn-sm lms-file-label">
                <Upload size={14} aria-hidden="true" />
                <span>上传本地音频上麦</span>
                <input
                  type="file"
                  accept="audio/*"
                  className="linkmic-file-input"
                  aria-label="上传本地音频上麦"
                  onChange={handleFileChange}
                />
              </label>
              {isFilePublishing ? (
                <button
                  type="button"
                  className="btn btn-secondary btn-sm"
                  onClick={() => void handleStopAudio()}
                >
                  <Square size={13} aria-hidden="true" />
                  <span>停止音频</span>
                </button>
              ) : null}
            </div>
            {isFilePublishing ? (
              <p className="lms-file-status">
                正在推流：{rtcSnapshot.publishingLabel || '本地音频'}
              </p>
            ) : null}
            <p className="lms-card-hint">上传后单次推流，播完自动停止</p>
          </section>

          <section className="lms-card" aria-label="远端输出音量">
            <h3>远端输出音量</h3>
            <div className="lms-volume-row">
              <Volume2 size={16} aria-hidden="true" />
              <input
                type="range"
                min={0}
                max={100}
                step={1}
                aria-label="远端输出音量"
                value={remoteVolumePercent}
                disabled={!hasCredential}
                onChange={handleRemoteVolumeChange}
              />
              <span className="tabular-nums lms-volume-value">{remoteVolumePercent}%</span>
            </div>
            <button
              type="button"
              className="btn btn-secondary btn-sm lms-unlock-remote"
              onClick={() => void handleUnlockAudio()}
            >
              <Volume2 size={14} aria-hidden="true" />
              <span>测试/解锁远端声音</span>
            </button>
          </section>
        </aside>
      </div>

      <ToastViewport toasts={toasts} onDismiss={dismiss} />
    </div>
  );
}
