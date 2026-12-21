import { test } from 'node:test';
import assert from 'node:assert/strict';
import { ConnectionState, Track } from 'livekit-client';
import {
  LinkMicRtcController,
  createIdleLinkMicSnapshot,
  formatMicrophoneError,
  resolveLinkMicDisplayName,
  resolveLinkMicGuestId,
  resolveLinkMicGuestIdFromQuery,
  resolveLinkMicStorageKey,
} from '../lib/linkMicRtc.ts';

function installGlobal(name: string, value: unknown): () => void {
  const hadOwn = Object.prototype.hasOwnProperty.call(globalThis, name);
  const previous = hadOwn
    ? Object.getOwnPropertyDescriptor(globalThis, name)
    : undefined;
  Object.defineProperty(globalThis, name, {
    value,
    configurable: true,
    writable: true,
  });
  return () => {
    if (hadOwn && previous) {
      Object.defineProperty(globalThis, name, previous);
      return;
    }
    delete (globalThis as Record<string, unknown>)[name];
  };
}

interface MockMediaDevice {
  kind: string;
  deviceId: string;
  label: string;
}

function createMediaDevicesMock(initialDevices: MockMediaDevice[]) {
  let devices = initialDevices;
  const listeners = new Map<string, Set<() => void>>();
  const mediaDevices = {
    enumerateDevices: async () => devices.map((device) => ({ ...device })),
    getUserMedia: async () => ({}),
    addEventListener: (type: string, listener: () => void) => {
      const set = listeners.get(type) ?? new Set<() => void>();
      set.add(listener);
      listeners.set(type, set);
    },
    removeEventListener: (type: string, listener: () => void) => {
      listeners.get(type)?.delete(listener);
    },
  };
  return {
    mediaDevices,
    setDevices(next: MockMediaDevice[]) {
      devices = next;
    },
    dispatchDeviceChange() {
      for (const listener of Array.from(listeners.get('devicechange') ?? [])) {
        listener();
      }
    },
    listenerCount(type: string) {
      return listeners.get(type)?.size ?? 0;
    },
  };
}

function createWindowMock(
  mediaDevices: unknown,
  isSecureContext = true,
): Record<string, unknown> {
  return {
    isSecureContext,
    location: {
      protocol: 'http:',
      host: '127.0.0.1:5173',
      origin: 'http://127.0.0.1:5173',
      href: 'http://127.0.0.1:5173/live/room_1',
    },
    navigator: { mediaDevices },
    setInterval: () => 1,
    clearInterval: () => undefined,
  };
}

class FakeNode {
  connectedTo: unknown[] = [];
  disconnectCalls = 0;

  connect(destination: unknown): unknown {
    this.connectedTo.push(destination);
    return destination;
  }

  disconnect(): void {
    this.disconnectCalls += 1;
  }
}

class FakeAnalyserNode extends FakeNode {
  fftSize = 2048;
  samples: number[] = [];

  getFloatTimeDomainData(array: Float32Array): void {
    if (this.samples.length === 0) {
      array.fill(0);
      return;
    }
    for (let index = 0; index < array.length; index += 1) {
      array[index] = this.samples[index % this.samples.length] ?? 0;
    }
  }
}

class FakeGainNode extends FakeNode {
  gain = { value: 1 };
}

class FakeSourceNode extends FakeNode {}

class FakeAudioContext {
  destination = { id: 'destination' };
  state: AudioContextState = 'running';
  sources: FakeSourceNode[] = [];
  analysers: FakeAnalyserNode[] = [];
  gains: FakeGainNode[] = [];
  closed = false;

  createMediaStreamSource(_stream: MediaStream): MediaStreamAudioSourceNode {
    const source = new FakeSourceNode();
    this.sources.push(source);
    return source as unknown as MediaStreamAudioSourceNode;
  }

  createAnalyser(): AnalyserNode {
    const analyser = new FakeAnalyserNode();
    this.analysers.push(analyser);
    return analyser as unknown as AnalyserNode;
  }

  createGain(): GainNode {
    const gain = new FakeGainNode();
    this.gains.push(gain);
    return gain as unknown as GainNode;
  }

  resume(): Promise<void> {
    return Promise.resolve();
  }

  close(): Promise<void> {
    this.closed = true;
    return Promise.resolve();
  }
}

class FakeMediaStream {
  tracks: unknown[];

  constructor(tracks: unknown[] = []) {
    this.tracks = tracks;
  }

