/**
 * Centrifugo v5 WebSocket client integration for the live room.
 *
 * Pure publication parsing / dedup helpers live in this module too so they can
 * be unit tested under `node --test` without any DOM environment.
 */

import { Centrifuge } from 'centrifuge';
import type { Subscription } from 'centrifuge';
import { resolveCentrifugoWsUrl } from './streamUrl.ts';

export type CentrifugoConnectionStatus =
  | 'connecting'
  | 'connected'
  | 'reconnecting'
  | 'disconnected'
  | 'error';

export interface ParsedDanmakuPublication {
  kind: 'danmaku';
  id: string;
  roomId: string;
  userUid: string;
  content: string;
  color: string;
  mode: number;
  timestampMs: number;
}

export interface ParsedGiftPublication {
  kind: 'gift';
  ledgerId: string;
  roomId: string;
  senderUid: string;
  senderName: string;
  receiverUid: string;
  giftId: string;
  quantity: number;
  unitPriceCents: number;
  totalCents: number;
  timestampMs: number;
}

export interface ParsedLikePublication {
  kind: 'like';
  roomId: string;
  count: number;
  windowMs: number;
  timestampMs: number;
}

export interface ParsedSystemPublication {
  kind: 'system';
  roomId: string;
  eventType: string;
  text: string;
  payload?: Record<string, unknown> | null;
  timestampMs: number;
}

export interface StreamRouteChangedEvent {
  roomId: string;
  mode: 'mix' | 'origin';
  srsApp: string;
  srsStream: string;
  flvPath: string;
  hlsPath: string;
}

export interface PkSystemEvent {
  action: 'invited' | 'started' | 'score_update' | 'settled' | 'cancelled';
  pkId: string;
  homeRoomId: string;
  awayRoomId: string;
  homeAnchorUid: string;
  awayAnchorUid: string;
  status: string;
  durationSec: number;
  startedAtUnix: number;
  endsAtUnix: number;
  homeScoreCents: number;
  awayScoreCents: number;
}

export interface LinkMicSystemEvent {
  action: 'started' | 'stopped' | 'application_created' | 'application_decided';
  roomId: string;
  applicationId?: string;
  applicantUid?: string;
  status?: string;
  approved?: boolean;
  layout?: string;
  mixSrsStream?: string;
}

export type ParsedCentrifugoPublication =
  | ParsedDanmakuPublication
  | ParsedGiftPublication
  | ParsedLikePublication
  | ParsedSystemPublication;

const DANMAKU_DEFAULT_COLOR = '#F8FAFC';
const DANMAKU_ID_KEYS = ['messageId', 'message_id', 'danmaku_id', 'danmakuId'] as const;
const DANMAKU_CONTENT_KEYS = ['content', 'text', 'message'] as const;
const ROOM_ID_KEYS = ['room_id', 'roomId'] as const;
const TIMESTAMP_KEYS = ['timestamp_ms', 'timestampMs', 'ts'] as const;
const LIKE_COUNT_KEYS = [
  'count',
  'likeCount',
  'like_count',
  'likes',
  'deltaCount',
  'delta_count',
] as const;
const SYSTEM_TEXT_KEYS = ['text', 'message', 'content', 'notice'] as const;

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function parseJson(value: unknown): unknown {
  if (typeof value !== 'string') {
    return value;
  }
  const trimmed = value.trim();
  if (trimmed === '') {
    return null;
  }
  try {
    return JSON.parse(trimmed) as unknown;
  } catch {
    return null;
  }
}

function toRecord(value: unknown): Record<string, unknown> | null {
  const parsed = parseJson(value);
  return isRecord(parsed) ? parsed : null;
}

function readString(
  record: Record<string, unknown> | null,
  keys: readonly string[],
): string {
  if (!record) {
    return '';
  }
  for (const key of keys) {
    const value = record[key];
    if (typeof value === 'string') {
      const trimmed = value.trim();
      if (trimmed !== '') {
        return trimmed;
      }
    } else if (typeof value === 'number' && Number.isFinite(value)) {
      return String(value);
    }
  }
  return '';
}

