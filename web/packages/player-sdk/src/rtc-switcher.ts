/**
 * Web CDN <-> LiveKit RTC switching controller for REQ-2.2.
 *
 * The module is intentionally DOM-free so it can run in Node-based unit tests
 * and in browser bundles alike. A real `livekit-client` module/Room instance or
 * a lightweight test stub can be injected through `createLiveKitDriver`.
 */

import {
  Z_INDEX,
  type PlayerState,
  type StreamSource,
} from './types.ts';
import { REDUCED_MOTION_QUERY, type TimerScheduler } from './ui-controller.ts';

export const DEFAULT_RTC_SWITCH_TIMEOUT_MS = 1000;

export const RTC_SESSION_MODES = [
  'cdn',
  'switching-to-rtc',
  'rtc',
  'switching-to-cdn',
  'destroyed',
] as const;

export type RtcSessionMode = (typeof RTC_SESSION_MODES)[number];
export type LiveRtcMode = RtcSessionMode;
export type RtcTimerScheduler = TimerScheduler;

export const RTC_SESSION_TRANSITIONS: Readonly<
  Record<RtcSessionMode, readonly RtcSessionMode[]>
> = {
  cdn: ['switching-to-rtc', 'destroyed'],
  'switching-to-rtc': ['rtc', 'cdn', 'destroyed'],
  rtc: ['switching-to-cdn', 'destroyed'],
  'switching-to-cdn': ['cdn', 'destroyed'],
  destroyed: [],
};

export function canTransitionRtcSessionMode(
  from: RtcSessionMode,
  to: RtcSessionMode,
): boolean {
  if (from === to) {
    return true;
  }
  return RTC_SESSION_TRANSITIONS[from].includes(to);
}

export const RTC_ERROR_CODES = [
  'RTC_DRIVER_NOT_CONFIGURED',
  'RTC_DRIVER_NOT_CONNECTED',
  'RTC_CONNECT_FAILED',
  'RTC_CONNECT_TIMEOUT',
  'RTC_CDN_PAUSE_FAILED',
  'RTC_CDN_RESTORE_FAILED',
  'RTC_INVALID_ARGUMENT',
  'RTC_INVALID_STATE',
  'RTC_NO_CDN_SOURCE',
  'RTC_DESTROYED',
  'RTC_SEAT_LIMIT_EXCEEDED',
  'RTC_OPERATION_FAILED',
] as const;

export type RtcErrorCode = (typeof RTC_ERROR_CODES)[number];

export interface RtcSwitchErrorOptions {
  code: RtcErrorCode;
  fatal?: boolean;
  cause?: unknown;
  context?: string;
  roomName?: string;
  timeoutMs?: number;
  elapsedMs?: number;
  rollbackFailed?: boolean;
}

export class RtcSwitchError extends Error {
  readonly code: RtcErrorCode;
  readonly fatal: boolean;
  readonly context?: string;
  readonly roomName?: string;
  readonly timeoutMs?: number;
  readonly elapsedMs?: number;
  readonly rollbackFailed?: boolean;

  constructor(message: string, options: RtcSwitchErrorOptions) {
    super(
      message,
      options.cause !== undefined ? { cause: options.cause } : undefined,
    );
    this.name = 'RtcSwitchError';
    this.code = options.code;
    this.fatal = options.fatal ?? false;
    this.context = options.context;
    this.roomName = options.roomName;
    this.timeoutMs = options.timeoutMs;
    this.elapsedMs = options.elapsedMs;
    this.rollbackFailed = options.rollbackFailed;
  }
}

export function isRtcSwitchError(value: unknown): value is RtcSwitchError {
  return value instanceof RtcSwitchError;
}

function errorMessage(error: unknown): string {
  if (error instanceof Error && error.message.length > 0) {
    return error.message;
  }
  if (typeof error === 'string' && error.length > 0) {
    return error;
  }
  return 'Unknown RTC error';
}

// ---------------------------------------------------------------------------
// PK / co-host view helpers (docs/07-ui-design-spec.md sections 1 & 3)
// ---------------------------------------------------------------------------

export const PK_HOME_COLOR = '#E11D48';
export const PK_AWAY_COLOR = '#06B6D4';
export const MAX_RTC_SEATS = 9;
export const MAX_COHOST_SEATS = MAX_RTC_SEATS;
export const RTC_PK_Z_INDEX = Z_INDEX.EFFECTS;
export const RTC_PK_LAYER_CLASS = 'z-40';

export interface PkProgress {
  homeScore: number;
  awayScore: number;
  homePercent: number;
  awayPercent: number;
  homeColor: typeof PK_HOME_COLOR;
  awayColor: typeof PK_AWAY_COLOR;
  isTie: boolean;
  leader: 'home' | 'away' | 'tie';
}

function normalizePkScore(value: unknown): number {
  return typeof value === 'number' && Number.isFinite(value) && value > 0
    ? value
    : 0;
}

function roundPercent(value: number): number {
  return Math.round(value * 100) / 100;
}

/**
 * Compute PK energy-bar percentages. Home uses `#E11D48` and away `#06B6D4`.
 * A tie (including zero / invalid scores) always falls back to 50 / 50.
 */
export function computePkProgress(
  homeScore: number,
  awayScore: number,
): PkProgress {
  const home = normalizePkScore(homeScore);
  const away = normalizePkScore(awayScore);
  const total = home + away;

  let homePercent = 50;
  let awayPercent = 50;
  let isTie = true;

  if (total > 0 && home !== away) {
    homePercent = roundPercent((home / total) * 100);
    awayPercent = roundPercent(100 - homePercent);
    isTie = home === away;
  }

  const leader: PkProgress['leader'] = isTie
    ? 'tie'
    : home > away
      ? 'home'
      : 'away';

  return {
    homeScore: home,
    awayScore: away,
    homePercent,
    awayPercent,
    homeColor: PK_HOME_COLOR,
    awayColor: PK_AWAY_COLOR,
    isTie,
    leader,
  };
}

export interface RtcSeat {
  identity: string;
  displayName?: string;
  role?: 'host' | 'cohost' | 'guest' | 'audience' | string;
  micEnabled?: boolean;
  cameraEnabled?: boolean;
  isLocal?: boolean;
  isSpeaking?: boolean;
  joinedAt?: number;
}

export interface RtcSeatValidationResult {
  valid: boolean;
  seatCount: number;
  maxSeats: number;
  remaining: number;
  code?: 'RTC_SEAT_LIMIT_EXCEEDED' | 'RTC_INVALID_SEAT_COUNT';
  message?: string;
}

export function validateRtcSeatCount(
  seatCount: number,
): RtcSeatValidationResult {
  if (!Number.isInteger(seatCount) || seatCount < 0) {
    return {
      valid: false,
      seatCount: Number.isFinite(seatCount) ? seatCount : 0,
      maxSeats: MAX_RTC_SEATS,
      remaining: 0,
      code: 'RTC_INVALID_SEAT_COUNT',
      message: `RTC seat count must be a non-negative integer, got ${String(seatCount)}`,
    };
  }
  if (seatCount > MAX_RTC_SEATS) {
    return {
      valid: false,
      seatCount,
      maxSeats: MAX_RTC_SEATS,
      remaining: 0,
      code: 'RTC_SEAT_LIMIT_EXCEEDED',
      message: `RTC supports at most ${MAX_RTC_SEATS} seats, got ${seatCount}`,
    };
  }
  return {
    valid: true,
    seatCount,
    maxSeats: MAX_RTC_SEATS,
    remaining: MAX_RTC_SEATS - seatCount,
  };
}

export function validateRtcSeats(
  seats: readonly RtcSeat[] | number,
): RtcSeatValidationResult {
  if (typeof seats === 'number') {
    return validateRtcSeatCount(seats);
  }
  return validateRtcSeatCount(seats.length);
}

export function canAddRtcSeat(
  currentSeatCount: number,
  additionalSeats: number = 1,
): boolean {
  if (!Number.isInteger(currentSeatCount) || currentSeatCount < 0) {
    return false;
  }
  if (!Number.isInteger(additionalSeats) || additionalSeats < 1) {
    return false;
  }
  return currentSeatCount + additionalSeats <= MAX_RTC_SEATS;
}

export function assertRtcSeatLimit(seatCount: number): void {
  if (!Number.isInteger(seatCount) || seatCount < 0) {
    throw new RtcSwitchError(
      `RTC seat count must be a non-negative integer, got ${String(seatCount)}`,
      {
        code: 'RTC_INVALID_ARGUMENT',
        fatal: false,
        context: 'assertRtcSeatLimit',
      },
    );
  }
  if (seatCount > MAX_RTC_SEATS) {
    throw new RtcSwitchError(
      `RTC supports at most ${MAX_RTC_SEATS} co-host seats, got ${seatCount}`,
      {
        code: 'RTC_SEAT_LIMIT_EXCEEDED',
        fatal: false,
        context: 'assertRtcSeatLimit',
      },
    );
  }
}

export interface RtcPkViewStateOptions {
  homeScore: number;
  awayScore: number;
  homeName?: string;
  awayName?: string;
  countdownSeconds?: number;
  seats?: readonly RtcSeat[];
  reducedMotion?: boolean;
  matchMedia?: (query: string) => { matches: boolean };
}

export interface RtcPkViewState {
  zIndex: typeof RTC_PK_Z_INDEX;
  cssClass: typeof RTC_PK_LAYER_CLASS;
  layer: 'effects';
  homeColor: typeof PK_HOME_COLOR;
  awayColor: typeof PK_AWAY_COLOR;
  progress: PkProgress;
  homePercent: number;
  awayPercent: number;
  homeScore: number;
  awayScore: number;
  homeName: string;
  awayName: string;
  countdownSeconds: number;
  seats: readonly RtcSeat[];
  seatCount: number;
  maxSeats: number;
  reducedMotion: boolean;
  animationsEnabled: boolean;
  dataAttributes: Readonly<Record<string, string>>;
}

