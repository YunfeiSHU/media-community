/**
 * Portal API client for bff-web (`/api/*`) and qoe-ingest (`/qoe/*`).
 * Vite proxies both prefixes to the local Go microservices in development.
 */

import type {
  ApiErrorBody,
  RawAbortVodUploadResponse,
  RawAcceptPkBattleResponse,
  RawApplyLinkMicResponse,
  RawApproveLinkMicResponse,
  RawClearVodWatchHistoryResponse,
  RawCompleteVodUploadResponse,
  RawCreateLiveRoomResponse,
  RawCreateVodUploadResponse,
  RawDeleteVodWatchHistoryResponse,
  RawEndPkBattleResponse,
  RawEnterLiveRoomResponse,
  RawEnsureLiveAbrResponse,
  RawGetActivePkSessionResponse,
  RawGetRoomContributionsResponse,
  RawGetStudioQualityResponse,
  RawGetStudioSnapshotResponse,
  RawGetVodPlaybackResponse,
  RawGetWalletBalanceResponse,
  RawJoinLinkMicResponse,
  RawLeaveLinkMicResponse,
  RawListLinkMicApplicationsResponse,
  RawListVodUploadPartsResponse,
  RawListVodWatchHistoryResponse,
  RawListVodVideosResponse,
  RawQoeReportResponse,
  RawRecordVodWatchHistoryResponse,
  RawRechargeWalletResponse,
  RawRejectLinkMicResponse,
  RawSendDanmakuResponse,
  RawSendGiftResponse,
  RawSendLikeResponse,
  RawSignVodUploadPartsResponse,
  RawStartLinkMicResponse,
  RawStartPkBattleResponse,
  RawStopLinkMicResponse,
  RawStopStudioPublishResponse,
  UploadedPart,
} from './types.ts';
import { parseInt64 } from './format.ts';

export class ApiError extends Error {
  readonly status: number;
  readonly reason: string;
  readonly code: number;
  readonly body: ApiErrorBody | null;
  readonly isNetworkError: boolean;

  constructor(
    message: string,
    options: {
      status: number;
      reason?: string;
      code?: number;
      body?: ApiErrorBody | null;
      isNetworkError?: boolean;
    },
  ) {
    super(message);
    this.name = 'ApiError';
    this.status = options.status;
    this.reason = options.reason ?? '';
    this.code = options.code ?? options.status;
    this.body = options.body ?? null;
    this.isNetworkError = options.isNetworkError === true;
  }
}

export function isNotFoundError(error: unknown): boolean {
  return error instanceof ApiError && (error.status === 404 || error.reason.includes('NOT_FOUND'));
}

export function buildQuery(
  params: Record<string, string | number | boolean | undefined | null>,
): string {
  const search = new URLSearchParams();
  for (const [key, value] of Object.entries(params)) {
    if (value === undefined || value === null || value === '') {
      continue;
    }
    search.set(key, String(value));
  }
  const text = search.toString();
  return text === '' ? '' : `?${text}`;
}

export interface ApiClientOptions {
  baseUrl?: string;
  fetchImpl?: typeof globalThis.fetch;
  timeoutMs?: number;
}

export interface ListVodVideosParams {
  page?: number;
  pageSize?: number;
  ownerUid?: string;
  onlyReady?: boolean;
}

export interface ListVodWatchHistoryParams {
  page?: number;
  pageSize?: number;
  onlyUnfinished?: boolean;
}

export interface RecordVodWatchHistoryBody {
  episode?: number;
  positionSec?: number;
  durationSec?: number;
  title?: string;
  coverPath?: string;
}

export interface StreamParams {
  region?: string;
  isp?: string;
  hevcSupported?: boolean;
}

export interface CreateVodUploadBody {
  title: string;
  filename: string;
  sizeBytes: number;
  sha256: string;
  enableDrm: boolean;
}

export interface CompleteVodUploadOptions {
  uploadId?: string;
  parts?: UploadedPart[];
}

export interface CreateLiveRoomBody {
  title: string;
  maxMicSlots: number;
}

export interface SendDanmakuBody {
  content: string;
  color?: string;
  mode?: number;
}

export interface SendGiftBody {
  receiverUid: string;
  giftId: string;
  quantity: number;
  /** Optional legacy display price; pricing is authoritative on the server. */
  unitPriceCents?: number;
  idempotencyKey: string;
}

