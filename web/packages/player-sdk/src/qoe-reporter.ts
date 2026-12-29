/**
 * Frontend QoE heartbeat reporter for REQ-4.1.
 *
 * - emits a heartbeat every 10 seconds;
 * - flushes immediately on player errors, buffering/stall events and CDN
 *   failover switches;
 * - integrates structurally with `UnifiedMediaPlayer` and
 *   `CdnFailoverController` without importing DOM or runtime frameworks;
 * - reporting failures are swallowed (reported through `onError`) and never
 *   throw or interrupt playback;
 * - `destroy()` clears the heartbeat timer, unsubscribes listeners and flushes
 *   the trailing batch.
 */

import type {
  PlayerEventName,
  PlayerEventListener,
  PlayerState,
} from './types.ts';
import type { TimerScheduler } from './ui-controller.ts';

export const QOE_REPORT_INTERVAL_MS = 10_000;
export const QOE_REPORT_ENDPOINT = '/qoe/v1/report';
export const QOE_DEFAULT_ERROR_CODE = 1;

export interface QoeEvent {
  sessionId: string;
  resourceId: string;
  userUid: string;
  cdnProvider: string;
  region: string;
  isp: string;
  playerKernel: string;
  codec: string;
  ttffMs: number;
  stallCount: number;
  stallDurationMs: number;
  errorCode: number;
  switchedCdn: boolean;
  timestampMs: number;
}

