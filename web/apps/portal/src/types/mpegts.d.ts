declare module 'mpegts.js' {
  export interface MpegtsMediaDataSource {
    type: string;
    isLive?: boolean;
    cors?: boolean;
    withCredentials?: boolean;
    hasAudio?: boolean;
    hasVideo?: boolean;
    duration?: number;
    filesize?: number;
    url?: string;
  }

  export interface MpegtsConfig {
    enableWorker?: boolean;
    enableStuckMonitor?: boolean;
    enableStashBuffer?: boolean;
    stashInitialSize?: number;
    isLive?: boolean;
    liveBufferLatencyChasing?: boolean;
    liveBufferLatencyMaxLatency?: number;
    liveBufferLatencyMinRemain?: number;
    lazyLoad?: boolean;
    lazyLoadMaxDuration?: number;
    seekType?: string;
    autoCleanupSourceBuffer?: boolean;
    autoCleanupMaxBackwardDuration?: number;
    autoCleanupMinBackwardDuration?: number;
  }

  export interface MpegtsPlayer {
    destroy(): void;
    on(event: string, listener: (...args: unknown[]) => void): void;
    off(event: string, listener: (...args: unknown[]) => void): void;
    attachMediaElement(mediaElement: HTMLMediaElement): void;
    detachMediaElement(): void;
    load(): void;
    unload(): void;
    play(): Promise<void> | void;
    pause(): void;
    readonly type: string;
    readonly duration: number;
    currentTime: number;
    volume: number;
    muted: boolean;
  }

  export interface MpegtsEvents {
    readonly ERROR: string;
    readonly LOADING_COMPLETE: string;
    readonly RECOVERED_EARLY_EOF: string;
    readonly MEDIA_INFO: string;
    readonly STATISTICS_INFO: string;
  }

  export interface MpegtsErrorTypes {
    readonly NETWORK_ERROR: string;
    readonly MEDIA_ERROR: string;
    readonly OTHER_ERROR: string;
  }

  export interface MpegtsErrorDetails {
    readonly NETWORK_EXCEPTION: string;
    readonly NETWORK_STATUS_CODE_INVALID: string;
    readonly NETWORK_TIMEOUT: string;
    readonly NETWORK_UNRECOVERABLE_EARLY_EOF: string;
    readonly MEDIA_MSE_ERROR: string;
    readonly MEDIA_FORMAT_ERROR: string;
    readonly MEDIA_FORMAT_UNSUPPORTED: string;
    readonly MEDIA_CODEC_UNSUPPORTED: string;
  }

  export interface MpegtsLib {
    createPlayer(
      mediaDataSource: MpegtsMediaDataSource,
      config?: MpegtsConfig,
    ): MpegtsPlayer;
    isSupported(): boolean;
    readonly Events: MpegtsEvents;
    readonly ErrorTypes: MpegtsErrorTypes;
    readonly ErrorDetails: MpegtsErrorDetails;
  }

  const mpegts: MpegtsLib;
  export default mpegts;
}