export interface InteractGuestOptions {
  guestId?: string;
}

export interface RoomQuality {
  sessions: number;
  errors: number;
  starts: number;
  ttffSumMs: number;
  latestMs: number;
  playMs: number;
  stallMs: number;
  source: 'memory' | 'clickhouse';
}
export interface QoeReportEvent {
  kind?: 'interval';
  event_id?: string;
  play_ms?: number;
  session_id: string;
  resource_id: string;
  user_uid: string;
  cdn_provider: string;
  region: string;
  isp: string;
  player_kernel: string;
  codec: string;
  ttff_ms: number;
  stall_count: number;
  stall_duration_ms: number;
  error_code: number;
  switched_cdn: boolean;
  timestamp_ms: number;
}

export interface StartLinkMicBody {
  guestUids?: string[];
  layout?: 'grid' | 'speaker' | 'pk-split' | string;
}

export interface StartPkBattleBody {
  awayRoomId: string;
  durationSec?: number;
}

export interface LeaveLinkMicBody {
  targetUid?: string;
  muteOnly?: boolean;
  guestId?: string;
}

export interface LeaveLinkMicResponse {
  status: string;
  activeMicUids: string[];
}

const LINK_MIC_GUEST_ID_HEADER = 'X-LinkMic-Guest-ID';
const LINK_MIC_GUEST_ID_PATTERN = /^guest_[a-zA-Z0-9-]{1,32}$/;

function linkMicGuestHeaders(
  guestId: string | undefined,
): Record<string, string> | undefined {
  const value = typeof guestId === 'string' ? guestId.trim() : '';
  if (!LINK_MIC_GUEST_ID_PATTERN.test(value)) {
    return undefined;
  }
  return { [LINK_MIC_GUEST_ID_HEADER]: value };
}

export class PortalApiClient {
  private readonly baseUrl: string;
  private readonly fetchImpl: typeof globalThis.fetch;
  private readonly timeoutMs: number;

  constructor(options: ApiClientOptions = {}) {
    this.baseUrl = (options.baseUrl ?? '').replace(/\/+$/, '');
    this.fetchImpl =
      options.fetchImpl ?? ((input, init) => globalThis.fetch(input, init));
    this.timeoutMs =
      typeof options.timeoutMs === 'number' && options.timeoutMs > 0
        ? options.timeoutMs
        : 8000;
  }

  private async request<T>(path: string, init: RequestInit = {}): Promise<T> {
    const controller = new AbortController();
    const timer = globalThis.setTimeout(() => controller.abort(), this.timeoutMs);
    const headers: Record<string, string> = {
      Accept: 'application/json',
      ...(init.body !== undefined ? { 'Content-Type': 'application/json' } : {}),
    };
    if (init.headers && !(init.headers instanceof Headers) && !Array.isArray(init.headers)) {
      for (const [key, value] of Object.entries(init.headers)) {
        if (typeof value === 'string') {
          headers[key] = value;
        }
      }
    }
    try {
      let response: Response;
      try {
        response = await this.fetchImpl(`${this.baseUrl}${path}`, {
          ...init,
          headers,
          signal: controller.signal,
        });
      } catch (error) {
        const aborted =
          controller.signal.aborted ||
          (error instanceof Error && error.name === 'AbortError');
        throw new ApiError(
          aborted
            ? `请求超时：${path}`
            : `网络不可达：${error instanceof Error ? error.message : String(error)}`,
          {
            status: 0,
            reason: aborted ? 'TIMEOUT' : 'NETWORK_ERROR',
            code: 0,
            isNetworkError: true,
          },
        );
      }

      const text = await response.text();
      let parsed: unknown = null;
      if (text !== '') {
        try {
          parsed = JSON.parse(text);
        } catch {
          parsed = null;
        }
      }
      if (!response.ok) {
        const body =
          parsed !== null && typeof parsed === 'object'
            ? (parsed as ApiErrorBody)
            : null;
        const message =
          typeof body?.message === 'string' && body.message !== ''
            ? body.message
            : `HTTP ${response.status}`;
        throw new ApiError(message, {
          status: response.status,
          reason: typeof body?.reason === 'string' ? body.reason : '',
          code: typeof body?.code === 'number' ? body.code : response.status,
          body,
        });
      }
      return (parsed ?? {}) as T;
    } finally {
      globalThis.clearTimeout(timer);
    }
  }

