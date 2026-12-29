/**
 * Shared domain / API types for the STREAMING portal.
 * Wire types mirror protojson (camelCase fields, int64 encoded as strings).
 */

export type Int64Like = string | number;

export interface ApiErrorBody {
  code?: number;
  reason?: string;
  message?: string;
  metadata?: Record<string, string>;
}

export interface RawSignedStreamLine {
  provider?: string;
  priority?: number | string;
  url?: string;
  expiresAtUnix?: Int64Like;
  codec?: string;
}

export interface RawLiveRoom {
  roomId?: string;
  anchorUid?: string;
  title?: string;
  streamKey?: string;
  status?: string | number;
  srsApp?: string;
  srsStream?: string;
  livekitRoomName?: string;
  egressId?: string;
  dvrVideoId?: string;
  maxMicSlots?: number | string;
  activeMicUids?: string[];
  startedAtUnix?: Int64Like;
  publishId?: string;
  stopPendingUntil?: Int64Like;
  linkmicEnabled?: boolean;
  mixSrsStream?: string;
  linkmicLayout?: string;
}

export interface RawCreateLiveRoomResponse {
  room?: RawLiveRoom;
  pushUrl?: string;
}

export interface RawWsToken {
  wsUrl?: string;
  token?: string;
  channels?: string[];
  expiresAtUnix?: Int64Like;
}

export interface RawEnterLiveRoomResponse {
  room?: RawLiveRoom;
  flvLines?: RawSignedStreamLine[];
  hlsLines?: RawSignedStreamLine[];
  ws?: RawWsToken | null;
  degradedModules?: string[];
  abrMasterHlsUrl?: string;
  abrProfiles?: RawMediaProfile[];
  abrMode?: string;
  activePk?: RawPkSession | null;
}

export interface RawLinkMicApplication {
  applicationId?: string;
  roomId?: string;
  applicantUid?: string;
  status?: string | number;
  createdAtUnix?: Int64Like;
  decidedAtUnix?: Int64Like;
}

export interface RawPkSession {
  pkId?: string;
  homeRoomId?: string;
  awayRoomId?: string;
  homeAnchorUid?: string;
  awayAnchorUid?: string;
  status?: string | number;
  durationSec?: number | string;
  startedAtUnix?: Int64Like;
  endsAtUnix?: Int64Like;
  homeScoreCents?: Int64Like;
  awayScoreCents?: Int64Like;
}

export interface RawStartLinkMicResponse {
  livekitRoomName?: string;
  egressId?: string;
  anchorRtcToken?: string;
  mixSrsStream?: string;
}

export interface RawStopLinkMicResponse {
  status?: string | number;
  stoppedEgressId?: string;
}

export interface RawApplyLinkMicResponse {
  application?: RawLinkMicApplication;
}

export interface RawListLinkMicApplicationsResponse {
  applications?: RawLinkMicApplication[];
}

export interface RawApproveLinkMicResponse {
  application?: RawLinkMicApplication;
}

export interface RawRejectLinkMicResponse {
  application?: RawLinkMicApplication;
}

export interface RawStartPkBattleResponse {
  session?: RawPkSession;
}

export interface RawAcceptPkBattleResponse {
  session?: RawPkSession;
}

export interface RawEndPkBattleResponse {
  session?: RawPkSession;
}

export interface RawGetActivePkSessionResponse {
  session?: RawPkSession | null;
}

export interface RawLiveAbrProfile {
  quality?: string;
  width?: number | string;
  height?: number | string;
  bitrateKbps?: number | string;
  codec?: string;
  playlistPath?: string;
}

export interface RawEnsureLiveAbrResponse {
  mode?: string;
  transcodingActive?: boolean;
  srsApp?: string;
  masterStream?: string;
  readyQualities?: string[];
  profiles?: RawLiveAbrProfile[];
}