/** Wire representation matching api/qoe/v1/qoe.proto field names. */
export interface QoeWireEvent {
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

export interface QoeReportBatchRequest {
  events: QoeWireEvent[];
}

export type QoeTransport = (
  endpoint: string,
  payload: QoeReportBatchRequest,
) => Promise<void> | void;

export interface QoePlayerSourceLike {
  id?: string;
  drm?: { system?: string };
  qualities?: readonly { id: string; codec?: string }[];
}

/** Structural contract satisfied by `UnifiedMediaPlayer`. */
export interface QoeReporterPlayerLike {
  readonly state?: PlayerState | string;
  readonly currentSource?: QoePlayerSourceLike | null;
  on?<K extends PlayerEventName>(
    event: K,
    listener: PlayerEventListener<K>,
  ): () => void;
}

export interface QoeFailoverSwitchLike {
  provider: string;
  previousProvider?: string;
  reason?: string;
  timestampMs?: number;
  currentLine?: {
    provider?: string;
    codec?: string;
    url?: string;
  };
}

/** Structural contract satisfied by `CdnFailoverController`. */
export interface QoeReporterFailoverLike {
  readonly activeProvider?: string | null;
  readonly activeLine?: {
    provider?: string;
    codec?: string;
    url?: string;
  } | null;
  on?(
    event: 'switch',
    listener: (event: QoeFailoverSwitchLike) => void,
  ): () => void;
  on?(event: 'destroy', listener: (payload: undefined) => void): () => void;
}

export interface QoeReporterOptions {
  /** Report endpoint; defaults to `/qoe/v1/report`. */
  endpoint?: string;
  sessionId?: string;
  resourceId?: string;
  userUid?: string;
  cdnProvider?: string;
  region?: string;
  isp?: string;
  playerKernel?: string;
  codec?: string;
  intervalMs?: number;
  scheduler?: TimerScheduler;
  now?: () => number;
  /** Injectable batch transport; overrides `fetchImpl` / `fetch`. */
  transport?: QoeTransport;
  fetchImpl?: typeof globalThis.fetch;
  fetch?: typeof globalThis.fetch;
  player?: QoeReporterPlayerLike | null;
  failover?: QoeReporterFailoverLike | null;
  onError?: (error: unknown) => void;
}

const defaultTimerScheduler: TimerScheduler = {
  setTimeout(handler: () => void, delayMs: number): unknown {
    return globalThis.setTimeout(handler, delayMs);
  },
  clearTimeout(handle: unknown): void {
    globalThis.clearTimeout(
      handle as ReturnType<typeof globalThis.setTimeout>,
    );
  },
};

const NO_TIMER = Symbol('qoe-reporter-no-timer');

function nonEmptyString(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}

function generateSessionId(): string {
  const cryptoLike = (
    globalThis as unknown as {
      crypto?: { randomUUID?: () => string };
    }
  ).crypto;
  if (typeof cryptoLike?.randomUUID === 'function') {
    return `qoe_${cryptoLike.randomUUID()}`;
  }
  return `qoe_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 10)}`;
}

function codecFromSource(
  source: QoePlayerSourceLike | null | undefined,
): string {
  const first = source?.qualities?.[0];
  return typeof first?.codec === 'string' ? first.codec.trim() : '';
}

function nonNegativeInt(value: unknown): number {
  if (typeof value !== 'number' || !Number.isFinite(value) || value <= 0) {
    return 0;
  }
  return Math.round(value);
}

function positiveTimestamp(value: unknown): number {
  if (typeof value !== 'number' || !Number.isFinite(value) || value <= 0) {
    return Date.now();
  }
  return Math.round(value);
}

function toWireEvent(event: QoeEvent): QoeWireEvent {
  return {
    session_id: nonEmptyString(event.sessionId),
    resource_id: nonEmptyString(event.resourceId),
    user_uid: nonEmptyString(event.userUid),
    cdn_provider: nonEmptyString(event.cdnProvider),
    region: nonEmptyString(event.region),
    isp: nonEmptyString(event.isp),
    player_kernel: nonEmptyString(event.playerKernel),
    codec: nonEmptyString(event.codec),
    ttff_ms: nonNegativeInt(event.ttffMs),
    stall_count: nonNegativeInt(event.stallCount),
    stall_duration_ms: nonNegativeInt(event.stallDurationMs),
    error_code: nonNegativeInt(event.errorCode),
    switched_cdn: Boolean(event.switchedCdn),
    timestamp_ms: positiveTimestamp(event.timestampMs),
  };
}

function createFetchTransport(
  fetchImpl?: typeof globalThis.fetch,
): QoeTransport {
  return async (endpoint, payload) => {
    const impl =
      fetchImpl ??
      (
        globalThis as unknown as {
          fetch?: typeof globalThis.fetch;
        }
      ).fetch;
    if (typeof impl !== 'function') {
      return;
    }
    const response = await impl(endpoint, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
      keepalive: true,
    });
    if (response && typeof response.ok === 'boolean' && !response.ok) {
      throw new Error(
        `QoE report failed with HTTP ${String(response.status)}`,
      );
    }
  };
}

export class QoeReporter {
  readonly endpoint: string;
  readonly intervalMs: number;

  private readonly scheduler: TimerScheduler;
  private readonly now: () => number;
  private readonly transport: QoeTransport;
  private readonly player: QoeReporterPlayerLike | null;
  private readonly failover: QoeReporterFailoverLike | null;
  private readonly onError: ((error: unknown) => void) | null;

  private readonly sessionIdValue: string;
  private readonly userUidValue: string;
  private readonly regionValue: string;
  private readonly ispValue: string;
  private readonly playerKernelValue: string;
  private resourceIdValue: string;
  private cdnProviderValue: string;
  private codecValue: string;

  private destroyedValue: boolean = false;
  private metricsDirty: boolean = false;
  private pendingStallCount: number = 0;
  private pendingStallDurationMs: number = 0;
  private pendingErrorCode: number = 0;
  private pendingSwitchedCdn: boolean = false;
  private pendingTtffMs: number = 0;
  private pendingManual: QoeEvent[] = [];
  private stalling: boolean = false;
  private stallStartedAt: number = 0;
  private ttffRecorded: boolean = false;
  private loadStartedAt: number = 0;
  private heartbeatTimer: unknown = NO_TIMER;
  private sendChain: Promise<void> = Promise.resolve();
  private unsubscribers: Array<() => void> = [];

