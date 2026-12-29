/**
 * BFF protojson response adapters.
 *
 * Kratos emits protojson: camelCase field names, int64 as strings and enums as
 * their symbolic names (e.g. `ROOM_STATUS_LIVE`). These helpers convert the
 * wire payloads into normalized portal domain models.
 */

import type {
  AuditStatus,
  ClearWatchHistoryResult,
  CompleteUploadResult,
  DanmakuResult,
  DeleteWatchHistoryResult,
  GiftResult,
  JoinLinkMicResult,
  LinkMicApplication,
  LinkMicApplicationStatus,
  ListWatchHistoryResponse,
  LiveRoom,
  LiveRoomSession,
  LiveRoomStatus,
  MediaProfile,
  PkSession,
  PkSessionStatus,
  RawAbortVodUploadResponse,
  RawClearVodWatchHistoryResponse,
  RawCompleteVodUploadResponse,
  RawCreateLiveRoomResponse,
  RawCreateVodUploadResponse,
  RawDeleteVodWatchHistoryResponse,
  RawDrmWatermark,
  RawEnterLiveRoomResponse,
  RawGetVodPlaybackResponse,
  RawJoinLinkMicResponse,
  RawLinkMicApplication,
  RawListVodUploadPartsResponse,
  RawListVodWatchHistoryResponse,
  RawListVodVideosResponse,
  RawLiveRoom,
  RawMediaProfile,
  RawPkSession,
  RawRecordVodWatchHistoryResponse,
  RawSendDanmakuResponse,
  RawSendGiftResponse,
  RawSignVodUploadPartsResponse,
  RawSignedStreamLine,
  RawSignedUploadPart,
  RawStartLinkMicResponse,
  RawStopLinkMicResponse,
  RawUploadedPart,
  RawVideoAsset,
  RawWatchHistoryItem,
  RecordWatchHistoryResult,
  SignedUploadPart,
  SignedStreamLine,
  StartLinkMicResult,
  StopLinkMicResult,
  UploadedPart,
  UploadSession,
  VideoAsset,
  VideoStatus,
  VodUploadMode,
  VodPlaybackSession,
  WatchHistoryItem,
  WatermarkConfig,
  WsTokenInfo,
} from './types.ts';
import { clamp, parseInt64 } from './format.ts';
import { maskUidLabel } from './format.ts';
import { normalizePartEtag } from './minioUpload.ts';
import { normalizeLiveMasterHlsUrl } from './streamUrl.ts';

export function mapLiveRoomStatus(raw: string | number | undefined): LiveRoomStatus {
  if (typeof raw === 'number') {
    switch (raw) {
      case 1:
        return 'idle';
      case 2:
        return 'live';
      case 3:
        return 'linkMic';
      case 4:
        return 'banned';
      default:
        return 'unknown';
    }
  }
  const value = (raw ?? '').toUpperCase();
  if (value.includes('LINK_MIC')) {
    return 'linkMic';
  }
  if (value.includes('BANNED')) {
    return 'banned';
  }
  if (value.includes('_LIVE')) {
    return 'live';
  }
  if (value.includes('IDLE')) {
    return 'idle';
  }
  return 'unknown';
}

export function mapVideoStatus(raw: string | number | undefined): VideoStatus {
  if (typeof raw === 'number') {
    switch (raw) {
      case 1:
        return 'uploading';
      case 2:
        return 'transcoding';
      case 3:
        return 'auditing';
      case 4:
        return 'ready';
      case 5:
        return 'blocked';
      case 6:
        return 'failed';
      default:
        return 'unknown';
    }
  }
  const value = (raw ?? '').toUpperCase().replace(/^VIDEO_STATUS_/, '');
  switch (value) {
    case 'UPLOADING':
      return 'uploading';
    case 'TRANSCODING':
      return 'transcoding';
    case 'AUDITING':
      return 'auditing';
    case 'READY':
      return 'ready';
    case 'BLOCKED':
      return 'blocked';
    case 'FAILED':
      return 'failed';
    default:
      return 'unknown';
  }
}

