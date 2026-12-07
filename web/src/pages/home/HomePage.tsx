import { useEffect, useState } from 'react';
import { Link, useSearchParams } from 'react-router-dom';
import { useCategories } from '@/entities/category/queries';
import { useLivingRooms } from '@/entities/live/queries';
import { useProfiles } from '@/entities/user/queries';
import { useVideos } from '@/entities/video/queries';
import type { Video } from '@/entities/video/types';
import { formatCount } from '@/shared/lib/datetime';
import { DefaultCover } from '@/shared/ui/DefaultCover';
import { Icon } from '@/shared/ui/Icon';
import { Pagination } from '@/shared/ui/Pagination';
import { CardGridSkeleton, EmptyState } from '@/widgets/empty-state/EmptyState';
import { LiveCard } from '@/widgets/live-card/LiveCard';
import { VideoCard } from '@/widgets/video-card/VideoCard';

const PAGE_SIZE = 12;

/**
 * 首页顶部左侧轮播图（对应 B 站 .recommended-swipe）：
 * 占 2 列 × 2 行，上方 16:9 封面舞台 + 底部整合深色标题/圆点/左右翻页栏。
 */
function HeroCarousel({ slides }: { slides: Video[] }) {
  const [index, setIndex] = useState(0);
  const [paused, setPaused] = useState(false);

  const count = slides.length;
  const safeIndex = count > 0 ? index % count : 0;
  const current = slides[safeIndex];

  useEffect(() => {
    if (count <= 1 || paused) return;
    if (window.matchMedia('(prefers-reduced-motion: reduce)').matches) return;
    const timer = window.setInterval(() => {
      setIndex((prev) => (prev + 1) % count);
    }, 5000);
    return () => window.clearInterval(timer);
  }, [count, paused]);

  if (!current) return null;

  return (
    <div
      onMouseEnter={() => setPaused(true)}
      onMouseLeave={() => setPaused(false)}
      className="relative flex flex-col overflow-hidden rounded-[8px] bg-[#201D1C] lg:col-span-2 lg:row-span-2"
    >
      <Link
        to={`/video/${current.id}`}
        className="group relative aspect-video w-full shrink-0 overflow-hidden bg-black"
      >
        <DefaultCover
          seed={String(current.id || current.title)}
          className="absolute inset-0 h-full w-full"
        />
        {current.coverUrl && (
          <img
            src={current.coverUrl}
            alt={current.title}
            className="relative h-full w-full object-cover transition-transform duration-300 group-hover:scale-[1.02]"
            onError={(event) => {
              event.currentTarget.style.display = 'none';
            }}
          />
        )}
        <div className="pointer-events-none absolute inset-x-0 bottom-0 h-16 bg-gradient-to-t from-[#201D1C] via-[#201D1C]/60 to-transparent" />
      </Link>

      {/* 轮播底部整合控制区 */}
      <div className="flex flex-1 flex-col justify-between gap-3 bg-[#201D1C] px-4 pb-4 pt-3 text-white sm:min-h-[96px]">
        <div className="flex items-start justify-between gap-3">
          <Link
            to={`/video/${current.id}`}
            className="line-clamp-1 text-[17px] font-medium leading-6 text-white hover:text-brand-blue"
          >
            {current.title}
          </Link>
          <span className="shrink-0 rounded-[4px] bg-white/15 px-1.5 py-0.5 text-[11px] text-white/85 tabular-nums">
            {formatCount(current.viewCount)} 播放
          </span>
        </div>

        <div className="flex items-center justify-between">
          <div className="flex items-center gap-1.5" role="tablist" aria-label="轮播精选">
            {slides.map((slide, idx) => {
              const active = idx === safeIndex;
              return (
                <button
                  key={slide.id}
                  type="button"
                  role="tab"
                  aria-selected={active}
                  aria-label={`切换到第 ${idx + 1} 项：${slide.title}`}
                  onClick={() => setIndex(idx)}
                  className={`h-2 rounded-full transition-all ${
                    active ? 'w-4 bg-white' : 'w-2 bg-white/40 hover:bg-white/70'
                  }`}
                />
              );
            })}
          </div>

          <div className="flex items-center gap-2">
            <button
              type="button"
              aria-label="上一张"
              onClick={() => setIndex((prev) => (prev - 1 + count) % count)}
              className="grid h-7 w-7 place-items-center rounded-[8px] bg-white/15 text-white transition-colors hover:bg-white/25"
            >
              <Icon name="chevron-left" size={14} />
            </button>
            <button
              type="button"
              aria-label="下一张"
              onClick={() => setIndex((prev) => (prev + 1) % count)}
              className="grid h-7 w-7 place-items-center rounded-[8px] bg-white/15 text-white transition-colors hover:bg-white/25"
            >
              <Icon name="chevron-right" size={14} />
            </button>
          </div>
        </div>
      </div>
    </div>
  );
}