  getTracks(): MediaStreamTrack[] {
    return this.tracks as MediaStreamTrack[];
  }

  getAudioTracks(): MediaStreamTrack[] {
    return this.tracks as MediaStreamTrack[];
  }
}

function createFakeTrack(label = '', withRestart = true) {
  const state = {
    muted: false,
    stopped: false,
    underlyingStopped: false,
    muteCalls: 0,
    unmuteCalls: 0,
    stopCalls: 0,
    underlyingStopCalls: 0,
    restartCalls: [] as unknown[],
  };
  const mediaStreamTrack = {
    kind: 'audio',
    label,
    stop: () => {
      state.underlyingStopped = true;
      state.underlyingStopCalls += 1;
    },
  };
  const track: Record<string, unknown> = {
    mediaStreamTrack,
    mute: async () => {
      state.muted = true;
      state.muteCalls += 1;
    },
    unmute: async () => {
      state.muted = false;
      state.unmuteCalls += 1;
    },
    stop: () => {
      state.stopped = true;
      state.stopCalls += 1;
    },
  };
  if (withRestart) {
    track.restartTrack = async (options: unknown) => {
      state.restartCalls.push(options);
      mediaStreamTrack.label = 'restarted-mic';
    };
  }
  return { track, state, mediaStreamTrack };
}

function createFakeRoom(identity = 'guest', audioLevel = 0) {
  const localParticipant = {
    identity,
    audioLevel,
    isMicrophoneEnabled: false,
    audioTrackPublications: new Map<string, unknown>(),
    isSpeaking: false,
    publishTrack: async (track: unknown, options: unknown) => {
      room.published.push({ track, options });
      return {
        trackSid: 'track-sid-1',
        audioTrack: track,
        isMuted: false,
      };
    },
    unpublishTrack: async (track: unknown, stopOnUnpublish?: unknown) => {
      room.unpublished.push({ track, stopOnUnpublish });
    },
    setMicrophoneEnabled: async () => {
      localParticipant.isMicrophoneEnabled = false;
      return undefined;
    },
    getTrackPublication: () => undefined,
  };
  const room = {
    state: ConnectionState.Connected,
    remoteParticipants: new Map<string, unknown>(),
    localParticipant,
    published: [] as Array<{ track: unknown; options: unknown }>,
    unpublished: [] as Array<{ track: unknown; stopOnUnpublish: unknown }>,
    disconnectCalls: 0,
    on: () => undefined,
    removeAllListeners: () => undefined,
    disconnect: async () => {
      room.disconnectCalls += 1;
      room.state = ConnectionState.Disconnected;
    },
  };
  return room;
}

interface ControllerInternals {
  room: ReturnType<typeof createFakeRoom> | null;
  audioContext: FakeAudioContext | null;
  micState: {
    localTrack: Record<string, unknown>;
    mediaStream: FakeMediaStream;
    source: FakeSourceNode;
    analyser: FakeAnalyserNode;
    monitorGain: FakeGainNode;
    publication?: unknown;
    label: string;
  } | null;
  microphoneTrackFactory: (options: unknown) => Promise<unknown>;
  audioInputDevices: Array<{ deviceId: string; label: string }>;
  selectedDeviceId: string;
  monitorEnabled: boolean;
  localMuted: boolean;
}

test('idle snapshot exposes full microphone defaults and guest identity helpers', () => {
  const idle = createIdleLinkMicSnapshot('lk_demo');
  assert.deepEqual(idle.audioProcessing, {
    echoCancellation: true,
    noiseSuppression: true,
    autoGainControl: true,
  });
  assert.deepEqual(idle.audioInputDevices, []);
  assert.equal(idle.selectedDeviceId, '');
  assert.equal(idle.monitorEnabled, false);

  assert.equal(resolveLinkMicGuestId(undefined), 'guest');
  assert.equal(resolveLinkMicGuestId(''), 'guest');
  assert.equal(resolveLinkMicGuestId('guest'), 'guest');
  assert.equal(resolveLinkMicGuestId('guest_peer2'), 'guest_peer2');
  assert.equal(resolveLinkMicGuestId('guest_peer-a1'), 'guest_peer-a1');
  assert.equal(resolveLinkMicGuestId('guest_peer-a_1'), 'guest');
  assert.equal(resolveLinkMicGuestId('anchor_1'), 'guest');
  assert.equal(resolveLinkMicGuestId('admin'), 'guest');
  assert.equal(resolveLinkMicGuestId('guest_'), 'guest');
  assert.equal(resolveLinkMicGuestId(`guest_${'a'.repeat(33)}`), 'guest');
  assert.equal(resolveLinkMicGuestId('guest_bad space'), 'guest');

  assert.equal(resolveLinkMicGuestIdFromQuery('?micUid=guest_peer2'), 'guest_peer2');
  assert.equal(resolveLinkMicGuestIdFromQuery('?micUid=anchor_1'), 'guest');
  assert.equal(resolveLinkMicGuestIdFromQuery('?foo=bar'), 'guest');
  assert.equal(resolveLinkMicGuestIdFromQuery(''), 'guest');

  assert.equal(resolveLinkMicDisplayName('guest'), '夜航星');
  assert.equal(resolveLinkMicDisplayName('guest_peer2'), '夜航星 (guest_peer2)');
  assert.equal(resolveLinkMicDisplayName('anchor_1'), '夜航星');

  assert.equal(resolveLinkMicStorageKey('room_1', 'guest'), 'media_portal_linkmic:room_1');
  assert.equal(
    resolveLinkMicStorageKey('room_1', 'guest_peer2'),
    'media_portal_linkmic:room_1:guest_peer2',
  );
});

