/**
 * Real LiveKit WebRTC link-mic controller for the live room page.
 *
 * Wraps `livekit-client` with:
 * - same-origin `/livekit-ws` signaling proxy resolution (overridable);
 * - automatic subscription + playback of remote link-mic audio tracks;
 * - real audio publishing from a looped local audio file / URL (via WebAudio
 *   `AudioBufferSourceNode` -> `MediaStreamAudioDestinationNode` ->
 *   `LocalAudioTrack`) or the device microphone (3A controls + device hot
 *   switching + WebAudio analyser/monitor graph);
 * - local monitoring toggle (`GainNode` -> `AudioContext.destination`) with
 *   anti-feedback defaults for the microphone;
 * - mute/unmute and complete resource cleanup on disconnect.
 */

import {
  ConnectionState,
  LocalAudioTrack,
  Room,
  RoomEvent,
  Track,
  createLocalAudioTrack,
} from 'livekit-client';
import type {
  AudioCaptureOptions,
  LocalTrackPublication,
  Participant,
  RemoteAudioTrack,
  RemoteParticipant,
  RemoteTrack,
  RemoteTrackPublication,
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
  fileLoopEnabled: boolean;
  monitorEnabled: boolean;
  audioInputDevices: LinkMicAudioInputDevice[];
  selectedDeviceId: string;
  audioProcessing: LinkMicAudioProcessingOptions;
  remoteMembers: LinkMicRemoteMember[];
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

interface PublishedFileState {
  source: AudioBufferSourceNode;
  destination: MediaStreamAudioDestinationNode;
  monitorGain: GainNode;
  localTrack: LocalAudioTrack;
  publication?: LocalTrackPublication;
  label: string;
}

interface PublishedMicrophoneState {
  localTrack: LocalAudioTrack;
  mediaStream: MediaStream;
  source: MediaStreamAudioSourceNode;
  analyser: AnalyserNode;
  monitorGain: GainNode;
  publication?: LocalTrackPublication;
  label: string;
}

type MicrophoneTrackFactory = (
  options: AudioCaptureOptions,
) => Promise<LocalAudioTrack>;

const LINK_MIC_GUEST_ID_PATTERN = /^guest(_[a-zA-Z0-9-]{1,32})?$/;
const LINK_MIC_PEER_GUEST_ID_PATTERN = /^guest_[a-zA-Z0-9-]{1,32}$/;
const MICROPHONE_MONITOR_GAIN = 0.85;
const FILE_MONITOR_GAIN = 1;

function clampLevel(value: number): number {
  if (!Number.isFinite(value)) {
    return 0;
  }
  return Math.max(0, Math.min(100, Math.round(value)));
}

function participantLevel(participant: Participant | undefined): number {
  if (!participant) {
    return 0;
  }
  const raw = Number(participant.audioLevel);
  if (!Number.isFinite(raw) || raw <= 0) {
    return 0;
  }
  return clampLevel(raw <= 1 ? raw * 100 : raw);
}

function mapConnectionState(state: ConnectionState): LinkMicRtcStatus {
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

function getMediaDevices(): MediaDevices | undefined {
  const scope = globalThis as unknown as {
    window?: { navigator?: Navigator };
    navigator?: Navigator;
  };
  const nav = scope.window?.navigator ?? scope.navigator;
  return nav?.mediaDevices;
}

/**
 * Converts microphone capture failures (safe context / permissions / devices /
 * busy / constraints) into explicit Chinese diagnostics for the UI.
 */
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

/** Resolves `?micUid=` into a safe link-mic guest identity, defaulting to guest. */
export function resolveLinkMicGuestId(raw: string | null | undefined): string {
  const value = typeof raw === 'string' ? raw.trim() : '';
  if (value === '' || !LINK_MIC_GUEST_ID_PATTERN.test(value)) {
    return 'guest';
  }
  return value;
}

/** Parses a URL search string (`?micUid=...`) into a safe guest identity. */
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

/**
 * Resolves the LiveKit WebSocket signaling URL. Defaults to the same-origin
 * `/livekit-ws` Vite proxy path.
 */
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

export function createIdleLinkMicSnapshot(
  roomName = '',
): LinkMicRtcSnapshot {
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
    fileLoopEnabled: true,
    monitorEnabled: false,
    audioInputDevices: [],
    selectedDeviceId: '',
    audioProcessing: {
      echoCancellation: true,
      noiseSuppression: true,
      autoGainControl: true,
    },
    remoteMembers: [],
    error: '',
  };
}

export class LinkMicRtcController {
  private readonly roomName: string;
  private readonly token: string;
  private readonly wsUrl: string;
  private readonly listeners = new Set<(snapshot: LinkMicRtcSnapshot) => void>();

  private room: Room | null = null;
  private status: LinkMicRtcStatus = 'idle';
  private connectionState: string = 'disconnected';
  private error = '';
  private localMuted = false;
  private monitorEnabled = false;
  private monitorPreferenceTouched = false;
  private publishingSource: LinkMicPublishingSource = 'none';
  private publishingLabel = '';
  private fileLoopEnabled = true;
  private audioInputDevices: LinkMicAudioInputDevice[] = [];
  private selectedDeviceId = '';
  private audioProcessing: LinkMicAudioProcessingOptions = {
    echoCancellation: true,
    noiseSuppression: true,
    autoGainControl: true,
  };
  private boundMediaDevices: MediaDevices | null = null;
  private deviceChangeListener: (() => void) | null = null;
  private microphoneTrackFactory: MicrophoneTrackFactory = (options) =>
    createLocalAudioTrack(options);
  private audioContext: AudioContext | null = null;
  private fileState: PublishedFileState | null = null;
  private micState: PublishedMicrophoneState | null = null;
  private micPublication: LocalTrackPublication | null = null;
  private remoteAudioElements = new Map<string, HTMLAudioElement>();
  private remoteAudioTracks = new Map<string, RemoteAudioTrack>();
  private levelTimer: number | null = null;
  private connectPromise: Promise<void> | null = null;

  constructor(options: LinkMicRtcOptions) {
    this.roomName = typeof options?.roomName === 'string' ? options.roomName.trim() : '';
    this.token = typeof options?.token === 'string' ? options.token.trim() : '';
    this.wsUrl = resolveLinkMicWsUrl(options?.wsUrl);
    if (typeof options?.onStateChange === 'function') {
      this.listeners.add(options.onStateChange);
    }
    this.attachMediaDevicesListener();
    void this.refreshAudioInputDevices();
  }

  subscribe(listener: (snapshot: LinkMicRtcSnapshot) => void): () => void {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  getSnapshot(): LinkMicRtcSnapshot {
    const room = this.room;
    const connected = room?.state === ConnectionState.Connected;
    const localParticipant = connected ? room?.localParticipant : undefined;
    const remoteMembers: LinkMicRemoteMember[] = [];
    if (room) {
      for (const participant of room.remoteParticipants.values()) {
        const publications = Array.from(
          participant.audioTrackPublications.values(),
        );
        const hasAudio = publications.length > 0;
        const muted =
          hasAudio && publications.every((publication) => publication.isMuted);
        remoteMembers.push({
          identity: participant.identity,
          name: participant.name || participant.identity,
          audioLevel: participantLevel(participant),
          muted,
          speaking: participant.isSpeaking === true,
        });
      }
    }
    remoteMembers.sort(
      (left, right) =>
        right.audioLevel - left.audioLevel ||
        left.identity.localeCompare(right.identity),
    );
    const localLevel = this.localMuted
      ? 0
      : Math.max(
          this.readLocalMicrophoneLevel(),
          participantLevel(localParticipant),
        );
    const remoteLevel = remoteMembers.reduce(
      (max, member) => Math.max(max, member.audioLevel),
      0,
    );
    return {
      status: this.status,
      connectionState: this.connectionState,
      roomName: this.roomName,
      localIdentity: localParticipant?.identity ?? '',
      localMuted: this.localMuted,
      localLevel,
      remoteLevel,
      audioLevel: Math.max(localLevel, remoteLevel),
      publishingSource: this.publishingSource,
      publishingLabel: this.publishingLabel,
      fileLoopEnabled: this.fileLoopEnabled,
      monitorEnabled: this.monitorEnabled,
      audioInputDevices: this.audioInputDevices.map((device) => ({ ...device })),
      selectedDeviceId: this.selectedDeviceId,
      audioProcessing: { ...this.audioProcessing },
      remoteMembers,
      error: this.error,
    };
  }

  private emit(): void {
    if (this.listeners.size === 0) {
      return;
    }
    const snapshot = this.getSnapshot();
    for (const listener of Array.from(this.listeners)) {
      try {
        listener(snapshot);
      } catch {
        // Listener errors must not break the RTC lifecycle.
      }
    }
  }

  private ensureAudioContext(): AudioContext {
    if (this.audioContext) {
      return this.audioContext;
    }
    const scope = globalThis as unknown as {
      AudioContext?: typeof AudioContext;
      webkitAudioContext?: typeof AudioContext;
    };
    const Ctor = scope.AudioContext ?? scope.webkitAudioContext;
    if (!Ctor) {
      throw new Error('当前浏览器不支持 Web Audio');
    }
    this.audioContext = new Ctor();
    return this.audioContext;
  }

  private attachMediaDevicesListener(): void {
    if (this.deviceChangeListener) {
      return;
    }
    const mediaDevices = getMediaDevices();
    if (!mediaDevices || typeof mediaDevices.addEventListener !== 'function') {
      return;
    }
    const listener = (): void => {
      void this.refreshAudioInputDevices();
    };
    this.boundMediaDevices = mediaDevices;
    this.deviceChangeListener = listener;
    try {
      mediaDevices.addEventListener('devicechange', listener);
    } catch {
      this.boundMediaDevices = null;
      this.deviceChangeListener = null;
    }
  }

  private detachMediaDevicesListener(): void {
    const listener = this.deviceChangeListener;
    const mediaDevices = this.boundMediaDevices;
    this.deviceChangeListener = null;
    this.boundMediaDevices = null;
    if (
      mediaDevices &&
      listener &&
      typeof mediaDevices.removeEventListener === 'function'
    ) {
      try {
        mediaDevices.removeEventListener('devicechange', listener);
      } catch {
        // Ignore devicechange cleanup errors.
      }
    }
  }

  async refreshAudioInputDevices(): Promise<LinkMicAudioInputDevice[]> {
    this.attachMediaDevicesListener();
    const mediaDevices = getMediaDevices();
    if (!mediaDevices || typeof mediaDevices.enumerateDevices !== 'function') {
      this.audioInputDevices = [];
      this.emit();
      return [];
    }
    try {
      const enumerated = await mediaDevices.enumerateDevices();
      const devices: LinkMicAudioInputDevice[] = [];
      const seenIds = new Set<string>();
      let inputIndex = 0;
      for (const device of Array.from(enumerated)) {
        if (device.kind !== 'audioinput') {
          continue;
        }
        inputIndex += 1;
        const rawId =
          typeof device.deviceId === 'string' ? device.deviceId.trim() : '';
        const deviceId = rawId !== '' ? rawId : `audioinput-${inputIndex}`;
        if (seenIds.has(deviceId)) {
          continue;
        }
        seenIds.add(deviceId);
        const rawLabel =
          typeof device.label === 'string' ? device.label.trim() : '';
        devices.push({
          deviceId,
          label: rawLabel !== '' ? rawLabel : `麦克风 ${inputIndex}`,
        });
      }
      this.audioInputDevices = devices;
    } catch {
      this.audioInputDevices = [];
    }
    this.emit();
    return this.audioInputDevices.map((device) => ({ ...device }));
  }

  private selectedDeviceLabel(): string {
    if (this.selectedDeviceId === '') {
      return '';
    }
    const selected = this.audioInputDevices.find(
      (device) => device.deviceId === this.selectedDeviceId,
    );
    return selected?.label.trim() ?? '';
  }

  private buildAudioCaptureOptions(): AudioCaptureOptions {
    return {
      deviceId: this.selectedDeviceId || undefined,
      echoCancellation: this.audioProcessing.echoCancellation,
      noiseSuppression: this.audioProcessing.noiseSuppression,
      autoGainControl: this.audioProcessing.autoGainControl,
    };
  }

  private readLocalMicrophoneLevel(): number {
    const state = this.micState;
    if (!state) {
      return 0;
    }
    const analyser = state.analyser;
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
        const rms = Math.sqrt(sumSquares / count);
        return clampLevel(rms * 100);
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
        const rms = Math.sqrt(sumSquares / count);
        return clampLevel(rms * 100);
      }
    } catch {
      // Analyser reads can fail while the track is being torn down.
    }
    return 0;
  }

  private bindRoomEvents(room: Room): void {
    room.on(RoomEvent.ConnectionStateChanged, (state) => {
      this.connectionState = String(state);
      this.status = mapConnectionState(state);
      if (state === ConnectionState.Connected) {
        this.startLevelPolling();
      }
      if (state === ConnectionState.Disconnected) {
        this.stopLevelPolling();
      }
      this.emit();
    });
    room.on(RoomEvent.Connected, () => {
      this.status = 'connected';
      this.connectionState = String(ConnectionState.Connected);
      this.error = '';
      this.startLevelPolling();
      this.attachExistingRemoteAudio();
      void this.refreshAudioInputDevices();
      this.emit();
    });
    room.on(RoomEvent.Reconnecting, () => {
      this.status = 'reconnecting';
      this.connectionState = String(ConnectionState.Reconnecting);
      this.emit();
    });
    room.on(RoomEvent.Reconnected, () => {
      this.status = 'connected';
      this.connectionState = String(ConnectionState.Connected);
      this.emit();
    });
    room.on(RoomEvent.Disconnected, () => {
      this.status = 'disconnected';
      this.connectionState = String(ConnectionState.Disconnected);
      this.stopLevelPolling();
      this.clearRemoteAudio();
      this.emit();
    });
    room.on(RoomEvent.ParticipantConnected, () => {
      this.emit();
    });
    room.on(RoomEvent.ParticipantDisconnected, (participant) => {
      for (const [key, element] of Array.from(this.remoteAudioElements.entries())) {
        if (element.dataset.linkmicIdentity === participant.identity) {
          element.remove();
          this.remoteAudioElements.delete(key);
          this.remoteAudioTracks.delete(key);
        }
      }
      this.emit();
    });
    room.on(
      RoomEvent.TrackSubscribed,
      (
        track: RemoteTrack,
        publication: RemoteTrackPublication,
        participant: RemoteParticipant,
      ) => {
        if (track.kind !== Track.Kind.Audio) {
          return;
        }
        this.attachRemoteAudio(track as RemoteAudioTrack, publication, participant);
      },
    );
    room.on(
      RoomEvent.TrackUnsubscribed,
      (track: RemoteTrack, publication: RemoteTrackPublication) => {
        if (track.kind !== Track.Kind.Audio) {
          return;
        }
        this.detachRemoteAudio(publication.trackSid);
      },
    );
    room.on(RoomEvent.TrackMuted, () => {
      this.emit();
    });
    room.on(RoomEvent.TrackUnmuted, () => {
      this.emit();
    });
    room.on(RoomEvent.LocalTrackPublished, () => {
      this.emit();
    });
    room.on(RoomEvent.LocalTrackUnpublished, () => {
      this.emit();
    });
    room.on(RoomEvent.ActiveSpeakersChanged, () => {
      this.emit();
    });
  }

  private attachRemoteAudio(
    track: RemoteAudioTrack,
    publication: RemoteTrackPublication,
    participant: RemoteParticipant,
  ): void {
    const key =
      publication.trackSid ||
      track.sid ||
      `${participant.identity}:${String(publication.source ?? 'audio')}`;
    if (this.remoteAudioElements.has(key)) {
      return;
    }
    if (typeof document === 'undefined' || !document.body) {
      return;
    }
    const element = track.attach() as HTMLAudioElement;
    element.autoplay = true;
    element.controls = false;
    element.style.display = 'none';
    element.dataset.linkmicIdentity = participant.identity;
    document.body.appendChild(element);
    this.remoteAudioElements.set(key, element);
    this.remoteAudioTracks.set(key, track);
    try {
      const playAttempt = element.play();
      if (playAttempt && typeof playAttempt.catch === 'function') {
        playAttempt.catch(() => undefined);
      }
    } catch {
      // Autoplay restrictions are handled by LiveKit startAudio on user gesture.
    }
    this.emit();
  }

  private detachRemoteAudio(trackSid: string): void {
    const element = this.remoteAudioElements.get(trackSid);
    const track = this.remoteAudioTracks.get(trackSid);
    if (element) {
      element.remove();
    }
    if (track) {
      try {
        track.detach();
      } catch {
        // Ignore detach errors while tearing down.
      }
    }
    this.remoteAudioElements.delete(trackSid);
    this.remoteAudioTracks.delete(trackSid);
    this.emit();
  }

  private attachExistingRemoteAudio(): void {
    const room = this.room;
    if (!room) {
      return;
    }
    for (const participant of room.remoteParticipants.values()) {
      for (const publication of participant.audioTrackPublications.values()) {
        const track = publication.audioTrack;
        if (
          publication.isSubscribed &&
          track &&
          track.kind === Track.Kind.Audio
        ) {
          this.attachRemoteAudio(
            track as RemoteAudioTrack,
            publication as unknown as RemoteTrackPublication,
            participant,
          );
        }
      }
    }
  }

  private clearRemoteAudio(): void {
    for (const element of this.remoteAudioElements.values()) {
      element.remove();
    }
    for (const track of this.remoteAudioTracks.values()) {
      try {
        track.detach();
      } catch {
        // Ignore detach errors while tearing down.
      }
    }
    this.remoteAudioElements.clear();
    this.remoteAudioTracks.clear();
  }

  private startLevelPolling(): void {
    if (this.levelTimer !== null || typeof window === 'undefined') {
      return;
    }
    this.levelTimer = window.setInterval(() => {
      if (this.room?.state === ConnectionState.Connected) {
        this.emit();
      }
    }, 250);
  }

  private stopLevelPolling(): void {
    if (this.levelTimer !== null && typeof window !== 'undefined') {
      window.clearInterval(this.levelTimer);
      this.levelTimer = null;
    }
  }

  async connect(): Promise<void> {
    return this.ensureConnected();
  }

  private ensureConnected(): Promise<void> {
    if (this.room?.state === ConnectionState.Connected) {
      return Promise.resolve();
    }
    if (this.connectPromise) {
      return this.connectPromise;
    }
    const attempt = this.connectInternal().finally(() => {
      if (this.connectPromise === attempt) {
        this.connectPromise = null;
      }
    });
    this.connectPromise = attempt;
    return attempt;
  }

  private async connectInternal(): Promise<void> {
    if (!this.roomName || !this.token) {
      throw new Error('缺少 LiveKit 房间名或 RTC 凭证');
    }
    this.status = 'connecting';
    this.connectionState = String(ConnectionState.Connecting);
    this.error = '';
    this.emit();
    let room = this.room;
    if (!room || room.state === ConnectionState.Disconnected) {
      room = new Room({
        adaptiveStream: false,
        dynacast: false,
      });
      this.room = room;
      this.bindRoomEvents(room);
    }
    try {
      await room.connect(this.wsUrl, this.token);
      this.status = 'connected';
      this.connectionState = String(room.state);
      this.error = '';
      try {
        await room.startAudio();
      } catch {
        // Browsers may require an explicit user gesture; playback retries later.
      }
      this.attachExistingRemoteAudio();
      this.startLevelPolling();
      void this.refreshAudioInputDevices();
      this.emit();
    } catch (error) {
      this.error = error instanceof Error ? error.message : String(error);
      this.status = 'error';
      this.emit();
      try {
        room.removeAllListeners();
      } catch {
        // Ignore listener cleanup errors.
      }
      try {
        await room.disconnect(true);
      } catch {
        // Ignore disconnect errors after a failed connect.
      }
      if (this.room === room) {
        this.room = null;
      }
      throw error;
    }
  }

  private ensureMicrophoneAvailable(): void {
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

  private createMicrophoneAudioGraph(
    localTrack: LocalAudioTrack,
    audioContext: AudioContext,
  ): {
    mediaStream: MediaStream;
    source: MediaStreamAudioSourceNode;
    analyser: AnalyserNode;
    monitorGain: GainNode;
  } {
    const mediaStream = new MediaStream([localTrack.mediaStreamTrack]);
    const source = audioContext.createMediaStreamSource(mediaStream);
    const analyser = audioContext.createAnalyser();
    analyser.fftSize = 256;
    const monitorGain = audioContext.createGain();
    monitorGain.gain.value = this.localMuted ? 0 : MICROPHONE_MONITOR_GAIN;
    source.connect(analyser);
    source.connect(monitorGain);
    return { mediaStream, source, analyser, monitorGain };
  }

  private cleanupMicrophoneNodes(state: PublishedMicrophoneState): void {
    try {
      state.source.disconnect();
    } catch {
      // Ignore disconnect errors.
    }
    try {
      state.analyser.disconnect();
    } catch {
      // Ignore disconnect errors.
    }
    try {
      state.monitorGain.disconnect();
    } catch {
      // Ignore disconnect errors.
    }
  }

  private stopLocalTrack(localTrack: LocalAudioTrack): void {
    try {
      localTrack.stop();
    } catch {
      // Ignore stop errors.
    }
    try {
      localTrack.mediaStreamTrack.stop();
    } catch {
      // Ignore underlying track stop errors.
    }
  }

  private async startMicrophoneCapture(): Promise<void> {
    const room = this.room;
    if (!room || room.state !== ConnectionState.Connected) {
      throw new Error('LiveKit 语音尚未连接');
    }
    await this.stopFileSource();
    this.ensureMicrophoneAvailable();
    const audioContext = this.ensureAudioContext();
    if (audioContext.state === 'suspended') {
      try {
        await audioContext.resume();
      } catch {
        // Resume errors are non-fatal; publishing can proceed.
      }
    }
    let localTrack: LocalAudioTrack;
    try {
      localTrack = await this.microphoneTrackFactory(
        this.buildAudioCaptureOptions(),
      );
    } catch (error) {
      throw new Error(formatMicrophoneError(error));
    }
    const graph = this.createMicrophoneAudioGraph(localTrack, audioContext);
    const deviceLabel = this.selectedDeviceLabel();
    const trackLabel =
      typeof localTrack.mediaStreamTrack?.label === 'string'
        ? localTrack.mediaStreamTrack.label.trim()
        : '';
    const label = deviceLabel || trackLabel || '麦克风';
    const state: PublishedMicrophoneState = {
      localTrack,
      mediaStream: graph.mediaStream,
      source: graph.source,
      analyser: graph.analyser,
      monitorGain: graph.monitorGain,
      label,
    };
    this.micState = state;
    try {
      const publication = await room.localParticipant.publishTrack(localTrack, {
        name: label,
        source: Track.Source.Microphone,
      });
      if (this.micState !== state) {
        try {
          await room.localParticipant.unpublishTrack(localTrack, true);
        } catch {
          // Ignore late unpublish errors.
        }
        this.cleanupMicrophoneNodes(state);
        this.stopLocalTrack(localTrack);
        return;
      }
      state.publication = publication;
      this.micPublication = publication;
      this.publishingSource = 'microphone';
      this.publishingLabel = label;
      this.localMuted = false;
      if (this.monitorEnabled) {
        try {
          state.monitorGain.gain.value = MICROPHONE_MONITOR_GAIN;
          state.monitorGain.connect(audioContext.destination);
        } catch {
          // Ignore connect errors if the audio context is closing.
        }
      }
      await this.refreshAudioInputDevices();
      this.emit();
    } catch (error) {
      if (this.micState === state) {
        this.micState = null;
      }
      this.cleanupMicrophoneNodes(state);
      this.stopLocalTrack(localTrack);
      throw new Error(formatMicrophoneError(error));
    }
  }

  private async rebuildMicrophoneCapture(): Promise<void> {
    const state = this.micState;
    if (!state) {
      return;
    }
    const room = this.room;
    if (!room || room.state !== ConnectionState.Connected) {
      return;
    }
    const audioContext = this.ensureAudioContext();
    const captureOptions = this.buildAudioCaptureOptions();
    const wasMuted = this.localMuted;
    const keepMonitor = this.monitorEnabled;
    if (typeof state.localTrack.restartTrack === 'function') {
      try {
        await state.localTrack.restartTrack(captureOptions);
      } catch (error) {
        throw new Error(formatMicrophoneError(error));
      }
      if (this.micState !== state) {
        return;
      }
      this.cleanupMicrophoneNodes(state);
      const graph = this.createMicrophoneAudioGraph(state.localTrack, audioContext);
      state.mediaStream = graph.mediaStream;
      state.source = graph.source;
      state.analyser = graph.analyser;
      state.monitorGain = graph.monitorGain;
      const deviceLabel = this.selectedDeviceLabel();
      const trackLabel =
        typeof state.localTrack.mediaStreamTrack?.label === 'string'
          ? state.localTrack.mediaStreamTrack.label.trim()
          : '';
      state.label = deviceLabel || trackLabel || '麦克风';
      this.publishingLabel = state.label;
      if (wasMuted) {
        try {
          await state.localTrack.mute();
        } catch {
          // Keep the muted UI state even if the SDK mute races restart.
        }
        state.monitorGain.gain.value = 0;
      } else {
        state.monitorGain.gain.value = MICROPHONE_MONITOR_GAIN;
      }
      if (keepMonitor) {
        try {
          state.monitorGain.connect(audioContext.destination);
        } catch {
          // Ignore connect errors if the audio context is closing.
        }
      }
      await this.refreshAudioInputDevices();
      this.emit();
      return;
    }
    await this.replaceMicrophoneTrack(state, captureOptions);
  }

  private async replaceMicrophoneTrack(
    previous: PublishedMicrophoneState,
    captureOptions: AudioCaptureOptions,
  ): Promise<void> {
    const room = this.room;
    if (!room || room.state !== ConnectionState.Connected) {
      return;
    }
    const audioContext = this.ensureAudioContext();
    const wasMuted = this.localMuted;
    const keepMonitor = this.monitorEnabled;
    let nextTrack: LocalAudioTrack;
    try {
      nextTrack = await this.microphoneTrackFactory(captureOptions);
    } catch (error) {
      throw new Error(formatMicrophoneError(error));
    }
    if (this.micState !== previous) {
      this.stopLocalTrack(nextTrack);
      return;
    }
    try {
      await room.localParticipant.unpublishTrack(previous.localTrack, true);
    } catch {
      // Ignore unpublish errors while replacing the capture track.
    }
    this.cleanupMicrophoneNodes(previous);
    this.stopLocalTrack(previous.localTrack);
    const graph = this.createMicrophoneAudioGraph(nextTrack, audioContext);
    const deviceLabel = this.selectedDeviceLabel();
    const trackLabel =
      typeof nextTrack.mediaStreamTrack?.label === 'string'
        ? nextTrack.mediaStreamTrack.label.trim()
        : '';
    const label = deviceLabel || trackLabel || '麦克风';
    const nextState: PublishedMicrophoneState = {
      localTrack: nextTrack,
      mediaStream: graph.mediaStream,
      source: graph.source,
      analyser: graph.analyser,
      monitorGain: graph.monitorGain,
      label,
    };
    this.micState = nextState;
    try {
      const publication = await room.localParticipant.publishTrack(nextTrack, {
        name: label,
        source: Track.Source.Microphone,
      });
      if (this.micState !== nextState) {
        try {
          await room.localParticipant.unpublishTrack(nextTrack, true);
        } catch {
          // Ignore late unpublish errors.
        }
        this.cleanupMicrophoneNodes(nextState);
        this.stopLocalTrack(nextTrack);
        return;
      }
      nextState.publication = publication;
      this.micPublication = publication;
      this.publishingSource = 'microphone';
      this.publishingLabel = label;
      if (wasMuted) {
        try {
          await nextTrack.mute();
        } catch {
          // Keep the muted UI state even if the SDK mute races teardown.
        }
        nextState.monitorGain.gain.value = 0;
      } else {
        nextState.monitorGain.gain.value = MICROPHONE_MONITOR_GAIN;
      }
      if (keepMonitor) {
        try {
          nextState.monitorGain.connect(audioContext.destination);
        } catch {
          // Ignore connect errors if the audio context is closing.
        }
      }
      await this.refreshAudioInputDevices();
      this.emit();
    } catch (error) {
      if (this.micState === nextState) {
        this.micState = null;
      }
      this.cleanupMicrophoneNodes(nextState);
      this.stopLocalTrack(nextTrack);
      throw new Error(formatMicrophoneError(error));
    }
  }

  private cleanupFileNodes(state: PublishedFileState): void {
    try {
      state.source.onended = null;
    } catch {
      // Ignore onended cleanup errors.
    }
    try {
      state.source.stop();
    } catch {
      // Source may already be stopped.
    }
    try {
      state.source.disconnect();
    } catch {
      // Ignore disconnect errors.
    }
    try {
      state.monitorGain.disconnect();
    } catch {
      // Ignore disconnect errors.
    }
    try {
      state.destination.disconnect();
    } catch {
      // Ignore disconnect errors.
    }
    for (const track of state.destination.stream.getTracks()) {
      try {
        track.stop();
      } catch {
        // Ignore stop errors.
      }
    }
  }

  private async stopFileSource(): Promise<void> {
    const state = this.fileState;
    if (!state) {
      return;
    }
    this.fileState = null;
    const room = this.room;
    if (
      room &&
      room.state === ConnectionState.Connected &&
      state.publication
    ) {
      try {
        await room.localParticipant.unpublishTrack(state.localTrack, true);
      } catch {
        // Ignore unpublish errors while stopping.
      }
    }
    this.cleanupFileNodes(state);
    try {
      state.localTrack.stop();
    } catch {
      // Ignore stop errors.
    }
    try {
      state.localTrack.mediaStreamTrack.stop();
    } catch {
      // Ignore stop errors.
    }
    if (this.publishingSource === 'file') {
      this.publishingSource = 'none';
      this.publishingLabel = '';
      this.emit();
    }
  }

  private async stopMicrophone(): Promise<void> {
    const state = this.micState;
    this.micState = null;
    const room = this.room;
    if (state) {
      if (room && room.state === ConnectionState.Connected) {
        try {
          await room.localParticipant.unpublishTrack(state.localTrack, true);
        } catch {
          // Ignore unpublish errors while stopping.
        }
      }
      this.cleanupMicrophoneNodes(state);
      this.stopLocalTrack(state.localTrack);
      try {
        for (const track of state.mediaStream.getTracks()) {
          track.stop();
        }
      } catch {
        // Ignore stop errors.
      }
    } else if (room && room.state === ConnectionState.Connected) {
      try {
        await room.localParticipant.setMicrophoneEnabled(false);
      } catch {
        // Ignore microphone disable errors.
      }
      try {
        room.localParticipant
          .getTrackPublication(Track.Source.Microphone)
          ?.audioTrack?.stop();
      } catch {
        // Ignore fallback track cleanup errors.
      }
    }
    this.micPublication = null;
    if (this.publishingSource === 'microphone') {
      this.publishingSource = 'none';
      this.publishingLabel = '';
      this.localMuted = false;
      this.emit();
    }
  }

  async publishAudioFile(
    file: File | Blob,
    label?: string,
    options?: { loop?: boolean },
  ): Promise<void> {
    if (!file) {
      throw new Error('未选择语音文件');
    }
    await this.ensureConnected();
    const room = this.room;
    if (!room || room.state !== ConnectionState.Connected) {
      throw new Error('LiveKit 语音尚未连接');
    }
    await this.stopFileSource();
    if (this.publishingSource === 'microphone' || room.localParticipant.isMicrophoneEnabled) {
      await this.stopMicrophone();
    }
    const audioContext = this.ensureAudioContext();
    if (audioContext.state === 'suspended') {
      try {
        await audioContext.resume();
      } catch {
        // Resume errors are non-fatal; decodeAudioData still works.
      }
    }
    const arrayBuffer = await file.arrayBuffer();
    const decoded = await audioContext.decodeAudioData(arrayBuffer.slice(0));
    const source = audioContext.createBufferSource();
    source.buffer = decoded;
    const loop = options?.loop ?? this.fileLoopEnabled;
    source.loop = loop;
    const destination = audioContext.createMediaStreamDestination();
    const monitorGain = audioContext.createGain();
    monitorGain.gain.value = FILE_MONITOR_GAIN;
    if (!this.monitorPreferenceTouched) {
      this.monitorEnabled = true;
    }
    source.connect(destination);
    source.connect(monitorGain);
    if (this.monitorEnabled) {
      monitorGain.connect(audioContext.destination);
    }
    const streamTrack = destination.stream.getAudioTracks()[0];
    if (!streamTrack) {
      this.cleanupFileNodes({
        source,
        destination,
        monitorGain,
        localTrack: null as unknown as LocalAudioTrack,
        label: label ?? '',
      });
      throw new Error('无法创建本地音频轨道');
    }
    const localTrack = new LocalAudioTrack(streamTrack, undefined, false);
    const resolvedLabel =
      typeof label === 'string' && label.trim() !== ''
        ? label.trim()
        : file instanceof File && file.name
          ? file.name
          : '本地语音文件';
    const state: PublishedFileState = {
      source,
      destination,
      monitorGain,
      localTrack,
      label: resolvedLabel,
    };
    this.fileState = state;
    source.onended = () => {
      if (this.fileState !== state) {
        return;
      }
      void this.stopFileSource();
    };
    try {
      const publication = await room.localParticipant.publishTrack(localTrack, {
        name: resolvedLabel,
        source: Track.Source.Microphone,
      });
      if (this.fileState !== state) {
        try {
          await room.localParticipant.unpublishTrack(localTrack, true);
        } catch {
          // Ignore late unpublish errors.
        }
        this.cleanupFileNodes(state);
        return;
      }
      state.publication = publication;
    } catch (error) {
      if (this.fileState === state) {
        this.fileState = null;
      }
      this.cleanupFileNodes(state);
      try {
        localTrack.stop();
      } catch {
        // Ignore stop errors.
      }
      throw error;
    }
    try {
      source.start(0);
    } catch {
      // If start fails, keep the publication alive only if the source is active.
    }
    this.publishingSource = 'file';
    this.publishingLabel = resolvedLabel;
    this.localMuted = false;
    this.emit();
  }

  async stopAudioFile(): Promise<void> {
    await this.stopFileSource();
  }

  async publishAudioUrl(url: string, label?: string): Promise<void> {
    const targetUrl = typeof url === 'string' ? url.trim() : '';
    if (targetUrl === '') {
      throw new Error('语音文件地址为空');
    }
    let response: Response;
    try {
      response = await fetch(targetUrl, { headers: { Accept: 'audio/*' } });
    } catch (error) {
      throw new Error(
        `语音文件拉取失败：${error instanceof Error ? error.message : String(error)}`,
      );
    }
    if (!response.ok) {
      throw new Error(`语音文件拉取失败：HTTP ${response.status}`);
    }
    const blob = await response.blob();
    const guessedName =
      typeof label === 'string' && label.trim() !== ''
        ? label.trim()
        : targetUrl.split('/').pop()?.split('?')[0] || 'linkmic-audio';
    const mimeType = blob.type || 'audio/mpeg';
    const file =
      typeof File !== 'undefined'
        ? new File([blob], guessedName, { type: mimeType })
        : blob;
    await this.publishAudioFile(file, guessedName);
  }

  async setMicrophoneEnabled(enabled: boolean): Promise<void> {
    if (!enabled) {
      await this.stopMicrophone();
      return;
    }
    await this.ensureConnected();
    const room = this.room;
    if (!room || room.state !== ConnectionState.Connected) {
      throw new Error('LiveKit 语音尚未连接');
    }
    if (this.micState) {
      this.publishingSource = 'microphone';
      this.publishingLabel = this.micState.label;
      this.emit();
      return;
    }
    await this.stopFileSource();
    // Microphone capture must default to anti-feedback ear-return OFF.
    this.monitorEnabled = false;
    await this.startMicrophoneCapture();
  }

  async selectAudioInputDevice(deviceId: string): Promise<void> {
    const nextDeviceId = typeof deviceId === 'string' ? deviceId.trim() : '';
    if (nextDeviceId === this.selectedDeviceId) {
      return;
    }
    const previousDeviceId = this.selectedDeviceId;
    this.selectedDeviceId = nextDeviceId;
    if (!this.micState) {
      this.emit();
      return;
    }
    try {
      await this.rebuildMicrophoneCapture();
    } catch (error) {
      this.selectedDeviceId = previousDeviceId;
      this.emit();
      throw error;
    }
  }

  async setAudioProcessing(
    partial: Partial<LinkMicAudioProcessingOptions>,
  ): Promise<void> {
    const previous = { ...this.audioProcessing };
    let changed = false;
    if (partial && typeof partial === 'object') {
      const keys: Array<keyof LinkMicAudioProcessingOptions> = [
        'echoCancellation',
        'noiseSuppression',
        'autoGainControl',
      ];
      for (const key of keys) {
        const value = partial[key];
        if (typeof value === 'boolean' && this.audioProcessing[key] !== value) {
          this.audioProcessing = { ...this.audioProcessing, [key]: value };
          changed = true;
        }
      }
    }
    if (!changed) {
      return;
    }
    if (!this.micState) {
      this.emit();
      return;
    }
    try {
      await this.rebuildMicrophoneCapture();
    } catch (error) {
      this.audioProcessing = previous;
      this.emit();
      throw error;
    }
  }

  async setMuted(muted: boolean): Promise<void> {
    const nextMuted = muted === true;
    const room = this.room;
    const fileTrack = this.fileState?.localTrack ?? null;
    let micTrack: LocalAudioTrack | null = null;
    if (this.micState) {
      micTrack = this.micState.localTrack;
    } else {
      const candidate =
        this.micPublication?.audioTrack ??
        room?.localParticipant.getTrackPublication(Track.Source.Microphone)
          ?.audioTrack ??
        null;
      if (candidate instanceof LocalAudioTrack) {
        micTrack = candidate;
      }
    }
    const activeTrack = fileTrack ?? micTrack;
    if (activeTrack) {
      try {
        if (nextMuted) {
          await activeTrack.mute();
        } else {
          await activeTrack.unmute();
        }
      } catch {
        // Keep the UI state in sync even if the SDK mute call races teardown.
      }
    }
    if (this.fileState) {
      this.fileState.monitorGain.gain.value = nextMuted ? 0 : FILE_MONITOR_GAIN;
    }
    if (this.micState) {
      this.micState.monitorGain.gain.value = nextMuted
        ? 0
        : MICROPHONE_MONITOR_GAIN;
    }
    this.localMuted = nextMuted;
    this.emit();
  }

  async toggleMute(): Promise<boolean> {
    const next = !this.localMuted;
    await this.setMuted(next);
    return next;
  }

  setMonitorEnabled(enabled: boolean): void {
    this.monitorPreferenceTouched = true;
    this.monitorEnabled = enabled === true;
    const audioContext = this.audioContext;
    const fileState = this.fileState;
    if (fileState && audioContext) {
      try {
        fileState.monitorGain.disconnect();
      } catch {
        // Ignore disconnect errors.
      }
      if (this.monitorEnabled) {
        try {
          fileState.monitorGain.gain.value = this.localMuted
            ? 0
            : FILE_MONITOR_GAIN;
          fileState.monitorGain.connect(audioContext.destination);
        } catch {
          // Ignore connect errors if audio context is closed.
        }
      }
    }
    const micState = this.micState;
    if (micState && audioContext) {
      try {
        micState.monitorGain.disconnect();
      } catch {
        // Ignore disconnect errors.
      }
      if (this.monitorEnabled) {
        try {
          micState.monitorGain.gain.value = this.localMuted
            ? 0
            : MICROPHONE_MONITOR_GAIN;
          micState.monitorGain.connect(audioContext.destination);
        } catch {
          // Ignore connect errors if audio context is closed.
        }
      }
    }
    this.emit();
  }

  setFileLoopEnabled(enabled: boolean): void {
    this.fileLoopEnabled = enabled === true;
    const state = this.fileState;
    if (state) {
      try {
        state.source.loop = this.fileLoopEnabled;
      } catch {
        // Ignore source.loop update errors while tearing down.
      }
    }
    this.emit();
  }

  async disconnect(): Promise<void> {
    this.stopLevelPolling();
    this.detachMediaDevicesListener();
    await this.stopFileSource();
    await this.stopMicrophone();
    const room = this.room;
    this.room = null;
    this.connectPromise = null;
    this.clearRemoteAudio();
    if (this.audioContext) {
      try {
        await this.audioContext.close();
      } catch {
        // Ignore close errors.
      }
      this.audioContext = null;
    }
    if (room) {
      try {
        room.removeAllListeners();
      } catch {
        // Ignore listener cleanup errors.
      }
      try {
        await room.disconnect(true);
      } catch {
        // Ignore disconnect errors.
      }
    }
    this.fileState = null;
    this.micState = null;
    this.micPublication = null;
    this.publishingSource = 'none';
    this.publishingLabel = '';
    this.localMuted = false;
    this.monitorEnabled = false;
    this.status = 'disconnected';
    this.connectionState = String(ConnectionState.Disconnected);
    this.emit();
  }
}