export interface RawStudioOriginStream {
  app?: string;
  name?: string;
  active?: boolean;
  clients?: number | string;
  width?: number | string;
  height?: number | string;
  bitrateKbps?: number | string;
  audioCodec?: string;
  videoCodec?: string;
  recvBytes?: Int64Like;
  liveMs?: Int64Like;
}

export interface RawGetStudioSnapshotResponse {
  roomId?: string;
  status?: string;
  publishId?: string;
  stopping?: boolean;
  observedAt?: Int64Like;
  activeMicUids?: string[];
  media?: string;
  stream?: RawStudioOriginStream | null;
}

export interface RawGetStudioQualityResponse {
  sessions?: number | string;
  errors?: number | string;
  playMs?: Int64Like;
  stallMs?: Int64Like;
  latestMs?: Int64Like;
  source?: string;
  starts?: number | string;
  ttffSumMs?: Int64Like;
  windowSeconds?: number | string;
}

export interface RawStopStudioPublishResponse {
  status?: string;
  pendingUntil?: Int64Like;
}

export interface RawLeaveLinkMicResponse {
  status?: string | number;
  activeMicUids?: string[];
}

export interface RawMediaProfile {
  quality?: string;
  width?: number | string;
  height?: number | string;
  bitrateKbps?: number | string;
  codec?: string | number;
  playlistPath?: string;
}

export interface RawVideoAsset {
  videoId?: string;
  ownerUid?: string;
  title?: string;
  description?: string;
  status?: string | number;
  auditStatus?: string | number;
  durationMs?: Int64Like;
  coverUrl?: string;
  spriteUrl?: string;
  dashManifestPath?: string;
  hlsManifestPath?: string;
  drmEnabled?: boolean;
  vipRequired?: boolean;
  watermarkSeed?: string;
  profiles?: RawMediaProfile[];
  createdAtUnix?: Int64Like;
}

export interface RawDrmWatermark {
  displayText?: string;
  opacity?: number | string;
  fontSizePx?: number | string;
  driftIntervalMs?: number | string;
  forensicallyEmbeddedSeed?: string;
}

export interface RawPlayToken {
  playToken?: string;
  expiresAtUnix?: Int64Like;
  watermark?: RawDrmWatermark;
}

export interface RawGetVodPlaybackResponse {
  video?: RawVideoAsset;
  dashLines?: RawSignedStreamLine[];
  hlsLines?: RawSignedStreamLine[];
  drm?: RawPlayToken | null;
  hevcEnabled?: boolean;
  degradedModules?: string[];
}

export interface RawListVodVideosResponse {
  videos?: RawVideoAsset[];
  page?: {
    page?: number;
    pageSize?: number;
    total?: Int64Like;
  };
}

export interface RawWatchHistoryItem {
  userUid?: string;
  videoId?: string;
  episode?: number | string;
  positionSec?: number | string;
  durationSec?: number | string;
  progressPercent?: number | string;
  completed?: boolean;
  title?: string;
  coverPath?: string;
  watchedAtUnix?: Int64Like;
}

export interface RawRecordVodWatchHistoryResponse {
  item?: RawWatchHistoryItem;
}

export interface RawListVodWatchHistoryResponse {
  items?: RawWatchHistoryItem[];
  page?: {
    page?: number | string;
    pageSize?: number | string;
    total?: Int64Like;
  };
}

export interface RawDeleteVodWatchHistoryResponse {
  deleted?: boolean;
}

export interface RawClearVodWatchHistoryResponse {
  deletedCount?: Int64Like;
}

export interface RawUploadedPart {
  partNumber?: number | string;
  etag?: string;
  sizeBytes?: Int64Like;
}

export interface RawSignedUploadPart {
  partNumber?: number | string;
  uploadUrl?: string;
  expiresAtUnix?: Int64Like;
}

export interface RawCreateVodUploadResponse {
  videoId?: string;
  instantHit?: boolean;
  uploadUrl?: string;
  tusEndpoint?: string;
  rawObjectKey?: string;
  expiresAtUnix?: Int64Like;
  uploadMode?: string;
  uploadId?: string;
  partSizeBytes?: Int64Like;
  totalParts?: Int64Like;
  resumed?: boolean;
  uploadedParts?: RawUploadedPart[];
}

