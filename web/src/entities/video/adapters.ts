import { normalizePage as normalizePageWith, type Page } from '@/shared/api/errors';
import { parseServerDate } from '@/shared/lib/datetime';
import type { Video, VideoDTO, VideoPageDTO, VideoStatus } from './types';

const STATUSES: VideoStatus[] = ['DRAFT', 'TRANSCODING', 'READY', 'PUBLISHED', 'OFFLINE', 'FAILED'];

export function toVideo(dto: VideoDTO): Video {
  const status = STATUSES.includes(dto.status as VideoStatus)
    ? (dto.status as VideoStatus)
    : 'DRAFT';

  return {
    id: String(dto.id ?? ''),
    title: dto.title ?? '未命名视频',
    description: dto.description ?? '',
    ownerId: dto.ownerId ?? '',
    categoryId: dto.categoryId ?? null,
    categoryName: dto.categoryName ?? '',
    tags: dto.tags ?? [],
    coverUrl: dto.coverUrl ?? '',
    durationSec: dto.duration ?? 0,
    status,
    viewCount: dto.viewCount ?? 0,
    publishedAt: parseServerDate(dto.publishedAt),
    createdAt: parseServerDate(dto.createdAt),
  };
}

export function normalizePage(dto: VideoPageDTO): Page<Video> {
  return normalizePageWith(dto, toVideo);
}