function detectReducedMotion(options: {
  reducedMotion?: boolean;
  matchMedia?: (query: string) => { matches: boolean };
}): boolean {
  if (typeof options.reducedMotion === 'boolean') {
    return options.reducedMotion;
  }
  try {
    const mediaQuery =
      options.matchMedia ??
      (globalThis as unknown as {
        matchMedia?: (query: string) => { matches: boolean };
      }).matchMedia;
    if (typeof mediaQuery === 'function') {
      return Boolean(mediaQuery.call(globalThis, REDUCED_MOTION_QUERY).matches);
    }
  } catch {
    // Non-browser environment or blocked matchMedia: default to full motion.
  }
  return false;
}

/**
 * Build the z-40 PK / co-host overlay view model described by docs/07.
 */
export function createRtcPkViewState(
  options: RtcPkViewStateOptions,
): RtcPkViewState {
  const seats = options.seats ?? [];
  const seatValidation = validateRtcSeats(seats);
  if (!seatValidation.valid) {
    throw new RtcSwitchError(
      seatValidation.message ?? 'Invalid RTC seat list',
      {
        code:
          seatValidation.code === 'RTC_SEAT_LIMIT_EXCEEDED'
            ? 'RTC_SEAT_LIMIT_EXCEEDED'
            : 'RTC_INVALID_ARGUMENT',
        fatal: false,
        context: 'createRtcPkViewState',
      },
    );
  }
  const progress = computePkProgress(options.homeScore, options.awayScore);
  const rawCountdown = options.countdownSeconds ?? 0;
  const countdownSeconds = Number.isFinite(rawCountdown)
    ? Math.max(0, Math.floor(rawCountdown))
    : 0;
  const reducedMotion = detectReducedMotion(options);

  return {
    zIndex: RTC_PK_Z_INDEX,
    cssClass: RTC_PK_LAYER_CLASS,
    layer: 'effects',
    homeColor: PK_HOME_COLOR,
    awayColor: PK_AWAY_COLOR,
    progress,
    homePercent: progress.homePercent,
    awayPercent: progress.awayPercent,
    homeScore: progress.homeScore,
    awayScore: progress.awayScore,
    homeName: options.homeName ?? '主方',
    awayName: options.awayName ?? '客方',
    countdownSeconds,
    seats: [...seats],
    seatCount: seats.length,
    maxSeats: MAX_RTC_SEATS,
    reducedMotion,
    animationsEnabled: !reducedMotion,
    dataAttributes: {
      'data-z-index': String(RTC_PK_Z_INDEX),
      'data-layer': RTC_PK_LAYER_CLASS,
      'data-home-color': PK_HOME_COLOR,
      'data-away-color': PK_AWAY_COLOR,
      'data-reduced-motion': String(reducedMotion),
    },
  };
}

// ---------------------------------------------------------------------------
// LiveKit driver abstraction and default adapter
// ---------------------------------------------------------------------------

export interface LiveKitTrackLike {
  kind?: string;
  source?: string;
  sid?: string;
  stop?(): void;
  mediaStreamTrack?: { stop?(): void } | null;
}

export interface LiveKitParticipantInfo {
  identity: string;
  sid?: string;
  name?: string;
  isLocal: boolean;
  isSpeaking: boolean;
  metadata?: string;
  joinedAt?: number;
  audioTrack?: LiveKitTrackLike | null;
  videoTrack?: LiveKitTrackLike | null;
  tracks: readonly LiveKitTrackLike[];
}

export interface LiveKitLocalParticipantLike {
  identity?: string;
  sid?: string;
  name?: string;
  isLocal?: boolean;
  isSpeaking?: boolean;
  metadata?: string;
  joinedAt?: number;
  setMicrophoneEnabled?(
    enabled: boolean,
    options?: unknown,
  ): Promise<unknown> | unknown;
  setCameraEnabled?(
    enabled: boolean,
    options?: unknown,
  ): Promise<unknown> | unknown;
  getTrackPublication?(source: unknown): unknown;
  unpublishTrack?(track: unknown, stopOnUnpublish?: boolean): Promise<unknown> | unknown;
  trackPublications?: unknown;
  audioTrackPublications?: unknown;
  videoTrackPublications?: unknown;
  tracks?: unknown;
}

export interface LiveKitRoomLike {
  connect(url: string, token: string): Promise<void> | void;
  disconnect(): Promise<void> | void;
  on?(event: string, listener: (...args: unknown[]) => void): unknown;
  off?(event: string, listener: (...args: unknown[]) => void): unknown;
  localParticipant?: LiveKitLocalParticipantLike | null;
  participants?: unknown;
  name?: string;
  state?: unknown;
}

export interface LiveKitModuleLike {
  /** `Room` constructor from `livekit-client` (left permissive for easy injection). */
  Room: unknown;
  RoomEvent?: Readonly<Record<string, string>>;
  Track?: { Source?: Readonly<Record<string, string>> };
}

export interface LiveKitDriverEventMap {
  connected: { roomName?: string };
  disconnected: { reason?: string };
  reconnecting: undefined;
  reconnected: undefined;
  participantconnected: LiveKitParticipantInfo;
  participantdisconnected: LiveKitParticipantInfo;
  participantschange: { participants: readonly LiveKitParticipantInfo[] };
  tracksubscribed: {
    participant: LiveKitParticipantInfo;
    track: LiveKitTrackLike;
  };
  trackunsubscribed: {
    participant: LiveKitParticipantInfo;
    track: LiveKitTrackLike;
  };
  activesspeakerschanged: { participants: readonly LiveKitParticipantInfo[] };
  error: RtcSwitchError;
}

export type LiveKitDriverEventName = keyof LiveKitDriverEventMap;
export type LiveKitDriverEventListener<K extends LiveKitDriverEventName> = (
  payload: LiveKitDriverEventMap[K],
) => void;

/**
 * Driver contract for a LiveKit room. Implementations may wrap a real
 * `livekit-client` Room or be a DOM-free test stub.
 */
export interface LiveKitDriver {
  readonly isConnected?: boolean;
  readonly microphoneEnabled?: boolean;
  readonly cameraEnabled?: boolean;
  readonly roomName?: string | null;
  connect(wsUrl: string, token: string): Promise<void> | void;
  disconnect(): Promise<void> | void;
  setMicrophoneEnabled(enabled: boolean): Promise<void> | void;
  setCameraEnabled(enabled: boolean): Promise<void> | void;
  getParticipants?(): readonly LiveKitParticipantInfo[];
  on?<K extends LiveKitDriverEventName>(
    event: K,
    listener: LiveKitDriverEventListener<K>,
  ): () => void;
  off?<K extends LiveKitDriverEventName>(
    event: K,
    listener: LiveKitDriverEventListener<K>,
  ): void;
  releaseLocalTracks?(): Promise<void> | void;
}

/** Design-doc alias (REQ-2.2 AC-2). */
export type LiveKitRoomDriverContract = LiveKitDriver;

export interface LiveKitDriverOptions {
  /** Injected real Room instance or DOM-free stub. */
  room?: LiveKitRoomLike | object;
  /** Lazy Room factory; takes precedence over the module lookup when room is omitted. */
  roomFactory?: () => LiveKitRoomLike | object;
  /** Injected `livekit-client` module namespace (`{ Room, RoomEvent, Track }`). */
  livekit?: LiveKitModuleLike;
  roomName?: string;
  microphoneSource?: string;
  cameraSource?: string;
}

export type LiveKitDriverFactory = (options?: LiveKitDriverOptions) => LiveKitDriver;

interface ResolvedRoomEventNames {
  connected: string;
  disconnected: string;
  reconnecting: string;
  reconnected: string;
  participantConnected: string;
  participantDisconnected: string;
  trackSubscribed: string;
  trackUnsubscribed: string;
  activeSpeakersChanged: string;
  connectionError: string;
}

function resolveRoomEventNames(
  roomEvents: Readonly<Record<string, string>> | undefined,
): ResolvedRoomEventNames {
  const get = (key: string, fallback: string): string => {
    const value = roomEvents?.[key];
    return typeof value === 'string' && value.length > 0 ? value : fallback;
  };
  return {
    connected: get('Connected', 'connected'),
    disconnected: get('Disconnected', 'disconnected'),
    reconnecting: get('Reconnecting', 'reconnecting'),
    reconnected: get('Reconnected', 'reconnected'),
    participantConnected: get('ParticipantConnected', 'participantConnected'),
    participantDisconnected: get(
      'ParticipantDisconnected',
      'participantDisconnected',
    ),
    trackSubscribed: get('TrackSubscribed', 'trackSubscribed'),
    trackUnsubscribed: get('TrackUnsubscribed', 'trackUnsubscribed'),
    activeSpeakersChanged: get(
      'ActiveSpeakersChanged',
      'activeSpeakersChanged',
    ),
    connectionError: get('ConnectionError', 'connectionError'),
  };
}

function getGlobalLiveKitModule(): LiveKitModuleLike | undefined {
  const scope = globalThis as unknown as Record<string, unknown>;
  const candidate = scope.LiveKitClient ?? scope.LiveKit;
  if (
    candidate &&
    typeof candidate === 'object' &&
    typeof (candidate as { Room?: unknown }).Room === 'function'
  ) {
    return candidate as LiveKitModuleLike;
  }
  return undefined;
}

function isLiveKitModuleLike(value: unknown): value is LiveKitModuleLike {
  return (
    typeof value === 'object' &&
    value !== null &&
    typeof (value as { Room?: unknown }).Room === 'function'
  );
}

function isRoomLike(value: unknown): value is LiveKitRoomLike {
  if (!value || typeof value !== 'object') {
    return false;
  }
  const room = value as Partial<LiveKitRoomLike>;
  return (
    typeof room.connect === 'function' &&
    typeof room.disconnect === 'function'
  );
}