function readInt(
  record: Record<string, unknown> | null,
  keys: readonly string[],
  fallback = 0,
): number {
  if (!record) {
    return fallback;
  }
  for (const key of keys) {
    const value = record[key];
    if (typeof value === 'number' && Number.isFinite(value)) {
      return Math.trunc(value);
    }
    if (typeof value === 'string' && value.trim() !== '') {
      const parsed = Number(value);
      if (Number.isFinite(parsed)) {
        return Math.trunc(parsed);
      }
    }
  }
  return fallback;
}

function channelRoomId(channel: string): string {
  const separator = channel.indexOf(':');
  return separator >= 0 ? channel.slice(separator + 1).trim() : '';
}

function parseDanmakuPublication(
  record: Record<string, unknown>,
  fallbackRoomId: string,
): ParsedDanmakuPublication | null {
  const content = readString(record, DANMAKU_CONTENT_KEYS);
  if (content === '') {
    return null;
  }
  return {
    kind: 'danmaku',
    id: readString(record, DANMAKU_ID_KEYS),
    roomId: readString(record, ROOM_ID_KEYS) || fallbackRoomId,
    userUid:
      readString(record, ['user_uid', 'userUid', 'sender_uid', 'senderUid', 'uid']) ||
      'anonymous',
    content,
    color: readString(record, ['color']) || DANMAKU_DEFAULT_COLOR,
    mode: readInt(record, ['mode'], 1),
    timestampMs: readInt(record, TIMESTAMP_KEYS, 0),
  };
}

function parseGiftPublication(
  record: Record<string, unknown>,
  fallbackRoomId: string,
): ParsedGiftPublication | null {
  const ledgerId = readString(record, ['ledgerId', 'ledger_id']);
  const giftId = readString(record, ['giftId', 'gift_id', 'gift']);
  if (ledgerId === '' && giftId === '') {
    return null;
  }
  const quantity = Math.max(
    1,
    readInt(record, ['quantity', 'count', 'gift_count', 'giftCount'], 1),
  );
  const unitPriceCents = Math.max(
    0,
    readInt(record, ['unitPriceCents', 'unit_price_cents'], 0),
  );
  const totalRaw = readInt(record, ['totalCents', 'total_cents'], 0);
  const senderUid =
    readString(record, ['sender_uid', 'senderUid', 'user_uid', 'userUid']) || 'anonymous';
  return {
    kind: 'gift',
    ledgerId,
    roomId: readString(record, ROOM_ID_KEYS) || fallbackRoomId,
    senderUid,
    senderName:
      readString(record, ['senderName', 'sender_name', 'senderNickname', 'sender_nickname']) ||
      senderUid,
    receiverUid: readString(record, ['receiver_uid', 'receiverUid']),
    giftId,
    quantity,
    unitPriceCents,
    totalCents: totalRaw > 0 ? totalRaw : unitPriceCents * quantity,
    timestampMs: readInt(record, TIMESTAMP_KEYS, 0),
  };
}

function parseLikePublication(
  primary: Record<string, unknown> | null,
  fallback: Record<string, unknown> | null,
  fallbackRoomId: string,
): ParsedLikePublication | null {
  let count = readInt(primary, LIKE_COUNT_KEYS, 0);
  if (count <= 0) {
    count = readInt(fallback, LIKE_COUNT_KEYS, 0);
  }
  if (count <= 0) {
    return null;
  }
  return {
    kind: 'like',
    roomId:
      readString(primary, ROOM_ID_KEYS) ||
      readString(fallback, ROOM_ID_KEYS) ||
      fallbackRoomId,
    count,
    windowMs:
      readInt(primary, ['window_ms', 'windowMs'], 0) ||
      readInt(fallback, ['window_ms', 'windowMs'], 0),
    timestampMs:
      readInt(primary, TIMESTAMP_KEYS, 0) || readInt(fallback, TIMESTAMP_KEYS, 0),
  };
}