  async listVodVideos(
    params: ListVodVideosParams = {},
  ): Promise<RawListVodVideosResponse> {
    const query = buildQuery({
      'page.page': params.page ?? 1,
      'page.pageSize': params.pageSize ?? 100,
      ownerUid: params.ownerUid,
      onlyReady: params.onlyReady,
    });
    return this.request<RawListVodVideosResponse>(`/api/v1/vod/videos${query}`);
  }

  async getVodPlayback(
    videoId: string,
    params: StreamParams = {},
  ): Promise<RawGetVodPlaybackResponse> {
    const query = buildQuery({
      region: params.region,
      isp: params.isp,
      hevcSupported: params.hevcSupported,
    });
    return this.request<RawGetVodPlaybackResponse>(
      `/api/v1/vod/videos/${encodeURIComponent(videoId)}/playback${query}`,
    );
  }

  async recordVodWatchHistory(
    videoId: string,
    body: RecordVodWatchHistoryBody,
  ): Promise<RawRecordVodWatchHistoryResponse> {
    return this.request<RawRecordVodWatchHistoryResponse>(
      `/api/v1/vod/history/${encodeURIComponent(videoId)}`,
      {
        method: 'PUT',
        body: JSON.stringify(body),
      },
    );
  }

  async listVodWatchHistory(
    params: ListVodWatchHistoryParams = {},
  ): Promise<RawListVodWatchHistoryResponse> {
    const query = buildQuery({
      'page.page': params.page ?? 1,
      'page.pageSize': params.pageSize ?? 100,
      onlyUnfinished: params.onlyUnfinished,
    });
    return this.request<RawListVodWatchHistoryResponse>(`/api/v1/vod/history${query}`);
  }

  async deleteVodWatchHistory(videoId: string): Promise<RawDeleteVodWatchHistoryResponse> {
    return this.request<RawDeleteVodWatchHistoryResponse>(
      `/api/v1/vod/history/${encodeURIComponent(videoId)}`,
      { method: 'DELETE' },
    );
  }

  async clearVodWatchHistory(): Promise<RawClearVodWatchHistoryResponse> {
    return this.request<RawClearVodWatchHistoryResponse>('/api/v1/vod/history', {
      method: 'DELETE',
    });
  }

  async createVodUpload(body: CreateVodUploadBody): Promise<RawCreateVodUploadResponse> {
    return this.request<RawCreateVodUploadResponse>('/api/v1/vod/uploads', {
      method: 'POST',
      body: JSON.stringify(body),
    });
  }

  async completeVodUpload(
    videoId: string,
    rawObjectKey: string,
    options?: CompleteVodUploadOptions,
  ): Promise<RawCompleteVodUploadResponse> {
    const body: Record<string, unknown> = { rawObjectKey };
    if (options?.uploadId !== undefined && options.uploadId !== '') {
      body.upload_id = options.uploadId;
    }
    if (Array.isArray(options?.parts) && options.parts.length > 0) {
      body.parts = options.parts.map((part) => ({
        part_number: part.partNumber,
        etag: part.etag,
        size_bytes: part.sizeBytes,
      }));
    }
    return this.request<RawCompleteVodUploadResponse>(
      `/api/v1/vod/videos/${encodeURIComponent(videoId)}/complete`,
      {
        method: 'POST',
        body: JSON.stringify(body),
      },
    );
  }

  async signVodUploadParts(
    videoId: string,
    uploadId: string,
    partNumbers: number[],
  ): Promise<RawSignVodUploadPartsResponse> {
    return this.request<RawSignVodUploadPartsResponse>(
      `/api/v1/vod/uploads/${encodeURIComponent(videoId)}/parts/sign`,
      {
        method: 'POST',
        body: JSON.stringify({ upload_id: uploadId, part_numbers: partNumbers }),
      },
    );
  }

  async listVodUploadParts(
    videoId: string,
    uploadId: string,
  ): Promise<RawListVodUploadPartsResponse> {
    const query = buildQuery({ upload_id: uploadId });
    return this.request<RawListVodUploadPartsResponse>(
      `/api/v1/vod/uploads/${encodeURIComponent(videoId)}/parts${query}`,
    );
  }