function resolveRoomAndModule(options: LiveKitDriverOptions): {
  room: LiveKitRoomLike;
  module: LiveKitModuleLike | undefined;
} {
  const module = options.livekit ?? getGlobalLiveKitModule();
  let candidate: unknown = options.room;
  if (candidate === undefined && options.roomFactory) {
    candidate = options.roomFactory();
  }
  if (candidate === undefined && module) {
    if (typeof module.Room !== 'function') {
      throw new RtcSwitchError(
        'Injected livekit module does not expose a Room constructor',
        {
          code: 'RTC_DRIVER_NOT_CONFIGURED',
          fatal: true,
          context: 'LiveKitRoomDriver',
        },
      );
    }
    const RoomCtor = module.Room as new () => unknown;
    candidate = new RoomCtor();
  }
  if (!isRoomLike(candidate)) {
    throw new RtcSwitchError(
      'LiveKitRoomDriver requires a livekit-client Room instance, roomFactory, or livekit module',
      {
        code: 'RTC_DRIVER_NOT_CONFIGURED',
        fatal: true,
        context: 'LiveKitRoomDriver',
      },
    );
  }
  return { room: candidate, module };
}

function sourceToKind(source: string | undefined): 'audio' | 'video' | undefined {
  if (!source) {
    return undefined;
  }
  const normalized = source.toLowerCase();
  if (
    normalized === 'microphone' ||
    normalized === 'screen_share_audio' ||
    normalized === 'audio'
  ) {
    return 'audio';
  }
  if (
    normalized === 'camera' ||
    normalized === 'screen_share' ||
    normalized === 'video'
  ) {
    return 'video';
  }
  return undefined;
}

interface CollectedTrackEntry {
  track: LiveKitTrackLike;
  kind?: string;
  source?: string;
}

function collectPublicationTracks(
  value: unknown,
  out: CollectedTrackEntry[],
  seen: Set<unknown>,
  forcedKind?: string,
): void {
  if (!value || typeof value !== 'object' || seen.has(value)) {
    return;
  }
  seen.add(value);

  if (Array.isArray(value)) {
    for (const item of value) {
      collectPublicationTracks(item, out, seen, forcedKind);
    }
    return;
  }
  if (value instanceof Map) {
    for (const item of value.values()) {
      collectPublicationTracks(item, out, seen, forcedKind);
    }
    return;
  }

  const record = value as Record<string, unknown>;
  const maybeIterable = value as { [Symbol.iterator]?: unknown };
  if (
    typeof maybeIterable[Symbol.iterator] === 'function' &&
    typeof record.stop !== 'function' &&
    !record.track
  ) {
    try {
      for (const item of value as Iterable<unknown>) {
        collectPublicationTracks(item, out, seen, forcedKind);
      }
      return;
    } catch {
      // Fall through to plain object handling.
    }
  }

  const publicationKind =
    typeof record.kind === 'string' ? record.kind : undefined;
  const source = typeof record.source === 'string' ? record.source : undefined;
  const rawTrack = record.track;
  if (rawTrack && typeof rawTrack === 'object') {
    const trackRecord = rawTrack as Record<string, unknown>;
    const kind =
      forcedKind ??
      publicationKind ??
      sourceToKind(source) ??
      (typeof trackRecord.kind === 'string' ? trackRecord.kind : undefined);
    const entry: CollectedTrackEntry = {
      track: rawTrack as LiveKitTrackLike,
    };
    if (kind !== undefined) {
      entry.kind = kind;
    }
    if (source !== undefined) {
      entry.source = source;
    }
    out.push(entry);
    return;
  }

  if (typeof record.stop === 'function' || record.mediaStreamTrack) {
    const kind =
      forcedKind ??
      publicationKind ??
      sourceToKind(source) ??
      (typeof record.kind === 'string' ? record.kind : undefined);
    const entry: CollectedTrackEntry = { track: value as LiveKitTrackLike };
    if (kind !== undefined) {
      entry.kind = kind;
    }
    if (source !== undefined) {
      entry.source = source;
    }
    out.push(entry);
    return;
  }

  // Plain object maps of publications.
  for (const item of Object.values(record)) {
    if (item && typeof item === 'object') {
      collectPublicationTracks(item, out, seen, forcedKind);
    }
  }
}

function isTrackLike(value: unknown): value is LiveKitTrackLike {
  if (!value || typeof value !== 'object') {
    return false;
  }
  const record = value as Record<string, unknown>;
  return typeof record.stop === 'function' || Boolean(record.mediaStreamTrack);
}

function resolveTrackArgument(
  track: unknown,
  publication?: unknown,
): LiveKitTrackLike | null {
  if (isTrackLike(track)) {
    return track;
  }
  if (track && typeof track === 'object') {
    const record = track as Record<string, unknown>;
    if (isTrackLike(record.track)) {
      return record.track;
    }
  }
  if (publication && typeof publication === 'object') {
    const record = publication as Record<string, unknown>;
    if (isTrackLike(record.track)) {
      return record.track;
    }
  }
  return null;
}

function normalizeParticipant(
  raw: unknown,
  fallback: { identity?: string; isLocal?: boolean } = {},
): LiveKitParticipantInfo {
  const record =
    raw && typeof raw === 'object'
      ? (raw as Record<string, unknown>)
      : ({} as Record<string, unknown>);
  const identity =
    typeof record.identity === 'string' && record.identity.length > 0
      ? record.identity
      : typeof record.sid === 'string' && record.sid.length > 0
        ? record.sid
        : (fallback.identity ?? '');
  const isLocal =
    typeof record.isLocal === 'boolean'
      ? record.isLocal
      : (fallback.isLocal ?? false);
  const isSpeaking = Boolean(record.isSpeaking);

  const entries: CollectedTrackEntry[] = [];
  const seen = new Set<unknown>();
  const fields: Array<[string, string | undefined]> = [
    ['audioTrackPublications', 'audio'],
    ['videoTrackPublications', 'video'],
    ['trackPublications', undefined],
    ['tracks', undefined],
  ];
  for (const [field, forcedKind] of fields) {
    collectPublicationTracks(record[field], entries, seen, forcedKind);
  }
  if (typeof record.getTrackPublication === 'function') {
    const getter = record.getTrackPublication as (source: string) => unknown;
    for (const source of ['microphone', 'camera']) {
      try {
        collectPublicationTracks(
          getter.call(raw, source),
          entries,
          seen,
          sourceToKind(source),
        );
      } catch {
        // Ignore optional publication lookups on test doubles.
      }
    }
  }

  const uniqueByTrack = new Map<LiveKitTrackLike, CollectedTrackEntry>();
  for (const entry of entries) {
    if (!uniqueByTrack.has(entry.track)) {
      uniqueByTrack.set(entry.track, entry);
    }
  }
  const uniqueEntries = [...uniqueByTrack.values()];
  const tracks = uniqueEntries.map((entry) => entry.track);

  const entryKind = (entry: CollectedTrackEntry): string | undefined => {
    if (entry.kind) {
      return entry.kind;
    }
    const fromSource = sourceToKind(entry.source);
    if (fromSource) {
      return fromSource;
    }
    return typeof entry.track.kind === 'string' ? entry.track.kind : undefined;
  };
  const audioEntry = uniqueEntries.find(
    (entry) => entryKind(entry) === 'audio',
  );
  const videoEntry = uniqueEntries.find(
    (entry) => entryKind(entry) === 'video',
  );

  const info: LiveKitParticipantInfo = {
    identity,
    isLocal,
    isSpeaking,
    audioTrack: audioEntry?.track ?? null,
    videoTrack: videoEntry?.track ?? null,
    tracks,
  };
  if (typeof record.sid === 'string' && record.sid.length > 0) {
    info.sid = record.sid;
  }
  if (typeof record.name === 'string' && record.name.length > 0) {
    info.name = record.name;
  }
  if (typeof record.metadata === 'string') {
    info.metadata = record.metadata;
  }
  if (typeof record.joinedAt === 'number' && Number.isFinite(record.joinedAt)) {
    info.joinedAt = record.joinedAt;
  }
  return info;
}

function getRoomRemoteParticipants(room: LiveKitRoomLike): unknown[] | null {
  const value = room.participants;
  if (value === undefined || value === null) {
    return null;
  }
  if (value instanceof Map) {
    return [...value.values()];
  }
  if (Array.isArray(value)) {
    return [...value];
  }
  if (typeof value === 'object') {
    const collection = value as {
      forEach?: (callback: (item: unknown, key: unknown) => void) => void;
      [Symbol.iterator]?: unknown;
    };
    if (typeof collection.forEach === 'function') {
      const out: unknown[] = [];
      collection.forEach((item) => out.push(item));
      return out;
    }
    if (typeof collection[Symbol.iterator] === 'function') {
      try {
        return Array.from(value as unknown as Iterable<unknown>);
      } catch {
        return null;
      }
    }
    return Object.values(value as Record<string, unknown>);
  }
  return null;
}

function mergeParticipantInfo(
  existing: LiveKitParticipantInfo,
  fresh: LiveKitParticipantInfo,
): LiveKitParticipantInfo {
  const tracks: LiveKitTrackLike[] = [];
  for (const track of [...existing.tracks, ...fresh.tracks]) {
    if (!tracks.includes(track)) {
      tracks.push(track);
    }
  }
  return {
    ...fresh,
    audioTrack: fresh.audioTrack ?? existing.audioTrack ?? null,
    videoTrack: fresh.videoTrack ?? existing.videoTrack ?? null,
    tracks,
  };
}