function parseSystemPublication(
  record: Record<string, unknown>,
  fallbackRoomId: string,
): ParsedCentrifugoPublication | null {
  const eventType = readString(record, ['event_type', 'eventType']);
  const payloadRaw = record.payload ?? record.data;
  const inner = toRecord(payloadRaw);
  const payloadText =
    typeof payloadRaw === 'string' && inner === null ? payloadRaw.trim() : '';
  const typeLower = eventType.toLowerCase();
  const innerText = readString(inner, SYSTEM_TEXT_KEYS);

  if (
    typeLower.includes('like') ||
    (innerText === '' && readInt(inner, LIKE_COUNT_KEYS, 0) > 0)
  ) {
    const like = parseLikePublication(inner, record, fallbackRoomId);
    if (like) {
      return like;
    }
  }

  const pub: ParsedSystemPublication = {
    kind: 'system',
    roomId: readString(record, ROOM_ID_KEYS) || fallbackRoomId,
    eventType,
    text: innerText || payloadText || readString(record, SYSTEM_TEXT_KEYS),
    timestampMs:
      readInt(inner, TIMESTAMP_KEYS, 0) || readInt(record, TIMESTAMP_KEYS, 0),
  };
  if (
    inner &&
    (typeLower === 'stream_route_changed' ||
      typeLower.startsWith('pk_') ||
      typeLower.startsWith('linkmic_'))
  ) {
    pub.payload = inner;
  }
  return pub;
}

/** Extracts a `stream_route_changed` event from a parsed room_sys publication. */
export function parseStreamRouteChangedEvent(
  pub: ParsedSystemPublication,
): StreamRouteChangedEvent | null {
  if (pub.eventType.toLowerCase() !== 'stream_route_changed') {
    return null;
  }
  const payload = pub.payload ?? null;
  const srsStream = readString(payload, ['srs_stream', 'srsStream']);
  if (srsStream === '') {
    return null;
  }
  const modeRaw = readString(payload, ['mode']).toLowerCase();
  const mode: 'mix' | 'origin' = modeRaw === 'mix' ? 'mix' : 'origin';
  const srsApp = readString(payload, ['srs_app', 'srsApp']) || 'live';
  return {
    roomId: readString(payload, ROOM_ID_KEYS) || pub.roomId,
    mode,
    srsApp,
    srsStream,
    flvPath: readString(payload, ['flv_path', 'flvPath']) || `/${srsApp}/${srsStream}.flv`,
    hlsPath: readString(payload, ['hls_path', 'hlsPath']) || `/${srsApp}/${srsStream}.m3u8`,
  };
}

/** Extracts a PK lifecycle / score update event from a parsed room_sys publication. */
export function parsePkSystemEvent(pub: ParsedSystemPublication): PkSystemEvent | null {
  const type = pub.eventType.toLowerCase();
  let action: PkSystemEvent['action'] | null = null;
  if (type === 'pk_invited') action = 'invited';
  else if (type === 'pk_started') action = 'started';
  else if (type === 'pk_score_update' || type === 'pk_score_updated') action = 'score_update';
  else if (type === 'pk_settled') action = 'settled';
  else if (type === 'pk_cancelled') action = 'cancelled';
  if (!action) {
    return null;
  }
  const payload = pub.payload ?? null;
  const pkId = readString(payload, ['pk_id', 'pkId']);
  if (pkId === '') {
    return null;
  }
  return {
    action,
    pkId,
    homeRoomId: readString(payload, ['home_room_id', 'homeRoomId']),
    awayRoomId: readString(payload, ['away_room_id', 'awayRoomId']),
    homeAnchorUid: readString(payload, ['home_anchor_uid', 'homeAnchorUid']),
    awayAnchorUid: readString(payload, ['away_anchor_uid', 'awayAnchorUid']),
    status: readString(payload, ['status']),
    durationSec: readInt(payload, ['duration_sec', 'durationSec'], 300),
    startedAtUnix: readInt(payload, ['started_at_unix', 'startedAtUnix'], 0),
    endsAtUnix: readInt(payload, ['ends_at_unix', 'endsAtUnix'], 0),
    homeScoreCents: Math.max(0, readInt(payload, ['home_score_cents', 'homeScoreCents'], 0)),
    awayScoreCents: Math.max(0, readInt(payload, ['away_score_cents', 'awayScoreCents'], 0)),
  };
}

