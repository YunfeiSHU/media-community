import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import {
  Check,
  Gift,
  Heart,
  Info,
  MessageSquare,
  Mic,
  MicOff,
  PhoneOff,
  Plus,
  Send,
  Share2,
  Smile,
  Users,
  Video,
  VideoOff,
  X,
} from 'lucide-react';
import mpegts from 'mpegts.js';
import type { RouteMatch } from '../lib/routes.ts';
import { buildLinkMicPath } from '../lib/routes.ts';
import type { LiveRoomSession, PkSession } from '../lib/types.ts';
import type { RawGetRoomContributionsResponse } from '../lib/types.ts';
import {
  GIFT_CATALOG,
} from '../lib/catalog.ts';
import type { GiftItem, CoverSpec } from '../lib/catalog.ts';
import {
  DANMAKU_COLORS,
  appendChatMessage,
  addContribution,
  createGiftMessage,
  formatLevelBadge,
} from '../lib/liveState.ts';
import type { ChatMessage, ContributionEntry } from '../lib/liveState.ts';
import { api } from '../lib/api.ts';
import {
  normalizeDanmakuResult,
  normalizeGiftResult,
} from '../lib/adapters.ts';
import { getSafeStorage, resolveLiveRoomSession } from '../lib/sessions.ts';
import {
  fetchSrsActiveStreams,
  findSrsAbrStreamsForRoom,
  findSrsStreamForRoom,
  pickActiveRoomStream,
  srsViewerCount,
} from '../lib/srsStreams.ts';
import type { SrsActiveStream } from '../lib/srsStreams.ts';
import { normalizeLiveMasterHlsUrl, resolveLiveStreamSources } from '../lib/streamUrl.ts';
import {
  buildLiveQualityOptions,
  formatActiveQualityStatus,
  isAutoQualityId,
  resolveInitialLiveProtocol,
  resolveLivePlaybackTarget,
} from '../lib/qualityControl.ts';
import type { ActiveHlsLevel, HlsLevelInfo } from '../lib/qualityControl.ts';
import {
  isLiveDerivedQualityReady,
  LIVE_ABR_DERIVED_POLL_INTERVAL_MS,
  LIVE_ABR_DERIVED_POLL_TIMEOUT_MS,
  LIVE_ABR_RENEW_INTERVAL_MS,
  normalizeLiveDerivedQualityId,
  planLiveQualitySelection,
  resolveDerivedPollOutcome,
  shouldRefreshHlsMaster,
  shouldRenewLiveAbr,
} from '../lib/liveAbrStrategy.ts';
import {
  LinkMicRtcController,
  createIdleLinkMicSnapshot,
  resolveLinkMicDisplayName,
  resolveLinkMicGuestId,
  resolveLinkMicWsUrl,
} from '../lib/linkMicRtc.ts';
import type { LinkMicRtcSnapshot } from '../lib/linkMicRtc.ts';
import {
  applyPkSystemEvent,
  applyStreamRouteToSession,
  createLiveRoomRtcBridge,
  toLivePkOverlay,
} from '../lib/liveRtcBridge.ts';
import type { LiveRtcBridge } from '../lib/liveRtcBridge.ts';
import type { RtcSessionMode } from '@media/player-sdk';
import {
  DedupTracker,
  connectRoomCentrifugo,
  parseCentrifugoPublication,
  parseLinkMicSystemEvent,
  parsePkSystemEvent,
  parseStreamRouteChangedEvent,
} from '../lib/centrifugoClient.ts';
import type { CentrifugoConnectionStatus } from '../lib/centrifugoClient.ts';
import { formatCount, formatCurrency, formatGiftPrice, formatTimestamp, maskUidLabel, parseInt64 } from '../lib/format.ts';
import { copyToClipboard } from '../utils/clipboard.ts';
import { errorText, providerLabel, randomToken } from '../utils/misc.ts';
import { GiftEffectQueue } from '@media/danmaku-engine';
import type { GiftEffectEntry } from '@media/danmaku-engine';
import { PlayerStage } from '../components/PlayerStage.tsx';
import type { LineOption, QualityOption } from '../components/PlayerStage.tsx';
import type { DanmakuItem } from '../components/DanmakuLayer.tsx';
import { Avatar } from '../components/Avatar.tsx';
import { ToastViewport, useToast } from '../components/Toast.tsx';
import { LiveBadge, Spinner } from '../components/ui.tsx';
import { giftIconForKey } from '../components/giftIcons.ts';

export interface LiveRoomPageProps {
  route: RouteMatch;
  navigate: (to: string, options?: { replace?: boolean }) => void;
  reducedMotion: boolean;
}

const FALLBACK_COVER: CoverSpec = {
  scene: 'stage',
  hue: 345,
  accent: '#E11D48',
  secondary: '#06B6D4',
  seed: 'live-room-stage',
};

