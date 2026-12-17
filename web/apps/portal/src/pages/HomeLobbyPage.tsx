import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { MouseEvent } from 'react';
import {
  ChevronLeft,
  ChevronRight,
  CircleAlert,
  Layers,
  Play,
  RefreshCw,
  SearchX,
} from 'lucide-react';
import type { RouteMatch } from '../lib/routes.ts';
import { buildLivePath, buildVodPath } from '../lib/routes.ts';
import type { LiveRoom, VideoAsset } from '../lib/types.ts';
import type { CategoryId, HeroSlide, LiveCardModel, VodCardModel } from '../lib/catalog.ts';
import {
  CATEGORIES,
  DEMO_LIVE_ROOMS,
  DEMO_VOD_ASSETS,
  HERO_SLIDES,
  filterCards,
  mergeLiveCards,
  mergeVodCards,
} from '../lib/catalog.ts';
import { formatCount, formatDuration, hashString } from '../lib/format.ts';
import { api } from '../lib/api.ts';
import { normalizeListVodVideos } from '../lib/adapters.ts';
import { getSafeStorage, readRememberedRooms } from '../lib/sessions.ts';
import { readUploadedVideos, uploadedRecordToVideoAsset } from '../utils/uploadStore.ts';
import { LOCAL_MEDIA_SERIES_ID } from '../lib/localMedia.ts';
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
  const [rememberedRooms, setRememberedRooms] = useState<LiveRoom[]>([]);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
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
    const storage = getSafeStorage();
    setRememberedRooms(readRememberedRooms(storage));
    try {
      const raw = await api.listVodVideos({ page: 1, pageSize: 100 });
      if (!mountedRef.current) {
        return;
      }
      setBackendVideos(normalizeListVodVideos(raw).videos);
    } catch (error) {
      if (!mountedRef.current) {
        return;
      }
      setBackendVideos([]);
      setLoadError(error instanceof Error ? error.message : 'BFF 接口暂不可用');
    } finally {
      if (mountedRef.current) {
        setLoading(false);
      }
    }
  }, []);

  useEffect(() => {
    void loadData();
  }, [loadData]);

  const { liveCards, vodCards } = useMemo(() => {
    const uploaded = readUploadedVideos().map(uploadedRecordToVideoAsset);
    const lives = mergeLiveCards(rememberedRooms, DEMO_LIVE_ROOMS);
    const mergedVods = mergeVodCards([...uploaded, ...backendVideos], DEMO_VOD_ASSETS);
    // Keep the local real MP4 series visible on the default lobby grid even
    // when real backend media assets are present.
    const localIndex = mergedVods.findIndex((card) => card.id === LOCAL_MEDIA_SERIES_ID);
    const vods =
      localIndex > 0
        ? [
            mergedVods[localIndex]!,
            ...mergedVods.slice(0, localIndex),
            ...mergedVods.slice(localIndex + 1),
          ]
        : mergedVods;
    return { liveCards: lives, vodCards: vods };
  }, [backendVideos, rememberedRooms]);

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
                href={buildLivePath(activeSlide.roomId)}
                className="btn btn-primary btn-lg"
                onClick={go(buildLivePath(activeSlide.roomId))}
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

      {loadError ? (
        <div className="inline-alert" role="status">
          <CircleAlert size={18} aria-hidden="true" />
          <div className="inline-alert-text">
            <strong>真实媒资接口暂不可用</strong>
            <span>已自动切换演示片库，稍后可重试拉取 BFF 数据（{loadError}）</span>
          </div>
          <button type="button" className="btn btn-secondary btn-sm" onClick={() => void loadData()}>
            <RefreshCw size={14} aria-hidden="true" />
            <span>重试</span>
          </button>
        </div>
      ) : null}

      {loading && backendVideos.length === 0 ? (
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
          <p>试试切换分类或搜索其它关键词。</p>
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

      {loading && backendVideos.length > 0 ? (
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
  return (
    <a href={href} className="media-card vod-card" onClick={go(href)}>
      <div className="media-card-cover">
        <MediaCover cover={card.cover} className="card-cover" />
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
