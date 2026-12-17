import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { MouseEvent } from 'react';
import {
  ChevronLeft,
  ChevronRight,
  CircleAlert,
  History,
  Layers,
  Play,
  RefreshCw,
  SearchX,
} from 'lucide-react';
import type { RouteMatch } from '../lib/routes.ts';
import { buildLivePath, buildVodPath } from '../lib/routes.ts';
import type { VideoAsset, WatchHistoryItem } from '../lib/types.ts';
import type { CategoryId, CoverSpec, HeroSlide, LiveCardModel, VodCardModel } from '../lib/catalog.ts';
import {
  CATEGORIES,
  HERO_SLIDES,
  filterCards,
  mergeLiveCards,
  mergeVodCards,
} from '../lib/catalog.ts';
import { clamp, formatCount, formatDuration, hashString } from '../lib/format.ts';
import { api } from '../lib/api.ts';
import { normalizeListVodVideos, normalizeListWatchHistoryResponse } from '../lib/adapters.ts';
import {
  formatRelativeWatchTime,
  mergeWatchHistory,
  readLocalWatchHistory,
} from '../lib/watchHistory.ts';
import {
  fetchSrsActiveStreams,
  formatSrsStreamMeta,
  srsStreamToLiveRoom,
} from '../lib/srsStreams.ts';
import type { SrsActiveStream } from '../lib/srsStreams.ts';
import { resolveMinioAssetUrl } from '../lib/streamUrl.ts';
import { MediaCover } from '../components/MediaCover.tsx';
import { Avatar } from '../components/Avatar.tsx';
import { LiveBadge, Spinner } from '../components/ui.tsx';

export interface HomeLobbyPageProps {
  route: RouteMatch;
  navigate: (to: string, options?: { replace?: boolean }) => void;
  reducedMotion: boolean;
}

type FeedCard =
  | { kind: 'live'; key: string; live: LiveCardModel }
  | { kind: 'vod'; key: string; vod: VodCardModel };

const CONTINUE_COVER_SCENES: readonly CoverSpec['scene'][] = [
  'space',
  'nebula',
  'city',
  'planet',
  'ocean',
];

function continueCoverFor(item: WatchHistoryItem): CoverSpec {
  const hash = hashString(`${item.videoId}:${item.title}`);
  return {
    scene: CONTINUE_COVER_SCENES[hash % CONTINUE_COVER_SCENES.length] ?? 'space',
    hue: hash % 360,
    accent: '#E11D48',
    secondary: '#06B6D4',
    seed: item.videoId || item.title || 'continue-watching',
  };
}

function mixFeed(lives: readonly LiveCardModel[], vods: readonly VodCardModel[]): FeedCard[] {
  const result: FeedCard[] = [];
  let li = 0;
  let vi = 0;
  const takeLives = (count: number): void => {
    for (let index = 0; index < count && li < lives.length; index += 1) {
      const live = lives[li];
      if (live) {
        result.push({ kind: 'live', key: `live-${live.id}`, live });
      }
      li += 1;
    }
  };
  const takeVod = (): void => {
    const vod = vods[vi];
    if (vod) {
      result.push({ kind: 'vod', key: `vod-${vod.id}`, vod });
    }
    vi += 1;
  };
  takeLives(4);
  while (li < lives.length || vi < vods.length) {
    takeLives(2);
    if (vi < vods.length) {
      takeVod();
    }
  }
  return result;
}

function heroHue(slide: HeroSlide, cameraId: string): number {
  const base = hashString(`${slide.id}:${cameraId}`) % 360;
  if (slide.id.includes('jazz')) {
    return 38;
  }
  if (slide.id.includes('racing')) {
    return 204;
  }
  return base;
}