/**
 * 首页：对标 B 站网页端
 * - 频道导航条（左侧 动态/热门 圆标 + 中央分类胶囊网格 + 右侧功能入口）
 * - 首屏推荐区（左 2×2 焦点轮播 + 右 2×2 视频网格 + 右侧悬浮「换一换」）
 * - 4 列无框视频流 + 正在直播区块
 */
export default function HomePage() {
  const [searchParams, setSearchParams] = useSearchParams();
  const categoryId = Number(searchParams.get('categoryId') ?? '') || undefined;
  const page = Math.max(1, Number(searchParams.get('page') ?? '1') || 1);
  const [rollOffset, setRollOffset] = useState(0);

  const categoriesQuery = useCategories();
  const videosQuery = useVideos({ page, pageSize: PAGE_SIZE, categoryId });
  const liveQuery = useLivingRooms(8);

  const rawVideos = videosQuery.data?.items ?? [];
  const videos =
    rollOffset > 0 && rawVideos.length > 1
      ? [...rawVideos.slice(rollOffset % rawVideos.length), ...rawVideos.slice(0, rollOffset % rawVideos.length)]
      : rawVideos;

  const ownerIds = [
    ...videos.map((video) => video.ownerId),
    ...(liveQuery.data ?? []).map((room) => room.ownerId),
  ];
  const profilesQuery = useProfiles(ownerIds);
  const nameOf = (uid: string) => profilesQuery.data?.find((profile) => profile.uid === uid)?.nickname;

  const total = videosQuery.data?.total ?? 0;
  const totalPages = Math.max(1, Math.ceil(total / PAGE_SIZE));

  function selectCategory(id?: number) {
    setRollOffset(0);
    const next = new URLSearchParams(searchParams);
    if (id) next.set('categoryId', String(id));
    else next.delete('categoryId');
    next.delete('page');
    setSearchParams(next, { replace: true });
  }

  function goPage(next: number) {
    setRollOffset(0);
    const params = new URLSearchParams(searchParams);
    if (next <= 1) params.delete('page');
    else params.set('page', String(next));
    setSearchParams(params);
    window.scrollTo({ top: 0, behavior: 'smooth' });
  }

  function handleShuffle() {
    if (rawVideos.length > 1) {
      setRollOffset((prev) => (prev + 4) % rawVideos.length);
    } else {
      void videosQuery.refetch();
    }
  }

  const showHero = page === 1 && videos.length >= 4 && !categoryId;
  const heroSlides = showHero
    ? videos.length >= 8
      ? videos.slice(4, Math.min(9, videos.length))
      : videos.slice(0, Math.min(5, videos.length))
    : [];
  const heroRightCards = showHero ? videos.slice(0, 4) : [];
  const restVideos = showHero ? videos.slice(4) : videos;

  return (
    <div className="space-y-6">
      {/* B 站式频道区：左圆标 + 中央两行胶囊 + 右侧快捷功能 */}
      <section
        aria-label="分类"
        className="flex items-center justify-between gap-4 border-b border-divider pb-4 lg:border-b-0 lg:pb-1"
      >
        {/* 左侧 动态 / 热门 圆形入口 */}
        <div className="hidden shrink-0 items-center gap-4 lg:flex">
          <Link to="/space" className="group flex flex-col items-center gap-1.5">
            <span className="grid h-[42px] w-[42px] place-items-center rounded-full bg-[#FF9212] text-white shadow-sm transition-transform group-hover:scale-105">
              <Icon name="pinwheel" size={20} />
            </span>
            <span className="text-[12px] text-ink-secondary group-hover:text-ink">动态</span>
          </Link>
          <Link to="/streams" className="group flex flex-col items-center gap-1.5">
            <span className="grid h-[42px] w-[42px] place-items-center rounded-full bg-brand text-white shadow-sm transition-transform group-hover:scale-105">
              <Icon name="flame" size={20} />
            </span>
            <span className="text-[12px] text-ink-secondary group-hover:text-ink">热门</span>
          </Link>
        </div>

        {/* 中央分类胶囊（移动端横向滚动，桌面端紧凑网格） */}
        <div className="no-scrollbar flex min-w-0 flex-1 gap-2 overflow-x-auto lg:flex-wrap">
          <button
            type="button"
            onClick={() => selectCategory(undefined)}
            className={`ui-chip lg:min-w-[72px] ${categoryId ? '' : 'ui-chip-active'}`}
          >
            全部
          </button>
          {(categoriesQuery.data ?? []).map((category) => (
            <button
              key={category.id}
              type="button"
              onClick={() => selectCategory(category.id)}
              className={`ui-chip lg:min-w-[72px] ${
                categoryId === category.id ? 'ui-chip-active' : ''
              }`}
            >
              {category.name}
            </button>
          ))}
        </div>

        {/* 右侧 2 行快捷频道 */}
        <div className="hidden shrink-0 grid-cols-3 gap-x-4 gap-y-2 border-l border-divider pl-5 text-[13px] text-ink-secondary xl:grid">
          <Link to="/streams" className="inline-flex items-center gap-1 hover:text-brand-blue">
            <Icon name="live" size={14} />
            直播
          </Link>
          <Link to="/shop" className="inline-flex items-center gap-1 hover:text-brand-blue">
            <Icon name="shop" size={14} />
            商城
          </Link>
          <Link to="/upload" className="inline-flex items-center gap-1 hover:text-brand-blue">
            <Icon name="upload" size={14} />
            投稿
          </Link>
          <Link to="/studio/videos" className="inline-flex items-center gap-1 hover:text-brand-blue">
            <Icon name="settings" size={14} />
            创作
          </Link>
          <Link to="/orders" className="inline-flex items-center gap-1 hover:text-brand-blue">
            <Icon name="order" size={14} />
            订单
          </Link>
          <Link to="/space" className="inline-flex items-center gap-1 hover:text-brand-blue">
            <Icon name="user" size={14} />
            空间
          </Link>
        </div>
      </section>

      {/* 主推荐视频区 */}
      <section aria-labelledby="video-heading" className="space-y-5">
        <div className="flex items-baseline justify-between">
          <div className="flex items-center gap-2.5">
            <h2 id="video-heading" className="text-h1 font-semibold text-ink">
              推荐
            </h2>
            {categoryId && (
              <button
                type="button"
                onClick={() => selectCategory(undefined)}
                className="text-meta text-brand-blue hover:underline"
              >
                返回全部
              </button>
            )}
          </div>
          <div className="flex items-center gap-3">
            {showHero && (
              <button
                type="button"
                onClick={handleShuffle}
                title="换一换推荐顺序"
                className="inline-flex items-center gap-1.5 rounded-[8px] border border-line bg-card px-2.5 py-1 text-xs text-ink-secondary transition-colors hover:bg-subtle hover:text-ink 2xl:hidden"
              >
                <Icon name="refresh" size={13} />
                换一换
              </button>
            )}
            {videosQuery.data && (
              <span className="text-meta text-ink-tertiary">
                共 {videosQuery.data.total} 个视频 · 第 {page} / {totalPages} 页
              </span>
            )}
          </div>
        </div>

        {videosQuery.isPending && <CardGridSkeleton count={PAGE_SIZE} />}

        {videosQuery.isError && (
          <EmptyState
            title="视频加载失败"
            hint={(videosQuery.error as Error)?.message}
            action={
              <button
                type="button"
                onClick={() => void videosQuery.refetch()}
                className="ui-btn-primary"
              >
                重试
              </button>
            }
          />
        )}

        {videosQuery.isSuccess && videos.length === 0 && (
          <EmptyState title="还没有视频" hint="换个分类看看，或稍后再来逛逛" />
        )}

        {videosQuery.isSuccess && videos.length > 0 && (
          <>
            {showHero && (
              <div className="relative">
                <div className="grid grid-cols-1 gap-x-5 gap-y-6 sm:grid-cols-2 lg:grid-cols-4">
                  <HeroCarousel slides={heroSlides} />
                  {heroRightCards.map((video) => (
                    <VideoCard
                      key={`hero-${video.id}`}
                      video={video}
                      ownerName={nameOf(video.ownerId)}
                    />
                  ))}
                </div>

                {/* 右侧边缘「换一换」悬浮竖条（2xl 超宽屏悬浮右侧，其余宽度显示在标题栏） */}
                <button
                  type="button"
                  onClick={handleShuffle}
                  title="换一换推荐顺序"
                  className="hidden items-center gap-1.5 rounded-[8px] border border-line bg-card px-1.5 py-3 text-xs text-ink-secondary transition-colors hover:bg-subtle hover:text-ink 2xl:absolute 2xl:-right-12 2xl:top-0 2xl:inline-flex 2xl:w-9 2xl:flex-col"
                >
                  <Icon name="refresh" size={14} />
                  <span className="writing-vertical">换一换</span>
                </button>
              </div>
            )}

            {restVideos.length > 0 && (
              <div className="grid grid-cols-1 gap-x-5 gap-y-6 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4">
                {restVideos.map((video) => (
                  <VideoCard key={video.id} video={video} ownerName={nameOf(video.ownerId)} />
                ))}
              </div>
            )}

            <Pagination page={page} totalPages={totalPages} onChange={goPage} className="pt-2" />
          </>
        )}
      </section>

      {/* 正在直播分区 */}
      {(liveQuery.isPending || (liveQuery.data?.length ?? 0) > 0) && (
        <section aria-labelledby="live-heading" className="space-y-4 border-t border-divider pt-6">
          <div className="flex items-center justify-between">
            <div className="flex items-center gap-2">
              <span className="h-2.5 w-2.5 rounded-full bg-brand" />
              <h2 id="live-heading" className="text-h1 font-semibold text-ink">
                正在直播
              </h2>
            </div>
            <Link
              to="/streams"
              className="inline-flex items-center gap-1 rounded-[8px] border border-line px-3 py-1 text-meta text-ink-secondary transition-colors hover:bg-subtle hover:text-ink"
            >
              查看更多
              <Icon name="chevron-right" size={14} />
            </Link>
          </div>

          {liveQuery.isPending ? (
            <CardGridSkeleton count={4} />
          ) : (
            <div className="grid grid-cols-1 gap-x-5 gap-y-6 sm:grid-cols-2 lg:grid-cols-4">
              {(liveQuery.data ?? []).map((room) => (
                <LiveCard key={room.roomId} room={room} ownerName={nameOf(room.ownerId)} />
              ))}
            </div>
          )}
        </section>
      )}
    </div>
  );
}
