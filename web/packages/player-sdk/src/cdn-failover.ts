/**
 * Multi-CDN automatic failover and silent URL renewal for REQ-3.3.
 *
 * The controller coordinates `UnifiedMediaPlayer` and `PlayerUIController`:
 * - first-frame timeout (> 4000ms), two consecutive segment failures, or HTTP
 *   403/5xx responses switch to the next backup CDN line automatically;
 * - when the active line has <= 120s left before `expiresAtUnix`, it silently
 *   invokes `onRefreshLines` and atomically replaces the line list without
 *   interrupting playback (when the active provider is still present);
 * - exhausted lines raise a fatal `CdnFailoverError` and emit an `error` event.
 *
 * The module is DOM-free and uses an injectable timer scheduler so it can be
 * unit-tested deterministically in Node.
 */

import type {
  PlayerEventName,
  PlayerEventListener,
  PlayerState,
  StreamSource,
} from './types.ts';
import type { PlayerUIController, TimerScheduler } from './ui-controller.ts';

export const DEFAULT_FIRST_FRAME_TIMEOUT_MS = 4000;
export const DEFAULT_CONSECUTIVE_FAILURE_THRESHOLD = 2;
export const DEFAULT_REFRESH_LEAD_TIME_SECONDS = 120;
export const CDN_REFRESH_RETRY_DELAY_MS = 30000;

export const CDN_FAILOVER_ERROR_CODES = [
  'CDN_INVALID_ARGUMENT',
  'CDN_INVALID_LINE',
  'CDN_INVALID_STATE',
  'CDN_NO_LINES',
  'CDN_ALL_LINES_FAILED',
  'CDN_REFRESH_FAILED',
  'CDN_DESTROYED',
] as const;

export type CdnFailoverErrorCode = (typeof CDN_FAILOVER_ERROR_CODES)[number];

export interface CdnFailoverErrorOptions {
  code: CdnFailoverErrorCode;
  fatal?: boolean;
  cause?: unknown;
  context?: string;
  attemptedProviders?: readonly string[];
}

export class CdnFailoverError extends Error {
  readonly code: CdnFailoverErrorCode;
  readonly fatal: boolean;
  readonly context?: string;
  readonly attemptedProviders: readonly string[];

  constructor(message: string, options: CdnFailoverErrorOptions) {
    super(
      message,
      options.cause !== undefined ? { cause: options.cause } : undefined,
    );
    this.name = 'CdnFailoverError';
    this.code = options.code;
    this.fatal = options.fatal ?? true;
    this.context = options.context;
    this.attemptedProviders = options.attemptedProviders
      ? [...options.attemptedProviders]
      : [];
  }
}

export function isCdnFailoverError(value: unknown): value is CdnFailoverError {
  return value instanceof CdnFailoverError;
}

/** Signed CDN line returned by gslb-cdn (`gslb.v1.SignedStreamLine`). */
export interface SignedStreamLine {
  provider: string;
  priority?: number;
  url: string;
  expiresAtUnix: number;
  codec?: string;
}

export type CdnStreamSourceTemplate = Omit<
  Partial<StreamSource>,
  'url' | 'backupUrls'
>;

export const CDN_FAILOVER_REASONS = [
  'first-frame-timeout',
  'segment-failure',
  'http-403',
  'http-5xx',
  'load-failure',
  'refresh',
  'manual',
] as const;

export type CdnFailoverReason = (typeof CDN_FAILOVER_REASONS)[number];

export interface CdnSwitchEvent {
  reason: CdnFailoverReason;
  previousProvider: string;
  provider: string;
  previousUrl: string;
  url: string;
  previousLine: SignedStreamLine;
  currentLine: SignedStreamLine;
  lineIndex: number;
  attempt: number;
  timestampMs: number;
}

export interface CdnRefreshEvent {
  activeLine: SignedStreamLine;
  lines: readonly SignedStreamLine[];
}

export interface CdnFailoverEventMap {
  switch: CdnSwitchEvent;
  refresh: CdnRefreshEvent;
  error: CdnFailoverError;
  destroy: undefined;
}

