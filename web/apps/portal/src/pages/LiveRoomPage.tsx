import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { ChangeEvent, FormEvent } from 'react';
import {
  BadgeCheck,
  Check,
  CheckCircle,
  Copy,
  FileAudio,
  Gift,
  Headphones,
  Heart,
  Info,
  MessageSquare,
  Mic,
  MicOff,
  PhoneOff,
  Plus,
  Radio,
  Send,
  Share2,
  Smile,
  Users,
  X,
} from 'lucide-react';
import mpegts from 'mpegts.js';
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
  approveApplicant,
  createGiftMessage,
  createInitialRoomState,
  createSeedChat,
  createSeedContributions,
  formatLevelBadge,
  formatMicSlotSummary,
  hydrateRoomUiStateFromBackend,
  ignoreApplicant,
} from '../lib/liveState.ts';
import type { ChatMessage, ContributionEntry, LiveRoomUiState } from '../lib/liveState.ts';
import { api } from '../lib/api.ts';
import {
  normalizeEnterLiveRoomResponse,
  normalizeDanmakuResult,
  normalizeGiftResult,
  normalizeJoinLinkMic,
} from '../lib/adapters.ts';
import { getSafeStorage, resolveLiveRoomSession } from '../lib/sessions.ts';
import {
  fetchSrsActiveStreams,
  findSrsAbrStreamsForRoom,
  findSrsStreamForRoom,
  pickActiveRoomStream,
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
  LinkMicRtcController,
  createIdleLinkMicSnapshot,
} from '../lib/linkMicRtc.ts';
import type {
  LinkMicRtcSnapshot,
} from '../lib/linkMicRtc.ts';
import {
  DedupTracker,
  connectRoomCentrifugo,
  parseCentrifugoPublication,
} from '../lib/centrifugoClient.ts';
import type { CentrifugoConnectionStatus } from '../lib/centrifugoClient.ts';
import { formatCount, formatCurrency, formatGiftPrice, formatTimestamp, maskUidLabel } from '../lib/format.ts';
import { copyToClipboard } from '../utils/clipboard.ts';
import { errorText, providerLabel, randomToken, sleep } from '../utils/misc.ts';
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

const DEMO_CHAT_USERS = ['听风吟', '孤星夜雨', '甜甜猫', '晚风过客', '莫小北', '傲世群雄', '浩翰星海', '日落大道'];
const FALLBACK_COVER: CoverSpec = {
  scene: 'stage',
  hue: 345,
  accent: '#E11D48',
  secondary: '#06B6D4',
  seed: 'live-room-stage',
};

const LINK_MIC_STORAGE_PREFIX = 'media_portal_linkmic:';
const SELF_LINK_MIC_UID = 'guest';
const SELF_DISPLAY_NAME = '夜航星';

interface StoredLinkMicCredential extends JoinLinkMicResult {
  roomId: string;
}

function getSessionStorage(): Storage | null {
  try {
    return typeof window !== 'undefined' ? window.sessionStorage : null;
  } catch {
    return null;
  }
}

function linkMicStorageKey(roomId: string): string {
  return `${LINK_MIC_STORAGE_PREFIX}${roomId}`;
}

