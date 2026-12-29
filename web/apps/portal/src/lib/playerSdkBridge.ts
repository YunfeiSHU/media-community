/**
 * Portal bridge to `@media/player-sdk` playback matrix and CDN failover
 * controller (REQ-12.3 single source of truth).
 */

import {
  CdnFailoverController,
  type CdnFailoverPlayerLike,
  type CdnSwitchEvent,
  type SignedStreamLine as SdkSignedStreamLine,
} from '../../../../packages/player-sdk/src/cdn-failover.ts';
import {
  detectBrowserPlatform,
  selectPlayerKernel,
} from '../../../../packages/player-sdk/src/matrix.ts';
import type {
  BrowserPlatform,
  KernelSelection,
  StreamFormat,
  StreamMode,
  StreamSource,
} from '../../../../packages/player-sdk/src/types.ts';
import type { SignedStreamLine } from './types.ts';

export interface PortalKernelRoute {
  platform: BrowserPlatform;
  selection: KernelSelection | null;
}

/**
 * Resolves the recommended playback kernel (`shaka`, `mpegts`, `hls`,
 * `native-hls`) via `@media/player-sdk`'s platform/format matrix.
 */
export function resolvePortalPlayerKernel(
  mode: StreamMode,
  availableFormats: readonly StreamFormat[],
  userAgent?: string,
  maxTouchPoints?: number,
): PortalKernelRoute {
  const ua =
    userAgent ??
    (typeof navigator !== 'undefined' ? navigator.userAgent : '');
  const touch =
    maxTouchPoints ??
    (typeof navigator !== 'undefined' ? navigator.maxTouchPoints ?? 0 : 0);
  const platform = detectBrowserPlatform(ua, touch);
  try {
    return {
      platform,
      selection: selectPlayerKernel(platform, mode, availableFormats),
    };
  } catch {
    return { platform, selection: null };
  }
}

export interface PortalCdnFailoverBridgeOptions {
  lines: readonly SignedStreamLine[];
  mode: StreamMode;
  format: StreamFormat;
  onSelectLine: (line: SignedStreamLine, reason: string) => void | Promise<void>;
  onAllFailed?: (message: string) => void;
  onRefreshLines?: () => Promise<readonly SignedStreamLine[]>;
}

/**
 * Instantiates `@media/player-sdk`'s `CdnFailoverController` around a
 * lightweight Portal callback driver so CDN line switching, HTTP 403/5xx
 * failover, and silent 120s URL renewal all run through the shared SDK state
 * machine.
 */
export function createPortalCdnFailoverBridge(
  options: PortalCdnFailoverBridgeOptions,
): CdnFailoverController | null {
  if (!Array.isArray(options.lines) || options.lines.length === 0) {
    return null;
  }
  const sdkLines: SdkSignedStreamLine[] = options.lines.map((line) => ({
    provider: line.provider,
    priority: line.priority,
    url: line.url,
    expiresAtUnix: line.expiresAtUnix,
    codec: line.codec,
  }));
  const playerDriver: CdnFailoverPlayerLike = {
    async load(source: StreamSource): Promise<void> {
      const matched =
        options.lines.find((line) => line.url === source.url) ?? options.lines[0];
      if (matched) {
        await options.onSelectLine(matched, 'load');
      }
    },
    play(): void {
      // Handled by the mounted media engine.
    },
  };
  const controller = new CdnFailoverController({
    player: playerDriver,
    lines: sdkLines,
    source: { mode: options.mode, format: options.format },
    autoPlay: false,
    onRefreshLines: options.onRefreshLines
      ? async () => {
          const fresh = await options.onRefreshLines!();
          return fresh.map((line) => ({
            provider: line.provider,
            priority: line.priority,
            url: line.url,
            expiresAtUnix: line.expiresAtUnix,
            codec: line.codec,
          }));
        }
      : undefined,
  });
  controller.on('switch', (evt: CdnSwitchEvent) => {
    const matched = options.lines.find(
      (line) => line.provider === evt.provider && line.url === evt.url,
    );
    if (matched) {
      void options.onSelectLine(matched, evt.reason);
    }
  });
  controller.on('error', (err) => {
    if (err.fatal) {
      options.onAllFailed?.(err.message);
    }
  });
  return controller;
}
