import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import {
  BadgeCheck,
  Check,
  CheckCircle,
  Copy,
  Gift,
  Heart,
  Info,
  MessageSquare,
  Mic,
  Plus,
  Send,
  Share2,
  Smile,
  Users,
  X,
} from 'lucide-react';
import type { RouteMatch } from '../lib/routes.ts';
import type { LiveRoomSession } from '../lib/types.ts';
import type { JoinLinkMicResult } from '../lib/types.ts';
import {
  DEFAULT_DEMO_ROOM_ID,
  GIFT_CATALOG,
  findDemoLiveRoom,
  findHeroSlideByRoomId,
} from '../lib/catalog.ts';
import type { GiftItem, CoverSpec } from '../lib/catalog.ts';
import {
  DANMAKU_COLORS,
  DEMO_DANMAKU_PHRASES,
  appendChatMessage,
  addContribution,
  applyForMic,
  createGiftMessage,
  createInitialRoomState,
  createSeedChat,
  createSeedContributions,
  formatLevelBadge,
  formatMicSlotSummary,
} from '../lib/liveState.ts';
import type { ChatMessage, ContributionEntry, LiveRoomUiState } from '../lib/liveState.ts';
import { api } from '../lib/api.ts';
import {
  buildFallbackLiveSession,
  normalizeDanmakuResult,
  normalizeGiftResult,
  normalizeJoinLinkMic,
} from '../lib/adapters.ts';
import { getSafeStorage, resolveLiveRoomSession } from '../lib/sessions.ts';
import { formatCount, formatCurrency, formatGiftPrice, formatTimestamp, maskUidLabel } from '../lib/format.ts';
import { copyToClipboard } from '../utils/clipboard.ts';
import { errorText, providerLabel, randomToken, sleep } from '../utils/misc.ts';
import { fetchLocalMediaManifest, pickLocalMediaFileForRoom } from '../lib/localMedia.ts';
import type { LocalMediaManifest } from '../lib/localMedia.ts';
import { GiftEffectQueue } from '@media/danmaku-engine';
import type { GiftEffectEntry } from '@media/danmaku-engine';
import { PlayerStage } from '../components/PlayerStage.tsx';
import type { LineOption, QualityOption } from '../components/PlayerStage.tsx';
import type { DanmakuItem } from '../components/DanmakuLayer.tsx';
import { Avatar } from '../components/Avatar.tsx';
import { Modal } from '../components/Modal.tsx';
import { ToastViewport, useToast } from '../components/Toast.tsx';
import { LiveBadge, Spinner } from '../components/ui.tsx';
import { giftIconForKey } from '../components/giftIcons.ts';

export interface LiveRoomPageProps {
  route: RouteMatch;
  navigate: (to: string, options?: { replace?: boolean }) => void;
  reducedMotion: boolean;
}

const LIVE_QUALITIES: readonly QualityOption[] = [
  { id: 'origin', label: '原画 4K', detail: '3840×2160 · H.265 · 12 Mbps' },
  { id: '1080p60', label: '1080P60 H.265', detail: '1920×1080 · 60fps · 6 Mbps' },
  { id: '720p', label: '720P H.264', detail: '1280×720 · 30fps · 2.5 Mbps' },
  { id: '480p', label: '流畅 480P', detail: '854×480 · 30fps · 1 Mbps' },
];

const DEMO_CHAT_USERS = ['听风吟', '孤星夜雨', '甜甜猫', '晚风过客', '莫小北', '傲世群雄', '浩翰星海', '日落大道'];
const FALLBACK_COVER: CoverSpec = {
  scene: 'stage',
  hue: 345,
  accent: '#E11D48',
  secondary: '#06B6D4',
  seed: 'live-room-stage',
};

function seedDanmaku(): DanmakuItem[] {
  return [
    { id: 'dm-seed-1', text: '神仙对决太强了', color: '#F8FAFC' },
    { id: 'dm-seed-2', text: '左边加油冲！', color: '#FDE047' },
    { id: 'dm-seed-3', text: '全员起飞', color: '#22D3EE' },
  ];
}

interface PkState {
  homeScore: number;
  awayScore: number;
  countdownSeconds: number;
}

