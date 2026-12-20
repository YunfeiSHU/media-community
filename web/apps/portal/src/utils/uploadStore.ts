/** Local persistence for uploads created in the studio (cross-page demo bridge). */

import type { VideoAsset, VideoStatus } from '../lib/types.ts';
import { getSafeStorage } from '../lib/sessions.ts';
import type { StorageLike } from '../lib/sessions.ts';

export const UPLOADED_VIDEOS_KEY = 'portal.uploadedVideos.v1';

export interface UploadedVideoRecord {
  videoId: string;
  title: string;
  filename: string;
  sizeBytes: number;
  sha256: string;
  drmEnabled: boolean;
  hevcEnabled: boolean;
  workflowId: string;
  status: VideoStatus;
  createdAtUnix: number;
}

function normalizeStatus(raw: unknown): VideoStatus {
  switch (raw) {
    case 'uploading':
    case 'transcoding':
    case 'auditing':
    case 'ready':
    case 'blocked':
    case 'failed':
      return raw;
    default:
      return 'unknown';
  }
}

export function readUploadedVideos(storage: StorageLike | null = getSafeStorage()): UploadedVideoRecord[] {
  if (!storage) {
    return [];
  }
  try {
    const raw = storage.getItem(UPLOADED_VIDEOS_KEY);
    if (!raw) {
      return [];
    }
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed)) {
      return [];
    }
    const records: UploadedVideoRecord[] = [];
    for (const item of parsed) {
      if (!item || typeof item !== 'object') {
        continue;
      }
      const record = item as Partial<UploadedVideoRecord>;
      if (typeof record.videoId !== 'string' || record.videoId.trim() === '') {
        continue;
      }
      records.push({
        videoId: record.videoId,
        title: typeof record.title === 'string' ? record.title : '未命名视频',
        filename: typeof record.filename === 'string' ? record.filename : 'video.mp4',
        sizeBytes: typeof record.sizeBytes === 'number' && Number.isFinite(record.sizeBytes) ? record.sizeBytes : 0,
        sha256: typeof record.sha256 === 'string' ? record.sha256 : '',
        drmEnabled: record.drmEnabled === true,
        hevcEnabled: record.hevcEnabled === true,
        workflowId: typeof record.workflowId === 'string' ? record.workflowId : '',
        status: normalizeStatus(record.status),
        createdAtUnix:
          typeof record.createdAtUnix === 'number' && Number.isFinite(record.createdAtUnix)
            ? record.createdAtUnix
            : Math.floor(Date.now() / 1000),
      });
    }
    return records;
  } catch {
    return [];
  }
}

export function writeUploadedVideos(
  records: readonly UploadedVideoRecord[],
  storage: StorageLike | null = getSafeStorage(),
): void {
  if (!storage) {
    return;
  }
  try {
    storage.setItem(UPLOADED_VIDEOS_KEY, JSON.stringify(records.slice(0, 30)));
  } catch {
    // Quota / private mode errors are non-fatal.
  }
}

export function upsertUploadedVideo(
  record: UploadedVideoRecord,
  storage: StorageLike | null = getSafeStorage(),
): UploadedVideoRecord[] {
  const existing = readUploadedVideos(storage);
  const next = [record, ...existing.filter((item) => item.videoId !== record.videoId)].slice(0, 30);
  writeUploadedVideos(next, storage);
  return next;
}

/**
 * Reconcile locally cached upload records against the authoritative backend
 * video list so deleted or cancelled backend records never linger forever as
 * ghost "transcoding" cards.
 */
export function reconcileUploadedVideos(
  backendVideos: readonly VideoAsset[],
  options: {
    preserveVideoId?: string;
    isCompleteList?: boolean;
    storage?: StorageLike | null;
  } = {},
): UploadedVideoRecord[] {
  const storage = options.storage !== undefined ? options.storage : getSafeStorage();
  const existing = readUploadedVideos(storage);
  if (existing.length === 0) {
    return existing;
  }
  const byId = new Map<string, VideoAsset>();
  for (const video of backendVideos) {
    if (video.videoId) {
      byId.set(video.videoId, video);
    }
  }
  const preserveId = (options.preserveVideoId ?? '').trim();
  const pruneMissing = options.isCompleteList !== false;
  const next: UploadedVideoRecord[] = [];
  for (const item of existing) {
    const remote = byId.get(item.videoId);
    if (remote) {
      next.push({
        ...item,
        title: remote.title || item.title,
        status: remote.status !== 'unknown' ? remote.status : item.status,
        drmEnabled: remote.drmEnabled,
      });
      continue;
    }
    if (!pruneMissing || (preserveId !== '' && item.videoId === preserveId)) {
      next.push(item);
    }
  }
  writeUploadedVideos(next, storage);
  return next;
}

export function uploadedRecordToVideoAsset(record: UploadedVideoRecord): VideoAsset {
  return {
    videoId: record.videoId,
    ownerUid: 'uid_me',
    title: record.title,
    description: `本地上传 · ${record.filename} · SHA256 ${record.sha256.slice(0, 12)}… · ${record.drmEnabled ? 'Multi-DRM 已加密' : '明文分发'}`,
    status: record.status,
    auditStatus: record.status === 'ready' ? 'approved' : 'pending',
    durationMs: 0,
    coverUrl: '',
    spriteUrl: '',
    dashManifestPath: '',
    hlsManifestPath: '',
    drmEnabled: record.drmEnabled,
    watermarkSeed: record.sha256.slice(0, 16),
    profiles: [],
    createdAtUnix: record.createdAtUnix,
  };
}