export type CdnFailoverEventName = keyof CdnFailoverEventMap;
export type CdnFailoverEventListener<K extends CdnFailoverEventName> = (
  payload: CdnFailoverEventMap[K],
) => void;

/**
 * Structural contract satisfied by `UnifiedMediaPlayer` (and lightweight test
 * doubles). `ui` defaults to `player.ui` when omitted.
 */
export interface CdnFailoverPlayerLike {
  readonly state?: PlayerState | string;
  readonly ui?: PlayerUIController | null;
  readonly currentSource?: StreamSource | null;
  load(source: StreamSource): Promise<void> | void;
  play(): Promise<void> | void;
  on?<K extends PlayerEventName>(
    event: K,
    listener: PlayerEventListener<K>,
  ): () => void;
}

export interface CdnFailoverControllerOptions {
  player: CdnFailoverPlayerLike;
  lines: readonly SignedStreamLine[];
  /** Source template (mode/format/DRM/qualities); url/backupUrls are managed here. */
  source?: CdnStreamSourceTemplate;
  /** UI controller for `setRouteLoading`; defaults to `player.ui`. */
  ui?: PlayerUIController | null;
  scheduler?: TimerScheduler;
  now?: () => number;
  firstFrameTimeoutMs?: number;
  failureThreshold?: number;
  refreshLeadTimeSeconds?: number;
  autoPlay?: boolean;
  onRefreshLines?: () =>
    | Promise<readonly SignedStreamLine[]>
    | readonly SignedStreamLine[];
  onSwitch?: (event: CdnSwitchEvent) => void;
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

const NO_TIMER = Symbol('cdn-failover-no-timer');

function errorMessage(error: unknown): string {
  if (error instanceof Error && error.message.length > 0) {
    return error.message;
  }
  if (typeof error === 'string' && error.length > 0) {
    return error;
  }
  return 'Unknown CDN failover error';
}

function cloneLine(line: SignedStreamLine): SignedStreamLine {
  return { ...line };
}

function validateLines(
  rawLines: readonly SignedStreamLine[],
): SignedStreamLine[] {
  if (!Array.isArray(rawLines)) {
    throw new CdnFailoverError('CDN lines must be an array', {
      code: 'CDN_INVALID_LINE',
      fatal: false,
      context: 'validateLines',
    });
  }
  const lines: SignedStreamLine[] = [];
  for (let index = 0; index < rawLines.length; index += 1) {
    const raw = rawLines[index];
    if (!raw || typeof raw !== 'object') {
      throw new CdnFailoverError(`CDN line[${index}] must be an object`, {
        code: 'CDN_INVALID_LINE',
        fatal: false,
        context: 'validateLines',
      });
    }
    const provider =
      typeof raw.provider === 'string' ? raw.provider.trim() : '';
    const url = typeof raw.url === 'string' ? raw.url.trim() : '';
    if (provider === '' || url === '') {
      throw new CdnFailoverError(
        `CDN line[${index}] requires non-empty provider and url`,
        {
          code: 'CDN_INVALID_LINE',
          fatal: false,
          context: 'validateLines',
        },
      );
    }
    if (!Number.isFinite(raw.expiresAtUnix) || raw.expiresAtUnix <= 0) {
      throw new CdnFailoverError(
        `CDN line[${index}] requires a positive expiresAtUnix`,
        {
          code: 'CDN_INVALID_LINE',
          fatal: false,
          context: 'validateLines',
        },
      );
    }
    const line: SignedStreamLine = {
      provider,
      url,
      expiresAtUnix: raw.expiresAtUnix,
    };
    if (
      typeof raw.priority === 'number' &&
      Number.isFinite(raw.priority)
    ) {
      line.priority = raw.priority;
    }
    if (typeof raw.codec === 'string' && raw.codec.length > 0) {
      line.codec = raw.codec;
    }
    lines.push(line);
  }
  return lines;
}

function extractHttpStatus(error: unknown): number | null {
  const messagePattern = /(?:status|http)[^0-9]{0,12}(403|5\d{2})/i;
  const visited = new Set<unknown>();
  let current: unknown = error;
  let depth = 0;
  while (
    current !== null &&
    typeof current === 'object' &&
    depth < 6 &&
    !visited.has(current)
  ) {
    visited.add(current);
    const record = current as Record<string, unknown>;
    for (const key of ['status', 'statusCode', 'httpStatus']) {
      const value = record[key];
      if (typeof value === 'number' && Number.isFinite(value)) {
        return value;
      }
    }
    const response = record['response'];
    if (response && typeof response === 'object') {
      const responseRecord = response as Record<string, unknown>;
      for (const key of ['status', 'statusCode']) {
        const value = responseRecord[key];
        if (typeof value === 'number' && Number.isFinite(value)) {
          return value;
        }
      }
    }
    const message = record['message'];
    if (typeof message === 'string') {
      const match = messagePattern.exec(message);
      if (match?.[1]) {
        return Number(match[1]);
      }
    }
    current = record['cause'];
    depth += 1;
  }
  if (typeof error === 'string') {
    const match = messagePattern.exec(error);
    if (match?.[1]) {
      return Number(match[1]);
    }
  }
  return null;
}

export class CdnFailoverController {
  readonly player: CdnFailoverPlayerLike;