export function mapAuditStatus(raw: string | number | undefined): AuditStatus {
  if (typeof raw === 'number') {
    switch (raw) {
      case 1:
        return 'pending';
      case 2:
        return 'approved';
      case 3:
        return 'rejected';
      default:
        return 'unknown';
    }
  }
  const value = (raw ?? '').toUpperCase().replace(/^MEDIA_AUDIT_STATUS_/, '');
  switch (value) {
    case 'PENDING':
      return 'pending';
    case 'APPROVED':
      return 'approved';
    case 'REJECTED':
      return 'rejected';
    default:
      return 'unknown';
  }
}

export function mapCodec(raw: string | number | undefined): 'h264' | 'h265' | 'unknown' {
  if (typeof raw === 'number') {
    if (raw === 1) {
      return 'h264';
    }
    if (raw === 2) {
      return 'h265';
    }
    return 'unknown';
  }
  const value = (raw ?? '').toUpperCase();
  if (value.includes('H265') || value.includes('HEVC')) {
    return 'h265';
  }
  if (value.includes('H264') || value.includes('AVC')) {
    return 'h264';
  }
  return 'unknown';
}

export function normalizeSignedLines(
  rawLines: readonly RawSignedStreamLine[] | undefined,
  options: { nowMs?: number; defaultTtlSeconds?: number } = {},
): SignedStreamLine[] {
  const nowSec = Math.floor((options.nowMs ?? Date.now()) / 1000);
  const ttl = options.defaultTtlSeconds ?? 600;
  const lines: SignedStreamLine[] = [];
  for (let index = 0; index < (rawLines?.length ?? 0); index += 1) {
    const raw = rawLines?.[index];
    if (!raw || typeof raw !== 'object') {
      continue;
    }
    const provider = typeof raw.provider === 'string' ? raw.provider.trim() : '';
    const url = typeof raw.url === 'string' ? raw.url.trim() : '';
    if (provider === '' || url === '') {
      continue;
    }
    const expires = parseInt64(raw.expiresAtUnix, 0);
    lines.push({
      provider,
      priority: parseInt64(raw.priority, index + 1) || index + 1,
      url,
      expiresAtUnix: expires > 0 ? expires : nowSec + ttl,
      codec: typeof raw.codec === 'string' && raw.codec !== '' ? raw.codec : 'VIDEO_CODEC_H264',
    });
  }
  return lines;
}

export function normalizeLiveRoom(raw: RawLiveRoom | undefined): LiveRoom {
  const maxSlots = parseInt64(raw?.maxMicSlots, 9);
  return {
    roomId: typeof raw?.roomId === 'string' ? raw.roomId : '',
    anchorUid: typeof raw?.anchorUid === 'string' ? raw.anchorUid : 'guest',
    title: typeof raw?.title === 'string' ? raw.title : '',
    streamKey: typeof raw?.streamKey === 'string' ? raw.streamKey : '',
    status: mapLiveRoomStatus(raw?.status),
    srsApp: typeof raw?.srsApp === 'string' && raw.srsApp !== '' ? raw.srsApp : 'live',
    srsStream: typeof raw?.srsStream === 'string' ? raw.srsStream : '',
    livekitRoomName: typeof raw?.livekitRoomName === 'string' ? raw.livekitRoomName : '',
    egressId: typeof raw?.egressId === 'string' ? raw.egressId : '',
    dvrVideoId: typeof raw?.dvrVideoId === 'string' ? raw.dvrVideoId : '',
    maxMicSlots: maxSlots > 0 ? Math.min(9, maxSlots) : 9,
    activeMicUids: Array.isArray(raw?.activeMicUids)
      ? raw.activeMicUids.filter((item): item is string => typeof item === 'string')
      : [],
    startedAtUnix: parseInt64(raw?.startedAtUnix, 0),
    linkmicEnabled: raw?.linkmicEnabled === true,
    mixSrsStream: typeof raw?.mixSrsStream === 'string' ? raw.mixSrsStream : '',
    linkmicLayout:
      typeof raw?.linkmicLayout === 'string' && raw.linkmicLayout !== ''
        ? raw.linkmicLayout
        : 'grid',
  };
}

