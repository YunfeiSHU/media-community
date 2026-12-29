/**
 * Pure types, diagnostics, device helpers and WebAudio level metering for
 * `LinkMicRtcController` (extracted from `linkMicRtc.ts` in REQ-12.3).
 */

import { ConnectionState } from 'livekit-client';
import type {
  AudioCaptureOptions,
  LocalAudioTrack,
  LocalTrackPublication,
  LocalVideoTrack,
  Participant,
  RemoteAudioTrack,
  RemoteVideoTrack,
  Room,
  VideoCaptureOptions,
} from 'livekit-client';

export type LinkMicRtcStatus =
  | 'idle'
  | 'connecting'
  | 'connected'
  | 'reconnecting'
  | 'disconnected'
  | 'error';

export type LinkMicPublishingSource = 'none' | 'file' | 'microphone';

export interface LinkMicAudioInputDevice {
  deviceId: string;
  label: string;
}

export interface LinkMicAudioProcessingOptions {
  echoCancellation: boolean;
  noiseSuppression: boolean;
  autoGainControl: boolean;
}

export interface LinkMicRemoteMember {
  identity: string;
  name: string;
  audioLevel: number;
  muted: boolean;
  speaking: boolean;
}

export interface LinkMicRtcSnapshot {
  status: LinkMicRtcStatus;
  connectionState: string;
  roomName: string;
  localIdentity: string;
  localMuted: boolean;
  localLevel: number;
  remoteLevel: number;
  audioLevel: number;
  publishingSource: LinkMicPublishingSource;
  publishingLabel: string;
  canPlaybackAudio: boolean;
  remoteVolume: number;
  subscribedAudioTracks: number;
  outboundAudioPackets: number;
  inboundAudioPackets: number;
  inboundAudioBytes: number;
  monitorEnabled: boolean;
  audioInputDevices: LinkMicAudioInputDevice[];
  selectedDeviceId: string;
  audioProcessing: LinkMicAudioProcessingOptions;
  remoteMembers: LinkMicRemoteMember[];
  cameraEnabled: boolean;
  subscribedVideoTracks: number;
  remoteVideoIdentities: string[];
  error: string;
}

export interface LinkMicRtcOptions {
  roomName: string;
  token: string;
  wsUrl?: string;
  onStateChange?: (snapshot: LinkMicRtcSnapshot) => void;
}

export interface LinkMicWsLocationLike {
  protocol?: string;
  host?: string;
}

export interface PublishedFileState {
  source: AudioBufferSourceNode;
  destination: MediaStreamAudioDestinationNode;
  monitorGain: GainNode;
  localTrack: LocalAudioTrack;
  publication?: LocalTrackPublication;
  label: string;
}

export interface PublishedMicrophoneState {
  localTrack: LocalAudioTrack;
  mediaStream: MediaStream;
  source: MediaStreamAudioSourceNode;
  analyser: AnalyserNode;
  monitorGain: GainNode;
  publication?: LocalTrackPublication;
  label: string;
}

export interface RemoteAnalyserEntry {
  identity: string;
  source: MediaStreamAudioSourceNode;
  analyser: AnalyserNode;
}

export type MicrophoneTrackFactory = (
  options: AudioCaptureOptions,
) => Promise<LocalAudioTrack>;

export type CameraTrackFactory = (
  options?: VideoCaptureOptions,
) => Promise<LocalVideoTrack>;

