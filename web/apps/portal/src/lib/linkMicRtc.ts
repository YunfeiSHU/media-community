/**
 * Real LiveKit WebRTC link-mic controller for the live room page.
 *
 * Wraps `livekit-client` with:
 * - same-origin `/livekit-ws` signaling proxy resolution (overridable);
 * - automatic subscription + playback of remote link-mic audio tracks;
 * - real audio publishing from a looped local audio file / URL (via WebAudio
 *   `AudioBufferSourceNode` -> `MediaStreamAudioDestinationNode` ->
 *   `LocalAudioTrack`) or the device microphone;
 * - local monitoring toggle (`GainNode` -> `AudioContext.destination`);
 * - mute/unmute and complete resource cleanup on disconnect.
 */

import {
  ConnectionState,
  LocalAudioTrack,
  Room,
  RoomEvent,
  Track,
} from 'livekit-client';
import type {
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
  private audioContext: AudioContext | null = null;
  private fileState: PublishedFileState | null = null;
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
    const localLevel = participantLevel(localParticipant);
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
    if (this.publishingSource === 'file') {
      this.publishingSource = 'none';
      this.publishingLabel = '';
      this.emit();
    }
  }

  private async stopMicrophone(): Promise<void> {
    const room = this.room;
    if (room && room.state === ConnectionState.Connected) {
      try {
        await room.localParticipant.setMicrophoneEnabled(false);
      } catch {
        // Ignore microphone disable errors.
      }
    }
    this.micPublication = null;
    if (this.publishingSource === 'microphone') {
      this.publishingSource = 'none';
      this.publishingLabel = '';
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
    monitorGain.gain.value = 1;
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
    await this.ensureConnected();
    const room = this.room;
    if (!room || room.state !== ConnectionState.Connected) {
      throw new Error('LiveKit 语音尚未连接');
    }
    if (!enabled) {
      await this.stopMicrophone();
      return;
    }
    await this.stopFileSource();
    if (room.localParticipant.isMicrophoneEnabled) {
      this.publishingSource = 'microphone';
      this.publishingLabel = '麦克风';
      this.micPublication =
        room.localParticipant.getTrackPublication(Track.Source.Microphone) ??
        this.micPublication;
      this.emit();
      return;
    }
    const publication = await room.localParticipant.setMicrophoneEnabled(true);
    this.micPublication = publication ?? null;
    this.publishingSource = publication ? 'microphone' : 'none';
    this.publishingLabel = publication ? '麦克风' : '';
    this.localMuted = false;
    this.emit();
  }

  async setMuted(muted: boolean): Promise<void> {
    const nextMuted = muted === true;
    const room = this.room;
    const fileTrack = this.fileState?.localTrack ?? null;
    const micTrack =
      this.micPublication?.audioTrack ??
      room?.localParticipant.getTrackPublication(Track.Source.Microphone)?.audioTrack ??
      null;
    const activeTrack =
      fileTrack ??
      (micTrack instanceof LocalAudioTrack ? micTrack : null);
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
      this.fileState.monitorGain.gain.value = nextMuted ? 0 : 1;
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
    const state = this.fileState;
    if (state && this.audioContext) {
      try {
        state.monitorGain.disconnect();
      } catch {
        // Ignore disconnect errors.
      }
      if (this.monitorEnabled) {
        try {
          state.monitorGain.connect(this.audioContext.destination);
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
    this.micPublication = null;
    this.publishingSource = 'none';
    this.publishingLabel = '';
    this.localMuted = false;
    this.status = 'disconnected';
    this.connectionState = String(ConnectionState.Disconnected);
    this.emit();
  }
}