  async abortVodUpload(
    videoId: string,
    uploadId: string,
  ): Promise<RawAbortVodUploadResponse> {
    return this.request<RawAbortVodUploadResponse>(
      `/api/v1/vod/uploads/${encodeURIComponent(videoId)}/abort`,
      {
        method: 'POST',
        body: JSON.stringify({ upload_id: uploadId }),
      },
    );
  }

  async createLiveRoom(body: CreateLiveRoomBody): Promise<RawCreateLiveRoomResponse> {
    return this.request<RawCreateLiveRoomResponse>('/api/v1/live/rooms', {
      method: 'POST',
      body: JSON.stringify(body),
    });
  }

  async enterLiveRoom(
    roomId: string,
    params: StreamParams = {},
  ): Promise<RawEnterLiveRoomResponse> {
    const query = buildQuery({
      region: params.region,
      isp: params.isp,
      hevcSupported: params.hevcSupported,
    });
    return this.request<RawEnterLiveRoomResponse>(
      `/api/v1/live/rooms/${encodeURIComponent(roomId)}/enter${query}`,
    );
  }

  async ensureLiveAbr(
    roomId: string,
    quality?: string,
  ): Promise<RawEnsureLiveAbrResponse> {
    const payload: Record<string, string> = {};
    const normalizedQuality = typeof quality === 'string' ? quality.trim() : '';
    if (normalizedQuality !== '') {
      payload.quality = normalizedQuality;
    }
    return this.request<RawEnsureLiveAbrResponse>(
      `/api/v1/live/rooms/${encodeURIComponent(roomId)}/abr/ensure`,
      {
        method: 'POST',
        body: JSON.stringify(payload),
      },
    );
  }

  async startLinkMic(
    roomId: string,
    body: StartLinkMicBody = {},
  ): Promise<RawStartLinkMicResponse> {
    return this.request<RawStartLinkMicResponse>(
      `/api/v1/live/rooms/${encodeURIComponent(roomId)}/link-mic/start`,
      {
        method: 'POST',
        body: JSON.stringify({
          guestUids: Array.isArray(body.guestUids) ? body.guestUids : [],
          layout: body.layout ?? 'grid',
        }),
      },
    );
  }

  async stopLinkMic(roomId: string): Promise<RawStopLinkMicResponse> {
    return this.request<RawStopLinkMicResponse>(
      `/api/v1/live/rooms/${encodeURIComponent(roomId)}/link-mic/stop`,
      {
        method: 'POST',
        body: JSON.stringify({}),
      },
    );
  }

  async applyLinkMic(
    roomId: string,
    options: { guestId?: string } = {},
  ): Promise<RawApplyLinkMicResponse> {
    const headers = linkMicGuestHeaders(options?.guestId);
    return this.request<RawApplyLinkMicResponse>(
      `/api/v1/live/rooms/${encodeURIComponent(roomId)}/link-mic/apply`,
      {
        method: 'POST',
        body: JSON.stringify({}),
        ...(headers ? { headers } : {}),
      },
    );
  }

  async listLinkMicApplications(
    roomId: string,
  ): Promise<RawListLinkMicApplicationsResponse> {
    return this.request<RawListLinkMicApplicationsResponse>(
      `/api/v1/live/rooms/${encodeURIComponent(roomId)}/link-mic/applications`,
    );
  }

  async approveLinkMic(
    roomId: string,
    applicantUid: string,
  ): Promise<RawApproveLinkMicResponse> {
    return this.request<RawApproveLinkMicResponse>(
      `/api/v1/live/rooms/${encodeURIComponent(roomId)}/link-mic/approve`,
      {
        method: 'POST',
        body: JSON.stringify({ applicantUid }),
      },
    );
  }

  async rejectLinkMic(
    roomId: string,
    applicantUid: string,
  ): Promise<RawRejectLinkMicResponse> {
    return this.request<RawRejectLinkMicResponse>(
      `/api/v1/live/rooms/${encodeURIComponent(roomId)}/link-mic/reject`,
      {
        method: 'POST',
        body: JSON.stringify({ applicantUid }),
      },
    );
  }

  async startPkBattle(
    roomId: string,
    body: StartPkBattleBody,
  ): Promise<RawStartPkBattleResponse> {
    return this.request<RawStartPkBattleResponse>(
      `/api/v1/live/rooms/${encodeURIComponent(roomId)}/pk/start`,
      {
        method: 'POST',
        body: JSON.stringify({
          awayRoomId: body.awayRoomId,
          durationSec: body.durationSec ?? 300,
        }),
      },
    );
  }

