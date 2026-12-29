import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Gift, Heart, Info, MessageSquare, Share2 } from 'lucide-react';
import type { RouteMatch } from '../lib/routes.ts';
import { buildLinkMicPath } from '../lib/routes.ts';
import type { LiveRoomSession } from '../lib/types.ts';
import { GIFT_CATALOG } from '../lib/catalog.ts';
import type { CoverSpec } from '../lib/catalog.ts';
import {
  findSrsAbrStreamsForRoom,
  srsViewerCount,
} from '../lib/srsStreams.ts';
import type { SrsActiveStream } from '../lib/srsStreams.ts';
import { normalizeLiveMasterHlsUrl, resolveLiveStreamSources } from '../lib/streamUrl.ts';
import {
  buildLiveQualityOptions,
  formatActiveQualityStatus,
  resolveLivePlaybackTarget,
} from '../lib/qualityControl.ts';
import type { ActiveHlsLevel, HlsLevelInfo } from '../lib/qualityControl.ts';
import { resolveLinkMicDisplayName, resolveLinkMicGuestId } from '../lib/linkMicRtc.ts';
import { formatCount, maskUidLabel } from '../lib/format.ts';
import { copyToClipboard } from '../utils/clipboard.ts';
import { errorText } from '../utils/misc.ts';
import { PlayerStage } from '../components/PlayerStage.tsx';
import type { QualityOption } from '../components/PlayerStage.tsx';
import { ToastViewport, useToast } from '../components/Toast.tsx';
import { Spinner } from '../components/ui.tsx';
import {
  FALLBACK_COVER,
  buildFallbackLiveSession,
  buildLiveLines,
  getWsStatusMeta,
  lineProtocolFor,
  probeAndResolveLiveRoom,
  resolveSessionInitialProtocol,
} from '../components/live/liveRoomHelpers.ts';
import { LiveRoomHeader } from '../components/live/LiveRoomHeader.tsx';
import { LiveLinkMicBar } from '../components/live/LiveLinkMicBar.tsx';
import { LiveGiftTray } from '../components/live/LiveGiftTray.tsx';
import { LiveInteractSidebar } from '../components/live/LiveInteractSidebar.tsx';
import { useLiveRoomAbr } from '../components/live/useLiveRoomAbr.ts';
import { useLiveRoomRealtime } from '../components/live/useLiveRoomRealtime.ts';

export interface LiveRoomPageProps {
  route: RouteMatch;
  navigate: (to: string, options?: { replace?: boolean }) => void;
  reducedMotion: boolean;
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
  const [danmakuEnabled, setDanmakuEnabled] = useState(true);
  const [effectsEnabled, setEffectsEnabled] = useState(true);
  const [activeTab, setActiveTab] = useState<'chat' | 'rank'>('chat');
  const [followed, setFollowed] = useState(false);

  const chatListRef = useRef<HTMLDivElement | null>(null);
  const mountedRef = useRef(true);
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const requestedRoomId = useMemo(
    () => (session?.requestedRoomId || routeRoomId || session?.room.roomId || '').trim(),
    [session?.requestedRoomId, routeRoomId, session?.room.roomId],
  );
  const title = useMemo(() => {
    const roomTitle = session?.room.title?.trim() ?? '';
    return roomTitle !== '' ? roomTitle : session?.room.roomId || 'STREAMING 直播间';
  }, [session?.room.roomId, session?.room.title]);
  const anchorName = (session?.room.anchorUid ?? '').trim();
  const viewers = srsViewerCount(matchedSrsStream);
  const cover: CoverSpec = {
    ...FALLBACK_COVER,
    seed: requestedRoomId || session?.room.roomId || 'live-room',
  };
  const effectiveRoomId = session?.room.roomId || requestedRoomId;
  const roomNo = effectiveRoomId.replace(/^room_/, '');
  const watermarkText = `UID ${maskUidLabel(selfMicUid)}`;
  const watermarkConfig = useMemo(
    () => ({ displayText: watermarkText, opacity: 0.22, fontSizePx: 16, driftIntervalMs: 4000 }),
    [watermarkText],
  );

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