export function HomeLobbyPage({ route, navigate, reducedMotion }: HomeLobbyPageProps) {
  const searchQuery = (route.query.q ?? '').trim();
  const [category, setCategory] = useState<CategoryId>('all');
  const [backendVideos, setBackendVideos] = useState<VideoAsset[]>([]);
  const [historyItems, setHistoryItems] = useState<WatchHistoryItem[]>(() =>
    readLocalWatchHistory(),
  );
  const [srsStreams, setSrsStreams] = useState<SrsActiveStream[]>([]);
  const [roomTitles, setRoomTitles] = useState<Record<string, string>>({});
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [srsError, setSrsError] = useState<string | null>(null);
  const [slideIndex, setSlideIndex] = useState(0);
  const [camIndex, setCamIndex] = useState(0);
  const [heroPaused, setHeroPaused] = useState(false);
  const mountedRef = useRef(true);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const loadData = useCallback(async () => {
    setLoading(true);
    setLoadError(null);
    setSrsError(null);
    setRoomTitles({});
    const [vodResult, srsResult, historyResult] = await Promise.allSettled([
      api.listVodVideos({ page: 1, pageSize: 100, onlyReady: true }),
      fetchSrsActiveStreams(),
      api.listVodWatchHistory({ page: 1, pageSize: 100 }),
    ]);
    if (!mountedRef.current) {
      return;
    }
    if (vodResult.status === 'fulfilled') {
      setBackendVideos(
        normalizeListVodVideos(vodResult.value).videos.filter(
          (video) => video.status === 'ready',
        ),
      );
    } else {
      setBackendVideos([]);
      setLoadError(
        vodResult.reason instanceof Error
          ? vodResult.reason.message
          : 'BFF 点播媒资接口暂不可用',
      );
    }
    if (historyResult.status === 'fulfilled') {
      const remoteHistory = normalizeListWatchHistoryResponse(historyResult.value).items;
      setHistoryItems(mergeWatchHistory(remoteHistory, readLocalWatchHistory()));
    } else {
      setHistoryItems(readLocalWatchHistory());
    }
    if (srsResult.status === 'fulfilled') {
      const streams = srsResult.value;
      setSrsStreams(streams);
      const activeRoomStreams = streams.filter(
        (stream) => stream.active !== false && stream.name.startsWith('room_'),
      );
      if (activeRoomStreams.length > 0) {
        const titleEntries = await Promise.all(
          activeRoomStreams.map(async (stream) => {
            try {
              const raw = await api.enterLiveRoom(stream.name);
              const title = typeof raw.room?.title === 'string' ? raw.room.title.trim() : '';
              return [stream.name, title] as const;
            } catch {
              return [stream.name, ''] as const;
            }
          }),
        );
        if (!mountedRef.current) {
          return;
        }
        const nextTitles: Record<string, string> = {};
        for (const [roomName, title] of titleEntries) {
          if (title !== '') {
            nextTitles[roomName] = title;
          }
        }
        setRoomTitles(nextTitles);
      }
    } else {
      setSrsStreams([]);
      setSrsError(
        srsResult.reason instanceof Error
          ? srsResult.reason.message
          : 'SRS 活跃流探测失败',
      );
    }
    setLoading(false);
  }, []);

  useEffect(() => {
    void loadData();
  }, [loadData]);

  const { liveCards, vodCards } = useMemo(() => {
    const streamByRoom = new Map(srsStreams.map((stream) => [stream.name, stream]));
    const lives = mergeLiveCards(
      srsStreams.map((stream) => srsStreamToLiveRoom(stream)),
      [],
    ).map((card) => {
      const stream = streamByRoom.get(card.roomId);
      if (!stream) {
        return card;
      }
      const meta = formatSrsStreamMeta(stream);
      const tags = [
        meta,
        `${stream.app}/${stream.name}`,
      ].filter((tag) => tag !== '');
      return {
        ...card,
        title: roomTitles[stream.name] || `真实直播间 · ${stream.name.replace(/^room_/, '')}`,
        anchor: 'SRS 推流中',
        tags,
        isPk: false,
        source: 'backend' as const,
        liveStatus: 'live',
      };
    });
    const readyVideos = backendVideos.filter((video) => video.status === 'ready');
    const vods = mergeVodCards(readyVideos, []);
    return { liveCards: lives, vodCards: vods };
  }, [backendVideos, srsStreams, roomTitles]);

  const filteredLive = useMemo(
    () => filterCards(liveCards, category, searchQuery),
    [liveCards, category, searchQuery],
  );
  const filteredVod = useMemo(
    () => filterCards(vodCards, category, searchQuery),
    [vodCards, category, searchQuery],
  );
  const feed = useMemo(() => mixFeed(filteredLive, filteredVod), [filteredLive, filteredVod]);

  const activeSlide = HERO_SLIDES[slideIndex] ?? HERO_SLIDES[0];
  const activeLiveRoomId = srsStreams[0]?.name;
  const heroLiveHref = buildLivePath(activeLiveRoomId);
  const activeCam = activeSlide
    ? activeSlide.cameras[camIndex % activeSlide.cameras.length] ?? activeSlide.cameras[0]
    : undefined;

  useEffect(() => {
    setCamIndex(0);
  }, [slideIndex]);

  useEffect(() => {
    if (reducedMotion || heroPaused) {
      return undefined;
    }
    const timer = window.setInterval(() => {
      setSlideIndex((prev) => (prev + 1) % HERO_SLIDES.length);
    }, 7000);
    return () => window.clearInterval(timer);
  }, [reducedMotion, heroPaused]);

  const go = (to: string) => (event: MouseEvent<HTMLAnchorElement>) => {
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) {
      return;
    }
    event.preventDefault();
    navigate(to);
  };

  const stepSlide = (delta: number): void => {
    setSlideIndex((prev) => (prev + delta + HERO_SLIDES.length) % HERO_SLIDES.length);
  };

  const cycleCamera = (): void => {
    if (!activeSlide) {
      return;
    }
    setCamIndex((prev) => (prev + 1) % activeSlide.cameras.length);
  };

  return (
    <div className="page home-page">
      {activeSlide && activeCam ? (
        <section
          className="hero-banner"
          aria-label="焦点直播轮播"
          onMouseEnter={() => setHeroPaused(true)}
          onMouseLeave={() => setHeroPaused(false)}
        >
          <div className="hero-copy" key={activeSlide.id}>
            <div className="hero-badges">
              <LiveBadge label={`LIVE · ${formatCount(activeSlide.viewers)}在线`} />
              <span className="hero-4k-badge">4K HDR</span>
            </div>
            <h1 className="hero-title">{activeSlide.title}</h1>
            <p className="hero-subtitle">{activeSlide.subtitle}</p>
            <p className="hero-desc">{activeSlide.description}</p>
            <div className="hero-actions">
              <a
                href={heroLiveHref}
                className="btn btn-primary btn-lg"
                onClick={go(heroLiveHref)}
              >
                <Play size={18} aria-hidden="true" fill="currentColor" />
                <span>立即观看</span>
              </a>
              <button type="button" className="btn btn-secondary btn-lg" onClick={cycleCamera}>
                <Layers size={17} aria-hidden="true" />
                <span>多视角观看</span>
              </button>
            </div>
            <div className="hero-tags">
              {activeSlide.tags.map((tag) => (
                <span key={tag} className="hero-tag">
                  {tag}
                </span>
              ))}
            </div>
          </div>

          <div className="hero-media">
            <MediaCover
              key={`${activeSlide.id}-${activeCam.id}`}
              cover={{
                scene: activeCam.scene,
                hue: heroHue(activeSlide, activeCam.id),
                accent: activeCam.accent,
                secondary: activeSlide.id.includes('jazz') ? '#6366F1' : '#06B6D4',
                seed: `${activeSlide.id}-${activeCam.id}`,
              }}
              className="hero-cover"
              label={`${activeSlide.title} ${activeCam.label}`}
            >
              <div className="hero-media-grade" aria-hidden="true" />
              <div className="hero-cam-strip" role="group" aria-label="多机位切换">
                {activeSlide.cameras.map((camera, index) => (
                  <button
                    key={camera.id}
                    type="button"
                    className={`hero-cam-thumb ${index === camIndex % activeSlide.cameras.length ? 'is-active' : ''}`.trim()}
                    aria-label={`切换机位 ${camera.label}`}
                    aria-pressed={index === camIndex % activeSlide.cameras.length}
                    onClick={() => setCamIndex(index)}
                  >
                    <MediaCover
                      cover={{
                        scene: camera.scene,
                        hue: heroHue(activeSlide, camera.id),
                        accent: camera.accent,
                        secondary: '#06B6D4',
                        seed: `${activeSlide.id}-${camera.id}-thumb`,
                      }}
                      className="hero-cam-cover"
                    />
                    <span className="hero-cam-label">{camera.label}</span>
                  </button>
                ))}
              </div>
              <div className="hero-slide-controls">
                <button type="button" className="hero-arrow" aria-label="上一场焦点直播" onClick={() => stepSlide(-1)}>
                  <ChevronLeft size={18} aria-hidden="true" />
                </button>
                <div className="hero-dots" role="tablist" aria-label="轮播指示">
                  {HERO_SLIDES.map((slide, index) => (
                    <button
                      key={slide.id}
                      type="button"
                      role="tab"
                      aria-selected={index === slideIndex}
                      aria-label={`切换到 ${slide.title}`}
                      className={`hero-dot ${index === slideIndex ? 'is-active' : ''}`.trim()}
                      onClick={() => setSlideIndex(index)}
                    />
                  ))}
                </div>
                <button type="button" className="hero-arrow" aria-label="下一场焦点直播" onClick={() => stepSlide(1)}>
                  <ChevronRight size={18} aria-hidden="true" />
                </button>
              </div>
            </MediaCover>
          </div>
        </section>
      ) : null}

      <section className="lobby-toolbar" aria-label="内容筛选">
        <div className="category-pills" role="tablist" aria-label="内容分类">
          {CATEGORIES.map((option) => (
            <button
              key={option.id}
              type="button"
              role="tab"
              aria-selected={category === option.id}
              className={`category-pill ${category === option.id ? 'is-active' : ''}`.trim()}
              onClick={() => setCategory(option.id)}
            >
              {option.label}
            </button>
          ))}
        </div>
        <div className="lobby-meta">
          {searchQuery ? (
            <span className="lobby-search-note">
              搜索 “{searchQuery}” · {feed.length} 个结果
            </span>
          ) : (
            <span className="lobby-count tabular-nums">
              {feed.length} 个直播间与片源
            </span>
          )}
        </div>
      </section>

      {historyItems.length > 0 ? (
        <section className="continue-watching" aria-label="继续观看">
          <div className="continue-watching-head">
            <h2 className="continue-watching-title">
              <History size={16} aria-hidden="true" />
              <span>继续观看</span>
            </h2>
            <a href="/history" className="continue-watching-all" onClick={go('/history')}>
              <span>查看全部</span>
              <ChevronRight size={14} aria-hidden="true" />
            </a>
          </div>
          <div className="continue-watching-track">
            {historyItems.slice(0, 6).map((item) => {
              const completed = item.completed;
              const href = buildVodPath(
                item.videoId,
                item.episode,
                completed ? undefined : item.positionSec,
              );
              const title = item.title.trim() !== '' ? item.title.trim() : item.videoId;
              const progressWidth = completed ? 100 : clamp(item.progressPercent, 0, 100);
              const episodePrefix =
                item.episode > 1 ? `第 ${String(item.episode).padStart(2, '0')} 集 · ` : '';
              return (
                <a
                  key={item.videoId}
                  href={href}
                  className="continue-card"
                  onClick={go(href)}
                  aria-label={`${completed ? '重新观看' : '继续观看'} ${title}`}
                >
                  <div className="continue-card-cover">
                    <MediaCover
                      cover={continueCoverFor(item)}
                      className="continue-card-cover-media"
                      imageUrl={resolveMinioAssetUrl(item.coverPath)}
                      label={title}
                    />
                  </div>
                  <div className="continue-card-body">
                    <span className="continue-card-title">{title}</span>
                    <span className="continue-card-meta tabular-nums">
                      <span>
                        {completed
                          ? '已看完'
                          : `${episodePrefix}上次看到 ${formatDuration(item.positionSec)}`}
                      </span>
                      <span className="continue-card-time">
                        {formatRelativeWatchTime(item.watchedAtUnix)}
                      </span>
                    </span>
                  </div>
                  <span className="continue-card-progress" aria-hidden="true">
                    <span style={{ width: `${progressWidth}%` }} />
                  </span>
                </a>
              );
            })}
          </div>
        </section>
      ) : null}

      {loadError || srsError ? (
        <div className="inline-alert" role="status">
          <CircleAlert size={18} aria-hidden="true" />
          <div className="inline-alert-text">
            <strong>真实直播 / 点播接口暂不可用</strong>
            <span>
              请确认 bff-web、SRS 与 MinIO 已启动
              {loadError ? `（BFF：${loadError}）` : ''}
              {srsError ? `（SRS：${srsError}）` : ''}
            </span>
          </div>
          <button type="button" className="btn btn-secondary btn-sm" onClick={() => void loadData()}>
            <RefreshCw size={14} aria-hidden="true" />
            <span>重试</span>
          </button>
        </div>
      ) : null}

      {loading && backendVideos.length === 0 && srsStreams.length === 0 ? (
        <div className="media-grid" aria-busy="true" aria-label="正在加载内容">
          {Array.from({ length: 8 }, (_, index) => (
            <div key={`skeleton-${index}`} className="media-card skeleton-card">
              <div className="skeleton-cover" />
              <div className="skeleton-line skeleton-line-long" />
              <div className="skeleton-line skeleton-line-short" />
            </div>
          ))}
        </div>
      ) : feed.length === 0 ? (
        <div className="empty-state">
          <SearchX size={34} aria-hidden="true" />
          <h2>没有找到匹配的内容</h2>
          <p>
            {srsStreams.length === 0 && backendVideos.length === 0
              ? '当前没有 SRS 活跃直播流或 MinIO 已就绪点播媒资，请先在开播控台推流或上传工作台直传视频。'
              : '试试切换分类或搜索其它关键词。'}
          </p>
          <button type="button" className="btn btn-secondary" onClick={() => navigate('/')}>
            重置筛选
          </button>
        </div>
      ) : (
        <div className="media-grid">
          {feed.map((item) =>
            item.kind === 'live' ? (
              <LiveCard key={item.key} card={item.live} go={go} />
            ) : (
              <VodCard key={item.key} card={item.vod} go={go} />
            ),
          )}
        </div>
      )}

      {loading && (backendVideos.length > 0 || srsStreams.length > 0) ? (
        <div className="loading-inline" role="status">
          <Spinner size={16} />
          <span>正在同步最新媒资…</span>
        </div>
      ) : null}
    </div>
  );
}