export function mapLinkMicApplicationStatus(
  raw: string | number | undefined,
): LinkMicApplicationStatus {
  if (typeof raw === 'number') {
    switch (raw) {
      case 1:
        return 'pending';
      case 2:
        return 'approved';
      case 3:
        return 'rejected';
      case 4:
        return 'cancelled';
      case 5:
        return 'expired';
      default:
        return 'unknown';
    }
  }
  const value = (raw ?? '').toUpperCase().replace(/^LINK_MIC_APPLICATION_STATUS_/, '');
  switch (value) {
    case 'PENDING':
      return 'pending';
    case 'APPROVED':
      return 'approved';
    case 'REJECTED':
      return 'rejected';
    case 'CANCELLED':
      return 'cancelled';
    case 'EXPIRED':
      return 'expired';
    default:
      return 'unknown';
  }
}

export function normalizeLinkMicApplication(
  raw: RawLinkMicApplication | null | undefined,
): LinkMicApplication | null {
  if (!raw || typeof raw !== 'object') {
    return null;
  }
  const applicationId = typeof raw.applicationId === 'string' ? raw.applicationId.trim() : '';
  const applicantUid = typeof raw.applicantUid === 'string' ? raw.applicantUid.trim() : '';
  if (applicationId === '' && applicantUid === '') {
    return null;
  }
  return {
    applicationId,
    roomId: typeof raw.roomId === 'string' ? raw.roomId.trim() : '',
    applicantUid,
    status: mapLinkMicApplicationStatus(raw.status),
    createdAtUnix: parseInt64(raw.createdAtUnix, 0),
    decidedAtUnix: parseInt64(raw.decidedAtUnix, 0),
  };
}

export function mapPkSessionStatus(raw: string | number | undefined): PkSessionStatus {
  if (typeof raw === 'number') {
    switch (raw) {
      case 1:
        return 'invited';
      case 2:
        return 'active';
      case 3:
        return 'settled';
      case 4:
        return 'cancelled';
      default:
        return 'unknown';
    }
  }
  const value = (raw ?? '').toUpperCase().replace(/^PK_SESSION_STATUS_/, '');
  switch (value) {
    case 'INVITED':
      return 'invited';
    case 'ACTIVE':
      return 'active';
    case 'SETTLED':
      return 'settled';
    case 'CANCELLED':
      return 'cancelled';
    default:
      return 'unknown';
  }
}

export function normalizePkSession(raw: RawPkSession | null | undefined): PkSession | null {
  if (!raw || typeof raw !== 'object') {
    return null;
  }
  const pkId = typeof raw.pkId === 'string' ? raw.pkId.trim() : '';
  if (pkId === '') {
    return null;
  }
  return {
    pkId,
    homeRoomId: typeof raw.homeRoomId === 'string' ? raw.homeRoomId.trim() : '',
    awayRoomId: typeof raw.awayRoomId === 'string' ? raw.awayRoomId.trim() : '',
    homeAnchorUid: typeof raw.homeAnchorUid === 'string' ? raw.homeAnchorUid.trim() : '',
    awayAnchorUid: typeof raw.awayAnchorUid === 'string' ? raw.awayAnchorUid.trim() : '',
    status: mapPkSessionStatus(raw.status),
    durationSec: parseInt64(raw.durationSec, 300),
    startedAtUnix: parseInt64(raw.startedAtUnix, 0),
    endsAtUnix: parseInt64(raw.endsAtUnix, 0),
    homeScoreCents: Math.max(0, parseInt64(raw.homeScoreCents, 0)),
    awayScoreCents: Math.max(0, parseInt64(raw.awayScoreCents, 0)),
  };
}

