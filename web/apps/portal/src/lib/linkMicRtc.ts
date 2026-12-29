/**
 * Real LiveKit WebRTC link-mic controller for the live room and link-mic
 * studio pages (decomposed into `linkmic/{helpers,remoteMediaOps,captureOps}.ts`
 * in REQ-12.3 while preserving 100% public & internal test contract).
 */

import {
  ConnectionState,
  Room,
  createLocalAudioTrack,
  createLocalVideoTrack,
} from 'livekit-client';
import type {
  LocalTrackPublication,
  LocalVideoTrack,
  RemoteAudioTrack,
  RemoteParticipant,
  RemoteTrackPublication,
  RemoteVideoTrack,
  VideoCaptureOptions,
} from 'livekit-client';
import type { LiveKitDriver } from '../../../../packages/player-sdk/src/rtc-switcher.ts';
import {
  RTC_STATS_SAMPLE_INTERVAL_MS,
  createIdleLinkMicSnapshot,
  formatMicrophoneError,
  getMediaDevices,
  isLinkMicPeerGuestId,
  participantLevel,
  readAnalyserLevel,
  resolveLinkMicDisplayName,
  resolveLinkMicGuestId,
  resolveLinkMicGuestIdFromQuery,
  resolveLinkMicStorageKey,
  resolveLinkMicWsUrl,
  type CameraTrackFactory,
  type LinkMicAudioInputDevice,
  type LinkMicAudioProcessingOptions,
  type LinkMicControllerContext,
  type LinkMicPublishingSource,
  type LinkMicRemoteMember,
  type LinkMicRtcOptions,
  type LinkMicRtcSnapshot,
  type LinkMicRtcStatus,
  type LinkMicWsLocationLike,
  type MicrophoneTrackFactory,
  type PublishedFileState,
  type PublishedMicrophoneState,
  type RemoteAnalyserEntry,
} from './linkmic/helpers.ts';
import {
  attachExistingRemoteAudioOp,
  attachRemoteAudioOp,
  bindRoomEventsOp,
  clearRemoteAudioOp,
  detachRemoteAudioOp,
  sampleRtcStatsOp,
  syncCanPlaybackAudioOp,
  unlockAudioPlaybackOp,
} from './linkmic/remoteMediaOps.ts';
import {
  publishAudioFileOp,
  publishAudioUrlOp,
  rebuildMicrophoneCaptureOp,
  setCameraEnabledOp,
  setMonitorEnabledOp,
  setMutedOp,
  startMicrophoneCaptureOp,
  stopCameraOp,
  stopFileSourceOp,
  stopMicrophoneOp,
} from './linkmic/captureOps.ts';

export type {
  LinkMicAudioInputDevice,
  LinkMicAudioProcessingOptions,
  LinkMicPublishingSource,
  LinkMicRemoteMember,
  LinkMicRtcOptions,
  LinkMicRtcSnapshot,
  LinkMicRtcStatus,
  LinkMicWsLocationLike,
};
export {
  createIdleLinkMicSnapshot,
  formatMicrophoneError,
  isLinkMicPeerGuestId,
  resolveLinkMicDisplayName,
  resolveLinkMicGuestId,
  resolveLinkMicGuestIdFromQuery,
  resolveLinkMicStorageKey,
  resolveLinkMicWsUrl,
};

export class LinkMicRtcController {
  private readonly roomName: string;
  private readonly token: string;
  private readonly wsUrl: string;
  private readonly listeners = new Set<(snapshot: LinkMicRtcSnapshot) => void>();

  private room: Room | null = null;
  private status: LinkMicRtcStatus = 'idle';
  private connectionState = 'disconnected';
  private error = '';
  private localMuted = false;
  private monitorEnabled = false;
  private monitorPreferenceTouched = false;
  private publishingSource: LinkMicPublishingSource = 'none';
  private publishingLabel = '';
  private canPlaybackAudio = true;
  private remoteVolume = 1;
  private outboundAudioPackets = 0;
  private inboundAudioPackets = 0;
  private inboundAudioBytes = 0;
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
  private cameraTrackFactory: CameraTrackFactory = (options) =>
    createLocalVideoTrack(options);
  private audioContext: AudioContext | null = null;
  private fileState: PublishedFileState | null = null;
  private micState: PublishedMicrophoneState | null = null;
  private micPublication: LocalTrackPublication | null = null;
  private cameraEnabled = false;
  private localVideoTrack: LocalVideoTrack | null = null;
  private localVideoPublication: LocalTrackPublication | null = null;
  private remoteAudioElements = new Map<string, HTMLAudioElement>();
  private remoteAudioTracks = new Map<string, RemoteAudioTrack>();
  private remoteVideoTracks = new Map<
    string,
    { identity: string; track: RemoteVideoTrack }
  >();
  private remoteAnalysers = new Map<string, RemoteAnalyserEntry>();
  private levelTimer: number | null = null;
  private statsTimer: number | null = null;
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