function LiveCard({
  card,
  go,
}: {
  card: LiveCardModel;
  go: (to: string) => (event: MouseEvent<HTMLAnchorElement>) => void;
}) {
  const href = buildLivePath(card.roomId);
  return (
    <a href={href} className="media-card live-card" onClick={go(href)}>
      <div className="media-card-cover">
        <MediaCover cover={card.cover} className="card-cover" />
        <span className="card-badge card-badge-live">
          <span className="live-dot" aria-hidden="true" />
          <span className="tabular-nums">LIVE · {formatCount(card.viewers)}</span>
        </span>
        {card.isPk ? <span className="card-badge card-badge-pk">连麦PK</span> : null}
        {card.source === 'backend' ? <span className="card-badge card-badge-new">新开播</span> : null}
      </div>
      <div className="media-card-body">
        <h3 className="media-card-title">{card.title}</h3>
        <div className="media-card-footer">
          <span className="media-card-host">
            <Avatar name={card.anchor} hue={hashString(card.anchor) % 360} size={22} />
            <span>{card.anchor}</span>
          </span>
          <span className="media-card-tags">{card.tags.slice(0, 2).join(' · ')}</span>
        </div>
      </div>
    </a>
  );
}

function VodCard({
  card,
  go,
}: {
  card: VodCardModel;
  go: (to: string) => (event: MouseEvent<HTMLAnchorElement>) => void;
}) {
  const href = buildVodPath(card.id);
  const resolutionTag = card.resolution.includes('4K') ? '4K' : card.resolution || 'HD';
  const hostHue = hashString(card.title) % 360;
  const localTag = card.tags.find((tag) => tag.includes('本地真实片源'));
  const coverImageUrl = resolveMinioAssetUrl(card.coverImageUrl);
  return (
    <a href={href} className="media-card vod-card" onClick={go(href)}>
      <div className="media-card-cover">
        <MediaCover
          cover={card.cover}
          className="card-cover"
          imageUrl={coverImageUrl}
          label={card.title}
        />
        <span className="card-badge card-badge-quality">
          {card.drm ? '4K · DRM' : resolutionTag}
        </span>
        {localTag ? <span className="card-badge card-badge-local">{localTag}</span> : null}
        <span className="card-badge card-badge-duration tabular-nums">{formatDuration(card.durationSec)}</span>
        {card.isNew ? <span className="card-badge card-badge-new card-badge-new-vod">新上传</span> : null}
      </div>
      <div className="media-card-body">
        <h3 className="media-card-title">{card.title}</h3>
        <div className="media-card-footer">
          <span className="media-card-host">
            <Avatar name={card.title} hue={hostHue} size={22} />
            <span>STREAMING 片库</span>
          </span>
          <span className="media-card-tags">{card.rating.toFixed(1)} 分</span>
        </div>
      </div>
    </a>
  );
}
