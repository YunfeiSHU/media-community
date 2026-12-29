/**
 * Portal API client error class, query helper and request parameter types
 * (extracted from `api.ts` in REQ-12.3).
 */

import type { ApiErrorBody, UploadedPart } from './types.ts';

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