export function normalizeStartLinkMic(raw: RawStartLinkMicResponse): StartLinkMicResult {
  return {
    livekitRoomName: typeof raw.livekitRoomName === 'string' ? raw.livekitRoomName : '',
    egressId: typeof raw.egressId === 'string' ? raw.egressId : '',
    anchorRtcToken: typeof raw.anchorRtcToken === 'string' ? raw.anchorRtcToken : '',
    mixSrsStream: typeof raw.mixSrsStream === 'string' ? raw.mixSrsStream : '',
  };
}

export function normalizeStopLinkMic(raw: RawStopLinkMicResponse): StopLinkMicResult {
  return {
    status: mapLiveRoomStatus(raw.status),
    stoppedEgressId: typeof raw.stoppedEgressId === 'string' ? raw.stoppedEgressId : '',
  };
}

export function normalizeWsToken(raw: RawEnterLiveRoomResponse['ws']): WsTokenInfo | null {
  if (!raw || (typeof raw.wsUrl !== 'string' && typeof raw.token !== 'string')) {
    return null;
  }
  return {
    wsUrl: typeof raw.wsUrl === 'string' ? raw.wsUrl : '',
    token: typeof raw.token === 'string' ? raw.token : '',
    channels: Array.isArray(raw.channels)
      ? raw.channels.filter((item): item is string => typeof item === 'string')
      : [],
    expiresAtUnix: parseInt64(raw.expiresAtUnix, 0),
  };
}

export function normalizeCreateLiveRoomResponse(raw: RawCreateLiveRoomResponse): {
  room: LiveRoom;
  pushUrl: string;
} {
  return {
    room: normalizeLiveRoom(raw.room),
    pushUrl: typeof raw.pushUrl === 'string' ? raw.pushUrl : '',
  };
}

export function normalizeEnterLiveRoomResponse(
  raw: RawEnterLiveRoomResponse,
  requestedRoomId = '',
): LiveRoomSession {
  const room = normalizeLiveRoom(raw.room);
  const abrMasterHlsUrl = normalizeLiveMasterHlsUrl(
    pickRawText(raw.abrMasterHlsUrl, raw.abr_master_hls_url),
    room.roomId || requestedRoomId,
  );
  const rawAbrProfiles = Array.isArray(raw.abrProfiles)
    ? raw.abrProfiles
    : Array.isArray(raw.abr_profiles)
      ? raw.abr_profiles
      : [];
  return {
    room,
    flvLines: normalizeSignedLines(raw.flvLines),
    hlsLines: normalizeSignedLines(raw.hlsLines),
    ws: normalizeWsToken(raw.ws),
    degradedModules: Array.isArray(raw.degradedModules)
      ? raw.degradedModules.filter((item): item is string => typeof item === 'string')
      : [],
    abrMasterHlsUrl,
    abrProfiles: normalizeMediaProfiles(rawAbrProfiles),
    abrMode: pickRawText(raw.abrMode, raw.abr_mode).trim(),
    activePk: normalizePkSession(raw.activePk),
    source: 'backend',
    requestedRoomId: requestedRoomId || room.roomId,
  };
}

export function normalizeMediaProfiles(
  rawProfiles: readonly (RawMediaProfile | null | undefined)[] | null | undefined,
): MediaProfile[] {
  const profiles: MediaProfile[] = [];
  for (const profile of rawProfiles ?? []) {
    if (!profile || typeof profile !== 'object') {
      continue;
    }
    const raw = profile as RawMediaProfile & {
      bitrateKbps?: number | string;
      bitrate_kbps?: number | string;
      playlistPath?: string;
      playlist_path?: string;
    };
    profiles.push({
      quality: typeof raw.quality === 'string' ? raw.quality.trim() : '',
      width: parseInt64(raw.width, 0),
      height: parseInt64(raw.height, 0),
      bitrateKbps: parseInt64(pickRawValue(raw.bitrateKbps, raw.bitrate_kbps), 0),
      codec: mapCodec(raw.codec),
      playlistPath: pickRawText(raw.playlistPath, raw.playlist_path).trim(),
    });
  }
  return profiles;
}