test('formatMicrophoneError produces explicit Chinese diagnostics for all failure classes', () => {
  const insecure = installGlobal(
    'window',
    createWindowMock(undefined, false),
  );
  try {
    assert.match(formatMicrophoneError(new Error('blocked')), /安全上下文/);
  } finally {
    insecure();
  }

  const unsupported = installGlobal(
    'window',
    createWindowMock(undefined, true),
  );
  try {
    assert.match(formatMicrophoneError(new Error('missing')), /getUserMedia/);
  } finally {
    unsupported();
  }

  const secure = installGlobal(
    'window',
    createWindowMock({ getUserMedia: async () => ({}) }, true),
  );
  try {
    assert.match(
      formatMicrophoneError({ name: 'NotAllowedError' }),
      /权限被拒绝/,
    );
    assert.match(
      formatMicrophoneError({ name: 'PermissionDeniedError' }),
      /权限被拒绝/,
    );
    assert.match(
      formatMicrophoneError({ name: 'NotFoundError' }),
      /未检测到可用麦克风/,
    );
    assert.match(
      formatMicrophoneError({ name: 'DevicesNotFoundError' }),
      /未检测到可用麦克风/,
    );
    assert.match(
      formatMicrophoneError({ name: 'NotReadableError' }),
      /占用或无法启动/,
    );
    assert.match(
      formatMicrophoneError({ name: 'TrackStartError' }),
      /占用或无法启动/,
    );
    assert.match(
      formatMicrophoneError({ name: 'OverconstrainedError' }),
      /采集参数约束/,
    );
    assert.match(
      formatMicrophoneError(new Error('custom boom')),
      /麦克风采集失败：custom boom/,
    );
  } finally {
    secure();
  }
});

test('refreshAudioInputDevices enumerates friendly placeholders, refreshes real labels and removes devicechange listener', async () => {
  const mediaMock = createMediaDevicesMock([
    { kind: 'audioinput', deviceId: 'mic-a', label: '' },
    { kind: 'audiooutput', deviceId: 'spk-a', label: '扬声器' },
    { kind: 'audioinput', deviceId: 'mic-b', label: '' },
  ]);
  const restoreWindow = installGlobal(
    'window',
    createWindowMock(mediaMock.mediaDevices),
  );
  try {
    const controller = new LinkMicRtcController({
      roomName: 'lk_devices',
      token: 'token',
    });
    await controller.refreshAudioInputDevices();
    let snapshot = controller.getSnapshot();
    assert.deepEqual(snapshot.audioInputDevices, [
      { deviceId: 'mic-a', label: '麦克风 1' },
      { deviceId: 'mic-b', label: '麦克风 2' },
    ]);
    assert.equal(mediaMock.listenerCount('devicechange'), 1);

    mediaMock.setDevices([
      { kind: 'audioinput', deviceId: 'mic-a', label: '内置阵列麦克风' },
      { kind: 'audioinput', deviceId: 'mic-b', label: 'USB 麦克风' },
    ]);
    mediaMock.dispatchDeviceChange();
    await controller.refreshAudioInputDevices();
    snapshot = controller.getSnapshot();
    assert.deepEqual(snapshot.audioInputDevices, [
      { deviceId: 'mic-a', label: '内置阵列麦克风' },
      { deviceId: 'mic-b', label: 'USB 麦克风' },
    ]);

    await controller.selectAudioInputDevice('mic-b');
    snapshot = controller.getSnapshot();
    assert.equal(snapshot.selectedDeviceId, 'mic-b');
    await controller.setAudioProcessing({ noiseSuppression: false });
    snapshot = controller.getSnapshot();
    assert.equal(snapshot.audioProcessing.noiseSuppression, false);
    assert.equal(snapshot.audioProcessing.echoCancellation, true);
    assert.equal(snapshot.audioProcessing.autoGainControl, true);

    await controller.disconnect();
    assert.equal(mediaMock.listenerCount('devicechange'), 0);
  } finally {
    restoreWindow();
  }
});