function getLocalParticipantTrackEntries(
  localParticipant: LiveKitLocalParticipantLike,
  microphoneSource: string,
  cameraSource: string,
): CollectedTrackEntry[] {
  const entries: CollectedTrackEntry[] = [];
  const seen = new Set<unknown>();
  collectPublicationTracks(
    localParticipant.audioTrackPublications,
    entries,
    seen,
    'audio',
  );
  collectPublicationTracks(
    localParticipant.videoTrackPublications,
    entries,
    seen,
    'video',
  );
  collectPublicationTracks(
    localParticipant.trackPublications,
    entries,
    seen,
  );
  collectPublicationTracks(localParticipant.tracks, entries, seen);
  if (typeof localParticipant.getTrackPublication === 'function') {
    for (const [source, kind] of [
      [microphoneSource, 'audio'],
      [cameraSource, 'video'],
    ] as const) {
      try {
        collectPublicationTracks(
          localParticipant.getTrackPublication(source),
          entries,
          seen,
          kind,
        );
      } catch {
        // Ignore optional publication lookup errors on stubs.
      }
    }
  }
  return entries;
}

/**
 * Default adapter implementing `LiveKitDriver`. It works against a real
 * `livekit-client` Room instance or any structurally compatible stub.
 */
export class LiveKitRoomDriver implements LiveKitDriver {
  readonly room: LiveKitRoomLike;

  private readonly eventNames: ResolvedRoomEventNames;
  private readonly microphoneSource: string;
  private readonly cameraSource: string;
  private readonly listeners = new Map<
    LiveKitDriverEventName,
    Set<(payload: never) => void>
  >();
  private readonly stoppedTracks = new Set<unknown>();
  private roomBindings: Array<{
    event: string;
    handler: (...args: unknown[]) => void;
  }> = [];
  private participantCache = new Map<string, LiveKitParticipantInfo>();
  private audioTrackRefs = new Set<unknown>();
  private videoTrackRefs = new Set<unknown>();
  private connectedValue = false;
  private connectAttempted = false;
  private suppressRoomDisconnectedEvent = false;
  private microphoneEnabledValue = false;
  private cameraEnabledValue = false;
  private roomNameValue?: string;

  constructor(options: LiveKitDriverOptions = {}) {
    const resolved = resolveRoomAndModule(options);
    this.room = resolved.room;
    const module = resolved.module;
    this.eventNames = resolveRoomEventNames(module?.RoomEvent);
    const sources = module?.Track?.Source ?? {};
    this.microphoneSource =
      options.microphoneSource ??
      (typeof sources.Microphone === 'string'
        ? sources.Microphone
        : 'microphone');
    this.cameraSource =
      options.cameraSource ??
      (typeof sources.Camera === 'string' ? sources.Camera : 'camera');
    this.roomNameValue =
      options.roomName ??
      (typeof this.room.name === 'string' && this.room.name.length > 0
        ? this.room.name
        : undefined);
  }

  get isConnected(): boolean {
    return this.connectedValue;
  }

  get microphoneEnabled(): boolean {
    return this.microphoneEnabledValue;
  }

  get cameraEnabled(): boolean {
    return this.cameraEnabledValue;
  }

  get roomName(): string | null {
    return this.roomNameValue ?? null;
  }

  on<K extends LiveKitDriverEventName>(
    event: K,
    listener: LiveKitDriverEventListener<K>,
  ): () => void {
    let set = this.listeners.get(event);
    if (!set) {
      set = new Set();
      this.listeners.set(event, set);
    }
    const stored = listener as (payload: never) => void;
    set.add(stored);
    return () => this.off(event, listener);
  }

  off<K extends LiveKitDriverEventName>(
    event: K,
    listener: LiveKitDriverEventListener<K>,
  ): void {
    const set = this.listeners.get(event);
    if (!set) {
      return;
    }
    set.delete(listener as (payload: never) => void);
    if (set.size === 0) {
      this.listeners.delete(event);
    }
  }

  private emit<K extends LiveKitDriverEventName>(
    event: K,
    payload: LiveKitDriverEventMap[K],
  ): void {
    const set = this.listeners.get(event);
    if (!set) {
      return;
    }
    for (const listener of [...set]) {
      (listener as LiveKitDriverEventListener<K>)(payload);
    }
  }

  async connect(wsUrl: string, token: string): Promise<void> {
    if (
      typeof wsUrl !== 'string' ||
      wsUrl.trim() === '' ||
      typeof token !== 'string' ||
      token.trim() === ''
    ) {
      throw new RtcSwitchError(
        'LiveKitDriver.connect() requires a non-empty wsUrl and token',
        {
          code: 'RTC_INVALID_ARGUMENT',
          fatal: false,
          context: 'LiveKitRoomDriver.connect',
        },
      );
    }
    if (this.connectedValue) {
      return;
    }
    this.connectAttempted = true;
    this.bindRoomEvents();
    try {
      await this.room.connect(wsUrl, token);
    } catch (error) {
      const wrapped = isRtcSwitchError(error)
        ? error
        : new RtcSwitchError(
            `LiveKit connect failed: ${errorMessage(error)}`,
            {
              code: 'RTC_CONNECT_FAILED',
              fatal: false,
              cause: error,
              context: 'LiveKitRoomDriver.connect',
            },
          );
      this.emit('error', wrapped);
      this.unbindRoomEvents();
      throw wrapped;
    }
    this.connectedValue = true;
    if (
      typeof this.room.name === 'string' &&
      this.room.name.length > 0
    ) {
      this.roomNameValue = this.room.name;
    }
    this.emitParticipantsChange();
    const payload: { roomName?: string } = {};
    if (this.roomNameValue !== undefined) {
      payload.roomName = this.roomNameValue;
    }
    this.emit('connected', payload);
  }

  async disconnect(): Promise<void> {
    const hadSession = this.connectedValue || this.connectAttempted;
    const hadParticipantsBeforeRelease =
      this.participantCache.size > 0 || this.microphoneEnabledValue;
    let firstError: unknown = null;
    try {
      this.releaseLocalTracksSync();
    } catch (error) {
      firstError = error;
    }

    let disconnectError: unknown = null;
    let disconnectPromise: Promise<unknown> | undefined;
    this.suppressRoomDisconnectedEvent = true;
    try {
      if (hadSession) {
        const result = this.room.disconnect();
        if (
          result !== null &&
          result !== undefined &&
          typeof (result as PromiseLike<unknown>).then === 'function'
        ) {
          disconnectPromise = Promise.resolve(result);
        }
      }
    } catch (error) {
      disconnectError = error;
    }
    if (disconnectPromise) {
      try {
        await disconnectPromise;
      } catch (error) {
        disconnectError = error;
      }
    }
    this.suppressRoomDisconnectedEvent = false;
    this.connectedValue = false;
    this.connectAttempted = false;
    this.unbindRoomEvents();
    const hadParticipants =
      this.participantCache.size > 0 || hadParticipantsBeforeRelease;
    this.participantCache.clear();
    this.audioTrackRefs.clear();
    this.videoTrackRefs.clear();
    this.microphoneEnabledValue = false;
    this.cameraEnabledValue = false;
    if (hadParticipants) {
      this.emit('participantschange', { participants: [] });
    }
    if (hadSession) {
      this.emit('disconnected', {});
    }

    if (firstError !== null) {
      throw firstError;
    }
    if (disconnectError !== null) {
      throw disconnectError;
    }
  }

  async setMicrophoneEnabled(enabled: boolean): Promise<void> {
    const localParticipant = this.requireLocalParticipant('setMicrophoneEnabled');
    if (typeof localParticipant.setMicrophoneEnabled !== 'function') {
      throw new RtcSwitchError(
        'LiveKit localParticipant does not support setMicrophoneEnabled()',
        {
          code: 'RTC_DRIVER_NOT_CONFIGURED',
          fatal: true,
          context: 'LiveKitRoomDriver.setMicrophoneEnabled',
        },
      );
    }
    const result = await localParticipant.setMicrophoneEnabled(enabled);
    this.microphoneEnabledValue = enabled;
    if (enabled) {
      this.recordLocalTrackResult(result, this.audioTrackRefs);
      const entries = getLocalParticipantTrackEntries(
        localParticipant,
        this.microphoneSource,
        this.cameraSource,
      );
      for (const entry of entries) {
        if (this.entryKind(entry) === 'audio') {
          this.audioTrackRefs.add(entry.track);
        }
      }
    } else {
      const entries = getLocalParticipantTrackEntries(
        localParticipant,
        this.microphoneSource,
        this.cameraSource,
      );
      for (const entry of entries) {
        if (this.entryKind(entry) === 'audio') {
          this.audioTrackRefs.add(entry.track);
        }
      }
      this.stopTrackSet(this.audioTrackRefs);
      this.audioTrackRefs.clear();
    }
  }

  async setCameraEnabled(enabled: boolean): Promise<void> {
    const localParticipant = this.requireLocalParticipant('setCameraEnabled');
    if (typeof localParticipant.setCameraEnabled !== 'function') {
      throw new RtcSwitchError(
        'LiveKit localParticipant does not support setCameraEnabled()',
        {
          code: 'RTC_DRIVER_NOT_CONFIGURED',
          fatal: true,
          context: 'LiveKitRoomDriver.setCameraEnabled',
        },
      );
    }
    const result = await localParticipant.setCameraEnabled(enabled);
    this.cameraEnabledValue = enabled;
    if (enabled) {
      this.recordLocalTrackResult(result, this.videoTrackRefs);
      const entries = getLocalParticipantTrackEntries(
        localParticipant,
        this.microphoneSource,
        this.cameraSource,
      );
      for (const entry of entries) {
        if (this.entryKind(entry) === 'video') {
          this.videoTrackRefs.add(entry.track);
        }
      }
    } else {
      const entries = getLocalParticipantTrackEntries(
        localParticipant,
        this.microphoneSource,
        this.cameraSource,
      );
      for (const entry of entries) {
        if (this.entryKind(entry) === 'video') {
          this.videoTrackRefs.add(entry.track);
        }
      }
      this.stopTrackSet(this.videoTrackRefs);
      this.videoTrackRefs.clear();
    }
  }

  async releaseLocalTracks(): Promise<void> {
    this.releaseLocalTracksSync();
  }