export const normalizeEnterLiveRoom = normalizeEnterLiveRoomResponse;

export function normalizeVideoAsset(raw: RawVideoAsset | undefined): VideoAsset {
  const profiles = normalizeMediaProfiles(raw?.profiles);
  return {
    videoId: typeof raw?.videoId === 'string' ? raw.videoId : '',
    ownerUid: typeof raw?.ownerUid === 'string' ? raw.ownerUid : 'guest',
    title: typeof raw?.title === 'string' ? raw.title : '',
    description: typeof raw?.description === 'string' ? raw.description : '',
    status: mapVideoStatus(raw?.status),
    auditStatus: mapAuditStatus(raw?.auditStatus),
    durationMs: parseInt64(raw?.durationMs, 0),
    coverUrl: typeof raw?.coverUrl === 'string' ? raw.coverUrl : '',
    spriteUrl: typeof raw?.spriteUrl === 'string' ? raw.spriteUrl : '',
    dashManifestPath: typeof raw?.dashManifestPath === 'string' ? raw.dashManifestPath : '',
    hlsManifestPath: typeof raw?.hlsManifestPath === 'string' ? raw.hlsManifestPath : '',
    drmEnabled: raw?.drmEnabled === true,
    watermarkSeed: typeof raw?.watermarkSeed === 'string' ? raw.watermarkSeed : '',
    profiles,
    createdAtUnix: parseInt64(raw?.createdAtUnix, 0),
  };
}

export function stripWatermarkPlaceholder(text: string | undefined, fallbackDisplayText: string): string {
  const cleaned = (text ?? '')
    .replace(/\{timestamp\}/gi, '')
    .replace(/\s+/g, ' ')
    .trim();
  return cleaned === '' ? fallbackDisplayText : cleaned;
}

export function normalizeWatermarkConfig(
  raw: RawDrmWatermark | undefined,
  fallbackDisplayText = 'UID ****',
): WatermarkConfig {
  return {
    displayText: stripWatermarkPlaceholder(raw?.displayText, fallbackDisplayText),
    opacity: clamp(
      typeof raw?.opacity === 'number' && Number.isFinite(raw.opacity) ? raw.opacity : 0.2,
      0.08,
      0.35,
    ),
    fontSizePx: clamp(parseInt64(raw?.fontSizePx, 16), 10, 40),
    driftIntervalMs: clamp(parseInt64(raw?.driftIntervalMs, 4000), 1000, 15000),
  };
}

export function normalizeVodPlayback(raw: RawGetVodPlaybackResponse): VodPlaybackSession {
  const video = raw.video ? normalizeVideoAsset(raw.video) : null;
  return {
    video,
    dashLines: normalizeSignedLines(raw.dashLines),
    hlsLines: normalizeSignedLines(raw.hlsLines),
    drmPlayToken:
      typeof raw.drm?.playToken === 'string' && raw.drm.playToken !== '' ? raw.drm.playToken : null,
    watermark: raw.drm?.watermark
      ? normalizeWatermarkConfig(
          raw.drm.watermark,
          `UID ${maskUidLabel(video?.ownerUid ?? 'guest')}`,
        )
      : null,
    hevcEnabled: raw.hevcEnabled === true,
    degradedModules: Array.isArray(raw.degradedModules)
      ? raw.degradedModules.filter((item): item is string => typeof item === 'string')
      : [],
    source: 'backend',
  };
}

export function normalizeListVodVideos(raw: RawListVodVideosResponse): {
  videos: VideoAsset[];
  page: { page: number; pageSize: number; total: number };
} {
  return {
    videos: (raw.videos ?? []).map((item) => normalizeVideoAsset(item)),
    page: {
      page: parseInt64(raw.page?.page, 1) || 1,
      pageSize: parseInt64(raw.page?.pageSize, 20) || 20,
      total: parseInt64(raw.page?.total, 0),
    },
  };
}