test('microphone capture applies 3A, analyser level, anti-feedback monitor, mute and full hardware release', async () => {
  const mediaMock = createMediaDevicesMock([
    { kind: 'audioinput', deviceId: 'mic-1', label: '内置麦克风' },
    { kind: 'audioinput', deviceId: 'mic-2', label: '外接麦克风' },
  ]);
  const restoreWindow = installGlobal(
    'window',
    createWindowMock(mediaMock.mediaDevices),
  );
  const restoreAudioContext = installGlobal('AudioContext', FakeAudioContext);
  const restoreMediaStream = installGlobal('MediaStream', FakeMediaStream);
  try {
    const controller = new LinkMicRtcController({
      roomName: 'lk_mic',
      token: 'token',
    });
    await controller.refreshAudioInputDevices();
    const internals = controller as unknown as ControllerInternals;
    const room = createFakeRoom();
    internals.room = room;
    const fakeTrack = createFakeTrack('');
    const capturedOptions: unknown[] = [];
    internals.microphoneTrackFactory = async (options: unknown) => {
      capturedOptions.push(options);
      return fakeTrack.track;
    };

    await controller.setMicrophoneEnabled(true);
    assert.equal(capturedOptions.length, 1);
    const captureOptions = capturedOptions[0] as Record<string, unknown>;
    assert.equal(captureOptions.deviceId, undefined);
    assert.equal(captureOptions.echoCancellation, true);
    assert.equal(captureOptions.noiseSuppression, true);
    assert.equal(captureOptions.autoGainControl, true);

    assert.equal(room.published.length, 1);
    const publishOptions = room.published[0]?.options as {
      name: string;
      source: string;
    };
    assert.equal(publishOptions.name, '麦克风');
    assert.equal(publishOptions.source, Track.Source.Microphone);

    const audioContext = internals.audioContext;
    assert.ok(audioContext);
    assert.equal(audioContext.analysers.length, 1);
    const analyser = audioContext.analysers[0];
    const monitorGain = audioContext.gains[0];
    const sourceNode = audioContext.sources[0];
    assert.ok(analyser);
    assert.ok(monitorGain);
    assert.ok(sourceNode);
    assert.equal(analyser.fftSize, 256);
    assert.equal(monitorGain.gain.value, 0.85);
    assert.equal(monitorGain.connectedTo.length, 0);
    assert.equal(sourceNode.connectedTo.length, 2);
    assert.equal(sourceNode.connectedTo[0], analyser);
    assert.equal(sourceNode.connectedTo[1], monitorGain);

    let snapshot = controller.getSnapshot();
    assert.equal(snapshot.publishingSource, 'microphone');
    assert.equal(snapshot.publishingLabel, '麦克风');
    assert.equal(snapshot.monitorEnabled, false);
    assert.equal(snapshot.localMuted, false);
    assert.equal(snapshot.audioInputDevices.length, 2);
    assert.equal(snapshot.selectedDeviceId, '');

    analyser.samples = [0.5, -0.5, 0.5, -0.5];
    snapshot = controller.getSnapshot();
    assert.ok(snapshot.localLevel > 0 && snapshot.localLevel <= 100);
    assert.equal(snapshot.localLevel, 50);

    controller.setMonitorEnabled(true);
    snapshot = controller.getSnapshot();
    assert.equal(snapshot.monitorEnabled, true);
    assert.equal(monitorGain.gain.value, 0.85);
    assert.ok(monitorGain.connectedTo.includes(audioContext.destination));

    controller.setMonitorEnabled(false);
    assert.equal(controller.getSnapshot().monitorEnabled, false);
    assert.ok(monitorGain.disconnectCalls > 0);

    controller.setMonitorEnabled(true);
    await controller.setMuted(true);
    snapshot = controller.getSnapshot();
    assert.equal(snapshot.localMuted, true);
    assert.equal(snapshot.localLevel, 0);
    assert.equal(monitorGain.gain.value, 0);
    assert.equal(fakeTrack.state.muteCalls, 1);
    await controller.setMuted(false);
    snapshot = controller.getSnapshot();
    assert.equal(snapshot.localMuted, false);
    assert.equal(monitorGain.gain.value, 0.85);
    assert.equal(fakeTrack.state.unmuteCalls, 1);

    // Hot-switch device and 3A settings while capturing: restart track and
    // reconnect the analyser + monitor graph with the updated options.
    controller.setMonitorEnabled(true);
    await controller.selectAudioInputDevice('mic-2');
    assert.equal(fakeTrack.state.restartCalls.length, 1);
    const switchOptions = fakeTrack.state.restartCalls[0] as Record<string, unknown>;
    assert.equal(switchOptions.deviceId, 'mic-2');
    assert.equal(switchOptions.echoCancellation, true);
    assert.equal(switchOptions.noiseSuppression, true);
    assert.equal(switchOptions.autoGainControl, true);
    snapshot = controller.getSnapshot();
    assert.equal(snapshot.selectedDeviceId, 'mic-2');
    assert.equal(audioContext.analysers.length, 2);
    assert.equal(audioContext.analysers[1]?.fftSize, 256);
    const switchedGain = audioContext.gains[1];
    assert.ok(switchedGain);
    assert.equal(switchedGain.gain.value, 0.85);
    assert.ok(switchedGain.connectedTo.includes(audioContext.destination));
    assert.ok(analyser.disconnectCalls > 0);
    assert.ok(monitorGain.disconnectCalls > 0);

    await controller.setAudioProcessing({
      echoCancellation: false,
      noiseSuppression: false,
    });
    assert.equal(fakeTrack.state.restartCalls.length, 2);
    const processingOptions = fakeTrack.state.restartCalls[1] as Record<string, unknown>;
    assert.equal(processingOptions.deviceId, 'mic-2');
    assert.equal(processingOptions.echoCancellation, false);
    assert.equal(processingOptions.noiseSuppression, false);
    assert.equal(processingOptions.autoGainControl, true);
    snapshot = controller.getSnapshot();
    assert.deepEqual(snapshot.audioProcessing, {
      echoCancellation: false,
      noiseSuppression: false,
      autoGainControl: true,
    });

    await controller.setMicrophoneEnabled(false);
    assert.equal(room.unpublished.length, 1);
    assert.equal(room.unpublished[0]?.track, fakeTrack.track);
    assert.equal(room.unpublished[0]?.stopOnUnpublish, true);
    assert.equal(fakeTrack.state.stopped, true);
    assert.equal(fakeTrack.state.underlyingStopped, true);
    assert.ok(fakeTrack.state.underlyingStopCalls > 0);
    assert.equal(sourceNode.disconnectCalls > 0, true);
    assert.equal(controller.getSnapshot().publishingSource, 'none');
    assert.equal(room.state, ConnectionState.Connected);

    await controller.disconnect();
    assert.equal(room.disconnectCalls, 1);
    assert.equal(mediaMock.listenerCount('devicechange'), 0);
  } finally {
    restoreWindow();
    restoreAudioContext();
    restoreMediaStream();
  }
});

test('microphone local level falls back to participant level when analyser has no samples', async () => {
  const controller = new LinkMicRtcController({
    roomName: 'lk_level',
    token: 'token',
  });
  const internals = controller as unknown as ControllerInternals;
  const room = createFakeRoom('guest', 0.42);
  internals.room = room;
  const analyser = new FakeAnalyserNode();
  const micState = {
    localTrack: createFakeTrack('').track,
    mediaStream: new FakeMediaStream(),
    source: new FakeSourceNode(),
    analyser,
    monitorGain: new FakeGainNode(),
    label: '麦克风',
  };
  internals.micState = micState;
  let snapshot = controller.getSnapshot();
  assert.equal(snapshot.localLevel, 42);

  analyser.samples = [0, 0, 0, 0];
  snapshot = controller.getSnapshot();
  assert.equal(snapshot.localLevel, 42);

  analyser.samples = [1, 1, 1, 1];
  snapshot = controller.getSnapshot();
  assert.equal(snapshot.localLevel, 100);

  await controller.setMuted(true);
  snapshot = controller.getSnapshot();
  assert.equal(snapshot.localLevel, 0);
});