  private releaseLocalTracksSync(): void {
    const toStop: unknown[] = [];
    for (const track of this.audioTrackRefs) {
      toStop.push(track);
    }
    for (const track of this.videoTrackRefs) {
      toStop.push(track);
    }
    const localParticipant = this.room.localParticipant;
    if (localParticipant) {
      const entries = getLocalParticipantTrackEntries(
        localParticipant,
        this.microphoneSource,
        this.cameraSource,
      );
      for (const entry of entries) {
        toStop.push(entry.track);
      }
    }
    for (const track of toStop) {
      this.stopTrack(track);
    }
    this.audioTrackRefs.clear();
    this.videoTrackRefs.clear();
    this.microphoneEnabledValue = false;
    this.cameraEnabledValue = false;
  }

  getParticipants(): readonly LiveKitParticipantInfo[] {
    if (!this.connectedValue) {
      return [];
    }
    const result: LiveKitParticipantInfo[] = [];
    const seen = new Set<string>();
    const localParticipant = this.room.localParticipant;
    if (localParticipant) {
      const localInfo = normalizeParticipant(localParticipant, {
        identity: 'local',
        isLocal: true,
      });
      result.push(localInfo);
      if (localInfo.identity) {
        seen.add(localInfo.identity);
      }
    }

    const remotes = getRoomRemoteParticipants(this.room);
    if (remotes !== null) {
      const nextCache = new Map<string, LiveKitParticipantInfo>(
        this.participantCache,
      );
      for (const raw of remotes) {
        const info = normalizeParticipant(raw);
        if (!info.identity) {
          continue;
        }
        const existing = nextCache.get(info.identity);
        nextCache.set(
          info.identity,
          existing ? mergeParticipantInfo(existing, info) : info,
        );
      }
      this.participantCache = nextCache;
    }

    for (const info of this.participantCache.values()) {
      if (!info.identity || seen.has(info.identity)) {
        continue;
      }
      result.push(info);
      seen.add(info.identity);
    }
    return result;
  }

  private requireLocalParticipant(action: string): LiveKitLocalParticipantLike {
    if (!this.connectedValue) {
      throw new RtcSwitchError(
        `Cannot call ${action}() before LiveKit room is connected`,
        {
          code: 'RTC_DRIVER_NOT_CONNECTED',
          fatal: false,
          context: `LiveKitRoomDriver.${action}`,
        },
      );
    }
    const localParticipant = this.room.localParticipant;
    if (!localParticipant) {
      throw new RtcSwitchError(
        'LiveKit room has no localParticipant',
        {
          code: 'RTC_DRIVER_NOT_CONFIGURED',
          fatal: true,
          context: `LiveKitRoomDriver.${action}`,
        },
      );
    }
    return localParticipant;
  }

  private recordLocalTrackResult(
    result: unknown,
    target: Set<unknown>,
  ): void {
    if (!result || typeof result !== 'object') {
      return;
    }
    const record = result as Record<string, unknown>;
    if (record.track && typeof record.track === 'object') {
      target.add(record.track);
      return;
    }
    if (isTrackLike(result)) {
      target.add(result);
    }
  }

  private entryKind(entry: CollectedTrackEntry): string | undefined {
    if (entry.kind) {
      return entry.kind;
    }
    const fromSource = sourceToKind(entry.source);
    if (fromSource) {
      return fromSource;
    }
    return typeof entry.track.kind === 'string'
      ? entry.track.kind
      : undefined;
  }

  private stopTrackSet(tracks: Iterable<unknown>): void {
    for (const track of tracks) {
      this.stopTrack(track);
    }
  }

  private stopTrack(track: unknown): void {
    if (!track || typeof track !== 'object') {
      return;
    }
    const target = track as LiveKitTrackLike;
    if (this.stoppedTracks.has(target)) {
      return;
    }
    this.stoppedTracks.add(target);
    try {
      target.stop?.();
    } catch {
      // Track cleanup must never block the switch.
    }
    const mediaTrack = target.mediaStreamTrack;
    if (
      mediaTrack &&
      typeof mediaTrack === 'object' &&
      mediaTrack !== target &&
      !this.stoppedTracks.has(mediaTrack)
    ) {
      this.stoppedTracks.add(mediaTrack);
      try {
        mediaTrack.stop?.();
      } catch {
        // Track cleanup must never block the switch.
      }
    }
  }

  private bindRoomEvents(): void {
    this.unbindRoomEvents();
    const room = this.room;
    if (typeof room.on !== 'function') {
      return;
    }
    const bind = (
      event: string,
      handler: (...args: unknown[]) => void,
    ): void => {
      room.on?.(event, handler);
      this.roomBindings.push({ event, handler });
    };
    const names = this.eventNames;

    bind(names.connected, () => {
      this.connectedValue = true;
    });
    bind(names.disconnected, (reason?: unknown) => {
      this.handleRoomDisconnected(reason);
    });
    bind(names.reconnecting, () => {
      this.emit('reconnecting', undefined);
    });
    bind(names.reconnected, () => {
      this.connectedValue = true;
      this.emitParticipantsChange();
      this.emit('reconnected', undefined);
    });
    bind(names.participantConnected, (participant?: unknown) => {
      const info = normalizeParticipant(participant);
      if (info.identity) {
        this.participantCache.set(info.identity, info);
      }
      this.emit('participantconnected', info);
      this.emitParticipantsChange();
    });
    bind(names.participantDisconnected, (participant?: unknown) => {
      const info = normalizeParticipant(participant);
      if (info.identity) {
        this.participantCache.delete(info.identity);
      }
      this.emit('participantdisconnected', info);
      this.emitParticipantsChange();
    });
    bind(
      names.trackSubscribed,
      (track?: unknown, publication?: unknown, participant?: unknown) => {
        const info = normalizeParticipant(participant);
        const trackLike = resolveTrackArgument(track, publication);
        if (info.identity) {
          const existing = this.participantCache.get(info.identity);
          const merged = existing ? mergeParticipantInfo(existing, info) : info;
          if (trackLike) {
            const tracks = merged.tracks.includes(trackLike)
              ? [...merged.tracks]
              : [...merged.tracks, trackLike];
            const publicationRecord =
              publication && typeof publication === 'object'
                ? (publication as Record<string, unknown>)
                : {};
            const kind =
              (typeof publicationRecord.kind === 'string'
                ? publicationRecord.kind
                : undefined) ??
              sourceToKind(
                typeof publicationRecord.source === 'string'
                  ? publicationRecord.source
                  : undefined,
              ) ??
              (typeof trackLike.kind === 'string' ? trackLike.kind : undefined);
            this.participantCache.set(info.identity, {
              ...merged,
              tracks,
              audioTrack:
                kind === 'audio' ? trackLike : merged.audioTrack ?? null,
              videoTrack:
                kind === 'video' ? trackLike : merged.videoTrack ?? null,
            });
          } else {
            this.participantCache.set(info.identity, merged);
          }
        }
        if (trackLike) {
          this.emit('tracksubscribed', { participant: info, track: trackLike });
        }
        this.emitParticipantsChange();
      },
    );
    bind(
      names.trackUnsubscribed,
      (track?: unknown, publication?: unknown, participant?: unknown) => {
        const info = normalizeParticipant(participant);
        const trackLike = resolveTrackArgument(track, publication);
        if (info.identity && trackLike) {
          const existing = this.participantCache.get(info.identity);
          if (existing) {
            this.participantCache.set(info.identity, {
              ...existing,
              tracks: existing.tracks.filter((item) => item !== trackLike),
              audioTrack:
                existing.audioTrack === trackLike ? null : existing.audioTrack,
              videoTrack:
                existing.videoTrack === trackLike ? null : existing.videoTrack,
            });
          }
        }
        if (trackLike) {
          this.emit('trackunsubscribed', {
            participant: info,
            track: trackLike,
          });
        }
        this.emitParticipantsChange();
      },
    );
    bind(names.activeSpeakersChanged, (speakers?: unknown) => {
      const rawList = Array.isArray(speakers) ? speakers : [];
      const infos: LiveKitParticipantInfo[] = [];
      for (const speaker of rawList) {
        const info = normalizeParticipant(speaker);
        infos.push(info);
        if (info.identity) {
          const existing = this.participantCache.get(info.identity);
          this.participantCache.set(
            info.identity,
            existing
              ? { ...existing, isSpeaking: info.isSpeaking }
              : info,
          );
        }
      }
      this.emit('activesspeakerschanged', { participants: infos });
      this.emitParticipantsChange();
    });
    bind(names.connectionError, (error?: unknown) => {
      const wrapped = isRtcSwitchError(error)
        ? error
        : new RtcSwitchError(
            `LiveKit connection error: ${errorMessage(error)}`,
            {
              code: 'RTC_CONNECT_FAILED',
              fatal: false,
              cause: error,
              context: 'LiveKitRoomDriver.connectionError',
            },
          );
      this.emit('error', wrapped);
    });
  }

  private unbindRoomEvents(): void {
    const room = this.room;
    if (typeof room.off === 'function') {
      for (const binding of this.roomBindings) {
        try {
          room.off(binding.event, binding.handler);
        } catch {
          // Ignore listener removal errors from third-party rooms.
        }
      }
    }
    this.roomBindings = [];
  }

  private handleRoomDisconnected(reason?: unknown): void {
    const wasConnected = this.connectedValue;
    this.connectedValue = false;
    this.connectAttempted = false;
    this.microphoneEnabledValue = false;
    this.cameraEnabledValue = false;
    const hadParticipants = this.participantCache.size > 0;
    this.participantCache.clear();
    this.audioTrackRefs.clear();
    this.videoTrackRefs.clear();
    if (hadParticipants) {
      this.emit('participantschange', { participants: [] });
    }
    if (wasConnected && !this.suppressRoomDisconnectedEvent) {
      const payload: { reason?: string } = {};
      if (reason !== undefined && reason !== null) {
        payload.reason =
          typeof reason === 'string' ? reason : String(reason);
      }
      this.emit('disconnected', payload);
    }
  }

  private emitParticipantsChange(): void {
    this.emit('participantschange', { participants: this.getParticipants() });
  }
}

