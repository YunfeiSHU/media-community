import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { ChangeEvent } from 'react';
import { Mic, PhoneOff } from 'lucide-react';
import type { RouteMatch } from '../lib/routes.ts';
import { buildLinkMicPath } from '../lib/routes.ts';
import type { JoinLinkMicResult } from '../lib/types.ts';
import { api } from '../lib/api.ts';
import {
  normalizeEnterLiveRoomResponse,
  normalizeJoinLinkMic,
} from '../lib/adapters.ts';
import {
  applyForMic,
  hydrateRoomUiStateFromBackend,
  ignoreApplicant,
} from '../lib/liveState.ts';
import type { LiveRoomUiState } from '../lib/liveState.ts';
import { getSafeStorage, rememberCreatedRoom } from '../lib/sessions.ts';
import {
  LinkMicRtcController,
  createIdleLinkMicSnapshot,
  resolveLinkMicDisplayName,
  resolveLinkMicGuestId,
} from '../lib/linkMicRtc.ts';
import type {
  LinkMicAudioProcessingOptions,
  LinkMicRtcSnapshot,
} from '../lib/linkMicRtc.ts';
import { copyToClipboard } from '../utils/clipboard.ts';
import { errorText, randomToken } from '../utils/misc.ts';
import { ToastViewport, useToast } from '../components/Toast.tsx';
import {
  LinkMicStudioBody,
  readStoredLinkMicCredential,
  removeStoredLinkMicCredential,
  writeStoredLinkMicCredential,
  type RoomMeta,
  type RoomOption,
} from '../components/linkmic/LinkMicStudioPanels.tsx';
import {
  deriveLinkMicUiView,
  discoverLinkMicRooms,
} from '../components/linkmic/linkMicStudioHelpers.ts';

export interface LinkMicStudioPageProps {
  route: RouteMatch;
  navigate: (to: string, options?: { replace?: boolean }) => void;
  reducedMotion: boolean;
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
    routeRoomId !== '' ? [{ roomId: routeRoomId, title: '', live: true }] : [],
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
      if (controller) void controller.disconnect();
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
      if (id === '') return;
      try {
        const raw = await api.enterLiveRoom(id);
        if (isCancelled()) return;
        const room = normalizeEnterLiveRoomResponse(raw, id).room;
        if (room.roomId === '') return;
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
        if (isCancelled()) return;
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

  useEffect(() => {
    let cancelled = false;
    void discoverLinkMicRooms(routeRoomId).then(({ options, defaultRoomId }) => {
      if (cancelled) return;
      setRoomOptions(options);
      if (routeRoomId === '') {
        setSelectedRoomId((prev) => (prev !== '' ? prev : defaultRoomId));
      }
    });
    return () => {
      cancelled = true;
    };
  }, [routeRoomId]);

  useEffect(() => {
    if (routeRoomId === '') return;
    setSelectedRoomId((prev) => (prev === routeRoomId ? prev : routeRoomId));
  }, [routeRoomId]);

  useEffect(() => {
    if (selectedRoomId === '') return undefined;
    let cancelled = false;
    const previous = rtcControllerRef.current;
    rtcControllerRef.current = null;
    if (previous) void previous.disconnect();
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
  const uiView = deriveLinkMicUiView({
    rtcSnapshot,
    credential,
    liveState,
    selfMicUid,
  });

  const selectableRooms = useMemo(() => {
    if (
      selectedRoomId === '' ||
      roomOptions.some((option) => option.roomId === selectedRoomId)
    ) {
      return roomOptions;
    }
    return [{ roomId: selectedRoomId, title: '', live: true }, ...roomOptions];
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
    if (busy) return;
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
      if (mountedRef.current) setBusy(false);
      push({
        tone: 'error',
        title: '连麦申请失败',
        message: errorText(error, '无法获取 LiveKit RTC 凭证'),
      });
      return;
    }
    if (mountedRef.current) setCredential(result);
    writeStoredLinkMicCredential(roomId, result, selfMicUid);
    const fallbackAnchor =
      roomMeta?.anchorUid ||
      liveState.seats.find((seat) => seat.role === 'host')?.uid ||
      'anchor';
    const fallbackSlots = roomMeta?.maxMicSlots ?? 9;
    const activeUids = Array.from(
      new Set([
        ...liveState.seats.filter((seat) => seat.role !== 'host').map((seat) => seat.uid),
        selfMicUid,
      ]),
    );
    if (mountedRef.current) {
      setLiveState(
        hydrateRoomUiStateFromBackend(
          { anchorUid: fallbackAnchor, activeMicUids: activeUids, maxMicSlots: fallbackSlots },
          { selfUid: selfMicUid, selfName: selfDisplayName },
        ),
      );
    }
    await refreshRoomState(roomId, () => !mountedRef.current);
    if (!mountedRef.current) return;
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
      push({ tone: 'error', title: 'LiveKit 语音接入失败', message: errorText(error) });
    } finally {
      if (mountedRef.current) setBusy(false);
    }
  };

  const handleConnectExisting = async (): Promise<void> => {
    if (busy) return;
    const controller =
      rtcControllerRef.current ?? (credential ? createController(credential) : null);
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
      push({ tone: 'success', title: 'LiveKit 语音已接入', message: '已自动解锁远端音频播放' });
    } catch (error) {
      push({ tone: 'error', title: 'LiveKit 语音接入失败', message: errorText(error) });
    } finally {
      if (mountedRef.current) setBusy(false);
    }
  };

  const handleApply = (): void => {
    if (selfMicUid === '') return;
    setLiveState((prev) =>
      applyForMic(prev, {
        uid: selfMicUid,
        name: selfDisplayName,
        level: 24,
        note: '观众申请连麦（待房主审批授权）',
      }),
    );
    push({ tone: 'info', title: '已提交连麦申请', message: '等待房主审批授权后签发 RTC 凭证' });
  };

  const handleApproveApplicant = async (uid: string): Promise<void> => {
    if (busy) return;
    if (!liveState.applicants.some((item) => item.uid === uid)) {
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
    if (busy || effectiveRoomId === '') return;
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
        effectiveRoomId,
        targetUid ? { targetUid, guestId: selfMicUid } : { guestId: selfMicUid },
      );
    } catch (error) {
      leaveError = error;
    }
    removeStoredLinkMicCredential(effectiveRoomId, selfMicUid);
    if (mountedRef.current) {
      setCredential(null);
      setRtcSnapshot(createIdleLinkMicSnapshot());
    }
    await refreshRoomState(effectiveRoomId, () => !mountedRef.current);
    if (mountedRef.current) setBusy(false);
    push(
      leaveError
        ? { tone: 'warning', title: '下麦请求失败', message: errorText(leaveError) }
        : { tone: 'success', title: '已下麦并断开 LiveKit 语音' },
    );
  };