  constructor(options: QoeReporterOptions = {}) {
    const opts = options && typeof options === 'object' ? options : {};
    const endpoint = nonEmptyString(opts.endpoint);
    this.endpoint = endpoint !== '' ? endpoint : QOE_REPORT_ENDPOINT;
    const interval = opts.intervalMs ?? QOE_REPORT_INTERVAL_MS;
    this.intervalMs =
      typeof interval === 'number' && Number.isFinite(interval) && interval > 0
        ? interval
        : QOE_REPORT_INTERVAL_MS;
    this.scheduler = opts.scheduler ?? defaultTimerScheduler;
    this.now = opts.now ?? (() => Date.now());
    this.transport = this.resolveTransport(opts);
    this.player = opts.player ?? null;
    this.failover = opts.failover ?? null;
    this.onError = typeof opts.onError === 'function' ? opts.onError : null;

    const source = this.player?.currentSource ?? null;
    this.sessionIdValue =
      nonEmptyString(opts.sessionId) || generateSessionId();
    this.userUidValue = nonEmptyString(opts.userUid);
    this.resourceIdValue =
      nonEmptyString(opts.resourceId) || nonEmptyString(source?.id);
    this.cdnProviderValue =
      nonEmptyString(opts.cdnProvider) ||
      nonEmptyString(this.failover?.activeProvider);
    this.regionValue = nonEmptyString(opts.region);
    this.ispValue = nonEmptyString(opts.isp);
    this.playerKernelValue = nonEmptyString(opts.playerKernel);
    this.codecValue = nonEmptyString(opts.codec) || codecFromSource(source);
    this.loadStartedAt = this.now();

    this.bindPlayer();
    this.bindFailover();
    this.scheduleHeartbeat();
  }

  get isDestroyed(): boolean {
    return this.destroyedValue;
  }

  get currentSessionId(): string {
    return this.sessionIdValue;
  }

  get currentProvider(): string {
    return this.resolveProvider();
  }

  /**
   * Record a manual event. Events are batched and sent on `flush()`,
   * `reportNow()` or the next heartbeat / destroy.
   */
  recordEvent(partial: Partial<QoeEvent> = {}): void {
    if (this.destroyedValue) {
      return;
    }
    const base = this.buildEvent();
    const merged: QoeEvent = { ...base, ...partial };
    if (
      typeof merged.timestampMs !== 'number' ||
      !Number.isFinite(merged.timestampMs) ||
      merged.timestampMs <= 0
    ) {
      merged.timestampMs = this.now();
    }
    this.pendingManual.push(merged);
  }

  /** Flush pending manual events / metrics, or send a heartbeat when idle. */
  flush(): Promise<void> {
    if (this.destroyedValue) {
      return this.sendChain;
    }
    return this.enqueueFlush(true);
  }

  /** Alias for immediate report / heartbeat flush. */
  reportNow(): Promise<void> {
    return this.flush();
  }

  /** Alias for heartbeat flush. */
  reportHeartbeat(): Promise<void> {
    return this.flush();
  }

  notifyError(errorCode: number = QOE_DEFAULT_ERROR_CODE): void {
    if (this.destroyedValue) {
      return;
    }
    this.pendingErrorCode = nonNegativeInt(errorCode) || QOE_DEFAULT_ERROR_CODE;
    this.metricsDirty = true;
    void this.enqueueFlush(false);
  }

  notifyStall(durationMs: number = 0): void {
    if (this.destroyedValue) {
      return;
    }
    this.pendingStallCount += 1;
    this.pendingStallDurationMs += nonNegativeInt(durationMs);
    this.metricsDirty = true;
    void this.enqueueFlush(false);
  }

  notifyCdnSwitch(provider: string): void {
    if (this.destroyedValue) {
      return;
    }
    const normalized = nonEmptyString(provider);
    if (normalized !== '') {
      this.cdnProviderValue = normalized;
    }
    this.pendingSwitchedCdn = true;
    this.metricsDirty = true;
    void this.enqueueFlush(false);
  }