function pickRawText(primary: unknown, fallback: unknown): string {
  if (typeof primary === 'string') {
    return primary;
  }
  if (typeof fallback === 'string') {
    return fallback;
  }
  return '';
}

function pickRawValue(primary: unknown, fallback: unknown): unknown {
  if (primary !== undefined && primary !== null) {
    return primary;
  }
  return fallback;
}

export function normalizeWatchHistoryItem(raw: RawWatchHistoryItem | undefined): WatchHistoryItem {
  const episodeRaw = parseInt64(pickRawValue(raw?.episode, undefined), 1);
  const positionSec = Math.max(0, parseInt64(pickRawValue(raw?.positionSec, raw?.position_sec), 0));
  const durationSec = Math.max(0, parseInt64(pickRawValue(raw?.durationSec, raw?.duration_sec), 0));
  const rawProgress = pickRawValue(raw?.progressPercent, raw?.progress_percent);
  let progressPercent = clamp(parseInt64(rawProgress, 0), 0, 100);
  if (rawProgress === undefined && durationSec > 0) {
    progressPercent = clamp(Math.round((positionSec * 100) / durationSec), 0, 100);
  }
  return {
    userUid: pickRawText(raw?.userUid, raw?.user_uid) || 'guest',
    videoId: pickRawText(raw?.videoId, raw?.video_id),
    episode: episodeRaw >= 1 ? episodeRaw : 1,
    positionSec,
    durationSec,
    progressPercent,
    completed: raw?.completed === true,
    title: pickRawText(raw?.title, undefined),
    coverPath: pickRawText(raw?.coverPath, raw?.cover_path),
    watchedAtUnix: parseInt64(pickRawValue(raw?.watchedAtUnix, raw?.watched_at_unix), 0),
  };
}

export function normalizeRecordWatchHistoryResponse(
  raw: RawRecordVodWatchHistoryResponse,
): RecordWatchHistoryResult {
  return {
    item: raw?.item ? normalizeWatchHistoryItem(raw.item) : null,
  };
}

export function normalizeListWatchHistoryResponse(
  raw: RawListVodWatchHistoryResponse,
): ListWatchHistoryResponse {
  const items = Array.isArray(raw?.items)
    ? raw.items
        .filter((item): item is RawWatchHistoryItem => Boolean(item) && typeof item === 'object')
        .map((item) => normalizeWatchHistoryItem(item))
    : [];
  const rawPageSize = pickRawValue(raw?.page?.pageSize, raw?.page?.page_size);
  return {
    items,
    page: {
      page: parseInt64(raw?.page?.page, 1) || 1,
      pageSize: parseInt64(rawPageSize, 20) || 20,
      total: parseInt64(raw?.page?.total, 0),
    },
  };
}

export function normalizeDeleteWatchHistoryResponse(
  raw: RawDeleteVodWatchHistoryResponse,
): DeleteWatchHistoryResult {
  return {
    deleted: raw?.deleted === true,
  };
}

export function normalizeClearWatchHistoryResponse(
  raw: RawClearVodWatchHistoryResponse,
): ClearWatchHistoryResult {
  return {
    deletedCount: Math.max(0, parseInt64(pickRawValue(raw?.deletedCount, raw?.deleted_count), 0)),
  };
}

export const normalizeRecordWatchHistory = normalizeRecordWatchHistoryResponse;
export const normalizeListWatchHistory = normalizeListWatchHistoryResponse;
export const normalizeDeleteWatchHistory = normalizeDeleteWatchHistoryResponse;
export const normalizeClearWatchHistory = normalizeClearWatchHistoryResponse;

export function normalizeUploadedParts(
  rawParts: readonly (RawUploadedPart | null | undefined)[] | null | undefined,
): UploadedPart[] {
  const parts: UploadedPart[] = [];
  for (const item of rawParts ?? []) {
    if (!item || typeof item !== 'object') {
      continue;
    }
    const partNumber = parseInt64(pickRawValue(item.partNumber, item.part_number), 0);
    if (partNumber < 1) {
      continue;
    }
    parts.push({
      partNumber,
      etag: normalizePartEtag(typeof item.etag === 'string' ? item.etag : ''),
      sizeBytes: Math.max(0, parseInt64(pickRawValue(item.sizeBytes, item.size_bytes), 0)),
    });
  }
  return parts.sort((left, right) => left.partNumber - right.partNumber);
}

