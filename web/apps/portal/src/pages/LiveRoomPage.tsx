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
  Square,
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
  resolveLinkMicDisplayName,
  resolveLinkMicGuestId,
  resolveLinkMicStorageKey,
} from '../lib/linkMicRtc.ts';
import type {
  LinkMicAudioProcessingOptions,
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
const DEFAULT_SELF_LINK_MIC_UID = 'guest';

const AUDIO_PROCESSING_OPTIONS: ReadonlyArray<{
  key: keyof LinkMicAudioProcessingOptions;
  label: string;
}> = [
  { key: 'echoCancellation', label: '回声消除 AEC' },
  { key: 'noiseSuppression', label: '降噪 NS' },
  { key: 'autoGainControl', label: '自动增益 AGC' },
];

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

function linkMicStorageKey(
  roomId: string,
  guestId: string = DEFAULT_SELF_LINK_MIC_UID,
): string {
  const key = resolveLinkMicStorageKey(roomId, guestId);
  return key !== '' ? key : `${LINK_MIC_STORAGE_PREFIX}${roomId.trim()}`;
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

function hydrateLiveStateFromSession(
  session: LiveRoomSession,
  selfUid: string,
  selfName: string,
): LiveRoomUiState {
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
      selfUid,
      selfName,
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

  const chatListRef = useRef<HTMLDivElement | null>(null);
  const mountedRef = useRef(true);
  const rtcControllerRef = useRef<LinkMicRtcController | null>(null);
  const originalPlayerMutedRef = useRef<boolean | null>(null);
  const autoMutedForMicRef = useRef(false);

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

  // REQ-2.2: mute the CDN live player while the microphone is actively
  // publishing so speaker output cannot loop back into the microphone.
  const micPublishingActive = rtcSnapshot.publishingSource === 'microphone';
  useEffect(() => {
    if (micPublishingActive) {
      if (!autoMutedForMicRef.current) {
        autoMutedForMicRef.current = true;
        originalPlayerMutedRef.current = muted;
        if (!muted) {
          setMuted(true);
        }
        push({
          tone: 'warning',
          title: '麦克风上麦防回声',
          message: '麦克风上麦中，已自动静音直播画面防回声',
        });
      }
      return;
    }
    if (autoMutedForMicRef.current) {
      autoMutedForMicRef.current = false;
      const originalMuted = originalPlayerMutedRef.current;
      originalPlayerMutedRef.current = null;
      if (typeof originalMuted === 'boolean') {
        setMuted(originalMuted);
      }
    }
  }, [micPublishingActive, muted, push]);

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
        setLiveState(hydrateLiveStateFromSession(result.session, selfMicUid, selfDisplayName));
        setLiveProtocol(resolveSessionInitialProtocol(result.session, matched));
        setQualityId('origin');
        setLinkMicResult(
          readStoredLinkMicCredential(
            result.session.room.roomId || result.effectiveRoomId,
            selfMicUid,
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
        setLiveState(hydrateLiveStateFromSession(fallbackSession, selfMicUid, selfDisplayName));
        setLinkMicResult(readStoredLinkMicCredential(targetRoomId, selfMicUid));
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
  }, [routeRoomId, push, selfMicUid, selfDisplayName]);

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
      setLiveState(hydrateLiveStateFromSession(result.session, selfMicUid, selfDisplayName));
      setLiveProtocol(resolveSessionInitialProtocol(result.session, matched));
      setQualityId('origin');
      setLinkMicResult(
        readStoredLinkMicCredential(
          result.session.room.roomId || result.effectiveRoomId,
          selfMicUid,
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
  }, [retrying, routeRoomId, session?.room.roomId, rtmpPushUrl, push, selfMicUid, selfDisplayName]);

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
      user: selfDisplayName,
      level: 24,
      giftName: gift.name,
      giftCount: 1,
      now: Date.now(),
    });
    giftMessage.color = gift.color;
    giftMessage.isSelf = true;
    setMessages((prev) => appendChatMessage(prev, giftMessage));
    setContributions((prev) =>
      addContribution(prev, { uid: 'uid_me', name: selfDisplayName, amountCents: gift.priceCents, hue: 340 }),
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
        { selfUid: selfMicUid, selfName: selfDisplayName },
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
      const raw = await api.joinLinkMic(effectiveRoomId, { guestId: selfMicUid });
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
          uid: applicantUid === selfMicUid ? 'uid_me' : applicantUid,
          name: applicantUid === selfMicUid ? selfDisplayName : applicantUid,
          level: 24,
          note: '观众申请连麦',
        });
      });
    } else {
      writeStoredLinkMicCredential(effectiveRoomId, result, selfMicUid);
      if (session) {
        const optimisticUids = Array.from(
          new Set([...(session.room.activeMicUids ?? []), selfMicUid]),
        );
        setLiveState(
          hydrateRoomUiStateFromBackend(
            {
              anchorUid: session.room.anchorUid,
              activeMicUids: optimisticUids,
              maxMicSlots: session.room.maxMicSlots,
            },
            { selfUid: selfMicUid, selfName: selfDisplayName },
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
          uid: selfMicUid,
          name: selfDisplayName,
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
    await performJoinLinkMic(selfMicUid, false);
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
      // Gracefully close the client WebRTC connection before calling backend
      // leave so LiveKit does not forcibly abort an open DataChannel. The
      // backend treats already-absent participants (404) as idempotent.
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
      const loopEnabled = controller.getSnapshot().fileLoopEnabled;
      push({
        tone: 'success',
        title: loopEnabled ? '本地音频已上麦（循环播放）' : '本地音频已上麦',
        message: `正在通过 LiveKit 推流：${file.name}`,
      });
    } catch (error) {
      push({
        tone: 'error',
        title: '本地音频上麦失败',
        message: errorText(error),
      });
    }
  };

  const handleRtcStopAudio = async (): Promise<void> => {
    const controller = rtcControllerRef.current;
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

  const handleRtcSetFileLoop = (enabled: boolean): void => {
    const controller = rtcControllerRef.current;
    if (!controller) {
      return;
    }
    controller.setFileLoopEnabled(enabled);
  };

  const handleRtcFileChange = (event: ChangeEvent<HTMLInputElement>): void => {
    const file = event.target.files?.[0] ?? null;
    event.target.value = '';
    if (!file) {
      return;
    }
    void handleRtcPublishFile(file);
  };

  const handleRtcToggleMonitor = (): void => {
    const controller = rtcControllerRef.current;
    if (!controller) {
      return;
    }
    controller.setMonitorEnabled(!rtcSnapshot.monitorEnabled);
  };

  const handleRtcToggleMicrophone = async (): Promise<void> => {
    const controller = rtcControllerRef.current;
    if (!controller) {
      push({ tone: 'error', title: 'LiveKit 语音不可用', message: '请先获取连麦 RTC 凭证' });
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

  const handleRtcSelectDevice = async (deviceId: string): Promise<void> => {
    const controller = rtcControllerRef.current;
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

  const handleRtcToggleAudioProcessing = async (
    key: keyof LinkMicAudioProcessingOptions,
    enabled: boolean,
  ): Promise<void> => {
    const controller = rtcControllerRef.current;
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

  const handleCopyPeerLink = async (): Promise<void> => {
    const peerGuestId = randomToken('guest');
    const origin = typeof window !== 'undefined' ? window.location.origin : '';
    const peerLink = `${origin}/live/${encodeURIComponent(effectiveRoomId)}?micUid=${peerGuestId}`;
    const copied = await copyToClipboard(peerLink);
    push({
      tone: copied ? 'success' : 'error',
      title: copied ? '双人互麦链接已复制' : '复制失败',
      message: copied
        ? '新开标签页粘贴打开并上麦即可实测双端真人互听'
        : peerLink,
    });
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
      ? `${rtcSnapshot.fileLoopEnabled ? '循环播放' : '单次播放'} · 正在推流：${rtcSnapshot.publishingLabel || '本地音频'}`
      : rtcSnapshot.publishingSource === 'microphone'
        ? '麦克风实时采集'
        : '未上麦';
  const selfRtcStateLabel = rtcSnapshot.localMuted
    ? '已闭麦'
    : rtcSnapshot.publishingSource === 'microphone'
      ? '麦克风实时采集'
      : rtcSnapshot.publishingSource === 'file'
        ? '本地音频推流中'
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
          <div className="linkmic-members-title">本端成员</div>
          <ul className="linkmic-member-list">
            <li className="linkmic-member-row is-self" data-linkmic-self="true">
              <span className="linkmic-member-name">
                我 · {selfDisplayName} · {selfRtcStateLabel}
              </span>
              <span
                className="linkmic-level-track"
                role="meter"
                aria-label="本端音量电平"
                aria-valuemin={0}
                aria-valuemax={100}
                aria-valuenow={rtcSnapshot.localLevel}
              >
                <span
                  className="linkmic-level-fill"
                  style={{ width: `${rtcSnapshot.localLevel}%` }}
                />
              </span>
              <span className="linkmic-level-value tabular-nums">
                {rtcSnapshot.localLevel}%
              </span>
            </li>
          </ul>
          <div className="linkmic-members-title">
            远端连麦成员（{rtcSnapshot.remoteMembers.length}）
          </div>
          {rtcSnapshot.remoteMembers.length === 0 ? (
            <p className="linkmic-members-empty">
              接入后自动订阅并播放远端连麦成员语音。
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
        <div className="linkmic-device-row">
          <label className="linkmic-device-field">
            <span>麦克风设备</span>
            <select
              className="linkmic-device-select"
              aria-label="选择麦克风设备"
              value={rtcSnapshot.selectedDeviceId}
              onChange={(event) => void handleRtcSelectDevice(event.target.value)}
            >
              <option value="">系统默认麦克风</option>
              {rtcSnapshot.audioInputDevices.map((device) => (
                <option key={device.deviceId} value={device.deviceId}>
                  {device.label}
                </option>
              ))}
            </select>
          </label>
        </div>
        <div
          className="linkmic-processing-row"
          role="group"
          aria-label="麦克风 3A 音频处理"
        >
          {AUDIO_PROCESSING_OPTIONS.map((option) => (
            <label key={option.key} className="linkmic-processing-toggle">
              <input
                type="checkbox"
                aria-label={option.label}
                checked={rtcSnapshot.audioProcessing[option.key]}
                onChange={(event) =>
                  void handleRtcToggleAudioProcessing(option.key, event.target.checked)
                }
              />
              <span>{option.label}</span>
            </label>
          ))}
        </div>
        {rtcSnapshot.publishingSource === 'microphone' ? (
          <p className="linkmic-console-hint linkmic-monitor-hint">
            麦克风默认关耳返防啸叫，戴耳机可开启本地监听试音
          </p>
        ) : null}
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
            <span>上传本地音频上麦</span>
            <input
              type="file"
              accept="audio/*"
              className="linkmic-file-input"
              aria-label="上传本地音频上麦"
              onChange={handleRtcFileChange}
            />
          </label>
          <label className="linkmic-loop-toggle">
            <input
              type="checkbox"
              aria-label="循环播放本地音频"
              checked={rtcSnapshot.fileLoopEnabled}
              onChange={(event) => handleRtcSetFileLoop(event.target.checked)}
            />
            <span>循环播放</span>
          </label>
          {rtcSnapshot.publishingSource === 'file' ? (
            <button
              type="button"
              className="btn btn-secondary btn-sm"
              onClick={() => void handleRtcStopAudio()}
            >
              <Square size={13} aria-hidden="true" />
              <span>停止音频</span>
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
            aria-pressed={rtcSnapshot.publishingSource === 'microphone'}
            onClick={() => void handleRtcToggleMicrophone()}
          >
            {rtcSnapshot.publishingSource === 'microphone' ? (
              <Square size={13} aria-hidden="true" />
            ) : (
              <Mic size={14} aria-hidden="true" />
            )}
            <span>
              {rtcSnapshot.publishingSource === 'microphone'
                ? '停止麦克风'
                : '麦克风上麦'}
            </span>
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
            className="btn btn-secondary btn-sm"
            onClick={() => void handleCopyPeerLink()}
          >
            <Copy size={14} aria-hidden="true" />
            <span>复制双人互麦链接</span>
          </button>
          <button
            type="button"
            className="btn btn-danger btn-sm"
            onClick={() => void handleLeaveLinkMic(selfMicUid)}
            disabled={linkMicBusy}
          >
            <PhoneOff size={14} aria-hidden="true" />
            <span>下麦并断开</span>
          </button>
        </div>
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
                      {seat.uid === selfMicUid ? (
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
