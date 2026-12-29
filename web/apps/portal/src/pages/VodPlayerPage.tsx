import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { MouseEvent } from 'react';
import {
  Film,
  Flag,
  Lock,
  Play,
  Share2,
  Star,
  ThumbsUp,
} from 'lucide-react';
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
  normalizeListWatchHistoryResponse,
  normalizeVodPlayback,
} from '../lib/adapters.ts';
import {
  formatCount,
  formatDuration,
  formatViews,
  maskUidLabel,
} from '../lib/format.ts';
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
import type { LineOption, QualityOption } from '../components/PlayerStage.tsx';
import { MediaCover } from '../components/MediaCover.tsx';
import { ToastViewport, useToast } from '../components/Toast.tsx';
import { Spinner } from '../components/ui.tsx';
import { copyToClipboard } from '../utils/clipboard.ts';
import { errorText, providerLabel, sleep } from '../utils/misc.ts';
import type { HlsClearKeyDrmConfig } from '../utils/hlsQualitySwitch.ts';
import { selectVodPlaybackSource } from '../utils/vodPlaybackProtocol.ts';
import { resolveResumePosition } from '../lib/watchHistory.ts';

export interface VodPlayerPageProps {
  route: RouteMatch;
  navigate: (to: string, options?: { replace?: boolean }) => void;
  reducedMotion: boolean;
}

const SUBTITLES = ['中/英', '中', '英', '关闭'] as const;