export function normalizeSignVodUploadParts(
  raw: RawSignVodUploadPartsResponse,
): SignedUploadPart[] {
  const parts: SignedUploadPart[] = [];
  for (const item of raw?.parts ?? []) {
    if (!item || typeof item !== 'object') {
      continue;
    }
    const signed = item as RawSignedUploadPart;
    const partNumber = parseInt64(pickRawValue(signed.partNumber, signed.part_number), 0);
    const uploadUrl = pickRawText(signed.uploadUrl, signed.upload_url).trim();
    if (partNumber < 1 || uploadUrl === '') {
      continue;
    }
    parts.push({
      partNumber,
      uploadUrl,
      expiresAtUnix: parseInt64(
        pickRawValue(signed.expiresAtUnix, signed.expires_at_unix),
        0,
      ),
    });
  }
  return parts.sort((left, right) => left.partNumber - right.partNumber);
}

export function normalizeListVodUploadParts(
  raw: RawListVodUploadPartsResponse,
): UploadedPart[] {
  return normalizeUploadedParts(raw?.parts);
}

export function normalizeAbortVodUpload(raw: RawAbortVodUploadResponse): {
  aborted: boolean;
} {
  return { aborted: raw?.aborted === true };
}

export function normalizeUploadSession(raw: RawCreateVodUploadResponse): UploadSession {
  const modeRaw = pickRawText(raw.uploadMode, raw.upload_mode).trim().toLowerCase();
  const uploadMode: VodUploadMode = modeRaw === 'multipart' ? 'multipart' : 'single';
  const rawUploadedParts = Array.isArray(raw.uploadedParts)
    ? raw.uploadedParts
    : Array.isArray(raw.uploaded_parts)
      ? raw.uploaded_parts
      : [];
  return {
    videoId: pickRawText(raw.videoId, raw.video_id),
    instantHit: raw.instantHit === true || raw.instant_hit === true,
    uploadUrl: pickRawText(raw.uploadUrl, raw.upload_url),
    tusEndpoint: pickRawText(raw.tusEndpoint, raw.tus_endpoint),
    rawObjectKey: pickRawText(raw.rawObjectKey, raw.raw_object_key),
    expiresAtUnix: parseInt64(pickRawValue(raw.expiresAtUnix, raw.expires_at_unix), 0),
    uploadMode,
    uploadId: pickRawText(raw.uploadId, raw.upload_id).trim(),
    partSizeBytes: Math.max(
      0,
      parseInt64(pickRawValue(raw.partSizeBytes, raw.part_size_bytes), 0),
    ),
    totalParts: Math.max(0, parseInt64(pickRawValue(raw.totalParts, raw.total_parts), 0)),
    resumed: raw.resumed === true,
    uploadedParts: normalizeUploadedParts(rawUploadedParts),
  };
}

export function normalizeCompleteUpload(raw: RawCompleteVodUploadResponse): CompleteUploadResult {
  return {
    workflowId: typeof raw.workflowId === 'string' ? raw.workflowId : '',
    status: mapVideoStatus(raw.status),
  };
}

export function normalizeJoinLinkMic(raw: RawJoinLinkMicResponse): JoinLinkMicResult {
  return {
    livekitRoomName: typeof raw.livekitRoomName === 'string' ? raw.livekitRoomName : '',
    rtcToken: typeof raw.rtcToken === 'string' ? raw.rtcToken : '',
  };
}

export function normalizeDanmakuResult(raw: RawSendDanmakuResponse): DanmakuResult {
  return {
    accepted: raw.accepted === true,
    throttled: raw.throttled === true,
    moderated: raw.moderated === true,
    messageId: typeof raw.messageId === 'string' ? raw.messageId : '',
  };
}