export function createLiveKitDriver(
  optionsOrModule: LiveKitDriverOptions | LiveKitModuleLike = {},
): LiveKitDriver {
  const options: LiveKitDriverOptions = isLiveKitModuleLike(optionsOrModule)
    ? { livekit: optionsOrModule }
    : (optionsOrModule as LiveKitDriverOptions);
  return new LiveKitRoomDriver(options);
}

// ---------------------------------------------------------------------------
// CDN <-> RTC session controller
// ---------------------------------------------------------------------------

export interface RtcCdnPlayerLike {
  readonly state?: PlayerState | string;
  readonly currentSource?: StreamSource | null;
  pause(): Promise<void> | void;
  load(source: StreamSource): Promise<void> | void;
  play(): Promise<void> | void;
  unload?(): Promise<void> | void;
  destroy?(): void;
}

export interface SwitchToRtcOptions {
  wsUrl: string;
  token: string;
  roomName?: string;
  enableAudio?: boolean;
  enableVideo?: boolean;
  timeoutMs?: number;
}

export type RtcSwitchOptions = SwitchToRtcOptions;

export interface LiveRtcSessionControllerOptions {
  player?: RtcCdnPlayerLike;
  cdnPlayer?: RtcCdnPlayerLike;
  driver?: LiveKitDriver;
  driverFactory?: () => LiveKitDriver;
  scheduler?: RtcTimerScheduler;
  now?: () => number;
  defaultTimeoutMs?: number;
}

export interface RtcSessionSnapshot {
  mode: RtcSessionMode;
  roomName: string | null;
  lastSwitchDurationMs: number | null;
  retainedSource: StreamSource | null;
  audioEnabled: boolean;
  videoEnabled: boolean;
  participants: readonly LiveKitParticipantInfo[];
}

export interface RtcSwitchResult extends RtcSessionSnapshot {
  success: boolean;
  direction: 'to-rtc' | 'to-cdn';
  durationMs: number;
}

export interface LiveRtcSessionEventMap {
  statechange: { previousMode: RtcSessionMode; mode: RtcSessionMode };
  error: RtcSwitchError;
  switchcomplete: {
    direction: 'to-rtc' | 'to-cdn';
    durationMs: number;
    roomName: string | null;
  };
  participantschange: { participants: readonly LiveKitParticipantInfo[] };
  destroy: undefined;
}

export type LiveRtcSessionEventName = keyof LiveRtcSessionEventMap;
export type LiveRtcSessionEventListener<
  K extends LiveRtcSessionEventName,
> = (payload: LiveRtcSessionEventMap[K]) => void;

const defaultScheduler: RtcTimerScheduler = {
  setTimeout(handler: () => void, delayMs: number): unknown {
    return globalThis.setTimeout(handler, delayMs);
  },
  clearTimeout(handle: unknown): void {
    globalThis.clearTimeout(
      handle as ReturnType<typeof globalThis.setTimeout>,
    );
  },
};

function isCdnPlayerLike(value: unknown): value is RtcCdnPlayerLike {
  if (!value || typeof value !== 'object') {
    return false;
  }
  const candidate = value as Partial<RtcCdnPlayerLike>;
  return (
    typeof candidate.load === 'function' &&
    typeof candidate.play === 'function' &&
    typeof candidate.pause === 'function'
  );
}

function isLiveKitDriver(value: unknown): value is LiveKitDriver {
  if (!value || typeof value !== 'object') {
    return false;
  }
  const candidate = value as Partial<LiveKitDriver>;
  return (
    typeof candidate.connect === 'function' &&
    typeof candidate.disconnect === 'function'
  );
}

function areParticipantListsEqual(
  left: readonly LiveKitParticipantInfo[],
  right: readonly LiveKitParticipantInfo[],
): boolean {
  if (left.length !== right.length) {
    return false;
  }
  return left.every((item, index) => {
    const other = right[index];
    if (!other) {
      return false;
    }
    if (item === other) {
      return true;
    }
    if (
      item.identity !== other.identity ||
      item.name !== other.name ||
      item.isLocal !== other.isLocal ||
      item.isSpeaking !== other.isSpeaking ||
      item.audioTrack !== other.audioTrack ||
      item.videoTrack !== other.videoTrack ||
      item.tracks.length !== other.tracks.length
    ) {
      return false;
    }
    return item.tracks.every((track, trackIndex) => track === other.tracks[trackIndex]);
  });
}

export class LiveRtcSessionController {
  readonly player: RtcCdnPlayerLike;

  private modeValue: RtcSessionMode = 'cdn';
  private roomNameValue: string | null = null;
  private lastSwitchDurationMsValue: number | null = null;
  private retainedSourceValue: StreamSource | null = null;
  private audioEnabledValue: boolean = false;
  private videoEnabledValue: boolean = false;
  private participantsValue: LiveKitParticipantInfo[] = [];
  private operationToken: number = 0;
  private readonly injectedDriver: LiveKitDriver | null;
  private readonly driverFactory: (() => LiveKitDriver) | null;
  private readonly scheduler: RtcTimerScheduler;
  private readonly now: () => number;
  private readonly defaultTimeoutMs: number;
  private resolvedDriver: LiveKitDriver | null = null;
  private driverUnsubscribers: Array<() => void> = [];
  private readonly listeners = new Map<
    LiveRtcSessionEventName,
    Set<(payload: never) => void>
  >();

  constructor(options: LiveRtcSessionControllerOptions);
  constructor(player: RtcCdnPlayerLike, options?: LiveRtcSessionControllerOptions);
  constructor(
    player: RtcCdnPlayerLike,
    driver: LiveKitDriver,
    options?: LiveRtcSessionControllerOptions,
  );
  constructor(
    first: LiveRtcSessionControllerOptions | RtcCdnPlayerLike,
    second?: LiveKitDriver | LiveRtcSessionControllerOptions,
    third?: LiveRtcSessionControllerOptions,
  ) {
    let options: LiveRtcSessionControllerOptions;
    if (isCdnPlayerLike(first)) {
      if (isLiveKitDriver(second)) {
        options = { ...(third ?? {}), player: first, driver: second };
      } else {
        options = {
          ...((second as LiveRtcSessionControllerOptions | undefined) ?? {}),
          player: first,
        };
      }
    } else {
      options = { ...(first as LiveRtcSessionControllerOptions) };
    }
    const player = options.player ?? options.cdnPlayer;
    if (!player) {
      throw new RtcSwitchError(
        'LiveRtcSessionController requires a CDN player',
        {
          code: 'RTC_INVALID_ARGUMENT',
          fatal: true,
          context: 'LiveRtcSessionController.constructor',
        },
      );
    }
    this.player = player;
    this.injectedDriver = options.driver ?? null;
    this.driverFactory = options.driverFactory ?? null;
    this.scheduler = options.scheduler ?? defaultScheduler;
    this.now = options.now ?? (() => Date.now());
    this.defaultTimeoutMs =
      options.defaultTimeoutMs ?? DEFAULT_RTC_SWITCH_TIMEOUT_MS;
    if (
      !Number.isFinite(this.defaultTimeoutMs) ||
      this.defaultTimeoutMs < 0
    ) {
      throw new RtcSwitchError(
        `defaultTimeoutMs must be a non-negative finite number, got ${String(this.defaultTimeoutMs)}`,
        {
          code: 'RTC_INVALID_ARGUMENT',
          fatal: true,
          context: 'LiveRtcSessionController.constructor',
        },
      );
    }
  }

  get mode(): RtcSessionMode {
    return this.modeValue;
  }

  get roomName(): string | null {
    return this.roomNameValue;
  }

  get lastSwitchDurationMs(): number | null {
    return this.lastSwitchDurationMsValue;
  }

  get retainedSource(): StreamSource | null {
    return this.retainedSourceValue;
  }

  get audioEnabled(): boolean {
    return this.audioEnabledValue;
  }

  get videoEnabled(): boolean {
    return this.videoEnabledValue;
  }

  get microphoneEnabled(): boolean {
    return this.audioEnabledValue;
  }

  get cameraEnabled(): boolean {
    return this.videoEnabledValue;
  }

  get participants(): readonly LiveKitParticipantInfo[] {
    return this.participantsValue;
  }

  get driver(): LiveKitDriver | null {
    return this.resolvedDriver;
  }

  get isDestroyed(): boolean {
    return this.modeValue === 'destroyed';
  }

  on<K extends LiveRtcSessionEventName>(
    event: K,
    listener: LiveRtcSessionEventListener<K>,
  ): () => void {
    if (this.modeValue === 'destroyed') {
      return () => undefined;
    }
    let set = this.listeners.get(event);
    if (!set) {
      set = new Set();
      this.listeners.set(event, set);
    }
    const stored = listener as (payload: never) => void;
    set.add(stored);
    return () => this.off(event, listener);
  }

  off<K extends LiveRtcSessionEventName>(
    event: K,
    listener: LiveRtcSessionEventListener<K>,
  ): void {
    const set = this.listeners.get(event);
    if (!set) {
      return;
    }
    set.delete(listener as (payload: never) => void);
    if (set.size === 0) {
      this.listeners.delete(event);
    }
  }

  private emit<K extends LiveRtcSessionEventName>(
    event: K,
    payload: LiveRtcSessionEventMap[K],
  ): void {
    const set = this.listeners.get(event);
    if (!set) {
      return;
    }
    for (const listener of [...set]) {
      (listener as LiveRtcSessionEventListener<K>)(payload);
    }
  }

  getSnapshot(): RtcSessionSnapshot {
    return {
      mode: this.modeValue,
      roomName: this.roomNameValue,
      lastSwitchDurationMs: this.lastSwitchDurationMsValue,
      retainedSource: this.retainedSourceValue,
      audioEnabled: this.audioEnabledValue,
      videoEnabled: this.videoEnabledValue,
      participants: this.participantsValue,
    };
  }