function readStoredLinkMicCredential(roomId: string): StoredLinkMicCredential | null {
  const id = roomId.trim();
  const storage = getSessionStorage();
  if (id === '' || !storage) {
    return null;
  }
  try {
    const raw = storage.getItem(linkMicStorageKey(id));
    if (!raw) {
      return null;
    }
    const parsed = JSON.parse(raw) as Partial<StoredLinkMicCredential> | null;
    const livekitRoomName =
      typeof parsed?.livekitRoomName === 'string' ? parsed.livekitRoomName.trim() : '';
    const rtcToken = typeof parsed?.rtcToken === 'string' ? parsed.rtcToken.trim() : '';
    if (livekitRoomName === '' && rtcToken === '') {
      return null;
    }
    return {
      roomId: typeof parsed?.roomId === 'string' && parsed.roomId.trim() !== '' ? parsed.roomId : id,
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
    storage.setItem(linkMicStorageKey(id), JSON.stringify(payload));
  } catch {
    // Session storage errors (private mode / quota) are non-fatal.
  }
}

function removeStoredLinkMicCredential(roomId: string): void {
  const id = roomId.trim();
  const storage = getSessionStorage();
  if (id === '' || !storage) {
    return;
  }
  try {
    storage.removeItem(linkMicStorageKey(id));
  } catch {
    // Session storage errors (private mode / quota) are non-fatal.
  }
}

interface LinkMicAudioInfo {
  available: boolean;
  fileName: string;
  url: string;
}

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

function hydrateLiveStateFromSession(session: LiveRoomSession): LiveRoomUiState {
  if (session.source === 'demo') {
    return createInitialRoomState('林晨', '沐沐');
  }
  return hydrateRoomUiStateFromBackend(
    {
      anchorUid: session.room.anchorUid,
      activeMicUids: session.room.activeMicUids ?? [],
      maxMicSlots: session.room.maxMicSlots,
    },
    {
      selfUid: SELF_LINK_MIC_UID,
      selfName: SELF_DISPLAY_NAME,
    },
  );
}

function seedDanmaku(): DanmakuItem[] {
  return [
    { id: 'dm-seed-1', text: '神仙对决太强了', color: '#F8FAFC' },
    { id: 'dm-seed-2', text: '左边加油冲！', color: '#FDE047' },
    { id: 'dm-seed-3', text: '全员起飞', color: '#22D3EE' },
  ];
}

function uidHue(uid: string): number {
  let hash = 0;
  for (let index = 0; index < uid.length; index += 1) {
    hash = (hash * 31 + uid.charCodeAt(index)) >>> 0;
  }
  return hash % 360;
}

interface PkState {
  homeScore: number;
  awayScore: number;
  countdownSeconds: number;
}

export function LiveRoomPage({ route, navigate, reducedMotion }: LiveRoomPageProps) {
  const routeRoomId = (route.params.roomId ?? '').trim();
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

  const [playing, setPlaying] = useState(true);
  const [muted, setMuted] = useState(false);
  const [volume, setVolume] = useState(0.8);
  const [currentTime, setCurrentTime] = useState(0);
  const [qualityId, setQualityId] = useState('origin');
  const [activeLineId, setActiveLineId] = useState('');
  const [lineLoading, setLineLoading] = useState(false);
  const [danmakuEnabled, setDanmakuEnabled] = useState(true);
  const [effectsEnabled, setEffectsEnabled] = useState(true);
  const [danmakuItems, setDanmakuItems] = useState<DanmakuItem[]>(() => seedDanmaku());
  const danmakuSeq = useRef(10);
  const danmakuDedupRef = useRef(new DedupTracker());
  const giftDedupRef = useRef(new DedupTracker());
  const [wsStatus, setWsStatus] = useState<CentrifugoConnectionStatus>('disconnected');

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
  const [liveState, setLiveState] = useState<LiveRoomUiState>(() => ({ seats: [], applicants: [] }));
  const [followed, setFollowed] = useState(false);
  const [likes, setLikes] = useState(106000);
  const [selectedGiftId, setSelectedGiftId] = useState('heart');
  const [balanceCents, setBalanceCents] = useState(52000);
  const [sendingGift, setSendingGift] = useState(false);

  const [linkMicStep, setLinkMicStep] = useState<'confirm' | 'result' | null>(null);
  const [linkMicBusy, setLinkMicBusy] = useState(false);
  const [linkMicResult, setLinkMicResult] = useState<JoinLinkMicResult | null>(null);
  const [linkMicDegraded, setLinkMicDegraded] = useState(false);
  const [requireApproval, setRequireApproval] = useState(false);
  const [rtcSnapshot, setRtcSnapshot] = useState<LinkMicRtcSnapshot>(() =>
    createIdleLinkMicSnapshot(),
  );
  const [audioInfo, setAudioInfo] = useState<LinkMicAudioInfo | null>(null);

  const chatListRef = useRef<HTMLDivElement | null>(null);
  const mountedRef = useRef(true);
  const rtcControllerRef = useRef<LinkMicRtcController | null>(null);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const requestedRoomId = useMemo(
    () => (session?.requestedRoomId || routeRoomId || DEFAULT_DEMO_ROOM_ID).trim() || DEFAULT_DEMO_ROOM_ID,
    [session?.requestedRoomId, routeRoomId],
  );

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
  const wsToken = session?.ws?.token?.trim() ?? '';
  const wsUrl = session?.ws?.wsUrl?.trim() ?? '';
  const wsChannels = session?.ws?.channels;
  const wsStatusMeta = useMemo(() => {
    if (wsToken === '' || session?.source === 'demo') {
      return {
        tone: 'idle',
        label: session?.source === 'demo' ? '演示互动模式' : '实时互动未连接',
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
  }, [session?.source, wsStatus, wsToken]);

  const streamApp = matchedSrsStream?.app || session?.room.srsApp || 'live';
  const streamName =
    matchedSrsStream?.name || session?.room.srsStream || session?.room.roomId || '';
  const abrMasterHlsUrl = useMemo(
    () => normalizeLiveMasterHlsUrl(session?.abrMasterHlsUrl, effectiveRoomId),
    [session?.abrMasterHlsUrl, effectiveRoomId],
  );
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
        abrMasterHlsUrl,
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
      abrMasterHlsUrl,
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
    if (!session || !isRoomLive) {
      return '';
    }
    return livePlaybackTarget.url;
  }, [session, isRoomLive, livePlaybackTarget.url]);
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

  // LiveKit RTC controller lifecycle: created whenever a real RTC credential
  // is held for this room, and fully torn down on credential change/leave.
  useEffect(() => {
    const credential = linkMicResult;
    if (
      !credential ||
      credential.rtcToken.trim() === '' ||
      credential.livekitRoomName.trim() === ''
    ) {
      setRtcSnapshot(createIdleLinkMicSnapshot());
      return undefined;
    }
    let cancelled = false;
    const controller = new LinkMicRtcController({
      roomName: credential.livekitRoomName,
      token: credential.rtcToken,
      onStateChange: (snapshot) => {
        if (!cancelled) {
          setRtcSnapshot(snapshot);
        }
      },
    });
    rtcControllerRef.current = controller;
    setRtcSnapshot(controller.getSnapshot());
    return () => {
      cancelled = true;
      if (rtcControllerRef.current === controller) {
        rtcControllerRef.current = null;
      }
      void controller.disconnect();
    };
  }, [linkMicResult?.livekitRoomName, linkMicResult?.rtcToken]);

  // Detect the local looped test voice endpoint as soon as a credential exists.
  useEffect(() => {
    if (!linkMicResult) {
      setAudioInfo(null);
      return undefined;
    }
    let cancelled = false;
    const loadInfo = async (): Promise<void> => {
      try {
        const response = await fetch('/media-local-audio/info', {
          headers: { Accept: 'application/json' },
        });
        if (!response.ok) {
          throw new Error(`HTTP ${response.status}`);
        }
        const payload = (await response.json()) as Partial<LinkMicAudioInfo> | null;
        if (cancelled) {
          return;
        }
        setAudioInfo({
          available: payload?.available === true,
          fileName: typeof payload?.fileName === 'string' ? payload.fileName : '',
          url:
            typeof payload?.url === 'string' && payload.url.trim() !== ''
              ? payload.url
              : '/media-local-audio/sample',
        });
      } catch {
        if (!cancelled) {
          setAudioInfo({
            available: false,
            fileName: '',
            url: '/media-local-audio/sample',
          });
        }
      }
    };
    void loadInfo();
    return () => {
      cancelled = true;
    };
  }, [linkMicResult]);

  // Probe SRS active streams, then load / auto-create the real BFF live room.
  useEffect(() => {
    let cancelled = false;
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
    setLinkMicDegraded(false);
    setRequireApproval(false);
    setAudioInfo(null);
    setDanmakuItems(seedDanmaku());
    setMessages(createSeedChat());
    setContributions(createSeedContributions());
    setLiveState({ seats: [], applicants: [] });
    setLinkMicResult(null);
    setLinkMicStep(null);
    setPk({ homeScore: 142800, awayScore: 103400, countdownSeconds: 165 });
    setFollowed(false);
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
        targetRoomId = activeRoom?.name || DEFAULT_DEMO_ROOM_ID;
      }
      const targetDemo = findDemoLiveRoom(targetRoomId);
      const targetHero = findHeroSlideByRoomId(targetRoomId);
      const targetTitle = targetDemo?.title || targetHero?.title;

      try {
        const result = await resolveLiveRoomSession(api, targetRoomId, {
          storage: getSafeStorage(),
          demoTitle: targetTitle,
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
        setLiveState(hydrateLiveStateFromSession(result.session));
        setLiveProtocol(resolveSessionInitialProtocol(result.session, matched));
        setQualityId('origin');
        setLinkMicResult(
          readStoredLinkMicCredential(
            result.session.room.roomId || result.effectiveRoomId,
          ),
        );
        const startSec = result.session.room.startedAtUnix > 0
          ? Math.max(0, Math.floor(Date.now() / 1000) - result.session.room.startedAtUnix)
          : 0;
        setCurrentTime(startSec);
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
            anchorUid: 'anchor_offline',
            title: targetTitle || 'STREAMING 直播房间',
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
        setLiveState(hydrateLiveStateFromSession(fallbackSession));
        setLinkMicResult(readStoredLinkMicCredential(targetRoomId));
        setCurrentTime(0);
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
  }, [routeRoomId, push]);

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
      if (!liveVideoSrc) {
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
  }, [session, playing, liveVideoSrc]);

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

  // Real Centrifugo v5 WebSocket subscription lifecycle for room_chat /
  // room_gift / room_sys. Demo sessions without a real token stay local-only.
  useEffect(() => {
    if (effectiveRoomId === '' || wsToken === '' || session?.source === 'demo') {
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
          const senderName = parsed.senderName || parsed.senderUid || '观众';
          const senderUid = parsed.senderUid || 'anonymous';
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
        if (parsed.kind === 'system' && parsed.text.trim() !== '') {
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
    session?.source,
    wsChannels,
    wsToken,
    wsUrl,
  ]);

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

  const handleRetryStream = useCallback(async (): Promise<void> => {
    if (retrying) {
      return;
    }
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
        targetRoomId = activeRoom?.name || session?.room.roomId || DEFAULT_DEMO_ROOM_ID;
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
      setLiveState(hydrateLiveStateFromSession(result.session));
      setLiveProtocol(resolveSessionInitialProtocol(result.session, matched));
      setQualityId('origin');
      setLinkMicResult(
        readStoredLinkMicCredential(
          result.session.room.roomId || result.effectiveRoomId,
        ),
      );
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
  }, [retrying, routeRoomId, session?.room.roomId, rtmpPushUrl, push]);

  const handleStreamError = useCallback(
    (message: string): void => {
      const fallbackHlsUrl = abrMasterHlsUrl || liveSources.hlsUrl;
      if (liveProtocol === 'flv' && fallbackHlsUrl !== '') {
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
    [liveProtocol, abrMasterHlsUrl, liveSources.hlsUrl, push],
  );

  const handleSelectQuality = (id: string): void => {
    if (id === qualityId) {
      return;
    }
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
    const requestedManual = id !== 'origin' && !isAutoQualityId(id);
    const normalizedId = id.trim().toLowerCase();
    const derivedReady = activeDerivedQualities.some(
      (quality) => quality.trim().toLowerCase() === normalizedId,
    );
    const nextTarget = resolveLivePlaybackTarget({
      qualityId: id,
      liveProtocol: currentProtocol,
      abrMasterHlsUrl,
      baseFlvUrl: activeFlvUrl || liveSources.flvUrl,
      baseHlsUrl: hlsUrl,
      app: streamApp,
      streamName,
      activeDerivedQualities,
      hasMultiQuality: hasMultiLiveQuality,
    });
    if (
      requestedManual &&
      currentProtocol === 'flv' &&
      !derivedReady &&
      abrMasterHlsUrl === ''
    ) {
      push({
        tone: 'warning',
        title: '清晰度准备中',
        message: `${target.label} 子流尚未就绪，已保持当前播放流`,
      });
      return;
    }
    setQualityId(id);
    if (nextTarget.effectiveProtocol !== liveProtocol) {
      setLiveProtocol(nextTarget.effectiveProtocol);
    }
    if (
      requestedManual &&
      currentProtocol === 'flv' &&
      !derivedReady &&
      abrMasterHlsUrl !== ''
    ) {
      push({
        tone: 'warning',
        title: '子流暂未就绪，已切换 HLS Master',
        message: `${target.label} 衍生子流尚未活跃，已通过自动 ABR 主清单播放`,
      });
      return;
    }
    if (isAutoQualityId(id) && abrMasterHlsUrl !== '') {
      push({
        tone: 'success',
        title: '已切换自动 ABR (HLS)',
        message: 'hls.js 将根据实时带宽自动升降清晰度',
      });
      return;
    }
    if (requestedManual && nextTarget.effectiveProtocol === 'flv' && derivedReady) {
      push({
        tone: 'success',
        title: '已切换低延迟 FLV 子流',
        message: `${target.label}${target.detail ? ` · ${target.detail}` : ''}`,
      });
      return;
    }
    push({
      tone: 'success',
      title: '清晰度已切换',
      message: `${target.label}${target.detail ? ` · ${target.detail}` : ''}`,
    });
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
    setLineLoading(true);
    try {
      await sleep(420);
      if (!target) {
        throw new Error('目标线路不可用');
      }
      if (session?.source !== 'demo') {
        // Refresh signed lines from bff-web for the chosen provider region.
        const raw = await api.enterLiveRoom(effectiveRoomId, {
          region: target.provider,
          isp: 'telecom',
          hevcSupported: qualityId === 'origin',
        });
        if (!raw || !raw.room) {
          throw new Error('BFF 未返回可用签名流');
        }
      }
      const targetProtocol = lineProtocolFor(target);
      setActiveLineId(id);
      setLiveProtocol(targetProtocol);
      if (targetProtocol === 'flv' && isAutoQualityId(qualityId)) {
        // Auto ABR resolves to the HLS master playlist; drop back to origin
        // so selecting an FLV line really plays low-latency HTTP-FLV.
        setQualityId('origin');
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
    let degraded = false;
    let messageId = '';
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
      messageId = result.messageId;
    } catch {
      degraded = true;
    } finally {
      setSendingDanmaku(false);
    }
    if (messageId !== '') {
      danmakuDedupRef.current.mark(messageId);
    }
    const message: ChatMessage = {
      id: messageId || `self-chat-${Date.now()}`,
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
    let ledgerId = '';
    try {
      const raw = await api.sendGift(effectiveRoomId, {
        receiverUid: session?.room.anchorUid || 'anchor_demo',
        giftId: gift.id,
        quantity: 1,
        unitPriceCents: gift.priceCents,
        idempotencyKey: randomToken('gift'),
      });
      const result = normalizeGiftResult(raw);
      ledgerId = result.ledgerId;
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
    if (ledgerId !== '') {
      giftDedupRef.current.mark(ledgerId);
    }
    setBalanceCents((prev) => (remaining !== null ? remaining : Math.max(0, prev - gift.priceCents)));
    const giftMessage = createGiftMessage({
      id: ledgerId ? `gift-msg-${ledgerId}` : `gift-msg-${Date.now()}`,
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

  const applyEnteredRoomMicState = (
    rawEnter: Awaited<ReturnType<typeof api.enterLiveRoom>>,
  ): void => {
    const refreshed = normalizeEnterLiveRoomResponse(rawEnter, requestedRoomId);
    if (refreshed.room.roomId === '') {
      return;
    }
    setSession((prev) =>
      prev
        ? {
            ...prev,
            room: {
              ...prev.room,
              activeMicUids: refreshed.room.activeMicUids,
              maxMicSlots: refreshed.room.maxMicSlots,
            },
          }
        : prev,
    );
    setLiveState(
      hydrateRoomUiStateFromBackend(
        {
          anchorUid: refreshed.room.anchorUid,
          activeMicUids: refreshed.room.activeMicUids,
          maxMicSlots: refreshed.room.maxMicSlots,
        },
        { selfUid: SELF_LINK_MIC_UID, selfName: SELF_DISPLAY_NAME },
      ),
    );
  };

  const performJoinLinkMic = async (
    applicantUid: string,
    fromApproval = false,
  ): Promise<void> => {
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
    setLinkMicDegraded(degraded);
    setLinkMicResult(result);
    if (degraded) {
      setLiveState((prev) => {
        if (fromApproval) {
          const approved = approveApplicant(prev, applicantUid);
          if (approved.approved) {
            return approved.state;
          }
        }
        return applyForMic(prev, {
          uid: applicantUid === SELF_LINK_MIC_UID ? 'uid_me' : applicantUid,
          name: applicantUid === SELF_LINK_MIC_UID ? SELF_DISPLAY_NAME : applicantUid,
          level: 24,
          note: '观众申请连麦',
        });
      });
    } else {
      writeStoredLinkMicCredential(effectiveRoomId, result);
      if (session) {
        const optimisticUids = Array.from(
          new Set([...(session.room.activeMicUids ?? []), SELF_LINK_MIC_UID]),
        );
        setLiveState(
          hydrateRoomUiStateFromBackend(
            {
              anchorUid: session.room.anchorUid,
              activeMicUids: optimisticUids,
              maxMicSlots: session.room.maxMicSlots,
            },
            { selfUid: SELF_LINK_MIC_UID, selfName: SELF_DISPLAY_NAME },
          ),
        );
      }
      try {
        const rawEnter = await api.enterLiveRoom(effectiveRoomId);
        applyEnteredRoomMicState(rawEnter);
      } catch {
        // Keep the optimistic hydrated seat when the refresh request fails.
      }
    }
    setLinkMicBusy(false);
    setLinkMicStep('result');
    if (degraded) {
      push({
        tone: 'warning',
        title: '连麦凭证已降级',
        message: 'BFF 不可用，已生成演示 RTC 凭证并加入连麦队列',
      });
    } else {
      push({
        tone: 'success',
        title: 'LiveKit RTC 凭证已签发',
        message: '已获上麦授权，可直接接入语音或用本地语音文件上麦',
      });
    }
  };

  const openLinkMicModal = (): void => {
    if (requireApproval) {
      setLiveState((prev) =>
        applyForMic(prev, {
          uid: SELF_LINK_MIC_UID,
          name: SELF_DISPLAY_NAME,
          level: 24,
          note: '观众申请连麦（待房主审批授权）',
        }),
      );
      setActiveTab('queue');
      setLinkMicStep(null);
      push({
        tone: 'info',
        title: '已提交连麦申请',
        message: '等待房主审批授权后签发 RTC 凭证',
      });
      return;
    }
    setLinkMicDegraded(false);
    setLinkMicStep('confirm');
  };

  const confirmLinkMic = async (): Promise<void> => {
    await performJoinLinkMic(SELF_LINK_MIC_UID, false);
  };

  const handleApproveApplicant = async (uid: string): Promise<void> => {
    if (linkMicBusy) {
      return;
    }
    const applicant = liveState.applicants.find((item) => item.uid === uid);
    if (!applicant) {
      push({ tone: 'error', title: '审批失败', message: '未找到该连麦申请' });
      return;
    }
    await performJoinLinkMic(uid, true);
  };

  const handleRejectApplicant = (uid: string): void => {
    setLiveState((prev) => ignoreApplicant(prev, uid));
    push({ tone: 'info', title: '已拒绝连麦申请' });
  };

  const handleLeaveLinkMic = async (targetUid?: string): Promise<void> => {
    if (linkMicBusy) {
      return;
    }
    setLinkMicBusy(true);
    const controller = rtcControllerRef.current;
    if (controller) {
      // The backend removes the LiveKit participant by identity; make sure a
      // real RTC participant exists before calling leave, otherwise LiveKit
      // returns not_found for seats that were never joined from this tab.
      if (controller.getSnapshot().status !== 'connected') {
        try {
          await controller.connect();
        } catch {
          // Continue with the backend leave request even if RTC pre-connect fails.
        }
      }
    }
    let leaveError: unknown = null;
    try {
      await api.leaveLinkMic(
        effectiveRoomId,
        targetUid ? { targetUid } : {},
      );
    } catch (error) {
      leaveError = error;
    }
    if (controller) {
      try {
        await controller.disconnect();
      } catch {
        // RTC teardown errors must not block the UI refresh.
      }
    }
    removeStoredLinkMicCredential(effectiveRoomId);
    setLinkMicResult(null);
    setLinkMicDegraded(false);
    setLinkMicStep((prev) => (prev === 'result' ? null : prev));
    try {
      const rawEnter = await api.enterLiveRoom(effectiveRoomId);
      applyEnteredRoomMicState(rawEnter);
    } catch {
      // Keep the local state when the refresh request fails.
    }
    setLinkMicBusy(false);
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

  const handleRtcConnect = async (): Promise<void> => {
    const controller = rtcControllerRef.current;
    if (!controller) {
      push({ tone: 'error', title: 'LiveKit 语音不可用', message: '请先获取连麦 RTC 凭证' });
      return;
    }
    try {
      await controller.connect();
      push({ tone: 'success', title: 'LiveKit 语音已接入' });
    } catch (error) {
      push({
        tone: 'error',
        title: 'LiveKit 语音接入失败',
        message: errorText(error),
      });
    }
  };

  const handleRtcPublishFile = async (file: File): Promise<void> => {
    const controller = rtcControllerRef.current;
    if (!controller) {
      push({ tone: 'error', title: 'LiveKit 语音不可用', message: '请先获取连麦 RTC 凭证' });
      return;
    }
    try {
      await controller.publishAudioFile(file, file.name);
      push({
        tone: 'success',
        title: '语音文件已上麦（循环）',
        message: `正在通过 LiveKit 推流：${file.name}`,
      });
    } catch (error) {
      push({
        tone: 'error',
        title: '语音文件上麦失败',
        message: errorText(error),
      });
    }
  };

  const handleRtcFileChange = (event: ChangeEvent<HTMLInputElement>): void => {
    const file = event.target.files?.[0] ?? null;
    event.target.value = '';
    if (!file) {
      return;
    }
    void handleRtcPublishFile(file);
  };

  const handleRtcPublishBotan = async (): Promise<void> => {
    const controller = rtcControllerRef.current;
    if (!controller) {
      push({ tone: 'error', title: 'LiveKit 语音不可用', message: '请先获取连麦 RTC 凭证' });
      return;
    }
    const url = audioInfo?.url || '/media-local-audio/sample';
    const label = audioInfo?.fileName || 'Botan 测试语音';
    try {
      await controller.publishAudioUrl(url, label);
      push({
        tone: 'success',
        title: 'Botan 测试语音已上麦（循环）',
        message: `正在通过 LiveKit 推流：${label}`,
      });
    } catch (error) {
      push({
        tone: 'error',
        title: 'Botan 测试语音上麦失败',
        message: errorText(error),
      });
    }
  };

  const handleRtcToggleMonitor = (): void => {
    const controller = rtcControllerRef.current;
    if (!controller) {
      return;
    }
    controller.setMonitorEnabled(!rtcSnapshot.monitorEnabled);
  };

  const handleRtcUseMicrophone = async (): Promise<void> => {
    const controller = rtcControllerRef.current;
    if (!controller) {
      push({ tone: 'error', title: 'LiveKit 语音不可用', message: '请先获取连麦 RTC 凭证' });
      return;
    }
    try {
      await controller.setMicrophoneEnabled(true);
      push({ tone: 'success', title: '麦克风已上麦' });
    } catch (error) {
      push({
        tone: 'error',
        title: '麦克风上麦失败',
        message: errorText(error),
      });
    }
  };

  const handleRtcToggleMute = async (): Promise<void> => {
    const controller = rtcControllerRef.current;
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

  const handleLike = (): void => {
    setLikes((prev) => prev + 1);
    setPk((prev) => ({ ...prev, homeScore: prev.homeScore + 1 }));
  };

  const selectedGift = GIFT_CATALOG.find((item) => item.id === selectedGiftId) ?? GIFT_CATALOG[0];
  const topContributors = [...contributions].sort((left, right) => right.scoreCents - left.scoreCents).slice(0, 3);
  const pendingApplicants = liveState.applicants.filter((item) => item.status === 'pending');
  const rtcStatusLabel =
    rtcSnapshot.status === 'connected'
      ? '已连接'
      : rtcSnapshot.status === 'connecting'
        ? '连接中'
        : rtcSnapshot.status === 'reconnecting'
          ? '重连中'
          : rtcSnapshot.status === 'error'
            ? '连接异常'
            : rtcSnapshot.status === 'disconnected'
              ? '已断开'
              : '未连接';
  const rtcSourceLabel =
    rtcSnapshot.publishingSource === 'file'
      ? `本地语音文件循环（${rtcSnapshot.publishingLabel || '语音文件'}）`
      : rtcSnapshot.publishingSource === 'microphone'
        ? '麦克风实时采集'
        : '未上麦';

  const renderRtcConsole = (surface: 'modal' | 'queue') => {
    if (!linkMicResult) {
      return null;
    }
    const surfaceLabel = surface === 'modal' ? '结果弹窗' : '连麦队列';
    return (
      <section
        className="linkmic-console"
        aria-label={`LiveKit 连麦语音控制台（${surfaceLabel}）`}
      >
        <div className="linkmic-console-head">
          <strong>
            <Radio size={14} aria-hidden="true" /> LiveKit 实时语音连麦
          </strong>
          <span
            className={`linkmic-rtc-status is-${rtcSnapshot.status}`}
            role="status"
            aria-live="polite"
          >
            LiveKit 状态：{rtcStatusLabel}
          </span>
        </div>
        <div className="linkmic-rtc-meta">
          <span>
            <code>{linkMicResult.livekitRoomName}</code>
          </span>
          <span className="tabular-nums">本地电平 {rtcSnapshot.localLevel}%</span>
          <span className="tabular-nums">远端电平 {rtcSnapshot.remoteLevel}%</span>
          <span>{rtcSourceLabel}</span>
        </div>
        {rtcSnapshot.error ? (
          <p className="linkmic-console-error" role="alert">
            {rtcSnapshot.error}
          </p>
        ) : null}
        <div className="linkmic-members">
          <div className="linkmic-members-title">
            在线连麦成员（{rtcSnapshot.remoteMembers.length}）
          </div>
          {rtcSnapshot.remoteMembers.length === 0 ? (
            <p className="linkmic-members-empty">
              接入后自动订阅并播放 cohost-botan 等远端成员语音。
            </p>
          ) : (
            <ul className="linkmic-member-list">
              {rtcSnapshot.remoteMembers.map((member) => (
                <li key={member.identity} className="linkmic-member-row">
                  <span className="linkmic-member-name">
                    {member.name}
                    {member.speaking ? ' · 发言中' : ''}
                    {member.muted ? ' · 已闭麦' : ''}
                  </span>
                  <span
                    className="linkmic-level-track"
                    role="meter"
                    aria-label={`${member.name} 音量电平`}
                    aria-valuemin={0}
                    aria-valuemax={100}
                    aria-valuenow={member.audioLevel}
                  >
                    <span
                      className="linkmic-level-fill"
                      style={{ width: `${member.audioLevel}%` }}
                    />
                  </span>
                  <span className="linkmic-level-value tabular-nums">
                    {member.audioLevel}%
                  </span>
                </li>
              ))}
            </ul>
          )}
        </div>
        <div className="linkmic-console-actions">
          <button
            type="button"
            className="btn btn-primary btn-sm"
            onClick={() => void handleRtcConnect()}
            disabled={
              rtcSnapshot.status === 'connecting' ||
              rtcSnapshot.status === 'connected' ||
              rtcSnapshot.status === 'reconnecting'
            }
          >
            <Radio size={14} aria-hidden="true" />
            <span>接入 LiveKit 语音</span>
          </button>
          <label className="btn btn-secondary btn-sm linkmic-file-label">
            <FileAudio size={14} aria-hidden="true" />
            <span>选择语音文件上麦（循环）</span>
            <input
              type="file"
              accept="audio/*"
              className="linkmic-file-input"
              aria-label="选择语音文件上麦（循环）"
              onChange={handleRtcFileChange}
            />
          </label>
          {audioInfo?.available ? (
            <button
              type="button"
              className="btn btn-secondary btn-sm"
              onClick={() => void handleRtcPublishBotan()}
            >
              <Headphones size={14} aria-hidden="true" />
              <span>一键用 Botan 测试语音上麦</span>
            </button>
          ) : null}
          <button
            type="button"
            className="btn btn-secondary btn-sm"
            aria-label="本地监听开/关"
            aria-pressed={rtcSnapshot.monitorEnabled}
            onClick={handleRtcToggleMonitor}
          >
            <Headphones size={14} aria-hidden="true" />
            <span>本地监听：{rtcSnapshot.monitorEnabled ? '开' : '关'}</span>
          </button>
          <button
            type="button"
            className="btn btn-secondary btn-sm"
            onClick={() => void handleRtcUseMicrophone()}
          >
            <Mic size={14} aria-hidden="true" />
            <span>麦克风上麦</span>
          </button>
          <button
            type="button"
            className="btn btn-secondary btn-sm"
            onClick={() => void handleRtcToggleMute()}
          >
            {rtcSnapshot.localMuted ? (
              <Mic size={14} aria-hidden="true" />
            ) : (
              <MicOff size={14} aria-hidden="true" />
            )}
            <span>{rtcSnapshot.localMuted ? '开麦' : '闭麦'}</span>
          </button>
          <button
            type="button"
            className="btn btn-danger btn-sm"
            onClick={() => void handleLeaveLinkMic(SELF_LINK_MIC_UID)}
            disabled={linkMicBusy}
          >
            <PhoneOff size={14} aria-hidden="true" />
            <span>下麦并断开</span>
          </button>
        </div>
        {audioInfo && !audioInfo.available ? (
          <p className="linkmic-console-hint">
            未检测到本地 Botan 测试语音文件（/media-local-audio/info 不可用）。
          </p>
        ) : null}
      </section>
    );
  };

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
              duration={14400}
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
                  <Mic size={15} aria-hidden="true" /> 连麦席位（{formatMicSlotSummary(liveState, session?.room.maxMicSlots)}）
                </span>
                <button type="button" className="btn btn-primary btn-sm" onClick={openLinkMicModal}>
                  <Mic size={14} aria-hidden="true" />
                  <span>申请上麦</span>
                </button>
              </div>
              <label className="approval-toggle" htmlFor="live-linkmic-approval-toggle">
                <input
                  id="live-linkmic-approval-toggle"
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
                      {seat.uid === SELF_LINK_MIC_UID ? (
                        <button
                          type="button"
                          className="btn btn-secondary btn-sm seat-leave-btn"
                          disabled={linkMicBusy}
                          onClick={() => void handleLeaveLinkMic(seat.uid)}
                        >
                          下麦
                        </button>
                      ) : null}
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
                        {applicant.status === 'pending' ? (
                          <div className="applicant-actions">
                            <button
                              type="button"
                              className="btn btn-primary btn-sm"
                              disabled={linkMicBusy}
                              onClick={() => void handleApproveApplicant(applicant.uid)}
                            >
                              同意上麦（房主授权）
                            </button>
                            <button
                              type="button"
                              className="btn btn-secondary btn-sm"
                              disabled={linkMicBusy}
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
              </div>
              {linkMicStep !== 'result' ? renderRtcConsole('queue') : null}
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
            <li>确认后立即签发 LiveKit RTC Token，可直接接入低延迟语音（目标 &lt; 500ms）。</li>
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
            <button
              type="button"
              className="btn btn-primary"
              onClick={() => {
                setLinkMicStep(null);
                setActiveTab('queue');
              }}
            >
              <CheckCircle size={15} aria-hidden="true" />
              <span>进入连麦语音控制台</span>
            </button>
          </>
        }
      >
        <div className="linkmic-result">
          <div className="linkmic-success">
            <BadgeCheck size={20} aria-hidden="true" />
            <span>
              {linkMicDegraded
                ? 'BFF 不可用，已生成演示 RTC 凭证（非真实授权）。'
                : '已获上麦授权，LiveKit RTC 凭证已签发，可直接接入语音或用本地语音文件上麦'}
            </span>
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
          {renderRtcConsole('modal')}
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