  /**
   * Stop the heartbeat timer, unsubscribe player/failover listeners and flush
   * the trailing batch. Never rejects even when reporting fails.
   */
  destroy(): Promise<void> {
    if (this.destroyedValue) {
      return this.sendChain;
    }
    this.destroyedValue = true;
    this.clearHeartbeat();
    const unsubscribers = this.unsubscribers;
    this.unsubscribers = [];
    for (const unsubscribe of unsubscribers) {
      try {
        unsubscribe();
      } catch {
        // Unsubscribe errors must never block reporter teardown.
      }
    }
    if (this.stalling) {
      this.stalling = false;
      this.pendingStallDurationMs += Math.max(
        0,
        Math.round(this.now() - this.stallStartedAt),
      );
      this.metricsDirty = true;
    }
    this.enqueueFlush(true);
    return this.sendChain;
  }

  private resolveTransport(opts: QoeReporterOptions): QoeTransport {
    if (typeof opts.transport === 'function') {
      return opts.transport;
    }
    const fetchImpl =
      typeof opts.fetchImpl === 'function'
        ? opts.fetchImpl
        : typeof opts.fetch === 'function'
          ? opts.fetch
          : undefined;
    return createFetchTransport(fetchImpl);
  }

  private bindPlayer(): void {
    const player = this.player;
    if (!player || typeof player.on !== 'function') {
      return;
    }
    const subscribe = <K extends PlayerEventName>(
      event: K,
      listener: PlayerEventListener<K>,
    ): void => {
      try {
        const unsubscribe = player.on?.(event, listener);
        if (typeof unsubscribe === 'function') {
          this.unsubscribers.push(unsubscribe);
        }
      } catch {
        // Player subscription failures must never interrupt playback.
      }
    };

    subscribe('loaded', () => {
      if (this.destroyedValue) {
        return;
      }
      this.loadStartedAt = this.now();
      this.ttffRecorded = false;
      this.captureSourceMetadata();
    });
    subscribe('timeupdate', (payload) => {
      if (this.destroyedValue || this.ttffRecorded) {
        return;
      }
      if (typeof payload.currentTime === 'number' && payload.currentTime > 0) {
        this.pendingTtffMs = Math.max(
          0,
          Math.round(this.now() - this.loadStartedAt),
        );
        this.ttffRecorded = true;
        this.metricsDirty = true;
      }
    });
    subscribe('buffering', (payload) => {
      if (this.destroyedValue) {
        return;
      }
      if (payload.buffering) {
        if (this.stalling) {
          return;
        }
        this.stalling = true;
        this.stallStartedAt = this.now();
        this.pendingStallCount += 1;
        this.metricsDirty = true;
        void this.enqueueFlush(false);
        return;
      }
      if (this.stalling) {
        this.stalling = false;
        this.pendingStallDurationMs += Math.max(
          0,
          Math.round(this.now() - this.stallStartedAt),
        );
        this.metricsDirty = true;
      }
    });
    subscribe('error', () => {
      if (this.destroyedValue) {
        return;
      }
      this.pendingErrorCode = QOE_DEFAULT_ERROR_CODE;
      this.metricsDirty = true;
      void this.enqueueFlush(false);
    });
    subscribe('destroy', () => {
      if (!this.destroyedValue) {
        void this.enqueueFlush(true);
      }
    });
  }

  private bindFailover(): void {
    const failover = this.failover;
    if (!failover || typeof failover.on !== 'function') {
      return;
    }
    try {
      const unsubscribe = failover.on?.('switch', (event) => {
        if (this.destroyedValue) {
          return;
        }
        const provider = nonEmptyString(event.provider);
        if (provider !== '') {
          this.cdnProviderValue = provider;
        }
        const codec = nonEmptyString(event.currentLine?.codec);
        if (codec !== '') {
          this.codecValue = codec;
        }
        this.pendingSwitchedCdn = true;
        this.metricsDirty = true;
        void this.enqueueFlush(false);
      });
      if (typeof unsubscribe === 'function') {
        this.unsubscribers.push(unsubscribe);
      }
    } catch {
      // Failover subscription failures must never interrupt playback.
    }
  }