/** Extracts a link-mic lifecycle or approval event from a parsed room_sys publication. */
export function parseLinkMicSystemEvent(pub: ParsedSystemPublication): LinkMicSystemEvent | null {
  const type = pub.eventType.toLowerCase();
  const payload = pub.payload ?? null;
  const roomId = readString(payload, ROOM_ID_KEYS) || pub.roomId;
  if (type === 'linkmic_started') {
    return {
      action: 'started',
      roomId,
      layout: readString(payload, ['layout']) || 'grid',
      mixSrsStream: readString(payload, ['mix_srs_stream', 'mixSrsStream']),
    };
  }
  if (type === 'linkmic_stopped') {
    return { action: 'stopped', roomId };
  }
  if (type === 'linkmic_application_created') {
    return {
      action: 'application_created',
      roomId,
      applicationId: readString(payload, ['application_id', 'applicationId']),
      applicantUid: readString(payload, ['applicant_uid', 'applicantUid']),
      status: readString(payload, ['status']),
    };
  }
  if (type === 'linkmic_application_decided') {
    const approvedRaw = payload?.approved;
    const status = readString(payload, ['status']);
    return {
      action: 'application_decided',
      roomId,
      applicationId: readString(payload, ['application_id', 'applicationId']),
      applicantUid: readString(payload, ['applicant_uid', 'applicantUid']),
      status,
      approved:
        typeof approvedRaw === 'boolean'
          ? approvedRaw
          : status.toUpperCase().includes('APPROVED'),
    };
  }
  return null;
}

/**
 * Parses a Centrifugo publication payload for `room_chat:*`, `room_gift:*` and
 * `room_sys:*`. Accepts both snake_case payloads emitted by interact service and
 * camelCase variants, and both JSON object and JSON string `data`.
 */
export function parseCentrifugoPublication(
  channel: string,
  data: unknown,
): ParsedCentrifugoPublication | null {
  const channelName = typeof channel === 'string' ? channel.trim() : '';
  if (channelName === '') {
    return null;
  }
  const record = toRecord(data);
  if (!record) {
    return null;
  }
  const namespace = channelName.split(':')[0] ?? '';
  const fallbackRoomId = channelRoomId(channelName);
  const type = readString(record, ['type']).toLowerCase();

  if (namespace === 'room_gift') {
    if (type !== '' && type !== 'gift' && type !== 'gift_broadcast') {
      return null;
    }
    return parseGiftPublication(record, fallbackRoomId);
  }

  if (namespace === 'room_sys') {
    return parseSystemPublication(record, fallbackRoomId);
  }

  if (namespace === 'room_chat') {
    if (type === 'like_batch' || type === 'like' || type.includes('like')) {
      return parseLikePublication(record, null, fallbackRoomId);
    }
    if (type === 'danmaku') {
      return parseDanmakuPublication(record, fallbackRoomId);
    }
    const content = readString(record, DANMAKU_CONTENT_KEYS);
    if (content !== '') {
      return parseDanmakuPublication(record, fallbackRoomId);
    }
    return parseLikePublication(record, null, fallbackRoomId);
  }

  return null;
}

/**
 * Bounded FIFO id set used to suppress duplicate publications (including the
 * sender's own optimistic echo) without leaking memory over a long session.
 */
export class DedupTracker {
  private readonly capacity: number;
  private readonly ids = new Set<string>();
  private readonly order: string[] = [];

  constructor(capacity = 512) {
    this.capacity = Math.max(1, Math.floor(capacity));
  }

  mark(id: string): void {
    const key = typeof id === 'string' ? id.trim() : '';
    if (key === '' || this.ids.has(key)) {
      return;
    }
    this.ids.add(key);
    this.order.push(key);
    while (this.order.length > this.capacity) {
      const oldest = this.order.shift();
      if (oldest !== undefined) {
        this.ids.delete(oldest);
      }
    }
  }