export interface LinkMicControllerContext {
  room: Room | null;
  status: LinkMicRtcStatus;
  connectionState: string;
  error: string;
  localMuted: boolean;
  monitorEnabled: boolean;
  monitorPreferenceTouched: boolean;
  publishingSource: LinkMicPublishingSource;
  publishingLabel: string;
  canPlaybackAudio: boolean;
  remoteVolume: number;
  outboundAudioPackets: number;
  inboundAudioPackets: number;
  inboundAudioBytes: number;
  audioInputDevices: LinkMicAudioInputDevice[];
  selectedDeviceId: string;
  audioProcessing: LinkMicAudioProcessingOptions;
  microphoneTrackFactory: MicrophoneTrackFactory;
  cameraTrackFactory: CameraTrackFactory;
  audioContext: AudioContext | null;
  fileState: PublishedFileState | null;
  micState: PublishedMicrophoneState | null;
  micPublication: LocalTrackPublication | null;
  cameraEnabled: boolean;
  localVideoTrack: LocalVideoTrack | null;
  localVideoPublication: LocalTrackPublication | null;
  remoteAudioElements: Map<string, HTMLAudioElement>;
  remoteAudioTracks: Map<string, RemoteAudioTrack>;
  remoteVideoTracks: Map<string, { identity: string; track: RemoteVideoTrack }>;
  remoteAnalysers: Map<string, RemoteAnalyserEntry>;
  emit(): void;
  ensureAudioContext(): AudioContext;
  ensureConnected(): Promise<void>;
  refreshAudioInputDevices(): Promise<LinkMicAudioInputDevice[]>;
  startLevelPolling(): void;
  stopLevelPolling(): void;
  startStatsPolling(): void;
  stopStatsPolling(): void;
  resetRtcStats(): void;
  clearRemoteVideo(): void;
}

const LINK_MIC_GUEST_ID_PATTERN = /^guest(_[a-zA-Z0-9-]{1,32})?$/;
const LINK_MIC_PEER_GUEST_ID_PATTERN = /^guest_[a-zA-Z0-9-]{1,32}$/;
export const MICROPHONE_MONITOR_GAIN = 0.85;
export const FILE_MONITOR_GAIN = 1;
export const RTC_STATS_SAMPLE_INTERVAL_MS = 1000;

export function clampLevel(value: number): number {
  if (!Number.isFinite(value)) {
    return 0;
  }
  return Math.max(0, Math.min(100, Math.round(value)));
}

export function participantLevel(participant: Participant | undefined): number {
  if (!participant) {
    return 0;
  }
  const raw = Number(participant.audioLevel);
  if (!Number.isFinite(raw) || raw <= 0) {
    return 0;
  }
  return clampLevel(raw <= 1 ? raw * 100 : raw);
}

export function mapConnectionState(state: ConnectionState): LinkMicRtcStatus {
  switch (state) {
    case ConnectionState.Connected:
      return 'connected';
    case ConnectionState.Connecting:
      return 'connecting';
    case ConnectionState.Reconnecting:
    case ConnectionState.SignalReconnecting:
      return 'reconnecting';
    case ConnectionState.Disconnected:
      return 'disconnected';
    default:
      return 'idle';
  }
}

function errorName(error: unknown): string {
  if (typeof error === 'object' && error !== null && 'name' in error) {
    const name = (error as { name?: unknown }).name;
    return typeof name === 'string' ? name : '';
  }
  return '';
}

function errorMessage(error: unknown): string {
  if (error instanceof Error && error.message.trim() !== '') {
    return error.message.trim();
  }
  if (typeof error === 'string' && error.trim() !== '') {
    return error.trim();
  }
  if (typeof error === 'object' && error !== null && 'message' in error) {
    const message = (error as { message?: unknown }).message;
    if (typeof message === 'string' && message.trim() !== '') {
      return message.trim();
    }
  }
  return '';
}

export function isAutoplayBlockedError(error: unknown): boolean {
  const name = errorName(error);
  if (name === 'NotAllowedError' || name === 'PermissionDeniedError') {
    return true;
  }
  const message = errorMessage(error);
  return /NotAllowed|not allowed|autoplay|user gesture|play\(\) failed/i.test(message);
}

export function iterateStatsReport(
  report: RTCStatsReport | null | undefined,
  visit: (record: Record<string, unknown>) => void,
): void {
  if (!report) {
    return;
  }
  const maybeForEach = (
    report as unknown as { forEach?: (callback: (value: unknown) => void) => void }
  ).forEach;
  if (typeof maybeForEach === 'function') {
    maybeForEach.call(report, (value) => {
      if (value && typeof value === 'object') {
        visit(value as Record<string, unknown>);
      }
    });
    return;
  }
  const iterable = report as unknown as {
    [Symbol.iterator]?: () => Iterator<unknown>;
  };
  if (typeof iterable[Symbol.iterator] === 'function') {
    for (const value of report as unknown as Iterable<unknown>) {
      if (value && typeof value === 'object') {
        visit(value as Record<string, unknown>);
      }
    }
  }
}