export interface RawSignVodUploadPartsResponse {
  videoId?: string;
  uploadId?: string;
  parts?: RawSignedUploadPart[];
}

export interface RawListVodUploadPartsResponse {
  videoId?: string;
  uploadId?: string;
  partSizeBytes?: Int64Like;
  totalParts?: Int64Like;
  parts?: RawUploadedPart[];
}

export interface RawAbortVodUploadResponse {
  aborted?: boolean;
}

export interface RawCompleteVodUploadResponse {
  workflowId?: string;
  status?: string | number;
}

export interface RawJoinLinkMicResponse {
  livekitRoomName?: string;
  rtcToken?: string;
}

export interface RawSendDanmakuResponse {
  accepted?: boolean;
  throttled?: boolean;
  moderated?: boolean;
  messageId?: string;
}

export interface RawSendGiftResponse {
  ledgerId?: string;
  remainingBalanceCents?: Int64Like;
  deduplicated?: boolean;
  totalCents?: Int64Like;
}

export interface RawSendLikeResponse {
  aggregatedWindowCount?: Int64Like;
}

export interface RawGetWalletBalanceResponse {
  balanceCents?: Int64Like;
}

export interface RawRechargeWalletResponse {
  balanceCents?: Int64Like;
  deduplicated?: boolean;
}

export interface RawRoomContribution {
  userUid?: string;
  totalCents?: Int64Like;
}

export interface RawGetRoomContributionsResponse {
  entries?: RawRoomContribution[];
}

export interface RawQoeReportResponse {
  accepted?: number;
}

/* -------------------------------------------------------------------------- */
/* Normalized domain models                                                    */
/* -------------------------------------------------------------------------- */

export interface SignedStreamLine {
  provider: string;
  priority: number;
  url: string;
  expiresAtUnix: number;
  codec: string;
}

export type LiveRoomStatus = 'idle' | 'live' | 'linkMic' | 'banned' | 'unknown';

export interface LiveRoom {
  pushBase?: string;
  roomId: string;
  anchorUid: string;
  title: string;
  streamKey: string;
  status: LiveRoomStatus;
  srsApp: string;
  srsStream: string;
  livekitRoomName: string;
  egressId: string;
  dvrVideoId: string;
  maxMicSlots: number;
  activeMicUids: string[];
  startedAtUnix: number;
  linkmicEnabled?: boolean;
  mixSrsStream?: string;
  linkmicLayout?: string;
}

export type LinkMicApplicationStatus =
  | 'pending'
  | 'approved'
  | 'rejected'
  | 'cancelled'
  | 'expired'
  | 'unknown';

export interface LinkMicApplication {
  applicationId: string;
  roomId: string;
  applicantUid: string;
  status: LinkMicApplicationStatus;
  createdAtUnix: number;
  decidedAtUnix: number;
}

export type PkSessionStatus = 'invited' | 'active' | 'settled' | 'cancelled' | 'unknown';

export interface PkSession {
  pkId: string;
  homeRoomId: string;
  awayRoomId: string;
  homeAnchorUid: string;
  awayAnchorUid: string;
  status: PkSessionStatus;
  durationSec: number;
  startedAtUnix: number;
  endsAtUnix: number;
  homeScoreCents: number;
  awayScoreCents: number;
}

export interface StartLinkMicResult {
  livekitRoomName: string;
  egressId: string;
  anchorRtcToken: string;
  mixSrsStream: string;
}

export interface StopLinkMicResult {
  status: LiveRoomStatus;
  stoppedEgressId: string;
}

export interface WsTokenInfo {
  wsUrl: string;
  token: string;
  channels: string[];
  expiresAtUnix: number;
}