export function LiveRoomPage({ route, navigate, reducedMotion }: LiveRoomPageProps) {
  const requestedRoomId = (route.params.roomId ?? '').trim() || DEFAULT_DEMO_ROOM_ID;
  const { toasts, push, dismiss } = useToast();

  const [session, setSession] = useState<LiveRoomSession | null>(null);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);

  const [playing, setPlaying] = useState(true);
  const [muted, setMuted] = useState(false);
  const [volume, setVolume] = useState(0.8);
  const [currentTime, setCurrentTime] = useState(0);
  const [liveMediaDuration, setLiveMediaDuration] = useState<number | null>(null);
  const [localManifest, setLocalManifest] = useState<LocalMediaManifest | null>(null);
  const [qualityId, setQualityId] = useState('1080p60');
  const [qualityLoading, setQualityLoading] = useState(false);
  const [activeLineId, setActiveLineId] = useState('');
  const [lineLoading, setLineLoading] = useState(false);
  const [danmakuEnabled, setDanmakuEnabled] = useState(true);
  const [effectsEnabled, setEffectsEnabled] = useState(true);
  const [danmakuItems, setDanmakuItems] = useState<DanmakuItem[]>(() => seedDanmaku());
  const danmakuSeq = useRef(10);

  const [pk, setPk] = useState<PkState>({ homeScore: 142800, awayScore: 103400, countdownSeconds: 165 });
  const [giftBanners, setGiftBanners] = useState<readonly GiftEffectEntry[]>([]);
  const [giftFullscreen, setGiftFullscreen] = useState<GiftEffectEntry | null>(null);
  const giftQueueRef = useRef<GiftEffectQueue | null>(null);
  const giftSigRef = useRef('');

  const [messages, setMessages] = useState<ChatMessage[]>(() => createSeedChat());
  const [contributions, setContributions] = useState<ContributionEntry[]>(() => createSeedContributions());
  const [chatInput, setChatInput] = useState('');
  const [colorIndex, setColorIndex] = useState(0);
  const [sendingDanmaku, setSendingDanmaku] = useState(false);
  const [activeTab, setActiveTab] = useState<'chat' | 'rank' | 'queue'>('chat');
  const [liveState, setLiveState] = useState<LiveRoomUiState>(() => createInitialRoomState('林晨', '沐沐'));
  const [followed, setFollowed] = useState(false);
  const [likes, setLikes] = useState(106000);
  const [selectedGiftId, setSelectedGiftId] = useState('heart');
  const [balanceCents, setBalanceCents] = useState(52000);
  const [sendingGift, setSendingGift] = useState(false);

  const [linkMicStep, setLinkMicStep] = useState<'confirm' | 'result' | null>(null);
  const [linkMicBusy, setLinkMicBusy] = useState(false);
  const [linkMicResult, setLinkMicResult] = useState<JoinLinkMicResult | null>(null);

  const chatListRef = useRef<HTMLDivElement | null>(null);
  const mountedRef = useRef(true);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const isSplit = useMemo(() => {
    const demo = findDemoLiveRoom(requestedRoomId) ?? findDemoLiveRoom(session?.room.roomId ?? '');
    return demo?.isPk ?? true;
  }, [requestedRoomId, session?.room.roomId]);

  const title = useMemo(() => {
    if (session?.room.title && session.room.title.trim() !== '' && !session.room.title.includes('STREAMING 直播房间')) {
      return session.room.title;
    }
    const demo = findDemoLiveRoom(requestedRoomId);
    const hero = findHeroSlideByRoomId(requestedRoomId);
    return demo?.title || hero?.title || session?.room.title || 'STREAMING 演示直播间';
  }, [requestedRoomId, session?.room.title]);

  const demoRoom = findDemoLiveRoom(requestedRoomId) ?? findDemoLiveRoom(session?.room.roomId ?? '');
  const heroSlide = findHeroSlideByRoomId(requestedRoomId);
  const anchorName = demoRoom?.anchor || heroSlide?.title.split('·')[0]?.trim() || '林晨';
  const cohostName = '沐沐';
  const viewers = demoRoom?.viewers ?? 106000;
  const cover: CoverSpec = demoRoom?.cover ?? { ...FALLBACK_COVER, seed: requestedRoomId };
  const effectiveRoomId = session?.room.roomId || requestedRoomId;
  const roomNo = effectiveRoomId.replace(/^room_/, '');
  const localRoomFile = useMemo(
    () => pickLocalMediaFileForRoom(localManifest, effectiveRoomId),
    [localManifest, effectiveRoomId],
  );
  const localVideoSrc = localRoomFile?.url;
  const watermarkText = `UID ${maskUidLabel('882941')}`;
  const watermarkConfig = useMemo(
    () => ({
      displayText: watermarkText,
      opacity: 0.22,
      fontSizePx: 16,
      driftIntervalMs: 4000,
    }),
    [watermarkText],
  );

  const lines: LineOption[] = useMemo(() => {
    if (!session) {
      return [];
    }
    const source = session.flvLines.length > 0 ? session.flvLines : session.hlsLines;
    return source
      .slice()
      .sort((left, right) => left.priority - right.priority)
      .map((line, index) => ({
        id: `live-${index}-${line.provider}`,
        provider: line.provider,
        label: `线路${index + 1} · ${providerLabel(line.provider)}`,
        url: line.url,
        priority: line.priority,
      }));
  }, [session]);

  const lineSignature = lines.map((line) => line.id).join(',');
  useEffect(() => {
    if (lines.length === 0) {
      setActiveLineId('');
      return;
    }
    if (!lines.some((line) => line.id === activeLineId)) {
      setActiveLineId(lines[0]?.id ?? '');
    }
  }, [lineSignature, activeLineId, lines]);

  // Local real MP4 stream for the live room (hashed by room id; looped by PlayerStage).
  useEffect(() => {
    let cancelled = false;
    void fetchLocalMediaManifest().then((manifest) => {
      if (!cancelled) {
        setLocalManifest(manifest);
      }
    });
    return () => {
      cancelled = true;
    };
  }, [requestedRoomId]);

  useEffect(() => {
    setLiveMediaDuration(null);
    if (localVideoSrc) {
      setCurrentTime(0);
    }
  }, [localVideoSrc]);

  // Load / auto-create the live room session.
  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    setLoadError(null);
    setSession(null);
    setDanmakuItems(seedDanmaku());
    setMessages(createSeedChat());
    setContributions(createSeedContributions());
    setLiveState(createInitialRoomState('林晨', '沐沐'));
    setPk({ homeScore: 142800, awayScore: 103400, countdownSeconds: 165 });
    setFollowed(false);
    setPlaying(true);
    setActiveTab('chat');

    const demo = findDemoLiveRoom(requestedRoomId);
    const hero = findHeroSlideByRoomId(requestedRoomId);
    const demoTitle = demo?.title || hero?.title;

    void (async () => {
      try {
        const result = await resolveLiveRoomSession(api, requestedRoomId, {
          storage: getSafeStorage(),
          demoTitle,
        });
        if (cancelled) {
          return;
        }
        setSession(result.session);
        const startSec = result.session.room.startedAtUnix > 0
          ? Math.max(0, Math.floor(Date.now() / 1000) - result.session.room.startedAtUnix)
          : 0;
        setCurrentTime(startSec);
        if (result.created) {
          push({ tone: 'success', title: '已自动创建默认演示直播间', message: `房号 ${result.effectiveRoomId.replace(/^room_/, '')}` });
        }
      } catch (error) {
        if (cancelled) {
          return;
        }
        const fallback = buildFallbackLiveSession(
          requestedRoomId,
          demoTitle || 'STREAMING 演示直播间',
        );
        setSession(fallback);
        setCurrentTime(5075);
        setLoadError(errorText(error, 'BFF 不可用'));
        push({
          tone: 'warning',
          title: '已切换本地演示直播间',
          message: '未能连接 bff-web，弹幕 / 礼物 / 连麦将尝试真实调用并在失败时本地降级演示。',
        });
      } finally {
        if (!cancelled) {
          setLoading(false);
        }
      }
    })();

    return () => {
      cancelled = true;
    };
  }, [requestedRoomId, push]);

  const syncGiftQueueRef = useRef<(() => void) | null>(null);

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

  // Live clock + PK countdown / score drift.
  useEffect(() => {
    if (!session) {
      return undefined;
    }
    const clock = window.setInterval(() => {
      if (!localVideoSrc) {
        setCurrentTime((prev) => prev + 1);
      }
      setPk((prev) => {
        const nextCountdown = prev.countdownSeconds > 0 ? prev.countdownSeconds - 1 : 180;
        return { ...prev, countdownSeconds: nextCountdown };
      });
    }, 1000);
    const pkTimer = window.setInterval(() => {
      if (!playing) {
        return;
      }
      setPk((prev) => ({
        ...prev,
        homeScore: prev.homeScore + 120 + Math.floor(Math.random() * 220),
        awayScore: prev.awayScore + 90 + Math.floor(Math.random() * 180),
      }));
    }, 2600);
    return () => {
      window.clearInterval(clock);
      window.clearInterval(pkTimer);
    };
  }, [session, playing, localVideoSrc]);

  const appendDanmaku = useCallback((text: string, color?: string, mode?: 'scroll' | 'top') => {
    danmakuSeq.current += 1;
    const item: DanmakuItem = {
      id: `dm-${danmakuSeq.current}`,
      text,
      color,
      mode: mode ?? 'scroll',
    };
    setDanmakuItems((prev) => [...prev, item]);
  }, []);

  // Demo audience chatter + danmaku feed.
  useEffect(() => {
    if (!session) {
      return undefined;
    }
    const intervalMs = reducedMotion ? 4500 : 3200;
    const timer = window.setInterval(() => {
      if (!playing) {
        return;
      }
      const phrase = DEMO_DANMAKU_PHRASES[Math.floor(Math.random() * DEMO_DANMAKU_PHRASES.length)] ?? '太强了！';
      const user = DEMO_CHAT_USERS[Math.floor(Math.random() * DEMO_CHAT_USERS.length)] ?? '观众';
      const color = DANMAKU_COLORS[Math.floor(Math.random() * DANMAKU_COLORS.length)] ?? '#F8FAFC';
      const message: ChatMessage = {
        id: `demo-chat-${Date.now()}-${Math.floor(Math.random() * 9999)}`,
        user,
        level: 5 + Math.floor(Math.random() * 42),
        text: phrase,
        kind: 'chat',
        timestamp: Date.now(),
      };
      setMessages((prev) => appendChatMessage(prev, message));
      if (danmakuEnabled) {
        appendDanmaku(phrase, color);
      }
    }, intervalMs);
    return () => window.clearInterval(timer);
  }, [session, playing, reducedMotion, danmakuEnabled, appendDanmaku]);

  useEffect(() => {
    if (activeTab !== 'chat') {
      return;
    }
    const node = chatListRef.current;
    if (node) {
      node.scrollTop = node.scrollHeight;
    }
  }, [messages, activeTab]);

  const handleTogglePlay = (): void => {
    setPlaying((prev) => !prev);
  };

  const handleSeek = (seconds: number): void => {
    setCurrentTime((prev) => Math.max(0, Math.min(14400, seconds ?? prev)));
  };

  const handleSelectQuality = async (id: string): Promise<void> => {
    if (qualityLoading || id === qualityId) {
      return;
    }
    const target = LIVE_QUALITIES.find((item) => item.id === id);
    setQualityLoading(true);
    try {
      await sleep(420);
      if (!target) {
        throw new Error('目标清晰度不可用');
      }
      setQualityId(id);
      push({
        tone: 'success',
        title: '清晰度已切换',
        message: `${target.label} · ${target.detail ?? ''}`,
      });
    } catch (error) {
      push({
        tone: 'error',
        title: '清晰度切换失败',
        message: `${errorText(error)}，已保持当前清晰度`,
      });
    } finally {
      setQualityLoading(false);
    }
  };

  const handleSelectLine = async (id: string): Promise<void> => {
    if (lineLoading || id === activeLineId) {
      return;
    }
    const target = lines.find((line) => line.id === id);
    setLineLoading(true);
    try {
      await sleep(420);
      if (!target) {
        throw new Error('目标线路不可用');
      }
      if (session?.source === 'backend') {
        // Refresh signed lines from bff-web for the chosen provider region.
        const raw = await api.enterLiveRoom(effectiveRoomId, {
          region: target.provider,
          isp: 'telecom',
          hevcSupported: qualityId === 'origin' || qualityId === '1080p60',
        });
        if (!raw || !raw.room) {
          throw new Error('BFF 未返回可用签名流');
        }
      }
      setActiveLineId(id);
      push({
        tone: 'success',
        title: 'CDN 线路已切换',
        message: `当前线路：${target.label}`,
      });
    } catch (error) {
      push({
        tone: 'error',
        title: '线路切换失败',
        message: `${errorText(error)}，已保持当前线路`,
      });
    } finally {
      setLineLoading(false);
    }
  };

  const handleSendDanmaku = async (event?: FormEvent<HTMLFormElement>): Promise<void> => {
    event?.preventDefault();
    const text = chatInput.trim();
    if (text === '' || sendingDanmaku) {
      return;
    }
    if (text.length > 60) {
      push({ tone: 'warning', title: '弹幕过长', message: '最多输入 60 个字符' });
      return;
    }
    const color = DANMAKU_COLORS[colorIndex % DANMAKU_COLORS.length] ?? '#F8FAFC';
    setSendingDanmaku(true);
    let degraded = false;
    try {
      const raw = await api.sendDanmaku(effectiveRoomId, { content: text, color, mode: 1 });
      const result = normalizeDanmakuResult(raw);
      if (result.throttled) {
        push({ tone: 'warning', title: '发送过于频繁', message: '请稍候再发送弹幕' });
        return;
      }
      if (result.moderated) {
        push({ tone: 'error', title: '弹幕未通过审核', message: '请更换内容后重试' });
        return;
      }
    } catch {
      degraded = true;
    } finally {
      setSendingDanmaku(false);
    }
    const message: ChatMessage = {
      id: `self-chat-${Date.now()}`,
      user: '夜航星',
      level: 24,
      text,
      kind: 'chat',
      color,
      timestamp: Date.now(),
      isSelf: true,
    };
    setMessages((prev) => appendChatMessage(prev, message));
    if (danmakuEnabled) {
      appendDanmaku(text, color);
    }
    setChatInput('');
    if (degraded) {
      push({ tone: 'warning', title: 'BFF 未连接', message: '弹幕已在本地演示渲染' });
    }
  };

  const triggerGiftEffect = (gift: GiftItem): void => {
    const queue = giftQueueRef.current;
    if (!queue) {
      return;
    }
    queue.enqueue(
      {
        senderUid: 'uid_me',
        senderName: '夜航星',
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
  };

  const handleSendGift = async (giftArg?: GiftItem): Promise<void> => {
    const gift = giftArg ?? GIFT_CATALOG.find((item) => item.id === selectedGiftId) ?? GIFT_CATALOG[0];
    if (!gift || sendingGift) {
      return;
    }
    if (balanceCents < gift.priceCents) {
      push({ tone: 'warning', title: '余额不足', message: '请先充值后再送出礼物' });
      return;
    }
    setSendingGift(true);
    let degraded = false;
    let remaining: number | null = null;
    try {
      const raw = await api.sendGift(effectiveRoomId, {
        receiverUid: session?.room.anchorUid || 'anchor_demo',
        giftId: gift.id,
        quantity: 1,
        unitPriceCents: gift.priceCents,
        idempotencyKey: randomToken('gift'),
      });
      const result = normalizeGiftResult(raw);
      if (result.deduplicated) {
        push({ tone: 'info', title: '礼物请求已去重', message: '检测到重复的幂等键' });
      }
      if (result.remainingBalanceCents > 0) {
        remaining = result.remainingBalanceCents;
      }
    } catch {
      degraded = true;
    } finally {
      setSendingGift(false);
    }
    setBalanceCents((prev) => (remaining !== null ? remaining : Math.max(0, prev - gift.priceCents)));
    const giftMessage = createGiftMessage({
      id: `gift-msg-${Date.now()}`,
      user: '夜航星',
      level: 24,
      giftName: gift.name,
      giftCount: 1,
      now: Date.now(),
    });
    giftMessage.color = gift.color;
    giftMessage.isSelf = true;
    setMessages((prev) => appendChatMessage(prev, giftMessage));
    setContributions((prev) =>
      addContribution(prev, { uid: 'uid_me', name: '夜航星', amountCents: gift.priceCents, hue: 340 }),
    );
    setPk((prev) => ({ ...prev, homeScore: prev.homeScore + Math.max(1, Math.round(gift.priceCents / 100)) }));
    triggerGiftEffect(gift);
    if (degraded) {
      push({ tone: 'warning', title: 'BFF 未连接', message: '礼物已在本地演示结算并播放特效' });
    }
  };

  const handleRecharge = (): void => {
    setBalanceCents((prev) => prev + 10000);
    push({ tone: 'success', title: '充值成功', message: '演示模式已到账 ¥100.00' });
  };

  const handleFollow = (): void => {
    setFollowed((prev) => {
      const next = !prev;
      push({
        tone: next ? 'success' : 'info',
        title: next ? `已关注 ${anchorName}` : `已取消关注 ${anchorName}`,
        message: next ? '开播提醒已开启' : undefined,
      });
      return next;
    });
  };

  const handleShare = async (): Promise<void> => {
    const url = typeof window !== 'undefined' ? window.location.href : `/live/${effectiveRoomId}`;
    const ok = await copyToClipboard(url);
    push({
      tone: ok ? 'success' : 'error',
      title: ok ? '直播间链接已复制' : '复制失败',
      message: ok ? url : '请手动复制浏览器地址栏链接',
    });
  };

  const openLinkMicModal = (): void => {
    setLinkMicResult(null);
    setLinkMicStep('confirm');
  };

  const confirmLinkMic = async (): Promise<void> => {
    if (linkMicBusy) {
      return;
    }
    setLinkMicBusy(true);
    let result: JoinLinkMicResult;
    let degraded = false;
    try {
      const raw = await api.joinLinkMic(effectiveRoomId);
      result = normalizeJoinLinkMic(raw);
      if (result.livekitRoomName === '' && result.rtcToken === '') {
        throw new Error('BFF 返回了空的 RTC 凭证');
      }
    } catch {
      degraded = true;
      result = {
        livekitRoomName: session?.room.livekitRoomName || `lk_${effectiveRoomId}`,
        rtcToken: `rtc_demo_${randomToken('tk').slice(3)}`,
      };
    }
    setLinkMicResult(result);
    setLiveState((prev) =>
      applyForMic(prev, { uid: 'uid_me', name: '夜航星', level: 24, note: '观众申请连麦' }),
    );
    setLinkMicBusy(false);
    setLinkMicStep('result');
    if (degraded) {
      push({
        tone: 'warning',
        title: '连麦凭证已降级',
        message: 'BFF 不可用，已生成演示 RTC 凭证并加入连麦队列',
      });
    }
  };

  const handleLike = (): void => {
    setLikes((prev) => prev + 1);
    setPk((prev) => ({ ...prev, homeScore: prev.homeScore + 1 }));
  };

  const selectedGift = GIFT_CATALOG.find((item) => item.id === selectedGiftId) ?? GIFT_CATALOG[0];
  const topContributors = [...contributions].sort((left, right) => right.scoreCents - left.scoreCents).slice(0, 3);
  const pendingApplicants = liveState.applicants.filter((item) => item.status === 'pending');

  if (loading && !session) {
    return (
      <div className="page live-page live-page-loading">
        <div className="live-loading-card" role="status">
          <Spinner size={26} />
          <div>
            <h1>正在接入直播间</h1>
            <p>正在向 bff-web 请求房间 {requestedRoomId}，若不存在将自动创建默认演示房间…</p>
          </div>
        </div>
      </div>
    );
  }

  return (
    <div className="page live-page">
      <div className="live-layout">
        <section className="live-main" aria-label="直播播放与互动">
          <header className="live-room-header">
            <div className="live-host-block">
              <Avatar name={anchorName} hue={345} size={46} ring="live" online />
              <div className="live-host-text">
                <div className="live-title-row">
                  <h1 className="live-room-title">{title}</h1>
                  <LiveBadge />
                </div>
                <div className="live-meta-row">
                  <span className="live-meta-item">
                    <Users size={14} aria-hidden="true" />
                    <span className="tabular-nums">{formatCount(viewers)} 在线</span>
                  </span>
                  <span className="live-meta-item tabular-nums">房号: {roomNo}</span>
                  <span className="live-meta-tag">语音连麦</span>
                  <span className="live-meta-tag">PK对抗</span>
                </div>
              </div>
            </div>
            <div className="live-header-actions">
              <button
                type="button"
                className={`btn btn-sm ${followed ? 'btn-secondary' : 'btn-primary'}`}
                onClick={handleFollow}
                aria-pressed={followed}
              >
                {followed ? <Check size={15} aria-hidden="true" /> : <Plus size={15} aria-hidden="true" />}
                <span>{followed ? '已关注' : '关注'}</span>
              </button>
              <button type="button" className="btn btn-secondary btn-sm" onClick={() => void handleShare()}>
                <Share2 size={15} aria-hidden="true" />
                <span>分享</span>
              </button>
              <button
                type="button"
                className="icon-button live-mobile-close"
                aria-label="返回直播大厅"
                onClick={() => navigate('/live')}
              >
                <X size={19} aria-hidden="true" />
              </button>
            </div>
          </header>

          <div className="live-player-wrap">
            <PlayerStage
              mode="live"
              title={title}
              cover={cover}
              sceneSeed={`${cover.seed}-${effectiveRoomId}`}
              splitScene={isSplit}
              playing={playing}
              onTogglePlay={handleTogglePlay}
              currentTime={currentTime}
              duration={localVideoSrc ? liveMediaDuration ?? 0 : 14400}
              onSeek={handleSeek}
              volume={volume}
              muted={muted}
              onToggleMute={() => setMuted((prev) => !prev)}
              onVolumeChange={(value) => {
                setVolume(value);
                setMuted(value <= 0);
              }}
              playbackRate={1}
              onPlaybackRateChange={() => undefined}
              qualities={LIVE_QUALITIES}
              activeQualityId={qualityId}
              qualityLoading={qualityLoading}
              onSelectQuality={(id) => void handleSelectQuality(id)}
              lines={lines}
              activeLineId={activeLineId}
              lineLoading={lineLoading}
              onSelectLine={(id) => void handleSelectLine(id)}
              danmakuEnabled={danmakuEnabled}
              onToggleDanmaku={() => setDanmakuEnabled((prev) => !prev)}
              danmakuItems={danmakuItems}
              watermarkText={watermarkText}
              watermarkConfig={watermarkConfig}
              onWatermarkTamper={(reason) => {
                setPlaying(false);
                push({
                  tone: 'error',
                  title: '检测到水印层被篡改',
                  message: `原因：${reason}，播放已自动暂停并锁定`,
                });
              }}
              pk={{
                homeName: `主播：${anchorName}`,
                awayName: `主播：${cohostName}`,
                homeScore: pk.homeScore,
                awayScore: pk.awayScore,
                countdownSeconds: pk.countdownSeconds,
              }}
              giftBanners={giftBanners}
              giftFullscreen={giftFullscreen}
              effectsEnabled={effectsEnabled}
              onToggleEffects={() => setEffectsEnabled((prev) => !prev)}
              reducedMotion={reducedMotion}
              videoSrc={localVideoSrc}
              onVideoDuration={(seconds) => {
                if (Number.isFinite(seconds) && seconds > 0) {
                  setLiveMediaDuration(seconds);
                }
              }}
              onVideoTimeUpdate={(seconds) => {
                if (Number.isFinite(seconds)) {
                  setCurrentTime(seconds);
                }
              }}
            />

            <div className="mobile-live-actions" aria-label="移动端快捷互动">
              <button type="button" className="mobile-fab" aria-label="点赞" onClick={handleLike}>
                <Heart size={20} aria-hidden="true" />
                <span className="mobile-fab-count tabular-nums">{formatCount(likes)}</span>
              </button>
              <button
                type="button"
                className="mobile-fab mobile-fab-accent"
                aria-label="发送心动礼物"
                onClick={() => void handleSendGift(GIFT_CATALOG[0])}
                disabled={sendingGift}
              >
                <Gift size={20} aria-hidden="true" />
              </button>
              <button type="button" className="mobile-fab" aria-label="申请连麦" onClick={openLinkMicModal}>
                <Mic size={20} aria-hidden="true" />
              </button>
              <button
                type="button"
                className="mobile-fab"
                aria-label="开启或关闭弹幕"
                aria-pressed={danmakuEnabled}
                onClick={() => setDanmakuEnabled((prev) => !prev)}
              >
                <MessageSquare size={20} aria-hidden="true" />
              </button>
              <button type="button" className="mobile-fab" aria-label="分享直播间" onClick={() => void handleShare()}>
                <Share2 size={20} aria-hidden="true" />
              </button>
            </div>

            <div className="stage-caption-row" aria-hidden="true">
              <span className="stage-caption">{`主播：${anchorName}（PK中）`}</span>
              <span className="stage-caption">{`主播：${cohostName}（PK中）`}</span>
            </div>
          </div>

          {loadError ? (
            <div className="live-notice" role="status">
              <Info size={14} aria-hidden="true" />
              <span>BFF 不可用（{loadError}），当前为本地演示直播间，所有互动仍会优先请求真实接口。</span>
            </div>
          ) : null}

          <div className="gift-bar" aria-label="礼物栏">
            <div className="gift-list">
              {GIFT_CATALOG.map((gift) => {
                const Icon = giftIconForKey(gift.icon);
                const active = gift.id === selectedGiftId;
                return (
                  <button
                    key={gift.id}
                    type="button"
                    className={`gift-item ${active ? 'is-active' : ''}`.trim()}
                    aria-label={`选择礼物 ${gift.name}，${formatGiftPrice(gift.priceCents)} 币`}
                    aria-pressed={active}
                    onClick={() => setSelectedGiftId(gift.id)}
                  >
                    <span className="gift-item-icon" style={{ color: gift.color, background: `${gift.color}1f` }}>
                      <Icon size={20} aria-hidden="true" />
                    </span>
                    <span className="gift-item-name">{gift.name}</span>
                    <span className="gift-item-price tabular-nums">
                      <span className="coin-dot" aria-hidden="true" />
                      {formatGiftPrice(gift.priceCents)}
                    </span>
                  </button>
                );
              })}
            </div>
            <div className="gift-actions">
              <span className="balance-chip tabular-nums">余额 {formatCurrency(balanceCents)}</span>
              <button type="button" className="btn btn-secondary btn-sm" onClick={handleRecharge}>
                充值
              </button>
              <button
                type="button"
                className="btn btn-primary btn-sm"
                onClick={() => void handleSendGift()}
                disabled={sendingGift}
              >
                {sendingGift ? <Spinner size={14} /> : <Gift size={15} aria-hidden="true" />}
                <span>送礼{selectedGift ? ` · ${selectedGift.name}` : ''}</span>
              </button>
              <button type="button" className="btn btn-secondary btn-sm" onClick={openLinkMicModal}>
                <Mic size={15} aria-hidden="true" />
                <span>申请连麦</span>
              </button>
            </div>
          </div>
        </section>

        <aside className="live-side-panel" aria-label="直播间互动面板">
          <div className="side-tabs" role="tablist" aria-label="互动面板切换">
            <button
              type="button"
              role="tab"
              aria-selected={activeTab === 'chat'}
              className={`side-tab ${activeTab === 'chat' ? 'is-active' : ''}`.trim()}
              onClick={() => setActiveTab('chat')}
            >
              实时聊天
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={activeTab === 'rank'}
              className={`side-tab ${activeTab === 'rank' ? 'is-active' : ''}`.trim()}
              onClick={() => setActiveTab('rank')}
            >
              贡献榜
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={activeTab === 'queue'}
              className={`side-tab ${activeTab === 'queue' ? 'is-active' : ''}`.trim()}
              onClick={() => setActiveTab('queue')}
            >
              连麦队列
            </button>
          </div>

          {activeTab === 'chat' ? (
            <div className="side-pane chat-pane" role="tabpanel" aria-label="实时聊天">
              <div className="podium" aria-label="贡献榜前三">
                {topContributors.map((entry, index) => {
                  const ring = index === 0 ? 'gold' : index === 1 ? 'silver' : 'bronze';
                  return (
                    <div key={entry.uid} className="podium-item">
                      <Avatar name={entry.name} hue={entry.hue} size={44} ring={ring} />
                      <span className="podium-rank tabular-nums">No.{index + 1}</span>
                      <span className="podium-name">{entry.name}</span>
                    </div>
                  );
                })}
              </div>

              <div className="chat-list" ref={chatListRef} role="log" aria-live="polite" aria-label="聊天消息">
                {messages.map((message) => (
                  <div
                    key={message.id}
                    className={`chat-message ${message.kind === 'gift' ? 'chat-message-gift' : ''} ${message.isSelf ? 'is-self' : ''}`.trim()}
                  >
                    {message.kind === 'gift' ? (
                      <>
                        <span className="chat-level lv-high tabular-nums">{formatLevelBadge(message.level)}</span>
                        <span className="chat-user">{message.user}</span>
                        <Gift size={14} className="chat-gift-icon" aria-hidden="true" />
                        <span className="chat-text chat-gift-text">{message.text}</span>
                        <span className="chat-time tabular-nums">{formatTimestamp(message.timestamp)}</span>
                      </>
                    ) : (
                      <>
                        <span
                          className={`chat-level tabular-nums ${message.level >= 40 ? 'lv-high' : message.level >= 25 ? 'lv-mid' : 'lv-low'}`}
                        >
                          {formatLevelBadge(message.level)}
                        </span>
                        <span className="chat-user">{message.user}</span>
                        <span className="chat-text">{message.text}</span>
                      </>
                    )}
                  </div>
                ))}
              </div>

              <form className="chat-input-row" onSubmit={(event) => void handleSendDanmaku(event)}>
                <button
                  type="button"
                  className="chat-color-btn"
                  aria-label={`切换弹幕颜色，当前 ${colorLabel(DANMAKU_COLORS[colorIndex % DANMAKU_COLORS.length] ?? '#F8FAFC')}`}
                  title="切换弹幕颜色"
                  onClick={() => setColorIndex((prev) => (prev + 1) % DANMAKU_COLORS.length)}
                >
                  <Smile size={18} aria-hidden="true" style={{ color: DANMAKU_COLORS[colorIndex % DANMAKU_COLORS.length] }} />
                </button>
                <input
                  type="text"
                  className="chat-input"
                  value={chatInput}
                  maxLength={60}
                  onChange={(event) => setChatInput(event.target.value)}
                  placeholder="发条弹幕互动..."
                  aria-label="弹幕输入框"
                />
                <button type="submit" className="btn btn-primary btn-sm chat-send-btn" disabled={chatInput.trim() === '' || sendingDanmaku}>
                  {sendingDanmaku ? <Spinner size={14} /> : <Send size={14} aria-hidden="true" />}
                  <span>发送</span>
                </button>
              </form>
            </div>
          ) : null}

          {activeTab === 'rank' ? (
            <div className="side-pane rank-pane" role="tabpanel" aria-label="贡献榜">
              <div className="rank-summary">
                <strong>实时贡献榜</strong>
                <span>礼物结算后即时更新</span>
              </div>
              <ol className="rank-list">
                {contributions.map((entry, index) => (
                  <li key={entry.uid} className={`rank-row ${entry.uid === 'uid_me' ? 'is-self' : ''}`.trim()}>
                    <span className={`rank-index tabular-nums ${index < 3 ? 'is-top' : ''}`.trim()}>
                      {String(index + 1).padStart(2, '0')}
                    </span>
                    <Avatar name={entry.name} hue={entry.hue} size={34} />
                    <span className="rank-name">{entry.name}{entry.uid === 'uid_me' ? '（我）' : ''}</span>
                    <span className="rank-score tabular-nums">{formatCurrency(entry.scoreCents)}</span>
                  </li>
                ))}
              </ol>
            </div>
          ) : null}

          {activeTab === 'queue' ? (
            <div className="side-pane queue-pane" role="tabpanel" aria-label="连麦队列">
              <div className="queue-summary">
                <span>
                  <Mic size={15} aria-hidden="true" /> 连麦席位（{formatMicSlotSummary(liveState)}）
                </span>
                <button type="button" className="btn btn-primary btn-sm" onClick={openLinkMicModal}>
                  <Mic size={14} aria-hidden="true" />
                  <span>申请上麦</span>
                </button>
              </div>
              <div className="queue-section">
                <h3>已上麦</h3>
                <ul className="seat-list">
                  {liveState.seats.map((seat) => (
                    <li key={seat.uid} className="seat-row">
                      <Avatar name={seat.name} hue={seat.role === 'host' ? 345 : 200} size={32} />
                      <div className="seat-info">
                        <span className="seat-name">{seat.name}</span>
                        <span className="seat-role">
                          {seat.role === 'host' ? '房主' : seat.role === 'cohost' ? '连麦主播' : '连麦嘉宾'}
                        </span>
                      </div>
                      <span className={`seat-mic ${seat.micEnabled ? 'is-on' : 'is-off'}`.trim()}>
                        {seat.micEnabled ? <Mic size={15} aria-label="麦克风开启" /> : <Mic size={15} aria-label="已闭麦" />}
                      </span>
                    </li>
                  ))}
                </ul>
              </div>
              <div className="queue-section">
                <h3>申请队列（{pendingApplicants.length}）</h3>
                {pendingApplicants.length === 0 ? (
                  <p className="queue-empty">暂无待审批申请，点击“申请上麦”加入队列。</p>
                ) : (
                  <ul className="applicant-list">
                    {liveState.applicants.map((applicant) => (
                      <li key={applicant.uid} className="applicant-row">
                        <Avatar name={applicant.name} hue={((applicant.level * 37) % 360)} size={30} />
                        <div className="applicant-info">
                          <span className="applicant-name">
                            {applicant.name}
                            <span className="level-chip tabular-nums">{formatLevelBadge(applicant.level)}</span>
                          </span>
                          {applicant.note ? <span className="applicant-note">{applicant.note}</span> : null}
                        </div>
                        <span
                          className={`applicant-status status-${applicant.status}`}
                        >
                          {applicant.status === 'pending' ? '待审批' : applicant.status === 'approved' ? '已同意' : '已忽略'}
                        </span>
                      </li>
                    ))}
                  </ul>
                )}
              </div>
            </div>
          ) : null}
        </aside>
      </div>

      <Modal
        open={linkMicStep === 'confirm'}
        title="申请连麦"
        onClose={() => {
          if (!linkMicBusy) {
            setLinkMicStep(null);
          }
        }}
        footer={
          <>
            <button type="button" className="btn btn-secondary" onClick={() => setLinkMicStep(null)} disabled={linkMicBusy}>
              取消
            </button>
            <button type="button" className="btn btn-primary" onClick={() => void confirmLinkMic()} disabled={linkMicBusy}>
              {linkMicBusy ? <Spinner size={15} /> : <Mic size={15} aria-hidden="true" />}
              <span>{linkMicBusy ? '正在申请…' : '确认申请'}</span>
            </button>
          </>
        }
      >
        <div className="modal-info-list">
          <p>
            将向主播 <strong>{anchorName}</strong> 发起连麦申请，并通过 LiveKit RTC 接入双人连麦。
          </p>
          <ul>
            <li>房间：{title}</li>
            <li>房号：{roomNo} · 最多 {session?.room.maxMicSlots ?? 9} 席</li>
            <li>接口：POST /api/v1/live/rooms/{effectiveRoomId}/link-mic/join</li>
            <li>审批通过后自动切换低延迟 RTC 轨道（目标 &lt; 500ms）。</li>
          </ul>
        </div>
      </Modal>

      <Modal
        open={linkMicStep === 'result'}
        title="连麦申请已提交"
        onClose={() => setLinkMicStep(null)}
        footer={
          <>
            <button type="button" className="btn btn-secondary" onClick={() => setLinkMicStep(null)}>
              关闭
            </button>
            <button type="button" className="btn btn-primary" onClick={() => setLinkMicStep(null)}>
              <CheckCircle size={15} aria-hidden="true" />
              <span>已加入连麦队列</span>
            </button>
          </>
        }
      >
        <div className="linkmic-result">
          <div className="linkmic-success">
            <BadgeCheck size={20} aria-hidden="true" />
            <span>已加入连麦排队，等待主播审批上麦。</span>
          </div>
          {linkMicResult ? (
            <>
              <div className="credential-row">
                <div className="credential-label">LiveKit 房间</div>
                <div className="credential-value">
                  <code>{linkMicResult.livekitRoomName}</code>
                  <button
                    type="button"
                    className="icon-button"
                    aria-label="复制 LiveKit 房间名"
                    onClick={() => {
                      void copyToClipboard(linkMicResult.livekitRoomName).then((ok) => {
                        push({ tone: ok ? 'success' : 'error', title: ok ? '已复制房间名' : '复制失败' });
                      });
                    }}
                  >
                    <Copy size={15} aria-hidden="true" />
                  </button>
                </div>
              </div>
              <div className="credential-row">
                <div className="credential-label">RTC Token</div>
                <div className="credential-value">
                  <code className="break-all">{linkMicResult.rtcToken}</code>
                  <button
                    type="button"
                    className="icon-button"
                    aria-label="复制 RTC Token"
                    onClick={() => {
                      void copyToClipboard(linkMicResult.rtcToken).then((ok) => {
                        push({ tone: ok ? 'success' : 'error', title: ok ? '已复制 RTC Token' : '复制失败' });
                      });
                    }}
                  >
                    <Copy size={15} aria-hidden="true" />
                  </button>
                </div>
              </div>
            </>
          ) : null}
        </div>
      </Modal>

      <ToastViewport toasts={toasts} onDismiss={dismiss} />
    </div>
  );
}

function colorLabel(value: string): string {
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