export function getMediaDevices(): MediaDevices | undefined {
  const scope = globalThis as unknown as {
    window?: { navigator?: Navigator };
    navigator?: Navigator;
  };
  const nav = scope.window?.navigator ?? scope.navigator;
  return nav?.mediaDevices;
}

export function readAnalyserLevel(analyser: AnalyserNode): number {
  try {
    const fftSize = analyser.fftSize > 0 ? analyser.fftSize : 256;
    if (typeof analyser.getFloatTimeDomainData === 'function') {
      const samples = new Float32Array(fftSize);
      analyser.getFloatTimeDomainData(samples);
      let sumSquares = 0;
      let count = 0;
      for (let index = 0; index < samples.length; index += 1) {
        const value = samples[index] ?? 0;
        if (!Number.isFinite(value)) {
          continue;
        }
        sumSquares += value * value;
        count += 1;
      }
      if (count === 0) {
        return 0;
      }
      return clampLevel(Math.sqrt(sumSquares / count) * 100);
    }
    if (typeof analyser.getByteTimeDomainData === 'function') {
      const samples = new Uint8Array(fftSize);
      analyser.getByteTimeDomainData(samples);
      let sumSquares = 0;
      let count = 0;
      for (let index = 0; index < samples.length; index += 1) {
        const byte = samples[index] ?? 128;
        const value = (byte - 128) / 128;
        sumSquares += value * value;
        count += 1;
      }
      if (count === 0) {
        return 0;
      }
      return clampLevel(Math.sqrt(sumSquares / count) * 100);
    }
  } catch {
    // Analyser reads can fail while the track is being torn down.
  }
  return 0;
}

export function ensureMicrophoneAvailable(): void {
  const scope = typeof window !== 'undefined' ? window : undefined;
  if (scope) {
    if (scope.isSecureContext === false) {
      throw new Error(formatMicrophoneError({ name: 'SecurityError' }));
    }
    const mediaDevices = scope.navigator?.mediaDevices;
    if (!mediaDevices || typeof mediaDevices.getUserMedia !== 'function') {
      throw new Error(formatMicrophoneError({ name: 'NotSupportedError' }));
    }
    return;
  }
  const mediaDevices = getMediaDevices();
  if (!mediaDevices || typeof mediaDevices.getUserMedia !== 'function') {
    throw new Error(formatMicrophoneError({ name: 'NotSupportedError' }));
  }
}

export function formatMicrophoneError(error: unknown): string {
  const scope = typeof window !== 'undefined' ? window : undefined;
  if (scope) {
    if (scope.isSecureContext === false) {
      return '当前页面不是安全上下文（需 HTTPS 或 localhost），浏览器禁止访问麦克风';
    }
    const mediaDevices = scope.navigator?.mediaDevices;
    if (!mediaDevices || typeof mediaDevices.getUserMedia !== 'function') {
      return '当前浏览器不支持麦克风采集（缺少 mediaDevices.getUserMedia）';
    }
  }
  const name = errorName(error);
  switch (name) {
    case 'NotAllowedError':
    case 'PermissionDeniedError':
      return '麦克风权限被拒绝，请在浏览器地址栏允许麦克风访问后重试';
    case 'NotFoundError':
    case 'DevicesNotFoundError':
      return '未检测到可用麦克风设备，请连接麦克风后重试';
    case 'NotReadableError':
    case 'TrackStartError':
      return '麦克风被其他应用占用或无法启动，请关闭占用设备的应用后重试';
    case 'OverconstrainedError':
      return '当前麦克风设备不满足采集参数约束，请切换设备或调整 3A 设置';
    default:
      break;
  }
  if (!scope) {
    const nav = (globalThis as unknown as { navigator?: Navigator }).navigator;
    if (
      !nav ||
      !nav.mediaDevices ||
      typeof nav.mediaDevices.getUserMedia !== 'function'
    ) {
      return '当前浏览器不支持麦克风采集（缺少 mediaDevices.getUserMedia）';
    }
  }
  const message = errorMessage(error);
  if (name === 'NotSupportedError' || /getUserMedia|mediaDevices/i.test(message)) {
    return '当前浏览器不支持麦克风采集（缺少 mediaDevices.getUserMedia）';
  }
  if (message !== '') {
    if (/permission|denied|not allowed/i.test(message)) {
      return '麦克风权限被拒绝，请在浏览器地址栏允许麦克风访问后重试';
    }
    if (/not found|no device|devicesnotfound/i.test(message)) {
      return '未检测到可用麦克风设备，请连接麦克风后重试';
    }
    if (/could not start|not readable|trackstart|in use|busy/i.test(message)) {
      return '麦克风被其他应用占用或无法启动，请关闭占用设备的应用后重试';
    }
    return `麦克风采集失败：${message}`;
  }
  if (scope) {
    const mediaDevices = scope.navigator?.mediaDevices;
    if (!mediaDevices || typeof mediaDevices.getUserMedia !== 'function') {
      return '当前浏览器不支持麦克风采集（缺少 mediaDevices.getUserMedia）';
    }
  }
  return '麦克风采集失败，请检查麦克风权限与设备连接';
}

