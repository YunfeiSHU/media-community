import { Link } from 'react-router-dom';
import type { Video } from '@/entities/video/types';
import { formatCount, formatDuration, relativeTime } from '@/shared/lib/datetime';
import { DefaultCover } from '@/shared/ui/DefaultCover';
import { Icon } from '@/shared/ui/Icon';

interface Props {
  video: Video;
  ownerName?: string;
  /** grid: 首页/搜索无框视频流卡片；compact: 播放页右侧连播列表横向小卡 */
  layout?: 'grid' | 'compact';
}

/**
 * B 站风格无框视频卡片：
 * - 16:9 圆角缩略图 + 底部渐变统计遮罩（播放图标/分区/时长）
 * - 标题 2 行，hover 亮起 B 站蓝 `#00AEEC`
 * - 元信息行带 UP 徽标 + 作者 + 发布时间
 */
export function VideoCard({ video, ownerName, layout = 'grid' }: Props) {
  const author = ownerName || `UID ${video.ownerId}`;

  if (layout === 'compact') {
    return (
      <Link
        to={`/video/${video.id}`}
        className="group flex items-start gap-2.5 rounded-[8px] p-1 transition-colors hover:bg-subtle"
      >
        <div className="relative aspect-video w-[142px] shrink-0 overflow-hidden rounded-[6px] bg-subtle">
          <DefaultCover
            seed={String(video.id || video.title)}
            className="absolute inset-0 h-full w-full"
          />
          {video.coverUrl && (
            <img
              src={video.coverUrl}
              alt={video.title}
              loading="lazy"
              decoding="async"
              className="relative h-full w-full object-cover transition-transform duration-200 group-hover:scale-[1.03]"
              onError={(event) => {
                event.currentTarget.style.display = 'none';
              }}
            />
          )}
          {video.durationSec > 0 && (
            <span className="absolute bottom-1 right-1 rounded-[4px] bg-black/75 px-1.5 py-0.5 text-[11px] leading-none tabular-nums text-white">
              {formatDuration(video.durationSec)}
            </span>
          )}
        </div>

        <div className="min-w-0 flex-1 space-y-1">
          <h3 className="line-clamp-2 text-[14px] font-medium leading-[19px] text-ink transition-colors group-hover:text-brand-blue">
            {video.title}
          </h3>
          <p className="flex items-center gap-1 text-[12px] leading-[16px] text-ink-tertiary">
            <Icon name="up-badge" size={14} className="shrink-0" />
            <span className="truncate">{author}</span>
          </p>
          <p className="flex items-center gap-2 text-[12px] leading-[16px] text-ink-tertiary tabular-nums">
            <span className="inline-flex items-center gap-1">
              <Icon name="play-outline" size={12} />
              {formatCount(video.viewCount)}
            </span>
            {video.publishedAt && <span>{relativeTime(video.publishedAt)}</span>}
          </p>
        </div>
      </Link>
    );
  }

  return (
    <Link to={`/video/${video.id}`} className="group block">
      <div className="relative aspect-video w-full overflow-hidden rounded-[6px] bg-subtle">
        <DefaultCover
          seed={String(video.id || video.title)}
          className="absolute inset-0 h-full w-full"
        />

        {video.coverUrl && (
          <img
            src={video.coverUrl}
            alt={video.title}
            loading="lazy"
            decoding="async"
            className="relative h-full w-full object-cover transition-transform duration-200 group-hover:scale-[1.03]"
            onError={(event) => {
              event.currentTarget.style.display = 'none';
            }}
          />
        )}

        {/* 底部 38px 渐变统计遮罩 */}
        <div className="bili-cover-mask pointer-events-none absolute inset-x-0 bottom-0 flex h-[38px] items-end justify-between px-2.5 pb-1.5 text-[12px] leading-none text-white">
          <div className="flex items-center gap-2.5 tabular-nums">
            <span className="inline-flex items-center gap-1">
              <Icon name="play-outline" size={14} />
              {formatCount(video.viewCount)}
            </span>
            {video.categoryName && (
              <span className="inline-flex items-center gap-1 opacity-90">
                <Icon name="danmaku-outline" size={14} />
                {video.categoryName}
              </span>
            )}
          </div>
          {video.durationSec > 0 && (
            <span className="tabular-nums">{formatDuration(video.durationSec)}</span>
          )}
        </div>
      </div>

      <div className="mt-2 space-y-1">
        <h3 className="line-clamp-2 min-h-[42px] text-[15px] font-medium leading-[21px] text-ink transition-colors group-hover:text-brand-blue">
          {video.title}
        </h3>
        <p className="flex items-center gap-1.5 text-[13px] leading-[18px] text-ink-tertiary">
          <Icon
            name="up-badge"
            size={16}
            className="shrink-0 text-ink-tertiary transition-colors group-hover:text-brand-blue"
          />
          <span className="truncate transition-colors group-hover:text-brand-blue">{author}</span>
          {video.publishedAt && (
            <>
              <span className="shrink-0">·</span>
              <span className="shrink-0">{relativeTime(video.publishedAt)}</span>
            </>
          )}
        </p>
      </div>
    </Link>
  );
}
