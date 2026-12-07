import { Link } from 'react-router-dom';
import type { LiveRoom } from '@/entities/live/types';
import { formatCount } from '@/shared/lib/datetime';
import { LIVE_STATUS_TEXT, textOf } from '@/shared/lib/status';
import { DefaultCover } from '@/shared/ui/DefaultCover';
import { Icon } from '@/shared/ui/Icon';

interface Props {
  room: LiveRoom;
  ownerName?: string;
}

/** B 站风格无框直播卡片：与 VideoCard 保持一致的 6px 封面与底部渐变条。 */
export function LiveCard({ room, ownerName }: Props) {
  return (
    <Link to={`/streams/${room.roomId}`} className="group block">
      <div className="relative aspect-video w-full overflow-hidden rounded-[6px] bg-subtle">
        <DefaultCover
          seed={String(room.roomId || room.title)}
          kind="live"
          className="absolute inset-0 h-full w-full"
        />

        {room.coverUrl && (
          <img
            src={room.coverUrl}
            alt={room.title}
            loading="lazy"
            className="relative h-full w-full object-cover transition-transform duration-200 group-hover:scale-[1.03]"
            onError={(event) => {
              event.currentTarget.style.display = 'none';
            }}
          />
        )}

        {room.status === 'LIVING' ? (
          <span className="absolute left-2 top-2 flex items-center gap-1 rounded-[4px] bg-brand px-1.5 py-0.5 text-[11px] font-medium text-white shadow-sm">
            <span className="h-1.5 w-1.5 animate-pulse rounded-full bg-white" />
            直播中
          </span>
        ) : (
          <span className="absolute left-2 top-2 rounded-[4px] bg-black/65 px-1.5 py-0.5 text-[11px] text-white">
            {textOf(LIVE_STATUS_TEXT, room.status)}
          </span>
        )}

        <div className="bili-cover-mask pointer-events-none absolute inset-x-0 bottom-0 flex h-[36px] items-end justify-between px-2.5 pb-1.5 text-[12px] text-white">
          <span className="inline-flex items-center gap-1 tabular-nums">
            <Icon name="eye" size={13} />
            {formatCount(room.onlineCount)} 人气
          </span>
          <span className="rounded-[4px] bg-black/50 px-1.5 py-0.5 text-[11px]">LIVE</span>
        </div>
      </div>

      <div className="mt-2 space-y-1">
        <h3 className="line-clamp-1 text-[15px] font-medium leading-[21px] text-ink transition-colors group-hover:text-brand">
          {room.title}
        </h3>
        <p className="flex items-center gap-1.5 text-[13px] leading-[18px] text-ink-tertiary">
          <Icon name="up-badge" size={16} className="shrink-0" />
          <span className="truncate">{ownerName || `UID ${room.ownerId}`}</span>
          <span>·</span>
          <span className="shrink-0 tabular-nums">{formatCount(room.onlineCount)} 人在线</span>
        </p>
      </div>
    </Link>
  );
}