  /**
   * Switch from the CDN stream to a LiveKit room. The CDN player is paused and
   * unloaded first (its `StreamSource` is retained for rollback). If connecting
   * or publishing local tracks fails or exceeds `timeoutMs` (default 1000ms),
   * CDN playback is restored automatically and a non-fatal error event is
   * dispatched before the returned promise rejects.
   */
  async switchToRtc(
    options: SwitchToRtcOptions,
  ): Promise<RtcSwitchResult> {
    this.assertNotDestroyed('switchToRtc');
    if (!options || typeof options !== 'object') {
      throw new RtcSwitchError(
        'switchToRtc() requires an options object',
        {
          code: 'RTC_INVALID_ARGUMENT',
          fatal: false,
          context: 'switchToRtc',
        },
      );
    }
    const wsUrl = options.wsUrl;
    const token = options.token;
    if (
      typeof wsUrl !== 'string' ||
      wsUrl.trim() === '' ||
      typeof token !== 'string' ||
      token.trim() === ''
    ) {
      throw new RtcSwitchError(
        'switchToRtc() requires a non-empty wsUrl and token',
        {
          code: 'RTC_INVALID_ARGUMENT',
          fatal: false,
          context: 'switchToRtc',
        },
      );
    }
    const timeoutMs = options.timeoutMs ?? this.defaultTimeoutMs;
    if (!Number.isFinite(timeoutMs) || timeoutMs < 0) {
      throw new RtcSwitchError(
        `timeoutMs must be a non-negative finite number, got ${String(timeoutMs)}`,
        {
          code: 'RTC_INVALID_ARGUMENT',
          fatal: false,
          context: 'switchToRtc',
        },
      );
    }
    if (this.modeValue === 'rtc') {
      return this.buildResult('to-rtc', this.lastSwitchDurationMsValue ?? 0);
    }
    if (this.modeValue !== 'cdn') {
      throw new RtcSwitchError(
        `Cannot switch to RTC from mode "${this.modeValue}"`,
        {
          code: 'RTC_INVALID_STATE',
          fatal: false,
          context: 'switchToRtc',
        },
      );
    }

    const enableAudio = options.enableAudio ?? true;
    const enableVideo = options.enableVideo ?? true;
    const roomName =
      typeof options.roomName === 'string' && options.roomName.length > 0
        ? options.roomName
        : null;
    const source = this.player.currentSource ?? this.retainedSourceValue;
    if (source) {
      this.retainedSourceValue = source;
    }

    const operation = ++this.operationToken;
    const startedAt = this.now();
    this.setMode('switching-to-rtc');

    let driver: LiveKitDriver | null = null;
    try {
      try {
        await this.pauseAndUnloadCdnPlayer();
      } catch (error) {
        throw new RtcSwitchError(
          `Failed to pause/unload CDN player: ${errorMessage(error)}`,
          {
            code: 'RTC_CDN_PAUSE_FAILED',
            fatal: false,
            cause: error,
            context: 'switchToRtc',
            roomName: roomName ?? undefined,
          },
        );
      }
      if (operation !== this.operationToken || this.modeIs('destroyed')) {
        throw new RtcSwitchError('RTC switch was cancelled', {
          code: 'RTC_OPERATION_FAILED',
          fatal: false,
          context: 'switchToRtc',
        });
      }

      driver = this.ensureDriver();
      const activeDriver = driver;
      const connectTask = async (): Promise<void> => {
        await Promise.resolve(activeDriver.connect(wsUrl, token));
        if (
          operation !== this.operationToken || this.modeIs('destroyed')
        ) {
          throw new RtcSwitchError('RTC switch was cancelled', {
            code: 'RTC_OPERATION_FAILED',
            fatal: false,
            context: 'switchToRtc',
          });
        }
        await Promise.resolve(activeDriver.setMicrophoneEnabled(enableAudio));
        await Promise.resolve(activeDriver.setCameraEnabled(enableVideo));
      };

      await this.runWithTimeout(
        connectTask,
        timeoutMs,
        () => {
          const error = new RtcSwitchError(
            `Timed out after ${timeoutMs}ms connecting to LiveKit${roomName ? ` room "${roomName}"` : ''}`,
            {
              code: 'RTC_CONNECT_TIMEOUT',
              fatal: false,
              context: 'switchToRtc',
              roomName: roomName ?? undefined,
              timeoutMs,
              elapsedMs: this.elapsedSince(startedAt),
            },
          );
          return error;
        },
        () => {
          void this.safeDisconnectDriver(activeDriver);
        },
      );

      if (operation !== this.operationToken || this.modeIs('destroyed')) {
        await this.safeDisconnectDriver(activeDriver);
        throw new RtcSwitchError('RTC switch was cancelled', {
          code: 'RTC_OPERATION_FAILED',
          fatal: false,
          context: 'switchToRtc',
        });
      }

      this.roomNameValue = roomName;
      this.audioEnabledValue = enableAudio;
      this.videoEnabledValue = enableVideo;
      this.lastSwitchDurationMsValue = this.elapsedSince(startedAt);
      this.setMode('rtc');
      this.syncParticipantsFromDriver(activeDriver);
      const result = this.buildResult(
        'to-rtc',
        this.lastSwitchDurationMsValue,
      );
      this.emit('switchcomplete', {
        direction: 'to-rtc',
        durationMs: this.lastSwitchDurationMsValue,
        roomName: this.roomNameValue,
      });
      return result;
    } catch (error) {
      this.operationToken += 1;
      if (driver) {
        await this.safeDisconnectDriver(driver);
      }
      const destroyed = this.modeIs('destroyed');
      const rollbackError = destroyed
        ? null
        : await this.restoreCdnPlayback();
      const elapsedMs = this.elapsedSince(startedAt);
      if (!destroyed) {
        this.roomNameValue = null;
        this.audioEnabledValue = false;
        this.videoEnabledValue = false;
        this.setParticipants([]);
        this.setMode('cdn');
      }
      const switchError = this.normalizeSwitchFailure(error, {
        roomName,
        timeoutMs,
        elapsedMs,
        rollbackError,
      });
      if (!destroyed) {
        this.emit('error', switchError);
      }
      throw switchError;
    }
  }

  /**
   * Leave the LiveKit room, stop all local media tracks and smoothly resume
   * the retained CDN `StreamSource`.
   */
  async switchToCdn(): Promise<RtcSwitchResult> {
    this.assertNotDestroyed('switchToCdn');
    if (this.modeValue === 'cdn') {
      return this.buildResult('to-cdn', 0);
    }
    if (this.modeValue !== 'rtc') {
      throw new RtcSwitchError(
        `Cannot switch to CDN from mode "${this.modeValue}"`,
        {
          code: 'RTC_INVALID_STATE',
          fatal: false,
          context: 'switchToCdn',
        },
      );
    }
    const source = this.retainedSourceValue ?? this.player.currentSource ?? null;
    if (!source) {
      throw new RtcSwitchError(
        'No retained CDN StreamSource is available for switchToCdn()',
        {
          code: 'RTC_NO_CDN_SOURCE',
          fatal: false,
          context: 'switchToCdn',
        },
      );
    }
    this.retainedSourceValue = source;
    const operation = ++this.operationToken;
    const startedAt = this.now();
    const previousRoomName = this.roomNameValue;
    this.setMode('switching-to-cdn');

    const driver = this.resolvedDriver;
    const cleanupError = await this.safeDisconnectDriver(driver);

    if (operation !== this.operationToken || this.modeIs('destroyed')) {
      throw new RtcSwitchError('RTC switch to CDN was cancelled', {
        code: 'RTC_OPERATION_FAILED',
        fatal: false,
        context: 'switchToCdn',
      });
    }

    this.roomNameValue = null;
    this.audioEnabledValue = false;
    this.videoEnabledValue = false;
    this.setParticipants([]);

    try {
      await Promise.resolve(this.player.load(source));
      await Promise.resolve(this.player.play());
    } catch (error) {
      const elapsedMs = this.elapsedSince(startedAt);
      this.setMode('cdn');
      const restoreError = new RtcSwitchError(
        `Failed to restore CDN playback: ${errorMessage(error)}`,
        {
          code: 'RTC_CDN_RESTORE_FAILED',
          fatal: true,
          cause: error,
          context: 'switchToCdn',
          elapsedMs,
        },
      );
      this.emit('error', restoreError);
      throw restoreError;
    }

    const durationMs = this.elapsedSince(startedAt);
    this.setMode('cdn');
    const result = this.buildResult('to-cdn', durationMs);
    this.emit('switchcomplete', {
      direction: 'to-cdn',
      durationMs,
      roomName: previousRoomName,
    });
    if (cleanupError !== null && cleanupError !== undefined) {
      this.emit(
        'error',
        new RtcSwitchError(
          `Failed to release LiveKit session cleanly: ${errorMessage(cleanupError)}`,
          {
            code: 'RTC_OPERATION_FAILED',
            fatal: false,
            cause: cleanupError,
            context: 'switchToCdn',
            elapsedMs: durationMs,
          },
        ),
      );
    }
    return result;
  }

  async setMicrophoneEnabled(enabled: boolean): Promise<void> {
    this.assertNotDestroyed('setMicrophoneEnabled');
    const driver = this.resolvedDriver;
    if (this.modeValue !== 'rtc' || !driver) {
      throw new RtcSwitchError(
        'Microphone can only be toggled while in RTC mode',
        {
          code: 'RTC_INVALID_STATE',
          fatal: false,
          context: 'setMicrophoneEnabled',
        },
      );
    }
    await Promise.resolve(driver.setMicrophoneEnabled(enabled));
    this.audioEnabledValue = enabled;
  }

  async setCameraEnabled(enabled: boolean): Promise<void> {
    this.assertNotDestroyed('setCameraEnabled');
    const driver = this.resolvedDriver;
    if (this.modeValue !== 'rtc' || !driver) {
      throw new RtcSwitchError(
        'Camera can only be toggled while in RTC mode',
        {
          code: 'RTC_INVALID_STATE',
          fatal: false,
          context: 'setCameraEnabled',
        },
      );
    }
    await Promise.resolve(driver.setCameraEnabled(enabled));
    this.videoEnabledValue = enabled;
  }