function detectPlaybackCapabilities(): {
  shakaSupported: boolean;
  preferNativeHls: boolean;
} {
  if (typeof window === 'undefined' || typeof document === 'undefined') {
    return { shakaSupported: false, preferNativeHls: false };
  }
  const win = window as unknown as {
    MediaSource?: unknown;
    WebKitMediaSource?: unknown;
  };
  const hasMse =
    typeof win.MediaSource !== 'undefined' ||
    typeof win.WebKitMediaSource !== 'undefined';
  const ua =
    typeof navigator !== 'undefined' && typeof navigator.userAgent === 'string'
      ? navigator.userAgent
      : '';
  const isIos = /iPad|iPhone|iPod/i.test(ua);
  const isSafari =
    isIos || (/Safari\//i.test(ua) && !/Chrome|Chromium|CriOS|Edg|Android/i.test(ua));
  let hasNativeHls = false;
  try {
    const video = document.createElement('video');
    hasNativeHls = video.canPlayType('application/vnd.apple.mpegurl') !== '';
  } catch {
    hasNativeHls = false;
  }
  const preferNativeHls = isSafari && hasNativeHls;
  return {
    shakaSupported: !preferNativeHls && hasMse,
    preferNativeHls,
  };
}

interface PlaybackSnapshot {
  videoId: string;
  episode: number;
  currentTime: number;
  duration: number;
  title: string;
  coverPath: string;
  ready: boolean;
}

async function loadBackendWatchHistoryItem(videoId: string): Promise<WatchHistoryItem | null> {
  try {
    const raw = await api.listVodWatchHistory({ page: 1, pageSize: 100 });
    const remote = normalizeListWatchHistoryResponse(raw).items;
    return remote.find((item) => item.videoId === videoId) ?? null;
  } catch {
    return null;
  }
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
  const previousPlayingRef = useRef(true);
  const playbackRef = useRef<PlaybackSnapshot>({
    videoId: '',
    episode: 1,
    currentTime: 0,
    duration: 0,
    title: '',
    coverPath: '',
    ready: false,
  });
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const reportWatchProgress = useCallback(
    (override?: { positionSec?: number; durationSec?: number }) => {
      const snapshot = playbackRef.current;
      if (!snapshot.ready || snapshot.videoId === '') {
        return;
      }
      const positionRaw = override?.positionSec ?? snapshot.currentTime;
      const durationRaw = override?.durationSec ?? snapshot.duration;
      const positionSec = Math.max(
        0,
        Math.floor(Number.isFinite(positionRaw) ? positionRaw : 0),
      );
      const durationSec = Math.max(
        0,
        Math.floor(Number.isFinite(durationRaw) ? durationRaw : 0),
      );
      if (positionSec <= 0) {
        return;
      }
      void api
        .recordVodWatchHistory(snapshot.videoId, {
          episode: snapshot.episode,
          positionSec,
          durationSec,
          title: snapshot.title,
          coverPath: snapshot.coverPath,
        })
        .catch(() => undefined);
    },
    [],
  );
  const reportWatchProgressRef = useRef(reportWatchProgress);
  reportWatchProgressRef.current = reportWatchProgress;

  const announceResume = useCallback(
    (seconds: number, key: string) => {
      if (!(seconds > 0) || resumeToastKeyRef.current === key) {
        return;
      }
      resumeToastKeyRef.current = key;
      push({
        tone: 'info',
        title: `已从上次观看位置 ${formatDuration(seconds)} 继续播放`,
      });
    },
    [push],
  );

  // Load VOD playback session. `/vod` without an id picks the first real
  // MinIO READY asset from GET /api/v1/vod/videos?onlyReady=true.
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
        const rawList = await api.listVodVideos({
          page: 1,
          pageSize: 100,
          onlyReady: true,
        });
        if (cancelled) {
          return;
        }
        const videos = normalizeListVodVideos(rawList).videos;
        readyCatalog = mergeVodCards(
          videos.filter((video) => video.status === 'ready'),
          [],
        );
        if (targetVideoId === '') {
          const selected = selectFirstReadyVodVideo(videos);
          targetVideoId = selected?.videoId.trim() ?? '';
        }
      } catch (error) {
        if (cancelled) {
          return;
        }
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
      if (cancelled) {
        return;
      }
      setVideoId(targetVideoId);
      setRelatedVideos(readyCatalog.filter((item) => item.id !== targetVideoId).slice(0, 4));

      let hevcSupported = false;
      try {
        const probe = await probeHevcHardwareSupport();
        if (!cancelled) {
          setHevcProbe(probe);
        }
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
      if (cancelled) {
        return;
      }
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
  }, [routeVideoId, announceResume]);

  const fallbackDuration = useMemo(() => {
    if (!display) {
      return 0;
    }
    return episodeDurationFor(display, episode);
  }, [display, episode]);

  const minioHlsUrl = useMemo(() => {
    if (!session) {
      return '';
    }
    return resolveVodHlsUrl(session.video, session.hlsLines);
  }, [session]);
  const minioDashUrl = useMemo(() => {
    if (!session) {
      return '';
    }
    return resolveVodDashUrl(session.video, session.dashLines);
  }, [session]);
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

  playbackRef.current = {
    videoId,
    episode,
    currentTime,
    duration,
    title: display?.title ?? '',
    coverPath: display?.backendVideo?.coverUrl ?? session?.video?.coverUrl ?? '',
    ready: Boolean(videoId && display && session),
  };

  useEffect(() => {
    setMediaDuration(null);
    setCurrentTime(resumePositionSec);
  }, [videoId, episode, resumePositionSec]);

  const episodeTitle = useMemo(() => {
    if (!display) {
      return '加载中…';
    }
    if (display.demoAsset) {
      return getEpisodeTitle(display.demoAsset, episode);
    }
    return episodeTitleFor(display, episode);
  }, [display, episode]);

  // Playback clock simulation.
  useEffect(() => {
    if (videoSrc || !playing || duration <= 0) {
      return undefined;
    }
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
  }, [currentTime, duration, playing, videoSrc]);

  useEffect(() => {
    if (previousPlayingRef.current && !playing) {
      reportWatchProgressRef.current();
    }
    previousPlayingRef.current = playing;
  }, [playing]);

  useEffect(() => {
    if (!playing || !display || !session || videoId === '') {
      return undefined;
    }
    const timer = window.setInterval(() => {
      reportWatchProgressRef.current();
    }, 5000);
    return () => window.clearInterval(timer);
  }, [playing, display, session, videoId]);

  useEffect(() => {
    return () => {
      reportWatchProgressRef.current();
    };
  }, []);

  useEffect(() => {
    if (typeof window === 'undefined') {
      return undefined;
    }
    const handlePageHide = (): void => {
      reportWatchProgressRef.current();
    };
    window.addEventListener('pagehide', handlePageHide);
    return () => window.removeEventListener('pagehide', handlePageHide);
  }, []);

  const lines: LineOption[] = useMemo(() => {
    if (!session) {
      return [];
    }
    const source = session.hlsLines.length > 0 ? session.hlsLines : session.dashLines;
    const usingDashLines = session.hlsLines.length === 0 && session.dashLines.length > 0;
    const mappedLines = source
      .slice()
      .sort((left, right) => left.priority - right.priority)
      .map((line, index) => {
        const mappedUrl = usingDashLines
          ? resolveVodDashUrl(null, [line]) || line.url
          : resolveVodHlsUrl(null, [line]) || line.url;
        return {
          id: `vod-${index}-${line.provider}`,
          provider: line.provider,
          label: `线路${index + 1} · ${providerLabel(line.provider)}`,
          url: mappedUrl,
          priority: line.priority,
        };
      })
      .filter((line) => line.url !== '');
    const defaultLineUrl = minioHlsUrl || minioDashUrl;
    if (mappedLines.length === 0 && defaultLineUrl !== '') {
      return [
        {
          id: 'vod-minio-cmaf',
          provider: 'minio',
          label: '线路1 · 默认线路',
          url: defaultLineUrl,
          priority: 1,
        },
      ];
    }
    return mappedLines;
  }, [session, minioHlsUrl, minioDashUrl]);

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
    if (!session) {
      return [];
    }
    return buildVodQualityOptions({
      hlsLevels,
      profiles: session.video?.profiles ?? [],
      offlineDemo: false,
      offlineFallback: [],
    });
  }, [session, hlsLevels, videoSrc]);

  useEffect(() => {
    if (qualityOptions.length === 0) {
      return;
    }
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
  const drmLabel = display?.drm
    ? `DRM · ${playbackStatusLabel}`
    : undefined;
  const qualityStatusLabel = display && !display.drm ? playbackStatusLabel : undefined;

  const drmConfig = useMemo<HlsClearKeyDrmConfig>(
    () => ({
      enabled: display?.drm === true,
      videoId: display?.videoId ?? videoId,
      playToken: session?.drmPlayToken ?? undefined,
    }),
    [display?.drm, display?.videoId, session?.drmPlayToken, videoId],
  );

  const related = relatedVideos;

  const handleTogglePlay = (): void => {
    if (!playing && currentTime >= duration - 0.5) {
      setCurrentTime(0);
      setPlaying(true);
      return;
    }
    setPlaying((prev) => !prev);
  };

  const handleSeek = (seconds: number): void => {
    if (!Number.isFinite(seconds)) {
      return;
    }
    setCurrentTime(Math.max(0, Math.min(duration, seconds)));
  };

  const handlePlaybackRateChange = (rate: number): void => {
    setPlaybackRate(rate);
    push({ tone: 'info', title: `播放倍速已切换为 ${rate}x` });
  };

  const handleCycleSubtitle = (): void => {
    const nextIndex = (subtitleIndex + 1) % SUBTITLES.length;
    setSubtitleIndex(nextIndex);
    push({ tone: 'info', title: `字幕已切换：${SUBTITLES[nextIndex] ?? '关闭'}` });
  };

  const handleSelectQuality = (id: string): void => {
    if (id === qualityId) {
      return;
    }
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
    if (lineLoading || id === activeLineId) {
      return;
    }
    const target = lines.find((line) => line.id === id);
    setLineLoading(true);
    try {
      await sleep(420);
      if (!target || !target.url) {
        throw new Error('目标线路不可用');
      }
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
    if (!display) {
      return;
    }
    const bounded = Math.max(1, Math.min(Math.max(1, display.episodes), next));
    if (bounded === episode) {
      return;
    }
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
        message: display.demoAsset ? getEpisodeTitle(display.demoAsset, bounded) : episodeTitleFor(display, bounded),
      });
    }
  };

  const handleVideoEnded = (): void => {
    if (!display) {
      return;
    }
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

  const handleReport = (): void => {
    push({ tone: 'info', title: '举报已提交', message: '我们将在 24 小时内核查该片源内容' });
  };

  const goRelated = (id: string) => (event: MouseEvent<HTMLAnchorElement>) => {
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) {
      return;
    }
    event.preventDefault();
    navigate(buildVodPath(id));
  };

  if (loading && (!display || !session)) {
    return (
      <div className="page vod-page">
        <div className="vod-loading-card" role="status">
          <Spinner size={26} />
          <div>
            <h1>正在加载影片</h1>
            <p>正在获取播放地址与画质信息…</p>
          </div>
        </div>
      </div>
    );
  }

  if (noVodData && !display) {
    return (
      <div className="page vod-page">
        <div className="empty-state vod-empty-state">
          <Film size={40} aria-hidden="true" />
          <h1>{routeVideoId ? '无法加载该点播媒资' : '暂无 MinIO 点播媒资'}</h1>
          <p>
            {loadError
              ? `后端接口返回错误：${loadError}`
              : '后端 GET /api/v1/vod/videos?onlyReady=true 暂未返回 READY 视频，请先在上传工作台直传视频并等待 FFmpeg 打包完成。'}
          </p>
          <div className="not-found-actions">
            <button
              type="button"
              className="btn btn-primary"
              onClick={() => navigate('/studio/upload')}
            >
              前往上传工作台
            </button>
            <button
              type="button"
              className="btn btn-secondary"
              onClick={() => navigate('/')}
            >
              返回首页
            </button>
          </div>
        </div>
      </div>
    );
  }

  if (!display || !session) {
    return null;
  }

  const episodeList = Array.from({ length: Math.max(1, Math.min(24, display.episodes)) }, (_, index) => index + 1);

  return (
    <div className="page vod-page">
      <div className="vod-layout">
        <div className="vod-main">
          <div className="vod-player-shell">
            <PlayerStage
              resourceId={session?.source === 'backend' ? 'vod:' + display.videoId : undefined}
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
              subtitleLabel={SUBTITLES[subtitleIndex]}
              onCycleSubtitle={handleCycleSubtitle}
              onBack={() => navigate('/vod')}
              resumeKey={`${videoId}:${episode}`}
              initialPositionSec={resumePositionSec}
              onInitialPositionApplied={(seconds) => {
                setCurrentTime(seconds);
                announceResume(seconds, `${videoId}:${episode}`);
              }}
              onSeekEnd={(seconds) => {
                reportWatchProgress({ positionSec: seconds });
              }}
              videoSrc={effectiveVideoSrc}
              streamType={effectiveVideoSrc ? playbackSource.streamType : undefined}
              onHlsLevelsChange={(levels) => setHlsLevels(levels)}
              onActiveLevelChange={(level) => setActiveHlsLevel(level)}
              onVideoDuration={(seconds) => {
                if (Number.isFinite(seconds) && seconds > 0) {
                  setMediaDuration(seconds);
                }
              }}
              onVideoTimeUpdate={(seconds) => {
                if (Number.isFinite(seconds)) {
                  setCurrentTime(seconds);
                }
              }}
              onVideoEnded={handleVideoEnded}
            />
          </div>

          <section className="vod-info" aria-label="影片信息">
            <div className="vod-title-row">
              <div className="vod-title-block">
                <h1 className="vod-title">{episodeTitle}</h1>
                <div className="vod-meta-line">
                  <span className="tabular-nums">{display.rating.toFixed(1)} 分</span>
                  <span>{formatViews(display.views)}</span>
                  <span className="tabular-nums">{display.year}</span>
                  {display.drm ? (
                    <span className="vod-protected-note">
                      <Lock size={12} aria-hidden="true" />
                      版权保护
                    </span>
                  ) : null}
                </div>
              </div>
              <div className="vod-action-row">
                <button
                  type="button"
                  className={`vod-action-btn ${liked ? 'is-active' : ''}`.trim()}
                  aria-pressed={liked}
                  onClick={handleLike}
                >
                  <ThumbsUp size={17} aria-hidden="true" />
                  <span>点赞</span>
                  <span className="tabular-nums">{formatCount(likes)}</span>
                </button>
                <button
                  type="button"
                  className={`vod-action-btn ${favorited ? 'is-active' : ''}`.trim()}
                  aria-pressed={favorited}
                  onClick={handleFavorite}
                >
                  <Star size={17} aria-hidden="true" />
                  <span>{favorited ? '已收藏' : '收藏'}</span>
                </button>
                <button type="button" className="vod-action-btn" onClick={() => void handleShare()}>
                  <Share2 size={17} aria-hidden="true" />
                  <span>分享</span>
                </button>
                <button type="button" className="vod-action-btn" onClick={handleReport}>
                  <Flag size={17} aria-hidden="true" />
                  <span>举报</span>
                </button>
              </div>
            </div>

            <div className="vod-tags">
              {display.tags.map((tag) => (
                <span key={tag} className="vod-tag">
                  {tag}
                </span>
              ))}
            </div>

            {display.description.trim() !== '' ? (
              <p className="vod-description">{display.description}</p>
            ) : null}
          </section>
        </div>

        <aside className="vod-side-panel" aria-label="选集与相关推荐">
          <section className="vod-episodes" aria-label="选集">
            <h2 className="side-section-title">
              选集 (1-{episodeList.length})
            </h2>
            <div className="episode-grid" role="group" aria-label="剧集列表">
              {episodeList.map((ep) => {
                const active = ep === episode;
                return (
                  <button
                    key={ep}
                    type="button"
                    className={`episode-btn ${active ? 'is-active' : ''}`.trim()}
                    aria-label={`播放第 ${String(ep).padStart(2, '0')} 集`}
                    aria-current={active ? 'true' : undefined}
                    onClick={() => selectEpisode(ep)}
                  >
                    <span className="episode-number tabular-nums">{String(ep).padStart(2, '0')}</span>
                    {active ? <span className="episode-playing">播放中</span> : null}
                  </button>
                );
              })}
            </div>
          </section>

          <section className="vod-related" aria-label="相关推荐">
            <h2 className="side-section-title">片库其他影片</h2>
            {related.length === 0 ? (
              <p className="related-empty">暂无其他已上架影片</p>
            ) : (
              <ul className="related-list">
                {related.map((asset) => (
                  <li key={asset.id}>
                    <a
                      href={buildVodPath(asset.id)}
                      className="related-card"
                      onClick={goRelated(asset.id)}
                    >
                      <div className="related-cover-wrap">
                        <MediaCover
                          cover={asset.cover}
                          className="related-cover"
                          imageUrl={resolveMinioAssetUrl(asset.coverImageUrl)}
                          label={asset.title}
                        />
                        <span className="related-duration tabular-nums">{formatDuration(asset.durationSec)}</span>
                      </div>
                      <div className="related-info">
                        <span className="related-title">{asset.title}</span>
                        <span className="related-meta tabular-nums">
                          {asset.drm ? 'DRM 加密' : asset.resolution || '点播'}
                        </span>
                      </div>
                    </a>
                  </li>
                ))}
              </ul>
            )}
          </section>

          <div className="vod-side-cta">
            <a href={buildVodPath(videoId)} className="btn btn-secondary btn-sm" onClick={(event) => {
              event.preventDefault();
              if (!playing) {
                setPlaying(true);
              }
            }}>
              <Play size={14} aria-hidden="true" />
              <span>继续播放本集</span>
            </a>
          </div>
        </aside>
      </div>

      <ToastViewport toasts={toasts} onDismiss={dismiss} />
    </div>
  );
}