  private lineList: SignedStreamLine[] = [];
  private activeIndexValue: number = -1;
  private startedValue: boolean = false;
  private destroyedValue: boolean = false;
  private awaitingFirstFrame: boolean = false;
  private firstFramePending: boolean = false;
  private firstFrameSeen: boolean = false;
  private firstFrameToken: number = 0;
  private consecutiveFailuresValue: number = 0;
  private loadingInFlight: boolean = false;
  private exhaustedError: CdnFailoverError | null = null;
  private lastErrorValue: CdnFailoverError | null = null;
  private refreshInFlight: Promise<void> | null = null;
  private firstFrameTimer: unknown = NO_TIMER;
  private refreshTimer: unknown = NO_TIMER;

  private readonly ui: PlayerUIController | null;
  private readonly scheduler: TimerScheduler;
  private readonly now: () => number;
  private readonly firstFrameTimeoutMs: number;
  private readonly failureThreshold: number;
  private readonly refreshLeadTimeSeconds: number;
  private readonly autoPlay: boolean;
  private readonly sourceTemplate: CdnStreamSourceTemplate;
  private readonly onRefreshLines:
    | (() =>
        | Promise<readonly SignedStreamLine[]>
        | readonly SignedStreamLine[])
    | undefined;
  private readonly onSwitch: ((event: CdnSwitchEvent) => void) | undefined;

  private playerUnsubscribers: Array<() => void> = [];
  private readonly listeners = new Map<
    CdnFailoverEventName,
    Set<(payload: never) => void>
  >();

  constructor(options: CdnFailoverControllerOptions) {
    if (!options || typeof options !== 'object') {
      throw new CdnFailoverError(
        'CdnFailoverController requires an options object',
        {
          code: 'CDN_INVALID_ARGUMENT',
          fatal: true,
          context: 'CdnFailoverController',
        },
      );
    }
    if (
      !options.player ||
      typeof options.player.load !== 'function' ||
      typeof options.player.play !== 'function'
    ) {
      throw new CdnFailoverError(
        'CdnFailoverController requires a player with load() and play()',
        {
          code: 'CDN_INVALID_ARGUMENT',
          fatal: true,
          context: 'CdnFailoverController',
        },
      );
    }
    const firstFrameTimeoutMs =
      options.firstFrameTimeoutMs ?? DEFAULT_FIRST_FRAME_TIMEOUT_MS;
    if (!Number.isFinite(firstFrameTimeoutMs) || firstFrameTimeoutMs < 0) {
      throw new CdnFailoverError(
        `firstFrameTimeoutMs must be a non-negative finite number, got ${String(firstFrameTimeoutMs)}`,
        {
          code: 'CDN_INVALID_ARGUMENT',
          fatal: true,
          context: 'CdnFailoverController',
        },
      );
    }
    const failureThreshold =
      options.failureThreshold ?? DEFAULT_CONSECUTIVE_FAILURE_THRESHOLD;
    if (!Number.isInteger(failureThreshold) || failureThreshold < 1) {
      throw new CdnFailoverError(
        `failureThreshold must be a positive integer, got ${String(failureThreshold)}`,
        {
          code: 'CDN_INVALID_ARGUMENT',
          fatal: true,
          context: 'CdnFailoverController',
        },
      );
    }
    const refreshLeadTimeSeconds =
      options.refreshLeadTimeSeconds ??
      DEFAULT_REFRESH_LEAD_TIME_SECONDS;
    if (
      !Number.isFinite(refreshLeadTimeSeconds) ||
      refreshLeadTimeSeconds < 0
    ) {
      throw new CdnFailoverError(
        `refreshLeadTimeSeconds must be a non-negative finite number, got ${String(refreshLeadTimeSeconds)}`,
        {
          code: 'CDN_INVALID_ARGUMENT',
          fatal: true,
          context: 'CdnFailoverController',
        },
      );
    }

    this.player = options.player;
    this.lineList = validateLines(options.lines);
    this.ui =
      options.ui !== undefined ? options.ui : (options.player.ui ?? null);
    this.scheduler = options.scheduler ?? defaultTimerScheduler;
    this.now = options.now ?? (() => Date.now());
    this.firstFrameTimeoutMs = firstFrameTimeoutMs;
    this.failureThreshold = failureThreshold;
    this.refreshLeadTimeSeconds = refreshLeadTimeSeconds;
    this.autoPlay = options.autoPlay ?? true;
    this.sourceTemplate = options.source ?? {};
    this.onRefreshLines = options.onRefreshLines;
    this.onSwitch = options.onSwitch;
    this.bindPlayerEvents();
  }