export interface LiveRoomSession {
  room: LiveRoom;
  flvLines: SignedStreamLine[];
  hlsLines: SignedStreamLine[];
  ws: WsTokenInfo | null;
  degradedModules: string[];
  /** Dynamic BFF multi-variant HLS master playlist for live ABR. */
  abrMasterHlsUrl?: string;
  /** Transcode rungs advertised by the BFF live ABR contract. */
  abrProfiles?: MediaProfile[];
  /** Live ABR trigger mode (`pull_on_demand` | `push_eager` | `off`). */
  abrMode?: string;
  /** Active or invited PK session hydrated by BFF EnterLiveRoom. */
  activePk?: PkSession | null;
  /** Where the session data originated. */
  source: 'backend' | 'created' | 'demo';
  requestedRoomId: string;
}

export type VideoStatus =
  | 'uploading'
  | 'transcoding'
  | 'auditing'
  | 'ready'
  | 'blocked'
  | 'failed'
  | 'unknown';

export type AuditStatus = 'pending' | 'approved' | 'rejected' | 'unknown';

export interface MediaProfile {
  quality: string;
  width: number;
  height: number;
  bitrateKbps: number;
  codec: 'h264' | 'h265' | 'unknown';
  playlistPath: string;
}

export interface VideoAsset {
  videoId: string;
  ownerUid: string;
  title: string;
  description: string;
  status: VideoStatus;
  auditStatus: AuditStatus;
  durationMs: number;
  coverUrl: string;
  spriteUrl: string;
  dashManifestPath: string;
  hlsManifestPath: string;
  drmEnabled: boolean;
  watermarkSeed: string;
  profiles: MediaProfile[];
  createdAtUnix: number;
}

export interface WatermarkConfig {
  displayText: string;
  opacity: number;
  fontSizePx: number;
  driftIntervalMs: number;
}

export interface VodPlaybackSession {
  video: VideoAsset | null;
  dashLines: SignedStreamLine[];
  hlsLines: SignedStreamLine[];
  drmPlayToken: string | null;
  watermark: WatermarkConfig | null;
  hevcEnabled: boolean;
  degradedModules: string[];
  source: 'backend' | 'demo';
}

export interface WatchHistoryItem {
  userUid: string;
  videoId: string;
  episode: number;
  positionSec: number;
  durationSec: number;
  progressPercent: number;
  completed: boolean;
  title: string;
  coverPath: string;
  watchedAtUnix: number;
}

export interface WatchHistoryPage {
  page: number;
  pageSize: number;
  total: number;
}

export interface ListWatchHistoryResponse {
  items: WatchHistoryItem[];
  page: WatchHistoryPage;
}

export interface RecordWatchHistoryResult {
  item: WatchHistoryItem | null;
}

export interface DeleteWatchHistoryResult {
  deleted: boolean;
}

export interface ClearWatchHistoryResult {
  deletedCount: number;
}

export type VodUploadMode = 'single' | 'multipart';

export interface UploadedPart {
  partNumber: number;
  etag: string;
  sizeBytes: number;
}

export interface SignedUploadPart {
  partNumber: number;
  uploadUrl: string;
  expiresAtUnix: number;
}

export interface UploadSession {
  videoId: string;
  instantHit: boolean;
  uploadUrl: string;
  tusEndpoint: string;
  rawObjectKey: string;
  expiresAtUnix: number;
  uploadMode?: VodUploadMode;
  uploadId?: string;
  partSizeBytes?: number;
  totalParts?: number;
  resumed?: boolean;
  uploadedParts?: UploadedPart[];
}

export interface CompleteUploadResult {
  workflowId: string;
  status: VideoStatus;
}

export interface JoinLinkMicResult {
  livekitRoomName: string;
  rtcToken: string;
}

export interface DanmakuResult {
  accepted: boolean;
  throttled: boolean;
  moderated: boolean;
  messageId: string;
}

export interface GiftResult {
  ledgerId: string;
  remainingBalanceCents: number;
  deduplicated: boolean;
  totalCents?: number;
}