  const lines = useMemo(
    () => buildLiveLines(session, streamApp, streamName, liveSources),
    [session, streamApp, streamName, liveSources],
  );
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

  const abrPlaceholderTarget = useMemo(
    () =>
      resolveLivePlaybackTarget({
        qualityId,
        liveProtocol,
        abrMasterHlsUrl,
        baseFlvUrl: activeFlvUrl || liveSources.flvUrl,
        baseHlsUrl: liveSources.hlsUrl,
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
      liveSources.hlsUrl,
      liveSources.flvUrl,
      liveProtocol,
      qualityId,
      streamApp,
      streamName,
    ],
  );

  const abr = useLiveRoomAbr({
    session,
    effectiveRoomId,
    isRoomLive,
    abrMasterHlsUrl,
    abrRoomIdentity,
    liveAbrStreams,
    activeDerivedQualities,
    liveQualityOptions,
    liveSources,
    lines,
    activeLineId,
    setActiveLineId,
    qualityId,
    setQualityId,
    liveProtocol,
    setLiveProtocol,
    effectiveProtocol: abrPlaceholderTarget.effectiveProtocol,
    liveHlsLevels,
    setLiveHlsLevels,
    setActiveLiveHlsLevel,
    setSrsStreams,
    setMatchedSrsStream,
    setStreamError,
    push,
  });

  const playbackAbrMasterHlsUrl = useMemo(() => {
    if (abrMasterHlsUrl === '' || abr.hlsRefreshNonce <= 0) {
      return abrMasterHlsUrl;
    }
    const separator = abrMasterHlsUrl.includes('?') ? '&' : '?';
    return `${abrMasterHlsUrl}${separator}abr_refresh=${abr.hlsRefreshNonce}`;
  }, [abrMasterHlsUrl, abr.hlsRefreshNonce]);

  const livePlaybackTarget = useMemo(
    () =>
      resolveLivePlaybackTarget({
        qualityId,
        liveProtocol,
        abrMasterHlsUrl: playbackAbrMasterHlsUrl,
        baseFlvUrl: activeFlvUrl || liveSources.flvUrl,
        baseHlsUrl: liveSources.hlsUrl,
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
      liveSources.hlsUrl,
      liveSources.flvUrl,
      liveProtocol,
      qualityId,
      streamApp,
      streamName,
    ],
  );

  const realtime = useLiveRoomRealtime({
    session,
    setSession,
    effectiveRoomId,
    selfMicUid,
    selfDisplayName,
    reducedMotion,
    effectsEnabled,
    danmakuEnabled,
    liveProtocol,
    currentCdnUrl: livePlaybackTarget.url,
    setPlaying,
    mountedRef,
    push,
  });

  const liveVideoSrc = useMemo(() => {
    if (!session || !isRoomLive || realtime.inRoomRtcActive) {
      return '';
    }
    return livePlaybackTarget.url;
  }, [session, isRoomLive, realtime.inRoomRtcActive, livePlaybackTarget.url]);
  const liveStreamType: 'flv' | 'hls' | 'mp4' | undefined =
    liveVideoSrc === '' ? undefined : livePlaybackTarget.streamType;

  useEffect(() => {
    if (!session || !isRoomLive || liveVideoSrc === '') return;
    if (livePlaybackTarget.effectiveProtocol !== liveProtocol) {
      setLiveProtocol(livePlaybackTarget.effectiveProtocol);
    }
  }, [session, isRoomLive, liveVideoSrc, livePlaybackTarget.effectiveProtocol, liveProtocol]);

  useEffect(() => {
    if (!session || !isRoomLive || lines.length === 0) return;
    const effective = livePlaybackTarget.effectiveProtocol;
    const current = lines.find((line) => line.id === activeLineId) ?? null;
    if (current && lineProtocolFor(current) === effective) return;
    const sameProvider = current
      ? lines.find(
          (line) =>
            lineProtocolFor(line) === effective && line.provider === current.provider,
        )
      : undefined;
    const target = sameProvider ?? lines.find((line) => lineProtocolFor(line) === effective);
    if (target && target.id !== activeLineId) setActiveLineId(target.id);
  }, [session, isRoomLive, lines, activeLineId, livePlaybackTarget.effectiveProtocol]);

  useEffect(() => {
    if (liveStreamType !== 'hls') setActiveLiveHlsLevel(null);
  }, [liveStreamType]);

  const liveQualityStatus = useMemo(() => {
    if (!session || !isRoomLive || liveVideoSrc === '') return '';
    if (qualityId === 'origin' && !activeLiveHlsLevel) return '';
    return formatActiveQualityStatus({
      activeQualityId: qualityId,
      activeLevel: livePlaybackTarget.effectiveProtocol === 'hls' ? activeLiveHlsLevel : null,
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
    if (!session) return null;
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
    abr.resetAbrState();
    realtime.resetRealtimeState();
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
    setFollowed(false);
    setPlaying(true);
    setActiveTab('chat');

    void (async () => {
      const outcome = await probeAndResolveLiveRoom({ routeRoomId });
      if (cancelled) return;
      setSrsStreams(outcome.srsList);
      if (outcome.targetRoomId === '') {
        setLoadError(
          [outcome.srsProbeError, '当前没有活跃直播流，请先在开播控台创建直播间并推流']
            .filter((item) => item !== '')
            .join('；'),
        );
        setLoading(false);
        return;
      }
      setMatchedSrsStream(outcome.matched);
      if (outcome.resolved) {
        const result = outcome.resolved;
        setSession(result.session);
        setLiveProtocol(resolveSessionInitialProtocol(result.session, outcome.matched));
        setQualityId('origin');
        const startSec =
          result.session.room.startedAtUnix > 0
            ? Math.max(0, Math.floor(Date.now() / 1000) - result.session.room.startedAtUnix)
            : 0;
        setCurrentTime(startSec);
        void realtime.loadRoomFinancials(
          result.session.room.roomId || result.effectiveRoomId,
          () => cancelled || !mountedRef.current,
        );
        if (outcome.srsProbeError !== '') setLoadError(outcome.srsProbeError);
        if (result.created) {
          push({
            tone: 'success',
            title: '已创建真实直播间',
            message: `房号 ${result.effectiveRoomId.replace(/^room_/, '')}`,
          });
        }
      } else {
        setSession(buildFallbackLiveSession(outcome.targetRoomId, outcome.matched));
        setCurrentTime(0);
        void realtime.loadRoomFinancials(
          outcome.targetRoomId,
          () => cancelled || !mountedRef.current,
        );
        setLoadError(
          [errorText(outcome.resolveError, 'BFF 直播接口不可用'), outcome.srsProbeError]
            .filter((item) => item !== '')
            .join('；'),
        );
        push({
          tone: 'warning',
          title: '未能连接 bff-web 直播房间',
          message: '已展示真实等待层，请确认 SRS 已推流后点击“重新检测流”。',
        });
      }
      if (!cancelled) setLoading(false);
    })();

    return () => {
      cancelled = true;
    };
  }, [routeRoomId, push, abr.resetAbrState, realtime.resetRealtimeState, realtime.loadRoomFinancials]);

  useEffect(() => {
    if (!session) return undefined;
    const clock = window.setInterval(() => {
      if (!liveVideoSrc) setCurrentTime((prev) => prev + 1);
    }, 1000);
    return () => window.clearInterval(clock);
  }, [session, liveVideoSrc]);

  useEffect(() => {
    if (activeTab !== 'chat') return;
    const node = chatListRef.current;
    if (node) node.scrollTop = node.scrollHeight;
  }, [realtime.messages, activeTab]);

  const handleRetryStream = useCallback(async (): Promise<void> => {
    if (retrying) return;
    abr.resetAbrState();
    setRetrying(true);
    setStreamError(null);
    setLiveProtocol('flv');
    setLiveHlsLevels([]);
    setActiveLiveHlsLevel(null);
    try {
      const outcome = await probeAndResolveLiveRoom({
        routeRoomId,
        fallbackRoomId: session?.room.roomId,
      });
      if (!mountedRef.current) return;
      if (outcome.srsProbeError !== '') {
        push({
          tone: 'warning',
          title: 'SRS 活跃流探测失败',
          message: outcome.srsProbeError,
        });
      }
      setSrsStreams(outcome.srsList);
      if (outcome.targetRoomId === '') {
        setLoadError('当前没有活跃直播流，请先在开播控台创建直播间并推流');
        push({
          tone: 'warning',
          title: '未检测到可进入的直播间',
          message: '请先在开播控台创建直播间并推流',
        });
        return;
      }
      if (!outcome.resolved) {
        throw outcome.resolveError ?? new Error('重新检测流失败');
      }
      const result = outcome.resolved;
      const matched = outcome.matched;
      setMatchedSrsStream(matched);
      setSession(result.session);
      setLiveProtocol(resolveSessionInitialProtocol(result.session, matched));
      setQualityId('origin');
      void realtime.loadRoomFinancials(
        result.session.room.roomId || result.effectiveRoomId,
        () => !mountedRef.current,
      );
      setLoadError(null);
      push(
        matched
          ? {
              tone: 'success',
              title: '检测到 SRS 活跃推流',
              message: `${matched.app}/${matched.name} · ${Math.round(matched.bitrateKbps)} kbps${matched.width > 0 ? ` · ${matched.width}×${matched.height}` : ''}`,
            }
          : {
              tone: 'info',
              title: '暂未检测到 SRS 活跃推流',
              message: `请先推流至 ${rtmpPushUrl} 后再次点击“重新检测流”`,
            },
      );
    } catch (error) {
      if (!mountedRef.current) return;
      setLoadError(errorText(error, '重新检测流失败'));
      push({ tone: 'error', title: '重新检测流失败', message: errorText(error) });
    } finally {
      if (mountedRef.current) setRetrying(false);
    }
  }, [retrying, abr.resetAbrState, routeRoomId, session?.room.roomId, rtmpPushUrl, push, realtime.loadRoomFinancials]);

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

  const wsStatusMeta = useMemo(
    () => getWsStatusMeta(realtime.wsToken, realtime.wsStatus),
    [realtime.wsToken, realtime.wsStatus],
  );
  const selectedGift =
    GIFT_CATALOG.find((item) => item.id === realtime.selectedGiftId) ?? GIFT_CATALOG[0];
  const topContributors = [...realtime.contributions]
    .sort((left, right) => right.scoreCents - left.scoreCents)
    .slice(0, 3);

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
          <LiveRoomHeader
            title={title}
            anchorName={anchorName}
            viewers={viewers}
            roomNo={roomNo}
            wsStatusMeta={wsStatusMeta}
            followed={followed}
            onFollow={handleFollow}
            onShare={() => void handleShare()}
            inRoomRtcActive={realtime.inRoomRtcActive}
            linkMicAvailable={Boolean(
              session?.room.linkmicEnabled || session?.room.status === 'linkMic',
            )}
            linkMicBusy={realtime.linkMicBusy}
            linkMicApplyState={realtime.linkMicApplyState}
            onApplyOrJoinLinkMic={() =>
              realtime.linkMicApplyState === 'approved'
                ? void realtime.enterInRoomLinkMic(false)
                : void realtime.handleApplyLinkMic()
            }
            onLeaveLinkMic={() => void realtime.leaveInRoomLinkMic()}
            onOpenLinkMicStudio={() => navigate(buildLinkMicPath(effectiveRoomId))}
            onBackToLiveHall={() => navigate('/live')}
          />

          <div className="live-player-wrap">
            <PlayerStage
              resourceId={
                session?.source !== 'demo' && effectiveRoomId
                  ? `live:${effectiveRoomId}`
                  : undefined
              }
              mode="live"
              title={title}
              cover={cover}
              sceneSeed={`${cover.seed}-${effectiveRoomId}`}
              splitScene={false}
              playing={playing}
              onTogglePlay={() => setPlaying((prev) => !prev)}
              currentTime={currentTime}
              duration={14400}
              onSeek={(seconds) =>
                setCurrentTime((prev) => Math.max(0, Math.min(14400, seconds ?? prev)))
              }
              volume={volume}
              muted={muted || realtime.inRoomRtcActive}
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
              onSelectQuality={abr.handleSelectQuality}
              lines={lines}
              activeLineId={activeLineId}
              lineLoading={abr.lineLoading}
              onSelectLine={(id) => void abr.handleSelectLine(id)}
              danmakuEnabled={danmakuEnabled}
              onToggleDanmaku={() => setDanmakuEnabled((prev) => !prev)}
              danmakuItems={realtime.danmakuItems}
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
              pk={realtime.livePkOverlay}
              giftBanners={realtime.giftBanners}
              giftFullscreen={realtime.giftFullscreen}
              effectsEnabled={effectsEnabled}
              onToggleEffects={() => setEffectsEnabled((prev) => !prev)}
              reducedMotion={reducedMotion}
              resumeKey={effectiveRoomId}
              videoSrc={liveVideoSrc}
              streamType={liveStreamType}
              offlineMessage={offlineMessage}
              offlineActionLabel={retrying ? '检测中…' : '重新检测流'}
              onOfflineAction={() => void handleRetryStream()}
              onStreamError={abr.handleStreamError}
              onHlsLevelsChange={abr.handleHlsLevelsChange}
              onActiveLevelChange={abr.handleActiveLevelChange}
              qualityStatusLabel={liveQualityStatus}
              onVideoTimeUpdate={(seconds) => {
                if (Number.isFinite(seconds)) setCurrentTime(seconds);
              }}
            />

            {realtime.inRoomRtcActive ? (
              <LiveLinkMicBar
                rtcMode={realtime.rtcMode}
                rtcSnapshot={realtime.rtcSnapshot}
                selfDisplayName={selfDisplayName}
                selfMicUid={selfMicUid}
                linkMicBusy={realtime.linkMicBusy}
                localVideoRef={realtime.localVideoRef}
                remoteVideoRefs={realtime.remoteVideoRefs}
                onToggleMute={() => void realtime.rtcControllerRef.current?.toggleMute()}
                onToggleCamera={() =>
                  void realtime.rtcControllerRef.current
                    ?.setCameraEnabled(!realtime.rtcSnapshot.cameraEnabled)
                    .catch((err) =>
                      push({
                        tone: 'warning',
                        title: '摄像头切换失败',
                        message: errorText(err, '请检查摄像头权限'),
                      }),
                    )
                }
                onLeave={() => void realtime.leaveInRoomLinkMic()}
              />
            ) : null}

            <div className="mobile-live-actions" aria-label="移动端快捷互动">
              <button
                type="button"
                className="mobile-fab"
                aria-label="点赞"
                onClick={() => void realtime.handleLike()}
              >
                <Heart size={20} aria-hidden="true" />
                <span className="mobile-fab-count tabular-nums">
                  {formatCount(realtime.likes)}
                </span>
              </button>
              <button
                type="button"
                className="mobile-fab mobile-fab-accent"
                aria-label="发送心动礼物"
                onClick={() => void realtime.handleSendGift(GIFT_CATALOG[0])}
                disabled={realtime.sendingGift}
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
              <button
                type="button"
                className="mobile-fab"
                aria-label="分享直播间"
                onClick={() => void handleShare()}
              >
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

          <LiveGiftTray
            selectedGiftId={realtime.selectedGiftId}
            selectedGift={selectedGift}
            balanceCents={realtime.balanceCents}
            recharging={realtime.recharging}
            sendingGift={realtime.sendingGift}
            onSelectGift={realtime.setSelectedGiftId}
            onRecharge={() => void realtime.handleRecharge()}
            onSendGift={() => void realtime.handleSendGift()}
          />
        </section>

        <LiveInteractSidebar
          activeTab={activeTab}
          onChangeTab={setActiveTab}
          topContributors={topContributors}
          contributions={realtime.contributions}
          messages={realtime.messages}
          chatListRef={chatListRef}
          chatInput={realtime.chatInput}
          onChangeChatInput={realtime.setChatInput}
          colorIndex={realtime.colorIndex}
          onCycleColor={() => realtime.setColorIndex((prev) => prev + 1)}
          sendingDanmaku={realtime.sendingDanmaku}
          onSubmitDanmaku={(event) => void realtime.handleSendDanmaku(event)}
          selfMicUid={selfMicUid}
        />
      </div>

      <ToastViewport toasts={toasts} onDismiss={dismiss} />
    </div>
  );
}