  async acceptPkBattle(pkId: string): Promise<RawAcceptPkBattleResponse> {
    return this.request<RawAcceptPkBattleResponse>(
      `/api/v1/live/pk/${encodeURIComponent(pkId)}/accept`,
      {
        method: 'POST',
        body: JSON.stringify({}),
      },
    );
  }

  async endPkBattle(pkId: string): Promise<RawEndPkBattleResponse> {
    return this.request<RawEndPkBattleResponse>(
      `/api/v1/live/pk/${encodeURIComponent(pkId)}/end`,
      {
        method: 'POST',
        body: JSON.stringify({}),
      },
    );
  }

  async getActivePkSession(roomId: string): Promise<RawGetActivePkSessionResponse> {
    return this.request<RawGetActivePkSessionResponse>(
      `/api/v1/live/rooms/${encodeURIComponent(roomId)}/pk`,
    );
  }

  async joinLinkMic(
    roomId: string,
    options: { guestId?: string } = {},
  ): Promise<RawJoinLinkMicResponse> {
    const headers = linkMicGuestHeaders(options?.guestId);
    return this.request<RawJoinLinkMicResponse>(
      `/api/v1/live/rooms/${encodeURIComponent(roomId)}/link-mic/join`,
      {
        method: 'POST',
        body: JSON.stringify({}),
        ...(headers ? { headers } : {}),
      },
    );
  }

  async leaveLinkMic(
    roomId: string,
    body: LeaveLinkMicBody = {},
  ): Promise<LeaveLinkMicResponse> {
    const payload: Record<string, unknown> = {};
    if (typeof body.targetUid === 'string' && body.targetUid.trim() !== '') {
      payload.targetUid = body.targetUid.trim();
    }
    if (body.muteOnly === true) {
      payload.muteOnly = true;
    }
    const headers = linkMicGuestHeaders(body.guestId);
    const raw = await this.request<RawLeaveLinkMicResponse>(
      `/api/v1/live/rooms/${encodeURIComponent(roomId)}/link-mic/leave`,
      {
        method: 'POST',
        body: JSON.stringify(payload),
        ...(headers ? { headers } : {}),
      },
    );
    return {
      status: typeof raw?.status === 'string' ? raw.status : String(raw?.status ?? ''),
      activeMicUids: Array.isArray(raw?.activeMicUids)
        ? raw.activeMicUids.filter(
            (item): item is string => typeof item === 'string',
          )
        : [],
    };
  }

  async sendDanmaku(
    roomId: string,
    body: SendDanmakuBody,
    options: InteractGuestOptions = {},
  ): Promise<RawSendDanmakuResponse> {
    const headers = linkMicGuestHeaders(options?.guestId);
    return this.request<RawSendDanmakuResponse>(
      `/api/v1/interact/rooms/${encodeURIComponent(roomId)}/danmaku`,
      {
        method: 'POST',
        body: JSON.stringify(body),
        ...(headers ? { headers } : {}),
      },
    );
  }

  async sendGift(
    roomId: string,
    body: SendGiftBody,
    options: InteractGuestOptions = {},
  ): Promise<RawSendGiftResponse> {
    const headers = linkMicGuestHeaders(options?.guestId);
    return this.request<RawSendGiftResponse>(
      `/api/v1/interact/rooms/${encodeURIComponent(roomId)}/gifts`,
      {
        method: 'POST',
        body: JSON.stringify(body),
        ...(headers ? { headers } : {}),
      },
    );
  }

  async sendLike(
    roomId: string,
    count: number,
    options: InteractGuestOptions = {},
  ): Promise<RawSendLikeResponse> {
    const headers = linkMicGuestHeaders(options?.guestId);
    return this.request<RawSendLikeResponse>(
      `/api/v1/interact/rooms/${encodeURIComponent(roomId)}/likes`,
      {
        method: 'POST',
        body: JSON.stringify({ count }),
        ...(headers ? { headers } : {}),
      },
    );
  }

  async getWalletBalance(
    options: InteractGuestOptions = {},
  ): Promise<RawGetWalletBalanceResponse> {
    const headers = linkMicGuestHeaders(options?.guestId);
    return this.request<RawGetWalletBalanceResponse>('/api/v1/interact/wallet', {
      ...(headers ? { headers } : {}),
    });
  }

