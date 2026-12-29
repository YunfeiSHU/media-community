import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { MouseEvent } from 'react';
import type { RouteMatch } from '../lib/routes.ts';
import { buildVodPath } from '../lib/routes.ts';
import type { VodPlaybackSession, WatchHistoryItem } from '../lib/types.ts';
import type { VodDisplayModel } from '../lib/sessions.ts';
import {
  episodeDurationFor,
  episodeTitleFor,
  resolveVodDisplay,
  resolveVodSession,
} from '../lib/sessions.ts';
import { getEpisodeTitle, mergeVodCards } from '../lib/catalog.ts';
import type { VodCardModel } from '../lib/catalog.ts';
import { api } from '../lib/api.ts';
import {
  normalizeListVodVideos,
  normalizeVodPlayback,
} from '../lib/adapters.ts';
import { formatDuration, maskUidLabel } from '../lib/format.ts';
import {
  resolveMinioAssetUrl,
  resolveVodDashUrl,
  resolveVodHlsUrl,
  selectFirstReadyVodVideo,
} from '../lib/streamUrl.ts';
import {
  buildVodQualityOptions,
  formatActiveQualityStatus,
  isAutoQualityId,
  pickDefaultQualityId,
  resolveProfileForQuality,
  resolveVariantPlaylistUrl,
} from '../lib/qualityControl.ts';
import type { ActiveHlsLevel, HlsLevelInfo } from '../lib/qualityControl.ts';
import { probeHevcHardwareSupport } from '@media/player-sdk';
import type { HevcProbeResult } from '@media/player-sdk';
import Hls from 'hls.js';
import { PlayerStage } from '../components/PlayerStage.tsx';
import type { QualityOption } from '../components/PlayerStage.tsx';
import { ToastViewport, useToast } from '../components/Toast.tsx';
import {
  VodEmptyState,
  VodInfoSection,
  VodLoadingState,
  VodSidePanel,
  detectPlaybackCapabilities,
  loadBackendWatchHistoryItem,
} from '../components/vod/VodPlayerPanels.tsx';
import {
  VOD_SUBTITLES,
  buildVodLineOptions,
  useVodWatchHistoryReporter,
} from '../components/vod/vodPlayerHelpers.ts';
import { copyToClipboard } from '../utils/clipboard.ts';
import { errorText, sleep } from '../utils/misc.ts';
import type { HlsClearKeyDrmConfig } from '../utils/hlsQualitySwitch.ts';
import { selectVodPlaybackSource } from '../utils/vodPlaybackProtocol.ts';
import { resolveResumePosition } from '../lib/watchHistory.ts';

export interface VodPlayerPageProps {
  route: RouteMatch;
  navigate: (to: string, options?: { replace?: boolean }) => void;
  reducedMotion: boolean;
}