export function resolveLinkMicGuestId(raw: string | null | undefined): string {
  const value = typeof raw === 'string' ? raw.trim() : '';
  if (value === '' || !LINK_MIC_GUEST_ID_PATTERN.test(value)) {
    return 'guest';
  }
  return value;
}

export function resolveLinkMicGuestIdFromQuery(search: string): string {
  const text = typeof search === 'string' ? search : '';
  try {
    const params = new URLSearchParams(text.startsWith('?') ? text.slice(1) : text);
    return resolveLinkMicGuestId(params.get('micUid'));
  } catch {
    return 'guest';
  }
}

export function resolveLinkMicDisplayName(guestId: string): string {
  const id = resolveLinkMicGuestId(guestId);
  return id === 'guest' ? '夜航星' : `夜航星 (${id})`;
}

export function resolveLinkMicStorageKey(
  roomId: string,
  guestId: string = 'guest',
): string {
  const id = resolveLinkMicGuestId(guestId);
  const base = `media_portal_linkmic:${roomId.trim()}`;
  return id === 'guest' ? base : `${base}:${id}`;
}

export function isLinkMicPeerGuestId(value: string | null | undefined): boolean {
  return typeof value === 'string' && LINK_MIC_PEER_GUEST_ID_PATTERN.test(value.trim());
}

export function resolveLinkMicWsUrl(
  override?: string,
  locationLike?: LinkMicWsLocationLike,
): string {
  const custom = typeof override === 'string' ? override.trim() : '';
  if (custom !== '') {
    return custom;
  }
  const loc =
    locationLike ??
    (typeof window !== 'undefined' ? window.location : undefined);
  const secure =
    typeof loc?.protocol === 'string' && loc.protocol.toLowerCase() === 'https:';
  const host =
    typeof loc?.host === 'string' && loc.host.trim() !== ''
      ? loc.host.trim()
      : '127.0.0.1:5173';
  return `${secure ? 'wss' : 'ws'}://${host}/livekit-ws`;
}

export function createIdleLinkMicSnapshot(roomName = ''): LinkMicRtcSnapshot {
  return {
    status: 'idle',
    connectionState: 'disconnected',
    roomName,
    localIdentity: '',
    localMuted: false,
    localLevel: 0,
    remoteLevel: 0,
    audioLevel: 0,
    publishingSource: 'none',
    publishingLabel: '',
    canPlaybackAudio: true,
    remoteVolume: 1,
    subscribedAudioTracks: 0,
    outboundAudioPackets: 0,
    inboundAudioPackets: 0,
    inboundAudioBytes: 0,
    monitorEnabled: false,
    audioInputDevices: [],
    selectedDeviceId: '',
    audioProcessing: {
      echoCancellation: true,
      noiseSuppression: true,
      autoGainControl: true,
    },
    remoteMembers: [],
    cameraEnabled: false,
    subscribedVideoTracks: 0,
    remoteVideoIdentities: [],
    error: '',
  };
}
