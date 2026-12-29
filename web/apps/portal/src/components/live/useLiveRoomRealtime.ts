import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { Dispatch, FormEvent, MutableRefObject, SetStateAction } from 'react';
import type { LiveRoomSession, PkSession } from '../../lib/types.ts';
import { GIFT_CATALOG } from '../../lib/catalog.ts';
import type { GiftItem } from '../../lib/catalog.ts';
import {
  DANMAKU_COLORS,
  addContribution,
  appendChatMessage,
  createGiftMessage,
} from '../../lib/liveState.ts';
import type { ChatMessage, ContributionEntry } from '../../lib/liveState.ts';
import { api } from '../../lib/api.ts';
import { normalizeDanmakuResult, normalizeGiftResult } from '../../lib/adapters.ts';
import {
  applyPkSystemEvent,
  applyStreamRouteToSession,
  toLivePkOverlay,
} from '../../lib/liveRtcBridge.ts';
import { useLiveRoomLinkMic } from './useLiveRoomLinkMic.ts';
import {
  DedupTracker,
  connectRoomCentrifugo,
  parseCentrifugoPublication,
  parseLinkMicSystemEvent,
  parsePkSystemEvent,
  parseStreamRouteChangedEvent,
} from '../../lib/centrifugoClient.ts';
import type { CentrifugoConnectionStatus } from '../../lib/centrifugoClient.ts';
import { formatCurrency, parseInt64 } from '../../lib/format.ts';
import { errorText, randomToken } from '../../utils/misc.ts';
import { GiftEffectQueue } from '@media/danmaku-engine';
import type { GiftEffectEntry } from '@media/danmaku-engine';
import type { DanmakuItem } from '../DanmakuLayer.tsx';
import { contributionsFromRaw, uidHue } from './liveRoomHelpers.ts';
import type { ToastPayload } from './useLiveRoomAbr.ts';

export interface UseLiveRoomRealtimeParams {
  session: LiveRoomSession | null;
  setSession: Dispatch<SetStateAction<LiveRoomSession | null>>;
  effectiveRoomId: string;
  selfMicUid: string;
  selfDisplayName: string;
  reducedMotion: boolean;
  effectsEnabled: boolean;
  danmakuEnabled: boolean;
  liveProtocol: 'flv' | 'hls';
  currentCdnUrl: string;
  setPlaying: Dispatch<SetStateAction<boolean>>;
  mountedRef: MutableRefObject<boolean>;
  push: (toast: ToastPayload) => void;
}