  private captureSourceMetadata(): void {
    const source = this.player?.currentSource;
    if (!source) {
      return;
    }
    if (this.resourceIdValue === '') {
      this.resourceIdValue = nonEmptyString(source.id);
    }
    if (this.codecValue === '') {
      this.codecValue = codecFromSource(source);
    }
  }

  private resolveProvider(): string {
    return (
      this.cdnProviderValue || nonEmptyString(this.failover?.activeProvider)
    );
  }

  private buildEvent(): QoeEvent {
    const source = this.player?.currentSource ?? null;
    return {
      sessionId: this.sessionIdValue,
      resourceId:
        this.resourceIdValue || nonEmptyString(source?.id),
      userUid: this.userUidValue,
      cdnProvider: this.resolveProvider(),
      region: this.regionValue,
      isp: this.ispValue,
      playerKernel: this.playerKernelValue,
      codec: this.codecValue || codecFromSource(source),
      ttffMs: this.pendingTtffMs,
      stallCount: this.pendingStallCount,
      stallDurationMs: this.pendingStallDurationMs,
      errorCode: this.pendingErrorCode,
      switchedCdn: this.pendingSwitchedCdn,
      timestampMs: this.now(),
    };
  }

  private resetMetrics(): void {
    this.metricsDirty = false;
    this.pendingStallCount = 0;
    this.pendingStallDurationMs = 0;
    this.pendingErrorCode = 0;
    this.pendingSwitchedCdn = false;
    this.pendingTtffMs = 0;
  }

  private enqueueFlush(forceHeartbeat: boolean): Promise<void> {
    const events: QoeEvent[] = [];
    if (this.pendingManual.length > 0) {
      events.push(...this.pendingManual);
      this.pendingManual = [];
    }
    if (this.metricsDirty) {
      events.push(this.buildEvent());
      this.resetMetrics();
    } else if (forceHeartbeat && events.length === 0) {
      events.push(this.buildEvent());
    }
    if (events.length === 0) {
      return this.sendChain;
    }
    const payload: QoeReportBatchRequest = {
      events: events.map(toWireEvent),
    };
    const next = this.sendChain.then(() => this.deliver(payload));
    this.sendChain = next.catch(() => undefined);
    return this.sendChain;
  }

  private async deliver(payload: QoeReportBatchRequest): Promise<void> {
    try {
      await this.transport(this.endpoint, payload);
    } catch (error) {
      const handler = this.onError;
      if (handler) {
        try {
          handler(error);
        } catch {
          // Error callbacks must never break playback or reporting.
        }
      }
    }
  }

  private scheduleHeartbeat(): void {
    if (this.destroyedValue) {
      return;
    }
    this.heartbeatTimer = this.scheduler.setTimeout(() => {
      this.heartbeatTimer = NO_TIMER;
      if (this.destroyedValue) {
        return;
      }
      void this.enqueueFlush(true);
      this.scheduleHeartbeat();
    }, this.intervalMs);
  }

  private clearHeartbeat(): void {
    if (this.heartbeatTimer !== NO_TIMER) {
      this.scheduler.clearTimeout(this.heartbeatTimer);
      this.heartbeatTimer = NO_TIMER;
    }
  }
}

/** Structural contract satisfied by browser `HTMLVideoElement` and Node test doubles. */
export interface PlaybackQoeVideoLike {
  readonly paused: boolean;
  readonly seeking: boolean;
  readonly error?: { readonly code?: number } | null;
  addEventListener(type: string, listener: () => void): void;
  removeEventListener(type: string, listener: () => void): void;
}

/**
 * Unified interval-based playback QoE observer (REQ-12.3 single source of truth).
 *
 * Emits 10-second incremental `interval` samples via `onInterval` and a final
 * summary event via `finish`, accurately excluding startup buffering, user
 * pauses, and seek transitions from stall duration accounting.
 */