  get lines(): readonly SignedStreamLine[] {
    return this.lineList;
  }

  get activeIndex(): number {
    return this.activeIndexValue;
  }

  get activeLine(): SignedStreamLine | null {
    return this.currentLine();
  }

  get activeProvider(): string | null {
    return this.currentLine()?.provider ?? null;
  }

  get lastError(): CdnFailoverError | null {
    return this.lastErrorValue;
  }

  get consecutiveFailures(): number {
    return this.consecutiveFailuresValue;
  }

  get isDestroyed(): boolean {
    return this.destroyedValue;
  }

  get isStarted(): boolean {
    return this.startedValue;
  }

  on<K extends CdnFailoverEventName>(
    event: K,
    listener: CdnFailoverEventListener<K>,
  ): () => void {
    if (this.destroyedValue) {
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

  off<K extends CdnFailoverEventName>(
    event: K,
    listener: CdnFailoverEventListener<K>,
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

  private emit<K extends CdnFailoverEventName>(
    event: K,
    payload: CdnFailoverEventMap[K],
  ): void {
    const set = this.listeners.get(event);
    if (set) {
      for (const listener of [...set]) {
        (listener as CdnFailoverEventListener<K>)(payload);
      }
    }
    if (event === 'switch' && this.onSwitch) {
      this.onSwitch(payload as CdnFailoverEventMap['switch']);
    }
  }

  /**
   * Activate the primary line, falling back through backups if initial loads
   * fail. Rejects with CDN_NO_LINES or CDN_ALL_LINES_FAILED on exhaustion.
   */
  async start(): Promise<void> {
    this.assertNotDestroyed('start');
    if (this.lineList.length === 0) {
      const error = new CdnFailoverError(
        'No CDN lines available for failover',
        {
          code: 'CDN_NO_LINES',
          fatal: true,
          context: 'start',
        },
      );
      this.recordError(error);
      throw error;
    }
    this.startedValue = true;
    this.exhaustedError = null;
    this.lastErrorValue = null;
    this.activeIndexValue = -1;
    this.clearTimers();
    this.firstFrameToken += 1;

    const attempted: string[] = [];
    let lastError: unknown = null;
    for (let index = 0; index < this.lineList.length; index += 1) {
      const line = this.lineList[index];
      if (!line) {
        continue;
      }
      attempted.push(line.provider);
      const previousLine = index > 0 ? (this.lineList[index - 1] ?? null) : null;
      try {
        await this.activateLine(index, previousLine, 'load-failure');
        return;
      } catch (error) {
        lastError = error;
        if (this.destroyedValue) {
          throw new CdnFailoverError(
            'CDN failover controller was destroyed during start()',
            {
              code: 'CDN_DESTROYED',
              fatal: true,
              cause: error,
              context: 'start',
            },
          );
        }
      }
    }
    throw this.exhaustLines(attempted, lastError);
  }

  /** Report one failed segment fetch; the second consecutive failure switches. */
  async reportSegmentFailure(): Promise<void> {
    this.assertNotDestroyed('reportSegmentFailure');
    this.assertStarted('reportSegmentFailure');
    if (this.exhaustedError) {
      throw this.exhaustedError;
    }
    this.consecutiveFailuresValue += 1;
    if (this.consecutiveFailuresValue < this.failureThreshold) {
      return;
    }
    await this.failover('segment-failure');
  }

  /** Reset the consecutive segment failure counter after a good segment. */
  reportSegmentSuccess(): void {
    if (this.destroyedValue) {
      return;
    }
    this.consecutiveFailuresValue = 0;
  }

  /**
   * Report an HTTP status code from a manifest/segment response. 403 and 5xx
   * immediately switch to the next backup line.
   */
  async reportHttpStatus(status: number): Promise<void> {
    this.assertNotDestroyed('reportHttpStatus');
    this.assertStarted('reportHttpStatus');
    if (!Number.isFinite(status)) {
      return;
    }
    const code = Math.trunc(status);
    if (code === 403) {
      await this.failover('http-403');
      return;
    }
    if (code >= 500 && code <= 599) {
      await this.failover('http-5xx');
    }
  }

  /**
   * Manually switch to the next backup CDN line (e.g. operator debug action).
   */
  async switchToNextLine(reason: CdnFailoverReason = 'manual'): Promise<void> {
    this.assertNotDestroyed('switchToNextLine');
    this.assertStarted('switchToNextLine');
    await this.failover(reason);
  }

  /**
   * Silently renew signed lines via `onRefreshLines` and update the list.
   * When the active provider remains present, playback is not interrupted.
   */
  async refreshLines(): Promise<void> {
    this.assertNotDestroyed('refreshLines');
    this.assertStarted('refreshLines');
    if (!this.onRefreshLines) {
      return;
    }
    if (this.refreshInFlight) {
      return this.refreshInFlight;
    }
    const task = this.performRefresh().finally(() => {
      if (this.refreshInFlight === task) {
        this.refreshInFlight = null;
      }
    });
    this.refreshInFlight = task;
    return task;
  }

  destroy(): void {
    if (this.destroyedValue) {
      return;
    }
    this.destroyedValue = true;
    this.firstFrameToken += 1;
    this.clearTimers();
    this.firstFramePending = false;
    this.awaitingFirstFrame = false;
    for (const unsubscribe of this.playerUnsubscribers) {
      try {
        unsubscribe();
      } catch {
        // Player unsubscribe errors must not block controller teardown.
      }
    }
    this.playerUnsubscribers = [];
    this.setRouteLoading(false);
    this.emit('destroy', undefined);
    this.listeners.clear();
  }

  private bindPlayerEvents(): void {
    if (typeof this.player.on !== 'function') {
      return;
    }
    const subscribe = <K extends PlayerEventName>(
      event: K,
      listener: PlayerEventListener<K>,
    ): void => {
      if (typeof this.player.on !== 'function') {
        return;
      }
      const unsubscribe = this.player.on(event, listener);
      if (typeof unsubscribe === 'function') {
        this.playerUnsubscribers.push(unsubscribe);
      }
    };
    subscribe('timeupdate', (payload) => {
      if (
        typeof payload.currentTime === 'number' &&
        payload.currentTime > 0
      ) {
        this.markFirstFrame();
      }
    });
    subscribe('error', (error) => {
      this.handlePlayerError(error);
    });
  }

  private handlePlayerError(error: unknown): void {
    if (this.destroyedValue || this.loadingInFlight) {
      return;
    }
    const status = extractHttpStatus(error);
    if (status !== null) {
      void this.reportHttpStatus(status).catch(() => undefined);
      return;
    }
    void this.reportSegmentFailure().catch(() => undefined);
  }

  private markFirstFrame(): void {
    if (this.destroyedValue || !this.startedValue) {
      return;
    }
    this.firstFrameSeen = true;
    this.firstFramePending = false;
    this.awaitingFirstFrame = false;
    this.consecutiveFailuresValue = 0;
    this.firstFrameToken += 1;
    this.clearFirstFrameTimer();
  }

  private async activateLine(
    index: number,
    previousLine: SignedStreamLine | null,
    reason: CdnFailoverReason,
  ): Promise<void> {
    const line = this.lineList[index];
    if (!line) {
      throw new CdnFailoverError(`CDN line[${index}] does not exist`, {
        code: 'CDN_INVALID_LINE',
        fatal: false,
        context: 'activateLine',
      });
    }
    this.clearFirstFrameTimer();
    this.clearRefreshTimer();
    this.firstFrameSeen = false;
    this.firstFramePending = false;
    this.awaitingFirstFrame = true;
    this.setRouteLoading(true);
    this.loadingInFlight = true;
    try {
      await this.loadSourceForLine(index, line);
    } finally {
      this.loadingInFlight = false;
      this.setRouteLoading(false);
    }
    if (this.destroyedValue) {
      return;
    }
    this.activeIndexValue = index;
    this.startedValue = true;
    this.exhaustedError = null;
    this.consecutiveFailuresValue = 0;
    if (!this.firstFrameSeen) {
      this.startFirstFrameTimer();
    } else {
      this.awaitingFirstFrame = false;
    }
    this.scheduleRefreshTimer();
    if (previousLine) {
      this.emit('switch', {
        reason,
        previousProvider: previousLine.provider,
        provider: line.provider,
        previousUrl: previousLine.url,
        url: line.url,
        previousLine: cloneLine(previousLine),
        currentLine: cloneLine(line),
        lineIndex: index,
        attempt: index + 1,
        timestampMs: this.now(),
      });
    }
  }

  private async loadSourceForLine(
    index: number,
    line: SignedStreamLine,
  ): Promise<void> {
    const source = this.buildSource(index, line);
    await Promise.resolve(this.player.load(source));
    if (this.destroyedValue) {
      return;
    }
    if (this.autoPlay) {
      await Promise.resolve(this.player.play());
    }
  }

  private buildSource(index: number, line: SignedStreamLine): StreamSource {
    const backupUrls: string[] = [];
    for (let i = index + 1; i < this.lineList.length; i += 1) {
      const candidate = this.lineList[i];
      if (
        candidate &&
        candidate.url !== line.url &&
        !backupUrls.includes(candidate.url)
      ) {
        backupUrls.push(candidate.url);
      }
    }
    const template = this.sourceTemplate;
    const mode = template.mode ?? 'live';
    const format = template.format ?? 'hls';
    return {
      ...template,
      mode,
      format,
      url: line.url,
      backupUrls,
    };
  }

  private startFirstFrameTimer(): void {
    this.clearFirstFrameTimer();
    this.firstFramePending = true;
    this.awaitingFirstFrame = true;
    const token = ++this.firstFrameToken;
    const startedAt = this.now();
    const schedule = (delayMs: number): void => {
      this.firstFrameTimer = this.scheduler.setTimeout(() => {
        this.firstFrameTimer = NO_TIMER;
        if (
          this.destroyedValue ||
          token !== this.firstFrameToken ||
          !this.firstFramePending
        ) {
          return;
        }
        const elapsed = this.now() - startedAt;
        // Strict "> 4000ms" timeout semantics.
        if (!(elapsed > this.firstFrameTimeoutMs)) {
          const remaining = this.firstFrameTimeoutMs - elapsed;
          schedule(Math.max(1, remaining + 1));
          return;
        }
        this.firstFramePending = false;
        this.awaitingFirstFrame = false;
        this.firstFrameToken += 1;
        void this.failover('first-frame-timeout').catch(() => undefined);
      }, delayMs);
    };
    schedule(this.firstFrameTimeoutMs);
  }

  private async failover(reason: CdnFailoverReason): Promise<void> {
    if (this.destroyedValue) {
      throw new CdnFailoverError(
        'Cannot fail over on a destroyed CDN failover controller',
        {
          code: 'CDN_DESTROYED',
          fatal: true,
          context: 'failover',
        },
      );
    }
    if (this.exhaustedError) {
      throw this.exhaustedError;
    }
    const current = this.currentLine();
    if (!current) {
      const error = new CdnFailoverError(
        'No active CDN line is available to fail over from',
        {
          code: 'CDN_INVALID_STATE',
          fatal: false,
          context: 'failover',
        },
      );
      this.recordError(error);
      throw error;
    }

    this.clearFirstFrameTimer();
    this.clearRefreshTimer();
    this.firstFramePending = false;
    this.awaitingFirstFrame = false;
    this.consecutiveFailuresValue = 0;

    const attempted: string[] = [current.provider];
    let lastError: unknown = null;
    for (
      let index = this.activeIndexValue + 1;
      index < this.lineList.length;
      index += 1
    ) {
      const candidate = this.lineList[index];
      if (!candidate) {
        continue;
      }
      attempted.push(candidate.provider);
      try {
        await this.activateLine(index, current, reason);
        return;
      } catch (error) {
        lastError = error;
        if (this.destroyedValue) {
          throw new CdnFailoverError(
            'CDN failover controller was destroyed during failover',
            {
              code: 'CDN_DESTROYED',
              fatal: true,
              cause: error,
              context: 'failover',
            },
          );
        }
      }
    }
    throw this.exhaustLines(attempted, lastError);
  }

  private exhaustLines(
    attempted: readonly string[],
    cause: unknown,
  ): CdnFailoverError {
    this.clearTimers();
    this.firstFramePending = false;
    this.awaitingFirstFrame = false;
    this.setRouteLoading(false);
    const error = new CdnFailoverError(
      `All CDN lines exhausted (${attempted.length > 0 ? attempted.join(', ') : 'none'})`,
      {
        code: 'CDN_ALL_LINES_FAILED',
        fatal: true,
        cause,
        context: 'failover',
        attemptedProviders: attempted,
      },
    );
    this.exhaustedError = error;
    this.recordError(error);
    return error;
  }

  private async performRefresh(): Promise<void> {
    const callback = this.onRefreshLines;
    if (!callback) {
      return;
    }
    let refreshedRaw: readonly SignedStreamLine[];
    try {
      refreshedRaw = await Promise.resolve(callback());
    } catch (error) {
      const wrapped = new CdnFailoverError(
        `CDN line refresh failed: ${errorMessage(error)}`,
        {
          code: 'CDN_REFRESH_FAILED',
          fatal: false,
          cause: error,
          context: 'refreshLines',
        },
      );
      this.recordError(wrapped);
      if (!this.destroyedValue && this.startedValue) {
        this.scheduleRefreshRetry();
      }
      throw wrapped;
    }
    if (this.destroyedValue) {
      return;
    }

    let nextLines: SignedStreamLine[];
    try {
      nextLines = validateLines(refreshedRaw);
      if (nextLines.length === 0) {
        throw new CdnFailoverError(
          'Refreshed CDN line list must not be empty',
          {
            code: 'CDN_REFRESH_FAILED',
            fatal: false,
            context: 'refreshLines',
          },
        );
      }
    } catch (error) {
      const wrapped =
        error instanceof CdnFailoverError
          ? error
          : new CdnFailoverError('Invalid refreshed CDN lines', {
              code: 'CDN_REFRESH_FAILED',
              fatal: false,
              cause: error,
              context: 'refreshLines',
            });
      this.recordError(wrapped);
      if (!this.destroyedValue && this.startedValue) {
        this.scheduleRefreshRetry();
      }
      throw wrapped;
    }

    const previousLine = this.currentLine();
    const activeProvider = previousLine?.provider ?? null;
    this.lineList = nextLines;
    let nextIndex = 0;
    if (activeProvider !== null) {
      const found = nextLines.findIndex(
        (line) => line.provider === activeProvider,
      );
      if (found >= 0) {
        nextIndex = found;
      }
    }
    const nextActive = nextLines[nextIndex];
    if (!nextActive) {
      const wrapped = new CdnFailoverError(
        'Refreshed CDN line list has no usable active line',
        {
          code: 'CDN_REFRESH_FAILED',
          fatal: false,
          context: 'refreshLines',
        },
      );
      this.recordError(wrapped);
      throw wrapped;
    }

    if (
      activeProvider !== null &&
      nextActive.provider === activeProvider
    ) {
      // Same provider: update URL/expiry in place without interrupting playback.
      this.activeIndexValue = nextIndex;
      this.scheduleRefreshTimer();
      this.emitRefresh(nextActive);
      return;
    }

    try {
      await this.activateLine(nextIndex, previousLine, 'refresh');
      this.emitRefresh(this.currentLine() ?? nextActive);
    } catch (error) {
      const wrapped = new CdnFailoverError(
        `Failed to activate refreshed CDN line: ${errorMessage(error)}`,
        {
          code: 'CDN_REFRESH_FAILED',
          fatal: false,
          cause: error,
          context: 'refreshLines',
        },
      );
      this.recordError(wrapped);
      if (!this.destroyedValue && this.startedValue) {
        this.scheduleRefreshRetry();
      }
      throw wrapped;
    }
  }

  private emitRefresh(activeLine: SignedStreamLine): void {
    this.emit('refresh', {
      activeLine: cloneLine(activeLine),
      lines: this.lineList.map(cloneLine),
    });
  }

  private scheduleRefreshTimer(): void {
    this.clearRefreshTimer();
    if (
      this.destroyedValue ||
      !this.startedValue ||
      !this.onRefreshLines
    ) {
      return;
    }
    const line = this.currentLine();
    if (!line) {
      return;
    }
    const refreshAtMs =
      line.expiresAtUnix * 1000 - this.refreshLeadTimeSeconds * 1000;
    const delay = Math.max(0, refreshAtMs - this.now());
    this.refreshTimer = this.scheduler.setTimeout(() => {
      this.refreshTimer = NO_TIMER;
      void this.refreshLines().catch(() => undefined);
    }, delay);
  }

  private scheduleRefreshRetry(): void {
    this.clearRefreshTimer();
    if (
      this.destroyedValue ||
      !this.startedValue ||
      !this.onRefreshLines
    ) {
      return;
    }
    this.refreshTimer = this.scheduler.setTimeout(() => {
      this.refreshTimer = NO_TIMER;
      void this.refreshLines().catch(() => undefined);
    }, CDN_REFRESH_RETRY_DELAY_MS);
  }

  private clearFirstFrameTimer(): void {
    if (this.firstFrameTimer !== NO_TIMER) {
      this.scheduler.clearTimeout(this.firstFrameTimer);
      this.firstFrameTimer = NO_TIMER;
    }
  }

  private clearRefreshTimer(): void {
    if (this.refreshTimer !== NO_TIMER) {
      this.scheduler.clearTimeout(this.refreshTimer);
      this.refreshTimer = NO_TIMER;
    }
  }

  private clearTimers(): void {
    this.clearFirstFrameTimer();
    this.clearRefreshTimer();
  }

  private setRouteLoading(loading: boolean): void {
    const ui = this.ui;
    if (!ui || typeof ui.setRouteLoading !== 'function') {
      return;
    }
    try {
      ui.setRouteLoading(loading);
    } catch {
      // UI loading failures must never block CDN failover.
    }
  }

  private currentLine(): SignedStreamLine | null {
    if (
      this.activeIndexValue < 0 ||
      this.activeIndexValue >= this.lineList.length
    ) {
      return null;
    }
    return this.lineList[this.activeIndexValue] ?? null;
  }

  private recordError(error: CdnFailoverError): void {
    this.lastErrorValue = error;
    this.emit('error', error);
  }

  private assertNotDestroyed(action: string): void {
    if (this.destroyedValue) {
      throw new CdnFailoverError(
        `Cannot call ${action}() on a destroyed CDN failover controller`,
        {
          code: 'CDN_DESTROYED',
          fatal: true,
          context: action,
        },
      );
    }
  }

  private assertStarted(action: string): void {
    if (!this.startedValue) {
      throw new CdnFailoverError(
        `Cannot call ${action}() before start()`,
        {
          code: 'CDN_INVALID_STATE',
          fatal: false,
          context: action,
        },
      );
    }
  }
}