  private asCtx(): LinkMicControllerContext {
    return this as unknown as LinkMicControllerContext;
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
    let subscribedAudioTracks = 0;
    if (room) {
      for (const participant of room.remoteParticipants.values()) {
        const publications = Array.from(
          participant.audioTrackPublications.values(),
        );
        const hasAudio = publications.length > 0;
        for (const publication of publications) {
          if (publication.isSubscribed) {
            subscribedAudioTracks += 1;
          }
        }
        const muted =
          hasAudio && publications.every((publication) => publication.isMuted);
        let remoteAnalyserLevel = 0;
        for (const entry of this.remoteAnalysers.values()) {
          if (entry.identity !== participant.identity) {
            continue;
          }
          remoteAnalyserLevel = Math.max(
            remoteAnalyserLevel,
            readAnalyserLevel(entry.analyser),
          );
        }
        remoteMembers.push({
          identity: participant.identity,
          name: participant.name || participant.identity,
          audioLevel: Math.max(participantLevel(participant), remoteAnalyserLevel),
          muted,
          speaking: participant.isSpeaking === true,
        });
      }
    }
    if (subscribedAudioTracks === 0 && this.remoteAudioTracks.size > 0) {
      subscribedAudioTracks = this.remoteAudioTracks.size;
    }
    remoteMembers.sort(
      (left, right) =>
        right.audioLevel - left.audioLevel ||
        left.identity.localeCompare(right.identity),
    );
    const localMicLevel = this.micState
      ? readAnalyserLevel(this.micState.analyser)
      : 0;
    const localLevel = this.localMuted
      ? 0
      : Math.max(localMicLevel, participantLevel(localParticipant));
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
      canPlaybackAudio: this.canPlaybackAudio,
      remoteVolume: this.remoteVolume,
      subscribedAudioTracks,
      outboundAudioPackets: this.outboundAudioPackets,
      inboundAudioPackets: this.inboundAudioPackets,
      inboundAudioBytes: this.inboundAudioBytes,
      monitorEnabled: this.monitorEnabled,
      audioInputDevices: this.audioInputDevices.map((device) => ({ ...device })),
      selectedDeviceId: this.selectedDeviceId,
      audioProcessing: { ...this.audioProcessing },
      remoteMembers,
      cameraEnabled: this.cameraEnabled,
      subscribedVideoTracks: this.remoteVideoTracks.size,
      remoteVideoIdentities: Array.from(
        new Set(
          Array.from(this.remoteVideoTracks.values(), (entry) => entry.identity),
        ),
      ),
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

  private attachRemoteAudio(
    track: RemoteAudioTrack,
    publication: RemoteTrackPublication,
    participant: RemoteParticipant,
  ): void {
    attachRemoteAudioOp(this.asCtx(), track, publication, participant);
  }

  private detachRemoteAudio(trackSid: string): void {
    detachRemoteAudioOp(this.asCtx(), trackSid);
  }

  private clearRemoteAudio(): void {
    clearRemoteAudioOp(this.asCtx());
  }

  async unlockAudioPlayback(): Promise<boolean> {
    return unlockAudioPlaybackOp(this.asCtx());
  }

  setRemoteVolume(volume: number): void {
    const next = Number.isFinite(volume)
      ? Math.max(0, Math.min(1, volume))
      : 0;
    this.remoteVolume = next;
    for (const element of this.remoteAudioElements.values()) {
      element.volume = next;
    }
    this.emit();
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
    if (this.levelTimer !== null && typeof window === 'undefined' === false) {
      window.clearInterval(this.levelTimer);
      this.levelTimer = null;
    }
  }

  private resetRtcStats(): void {
    this.outboundAudioPackets = 0;
    this.inboundAudioPackets = 0;
    this.inboundAudioBytes = 0;
  }

  private startStatsPolling(): void {
    if (this.statsTimer !== null || typeof window === 'undefined') {
      return;
    }
    this.statsTimer = window.setInterval(() => {
      if (this.room?.state === ConnectionState.Connected) {
        void this.sampleRtcStats();
      }
    }, RTC_STATS_SAMPLE_INTERVAL_MS);
  }

  private stopStatsPolling(): void {
    if (this.statsTimer !== null && typeof window !== 'undefined') {
      window.clearInterval(this.statsTimer);
      this.statsTimer = null;
    }
  }

  private async sampleRtcStats(): Promise<void> {
    await sampleRtcStatsOp(this.asCtx());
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
      room = new Room({ adaptiveStream: false, dynacast: false });
      this.room = room;
      bindRoomEventsOp(this.asCtx(), room);
    }
    try {
      await room.connect(this.wsUrl, this.token);
      this.status = 'connected';
      this.connectionState = String(room.state);
      this.error = '';
      syncCanPlaybackAudioOp(this.asCtx(), room);
      try {
        await room.startAudio();
      } catch {
        // Browsers may require an explicit user gesture; playback retries later.
      }
      syncCanPlaybackAudioOp(this.asCtx(), room);
      attachExistingRemoteAudioOp(this.asCtx());
      this.startLevelPolling();
      this.startStatsPolling();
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

  async publishAudioFile(file: File | Blob, label?: string): Promise<void> {
    await publishAudioFileOp(this.asCtx(), file, label);
  }

  async stopAudioFile(): Promise<void> {
    await stopFileSourceOp(this.asCtx());
  }

  async publishAudioUrl(url: string, label?: string): Promise<void> {
    await publishAudioUrlOp(this.asCtx(), url, label);
  }

  async setMicrophoneEnabled(enabled: boolean): Promise<void> {
    if (!enabled) {
      await stopMicrophoneOp(this.asCtx());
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
    await stopFileSourceOp(this.asCtx());
    // Microphone capture must default to anti-feedback ear-return OFF.
    this.monitorEnabled = false;
    await startMicrophoneCaptureOp(this.asCtx());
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
      await rebuildMicrophoneCaptureOp(this.asCtx());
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
      await rebuildMicrophoneCaptureOp(this.asCtx());
    } catch (error) {
      this.audioProcessing = previous;
      this.emit();
      throw error;
    }
  }

  async setMuted(muted: boolean): Promise<void> {
    await setMutedOp(this.asCtx(), muted);
  }

  async toggleMute(): Promise<boolean> {
    const next = !this.localMuted;
    await this.setMuted(next);
    return next;
  }

  setMonitorEnabled(enabled: boolean): void {
    setMonitorEnabledOp(this.asCtx(), enabled);
  }

  private clearRemoteVideo(): void {
    for (const entry of this.remoteVideoTracks.values()) {
      try {
        entry.track.detach();
      } catch {
        // Ignore detach errors on teardown.
      }
    }
    this.remoteVideoTracks.clear();
  }

  setCameraTrackFactory(
    factory: (options?: VideoCaptureOptions) => Promise<LocalVideoTrack>,
  ): void {
    this.cameraTrackFactory = factory;
  }

  getLocalVideoTrack(): LocalVideoTrack | null {
    return this.localVideoTrack;
  }

  attachLocalVideo(element: HTMLVideoElement | null): void {
    const track = this.localVideoTrack;
    if (!track) {
      return;
    }
    try {
      if (element) {
        track.attach(element);
      } else {
        track.detach();
      }
    } catch {
      // Ignore attach/detach errors in non-DOM test environments.
    }
  }

  attachRemoteVideo(identity: string, element: HTMLVideoElement | null): void {
    for (const entry of this.remoteVideoTracks.values()) {
      if (entry.identity !== identity) {
        continue;
      }
      try {
        if (element) {
          entry.track.attach(element);
        } else {
          entry.track.detach();
        }
      } catch {
        // Ignore attach/detach errors.
      }
      return;
    }
  }

  async setCameraEnabled(enabled: boolean): Promise<void> {
    await setCameraEnabledOp(this.asCtx(), enabled);
  }

  async stopCamera(): Promise<void> {
    await stopCameraOp(this.asCtx());
  }

  /** Adapts this controller to `@media/player-sdk`'s `LiveKitDriver` contract. */
  asLiveKitDriver(): LiveKitDriver {
    const self = this;
    return {
      get isConnected(): boolean {
        return self.status === 'connected';
      },
      get microphoneEnabled(): boolean {
        return self.publishingSource === 'microphone' && !self.localMuted;
      },
      get cameraEnabled(): boolean {
        return self.cameraEnabled;
      },
      get roomName(): string | null {
        return self.roomName || null;
      },
      connect: async () => {
        await self.connect();
      },
      disconnect: async () => {
        await self.disconnect();
      },
      setMicrophoneEnabled: async (enabled: boolean) => {
        await self.setMicrophoneEnabled(enabled);
      },
      setCameraEnabled: async (enabled: boolean) => {
        await self.setCameraEnabled(enabled);
      },
      releaseLocalTracks: async () => {
        await self.stopCamera();
        await stopMicrophoneOp(self.asCtx());
        await stopFileSourceOp(self.asCtx());
      },
    };
  }

  async disconnect(): Promise<void> {
    this.stopLevelPolling();
    this.stopStatsPolling();
    this.detachMediaDevicesListener();
    await this.stopCamera();
    await stopFileSourceOp(this.asCtx());
    await stopMicrophoneOp(this.asCtx());
    const room = this.room;
    this.room = null;
    this.connectPromise = null;
    this.clearRemoteAudio();
    this.clearRemoteVideo();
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
    this.canPlaybackAudio = true;
    this.resetRtcStats();
    this.status = 'disconnected';
    this.connectionState = String(ConnectionState.Disconnected);
    this.emit();
  }
}
