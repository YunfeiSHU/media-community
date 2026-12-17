/**
 * Core types and constants for the unified Web player SDK.
 * This module intentionally contains no DOM or third-party library imports so
 * it can be used from Node-based unit tests and browser bundles alike.
 */

export const PLAYER_STATES = [
  'idle',
  'loading',
  'playing',
  'paused',
  'buffering',
  'switching',
  'error',
  'destroyed',
] as const;

export type PlayerState = (typeof PLAYER_STATES)[number];

/**
 * Allowed transitions for the player state machine.
 * `load()` is allowed from every non-destroyed state, and `retry()` recovers
 * from `error` by transitioning back through `loading`.
 */
export const PLAYER_STATE_TRANSITIONS: Readonly<
  Record<PlayerState, readonly PlayerState[]>
> = {
  idle: ['loading', 'destroyed'],
  loading: ['paused', 'playing', 'buffering', 'error', 'destroyed'],
  playing: ['paused', 'buffering', 'switching', 'loading', 'error', 'destroyed'],
  paused: ['playing', 'buffering', 'switching', 'loading', 'error', 'destroyed'],
  buffering: ['playing', 'paused', 'switching', 'loading', 'error', 'destroyed'],
  switching: ['playing', 'paused', 'buffering', 'loading', 'error', 'destroyed'],
  error: ['loading', 'destroyed'],
  destroyed: [],
};

export function canTransition(from: PlayerState, to: PlayerState): boolean {
  if (from === to) {
    return true;
  }
  return PLAYER_STATE_TRANSITIONS[from].includes(to);
}

export const STREAM_MODES = ['vod', 'live'] as const;
export type StreamMode = (typeof STREAM_MODES)[number];

export const STREAM_FORMATS = ['dash', 'flv', 'hls'] as const;
export type StreamFormat = (typeof STREAM_FORMATS)[number];

export const PLAYER_KERNELS = ['shaka', 'mpegts', 'hls', 'native-hls'] as const;
export type PlayerKernel = (typeof PLAYER_KERNELS)[number];

export const DRM_SYSTEMS = ['widevine', 'fairplay', 'none'] as const;
export type DrmSystem = (typeof DRM_SYSTEMS)[number];

export const BROWSER_PLATFORMS = [
  'pc-chromium',
  'pc-firefox',
  'safari-macos',
  'safari-ios',
  'android-webview',
] as const;
export type BrowserPlatform = (typeof BROWSER_PLATFORMS)[number];

/**
 * Player stacking order aligned with docs/07-ui-design-spec.md section 3.
 * z-10 video -> z-20 watermark -> z-30 danmaku -> z-40 PK/gift effects
 * -> z-50 controls -> z-60 popovers/menus.
 */
export const Z_INDEX = {
  VIDEO: 10,
  WATERMARK: 20,
  DANMAKU: 30,
  EFFECTS: 40,
  CONTROLS: 50,
  POPOVER: 60,
} as const;

export type ZIndexLayer = keyof typeof Z_INDEX;

export const Z_INDEX_LAYERS = [
  { key: 'VIDEO', zIndex: Z_INDEX.VIDEO, cssClass: 'z-10', name: 'video' },
  { key: 'WATERMARK', zIndex: Z_INDEX.WATERMARK, cssClass: 'z-20', name: 'watermark' },
  { key: 'DANMAKU', zIndex: Z_INDEX.DANMAKU, cssClass: 'z-30', name: 'danmaku' },
  { key: 'EFFECTS', zIndex: Z_INDEX.EFFECTS, cssClass: 'z-40', name: 'effects' },
  { key: 'CONTROLS', zIndex: Z_INDEX.CONTROLS, cssClass: 'z-50', name: 'controls' },
  { key: 'POPOVER', zIndex: Z_INDEX.POPOVER, cssClass: 'z-60', name: 'popover' },
] as const;

