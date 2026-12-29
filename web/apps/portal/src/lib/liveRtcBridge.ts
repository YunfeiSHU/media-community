/**
 * Live room CDN <-> LiveKit RTC smooth switching bridge & PK / stream-route
 * helpers built directly on `@media/player-sdk`'s `LiveRtcSessionController`.
 *
 * Keeps DOM-free state-machine orchestration testable under `node --test`
 * while guaranteeing:
 * - CDN playback is muted & detached before RTC starts (zero cross-link echo);
 * - LiveKit connect timeout defaults to `< 1000ms` (`DEFAULT_RTC_SWITCH_TIMEOUT_MS`);
 * - Connect failure / timeout automatically rolls back to CDN playback without
 *   leaving the stage black-screened or deadlocked.
 */

import {
  DEFAULT_RTC_SWITCH_TIMEOUT_MS,
  LiveRtcSessionController,
  type LiveKitDriver,
  type RtcCdnPlayerLike,
  type RtcSessionMode,
  type RtcSwitchError,
} from '../../../../packages/player-sdk/src/rtc-switcher.ts';
import type { LiveRoomSession, PkSession } from './types.ts';
import type { PkSystemEvent, StreamRouteChangedEvent } from './centrifugoClient.ts';
import { mapPkSessionStatus } from './adapters.ts';

export interface LivePkOverlayView {
  homeName: string;
  awayName: string;
  homeScore: number;
  awayScore: number;
  countdownSeconds: number;
}

export interface LiveRtcBridgeOptions {
  cdnAdapter: RtcCdnPlayerLike;
  rtcDriver: LiveKitDriver;
  timeoutMs?: number;
  onModeChange?: (mode: RtcSessionMode) => void;
  onRollback?: (error: RtcSwitchError) => void;
}

export interface SwitchToLinkMicInput {
  wsUrl: string;
  token: string;
  roomName: string;
  withCamera?: boolean;
}

export interface LiveRtcBridge {
  readonly mode: RtcSessionMode;
  readonly controller: LiveRtcSessionController;
  switchToLinkMic(input: SwitchToLinkMicInput): Promise<void>;
  switchBackToCdn(): Promise<void>;
  destroy(): Promise<void>;
}

/**
 * Wraps `@media/player-sdk`'s `LiveRtcSessionController` for in-room link-mic
 * switching with guaranteed `< 1000ms` switch timeout and CDN auto-rollback.
 */
export function createLiveRoomRtcBridge(options: LiveRtcBridgeOptions): LiveRtcBridge {
  const controller = new LiveRtcSessionController({
    cdnPlayer: options.cdnAdapter,
    driver: options.rtcDriver,
    defaultTimeoutMs: options.timeoutMs ?? DEFAULT_RTC_SWITCH_TIMEOUT_MS,
  });

  if (options.onModeChange) {
    controller.on('statechange', ({ mode }) => {
      options.onModeChange?.(mode);
    });
  }
  if (options.onRollback) {
    controller.on('error', (error) => {
      if (
        error.code === 'RTC_CONNECT_FAILED' ||
        error.code === 'RTC_CONNECT_TIMEOUT' ||
        error.code === 'RTC_CDN_PAUSE_FAILED'
      ) {
        options.onRollback?.(error);
      }
    });
  }

  return {
    get mode(): RtcSessionMode {
      return controller.mode;
    },
    controller,
    async switchToLinkMic(input: SwitchToLinkMicInput): Promise<void> {
      await controller.switchToRtc({
        wsUrl: input.wsUrl,
        token: input.token,
        roomName: input.roomName,
        enableAudio: true,
        enableVideo: input.withCamera === true,
        timeoutMs: options.timeoutMs ?? DEFAULT_RTC_SWITCH_TIMEOUT_MS,
      });
    },
    async switchBackToCdn(): Promise<void> {
      if (controller.mode === 'rtc') {
        await controller.switchToCdn();
      }
    },
    async destroy(): Promise<void> {
      await controller.destroy();
    },
  };
}

