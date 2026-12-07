import { useState } from 'react';
import { Link, useNavigate, useParams } from 'react-router-dom';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useAuthStore } from '@/features/auth/store';
import { fetchInteraction, setFavorited, setLiked } from '@/entities/video/api';
import { usePlayInfo, useVideo, useVideos } from '@/entities/video/queries';
import { useProfiles } from '@/entities/user/queries';
import { setFollowing, fetchRelationship, type FollowState } from '@/entities/user/api';
import { describeError } from '@/shared/api/errors';
import { formatCount, formatDate, relativeTime } from '@/shared/lib/datetime';
import { textOf, VIDEO_STATUS_TEXT } from '@/shared/lib/status';
import { useDanmaku } from '@/features/danmaku/useDanmaku';
import { useScheduledDanmaku } from '@/features/danmaku/useScheduledDanmaku';
import { DanmakuLayer } from '@/widgets/danmaku-layer/DanmakuLayer';
import { EmptyState } from '@/widgets/empty-state/EmptyState';
import { VideoPlayer } from '@/widgets/player/VideoPlayer';
import { VideoCard } from '@/widgets/video-card/VideoCard';
import { Icon } from '@/shared/ui/Icon';
import { Avatar } from '@/shared/ui/Avatar';

export default function VideoPage() {
  const { id = '' } = useParams();
  const navigate = useNavigate();
  const queryClient = useQueryClient();

  const authStatus = useAuthStore((state) => state.status);
  const videoQuery = useVideo(id);
  const playQuery = usePlayInfo(id);
  const relatedQuery = useVideos({ page: 1, pageSize: 8 });
  const relatedVideos = (relatedQuery.data?.items ?? []).filter((item) => item.id !== id).slice(0, 6);
  const profileIds = [
    ...(videoQuery.data ? [videoQuery.data.ownerId] : []),
    ...relatedVideos.map((item) => item.ownerId),
  ];
  const profilesQuery = useProfiles(profileIds);
  const authorQuery = {
    data: videoQuery.data
      ? profilesQuery.data?.filter((profile) => profile.uid === videoQuery.data?.ownerId)
      : undefined,
  };
  const nameOf = (uid: string) => profilesQuery.data?.find((profile) => profile.uid === uid)?.nickname;

  const interactionQuery = useQuery({
    queryKey: ['video-interaction', id],
    queryFn: () => fetchInteraction(id),
    staleTime: 30_000,
    enabled: Boolean(id),
  });

  // 关注状态只在登录后查：未登录调这个接口会 401
  const relationshipQuery = useQuery({
    queryKey: ['follow-state', videoQuery.data?.ownerId],
    queryFn: () => fetchRelationship(videoQuery.data?.ownerId ?? ''),
    staleTime: 30_000,
    enabled: authStatus === 'authed' && Boolean(videoQuery.data?.ownerId),
  });

  const [pending, setPending] = useState<'like' | 'favorite' | null>(null);
  const [followPending, setFollowPending] = useState(false);
  const [followState, setFollowState] = useState<FollowState | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  // ---------------- 点播弹幕 ----------------
  const [currentTime, setCurrentTime] = useState(0);
  const [danmakuOn, setDanmakuOn] = useState(true);
  const [danmakuDraft, setDanmakuDraft] = useState('');
  const danmaku = useDanmaku({ videoId: id }, Boolean(id));
  const scheduledDanmaku = useScheduledDanmaku(danmaku.items, currentTime, danmakuOn);

  const video = videoQuery.data;
  const author = authorQuery.data?.[0];
  const interaction = interactionQuery.data;

  /** 未登录时跳登录并带回跳地址；返回 false 表示调用方应中止。 */
  function requireLogin(): boolean {
    if (authStatus === 'authed') return true;
    navigate(`/login?returnTo=${encodeURIComponent(`/video/${id}`)}`);
    return false;
  }

  async function toggleLike() {
    if (!requireLogin() || !interaction) return;
    setPending('like');
    setNotice(null);
    try {
      const next = await setLiked(id, !interaction.liked);
      queryClient.setQueryData(['video-interaction', id], next);
    } catch (error) {
      setNotice(describeError(error));
    } finally {
      setPending(null);
    }
  }

  async function toggleFavorite() {
    if (!requireLogin() || !interaction) return;
    setPending('favorite');
    setNotice(null);
    try {
      const next = await setFavorited(id, !interaction.favorited);
      queryClient.setQueryData(['video-interaction', id], next);
      // 收藏/取消后让「我的收藏」重新拉取，避免下一页仍是旧列表
      await queryClient.invalidateQueries({ queryKey: ['videos'] });
      if (next.favorited) setNotice('已收藏，可在「我的空间 · 我的收藏」里找到');
    } catch (error) {
      setNotice(describeError(error));
    } finally {
      setPending(null);
    }
  }

  async function toggleFollow() {
    if (!requireLogin() || !video) return;
    setFollowPending(true);
    setNotice(null);
    const following = followState?.following ?? false;
    try {
      setFollowState(await setFollowing(video.ownerId, !following));
    } catch (error) {
      setNotice(describeError(error));
    } finally {
      setFollowPending(false);
    }
  }

  async function copyLink() {
    try {
      await navigator.clipboard.writeText(window.location.href);
      setNotice('链接已复制');
    } catch {
      setNotice('复制失败，请手动复制地址栏');
    }
  }

  function sendDanmaku() {
    if (!requireLogin()) return;
    const content = danmakuDraft.trim();
    if (!content) return;
    if (danmaku.status !== 'open') {
      setNotice('弹幕连接尚未就绪，请稍后重试');
      return;
    }
    danmaku.send(content, { timeMs: Math.round(currentTime * 1000) });
    setDanmakuDraft('');
  }

  const danmakuStatusText =
    danmaku.status === 'open'
      ? '弹幕已连接'
      : danmaku.status === 'connecting'
        ? '弹幕连接中…'
        : danmaku.status === 'reconnecting'
          ? `弹幕重连中${danmaku.detail ? `（${danmaku.detail}）` : ''}`
          : '弹幕未连接';

  if (videoQuery.isPending) {
    return (
      <div className="grid gap-6 lg:grid-cols-[minmax(0,7fr)_minmax(0,3fr)]">
        <div className="aspect-video w-full animate-[skeleton-pulse_1.2s_ease-in-out_infinite] rounded-md bg-card" />
        <div className="h-48 animate-[skeleton-pulse_1.2s_ease-in-out_infinite] rounded-md bg-card" />
      </div>
    );
  }

  if (videoQuery.isError || !video) {
    return (
      <EmptyState
        title="视频不存在或已下架"
        hint="该视频可能尚未发布、已被删除或链接有误"
      />
    );
  }

  const following = followState?.following ?? relationshipQuery.data?.following ?? false;
  const followerCount =
    followState?.followerCount ??
    relationshipQuery.data?.followerCount ??
    author?.followerCount ??
    0;

  return (
    <div className="grid gap-6 xl:grid-cols-[minmax(0,1fr)_350px]">
      <div className="space-y-4">
        {/* B 站播放页标准顶部：标题与播放/弹幕/时间元信息置顶 */}
        <div className="space-y-1.5">
          <h1 className="text-[20px] font-semibold leading-7 text-ink sm:text-[22px]">
            {video.title}
          </h1>
          <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-meta text-ink-tertiary">
            <span className="inline-flex items-center gap-1 tabular-nums">
              <Icon name="play-outline" size={15} />
              {formatCount(video.viewCount)} 播放
            </span>
            <span className="inline-flex items-center gap-1 tabular-nums">
              <Icon name="danmaku-outline" size={15} />
              {danmaku.items.length} 条弹幕
            </span>
            {video.publishedAt && (
              <span className="inline-flex items-center gap-1">
                <Icon name="clock" size={14} />
                {relativeTime(video.publishedAt)}
              </span>
            )}
            {video.categoryName && (
              <span className="rounded-[4px] bg-subtle px-2 py-0.5 text-ink-secondary">
                {video.categoryName}
              </span>
            )}
            <span>{textOf(VIDEO_STATUS_TEXT, video.status)}</span>
          </div>
        </div>

        {/* 播放器 + 贴合式弹幕发送条（对应 .bpx-player-sending-bar） */}
        <div className="overflow-hidden rounded-[10px] border border-line bg-card shadow-card">
          <div className="relative bg-black">
            <VideoPlayer
              src={playQuery.data?.playbackUrl ?? ''}
              poster={video.coverUrl || undefined}
              targetId={id}
              onTimeUpdate={setCurrentTime}
            />
            {danmakuOn && <DanmakuLayer items={scheduledDanmaku} />}
          </div>

          <div className="flex flex-wrap items-center gap-2.5 border-t border-line bg-card px-3 py-2">
            <span className="hidden text-meta text-ink-tertiary sm:inline">
              已装填 {danmaku.items.length} 条弹幕
            </span>
            <button
              type="button"
              onClick={() => setDanmakuOn((value) => !value)}
              aria-pressed={danmakuOn}
              className={`inline-flex h-8 shrink-0 items-center rounded-[6px] px-3 text-xs font-medium transition-colors ${
                danmakuOn
                  ? 'bg-brand text-white hover:bg-brand-hover'
                  : 'bg-subtle text-ink-secondary hover:text-ink'
              }`}
            >
              弹幕 {danmakuOn ? '开' : '关'}
            </button>
            <input
              value={danmakuDraft}
              onChange={(event) => setDanmakuDraft(event.target.value)}
              onKeyDown={(event) => {
                if (event.key === 'Enter') sendDanmaku();
              }}
              maxLength={50}
              placeholder={authStatus === 'authed' ? '发一条弹幕…' : '登录后发弹幕'}
              disabled={authStatus !== 'authed'}
              className="h-8 min-w-0 flex-1 rounded-[6px] bg-subtle px-3 text-sm text-ink outline-none placeholder:text-ink-tertiary focus:bg-card focus:ring-1 focus:ring-brand disabled:opacity-60"
            />
            <button
              type="button"
              onClick={sendDanmaku}
              disabled={authStatus !== 'authed' || !danmakuDraft.trim()}
              className="h-8 shrink-0 rounded-[6px] bg-brand-blue px-4 text-xs font-medium text-white transition-opacity hover:opacity-90 disabled:cursor-not-allowed disabled:opacity-50"
            >
              发送
            </button>
            <span className="text-meta text-ink-tertiary">{danmakuStatusText}</span>
          </div>
        </div>

        {danmaku.error && <p className="text-meta text-danger">{danmaku.error.message}</p>}

        {/* B 站三连操作栏：不放灰色假按钮，未登录点击会跳登录 */}
        <div className="flex flex-wrap items-center gap-3 border-b border-divider pb-4">
          <button
            type="button"
            onClick={() => void toggleLike()}
            disabled={pending === 'like'}
            aria-pressed={interaction?.liked ?? false}
            className={`inline-flex h-9 items-center gap-2 rounded-full border px-4 text-sm font-medium transition-colors disabled:opacity-60 ${
              interaction?.liked
                ? 'border-brand bg-brand text-white'
                : 'border-line bg-card text-ink-secondary hover:border-brand/40 hover:text-brand'
            }`}
          >
            <Icon name="like" size={17} />
            点赞
            <span className="text-meta opacity-85 tabular-nums">
              {formatCount(interaction?.likeCount ?? 0)}
            </span>
          </button>

          <button
            type="button"
            onClick={() => void toggleFavorite()}
            disabled={pending === 'favorite'}
            aria-pressed={interaction?.favorited ?? false}
            className={`inline-flex h-9 items-center gap-2 rounded-full border px-4 text-sm font-medium transition-colors disabled:opacity-60 ${
              interaction?.favorited
                ? 'border-brand bg-brand text-white'
                : 'border-line bg-card text-ink-secondary hover:border-brand/40 hover:text-brand'
            }`}
          >
            <Icon name="star" size={17} />
            收藏
            <span className="text-meta opacity-85 tabular-nums">
              {formatCount(interaction?.favoriteCount ?? 0)}
            </span>
          </button>

          <button type="button" onClick={() => void copyLink()} className="ui-btn-ghost">
            <Icon name="share" size={16} />
            分享
          </button>

          {notice && <span className="text-meta text-ink-tertiary">{notice}</span>}
        </div>

        <section className="space-y-3 pt-1">
          <p className="whitespace-pre-wrap text-body leading-6 text-ink-secondary">
            {video.description || '这个 UP 主很懒，什么都没写。'}
          </p>
          {video.tags.length > 0 && (
            <div className="flex flex-wrap gap-2">
              {video.tags.map((tag) => (
                <span
                  key={tag}
                  className="rounded-full bg-subtle px-3 py-1 text-meta text-ink-secondary"
                >
                  #{tag}
                </span>
              ))}
            </div>
          )}
        </section>
      </div>

      <aside className="space-y-4">
        <section className="ui-card p-4">
          <div className="flex items-center gap-3">
            <Avatar
              src={author?.avatar}
              alt={author?.nickname ?? 'UP 主'}
              className="h-12 w-12 shrink-0"
            />
            <div className="min-w-0 flex-1">
              <Link
                to={`/user/${video.ownerId}`}
                className="block truncate text-[15px] font-semibold text-ink hover:text-brand"
              >
                {author?.nickname ?? `UID ${video.ownerId}`}
              </Link>
              <p className="mt-0.5 text-meta text-ink-tertiary">
                {formatCount(followerCount)} 粉丝 · {author?.videoCount ?? 0} 个投稿
              </p>
            </div>
          </div>
          {author?.bio && (
            <p className="mt-2.5 line-clamp-2 text-meta text-ink-secondary">{author.bio}</p>
          )}
          <button
            type="button"
            onClick={() => void toggleFollow()}
            disabled={followPending}
            className={`mt-3 h-9 w-full rounded-[8px] text-[13px] font-medium transition-colors disabled:opacity-60 ${
              following
                ? 'border border-line bg-subtle text-ink-secondary hover:bg-hover'
                : 'bg-brand-blue text-white hover:opacity-90'
            }`}
          >
            {following ? '已关注' : `+ 关注 ${formatCount(followerCount)}`}
          </button>
        </section>

        <section className="ui-card space-y-2.5 p-3.5">
          <div className="flex items-center justify-between border-b border-divider pb-2">
            <h2 className="text-[14px] font-semibold text-ink">接下来播放</h2>
            <span className="text-meta text-ink-tertiary">
              创建于 {formatDate(video.createdAt)}
            </span>
          </div>
          {relatedVideos.length > 0 ? (
            <div className="space-y-1.5">
              {relatedVideos.map((item) => (
                <VideoCard
                  key={item.id}
                  video={item}
                  ownerName={nameOf(item.ownerId)}
                  layout="compact"
                />
              ))}
            </div>
          ) : (
            <p className="py-4 text-center text-meta text-ink-tertiary">暂无更多推荐视频</p>
          )}
        </section>
      </aside>
    </div>
  );
}