export interface StreamQuality {
  /** Stable identifier used by `switchQuality`. */
  id: string;
  /** Human readable label, e.g. "1080P". */
  label: string;
  /** Optional quality-specific manifest/stream URL (used by FLV/native HLS). */
  url?: string;
  width?: number;
  height?: number;
  bitrate?: number;
  codec?: string;
}

export interface DrmConfig {
  system?: DrmSystem;
  /** License server endpoint returned by the BFF; never hard-coded in the SDK. */
  licenseServerUrl?: string;
  /** FairPlay server certificate endpoint. */
  serverCertificateUrl?: string;
  /** Short-lived one-time PlayToken or extra request headers. */
  headers?: Readonly<Record<string, string>>;
  playToken?: string;
}

export interface StreamSource {
  id?: string;
  /** Primary manifest / stream URL. Signed, short-lived, provided by BFF/GSLB. */
  url: string;
  mode: StreamMode;
  format: StreamFormat;
  /** Formats offered by the backend; defaults to `[format]`. */
  availableFormats?: readonly StreamFormat[];
  /** Optional per-format URLs when the backend provides both DASH and HLS. */
  formatUrls?: Partial<Record<StreamFormat, string>>;
  /** Backup CDN URLs tried by `retry()` on failure. */
  backupUrls?: readonly string[];
  qualities?: readonly StreamQuality[];
  defaultQualityId?: string;
  drm?: DrmConfig;
  title?: string;
  headers?: Readonly<Record<string, string>>;
  metadata?: Readonly<Record<string, unknown>>;
}

export interface KernelSelection {
  kernel: PlayerKernel;
  format: StreamFormat;
  drmSystem: DrmSystem;
}

export type PlayerErrorCode =
  | 'INVALID_SOURCE'
  | 'NOT_LOADED'
  | 'UNSUPPORTED_FORMAT'
  | 'ADAPTER_NOT_CONFIGURED'
  | 'LOAD_FAILED'
  | 'PLAY_FAILED'
  | 'PAUSE_FAILED'
  | 'MEDIA_ERROR'
  | 'QUALITY_NOT_FOUND'
  | 'QUALITY_SWITCH_FAILED'
  | 'INVALID_STATE'
  | 'DESTROYED';

export interface PlayerSDKErrorOptions {
  code: PlayerErrorCode;
  fatal?: boolean;
  cause?: unknown;
  context?: string;
}

export class PlayerSDKError extends Error {
  readonly code: PlayerErrorCode;
  readonly fatal: boolean;
  readonly context?: string;

  constructor(message: string, options: PlayerSDKErrorOptions) {
    super(message, options.cause !== undefined ? { cause: options.cause } : undefined);
    this.name = 'PlayerSDKError';
    this.code = options.code;
    this.fatal = options.fatal ?? true;
    this.context = options.context;
  }
}

export function isPlayerSDKError(value: unknown): value is PlayerSDKError {
  return value instanceof PlayerSDKError;
}

export interface StateChangeEvent {
  previousState: PlayerState;
  state: PlayerState;
}

export interface LoadedEvent {
  source: StreamSource;
  route: KernelSelection;
  url: string;
}

export interface BufferingEvent {
  buffering: boolean;
  currentTime: number;
}

export interface TimeUpdateEvent {
  currentTime: number;
  duration: number;
}

export interface QualityChangeEvent {
  qualityId: string;
  previousQualityId: string | null;
  quality: StreamQuality;
}

export interface PlayerEventMap {
  statechange: StateChangeEvent;
  loaded: LoadedEvent;
  play: { state: PlayerState };
  pause: { state: PlayerState };
  ended: { state: PlayerState };
  buffering: BufferingEvent;
  timeupdate: TimeUpdateEvent;
  qualitychange: QualityChangeEvent;
  error: PlayerSDKError;
  destroy: undefined;
}

export type PlayerEventName = keyof PlayerEventMap;
export type PlayerEventListener<K extends PlayerEventName> = (
  payload: PlayerEventMap[K],
) => void;