export function VodPlayerPage({ route, navigate, reducedMotion }: VodPlayerPageProps) {
  const routeVideoId = (route.params.videoId ?? '').trim();
  const { toasts, push, dismiss } = useToast();

  const [videoId, setVideoId] = useState(routeVideoId);
  const [session, setSession] = useState<VodPlaybackSession | null>(null);
  const [display, setDisplay] = useState<VodDisplayModel | null>(null);
  const [relatedVideos, setRelatedVideos] = useState<VodCardModel[]>([]);
  const [loading, setLoading] = useState(true);
  const [noVodData, setNoVodData] = useState(false);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [hevcProbe, setHevcProbe] = useState<HevcProbeResult | null>(null);

  const [episode, setEpisode] = useState(1);
  const [playing, setPlaying] = useState(true);
  const [muted, setMuted] = useState(false);
  const [volume, setVolume] = useState(0.85);
  const [currentTime, setCurrentTime] = useState(0);
  const [playbackRate, setPlaybackRate] = useState(1.25);
  const [subtitleIndex, setSubtitleIndex] = useState(0);
  const [qualityId, setQualityId] = useState('auto');
  const [hlsLevels, setHlsLevels] = useState<HlsLevelInfo[]>([]);
  const [activeHlsLevel, setActiveHlsLevel] = useState<ActiveHlsLevel | null>(null);
  const [activeLineId, setActiveLineId] = useState('');
  const [lineLoading, setLineLoading] = useState(false);
  const [danmakuEnabled, setDanmakuEnabled] = useState(true);
  const [liked, setLiked] = useState(false);
  const [likes, setLikes] = useState(84000);
  const [favorited, setFavorited] = useState(false);
  const [mediaDuration, setMediaDuration] = useState<number | null>(null);
  const [resumePositionSec, setResumePositionSec] = useState(0);

  const mountedRef = useRef(true);
  const qualityManuallySelectedRef = useRef(false);
  const resumeToastKeyRef = useRef('');
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const fallbackDuration = useMemo(() => {
    if (!display) return 0;
    return episodeDurationFor(display, episode);
  }, [display, episode]);

  const minioHlsUrl = useMemo(
    () => (session ? resolveVodHlsUrl(session.video, session.hlsLines) : ''),
    [session],
  );
  const minioDashUrl = useMemo(
    () => (session ? resolveVodDashUrl(session.video, session.dashLines) : ''),
    [session],
  );
  const playbackCapabilities = useMemo(() => detectPlaybackCapabilities(), []);
  const playbackSource = useMemo(
    () =>
      selectVodPlaybackSource({
        dashUrl: minioDashUrl,
        hlsUrl: minioHlsUrl,
        shakaSupported: playbackCapabilities.shakaSupported,
        preferNativeHls: playbackCapabilities.preferNativeHls,
      }),
    [minioDashUrl, minioHlsUrl, playbackCapabilities],
  );
  const videoSrc = playbackSource.url;
  const spriteUrl = useMemo(
    () => resolveMinioAssetUrl(session?.video?.spriteUrl ?? ''),
    [session?.video?.spriteUrl],
  );
  const duration = videoSrc && mediaDuration !== null ? mediaDuration : fallbackDuration;

  const { reportWatchProgress, reportWatchProgressRef } = useVodWatchHistoryReporter({
    snapshot: {
      videoId,
      episode,
      currentTime,
      duration,
      title: display?.title ?? '',
      coverPath: display?.backendVideo?.coverUrl ?? session?.video?.coverUrl ?? '',
      ready: Boolean(videoId && display && session),
    },
    playing,
  });

  const announceResume = useCallback(
    (seconds: number, key: string) => {
      if (!(seconds > 0) || resumeToastKeyRef.current === key) return;
      resumeToastKeyRef.current = key;
      push({
        tone: 'info',
        title: `已从上次观看位置 ${formatDuration(seconds)} 继续播放`,
      });
    },
    [push],
  );

  // Load VOD playback session. `/vod` without an id picks the first READY asset.
  useEffect(() => {
    let cancelled = false;
    reportWatchProgressRef.current();
    setLoading(true);
    setNoVodData(false);
    setLoadError(null);
    setSession(null);
    setDisplay(null);
    setVideoId(routeVideoId);
    setPlaying(true);
    setCurrentTime(0);
    setMediaDuration(null);
    setResumePositionSec(0);
    resumeToastKeyRef.current = '';
    setQualityId('auto');
    setHlsLevels([]);
    setActiveHlsLevel(null);
    qualityManuallySelectedRef.current = false;
    setActiveLineId('');
    setLineLoading(false);
    setSubtitleIndex(0);
    setLiked(false);
    setFavorited(false);
    setLikes(84000);

    void (async () => {
      let targetVideoId = routeVideoId;
      let readyCatalog: VodCardModel[] = [];
      try {
        const rawList = await api.listVodVideos({ page: 1, pageSize: 100, onlyReady: true });
        if (cancelled) return;
        const videos = normalizeListVodVideos(rawList).videos;
        readyCatalog = mergeVodCards(
          videos.filter((video) => video.status === 'ready'),
          [],
        );
        if (targetVideoId === '') {
          targetVideoId = selectFirstReadyVodVideo(videos)?.videoId.trim() ?? '';
        }
      } catch (error) {
        if (cancelled) return;
        if (targetVideoId === '') {
          setNoVodData(true);
          setLoadError(errorText(error, 'BFF 点播媒资接口不可用'));
          setLoading(false);
          return;
        }
      }
      if (targetVideoId === '') {
        if (!cancelled) {
          setNoVodData(true);
          setLoading(false);
        }
        return;
      }
      if (cancelled) return;
      setVideoId(targetVideoId);
      setRelatedVideos(readyCatalog.filter((item) => item.id !== targetVideoId).slice(0, 4));

      let hevcSupported = false;
      try {
        const probe = await probeHevcHardwareSupport();
        if (!cancelled) setHevcProbe(probe);
        hevcSupported = probe.hevcSupported;
      } catch {
        // Silently fall back to H.264 when MediaCapabilities probing is unavailable.
      }
      let nextSession: VodPlaybackSession;
      let historyItem: WatchHistoryItem | null;
      try {
        [nextSession, historyItem] = await Promise.all([
          resolveVodSession(api, targetVideoId, {
            region: 'east',
            isp: 'telecom',
            hevcSupported,
            allowFallback: false,
          }),
          loadBackendWatchHistoryItem(targetVideoId),
        ]);
      } catch (error) {
        if (!cancelled) {
          setNoVodData(true);
          setLoadError(errorText(error, '后端点播播放接口返回错误'));
          setLoading(false);
        }
        return;
      }
      if (cancelled) return;
      const nextDisplay = resolveVodDisplay(targetVideoId, nextSession);
      const queryEp = Number.parseInt(route.query.ep ?? '', 10);
      const initialEp =
        Number.isFinite(queryEp) && queryEp >= 1 && queryEp <= Math.max(1, nextDisplay.episodes)
          ? Math.floor(queryEp)
          : nextDisplay.defaultEpisode;
      const resumeSec = resolveResumePosition(route.query.t, historyItem, initialEp);
      const usesRealVideo =
        resolveVodDashUrl(nextSession.video, nextSession.dashLines) !== '' ||
        resolveVodHlsUrl(nextSession.video, nextSession.hlsLines) !== '';
      setSession(nextSession);
      setDisplay(nextDisplay);
      setEpisode(initialEp);
      setResumePositionSec(resumeSec);
      setCurrentTime(resumeSec);
      if (!usesRealVideo && resumeSec > 0) {
        announceResume(resumeSec, `${targetVideoId}:${initialEp}`);
      }
      setLoading(false);
    })();

    return () => {
      cancelled = true;
    };
  }, [routeVideoId, announceResume, reportWatchProgressRef]);

  useEffect(() => {
    setMediaDuration(null);
    setCurrentTime(resumePositionSec);
  }, [videoId, episode, resumePositionSec]);

  const episodeTitle = useMemo(() => {
    if (!display) return '加载中…';
    if (display.demoAsset) return getEpisodeTitle(display.demoAsset, episode);
    return episodeTitleFor(display, episode);
  }, [display, episode]);

  useEffect(() => {
    if (videoSrc || !playing || duration <= 0) return undefined;
    let last = performance.now();
    const timer = window.setInterval(() => {
      const now = performance.now();
      const delta = Math.min(0.5, Math.max(0, (now - last) / 1000));
      last = now;
      setCurrentTime((prev) => Math.min(duration, prev + delta * playbackRate));
    }, 200);
    return () => window.clearInterval(timer);
  }, [playing, duration, playbackRate, videoSrc]);

  useEffect(() => {
    if (!videoSrc && playing && duration > 0 && currentTime >= duration) {
      reportWatchProgressRef.current({ positionSec: duration, durationSec: duration });
      setPlaying(false);
      setCurrentTime(duration);
    }
  }, [currentTime, duration, playing, reportWatchProgressRef, videoSrc]);

  const lines = useMemo(
    () => buildVodLineOptions(session, minioHlsUrl, minioDashUrl),
    [session, minioHlsUrl, minioDashUrl],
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

  const hlsJsSupported = useMemo(
    () => (typeof window !== 'undefined' ? Hls.isSupported() : false),
    [],
  );

  const qualityOptions = useMemo<readonly QualityOption[]>(() => {
    if (!session) return [];
    return buildVodQualityOptions({
      hlsLevels,
      profiles: session.video?.profiles ?? [],
      offlineDemo: false,
      offlineFallback: [],
    });
  }, [session, hlsLevels]);

  useEffect(() => {
    if (qualityOptions.length === 0) return;
    setQualityId((prev) => {
      const hasAuto = qualityOptions.some((item) => item.id === 'auto');
      const hasPrev = qualityOptions.some((item) => item.id === prev);
      if (hasPrev) {
        if (
          !qualityManuallySelectedRef.current &&
          videoSrc !== '' &&
          hasAuto &&
          !isAutoQualityId(prev)
        ) {
          return 'auto';
        }
        return prev;
      }
      return pickDefaultQualityId(qualityOptions, prev);
    });
  }, [qualityOptions, videoSrc]);

  const activeProfile = useMemo(
    () => resolveProfileForQuality(session?.video?.profiles ?? [], qualityId),
    [session?.video?.profiles, qualityId],
  );
  const nativeHlsFallbackSrc = useMemo(() => {
    if (
      playbackSource.streamType !== 'hls' ||
      videoSrc === '' ||
      hlsJsSupported ||
      isAutoQualityId(qualityId)
    ) {
      return '';
    }
    return resolveVariantPlaylistUrl(videoSrc, activeProfile);
  }, [playbackSource.streamType, videoSrc, hlsJsSupported, qualityId, activeProfile]);
  const effectiveVideoSrc = nativeHlsFallbackSrc || videoSrc;

  const watermarkText = session?.watermark?.displayText ?? `UID ${maskUidLabel('882941')}`;
  const watermarkConfig = session?.watermark ?? {
    displayText: watermarkText,
    opacity: 0.2,
    fontSizePx: 16,
    driftIntervalMs: 4000,
  };

  const activeQualityStatus = useMemo(
    () =>
      formatActiveQualityStatus({
        activeQualityId: qualityId,
        activeLevel: activeHlsLevel,
        options: qualityOptions,
        profiles: session?.video?.profiles ?? [],
      }),
    [qualityId, activeHlsLevel, qualityOptions, session?.video?.profiles],
  );

  const protocolLabel = playbackSource.streamType === 'dash' ? 'DASH' : 'HLS';
  const playbackStatusLabel = [protocolLabel, activeQualityStatus]
    .filter((part) => part !== '')
    .join(' · ');
  const drmLabel = display?.drm ? `DRM · ${playbackStatusLabel}` : undefined;
  const qualityStatusLabel = display && !display.drm ? playbackStatusLabel : undefined;

  const drmConfig = useMemo<HlsClearKeyDrmConfig>(
    () => ({
      enabled: display?.drm === true,
      videoId: display?.videoId ?? videoId,
      playToken: session?.drmPlayToken ?? undefined,
    }),
    [display?.drm, display?.videoId, session?.drmPlayToken, videoId],
  );

  const handleTogglePlay = (): void => {
    if (!playing && currentTime >= duration - 0.5) {
      setCurrentTime(0);
      setPlaying(true);
      return;
    }
    setPlaying((prev) => !prev);
  };

  const handleSeek = (seconds: number): void => {
    if (!Number.isFinite(seconds)) return;
    setCurrentTime(Math.max(0, Math.min(duration, seconds)));
  };

  const handlePlaybackRateChange = (rate: number): void => {
    setPlaybackRate(rate);
    push({ tone: 'info', title: `播放倍速已切换为 ${rate}x` });
  };

  const handleCycleSubtitle = (): void => {
    const nextIndex = (subtitleIndex + 1) % VOD_SUBTITLES.length;
    setSubtitleIndex(nextIndex);
    push({ tone: 'info', title: `字幕已切换：${VOD_SUBTITLES[nextIndex] ?? '关闭'}` });
  };

  const handleSelectQuality = (id: string): void => {
    if (id === qualityId) return;
    const option = qualityOptions.find((item) => item.id === id);
    if (!option) {
      push({
        tone: 'error',
        title: '清晰度切换失败',
        message: '目标清晰度不可用，已保持当前清晰度',
      });
      return;
    }
    qualityManuallySelectedRef.current = true;
    setQualityId(id);
    push({
      tone: 'success',
      title: '清晰度已切换',
      message: `${option.label}${option.detail ? ` · ${option.detail}` : ''}`,
    });
  };

  const handleSelectLine = async (id: string): Promise<void> => {
    if (lineLoading || id === activeLineId) return;
    const target = lines.find((line) => line.id === id);
    setLineLoading(true);
    try {
      await sleep(420);
      if (!target || !target.url) throw new Error('目标线路不可用');
      if (session?.source === 'backend') {
        const raw = await api.getVodPlayback(videoId, {
          region: target.provider,
          isp: 'telecom',
          hevcSupported: hevcProbe?.hevcSupported === true,
        });
        const refreshed = normalizeVodPlayback(raw);
        if (!refreshed.video || (refreshed.dashLines.length === 0 && refreshed.hlsLines.length === 0)) {
          throw new Error('BFF 返回空签名线路');
        }
        setSession(refreshed);
      }
      setActiveLineId(id);
      push({ tone: 'success', title: 'CDN 线路已切换', message: `当前线路：${target.label}` });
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

  const selectEpisode = (next: number, announce = true): void => {
    if (!display) return;
    const bounded = Math.max(1, Math.min(Math.max(1, display.episodes), next));
    if (bounded === episode) return;
    reportWatchProgressRef.current();
    setEpisode(bounded);
    setResumePositionSec(0);
    setCurrentTime(0);
    setMediaDuration(null);
    setPlaying(true);
    navigate(buildVodPath(videoId, bounded), { replace: true });
    if (announce) {
      push({
        tone: 'info',
        title: `已切换至第 ${String(bounded).padStart(2, '0')} 集`,
        message: display.demoAsset
          ? getEpisodeTitle(display.demoAsset, bounded)
          : episodeTitleFor(display, bounded),
      });
    }
  };

  const handleVideoEnded = (): void => {
    if (!display) return;
    reportWatchProgressRef.current({ positionSec: duration, durationSec: duration });
    const maxEpisodes = Math.max(1, Math.min(24, display.episodes));
    if (episode < maxEpisodes) {
      const next = episode + 1;
      push({
        tone: 'info',
        title: '本集播放结束',
        message: `自动切换至第 ${String(next).padStart(2, '0')} 集`,
      });
      selectEpisode(next, false);
      return;
    }
    setPlaying(false);
    push({
      tone: 'info',
      title: '已播完最后一集',
      message: '可在选集面板重播或观看相关推荐',
    });
  };

  const handleLike = (): void => {
    setLiked((prev) => {
      const next = !prev;
      setLikes((count) => Math.max(0, count + (next ? 1 : -1)));
      return next;
    });
  };

  const handleFavorite = (): void => {
    setFavorited((prev) => {
      const next = !prev;
      push({
        tone: next ? 'success' : 'info',
        title: next ? '已加入我的片单' : '已取消收藏',
        message: next ? episodeTitle : undefined,
      });
      return next;
    });
  };

  const handleShare = async (): Promise<void> => {
    const url = typeof window !== 'undefined' ? window.location.href : `/vod/${videoId}`;
    const ok = await copyToClipboard(url);
    push({
      tone: ok ? 'success' : 'error',
      title: ok ? '播放链接已复制' : '复制失败',
      message: ok ? url : '请手动复制浏览器地址栏链接',
    });
  };

  const goRelated = (id: string) => (event: MouseEvent<HTMLAnchorElement>) => {
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) {
      return;
    }
    event.preventDefault();
    navigate(buildVodPath(id));
  };

  if (loading && (!display || !session)) return <VodLoadingState />;
  if (noVodData && !display) {
    return (
      <VodEmptyState routeVideoId={routeVideoId} loadError={loadError} navigate={navigate} />
    );
  }
  if (!display || !session) return null;

  const episodeList = Array.from(
    { length: Math.max(1, Math.min(24, display.episodes)) },
    (_, index) => index + 1,
  );

  return (
    <div className="page vod-page">
      <div className="vod-layout">
        <div className="vod-main">
          <div className="vod-player-shell">
            <PlayerStage
              resourceId={session?.source === 'backend' ? `vod:${display.videoId}` : undefined}
              mode="vod"
              title={episodeTitle}
              cover={display.cover}
              sceneSeed={`${display.videoId}-ep-${episode}`}
              splitScene={false}
              playing={playing}
              onTogglePlay={handleTogglePlay}
              currentTime={currentTime}
              duration={duration}
              onSeek={handleSeek}
              volume={volume}
              muted={muted}
              onToggleMute={() => setMuted((prev) => !prev)}
              onVolumeChange={(value) => {
                setVolume(value);
                setMuted(value <= 0);
              }}
              playbackRate={playbackRate}
              onPlaybackRateChange={handlePlaybackRateChange}
              qualities={qualityOptions}
              activeQualityId={qualityId}
              qualityLoading={false}
              onSelectQuality={handleSelectQuality}
              lines={lines}
              activeLineId={activeLineId}
              lineLoading={lineLoading}
              onSelectLine={(id) => void handleSelectLine(id)}
              danmakuEnabled={danmakuEnabled}
              onToggleDanmaku={() => setDanmakuEnabled((prev) => !prev)}
              danmakuItems={[]}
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
              drmLabel={drmLabel}
              qualityStatusLabel={qualityStatusLabel}
              drmConfig={drmConfig}
              reducedMotion={reducedMotion}
              showSpritePreview
              spriteUrl={spriteUrl}
              subtitleLabel={VOD_SUBTITLES[subtitleIndex]}
              onCycleSubtitle={handleCycleSubtitle}
              onBack={() => navigate('/vod')}
              resumeKey={`${videoId}:${episode}`}
              initialPositionSec={resumePositionSec}
              onInitialPositionApplied={(seconds) => {
                setCurrentTime(seconds);
                announceResume(seconds, `${videoId}:${episode}`);
              }}
              onSeekEnd={(seconds) => reportWatchProgress({ positionSec: seconds })}
              videoSrc={effectiveVideoSrc}
              streamType={effectiveVideoSrc ? playbackSource.streamType : undefined}
              onHlsLevelsChange={(levels) => setHlsLevels(levels)}
              onActiveLevelChange={(level) => setActiveHlsLevel(level)}
              onVideoDuration={(seconds) => {
                if (Number.isFinite(seconds) && seconds > 0) setMediaDuration(seconds);
              }}
              onVideoTimeUpdate={(seconds) => {
                if (Number.isFinite(seconds)) setCurrentTime(seconds);
              }}
              onVideoEnded={handleVideoEnded}
            />
          </div>

          <VodInfoSection
            display={display}
            episodeTitle={episodeTitle}
            liked={liked}
            likes={likes}
            favorited={favorited}
            onLike={handleLike}
            onFavorite={handleFavorite}
            onShare={() => void handleShare()}
            onReport={() =>
              push({ tone: 'info', title: '举报已提交', message: '我们将在 24 小时内核查该片源内容' })
            }
          />
        </div>

        <VodSidePanel
          videoId={videoId}
          episode={episode}
          episodeList={episodeList}
          related={relatedVideos}
          playing={playing}
          onSelectEpisode={selectEpisode}
          onGoRelated={goRelated}
          onResumePlay={() => setPlaying(true)}
        />
      </div>

      <ToastViewport toasts={toasts} onDismiss={dismiss} />
    </div>
  );
}
