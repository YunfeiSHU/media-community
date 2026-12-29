import { useCallback, useEffect, useRef, useState } from 'react';
import type { Dispatch, SetStateAction } from 'react';
import { api } from '../../lib/api.ts';
import {
  LinkMicRtcController,
  createIdleLinkMicSnapshot,
  resolveLinkMicWsUrl,
} from '../../lib/linkMicRtc.ts';
import type { LinkMicRtcSnapshot } from '../../lib/linkMicRtc.ts';
import { createLiveRoomRtcBridge } from '../../lib/liveRtcBridge.ts';
import type { LiveRtcBridge } from '../../lib/liveRtcBridge.ts';
import type { RtcSessionMode } from '@media/player-sdk';
import { errorText } from '../../utils/misc.ts';
import type { ToastPayload } from './useLiveRoomAbr.ts';

export interface UseLiveRoomLinkMicParams {
  effectiveRoomId: string;
  selfMicUid: string;
  liveProtocol: 'flv' | 'hls';
  currentCdnUrl: string;
  setPlaying: Dispatch<SetStateAction<boolean>>;
  push: (toast: ToastPayload) => void;
}

export function useLiveRoomLinkMic(params: UseLiveRoomLinkMicParams) {
  const {
    effectiveRoomId,
    selfMicUid,
    liveProtocol,
    currentCdnUrl,
    setPlaying,
    push,
  } = params;

  const [linkMicApplyState, setLinkMicApplyState] = useState<
    'idle' | 'pending' | 'approved' | 'rejected'
  >('idle');
  const [linkMicBusy, setLinkMicBusy] = useState(false);
  const [rtcMode, setRtcMode] = useState<RtcSessionMode>('cdn');
  const [rtcSnapshot, setRtcSnapshot] = useState<LinkMicRtcSnapshot>(() =>
    createIdleLinkMicSnapshot(''),
  );
  const rtcControllerRef = useRef<LinkMicRtcController | null>(null);
  const rtcBridgeRef = useRef<LiveRtcBridge | null>(null);
  const localVideoRef = useRef<HTMLVideoElement | null>(null);
  const remoteVideoRefs = useRef<Map<string, HTMLVideoElement | null>>(new Map());
  const inRoomRtcActive = rtcMode === 'switching-to-rtc' || rtcMode === 'rtc';

  // Attach local & remote RTC video tracks whenever camera/remote video changes.
  useEffect(() => {
    const controller = rtcControllerRef.current;
    if (!controller) return;
    if (rtcSnapshot.cameraEnabled && localVideoRef.current) {
      controller.attachLocalVideo(localVideoRef.current);
    }
    for (const identity of rtcSnapshot.remoteVideoIdentities) {
      const el = remoteVideoRefs.current.get(identity) ?? null;
      if (el) controller.attachRemoteVideo(identity, el);
    }
  }, [rtcSnapshot.cameraEnabled, rtcSnapshot.remoteVideoIdentities]);

  const enterInRoomLinkMic = useCallback(
    async (withCamera = false): Promise<void> => {
      if (!effectiveRoomId || linkMicBusy || inRoomRtcActive) return;
      setLinkMicBusy(true);
      let rollbackNotified = false;
      try {
        const joined = await api.joinLinkMic(effectiveRoomId, { guestId: selfMicUid });
        const lkRoom = (joined.livekitRoomName ?? '').trim();
        const lkToken = (joined.rtcToken ?? '').trim();
        if (lkRoom === '' || lkToken === '') {
          throw new Error('后端未返回有效的 LiveKit 连麦凭据');
        }
        const controller = new LinkMicRtcController({
          roomName: lkRoom,
          token: lkToken,
          onStateChange: (snap) => setRtcSnapshot(snap),
        });
        rtcControllerRef.current = controller;
        const bridge = createLiveRoomRtcBridge({
          cdnAdapter: {
            currentSource: currentCdnUrl
              ? {
                  url: currentCdnUrl,
                  format: liveProtocol === 'hls' ? 'hls' : 'flv',
                  mode: 'live',
                }
              : null,
            pause: () => setPlaying(false),
            load: () => setPlaying(true),
            play: () => setPlaying(true),
          },
          rtcDriver: controller.asLiveKitDriver(),
          onModeChange: (mode) => setRtcMode(mode),
          onRollback: (rollbackErr) => {
            rollbackNotified = true;
            setRtcMode('cdn');
            setPlaying(true);
            push({
              tone: 'warning',
              title: '连麦切换超时，已自动回滚至 CDN 播放',
              message: rollbackErr.message,
            });
          },
        });
        rtcBridgeRef.current = bridge;
        await bridge.switchToLinkMic({
          wsUrl: resolveLinkMicWsUrl(),
          token: lkToken,
          roomName: lkRoom,
          withCamera,
        });
        push({
          tone: 'success',
          title: '已切换至超低延迟连麦模式',
          message: 'CDN 播放已静默释放（防回声），可随时切换麦克风与摄像头',
        });
      } catch (error) {
        await rtcControllerRef.current?.disconnect().catch(() => undefined);
        rtcControllerRef.current = null;
        rtcBridgeRef.current = null;
        setRtcMode('cdn');
        setPlaying(true);
        if (!rollbackNotified) {
          push({
            tone: 'warning',
            title: '连麦接入未完成，已保持 CDN 观看',
            message: errorText(error, '请等待主播开启并批准连麦申请'),
          });
        }
      } finally {
        setLinkMicBusy(false);
      }
    },
    [
      currentCdnUrl,
      effectiveRoomId,
      inRoomRtcActive,
      linkMicBusy,
      liveProtocol,
      push,
      selfMicUid,
      setPlaying,
    ],
  );

  const leaveInRoomLinkMic = useCallback(async (): Promise<void> => {
    setLinkMicBusy(true);
    try {
      if (effectiveRoomId) {
        await api.leaveLinkMic(effectiveRoomId, { guestId: selfMicUid }).catch(() => undefined);
      }
      if (rtcBridgeRef.current) {
        await rtcBridgeRef.current.switchBackToCdn().catch(() => undefined);
        await rtcBridgeRef.current.destroy().catch(() => undefined);
        rtcBridgeRef.current = null;
      }
      if (rtcControllerRef.current) {
        await rtcControllerRef.current.disconnect().catch(() => undefined);
        rtcControllerRef.current = null;
      }
      setRtcSnapshot(createIdleLinkMicSnapshot(''));
      setRtcMode('cdn');
      setLinkMicApplyState('idle');
      setPlaying(true);
      push({ tone: 'info', title: '已下麦并恢复 CDN 直播观看' });
    } finally {
      setLinkMicBusy(false);
    }
  }, [effectiveRoomId, push, selfMicUid, setPlaying]);

  useEffect(() => {
    return () => {
      void rtcBridgeRef.current?.destroy().catch(() => undefined);
      void rtcControllerRef.current?.disconnect().catch(() => undefined);
    };
  }, []);

  const handleApplyLinkMic = useCallback(async (): Promise<void> => {
    if (!effectiveRoomId || linkMicBusy) return;
    setLinkMicBusy(true);
    try {
      const raw = await api.applyLinkMic(effectiveRoomId, { guestId: selfMicUid });
      const status = String(raw.application?.status ?? '').toUpperCase();
      if (status.includes('APPROVED')) {
        setLinkMicApplyState('approved');
        setLinkMicBusy(false);
        await enterInRoomLinkMic(false);
        return;
      }
      setLinkMicApplyState('pending');
      push({
        tone: 'info',
        title: '连麦申请已提交',
        message: '等待主播审批，通过后将自动切入低延迟连麦',
      });
    } catch (error) {
      push({
        tone: 'error',
        title: '申请连麦失败',
        message: errorText(error, '主播尚未开启连麦'),
      });
    } finally {
      setLinkMicBusy(false);
    }
  }, [effectiveRoomId, enterInRoomLinkMic, linkMicBusy, push, selfMicUid]);

  return {
    linkMicApplyState,
    setLinkMicApplyState,
    linkMicBusy,
    rtcMode,
    rtcSnapshot,
    rtcControllerRef,
    rtcBridgeRef,
    localVideoRef,
    remoteVideoRefs,
    inRoomRtcActive,
    enterInRoomLinkMic,
    leaveInRoomLinkMic,
    handleApplyLinkMic,
  };
}