export function observePlayback(
  video: PlaybackQoeVideoLike,
  resource: string,
  provider: string,
  finish: (event: QoeWireEvent) => void,
  now: () => number = () =>
    typeof performance !== 'undefined' && typeof performance.now === 'function'
      ? performance.now()
      : Date.now(),
  onInterval?: (event: QoeWireEvent) => void,
): () => void {
  const session = generateSessionId();
  let sequence = 0;
  let running = false;
  let cursor = now();
  let played = 0;
  let stalled = 0;
  let intervalCount = 0;
  let sentFirst = false;
  let timer: ReturnType<typeof globalThis.setInterval> | undefined;

  let start: number | null = null;
  let first: number | null = null;
  let waiting: number | null = null;
  let stalls = 0;
  let duration = 0;
  let done = false;
  let seeking = false;

  const advance = (): void => {
    const t = now();
    const delta = Math.max(0, t - cursor);
    cursor = t;
    if (!running || delta > 60_000) return;
    if (waiting !== null) stalled += delta;
    else played += delta;
  };

  const flush = (): void => {
    if (!onInterval) return;
    advance();
    const error = video.error?.code ?? 0;
    if (!played && !stalled && !error && (first === null || sentFirst)) return;
    onInterval({
      kind: 'interval',
      event_id: `${session}-${++sequence}`,
      session_id: session,
      resource_id: resource,
      cdn_provider: provider,
      region: '',
      isp: '',
      user_uid: '',
      player_kernel: '',
      codec: '',
      switched_cdn: false,
      ttff_ms:
        !sentFirst && first !== null && start !== null
          ? Math.round(first - start)
          : 0,
      play_ms: Math.round(played),
      stall_duration_ms: Math.round(stalled),
      stall_count: intervalCount,
      timestamp_ms: Date.now(),
      error_code: error,
    });
    sentFirst ||= first !== null;
    played = 0;
    stalled = 0;
    intervalCount = 0;
  };

  const play = (): void => {
    start ??= now();
  };
  const closeWait = (): void => {
    if (waiting === null) return;
    duration += now() - waiting;
    waiting = null;
  };
  const playing = (): void => {
    advance();
    running = true;
    if (onInterval && !timer && !done) {
      timer = globalThis.setInterval(flush, QOE_REPORT_INTERVAL_MS);
    }
    play();
    first ??= now();
    closeWait();
    seeking = false;
  };
  const wait = (): void => {
    if (first === null || waiting !== null || video.paused || video.seeking || seeking) {
      return;
    }
    advance();
    intervalCount += 1;
    waiting = now();
    stalls += 1;
  };
  const pause = (): void => {
    advance();
    running = false;
    closeWait();
  };
  const seek = (): void => {
    pause();
    seeking = true;
  };
  const end = (): void => {
    if (done) return;
    done = true;
    if (timer !== undefined) {
      globalThis.clearInterval(timer);
      timer = undefined;
    }
    flush();
    closeWait();
    const error = video.error?.code ?? 0;
    if (first === null && !error) return;
    finish({
      session_id: session,
      resource_id: resource,
      cdn_provider: provider,
      user_uid: '',
      region: '',
      isp: '',
      player_kernel: '',
      codec: '',
      ttff_ms: first === null || start === null ? 0 : Math.round(first - start),
      stall_count: stalls,
      stall_duration_ms: Math.round(duration),
      error_code: error,
      switched_cdn: false,
      timestamp_ms: Date.now(),
    });
  };

  const handlers: Record<string, () => void> = {
    play,
    playing,
    waiting: wait,
    pause,
    seeking: seek,
    ended: end,
    error: end,
  };
  for (const [name, fn] of Object.entries(handlers)) {
    video.addEventListener(name, fn);
  }
  return () => {
    for (const [name, fn] of Object.entries(handlers)) {
      video.removeEventListener(name, fn);
    }
    end();
  };
}