/** Converts a backend `PkSession` to `PlayerStage`'s `PkOverlayData` view model. */
export function toLivePkOverlay(
  session: PkSession | null | undefined,
  nowUnixSec: number = Math.floor(Date.now() / 1000),
): LivePkOverlayView | null {
  if (!session || (session.status !== 'active' && session.status !== 'invited')) {
    return null;
  }
  const remaining =
    session.status === 'active' && session.endsAtUnix > 0
      ? Math.max(0, session.endsAtUnix - nowUnixSec)
      : Math.max(0, session.durationSec);
  return {
    homeName: session.homeAnchorUid || session.homeRoomId || '主方主播',
    awayName: session.awayAnchorUid || session.awayRoomId || '客方主播',
    homeScore: Math.round(session.homeScoreCents / 100),
    awayScore: Math.round(session.awayScoreCents / 100),
    countdownSeconds: remaining,
  };
}

/** Merges a real-time Centrifugo `PkSystemEvent` into the current `PkSession` state. */
export function applyPkSystemEvent(
  current: PkSession | null,
  event: PkSystemEvent,
): PkSession | null {
  if (event.action === 'cancelled' || event.action === 'settled') {
    if (current && current.pkId !== '' && current.pkId !== event.pkId) {
      return current;
    }
    return null;
  }
  const statusFromWire = mapPkSessionStatus(event.status);
  const status =
    statusFromWire !== 'unknown'
      ? statusFromWire
      : event.action === 'invited'
        ? 'invited'
        : 'active';
  return {
    pkId: event.pkId,
    homeRoomId: event.homeRoomId || current?.homeRoomId || '',
    awayRoomId: event.awayRoomId || current?.awayRoomId || '',
    homeAnchorUid: event.homeAnchorUid || current?.homeAnchorUid || '',
    awayAnchorUid: event.awayAnchorUid || current?.awayAnchorUid || '',
    status,
    durationSec: event.durationSec || current?.durationSec || 300,
    startedAtUnix: event.startedAtUnix || current?.startedAtUnix || 0,
    endsAtUnix: event.endsAtUnix || current?.endsAtUnix || 0,
    homeScoreCents: event.homeScoreCents,
    awayScoreCents: event.awayScoreCents,
  };
}

function rewriteLineStreamPath(url: string, targetPath: string): string {
  const trimmed = url.trim();
  if (trimmed === '' || targetPath === '') {
    return trimmed;
  }
  const normalizedTarget = targetPath.startsWith('/') ? targetPath : `/${targetPath}`;
  try {
    const parsed = new URL(trimmed);
    parsed.pathname = normalizedTarget;
    return parsed.toString();
  } catch {
    const queryIdx = trimmed.indexOf('?');
    const query = queryIdx >= 0 ? trimmed.slice(queryIdx) : '';
    return `${normalizedTarget}${query}`;
  }
}

/**
 * Applies a `stream_route_changed` room_sys event to an active `LiveRoomSession`
 * so ordinary CDN viewers seamlessly switch between `<roomId>_mix` and `<roomId>`.
 */
export function applyStreamRouteToSession(
  session: LiveRoomSession,
  event: StreamRouteChangedEvent,
): LiveRoomSession {
  const isMix = event.mode === 'mix';
  return {
    ...session,
    room: {
      ...session.room,
      status: isMix ? 'linkMic' : session.room.status === 'linkMic' ? 'live' : session.room.status,
      linkmicEnabled: isMix ? true : session.room.linkmicEnabled,
      mixSrsStream: isMix ? event.srsStream : '',
    },
    flvLines: session.flvLines.map((line) => ({
      ...line,
      url: rewriteLineStreamPath(line.url, event.flvPath),
    })),
    hlsLines: session.hlsLines.map((line) => ({
      ...line,
      url: rewriteLineStreamPath(line.url, event.hlsPath),
    })),
  };
}