  has(id: string): boolean {
    const key = typeof id === 'string' ? id.trim() : '';
    return key !== '' && this.ids.has(key);
  }

  /** Returns true when the id is new (and marks it); missing ids are never deduped. */
  claim(id: string): boolean {
    const key = typeof id === 'string' ? id.trim() : '';
    if (key === '') {
      return true;
    }
    if (this.ids.has(key)) {
      return false;
    }
    this.mark(key);
    return true;
  }

  clear(): void {
    this.ids.clear();
    this.order.length = 0;
  }

  get size(): number {
    return this.ids.size;
  }
}

export function resolveRoomChannels(
  roomId: string,
  channels?: readonly string[],
): string[] {
  const room = typeof roomId === 'string' ? roomId.trim() : '';
  const provided: string[] = [];
  const seen = new Set<string>();
  for (const channel of channels ?? []) {
    if (typeof channel !== 'string') {
      continue;
    }
    const trimmed = channel.trim();
    if (trimmed === '' || seen.has(trimmed)) {
      continue;
    }
    seen.add(trimmed);
    provided.push(trimmed);
  }
  if (provided.length > 0) {
    return provided;
  }
  if (room === '') {
    return [];
  }
  return [`room_chat:${room}`, `room_gift:${room}`, `room_sys:${room}`];
}

export interface RoomCentrifugoConnectOptions {
  roomId: string;
  wsUrl: string;
  token: string;
  channels?: readonly string[];
  onStatus?: (status: CentrifugoConnectionStatus) => void;
  onPublication?: (channel: string, data: unknown) => void;
}

export interface RoomCentrifugoConnection {
  client: Centrifuge;
  channels: string[];
  disconnect: () => void;
}

/**
 * Opens a real Centrifugo v5 WebSocket connection for a live room and
 * subscribes to its room channels. Returns null when no real token / room is
 * available so callers can keep the room usable in demo fallback mode.
 */
export function connectRoomCentrifugo(
  options: RoomCentrifugoConnectOptions,
): RoomCentrifugoConnection | null {
  const token = typeof options.token === 'string' ? options.token.trim() : '';
  const roomId = typeof options.roomId === 'string' ? options.roomId.trim() : '';
  if (token === '' || roomId === '') {
    return null;
  }
  const channels = resolveRoomChannels(roomId, options.channels);
  if (channels.length === 0) {
    return null;
  }
  const endpoint = resolveCentrifugoWsUrl(options.wsUrl || '/connection/websocket');
  if (endpoint === '') {
    return null;
  }

  const client = new Centrifuge(endpoint, {
    token,
    getToken: () => Promise.resolve(token),
  });
  let disposed = false;
  let hadConnected = false;
  const emitStatus = (status: CentrifugoConnectionStatus): void => {
    if (!disposed) {
      options.onStatus?.(status);
    }
  };
  emitStatus('connecting');
  client.on('connected', () => {
    hadConnected = true;
    emitStatus('connected');
  });
  client.on('connecting', () => {
    emitStatus(hadConnected ? 'reconnecting' : 'connecting');
  });
  client.on('disconnected', () => {
    emitStatus('disconnected');
  });
  client.on('error', () => {
    emitStatus('error');
  });

  const subscriptions: Subscription[] = [];
  for (const channel of channels) {
    const subscription = client.newSubscription(channel);
    subscription.on('publication', (context) => {
      if (disposed) {
        return;
      }
      options.onPublication?.(channel, context.data);
    });
    subscription.on('error', () => {
      emitStatus('error');
    });
    subscription.subscribe();
    subscriptions.push(subscription);
  }
  client.connect();

  return {
    client,
    channels,
    disconnect() {
      if (disposed) {
        return;
      }
      disposed = true;
      for (const subscription of subscriptions) {
        try {
          subscription.unsubscribe();
        } catch {
          // Ignore unsubscribe errors during teardown.
        }
        try {
          client.removeSubscription(subscription);
        } catch {
          // Ignore registry cleanup errors during teardown.
        }
      }
      try {
        client.disconnect();
      } catch {
        // Ignore disconnect errors during teardown.
      }
    },
  };
}