  async rechargeWallet(
    amountCents: number,
    idempotencyKey: string,
    options: InteractGuestOptions = {},
  ): Promise<RawRechargeWalletResponse> {
    const headers = linkMicGuestHeaders(options?.guestId);
    return this.request<RawRechargeWalletResponse>(
      '/api/v1/interact/wallet/recharge',
      {
        method: 'POST',
        body: JSON.stringify({ amountCents, idempotencyKey }),
        ...(headers ? { headers } : {}),
      },
    );
  }

  async getRoomContributions(
    roomId: string,
    limit?: number,
  ): Promise<RawGetRoomContributionsResponse> {
    const query = buildQuery({ limit });
    return this.request<RawGetRoomContributionsResponse>(
      `/api/v1/interact/rooms/${encodeURIComponent(roomId)}/contributions${query}`,
    );
  }

  async stopPublish(id: string, publishId: string): Promise<{ status: 'pending'; pendingUntil: number }> {
    const raw = await this.request<RawStopStudioPublishResponse>(
      '/api/v1/studio/rooms/' + encodeURIComponent(id) + '/stop',
      { method: 'POST', body: JSON.stringify({ publishId }) },
    );
    return {
      status: (raw.status === 'pending' ? 'pending' : 'pending') as 'pending',
      pendingUntil: parseInt64(raw.pendingUntil, 0),
    };
  }

  async studioSnapshot(id: string): Promise<{
    roomId: string;
    status: string;
    publishId?: string;
    stopping?: boolean;
    observedAt: number;
    activeMicUids: string[];
    media: 'active' | 'offline' | 'unknown';
    stream: Omit<import('./srsStreams.ts').SrsActiveStream, 'url' | 'roomId'> | null;
  }> {
    const raw = await this.request<RawGetStudioSnapshotResponse>(
      '/api/v1/studio/rooms/' + encodeURIComponent(id) + '/snapshot',
    );
    const media =
      raw.media === 'active' || raw.media === 'offline' ? raw.media : 'unknown';
    return {
      roomId: typeof raw.roomId === 'string' ? raw.roomId : '',
      status: typeof raw.status === 'string' ? raw.status : '',
      publishId: typeof raw.publishId === 'string' ? raw.publishId : '',
      stopping: raw.stopping === true,
      observedAt: parseInt64(raw.observedAt, 0),
      activeMicUids: Array.isArray(raw.activeMicUids)
        ? raw.activeMicUids.filter((item): item is string => typeof item === 'string')
        : [],
      media,
      stream: raw.stream
        ? {
            app: typeof raw.stream.app === 'string' ? raw.stream.app : 'live',
            name: typeof raw.stream.name === 'string' ? raw.stream.name : '',
            active: raw.stream.active === true,
            clients: parseInt64(raw.stream.clients, 0),
            width: parseInt64(raw.stream.width, 0),
            height: parseInt64(raw.stream.height, 0),
            bitrateKbps: parseInt64(raw.stream.bitrateKbps, 0),
            audioCodec: typeof raw.stream.audioCodec === 'string' ? raw.stream.audioCodec : '',
            videoCodec: typeof raw.stream.videoCodec === 'string' ? raw.stream.videoCodec : '',
            recvBytes: parseInt64(raw.stream.recvBytes, 0),
            liveMs: parseInt64(raw.stream.liveMs, 0),
          }
        : null,
    };
  }

  async studioQuality(id: string): Promise<RoomQuality> {
    const raw = await this.request<RawGetStudioQualityResponse>(
      '/api/v1/studio/rooms/' + encodeURIComponent(id) + '/quality',
    );
    return {
      sessions: parseInt64(raw.sessions, 0),
      errors: parseInt64(raw.errors, 0),
      starts: parseInt64(raw.starts, 0),
      ttffSumMs: parseInt64(raw.ttffSumMs, 0),
      latestMs: parseInt64(raw.latestMs, 0),
      playMs: parseInt64(raw.playMs, 0),
      stallMs: parseInt64(raw.stallMs, 0),
      source: raw.source === 'clickhouse' ? 'clickhouse' : 'memory',
    };
  }

  async reportQoe(events: QoeReportEvent[]): Promise<RawQoeReportResponse> {
    return this.request<RawQoeReportResponse>('/qoe/v1/report', {
      keepalive: true,
      method: 'POST',
      body: JSON.stringify({ events }),
    });
  }
}

export const api = new PortalApiClient();