  const handleToggleMicrophone = async (): Promise<void> => {
    const controller = requireController();
    if (!controller) return;
    const stopping = rtcSnapshot.publishingSource === 'microphone';
    try {
      await controller.setMicrophoneEnabled(!stopping);
      push(
        stopping
          ? {
              tone: 'info',
              title: '麦克风已停止采集',
              message: '已释放麦克风硬件占用并保持 LiveKit 语音连接',
            }
          : {
              tone: 'success',
              title: '麦克风已上麦',
              message: '麦克风实时采集已接入 LiveKit',
            },
      );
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
    if (!controller) return;
    try {
      const muted = await controller.toggleMute();
      push({ tone: 'info', title: muted ? '已闭麦' : '已开麦' });
    } catch (error) {
      push({ tone: 'error', title: '闭麦/开麦失败', message: errorText(error) });
    }
  };

  const handleSelectDevice = async (deviceId: string): Promise<void> => {
    const controller = requireController();
    if (!controller) return;
    try {
      await controller.selectAudioInputDevice(deviceId);
    } catch (error) {
      push({ tone: 'error', title: '切换麦克风设备失败', message: errorText(error) });
    }
  };

  const handleToggleAudioProcessing = async (
    key: keyof LinkMicAudioProcessingOptions,
    enabled: boolean,
  ): Promise<void> => {
    const controller = requireController();
    if (!controller) return;
    try {
      await controller.setAudioProcessing({ [key]: enabled });
    } catch (error) {
      push({ tone: 'error', title: '更新麦克风处理参数失败', message: errorText(error) });
    }
  };

  const handleToggleMonitor = (): void => {
    requireController()?.setMonitorEnabled(!rtcSnapshot.monitorEnabled);
  };

  const handleFileChange = (event: ChangeEvent<HTMLInputElement>): void => {
    const file = event.target.files?.[0] ?? null;
    event.target.value = '';
    if (!file) return;
    const controller = requireController();
    if (!controller) return;
    void controller
      .publishAudioFile(file, file.name)
      .then(() =>
        push({
          tone: 'success',
          title: '本地音频已上麦',
          message: `正在推流：${file.name}，播完自动停止`,
        }),
      )
      .catch((error) =>
        push({ tone: 'error', title: '本地音频上麦失败', message: errorText(error) }),
      );
  };

  const handleStopAudio = async (): Promise<void> => {
    const controller = requireController();
    if (!controller) return;
    try {
      await controller.stopAudioFile();
      push({ tone: 'success', title: '本地音频已停止推流' });
    } catch (error) {
      push({ tone: 'error', title: '停止本地音频失败', message: errorText(error) });
    }
  };

  const handleUnlockAudio = async (): Promise<void> => {
    const controller = requireController();
    if (!controller) return;
    const ok = await controller.unlockAudioPlayback();
    push(
      ok
        ? { tone: 'success', title: '远端音频播放已解锁' }
        : {
            tone: 'warning',
            title: '远端音频播放仍被浏览器拦截',
            message: '请再次点击“测试/解锁远端声音”',
          },
    );
  };

  const handleRemoteVolumeChange = (event: ChangeEvent<HTMLInputElement>): void => {
    const next = Number(event.target.value);
    if (Number.isFinite(next)) rtcControllerRef.current?.setRemoteVolume(next / 100);
  };

  const handleCopyInviteLink = async (): Promise<void> => {
    if (effectiveRoomId === '') {
      push({ tone: 'warning', title: '请先选择直播间' });
      return;
    }
    const path = buildLinkMicPath(effectiveRoomId, randomToken('guest'));
    const link = `${typeof window !== 'undefined' ? window.location.origin : ''}${path}`;
    const copied = await copyToClipboard(link);
    push({
      tone: copied ? 'success' : 'error',
      title: copied ? '双人互麦邀请链接已复制' : '复制失败',
      message: copied ? link : '请手动复制当前房间地址',
    });
  };

  const handleSelectRoom = (event: ChangeEvent<HTMLSelectElement>): void => {
    const next = event.target.value.trim();
    if (next === '' || next === selectedRoomId) return;
    setSelectedRoomId(next);
    navigate(
      buildLinkMicPath(next, selfMicUid === 'guest' ? undefined : selfMicUid),
      { replace: true },
    );
  };

  const renderPrimaryAction = () => {
    if (uiView.hasCredential && !uiView.rtcStatusActive) {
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
    if (uiView.rtcStatusActive || (uiView.hasCredential && uiView.selfSeated)) {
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
      <LinkMicStudioBody
        effectiveRoomId={effectiveRoomId}
        selectedRoomId={selectedRoomId}
        selectableRooms={selectableRooms}
        rtcSnapshot={rtcSnapshot}
        rtcStatusLabel={uiView.rtcStatusLabel}
        identityLabel={identityLabel}
        liveState={liveState}
        maxMicSlots={maxMicSlots}
        primaryAction={renderPrimaryAction()}
        requireApproval={requireApproval}
        setRequireApproval={setRequireApproval}
        selfMicUid={selfMicUid}
        selfDisplayName={selfDisplayName}
        localPublishLabel={uiView.localPublishLabel}
        pendingApplicantsCount={uiView.pendingApplicants.length}
        busy={busy}
        hasCredential={uiView.hasCredential}
        isMicPublishing={uiView.isMicPublishing}
        isFilePublishing={uiView.isFilePublishing}
        remoteVolumePercent={uiView.remoteVolumePercent}
        onSelectRoom={handleSelectRoom}
        onCopyInviteLink={() => void handleCopyInviteLink()}
        onNavigate={(to) => navigate(to)}
        onLeaveLinkMic={(uid) => void handleLeaveLinkMic(uid)}
        onApproveApplicant={(uid) => void handleApproveApplicant(uid)}
        onRejectApplicant={handleRejectApplicant}
        onUnlockAudio={() => void handleUnlockAudio()}
        onSelectDevice={(deviceId) => void handleSelectDevice(deviceId)}
        onToggleAudioProcessing={(key, enabled) =>
          void handleToggleAudioProcessing(key, enabled)
        }
        onToggleMicrophone={() => void handleToggleMicrophone()}
        onToggleMute={() => void handleToggleMute()}
        onToggleMonitor={handleToggleMonitor}
        onFileChange={handleFileChange}
        onStopAudio={() => void handleStopAudio()}
        onRemoteVolumeChange={handleRemoteVolumeChange}
      />

      <ToastViewport toasts={toasts} onDismiss={dismiss} />
    </div>
  );
}