export function normalizeGiftResult(raw: RawSendGiftResponse): GiftResult {
  const result: GiftResult = {
    ledgerId: typeof raw.ledgerId === 'string' ? raw.ledgerId : '',
    remainingBalanceCents: parseInt64(raw.remainingBalanceCents, 0),
    deduplicated: raw.deduplicated === true,
  };
  if (raw.totalCents !== undefined) {
    result.totalCents = parseInt64(raw.totalCents, 0);
  }
  return result;
}

/** Fallback live session used when the local backend is unavailable. */
export function buildFallbackLiveSession(
  roomId: string,
  title = 'STREAMING 演示直播间',
): LiveRoomSession {
  const nowMs = Date.now();
  const expires = Math.floor(nowMs / 1000) + 600;
  const lines = (suffix: string): SignedStreamLine[] => [
    {
      provider: 'aliyun',
      priority: 1,
      url: `https://aliyun-cdn.demo/live/${roomId}.${suffix}`,
      expiresAtUnix: expires,
      codec: 'VIDEO_CODEC_H264',
    },
    {
      provider: 'tencent',
      priority: 2,
      url: `https://tencent-cdn.demo/live/${roomId}.${suffix}`,
      expiresAtUnix: expires,
      codec: 'VIDEO_CODEC_H264',
    },
    {
      provider: 'wangsu',
      priority: 3,
      url: `https://wangsu-cdn.demo/live/${roomId}.${suffix}`,
      expiresAtUnix: expires,
      codec: 'VIDEO_CODEC_H264',
    },
  ];
  return {
    room: {
      roomId,
      anchorUid: 'anchor_demo',
      title,
      streamKey: `sk_demo_${roomId.replace(/[^a-z0-9]/gi, '').slice(-8)}`,
      status: 'live',
      srsApp: 'live',
      srsStream: roomId,
      livekitRoomName: `lk_${roomId}`,
      egressId: '',
      dvrVideoId: '',
      maxMicSlots: 9,
      activeMicUids: ['anchor_demo', 'guest_demo'],
      startedAtUnix: Math.floor(nowMs / 1000) - 5075,
    },
    flvLines: lines('flv'),
    hlsLines: lines('m3u8'),
    ws: {
      wsUrl: 'ws://localhost:8000/connection/websocket',
      token: 'demo-ws-token',
      channels: [`room_chat:${roomId}`, `room_gift:${roomId}`, `room_sys:${roomId}`],
      expiresAtUnix: expires,
    },
    degradedModules: [],
    abrMasterHlsUrl: '',
    abrProfiles: [],
    abrMode: '',
    source: 'demo',
    requestedRoomId: roomId,
  };
}

/** Fallback VOD session (no uploaded asset or backend unreachable). */
export function buildFallbackVodSession(
  videoId: string,
  displayText = `UID ${maskUidLabel('guest-882941')}`,
): VodPlaybackSession {
  const nowSec = Math.floor(Date.now() / 1000);
  const expires = nowSec + 600;
  const build = (provider: string, priority: number, suffix: string): SignedStreamLine => ({
    provider,
    priority,
    url: `https://${provider}-cdn.demo/vod/${videoId}.${suffix}`,
    expiresAtUnix: expires,
    codec: 'VIDEO_CODEC_H265',
  });
  const providers = [
    ['aliyun', 1] as const,
    ['tencent', 2] as const,
    ['wangsu', 3] as const,
  ];
  return {
    video: null,
    dashLines: providers.map(([provider, priority]) => build(provider, priority, 'mpd')),
    hlsLines: providers.map(([provider, priority]) => build(provider, priority, 'm3u8')),
    drmPlayToken: videoId.startsWith('vod_demo_') ? 'demo-play-token' : null,
    watermark: {
      displayText,
      opacity: 0.2,
      fontSizePx: 16,
      driftIntervalMs: 4000,
    },
    hevcEnabled: false,
    degradedModules: [],
    source: 'demo',
  };
}