export function useLiveRoomRealtime(params: UseLiveRoomRealtimeParams) {
  const {
    session,
    setSession,
    effectiveRoomId,
    selfMicUid,
    selfDisplayName,
    reducedMotion,
    effectsEnabled,
    danmakuEnabled,
    liveProtocol,
    currentCdnUrl,
    setPlaying,
    mountedRef,
    push,
  } = params;

  const [danmakuItems, setDanmakuItems] = useState<DanmakuItem[]>([]);
  const danmakuSeq = useRef(10);
  const danmakuDedupRef = useRef(new DedupTracker());
  const giftDedupRef = useRef(new DedupTracker());
  const [wsStatus, setWsStatus] = useState<CentrifugoConnectionStatus>('disconnected');

  const [giftBanners, setGiftBanners] = useState<readonly GiftEffectEntry[]>([]);
  const [giftFullscreen, setGiftFullscreen] = useState<GiftEffectEntry | null>(null);
  const giftQueueRef = useRef<GiftEffectQueue | null>(null);
  const giftSigRef = useRef('');
  const syncGiftQueueRef = useRef<(() => void) | null>(null);

  const [messages, setMessages] = useState<ChatMessage[]>([]);
  const [contributions, setContributions] = useState<ContributionEntry[]>([]);
  const [chatInput, setChatInput] = useState('');
  const [colorIndex, setColorIndex] = useState(0);
  const [sendingDanmaku, setSendingDanmaku] = useState(false);
  const [likes, setLikes] = useState(0);
  const [selectedGiftId, setSelectedGiftId] = useState('heart');
  const [balanceCents, setBalanceCents] = useState(0);
  const [sendingGift, setSendingGift] = useState(false);
  const [recharging, setRecharging] = useState(false);

  const [activePk, setActivePk] = useState<PkSession | null>(null);
  const [pkClockSec, setPkClockSec] = useState(() => Math.floor(Date.now() / 1000));
  const linkMic = useLiveRoomLinkMic({
    effectiveRoomId,
    selfMicUid,
    liveProtocol,
    currentCdnUrl,
    setPlaying,
    push,
  });
  const {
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
  } = linkMic;

  const resetRealtimeState = useCallback((): void => {
    setDanmakuItems([]);
    setMessages([]);
    setContributions([]);
    setLikes(0);
    setBalanceCents(0);
    setRecharging(false);
    setWsStatus('disconnected');
    danmakuDedupRef.current.clear();
    giftDedupRef.current.clear();
  }, []);

  const loadRoomFinancials = useCallback(
    async (roomId: string, isCancelled: () => boolean = () => false): Promise<void> => {
      const id = roomId.trim();
      if (id === '') {
        return;
      }
      const [walletResult, contributionResult] = await Promise.allSettled([
        api.getWalletBalance({ guestId: selfMicUid }),
        api.getRoomContributions(id),
      ]);
      if (isCancelled()) {
        return;
      }
      if (walletResult.status === 'fulfilled') {
        setBalanceCents(Math.max(0, parseInt64(walletResult.value.balanceCents, 0)));
      } else {
        setBalanceCents(0);
        push({
          tone: 'error',
          title: '钱包余额加载失败',
          message: errorText(walletResult.reason, '无法获取实时余额'),
        });
      }
      if (contributionResult.status === 'fulfilled') {
        setContributions(
          contributionsFromRaw(contributionResult.value, selfMicUid, selfDisplayName),
        );
      } else {
        setContributions([]);
        push({
          tone: 'warning',
          title: '贡献榜加载失败',
          message: errorText(contributionResult.reason, '无法获取实时贡献榜'),
        });
      }
    },
    [push, selfDisplayName, selfMicUid],
  );

  // Gift effect queue lifecycle.
  useEffect(() => {
    const queue = new GiftEffectQueue({ reducedMotion: false, effectsEnabled: true });
    giftQueueRef.current = queue;
    const sync = (): void => {
      const banners = queue.getActiveBanners();
      const fullscreen = queue.getActiveFullscreen()[0] ?? null;
      const sig = `${banners.map((item) => `${item.id}:${item.comboCount}:${item.animated}`).join(',')}|${fullscreen ? `${fullscreen.id}:${fullscreen.comboCount}:${fullscreen.animated}` : ''}|${queue.getStats().pendingFullscreenCount}`;
      if (sig === giftSigRef.current) {
        return;
      }
      giftSigRef.current = sig;
      setGiftBanners([...banners]);
      setGiftFullscreen(fullscreen ? { ...fullscreen } : null);
    };
    syncGiftQueueRef.current = sync;
    const timer = window.setInterval(() => {
      queue.step(Date.now());
      sync();
    }, 250);
    return () => {
      window.clearInterval(timer);
      queue.destroy();
      giftQueueRef.current = null;
      syncGiftQueueRef.current = null;
    };
  }, []);

  useEffect(() => {
    giftQueueRef.current?.setReducedMotion(reducedMotion);
  }, [reducedMotion]);

  useEffect(() => {
    giftQueueRef.current?.setEffectsEnabled(effectsEnabled);
  }, [effectsEnabled]);

  const appendDanmaku = useCallback(
    (text: string, color?: string, mode?: 'scroll' | 'top') => {
      danmakuSeq.current += 1;
      const item: DanmakuItem = {
        id: `dm-${danmakuSeq.current}`,
        text,
        color,
        mode: mode ?? 'scroll',
      };
      setDanmakuItems((prev) => [...prev, item]);
    },
    [],
  );

  useEffect(() => {
    setActivePk(session?.activePk ?? null);
  }, [session?.activePk, effectiveRoomId]);

  useEffect(() => {
    if (!activePk || activePk.status !== 'active') {
      return undefined;
    }
    const timer = window.setInterval(() => {
      setPkClockSec(Math.floor(Date.now() / 1000));
    }, 1000);
    return () => window.clearInterval(timer);
  }, [activePk]);

  const livePkOverlay = useMemo(
    () => toLivePkOverlay(activePk, pkClockSec),
    [activePk, pkClockSec],
  );

  const wsToken = session?.ws?.token?.trim() ?? '';
  const wsUrl = session?.ws?.wsUrl?.trim() ?? '';
  const wsChannels = session?.ws?.channels;

  // Centrifugo v5 WebSocket subscription for room_chat / room_gift / room_sys.
  useEffect(() => {
    if (effectiveRoomId === '' || wsToken === '') {
      setWsStatus('disconnected');
      return undefined;
    }
    const connection = connectRoomCentrifugo({
      roomId: effectiveRoomId,
      wsUrl: wsUrl || '/connection/websocket',
      token: wsToken,
      channels: wsChannels,
      onStatus: (status) => setWsStatus(status),
      onPublication: (channel, data) => {
        const parsed = parseCentrifugoPublication(channel, data);
        if (!parsed) {
          return;
        }
        if (parsed.kind === 'danmaku') {
          if (!danmakuDedupRef.current.claim(parsed.id)) return;
          const now = parsed.timestampMs > 0 ? parsed.timestampMs : Date.now();
          const message: ChatMessage = {
            id:
              parsed.id ||
              `ws-dm-${now}-${parsed.userUid}-${parsed.content.slice(0, 12)}`,
            user: parsed.userUid || '观众',
            level: 1,
            text: parsed.content,
            kind: 'chat',
            color: parsed.color || '#F8FAFC',
            timestamp: now,
          };
          setMessages((prev) => appendChatMessage(prev, message));
          appendDanmaku(parsed.content, message.color, parsed.mode === 2 ? 'top' : 'scroll');
          return;
        }
        if (parsed.kind === 'gift') {
          if (!giftDedupRef.current.claim(parsed.ledgerId)) return;
          const catalogGift = GIFT_CATALOG.find((item) => item.id === parsed.giftId);
          const giftName = catalogGift?.name ?? (parsed.giftId || '礼物');
          const color = catalogGift?.color ?? '#E11D48';
          const senderUid = parsed.senderUid || 'anonymous';
          const senderName =
            parsed.senderName ||
            (senderUid === selfMicUid ? selfDisplayName : senderUid) ||
            '观众';
          const now = parsed.timestampMs > 0 ? parsed.timestampMs : Date.now();
          const giftMessage = createGiftMessage({
            id: `gift-msg-${parsed.ledgerId || `ws-${now}`}`,
            user: senderName,
            level: 1,
            giftName,
            giftCount: parsed.quantity,
            now,
          });
          giftMessage.color = color;
          setMessages((prev) => appendChatMessage(prev, giftMessage));
          setContributions((prev) =>
            addContribution(prev, {
              uid: senderUid,
              name: senderName,
              amountCents: parsed.totalCents,
              hue: uidHue(senderUid),
            }),
          );
          const queue = giftQueueRef.current;
          if (queue) {
            queue.enqueue(
              {
                senderUid,
                senderName,
                giftId: parsed.giftId || 'gift',
                giftName,
                count: parsed.quantity,
                value: parsed.totalCents / 100,
                isHighValue: catalogGift?.highValue === true || parsed.totalCents >= 100000,
                accentColor: color,
              },
              Date.now(),
            );
            syncGiftQueueRef.current?.();
          }
          return;
        }
        if (parsed.kind === 'like') {
          setLikes((prev) => prev + parsed.count);
          return;
        }
        if (parsed.kind === 'system') {
          const routeEvent = parseStreamRouteChangedEvent(parsed);
          if (routeEvent) {
            setSession((prev) => (prev ? applyStreamRouteToSession(prev, routeEvent) : prev));
          }
          const pkEvent = parsePkSystemEvent(parsed);
          if (pkEvent) {
            setActivePk((prev) => applyPkSystemEvent(prev, pkEvent));
          }
          const linkMicEvent = parseLinkMicSystemEvent(parsed);
          if (linkMicEvent) {
            if (linkMicEvent.action === 'started') {
              setSession((prev) =>
                prev
                  ? {
                      ...prev,
                      room: {
                        ...prev.room,
                        status: 'linkMic',
                        linkmicEnabled: true,
                        linkmicLayout: linkMicEvent.layout || prev.room.linkmicLayout,
                        mixSrsStream: linkMicEvent.mixSrsStream || prev.room.mixSrsStream,
                      },
                    }
                  : prev,
              );
            } else if (linkMicEvent.action === 'stopped') {
              setLinkMicApplyState('idle');
              setSession((prev) =>
                prev
                  ? {
                      ...prev,
                      room: {
                        ...prev.room,
                        status: prev.room.status === 'linkMic' ? 'live' : prev.room.status,
                        linkmicEnabled: false,
                        mixSrsStream: '',
                      },
                    }
                  : prev,
              );
              if (rtcBridgeRef.current?.mode === 'rtc') {
                void leaveInRoomLinkMic();
              }
            } else if (
              linkMicEvent.action === 'application_decided' &&
              linkMicEvent.applicantUid === selfMicUid
            ) {
              if (linkMicEvent.approved) {
                setLinkMicApplyState('approved');
                void enterInRoomLinkMic(false);
              } else {
                setLinkMicApplyState('rejected');
                push({ tone: 'warning', title: '主播拒绝了你的连麦申请' });
              }
            }
          }
          if (parsed.text.trim() !== '') {
            const now = parsed.timestampMs > 0 ? parsed.timestampMs : Date.now();
            const systemMessage: ChatMessage = {
              id: `ws-sys-${now}-${parsed.eventType || 'notice'}-${parsed.text.slice(0, 12)}`,
              user: '系统',
              level: 1,
              text: parsed.text,
              kind: 'system',
              timestamp: now,
            };
            setMessages((prev) => appendChatMessage(prev, systemMessage));
          }
        }
      },
    });
    if (!connection) {
      setWsStatus('disconnected');
      return undefined;
    }
    return () => {
      connection.disconnect();
    };
  }, [
    appendDanmaku,
    effectiveRoomId,
    enterInRoomLinkMic,
    leaveInRoomLinkMic,
    push,
    selfDisplayName,
    selfMicUid,
    setSession,
    wsChannels,
    wsToken,
    wsUrl,
  ]);

  const handleSendDanmaku = async (event?: FormEvent<HTMLFormElement>): Promise<void> => {
    event?.preventDefault();
    const text = chatInput.trim();
    if (text === '' || sendingDanmaku) return;
    if (text.length > 60) {
      push({ tone: 'warning', title: '弹幕过长', message: '最多输入 60 个字符' });
      return;
    }
    const color = DANMAKU_COLORS[colorIndex % DANMAKU_COLORS.length] ?? '#F8FAFC';
    setSendingDanmaku(true);
    let messageId = '';
    try {
      const raw = await api.sendDanmaku(
        effectiveRoomId,
        { content: text, color, mode: 1 },
        { guestId: selfMicUid },
      );
      const result = normalizeDanmakuResult(raw);
      if (result.throttled) {
        push({ tone: 'warning', title: '发送过于频繁', message: '请稍候再发送弹幕' });
        return;
      }
      if (result.moderated) {
        push({ tone: 'error', title: '弹幕未通过审核', message: '请更换内容后重试' });
        return;
      }
      if (!result.accepted) {
        push({ tone: 'error', title: '弹幕发送失败', message: '后端未接受该弹幕，请稍后重试' });
        return;
      }
      messageId = result.messageId;
    } catch (error) {
      push({ tone: 'error', title: '弹幕发送失败', message: errorText(error, '请稍后重试') });
      return;
    } finally {
      setSendingDanmaku(false);
    }
    if (messageId !== '') danmakuDedupRef.current.mark(messageId);
    const message: ChatMessage = {
      id: messageId || `self-chat-${Date.now()}`,
      user: selfDisplayName,
      level: 24,
      text,
      kind: 'chat',
      color,
      timestamp: Date.now(),
      isSelf: true,
    };
    setMessages((prev) => appendChatMessage(prev, message));
    if (danmakuEnabled) appendDanmaku(text, color);
    setChatInput('');
  };

  const handleSendGift = async (giftArg?: GiftItem): Promise<void> => {
    const gift =
      giftArg ?? GIFT_CATALOG.find((item) => item.id === selectedGiftId) ?? GIFT_CATALOG[0];
    if (!gift || sendingGift) return;
    const receiverUid = (session?.room.anchorUid ?? '').trim();
    if (receiverUid === '') {
      push({ tone: 'error', title: '送礼失败', message: '当前直播间缺少真实主播信息' });
      return;
    }
    setSendingGift(true);
    let result: ReturnType<typeof normalizeGiftResult>;
    try {
      const raw = await api.sendGift(
        effectiveRoomId,
        {
          receiverUid,
          giftId: gift.id,
          quantity: 1,
          idempotencyKey: randomToken('gift'),
        },
        { guestId: selfMicUid },
      );
      result = normalizeGiftResult(raw);
    } catch (error) {
      push({ tone: 'error', title: '送礼失败', message: errorText(error, '请稍后重试') });
      return;
    } finally {
      setSendingGift(false);
    }
    const ledgerId = result.ledgerId;
    const alreadyBroadcast = ledgerId !== '' && giftDedupRef.current.has(ledgerId);
    if (ledgerId !== '') giftDedupRef.current.mark(ledgerId);
    setBalanceCents(Math.max(0, result.remainingBalanceCents));
    if (result.deduplicated) {
      push({ tone: 'info', title: '礼物请求已去重', message: '检测到重复的幂等键' });
    }
    const giftMessageId = ledgerId ? `gift-msg-${ledgerId}` : `gift-msg-${Date.now()}`;
    if (!alreadyBroadcast) {
      const giftMessage = createGiftMessage({
        id: giftMessageId,
        user: selfDisplayName,
        level: 24,
        giftName: gift.name,
        giftCount: 1,
        now: Date.now(),
      });
      giftMessage.color = gift.color;
      giftMessage.isSelf = true;
      setMessages((prev) =>
        prev.some((message) => message.id === giftMessage.id)
          ? prev
          : appendChatMessage(prev, giftMessage),
      );
      setContributions((prev) =>
        addContribution(prev, {
          uid: selfMicUid,
          name: selfDisplayName,
          amountCents: gift.priceCents,
          hue: uidHue(selfMicUid),
        }),
      );
      const queue = giftQueueRef.current;
      if (queue) {
        queue.enqueue(
          {
            senderUid: selfMicUid,
            senderName: selfDisplayName,
            giftId: gift.id,
            giftName: gift.name,
            count: 1,
            value: gift.priceCents / 100,
            isHighValue: gift.highValue === true,
            accentColor: gift.color,
          },
          Date.now(),
        );
        syncGiftQueueRef.current?.();
      }
    } else {
      setMessages((prev) =>
        prev.map((message) =>
          message.id === giftMessageId
            ? { ...message, user: selfDisplayName, isSelf: true }
            : message,
        ),
      );
      setContributions((prev) =>
        prev.map((entry) =>
          entry.uid === selfMicUid ? { ...entry, name: selfDisplayName } : entry,
        ),
      );
    }
  };

  const handleRecharge = async (): Promise<void> => {
    if (recharging) return;
    setRecharging(true);
    try {
      const raw = await api.rechargeWallet(10000, randomToken('recharge'), {
        guestId: selfMicUid,
      });
      if (!mountedRef.current) return;
      const nextBalance = Math.max(0, parseInt64(raw.balanceCents, 0));
      setBalanceCents(nextBalance);
      push({
        tone: 'success',
        title: '充值成功',
        message: raw.deduplicated
          ? `请求已幂等去重，当前余额 ${formatCurrency(nextBalance)}`
          : `已到账 ¥100.00，当前余额 ${formatCurrency(nextBalance)}`,
      });
    } catch (error) {
      if (!mountedRef.current) return;
      push({ tone: 'error', title: '充值失败', message: errorText(error, '请稍后重试') });
    } finally {
      if (mountedRef.current) setRecharging(false);
    }
  };

  const handleLike = async (): Promise<void> => {
    if (effectiveRoomId === '') return;
    try {
      await api.sendLike(effectiveRoomId, 1, { guestId: selfMicUid });
    } catch (error) {
      push({ tone: 'error', title: '点赞失败', message: errorText(error, '请稍后重试') });
    }
  };

  return {
    wsStatus,
    wsToken,
    danmakuItems,
    giftBanners,
    giftFullscreen,
    messages,
    contributions,
    chatInput,
    setChatInput,
    colorIndex,
    setColorIndex,
    sendingDanmaku,
    likes,
    selectedGiftId,
    setSelectedGiftId,
    balanceCents,
    sendingGift,
    recharging,
    livePkOverlay,
    linkMicApplyState,
    linkMicBusy,
    rtcMode,
    rtcSnapshot,
    rtcControllerRef,
    localVideoRef,
    remoteVideoRefs,
    inRoomRtcActive,
    resetRealtimeState,
    loadRoomFinancials,
    enterInRoomLinkMic,
    leaveInRoomLinkMic,
    handleApplyLinkMic,
    handleSendDanmaku,
    handleSendGift,
    handleRecharge,
    handleLike,
  };
}