  destroy(): Promise<void> {
    if (this.modeValue === 'destroyed') {
      return Promise.resolve();
    }
    this.operationToken += 1;
    const driver = this.resolvedDriver;
    this.unbindDriverEvents();
    this.setMode('destroyed');
    this.roomNameValue = null;
    this.audioEnabledValue = false;
    this.videoEnabledValue = false;
    this.participantsValue = [];
    const cleanup = this.safeDisconnectDriver(driver).then(() => undefined);
    this.emit('destroy', undefined);
    this.listeners.clear();
    this.driverUnsubscribers = [];
    return cleanup;
  }

  private assertNotDestroyed(action: string): void {
    if (this.modeValue === 'destroyed') {
      throw new RtcSwitchError(
        `Cannot call ${action}() on a destroyed RTC session controller`,
        {
          code: 'RTC_DESTROYED',
          fatal: true,
          context: action,
        },
      );
    }
  }

  private modeIs(mode: RtcSessionMode): boolean {
    return this.modeValue === mode;
  }

  private setMode(next: RtcSessionMode): void {
    if (next === this.modeValue) {
      return;
    }
    if (!canTransitionRtcSessionMode(this.modeValue, next)) {
      throw new RtcSwitchError(
        `Invalid RTC session transition: "${this.modeValue}" -> "${next}"`,
        {
          code: 'RTC_INVALID_STATE',
          fatal: false,
          context: 'stateMachine',
        },
      );
    }
    const previousMode = this.modeValue;
    this.modeValue = next;
    this.emit('statechange', { previousMode, mode: next });
  }

  private elapsedSince(startedAt: number): number {
    const now = this.now();
    if (!Number.isFinite(now) || !Number.isFinite(startedAt)) {
      return 0;
    }
    return Math.max(0, now - startedAt);
  }

  private async pauseAndUnloadCdnPlayer(): Promise<void> {
    const state = this.player.state;
    if (
      state === undefined ||
      state === 'playing' ||
      state === 'buffering'
    ) {
      await Promise.resolve(this.player.pause());
    }
    if (typeof this.player.unload === 'function') {
      await Promise.resolve(this.player.unload());
    }
  }

  private async restoreCdnPlayback(): Promise<unknown | null> {
    const source = this.retainedSourceValue;
    if (!source) {
      return null;
    }
    try {
      await Promise.resolve(this.player.load(source));
      await Promise.resolve(this.player.play());
      return null;
    } catch (error) {
      return error ?? new Error('CDN restore failed');
    }
  }

  private ensureDriver(): LiveKitDriver {
    if (this.resolvedDriver) {
      return this.resolvedDriver;
    }
    let created: LiveKitDriver;
    if (this.injectedDriver) {
      created = this.injectedDriver;
    } else if (this.driverFactory) {
      created = this.driverFactory();
    } else {
      created = createLiveKitDriver();
    }
    if (!isLiveKitDriver(created)) {
      throw new RtcSwitchError(
        'Configured LiveKit driver does not implement connect()/disconnect()',
        {
          code: 'RTC_DRIVER_NOT_CONFIGURED',
          fatal: true,
          context: 'ensureDriver',
        },
      );
    }
    this.resolvedDriver = created;
    this.bindDriverEvents(created);
    return created;
  }

  private bindDriverEvents(driver: LiveKitDriver): void {
    this.unbindDriverEvents();
    if (typeof driver.on !== 'function') {
      return;
    }
    const on = driver.on.bind(driver);
    const subscribe = <K extends LiveKitDriverEventName>(
      event: K,
      listener: LiveKitDriverEventListener<K>,
    ): void => {
      const unsubscribe = on(event, listener);
      if (typeof unsubscribe === 'function') {
        this.driverUnsubscribers.push(unsubscribe);
      }
    };
    const refresh = (): void => {
      this.syncParticipantsFromDriver(driver);
    };
    subscribe('participantschange', (payload) => {
      this.setParticipants(payload.participants);
    });
    subscribe('participantconnected', refresh);
    subscribe('participantdisconnected', refresh);
    subscribe('tracksubscribed', refresh);
    subscribe('trackunsubscribed', refresh);
    subscribe('activesspeakerschanged', refresh);
    subscribe('disconnected', refresh);
    subscribe('error', (error) => {
      if (this.modeValue === 'rtc') {
        this.emit('error', error);
      }
    });
  }

  private unbindDriverEvents(): void {
    for (const unsubscribe of this.driverUnsubscribers) {
      try {
        unsubscribe();
      } catch {
        // Ignore unsubscribe errors from third-party drivers.
      }
    }
    this.driverUnsubscribers = [];
  }

  private syncParticipantsFromDriver(driver: LiveKitDriver | null): void {
    if (!driver || typeof driver.getParticipants !== 'function') {
      return;
    }
    try {
      this.setParticipants(driver.getParticipants());
    } catch {
      // Participant sync must not break the media switch.
    }
  }

  private setParticipants(next: readonly LiveKitParticipantInfo[]): void {
    const normalized = [...next];
    if (areParticipantListsEqual(this.participantsValue, normalized)) {
      return;
    }
    this.participantsValue = normalized;
    this.emit('participantschange', { participants: normalized });
  }

  private async safeDisconnectDriver(
    driver: LiveKitDriver | null,
  ): Promise<unknown | null> {
    if (!driver) {
      return null;
    }
    const tasks: Array<Promise<unknown>> = [];
    let firstError: unknown = null;
    try {
      if (typeof driver.releaseLocalTracks === 'function') {
        tasks.push(Promise.resolve(driver.releaseLocalTracks()));
      }
    } catch (error) {
      firstError = firstError ?? error;
    }
    try {
      if (typeof driver.disconnect === 'function') {
        tasks.push(Promise.resolve(driver.disconnect()));
      }
    } catch (error) {
      firstError = firstError ?? error;
    }
    const results = await Promise.allSettled(tasks);
    for (const result of results) {
      if (result.status === 'rejected' && firstError === null) {
        firstError = result.reason;
      }
    }
    return firstError;
  }

  private runWithTimeout<T>(
    task: () => Promise<T>,
    timeoutMs: number,
    createTimeoutError: () => RtcSwitchError,
    onLateSuccess?: () => void,
  ): Promise<T> {
    return new Promise<T>((resolve, reject) => {
      let settled = false;
      let timedOut = false;
      const taskPromise = Promise.resolve().then(task);
      const timerHandle = this.scheduler.setTimeout(() => {
        if (settled) {
          return;
        }
        settled = true;
        timedOut = true;
        reject(createTimeoutError());
      }, timeoutMs);

      taskPromise.then(
        (value) => {
          if (timedOut) {
            onLateSuccess?.();
            return;
          }
          if (settled) {
            return;
          }
          settled = true;
          this.scheduler.clearTimeout(timerHandle);
          resolve(value);
        },
        (error) => {
          if (timedOut) {
            onLateSuccess?.();
            return;
          }
          if (settled) {
            return;
          }
          settled = true;
          this.scheduler.clearTimeout(timerHandle);
          reject(error);
        },
      );
    });
  }

  private normalizeSwitchFailure(
    error: unknown,
    context: {
      roomName: string | null;
      timeoutMs: number;
      elapsedMs: number;
      rollbackError: unknown | null;
    },
  ): RtcSwitchError {
    const rollbackFailed =
      context.rollbackError !== null && context.rollbackError !== undefined;
    let base: RtcSwitchError;
    if (isRtcSwitchError(error)) {
      base = new RtcSwitchError(error.message, {
        code: error.code,
        fatal: false,
        cause: error.cause ?? error,
        context: error.context ?? 'switchToRtc',
        roomName: error.roomName ?? context.roomName ?? undefined,
        timeoutMs: error.timeoutMs ?? context.timeoutMs,
        elapsedMs: context.elapsedMs,
        rollbackFailed,
      });
      if (error.code === 'RTC_CONNECT_TIMEOUT') {
        base = new RtcSwitchError(error.message, {
          code: 'RTC_CONNECT_TIMEOUT',
          fatal: false,
          cause: error,
          context: 'switchToRtc',
          roomName: error.roomName ?? context.roomName ?? undefined,
          timeoutMs: error.timeoutMs ?? context.timeoutMs,
          elapsedMs: context.elapsedMs,
          rollbackFailed,
        });
      }
    } else {
      base = new RtcSwitchError(
        `Failed to switch to LiveKit RTC: ${errorMessage(error)}`,
        {
          code: 'RTC_CONNECT_FAILED',
          fatal: false,
          cause: error,
          context: 'switchToRtc',
          roomName: context.roomName ?? undefined,
          timeoutMs: context.timeoutMs,
          elapsedMs: context.elapsedMs,
          rollbackFailed,
        },
      );
    }
    if (rollbackFailed) {
      const rollbackMessage = errorMessage(context.rollbackError);
      return new RtcSwitchError(
        `${base.message}; CDN rollback failed: ${rollbackMessage}`,
        {
          code: base.code,
          fatal: false,
          cause: base,
          context: base.context,
          roomName: base.roomName,
          timeoutMs: base.timeoutMs,
          elapsedMs: context.elapsedMs,
          rollbackFailed: true,
        },
      );
    }
    return base;
  }

  private buildResult(
    direction: 'to-rtc' | 'to-cdn',
    durationMs: number,
  ): RtcSwitchResult {
    return {
      mode: this.modeValue,
      roomName: this.roomNameValue,
      lastSwitchDurationMs: this.lastSwitchDurationMsValue,
      retainedSource: this.retainedSourceValue,
      audioEnabled: this.audioEnabledValue,
      videoEnabled: this.videoEnabledValue,
      participants: this.participantsValue,
      success: true,
      direction,
      durationMs,
    };
  }
}