function lineProtocolFor(line: Pick<LineOption, 'id' | 'url'>): 'flv' | 'hls' {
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

function resolveSessionInitialProtocol(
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

function uidHue(uid: string): number {
  let hash = 0;
  for (let index = 0; index < uid.length; index += 1) {
    hash = (hash * 31 + uid.charCodeAt(index)) >>> 0;
  }
  return hash % 360;
}

function contributionsFromRaw(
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

export function LiveRoomPage({ route, navigate, reducedMotion }: LiveRoomPageProps) {
  const routeRoomId = (route.params.roomId ?? '').trim();
  const selfMicUid = useMemo(
    () => resolveLinkMicGuestId(route.query.micUid),
    [route.query.micUid],
  );
  const selfDisplayName = useMemo(
    () => resolveLinkMicDisplayName(selfMicUid),
    [selfMicUid],
  );
  const { toasts, push, dismiss } = useToast();

  const [session, setSession] = useState<LiveRoomSession | null>(null);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [srsStreams, setSrsStreams] = useState<SrsActiveStream[]>([]);
  const [matchedSrsStream, setMatchedSrsStream] = useState<SrsActiveStream | null>(null);
  const [liveHlsLevels, setLiveHlsLevels] = useState<HlsLevelInfo[]>([]);
  const [activeLiveHlsLevel, setActiveLiveHlsLevel] = useState<ActiveHlsLevel | null>(null);
  const [liveProtocol, setLiveProtocol] = useState<'flv' | 'hls'>('flv');
  const [streamError, setStreamError] = useState<string | null>(null);
  const [retrying, setRetrying] = useState(false);
  const [pendingDerivedQuality, setPendingDerivedQuality] = useState<string | null>(null);
  const [hlsRefreshNonce, setHlsRefreshNonce] = useState(0);

  const [playing, setPlaying] = useState(true);
  const [muted, setMuted] = useState(false);
  const [volume, setVolume] = useState(0.8);
  const [currentTime, setCurrentTime] = useState(0);
  const [qualityId, setQualityId] = useState('origin');
  const [activeLineId, setActiveLineId] = useState('');
  const [lineLoading, setLineLoading] = useState(false);
  const [danmakuEnabled, setDanmakuEnabled] = useState(true);
  const [effectsEnabled, setEffectsEnabled] = useState(true);
  const [danmakuItems, setDanmakuItems] = useState<DanmakuItem[]>([]);
  const danmakuSeq = useRef(10);
  const danmakuDedupRef = useRef(new DedupTracker());
  const giftDedupRef = useRef(new DedupTracker());
  const [wsStatus, setWsStatus] = useState<CentrifugoConnectionStatus>('disconnected');

  const [giftBanners, setGiftBanners] = useState<readonly GiftEffectEntry[]>([]);
  const [giftFullscreen, setGiftFullscreen] = useState<GiftEffectEntry | null>(null);
  const giftQueueRef = useRef<GiftEffectQueue | null>(null);
  const giftSigRef = useRef('');

  const [messages, setMessages] = useState<ChatMessage[]>([]);
  const [contributions, setContributions] = useState<ContributionEntry[]>([]);
  const [chatInput, setChatInput] = useState('');
  const [colorIndex, setColorIndex] = useState(0);

  // REQ-11.3: Real PK overlay state + in-room CDN <-> RTC (< 1s) AV link-mic state.
  const [activePk, setActivePk] = useState<PkSession | null>(null);
  const [pkClockSec, setPkClockSec] = useState(() => Math.floor(Date.now() / 1000));
  const [linkMicApplyState, setLinkMicApplyState] = useState<'idle' | 'pending' | 'approved' | 'rejected'>('idle');
  const [linkMicBusy, setLinkMicBusy] = useState(false);
  const [rtcMode, setRtcMode] = useState<RtcSessionMode>('cdn');
  const [rtcSnapshot, setRtcSnapshot] = useState<LinkMicRtcSnapshot>(() => createIdleLinkMicSnapshot(''));
  const rtcControllerRef = useRef<LinkMicRtcController | null>(null);
  const rtcBridgeRef = useRef<LiveRtcBridge | null>(null);
  const localVideoRef = useRef<HTMLVideoElement | null>(null);
  const remoteVideoRefs = useRef<Map<string, HTMLVideoElement | null>>(new Map());
  const inRoomRtcActive = rtcMode === 'switching-to-rtc' || rtcMode === 'rtc';
  const [sendingDanmaku, setSendingDanmaku] = useState(false);
  const [activeTab, setActiveTab] = useState<'chat' | 'rank'>('chat');
  const [followed, setFollowed] = useState(false);
  const [likes, setLikes] = useState(0);
  const [selectedGiftId, setSelectedGiftId] = useState('heart');
  const [balanceCents, setBalanceCents] = useState(0);
  const [sendingGift, setSendingGift] = useState(false);
  const [recharging, setRecharging] = useState(false);

  const chatListRef = useRef<HTMLDivElement | null>(null);
  const mountedRef = useRef(true);
  const pendingDerivedRef = useRef<{
    roomId: string;
    quality: string;
    cancelled: boolean;
    timer: number | null;
    deadline: number;
  } | null>(null);
  const hlsColdStartRefreshRef = useRef('');

  const cancelPendingDerived = useCallback((): void => {
    const pending = pendingDerivedRef.current;
    if (!pending) {
      return;
    }
    pending.cancelled = true;
    if (pending.timer !== null) {
      window.clearTimeout(pending.timer);
      pending.timer = null;
    }
    pendingDerivedRef.current = null;
    setPendingDerivedQuality(null);
  }, []);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      const pending = pendingDerivedRef.current;
      if (pending) {
        pending.cancelled = true;
        if (pending.timer !== null) {
          window.clearTimeout(pending.timer);
          pending.timer = null;
        }
        pendingDerivedRef.current = null;
      }
    };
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

  const requestedRoomId = useMemo(
    () => (session?.requestedRoomId || routeRoomId || session?.room.roomId || '').trim(),
    [session?.requestedRoomId, routeRoomId, session?.room.roomId],
  );

  const title = useMemo(() => {
    const roomTitle = session?.room.title?.trim() ?? '';
    if (roomTitle !== '') {
      return roomTitle;
    }
    return session?.room.roomId || 'STREAMING 直播间';
  }, [session?.room.roomId, session?.room.title]);

  const anchorName = (session?.room.anchorUid ?? '').trim();
  const viewers = srsViewerCount(matchedSrsStream);
  const cover: CoverSpec = { ...FALLBACK_COVER, seed: requestedRoomId || session?.room.roomId || 'live-room' };
  const effectiveRoomId = session?.room.roomId || requestedRoomId;
  const roomNo = effectiveRoomId.replace(/^room_/, '');
  const watermarkText = `UID ${maskUidLabel(selfMicUid)}`;
  const watermarkConfig = useMemo(
    () => ({
      displayText: watermarkText,
      opacity: 0.22,
      fontSizePx: 16,
      driftIntervalMs: 4000,
    }),
    [watermarkText],
  );
  const wsToken = session?.ws?.token?.trim() ?? '';
  const wsUrl = session?.ws?.wsUrl?.trim() ?? '';
  const wsChannels = session?.ws?.channels;
  const wsStatusMeta = useMemo(() => {
    if (wsToken === '') {
      return {
        tone: 'idle',
        label: '实时互动未连接',
      };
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
  }, [wsStatus, wsToken]);

  const streamApp = matchedSrsStream?.app || session?.room.srsApp || 'live';
  const streamName =
    (session?.room.status === 'linkMic' && session?.room.mixSrsStream?.trim()) ||
    matchedSrsStream?.name ||
    session?.room.srsStream ||
    session?.room.roomId ||
    '';
  const abrMasterHlsUrl = useMemo(
    () => normalizeLiveMasterHlsUrl(session?.abrMasterHlsUrl, effectiveRoomId),
    [session?.abrMasterHlsUrl, effectiveRoomId],
  );
  const playbackAbrMasterHlsUrl = useMemo(() => {
    if (abrMasterHlsUrl === '' || hlsRefreshNonce <= 0) {
      return abrMasterHlsUrl;
    }
    const separator = abrMasterHlsUrl.includes('?') ? '&' : '?';
    return `${abrMasterHlsUrl}${separator}abr_refresh=${hlsRefreshNonce}`;
  }, [abrMasterHlsUrl, hlsRefreshNonce]);
  const abrRoomIdentity = useMemo(
    () => ({
      roomId: matchedSrsStream?.name || session?.room.roomId || routeRoomId || '',
      srsApp: matchedSrsStream?.app || session?.room.srsApp || 'live',
      srsStream: matchedSrsStream?.name || session?.room.srsStream || routeRoomId || '',
    }),
    [
      matchedSrsStream?.app,
      matchedSrsStream?.name,
      session?.room.roomId,
      session?.room.srsApp,
      session?.room.srsStream,
      routeRoomId,
    ],
  );
  const liveAbrStreams = useMemo(
    () => findSrsAbrStreamsForRoom(srsStreams, abrRoomIdentity),
    [srsStreams, abrRoomIdentity],
  );
  const activeDerivedQualities = useMemo(
    () => liveAbrStreams.derived.map((item) => item.quality),
    [liveAbrStreams],
  );
  const liveQualityOptions = useMemo<readonly QualityOption[]>(
    () =>
      buildLiveQualityOptions(matchedSrsStream ?? liveAbrStreams.origin, {
        profiles: session?.abrProfiles ?? [],
        hlsLevels: liveHlsLevels,
        derivedStreams: liveAbrStreams.derived,
        hasAbrMaster: abrMasterHlsUrl !== '',
      }),
    [
      abrMasterHlsUrl,
      liveAbrStreams.derived,
      liveAbrStreams.origin,
      liveHlsLevels,
      matchedSrsStream,
      session?.abrProfiles,
    ],
  );
  const hasMultiLiveQuality = liveQualityOptions.some((option) => option.id === 'auto');
  const liveSources = useMemo(
    () =>
      resolveLiveStreamSources(
        session?.flvLines ?? [],
        session?.hlsLines ?? [],
        streamApp,
        streamName,
      ),
    [session, streamApp, streamName],
  );
  const isRoomLive =
    session?.room.status === 'live' ||
    session?.room.status === 'linkMic' ||
    Boolean(matchedSrsStream);
  const rtmpPushUrl = streamName
    ? `rtmp://127.0.0.1:1935/${streamApp}/${streamName}${session?.room.streamKey ? `?key=${session.room.streamKey}` : ''}`
    : 'rtmp://127.0.0.1:1935/live/<stream>';

  const lines: LineOption[] = useMemo(() => {
    if (!session) {
      return [];
    }
    const mergedLines: LineOption[] = [];
    const flvLines: LineOption[] = [];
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
        flvLines.push({
          id: `live-flv-${index}-${line.provider}`,
          provider: line.provider,
          label: `FLV 线路${index + 1} · ${providerLabel(line.provider)}`,
          url: mapped,
          priority: line.priority,
        });
      }
    }
    mergedLines.push(...flvLines);
    const hlsLines: LineOption[] = [];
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
        hlsLines.push({
          id: `live-hls-${index}-${line.provider}`,
          provider: line.provider,
          label: `HLS 线路${index + 1} · ${providerLabel(line.provider)}`,
          url: mapped,
          priority: line.priority,
        });
      }
    }
    mergedLines.push(...hlsLines);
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
  }, [session, streamApp, streamName, liveSources]);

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

  const activeLine = lines.find((line) => line.id === activeLineId) ?? lines[0];
  const activeFlvUrl =
    activeLine && /\.flv(\?|$)/i.test(activeLine.url ?? '')
      ? activeLine.url ?? ''
      : liveSources.flvUrl;
  const hlsUrl = liveSources.hlsUrl;
  const livePlaybackTarget = useMemo(
    () =>
      resolveLivePlaybackTarget({
        qualityId,
        liveProtocol,
        abrMasterHlsUrl: playbackAbrMasterHlsUrl,
        baseFlvUrl: activeFlvUrl || liveSources.flvUrl,
        baseHlsUrl: hlsUrl,
        app: streamApp,
        streamName,
        activeDerivedQualities,
        hasMultiQuality: hasMultiLiveQuality,
      }),
    [
      activeDerivedQualities,
      activeFlvUrl,
      playbackAbrMasterHlsUrl,
      hasMultiLiveQuality,
      hlsUrl,
      liveProtocol,
      liveSources.flvUrl,
      qualityId,
      streamApp,
      streamName,
    ],
  );
  const liveVideoSrc = useMemo(() => {
    if (!session || !isRoomLive || inRoomRtcActive) {
      return '';
    }
    return livePlaybackTarget.url;
  }, [session, isRoomLive, inRoomRtcActive, livePlaybackTarget.url]);
  const liveStreamType: 'flv' | 'hls' | 'mp4' | undefined =
    liveVideoSrc === ''
      ? undefined
      : livePlaybackTarget.streamType;

  useEffect(() => {
    if (!session || !isRoomLive || liveVideoSrc === '') {
      return;
    }
    if (livePlaybackTarget.effectiveProtocol !== liveProtocol) {
      setLiveProtocol(livePlaybackTarget.effectiveProtocol);
    }
  }, [
    session,
    isRoomLive,
    liveVideoSrc,
    livePlaybackTarget.effectiveProtocol,
    liveProtocol,
  ]);

  // Keep the active line button aligned with the real playback protocol so
  // HLS ABR never displays a stale FLV line label (and vice versa).
  useEffect(() => {
    if (!session || !isRoomLive || lines.length === 0) {
      return;
    }
    const effective = livePlaybackTarget.effectiveProtocol;
    const current = lines.find((line) => line.id === activeLineId) ?? null;
    if (current && lineProtocolFor(current) === effective) {
      return;
    }
    const sameProvider = current
      ? lines.find(
          (line) =>
            lineProtocolFor(line) === effective &&
            line.provider === current.provider,
        )
      : undefined;
    const target =
      sameProvider ?? lines.find((line) => lineProtocolFor(line) === effective);
    if (target && target.id !== activeLineId) {
      setActiveLineId(target.id);
    }
  }, [
    session,
    isRoomLive,
    lines,
    activeLineId,
    livePlaybackTarget.effectiveProtocol,
  ]);

  useEffect(() => {
    if (liveStreamType !== 'hls') {
      setActiveLiveHlsLevel(null);
    }
  }, [liveStreamType]);

  const liveQualityStatus = useMemo(() => {
    if (!session || !isRoomLive || liveVideoSrc === '') {
      return '';
    }
    if (qualityId === 'origin' && !activeLiveHlsLevel) {
      return '';
    }
    return formatActiveQualityStatus({
      activeQualityId: qualityId,
      activeLevel:
        livePlaybackTarget.effectiveProtocol === 'hls' ? activeLiveHlsLevel : null,
      options: liveQualityOptions,
      profiles: session.abrProfiles ?? [],
    });
  }, [
    session,
    isRoomLive,
    liveVideoSrc,
    qualityId,
    activeLiveHlsLevel,
    livePlaybackTarget.effectiveProtocol,
    liveQualityOptions,
  ]);

  useEffect(() => {
    setStreamError(null);
  }, [liveVideoSrc]);

  const offlineMessage = useMemo(() => {
    if (!session) {
      return null;
    }
    if (!isRoomLive || liveVideoSrc === '') {
      return `请先推流至 RTMP 地址：\n${rtmpPushUrl}`;
    }
    if (streamError) {
      return `直播流播放失败：${streamError}\n请确认已推流至 ${rtmpPushUrl} 后点击“重新检测流”`;
    }
    return null;
  }, [session, isRoomLive, liveVideoSrc, streamError, rtmpPushUrl]);

  // Probe SRS active streams, then load / auto-create the real BFF live room.
  useEffect(() => {
    let cancelled = false;
    cancelPendingDerived();
    hlsColdStartRefreshRef.current = '';
    setHlsRefreshNonce(0);
    setLoading(true);
    setLoadError(null);
    setSession(null);
    setSrsStreams([]);
    setMatchedSrsStream(null);
    setLiveHlsLevels([]);
    setActiveLiveHlsLevel(null);
    setStreamError(null);
    setLiveProtocol('flv');
    setQualityId('origin');
    setDanmakuItems([]);
    setMessages([]);
    setContributions([]);
    setFollowed(false);
    setLikes(0);
    setBalanceCents(0);
    setRecharging(false);
    setPlaying(true);
    setActiveTab('chat');
    setWsStatus('disconnected');
    danmakuDedupRef.current.clear();
    giftDedupRef.current.clear();

    void (async () => {
      let srsList: SrsActiveStream[] = [];
      let srsProbeError = '';
      try {
        srsList = await fetchSrsActiveStreams();
      } catch (error) {
        srsProbeError = errorText(error, 'SRS 活跃流探测失败');
      }
      if (cancelled) {
        return;
      }
      setSrsStreams(srsList);

      let targetRoomId = routeRoomId;
      if (targetRoomId === '') {
        const activeRoom = pickActiveRoomStream(srsList);
        targetRoomId = activeRoom?.name || '';
      }
      if (targetRoomId === '') {
        setLoadError(
          [srsProbeError, '当前没有活跃直播流，请先在开播控台创建直播间并推流']
            .filter((item) => item !== '')
            .join('；'),
        );
        setLoading(false);
        return;
      }

      try {
        const result = await resolveLiveRoomSession(api, targetRoomId, {
          storage: getSafeStorage(),
        });
        if (cancelled) {
          return;
        }
        const matched =
          findSrsStreamForRoom(srsList, result.session.room) ??
          (result.session.room.roomId === targetRoomId
            ? srsList.find((stream) => stream.name === targetRoomId) ?? null
            : null);
        setMatchedSrsStream(matched);
        setSession(result.session);
        setLiveProtocol(resolveSessionInitialProtocol(result.session, matched));
        setQualityId('origin');
        const startSec = result.session.room.startedAtUnix > 0
          ? Math.max(0, Math.floor(Date.now() / 1000) - result.session.room.startedAtUnix)
          : 0;
        setCurrentTime(startSec);
        void loadRoomFinancials(
          result.session.room.roomId || result.effectiveRoomId,
          () => cancelled || !mountedRef.current,
        );
        if (srsProbeError !== '') {
          setLoadError(srsProbeError);
        }
        if (result.created) {
          push({ tone: 'success', title: '已创建真实直播间', message: `房号 ${result.effectiveRoomId.replace(/^room_/, '')}` });
        }
      } catch (error) {
        if (cancelled) {
          return;
        }
        const matched =
          findSrsStreamForRoom(srsList, {
            roomId: targetRoomId,
            srsApp: 'live',
            srsStream: targetRoomId,
          }) ?? srsList.find((stream) => stream.name === targetRoomId) ?? null;
        setMatchedSrsStream(matched);
        const fallbackSession: LiveRoomSession = {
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
        setSession(fallbackSession);
        setCurrentTime(0);
        void loadRoomFinancials(
          targetRoomId,
          () => cancelled || !mountedRef.current,
        );
        setLoadError(
          [errorText(error, 'BFF 直播接口不可用'), srsProbeError]
            .filter((item) => item !== '')
            .join('；'),
        );
        push({
          tone: 'warning',
          title: '未能连接 bff-web 直播房间',
          message: '已展示真实等待层，请确认 SRS 已推流后点击“重新检测流”。',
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
  }, [
    routeRoomId,
    push,
    selfMicUid,
    selfDisplayName,
    loadRoomFinancials,
    cancelPendingDerived,
  ]);

  // Refresh the real SRS stream status every 10 seconds so viewer counts stay truthful.
  useEffect(() => {
    const room = session?.room;
    if (!room || room.roomId === '') {
      return undefined;
    }
    let cancelled = false;
    const refresh = async (): Promise<void> => {
      try {
        const streams = await fetchSrsActiveStreams();
        if (cancelled) {
          return;
        }
        setSrsStreams(streams);
        setMatchedSrsStream(findSrsStreamForRoom(streams, room) ?? null);
      } catch {
        // Keep the last known stream state on transient SRS probe failures.
      }
    };
    const timer = window.setInterval(() => {
      void refresh();
    }, 10_000);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
    };
  }, [session?.room.roomId, session?.room.srsApp, session?.room.srsStream]);

  // Strategy C: switching protocol away from FLV cancels any pending derived
  // quality auto-switch so stale polling can never hijack the new protocol.
  useEffect(() => {
    if (livePlaybackTarget.effectiveProtocol !== 'flv') {
      cancelPendingDerived();
    } else {
      hlsColdStartRefreshRef.current = '';
    }
  }, [livePlaybackTarget.effectiveProtocol, cancelPendingDerived]);

  // Strategy C HLS cold start: while hls.js only parsed the origin single
  // variant, poll SRS for newly ready derivatives, then refresh the master
  // playlist once so multi-quality becomes available smoothly.
  useEffect(() => {
    if (!session || !isRoomLive || effectiveRoomId === '' || abrMasterHlsUrl === '') {
      return undefined;
    }
    if (livePlaybackTarget.effectiveProtocol !== 'hls') {
      return undefined;
    }
    if (liveHlsLevels.length > 1 || liveAbrStreams.derived.length > 0) {
      return undefined;
    }
    const roomIdentity = session.room;
    let cancelled = false;
    let timer: number | null = null;
    const deadline = Date.now() + LIVE_ABR_DERIVED_POLL_TIMEOUT_MS;
    async function poll(): Promise<void> {
      if (cancelled) {
        return;
      }
      try {
        const streams = await fetchSrsActiveStreams();
        if (cancelled) {
          return;
        }
        setSrsStreams(streams);
        const origin = findSrsStreamForRoom(streams, roomIdentity);
        if (origin) {
          setMatchedSrsStream(origin);
        }
        if (findSrsAbrStreamsForRoom(streams, abrRoomIdentity).derived.length > 0) {
          return;
        }
      } catch {
        // Keep polling until the bounded deadline on transient SRS failures.
      }
      if (!cancelled && Date.now() < deadline) {
        timer = window.setTimeout(() => {
          timer = null;
          void poll();
        }, LIVE_ABR_DERIVED_POLL_INTERVAL_MS);
      }
    }
    timer = window.setTimeout(() => {
      timer = null;
      void poll();
    }, LIVE_ABR_DERIVED_POLL_INTERVAL_MS);
    return () => {
      cancelled = true;
      if (timer !== null) {
        window.clearTimeout(timer);
      }
    };
  }, [
    session,
    isRoomLive,
    effectiveRoomId,
    abrMasterHlsUrl,
    livePlaybackTarget.effectiveProtocol,
    liveHlsLevels.length,
    liveAbrStreams.derived.length,
    abrRoomIdentity,
  ]);

  useEffect(() => {
    if (!session || !isRoomLive) {
      return;
    }
    if (
      !shouldRefreshHlsMaster({
        effectiveProtocol: livePlaybackTarget.effectiveProtocol,
        hlsLevelCount: liveHlsLevels.length,
        hasDerivedStreams: liveAbrStreams.derived.length > 0,
      })
    ) {
      return;
    }
    const signature = liveAbrStreams.derived
      .map((item) => item.quality)
      .join(',');
    if (signature === '' || hlsColdStartRefreshRef.current === signature) {
      return;
    }
    hlsColdStartRefreshRef.current = signature;
    setHlsRefreshNonce((prev) => prev + 1);
  }, [
    session,
    isRoomLive,
    abrMasterHlsUrl,
    livePlaybackTarget.effectiveProtocol,
    liveHlsLevels.length,
    liveAbrStreams.derived,
  ]);

  const liveAbrRenewalEligible = shouldRenewLiveAbr({
    isRoomLive,
    effectiveProtocol: livePlaybackTarget.effectiveProtocol,
    qualityId,
    pendingDerivedQuality,
  });
  const liveAbrRenewQualityRef = useRef<string | undefined>(undefined);
  liveAbrRenewQualityRef.current =
    pendingDerivedQuality ??
    (normalizeLiveDerivedQualityId(qualityId) ||
      (qualityId.trim().toLowerCase() !== 'origin' &&
      !isAutoQualityId(qualityId)
        ? qualityId
        : undefined));
  useEffect(() => {
    if (!session || effectiveRoomId === '' || !liveAbrRenewalEligible) {
      return undefined;
    }
    const timer = window.setInterval(() => {
      void api
        .ensureLiveAbr(effectiveRoomId, liveAbrRenewQualityRef.current)
        .catch(() => undefined);
    }, LIVE_ABR_RENEW_INTERVAL_MS);
    return () => {
      window.clearInterval(timer);
    };
  }, [session, effectiveRoomId, liveAbrRenewalEligible]);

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

  // Live fallback clock when the real stream is offline.
  useEffect(() => {
    if (!session) {
      return undefined;
    }
    const clock = window.setInterval(() => {
      if (!liveVideoSrc) {
        setCurrentTime((prev) => prev + 1);
      }
    }, 1000);
    return () => window.clearInterval(clock);
  }, [session, liveVideoSrc]);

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

  // Attach/detach local and remote video tracks whenever camera/remote video changes.
  useEffect(() => {
    const controller = rtcControllerRef.current;
    if (!controller) {
      return;
    }
    if (rtcSnapshot.cameraEnabled && localVideoRef.current) {
      controller.attachLocalVideo(localVideoRef.current);
    }
    for (const identity of rtcSnapshot.remoteVideoIdentities) {
      const el = remoteVideoRefs.current.get(identity) ?? null;
      if (el) {
        controller.attachRemoteVideo(identity, el);
      }
    }
  }, [rtcSnapshot.cameraEnabled, rtcSnapshot.remoteVideoIdentities]);

  const enterInRoomLinkMic = useCallback(
    async (withCamera = false): Promise<void> => {
      if (!effectiveRoomId || linkMicBusy || inRoomRtcActive) {
        return;
      }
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
        const currentCdnUrl = livePlaybackTarget.url;
        const bridge = createLiveRoomRtcBridge({
          cdnAdapter: {
            currentSource: currentCdnUrl
              ? {
                  url: currentCdnUrl,
                  format: liveProtocol === 'hls' ? 'hls' : 'flv',
                  mode: 'live',
                }
              : null,
            pause: () => {
              setPlaying(false);
            },
            load: () => {
              setPlaying(true);
            },
            play: () => {
              setPlaying(true);
            },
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
    [effectiveRoomId, inRoomRtcActive, linkMicBusy, livePlaybackTarget.url, liveProtocol, push, selfMicUid],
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
  }, [effectiveRoomId, push, selfMicUid]);

  useEffect(() => {
    return () => {
      void rtcBridgeRef.current?.destroy().catch(() => undefined);
      void rtcControllerRef.current?.disconnect().catch(() => undefined);
    };
  }, []);

  const handleApplyLinkMic = useCallback(async (): Promise<void> => {
    if (!effectiveRoomId || linkMicBusy) {
      return;
    }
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
      push({ tone: 'info', title: '连麦申请已提交', message: '等待主播审批，通过后将自动切入低延迟连麦' });
    } catch (error) {
      push({ tone: 'error', title: '申请连麦失败', message: errorText(error, '主播尚未开启连麦') });
    } finally {
      setLinkMicBusy(false);
    }
  }, [effectiveRoomId, enterInRoomLinkMic, linkMicBusy, push, selfMicUid]);

  // Real Centrifugo v5 WebSocket subscription lifecycle for room_chat /
  // room_gift / room_sys.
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
      onStatus: (status) => {
        setWsStatus(status);
      },
      onPublication: (channel, data) => {
        const parsed = parseCentrifugoPublication(channel, data);
        if (!parsed) {
          return;
        }
        if (parsed.kind === 'danmaku') {
          if (!danmakuDedupRef.current.claim(parsed.id)) {
            return;
          }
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
          if (!giftDedupRef.current.claim(parsed.ledgerId)) {
            return;
          }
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
    wsChannels,
    wsToken,
    wsUrl,
  ]);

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

  const handleRetryStream = useCallback(async (): Promise<void> => {
    if (retrying) {
      return;
    }
    cancelPendingDerived();
    hlsColdStartRefreshRef.current = '';
    setHlsRefreshNonce(0);
    setRetrying(true);
    setStreamError(null);
    setLiveProtocol('flv');
    setLiveHlsLevels([]);
    setActiveLiveHlsLevel(null);
    try {
      let srsList: SrsActiveStream[] = [];
      try {
        srsList = await fetchSrsActiveStreams();
      } catch (error) {
        push({
          tone: 'warning',
          title: 'SRS 活跃流探测失败',
          message: errorText(error, 'SRS API 不可用'),
        });
      }
      if (!mountedRef.current) {
        return;
      }
      setSrsStreams(srsList);
      let targetRoomId = routeRoomId;
      if (targetRoomId === '') {
        const activeRoom = pickActiveRoomStream(srsList);
        targetRoomId = activeRoom?.name || session?.room.roomId || '';
      }
      if (targetRoomId === '') {
        setLoadError('当前没有活跃直播流，请先在开播控台创建直播间并推流');
        push({
          tone: 'warning',
          title: '未检测到可进入的直播间',
          message: '请先在开播控台创建直播间并推流',
        });
        return;
      }
      const result = await resolveLiveRoomSession(api, targetRoomId, {
        storage: getSafeStorage(),
      });
      if (!mountedRef.current) {
        return;
      }
      const matched =
        findSrsStreamForRoom(srsList, result.session.room) ??
        (result.session.room.roomId === targetRoomId
          ? srsList.find((stream) => stream.name === targetRoomId) ?? null
          : null);
      setMatchedSrsStream(matched);
      setSession(result.session);
      setLiveProtocol(resolveSessionInitialProtocol(result.session, matched));
      setQualityId('origin');
      void loadRoomFinancials(result.session.room.roomId || result.effectiveRoomId, () => !mountedRef.current);
      setLoadError(null);
      if (matched) {
        push({
          tone: 'success',
          title: '检测到 SRS 活跃推流',
          message: `${matched.app}/${matched.name} · ${Math.round(matched.bitrateKbps)} kbps${matched.width > 0 ? ` · ${matched.width}×${matched.height}` : ''}`,
        });
      } else {
        push({
          tone: 'info',
          title: '暂未检测到 SRS 活跃推流',
          message: `请先推流至 ${rtmpPushUrl} 后再次点击“重新检测流”`,
        });
      }
    } catch (error) {
      if (!mountedRef.current) {
        return;
      }
      setLoadError(errorText(error, '重新检测流失败'));
      push({
        tone: 'error',
        title: '重新检测流失败',
        message: errorText(error),
      });
    } finally {
      if (mountedRef.current) {
        setRetrying(false);
      }
    }
  }, [
    retrying,
    cancelPendingDerived,
    routeRoomId,
    session?.room.roomId,
    rtmpPushUrl,
    push,
    loadRoomFinancials,
  ]);

  const handleStreamError = useCallback(
    (message: string): void => {
      const fallbackHlsUrl = abrMasterHlsUrl || liveSources.hlsUrl;
      if (liveProtocol === 'flv' && fallbackHlsUrl !== '') {
        cancelPendingDerived();
        setLiveProtocol('hls');
        push({
          tone: 'warning',
          title: 'HTTP-FLV 拉流失败，已自动降级至 LL-HLS',
          message: `${message}（LL-HLS 兜底地址：${fallbackHlsUrl}）`,
        });
        return;
      }
      setStreamError(message);
      push({
        tone: 'error',
        title: '直播流播放失败',
        message,
      });
    },
    [liveProtocol, cancelPendingDerived, abrMasterHlsUrl, liveSources.hlsUrl, push],
  );

  const wakeDerivedQuality = (derivedQuality: string): void => {
    const roomId = effectiveRoomId;
    if (roomId === '') {
      return;
    }
    cancelPendingDerived();
    const pending = {
      roomId,
      quality: derivedQuality,
      cancelled: false,
      timer: null as number | null,
      deadline: Date.now() + LIVE_ABR_DERIVED_POLL_TIMEOUT_MS,
    };
    pendingDerivedRef.current = pending;
    setPendingDerivedQuality(derivedQuality);
    void api.ensureLiveAbr(roomId, derivedQuality).catch(() => undefined);

    const scheduleNext = (): void => {
      if (pending.cancelled || pendingDerivedRef.current !== pending) {
        return;
      }
      pending.timer = window.setTimeout(() => {
        pending.timer = null;
        void poll();
      }, LIVE_ABR_DERIVED_POLL_INTERVAL_MS);
    };
    async function poll(): Promise<void> {
      if (pending.cancelled || pendingDerivedRef.current !== pending) {
        return;
      }
      let streams: SrsActiveStream[] | null = null;
      try {
        streams = await fetchSrsActiveStreams();
      } catch {
        streams = null;
      }
      if (pending.cancelled || pendingDerivedRef.current !== pending) {
        return;
      }
      const abrStreams = streams
        ? findSrsAbrStreamsForRoom(streams, abrRoomIdentity)
        : null;
      const ready = abrStreams
        ? abrStreams.derived.some(
            (item) =>
              normalizeLiveDerivedQualityId(item.quality) === derivedQuality,
          )
        : false;
      const timedOut = Date.now() >= pending.deadline;
      const outcome = resolveDerivedPollOutcome({
        ready,
        timedOut,
        hasAbrMaster: abrMasterHlsUrl !== '',
      });
      if (outcome === 'wait') {
        scheduleNext();
        return;
      }
      pendingDerivedRef.current = null;
      setPendingDerivedQuality(null);
      if (outcome === 'switch-flv') {
        const readyStreams = streams ?? [];
        setSrsStreams(readyStreams);
        if (session?.room) {
          const origin = findSrsStreamForRoom(readyStreams, session.room);
          if (origin) {
            setMatchedSrsStream(origin);
          }
        }
        setQualityId(derivedQuality);
        push({
          tone: 'success',
          title: '低延迟 FLV 子流已就绪',
          message: `已自动切换到 ${derivedQuality.toUpperCase()} 低延迟 FLV 子流`,
        });
        return;
      }
      if (outcome === 'fallback-hls') {
        setQualityId(derivedQuality);
        setLiveProtocol('hls');
        push({
          tone: 'warning',
          title: '子流准备超时，已切换 HLS Master',
          message: `${derivedQuality.toUpperCase()} 衍生子流暂未就绪，已回退到 HLS 自动 ABR 主清单`,
        });
        return;
      }
      push({
        tone: 'warning',
        title: '子流准备超时',
        message: `${derivedQuality.toUpperCase()} 衍生子流仍未就绪，已保持当前原画播放`,
      });
    }
    scheduleNext();
  };

  const handleSelectQuality = (id: string): void => {
    const target = liveQualityOptions.find((item) => item.id === id);
      if (!target) {
      push({
        tone: 'error',
        title: '清晰度切换失败',
        message: '目标清晰度不可用，已保持当前清晰度',
      });
      return;
    }
    const currentProtocol = livePlaybackTarget.effectiveProtocol;
    const plan = planLiveQualitySelection({
      qualityId: id,
      effectiveProtocol: currentProtocol,
      activeDerivedQualities,
      abrMasterHlsUrl,
    });

    if (plan.action === 'origin') {
      cancelPendingDerived();
      if (id === qualityId) {
        return;
      }
      setQualityId(id);
      if (liveProtocol !== currentProtocol) {
        setLiveProtocol(currentProtocol);
      }
      push({
        tone: 'success',
        title: '已切换原画',
        message: `${target.label}${target.detail ? ` · ${target.detail}` : ''}`,
      });
      return;
    }

    if (plan.action === 'auto') {
      cancelPendingDerived();
      if (id === qualityId) {
        return;
      }
      setQualityId(id);
      if (abrMasterHlsUrl !== '') {
        setLiveProtocol('hls');
        push({
          tone: 'success',
          title: '已切换自动 ABR (HLS)',
          message: 'hls.js 将根据实时带宽自动升降清晰度',
        });
        return;
      }
      push({
        tone: 'success',
        title: '清晰度已切换',
        message: `${target.label}${target.detail ? ` · ${target.detail}` : ''}`,
      });
      return;
    }

    if (plan.derivedQuality === '') {
      cancelPendingDerived();
      if (id === qualityId) {
        return;
      }
      setQualityId(id);
      push({
        tone: 'success',
        title: '清晰度已切换',
        message: `${target.label}${target.detail ? ` · ${target.detail}` : ''}`,
      });
      return;
    }

    if (plan.action === 'hls-quality') {
      cancelPendingDerived();
      if (id === qualityId) {
        return;
      }
      setQualityId(id);
      if (plan.shouldEnsure && effectiveRoomId !== '') {
        void api
          .ensureLiveAbr(effectiveRoomId, plan.derivedQuality || undefined)
          .catch(() => undefined);
      }
      push({
        tone: 'success',
        title: '清晰度已切换',
        message: `${target.label}${target.detail ? ` · ${target.detail}` : ''}`,
      });
      return;
    }

    if (plan.action === 'flv-derived-ready') {
      cancelPendingDerived();
      if (id === qualityId) {
        return;
      }
      setQualityId(id);
      void api
        .ensureLiveAbr(effectiveRoomId, plan.derivedQuality)
        .catch(() => undefined);
      push({
        tone: 'success',
        title: '已切换低延迟 FLV 子流',
        message: `${target.label}${target.detail ? ` · ${target.detail}` : ''}`,
      });
      return;
    }

    if (plan.waitForDerived) {
      if (
        qualityId !== id &&
        pendingDerivedRef.current?.quality === plan.derivedQuality
      ) {
        void api
          .ensureLiveAbr(effectiveRoomId, plan.derivedQuality)
          .catch(() => undefined);
      } else {
        wakeDerivedQuality(plan.derivedQuality);
      }
      push({
        tone: 'warning',
        title: '清晰度准备中',
        message: '正在按需启动多画质转码，先保持原画播放，就绪后自动切换',
      });
      return;
    }
  };

  const handleHlsLevelsChange = useCallback((levels: HlsLevelInfo[]): void => {
    setLiveHlsLevels(levels);
  }, []);

  const handleActiveLevelChange = useCallback((level: ActiveHlsLevel): void => {
    setActiveLiveHlsLevel(level);
  }, []);

  const handleSelectLine = async (id: string): Promise<void> => {
    if (lineLoading || id === activeLineId) {
      return;
    }
    const target = lines.find((line) => line.id === id);
    if (!target) {
      push({
        tone: 'error',
        title: '线路切换失败',
        message: '目标线路不可用，已保持当前线路',
      });
        return;
      }
      cancelPendingDerived();
      setLineLoading(true);
    try {
      // Refresh signed lines from bff-web for the chosen provider region.
      const raw = await api.enterLiveRoom(effectiveRoomId, {
        region: target.provider,
        isp: 'telecom',
        hevcSupported: qualityId === 'origin',
      });
      if (!raw || !raw.room) {
        throw new Error('BFF 未返回可用签名流');
      }
      const targetProtocol = lineProtocolFor(target);
      setActiveLineId(id);
      setLiveProtocol(targetProtocol);
      if (targetProtocol === 'flv') {
        setLiveHlsLevels([]);
        setActiveLiveHlsLevel(null);
        const normalizedQuality = qualityId.trim().toLowerCase();
        if (
          isAutoQualityId(qualityId) ||
          (normalizedQuality !== 'origin' &&
            !isLiveDerivedQualityReady(activeDerivedQualities, qualityId))
        ) {
          // Auto ABR and not-yet-ready derivatives resolve to HLS; drop back
          // to origin so selecting an FLV line really plays low-latency FLV.
          setQualityId('origin');
        }
      }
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
      push({
        tone: 'error',
        title: '弹幕发送失败',
        message: errorText(error, '请稍后重试'),
      });
      return;
    } finally {
      setSendingDanmaku(false);
    }
    if (messageId !== '') {
      danmakuDedupRef.current.mark(messageId);
    }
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
    if (danmakuEnabled) {
      appendDanmaku(text, color);
    }
    setChatInput('');
  };

  const triggerGiftEffect = (gift: GiftItem): void => {
    const queue = giftQueueRef.current;
    if (!queue) {
      return;
    }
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
  };

  const handleSendGift = async (giftArg?: GiftItem): Promise<void> => {
    const gift = giftArg ?? GIFT_CATALOG.find((item) => item.id === selectedGiftId) ?? GIFT_CATALOG[0];
    if (!gift || sendingGift) {
      return;
    }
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
      push({
        tone: 'error',
        title: '送礼失败',
        message: errorText(error, '请稍后重试'),
      });
      return;
    } finally {
      setSendingGift(false);
    }
    const ledgerId = result.ledgerId;
    const alreadyBroadcast = ledgerId !== '' && giftDedupRef.current.has(ledgerId);
    if (ledgerId !== '') {
      giftDedupRef.current.mark(ledgerId);
    }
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
      triggerGiftEffect(gift);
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
    if (recharging) {
      return;
    }
    setRecharging(true);
    try {
      const raw = await api.rechargeWallet(10000, randomToken('recharge'), {
        guestId: selfMicUid,
      });
      if (!mountedRef.current) {
        return;
      }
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
      if (!mountedRef.current) {
        return;
      }
      push({
        tone: 'error',
        title: '充值失败',
        message: errorText(error, '请稍后重试'),
      });
    } finally {
      if (mountedRef.current) {
        setRecharging(false);
      }
    }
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

  const handleLike = async (): Promise<void> => {
    if (effectiveRoomId === '') {
      return;
    }
    try {
      await api.sendLike(effectiveRoomId, 1, { guestId: selfMicUid });
    } catch (error) {
      push({
        tone: 'error',
        title: '点赞失败',
        message: errorText(error, '请稍后重试'),
      });
    }
  };

  const selectedGift = GIFT_CATALOG.find((item) => item.id === selectedGiftId) ?? GIFT_CATALOG[0];
  const topContributors = [...contributions].sort((left, right) => right.scoreCents - left.scoreCents).slice(0, 3);
  if (loading && !session) {
    return (
      <div className="page live-page live-page-loading">
        <div className="live-loading-card" role="status">
          <Spinner size={26} />
          <div>
            <h1>正在接入直播间</h1>
            <p>
              {routeRoomId === ''
                ? '正在探测 SRS 当前活跃房间流，并同步 bff-web 房间状态…'
                : `正在向 bff-web 请求真实房间 ${routeRoomId} 并探测 SRS 推流状态…`}
            </p>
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
                  <span className="live-meta-item live-anchor-name">主播: {anchorName}</span>
                  <span className="live-meta-item">
                    <Users size={14} aria-hidden="true" />
                    <span className="tabular-nums">{formatCount(viewers)} 在线</span>
                  </span>
                  <span className="live-meta-item tabular-nums">房号: {roomNo}</span>
                  <span
                    className={`live-ws-status is-${wsStatusMeta.tone}`}
                    role="status"
                    aria-live="polite"
                    title="Centrifugo WebSocket 实时互动通道"
                  >
                    <span className="live-ws-dot" aria-hidden="true" />
                    <span>{wsStatusMeta.label}</span>
                  </span>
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
              {inRoomRtcActive ? (
                <button
                  type="button"
                  className="btn btn-sm btn-primary"
                  disabled={linkMicBusy}
                  onClick={() => void leaveInRoomLinkMic()}
                >
                  <PhoneOff size={14} aria-hidden="true" />
                  <span>下麦</span>
                </button>
              ) : session?.room.linkmicEnabled || session?.room.status === 'linkMic' ? (
                <button
                  type="button"
                  className="btn btn-sm btn-primary"
                  disabled={linkMicBusy || linkMicApplyState === 'pending'}
                  onClick={() =>
                    linkMicApplyState === 'approved'
                      ? void enterInRoomLinkMic(false)
                      : void handleApplyLinkMic()
                  }
                >
                  <Mic size={14} aria-hidden="true" />
                  <span>
                    {linkMicApplyState === 'pending'
                      ? '待主播审批…'
                      : linkMicApplyState === 'approved'
                        ? '立即上麦'
                        : '申请连麦'}
                  </span>
                </button>
              ) : null}
              <button
                type="button"
                className="btn btn-sm btn-cyan-outline live-linkmic-entry"
                onClick={() => navigate(buildLinkMicPath(effectiveRoomId))}
              >
                <span>进入连麦测试室</span>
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
              resourceId={session?.source !== 'demo' && effectiveRoomId ? 'live:' + effectiveRoomId : undefined}
              mode="live"
              title={title}
              cover={cover}
              sceneSeed={`${cover.seed}-${effectiveRoomId}`}
              splitScene={false}
              playing={playing}
              onTogglePlay={handleTogglePlay}
              currentTime={currentTime}
              duration={14400}
              onSeek={handleSeek}
              volume={volume}
              muted={muted || inRoomRtcActive}
              onToggleMute={() => setMuted((prev) => !prev)}
              onVolumeChange={(value) => {
                setVolume(value);
                setMuted(value <= 0);
              }}
              playbackRate={1}
              onPlaybackRateChange={() => undefined}
              qualities={liveQualityOptions}
              activeQualityId={qualityId}
              qualityLoading={false}
              onSelectQuality={handleSelectQuality}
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
              pk={livePkOverlay}
              giftBanners={giftBanners}
              giftFullscreen={giftFullscreen}
              effectsEnabled={effectsEnabled}
              onToggleEffects={() => setEffectsEnabled((prev) => !prev)}
              reducedMotion={reducedMotion}
              resumeKey={effectiveRoomId}
              videoSrc={liveVideoSrc}
              streamType={liveStreamType}
              offlineMessage={offlineMessage}
              offlineActionLabel={retrying ? '检测中…' : '重新检测流'}
              onOfflineAction={() => void handleRetryStream()}
              onStreamError={handleStreamError}
              onHlsLevelsChange={handleHlsLevelsChange}
              onActiveLevelChange={handleActiveLevelChange}
              qualityStatusLabel={liveQualityStatus}
              onVideoTimeUpdate={(seconds) => {
                if (Number.isFinite(seconds)) {
                  setCurrentTime(seconds);
                }
              }}
            />

            {inRoomRtcActive ? (
              <div className="live-rtc-overlay" role="region" aria-label="直播间实时音视频连麦">
                <div className="live-rtc-stage-grid">
                  <div className="live-rtc-tile is-local">
                    {rtcSnapshot.cameraEnabled ? (
                      <video
                        ref={localVideoRef}
                        autoPlay
                        muted
                        playsInline
                        className="live-rtc-video"
                      />
                    ) : (
                      <div className="live-rtc-audio-placeholder">
                        <Avatar name={selfDisplayName} hue={uidHue(selfMicUid)} size={54} online />
                        <span>{selfDisplayName}（语音连麦中）</span>
                      </div>
                    )}
                  </div>
                  {rtcSnapshot.remoteVideoIdentities.map((identity) => (
                    <div key={identity} className="live-rtc-tile">
                      <video
                        ref={(el) => {
                          remoteVideoRefs.current.set(identity, el);
                        }}
                        autoPlay
                        playsInline
                        className="live-rtc-video"
                      />
                      <span className="live-rtc-tile-label">{identity}</span>
                    </div>
                  ))}
                </div>
                <div className="live-rtc-bar">
                  <span className="live-rtc-badge">
                    {rtcMode === 'switching-to-rtc' ? '正在 <1s 切入 RTC…' : 'RTC 连麦互通中 · CDN 已静默暂停'}
                  </span>
                  <div className="live-rtc-controls">
                    <button
                      type="button"
                      className="btn btn-secondary btn-sm"
                      onClick={() => void rtcControllerRef.current?.toggleMute()}
                    >
                      {rtcSnapshot.localMuted ? <MicOff size={14} /> : <Mic size={14} />}
                      <span>{rtcSnapshot.localMuted ? '取消静音' : '静音'}</span>
                    </button>
                    <button
                      type="button"
                      className="btn btn-secondary btn-sm"
                      onClick={() =>
                        void rtcControllerRef.current
                          ?.setCameraEnabled(!rtcSnapshot.cameraEnabled)
                          .catch((err) =>
                            push({ tone: 'warning', title: '摄像头切换失败', message: errorText(err, '请检查摄像头权限') }),
                          )
                      }
                    >
                      {rtcSnapshot.cameraEnabled ? <VideoOff size={14} /> : <Video size={14} />}
                      <span>{rtcSnapshot.cameraEnabled ? '关闭摄像头' : '开启摄像头'}</span>
                    </button>
                    <button
                      type="button"
                      className="btn btn-primary btn-sm"
                      disabled={linkMicBusy}
                      onClick={() => void leaveInRoomLinkMic()}
                    >
                      <PhoneOff size={14} />
                      <span>下麦恢复 CDN</span>
                    </button>
                  </div>
                </div>
              </div>
            ) : null}

            <div className="mobile-live-actions" aria-label="移动端快捷互动">
              <button type="button" className="mobile-fab" aria-label="点赞" onClick={() => void handleLike()}>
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
          </div>

          {loadError ? (
            <div className="live-notice" role="status">
              <Info size={14} aria-hidden="true" />
              <span>
                直播接口异常（{loadError}）。当前不伪造直播画面，请确认 SRS 已推流后点击播放器上的“重新检测流”。
              </span>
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
              <button
                type="button"
                className="btn btn-secondary btn-sm"
                onClick={() => void handleRecharge()}
                disabled={recharging}
              >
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
          </div>

          {activeTab === 'chat' ? (
            <div className="side-pane chat-pane" role="tabpanel" aria-label="实时聊天">
              {topContributors.length > 0 ? (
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
              ) : null}

              <div className="chat-list" ref={chatListRef} role="log" aria-live="polite" aria-label="聊天消息">
                {messages.length === 0 ? (
                  <p className="queue-empty chat-empty">暂无实时消息，发送弹幕后将通过后端实时广播</p>
                ) : null}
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
              {contributions.length === 0 ? (
                <p className="queue-empty">暂无贡献记录，送出礼物后将实时上榜</p>
              ) : (
                <ol className="rank-list">
                  {contributions.map((entry, index) => (
                    <li key={entry.uid} className={`rank-row ${entry.uid === selfMicUid ? 'is-self' : ''}`.trim()}>
                      <span className={`rank-index tabular-nums ${index < 3 ? 'is-top' : ''}`.trim()}>
                        {String(index + 1).padStart(2, '0')}
                      </span>
                      <Avatar name={entry.name} hue={entry.hue} size={34} />
                      <span className="rank-name">{entry.name}{entry.uid === selfMicUid ? '（我）' : ''}</span>
                      {entry.uid !== entry.name ? (
                        <span className="rank-uid tabular-nums">{entry.uid}</span>
                      ) : null}
                      <span className="rank-score tabular-nums">{formatCurrency(entry.scoreCents)}</span>
                    </li>
                  ))}
                </ol>
              )}
            </div>
          ) : null}

        </aside>
      </div>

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
