import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import {
  DEFAULT_RTC_SWITCH_TIMEOUT_MS,
  LiveKitRoomDriver,
  LiveRtcSessionController,
  MAX_COHOST_SEATS,
  MAX_RTC_SEATS,
  PK_AWAY_COLOR,
  PK_HOME_COLOR,
  RTC_PK_LAYER_CLASS,
  RTC_PK_Z_INDEX,
  RTC_SESSION_MODES,
  RtcSwitchError,
  UnifiedMediaPlayer,
  assertRtcSeatLimit,
  canAddRtcSeat,
  canTransitionRtcSessionMode,
  computePkProgress,
  createKernelAdapter,
  createLiveKitDriver,
  createRtcPkViewState,
  isRtcSwitchError,
  validateRtcSeatCount,
  validateRtcSeats,
} from '../src/index.ts';
import type {
  KernelAdapterFactory,
  KernelDriver,
  KernelSelection,
  LiveKitDriver,
  LiveKitDriverEventMap,
  LiveKitDriverEventName,
  LiveKitDriverEventListener,
  LiveKitLocalParticipantLike,
  LiveKitModuleLike,
  LiveKitParticipantInfo,
  LiveKitRoomLike,
  LiveKitTrackLike,
  RtcCdnPlayerLike,
  RtcSeat,
  RtcSessionMode,
  StreamSource,
  TimerScheduler,
} from '../src/index.ts';

function first<T>(items: readonly T[]): T {
  const value = items[0];
  if (value === undefined) {
    throw new Error('Expected at least one item');
  }
  return value;
}

function last<T>(items: readonly T[]): T {
  const value = items[items.length - 1];
  if (value === undefined) {
    throw new Error('Expected at least one item');
  }
  return value;
}

interface ScheduledTimer {
  id: number;
  at: number;
  handler: () => void;
  cleared: boolean;
}

class FakeScheduler implements TimerScheduler {
  now: number = 0;
  private nextId: number = 1;
  private timers: ScheduledTimer[] = [];

  setTimeout(handler: () => void, delayMs: number): unknown {
    const timer: ScheduledTimer = {
      id: this.nextId++,
      at: this.now + delayMs,
      handler,
      cleared: false,
    };
    this.timers.push(timer);
    return timer.id;
  }

  clearTimeout(handle: unknown): void {
    const timer = this.timers.find((candidate) => candidate.id === handle);
    if (timer) {
      timer.cleared = true;
    }
  }

  advance(ms: number): void {
    this.now += ms;
    let executed = true;
    while (executed) {
      executed = false;
      this.timers.sort((a, b) => a.at - b.at || a.id - b.id);
      const index = this.timers.findIndex(
        (candidate) => !candidate.cleared && candidate.at <= this.now,
      );
      if (index >= 0) {
        const timer = this.timers[index];
        this.timers.splice(index, 1);
        timer?.handler();
        executed = true;
      }
    }
    this.timers = this.timers.filter(
      (candidate) => !candidate.cleared && candidate.at > this.now,
    );
  }

  get pendingCount(): number {
    return this.timers.filter((candidate) => !candidate.cleared).length;
  }
}

class FakeCdnDriver implements KernelDriver {
  loads: StreamSource[] = [];
  playCalls: number = 0;
  pauseCalls: number = 0;
  destroyCalls: number = 0;
  loadError: unknown = null;
  playError: unknown = null;
  pauseError: unknown = null;

  async load(source: StreamSource, _route: KernelSelection): Promise<void> {
    this.loads.push(source);
    if (this.loadError !== null) {
      throw this.loadError;
    }
  }

  async play(): Promise<void> {
    this.playCalls += 1;
    if (this.playError !== null) {
      throw this.playError;
    }
  }

  async pause(): Promise<void> {
    this.pauseCalls += 1;
    if (this.pauseError !== null) {
      throw this.pauseError;
    }
  }

  destroy(): void {
    this.destroyCalls += 1;
  }

  getCurrentTime(): number {
    return 0;
  }

  getDuration(): number {
    return 60;
  }
}

class FakeLiveKitDriver implements LiveKitDriver {
  readonly clock: { time: number };
  connectCalls: Array<{ wsUrl: string; token: string }> = [];
  micCalls: boolean[] = [];
  cameraCalls: boolean[] = [];
  disconnectCalls: number = 0;
  releaseCalls: number = 0;
  participantsList: LiveKitParticipantInfo[] = [];
  connectImpl:
    | ((wsUrl: string, token: string) => Promise<void> | void)
    | null = null;
  micError: unknown = null;
  cameraError: unknown = null;
  disconnectError: unknown = null;
  private readonly listeners = new Map<
    LiveKitDriverEventName,
    Set<(payload: never) => void>
  >();

  constructor(clock: { time: number }) {
    this.clock = clock;
  }

  async connect(wsUrl: string, token: string): Promise<void> {
    this.connectCalls.push({ wsUrl, token });
    if (this.connectImpl) {
      await this.connectImpl(wsUrl, token);
    } else {
      this.clock.time += 120;
    }
  }

  async disconnect(): Promise<void> {
    this.disconnectCalls += 1;
    if (this.disconnectError !== null) {
      throw this.disconnectError;
    }
  }

  async releaseLocalTracks(): Promise<void> {
    this.releaseCalls += 1;
  }

  async setMicrophoneEnabled(enabled: boolean): Promise<void> {
    this.micCalls.push(enabled);
    if (this.micError !== null) {
      throw this.micError;
    }
  }

  async setCameraEnabled(enabled: boolean): Promise<void> {
    this.cameraCalls.push(enabled);
    if (this.cameraError !== null) {
      throw this.cameraError;
    }
  }

  getParticipants(): readonly LiveKitParticipantInfo[] {
    return this.participantsList;
  }

  on<K extends LiveKitDriverEventName>(
    event: K,
    listener: LiveKitDriverEventListener<K>,
  ): () => void {
    let set = this.listeners.get(event);
    if (!set) {
      set = new Set();
      this.listeners.set(event, set);
    }
    set.add(listener as (payload: never) => void);
    return () => this.off(event, listener);
  }

  off<K extends LiveKitDriverEventName>(
    event: K,
    listener: LiveKitDriverEventListener<K>,
  ): void {
    this.listeners.get(event)?.delete(listener as (payload: never) => void);
  }

  emit<K extends LiveKitDriverEventName>(
    event: K,
    payload: LiveKitDriverEventMap[K],
  ): void {
    for (const listener of [...(this.listeners.get(event) ?? [])]) {
      (listener as LiveKitDriverEventListener<K>)(payload);
    }
  }
}

class FakeTrack implements LiveKitTrackLike {
  kind: string;
  source?: string;
  stopCalls: number = 0;
  mediaStopCalls: number = 0;
  mediaStreamTrack = {
    stop: (): void => {
      this.mediaStopCalls += 1;
    },
  };

  constructor(kind: string, source?: string) {
    this.kind = kind;
    if (source !== undefined) {
      this.source = source;
    }
  }

  stop(): void {
    this.stopCalls += 1;
  }
}

class FakeLocalParticipant implements LiveKitLocalParticipantLike {
  identity: string = 'local-user';
  sid: string = 'local-sid';
  name: string = 'Local User';
  isLocal: boolean = true;
  isSpeaking: boolean = false;
  micTrack = new FakeTrack('audio', 'microphone');
  cameraTrack = new FakeTrack('video', 'camera');
  microphoneEnabledFlag: boolean = false;
  cameraEnabledFlag: boolean = false;
  microphoneCalls: boolean[] = [];
  cameraCalls: boolean[] = [];
  trackPublications = new Map<string, unknown>();
  audioTrackPublications = new Map<string, unknown>();
  videoTrackPublications = new Map<string, unknown>();

  async setMicrophoneEnabled(enabled: boolean): Promise<void> {
    this.microphoneCalls.push(enabled);
    this.microphoneEnabledFlag = enabled;
    if (enabled) {
      const publication = {
        kind: 'audio',
        source: 'microphone',
        track: this.micTrack,
      };
      this.trackPublications.set('mic-publication', publication);
      this.audioTrackPublications = new Map([['mic-publication', publication]]);
    } else {
      this.trackPublications.delete('mic-publication');
      this.audioTrackPublications = new Map();
    }
  }

  async setCameraEnabled(enabled: boolean): Promise<void> {
    this.cameraCalls.push(enabled);
    this.cameraEnabledFlag = enabled;
    if (enabled) {
      const publication = {
        kind: 'video',
        source: 'camera',
        track: this.cameraTrack,
      };
      this.trackPublications.set('camera-publication', publication);
      this.videoTrackPublications = new Map([
        ['camera-publication', publication],
      ]);
    } else {
      this.trackPublications.delete('camera-publication');
      this.videoTrackPublications = new Map();
    }
  }

  getTrackPublication(source: unknown): unknown {
    for (const publication of this.trackPublications.values()) {
      if (
        publication &&
        typeof publication === 'object' &&
        (publication as { source?: unknown }).source === source
      ) {
        return publication;
      }
    }
    return undefined;
  }
}

class FakeRoom implements LiveKitRoomLike {
  name: string = 'fake-room';
  localParticipant: FakeLocalParticipant = new FakeLocalParticipant();
  participants: Map<string, unknown> = new Map();
  connectCalls: Array<{ url: string; token: string }> = [];
  disconnectCalls: number = 0;
  connectImpl:
    | ((url: string, token: string) => Promise<void> | void)
    | null = null;
  private readonly listeners = new Map<
    string,
    Set<(...args: unknown[]) => void>
  >();

  connect(url: string, token: string): Promise<void> | void {
    this.connectCalls.push({ url, token });
    if (this.connectImpl) {
      return this.connectImpl(url, token);
    }
    return undefined;
  }

  disconnect(): Promise<void> | void {
    this.disconnectCalls += 1;
  }

  on(event: string, listener: (...args: unknown[]) => void): () => void {
    let set = this.listeners.get(event);
    if (!set) {
      set = new Set();
      this.listeners.set(event, set);
    }
    set.add(listener);
    return () => this.off(event, listener);
  }

  off(event: string, listener: (...args: unknown[]) => void): void {
    this.listeners.get(event)?.delete(listener);
  }

  emit(event: string, ...args: unknown[]): void {
    for (const listener of [...(this.listeners.get(event) ?? [])]) {
      listener(...args);
    }
  }

  addRemoteParticipant(
    identity: string,
    name?: string,
  ): Record<string, unknown> {
    const participant: Record<string, unknown> = {
      identity,
      isLocal: false,
      isSpeaking: false,
      trackPublications: new Map<string, unknown>(),
    };
    if (name !== undefined) {
      participant.name = name;
    }
    this.participants.set(identity, participant);
    return participant;
  }
}

function makeSource(overrides: Partial<StreamSource> = {}): StreamSource {
  return {
    id: 'live-1',
    url: 'https://cdn.example.com/live.flv',
    mode: 'live',
    format: 'flv',
    ...overrides,
  };
}

async function setupCdnPlayer(
  sourceOverrides: Partial<StreamSource> = {},
): Promise<{
  player: UnifiedMediaPlayer;
  drivers: FakeCdnDriver[];
  source: StreamSource;
}> {
  const drivers: FakeCdnDriver[] = [];
  const factory: KernelAdapterFactory = (kernel) => {
    const driver = new FakeCdnDriver();
    drivers.push(driver);
    return createKernelAdapter(kernel, { driver });
  };
  const player = new UnifiedMediaPlayer({
    platform: 'pc-chromium',
    adapterFactory: factory,
    createUI: false,
  });
  const source = makeSource(sourceOverrides);
  await player.load(source);
  await player.play();
  return { player, drivers, source };
}

async function flushAsync(): Promise<void> {
  await new Promise<void>((resolve) => {
    setImmediate(resolve);
  });
}

function createDeferred(): {
  promise: Promise<void>;
  resolve: () => void;
} {
  let resolveFn: (() => void) | null = null;
  const promise = new Promise<void>((resolve) => {
    resolveFn = resolve;
  });
  return {
    promise,
    resolve: () => {
      resolveFn?.();
    },
  };
}

function makeSeats(count: number): RtcSeat[] {
  const seats: RtcSeat[] = [];
  for (let index = 0; index < count; index += 1) {
    seats.push({
      identity: `user-${index}`,
      displayName: `User ${index}`,
      role: 'cohost',
    });
  }
  return seats;
}

describe('RTC session state machine and PK view helpers', () => {
  it('exposes the required states and validates transitions', () => {
    assert.deepEqual([...RTC_SESSION_MODES], [
      'cdn',
      'switching-to-rtc',
      'rtc',
      'switching-to-cdn',
      'destroyed',
    ]);
    assert.equal(canTransitionRtcSessionMode('cdn', 'switching-to-rtc'), true);
    assert.equal(canTransitionRtcSessionMode('cdn', 'rtc'), false);
    assert.equal(canTransitionRtcSessionMode('switching-to-rtc', 'rtc'), true);
    assert.equal(canTransitionRtcSessionMode('switching-to-rtc', 'cdn'), true);
    assert.equal(canTransitionRtcSessionMode('rtc', 'switching-to-cdn'), true);
    assert.equal(canTransitionRtcSessionMode('switching-to-cdn', 'cdn'), true);
    assert.equal(canTransitionRtcSessionMode('rtc', 'cdn'), false);
    assert.equal(canTransitionRtcSessionMode('cdn', 'destroyed'), true);
    assert.equal(canTransitionRtcSessionMode('destroyed', 'cdn'), false);
    assert.equal(canTransitionRtcSessionMode('cdn', 'cdn'), true);
  });

  it('computes PK progress with docs/07 colors and 50/50 tie fallback', () => {
    assert.equal(PK_HOME_COLOR, '#E11D48');
    assert.equal(PK_AWAY_COLOR, '#06B6D4');
    assert.equal(RTC_PK_Z_INDEX, 40);
    assert.equal(RTC_PK_LAYER_CLASS, 'z-40');

    const homeLeading = computePkProgress(60, 40);
    assert.equal(homeLeading.homePercent, 60);
    assert.equal(homeLeading.awayPercent, 40);
    assert.equal(homeLeading.homeColor, '#E11D48');
    assert.equal(homeLeading.awayColor, '#06B6D4');
    assert.equal(homeLeading.isTie, false);
    assert.equal(homeLeading.leader, 'home');
    assert.equal(
      homeLeading.homePercent + homeLeading.awayPercent,
      100,
    );

    const awayLeading = computePkProgress(30, 70);
    assert.equal(awayLeading.homePercent, 30);
    assert.equal(awayLeading.awayPercent, 70);
    assert.equal(awayLeading.leader, 'away');

    const fullHome = computePkProgress(100, 0);
    assert.equal(fullHome.homePercent, 100);
    assert.equal(fullHome.awayPercent, 0);
    assert.equal(fullHome.leader, 'home');

    const fullAway = computePkProgress(0, 25);
    assert.equal(fullAway.homePercent, 0);
    assert.equal(fullAway.awayPercent, 100);
    assert.equal(fullAway.leader, 'away');

    const symmetricTie = computePkProgress(12, 12);
    assert.equal(symmetricTie.homePercent, 50);
    assert.equal(symmetricTie.awayPercent, 50);
    assert.equal(symmetricTie.isTie, true);
    assert.equal(symmetricTie.leader, 'tie');

    const zeroTie = computePkProgress(0, 0);
    assert.equal(zeroTie.homePercent, 50);
    assert.equal(zeroTie.awayPercent, 50);
    assert.equal(zeroTie.isTie, true);

    const invalidTie = computePkProgress(-5, Number.NaN);
    assert.equal(invalidTie.homeScore, 0);
    assert.equal(invalidTie.awayScore, 0);
    assert.equal(invalidTie.homePercent, 50);
    assert.equal(invalidTie.awayPercent, 50);
    assert.equal(invalidTie.isTie, true);

    const rounded = computePkProgress(1, 2);
    assert.equal(rounded.homePercent, 33.33);
    assert.equal(rounded.awayPercent, 66.67);
    assert.equal(rounded.homePercent + rounded.awayPercent, 100);
  });

  it('enforces the maximum of 9 co-host seats', () => {
    assert.equal(MAX_RTC_SEATS, 9);
    assert.equal(MAX_COHOST_SEATS, 9);

    const nineSeats = makeSeats(9);
    const valid = validateRtcSeats(nineSeats);
    assert.equal(valid.valid, true);
    assert.equal(valid.seatCount, 9);
    assert.equal(valid.remaining, 0);
    assert.equal(validateRtcSeats(5).valid, true);
    assert.equal(validateRtcSeats(5).remaining, 4);

    const tooMany = validateRtcSeats(makeSeats(10));
    assert.equal(tooMany.valid, false);
    assert.equal(tooMany.code, 'RTC_SEAT_LIMIT_EXCEEDED');
    assert.equal(tooMany.maxSeats, 9);

    const invalid = validateRtcSeatCount(-1);
    assert.equal(invalid.valid, false);
    assert.equal(invalid.code, 'RTC_INVALID_SEAT_COUNT');

    assert.equal(canAddRtcSeat(8), true);
    assert.equal(canAddRtcSeat(9), false);
    assert.equal(canAddRtcSeat(8, 2), false);
    assert.equal(canAddRtcSeat(0, 9), true);
    assert.equal(canAddRtcSeat(0, 10), false);
    assert.equal(canAddRtcSeat(-1), false);

    assert.doesNotThrow(() => assertRtcSeatLimit(9));
    assert.throws(
      () => assertRtcSeatLimit(10),
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_SEAT_LIMIT_EXCEEDED',
    );
    assert.throws(
      () => assertRtcSeatLimit(-2),
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_INVALID_ARGUMENT',
    );
  });

  it('builds the z-40 PK / co-host view state with reduced-motion marker', () => {
    const view = createRtcPkViewState({
      homeScore: 30,
      awayScore: 70,
      homeName: '主播A',
      awayName: '主播B',
      countdownSeconds: 12.9,
      seats: makeSeats(3),
      reducedMotion: true,
    });
    assert.equal(view.zIndex, 40);
    assert.equal(view.cssClass, 'z-40');
    assert.equal(view.layer, 'effects');
    assert.equal(view.homeColor, '#E11D48');
    assert.equal(view.awayColor, '#06B6D4');
    assert.equal(view.homePercent, 30);
    assert.equal(view.awayPercent, 70);
    assert.equal(view.homeName, '主播A');
    assert.equal(view.awayName, '主播B');
    assert.equal(view.countdownSeconds, 12);
    assert.equal(view.seatCount, 3);
    assert.equal(view.maxSeats, 9);
    assert.equal(view.reducedMotion, true);
    assert.equal(view.animationsEnabled, false);
    assert.equal(view.dataAttributes['data-z-index'], '40');
    assert.equal(view.dataAttributes['data-layer'], 'z-40');
    assert.equal(
      view.dataAttributes['data-reduced-motion'],
      'true',
    );

    const mediaView = createRtcPkViewState({
      homeScore: 1,
      awayScore: 1,
      matchMedia: (query) => ({
        matches: query === '(prefers-reduced-motion: reduce)',
      }),
    });
    assert.equal(mediaView.reducedMotion, true);
    assert.equal(mediaView.animationsEnabled, false);
    assert.equal(mediaView.homePercent, 50);
    assert.equal(mediaView.awayPercent, 50);

    assert.throws(
      () =>
        createRtcPkViewState({
          homeScore: 1,
          awayScore: 2,
          seats: makeSeats(10),
        }),
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_SEAT_LIMIT_EXCEEDED',
    );
  });
});

describe('LiveKitRoomDriver default adapter', () => {
  it('connects, publishes local tracks, tracks participants and events', async () => {
    const room = new FakeRoom();
    const driver = createLiveKitDriver({ room });
    assert.ok(driver instanceof LiveKitRoomDriver);

    const events: string[] = [];
    const tracksSubscribed: LiveKitTrackLike[] = [];
    driver.on?.('connected', (payload) => {
      events.push(`connected:${payload.roomName ?? ''}`);
    });
    driver.on?.('participantconnected', (payload) => {
      events.push(`participant:${payload.identity}`);
    });
    driver.on?.('tracksubscribed', (payload) => {
      events.push(`track:${payload.participant.identity}`);
      tracksSubscribed.push(payload.track);
    });
    driver.on?.('disconnected', () => {
      events.push('disconnected');
    });

    await driver.connect('wss://rtc.example.com', 'jwt-token');
    assert.deepEqual(room.connectCalls, [
      { url: 'wss://rtc.example.com', token: 'jwt-token' },
    ]);
    assert.equal(driver.isConnected, true);
    assert.equal(driver.roomName, 'fake-room');

    const remote = room.addRemoteParticipant('remote-1', 'Remote');
    room.emit('participantConnected', remote);
    assert.ok(events.includes('participant:remote-1'));

    await driver.setMicrophoneEnabled(true);
    await driver.setCameraEnabled(true);
    assert.deepEqual(room.localParticipant.microphoneCalls, [true]);
    assert.deepEqual(room.localParticipant.cameraCalls, [true]);
    assert.equal(driver.microphoneEnabled, true);
    assert.equal(driver.cameraEnabled, true);

    const remoteTrack = new FakeTrack('video', 'camera');
    (remote.trackPublications as Map<string, unknown>).set('remote-pub', {
      kind: 'video',
      source: 'camera',
      track: remoteTrack,
    });
    room.emit(
      'trackSubscribed',
      remoteTrack,
      { kind: 'video', source: 'camera' },
      remote,
    );
    assert.deepEqual(tracksSubscribed, [remoteTrack]);
    assert.ok(events.includes('track:remote-1'));

    const participants = driver.getParticipants?.() ?? [];
    assert.equal(participants.length, 2);
    const localInfo = participants.find((item) => item.isLocal);
    assert.ok(localInfo);
    assert.equal(localInfo.identity, 'local-user');
    assert.equal(localInfo.audioTrack, room.localParticipant.micTrack);
    assert.equal(localInfo.videoTrack, room.localParticipant.cameraTrack);
    const remoteInfo = participants.find(
      (item) => item.identity === 'remote-1',
    );
    assert.ok(remoteInfo);
    assert.equal(remoteInfo.videoTrack, remoteTrack);
    assert.equal(remoteInfo.name, 'Remote');

    await driver.disconnect();
    assert.equal(room.disconnectCalls, 1);
    assert.equal(driver.isConnected, false);
    assert.ok(events.includes('disconnected'));
    assert.deepEqual(driver.getParticipants?.() ?? [], []);
    // Repeated disconnect is idempotent for the underlying room.
    await driver.disconnect();
    assert.equal(room.disconnectCalls, 1);
  });

  it('stops local audio/video tracks on mute and disconnect', async () => {
    const room = new FakeRoom();
    const driver = createLiveKitDriver({ room });
    await driver.connect('wss://rtc.example.com', 'jwt-token');
    await driver.setMicrophoneEnabled(true);
    await driver.setCameraEnabled(true);

    await driver.setMicrophoneEnabled(false);
    assert.equal(room.localParticipant.micTrack.stopCalls, 1);
    assert.equal(room.localParticipant.micTrack.mediaStopCalls, 1);
    assert.equal(driver.microphoneEnabled, false);
    assert.equal(room.localParticipant.cameraTrack.stopCalls, 0);

    await driver.setCameraEnabled(false);
    assert.equal(room.localParticipant.cameraTrack.stopCalls, 1);
    assert.equal(room.localParticipant.cameraTrack.mediaStopCalls, 1);
    assert.equal(driver.cameraEnabled, false);

    // Re-enable and verify disconnect stops both tracks exactly once.
    await driver.setMicrophoneEnabled(true);
    await driver.setCameraEnabled(true);
    // Use fresh driver/room to observe one clean stop per track reference.
    const room2 = new FakeRoom();
    const driver2 = new LiveKitRoomDriver({ room: room2 });
    await driver2.connect('wss://rtc.example.com', 'jwt-token');
    await driver2.setMicrophoneEnabled(true);
    await driver2.setCameraEnabled(true);
    await driver2.releaseLocalTracks();
    assert.equal(room2.localParticipant.micTrack.stopCalls, 1);
    assert.equal(room2.localParticipant.cameraTrack.stopCalls, 1);
    assert.equal(driver2.microphoneEnabled, false);
    assert.equal(driver2.cameraEnabled, false);
    await driver2.releaseLocalTracks();
    assert.equal(room2.localParticipant.micTrack.stopCalls, 1);
    assert.equal(room2.localParticipant.cameraTrack.stopCalls, 1);
    await driver2.disconnect();
    assert.equal(room2.disconnectCalls, 1);

    await driver.disconnect();
  });

  it('supports module, roomFactory and missing-config error paths', async () => {
    let constructed = 0;
    class ModuleRoom extends FakeRoom {
      constructor() {
        super();
        constructed += 1;
      }
    }
    const livekitModule: LiveKitModuleLike = {
      Room: ModuleRoom,
      RoomEvent: {
        Connected: 'connected',
        Disconnected: 'disconnected',
      },
      Track: {
        Source: {
          Microphone: 'microphone',
          Camera: 'camera',
        },
      },
    };
    const fromModule = createLiveKitDriver(livekitModule);
    assert.ok(fromModule instanceof LiveKitRoomDriver);
    assert.equal(constructed, 1);
    await fromModule.connect('wss://rtc.example.com', 'token');

    const factoryRoom = new FakeRoom();
    const fromFactory = createLiveKitDriver({
      roomFactory: () => factoryRoom,
    });
    assert.ok(fromFactory instanceof LiveKitRoomDriver);
    await fromFactory.connect('wss://rtc.example.com', 'token');
    assert.equal(factoryRoom.connectCalls.length, 1);

    assert.throws(
      () => createLiveKitDriver(),
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_DRIVER_NOT_CONFIGURED',
    );
    assert.throws(
      () => createLiveKitDriver({ room: { nope: true } }),
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_DRIVER_NOT_CONFIGURED',
    );
    assert.throws(
      () => new LiveKitRoomDriver({ roomFactory: () => ({}) }),
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_DRIVER_NOT_CONFIGURED',
    );
  });

  it('validates connect inputs and requires connection before publishing', async () => {
    const room = new FakeRoom();
    const driver = createLiveKitDriver({ room });
    await assert.rejects(
      async () => {
        await driver.connect('', 'token');
      },
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_INVALID_ARGUMENT',
    );
    await assert.rejects(
      async () => {
        await driver.connect('wss://rtc.example.com', '   ');
      },
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_INVALID_ARGUMENT',
    );
    await assert.rejects(
      async () => {
        await driver.setMicrophoneEnabled(true);
      },
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_DRIVER_NOT_CONNECTED',
    );
    await assert.rejects(
      async () => {
        await driver.setCameraEnabled(true);
      },
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_DRIVER_NOT_CONNECTED',
    );

    room.connectImpl = () => {
      throw new Error('signaling failed');
    };
    const errors: RtcSwitchError[] = [];
    driver.on?.('error', (error) => errors.push(error));
    await assert.rejects(
      async () => {
        await driver.connect('wss://rtc.example.com', 'token');
      },
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_CONNECT_FAILED',
    );
    assert.equal(errors.length, 1);
    assert.equal(driver.isConnected, false);
    await driver.disconnect();
    assert.equal(room.disconnectCalls, 1);
  });

  it('tracks participant speaking/leave and track unsubscription events', async () => {
    const room = new FakeRoom();
    const driver = new LiveKitRoomDriver({ room });
    await driver.connect('wss://rtc.example.com', 'token');

    const remote = room.addRemoteParticipant('remote-2', 'Remote 2');
    room.emit('participantConnected', remote);
    const track = new FakeTrack('audio', 'microphone');
    (remote.trackPublications as Map<string, unknown>).set('pub', {
      kind: 'audio',
      source: 'microphone',
      track,
    });
    room.emit('trackSubscribed', track, { kind: 'audio' }, remote);
    assert.equal(
      driver
        .getParticipants?.()
        .find((item) => item.identity === 'remote-2')?.audioTrack,
      track,
    );

    const speakingChanged: string[] = [];
    driver.on?.('activesspeakerschanged', (payload) => {
      for (const participant of payload.participants) {
        speakingChanged.push(participant.identity);
      }
    });
    remote.isSpeaking = true;
    room.emit('activeSpeakersChanged', [remote]);
    assert.deepEqual(speakingChanged, ['remote-2']);
    assert.equal(
      driver
        .getParticipants?.()
        .find((item) => item.identity === 'remote-2')?.isSpeaking,
      true,
    );

    (remote.trackPublications as Map<string, unknown>).delete('pub');
    room.emit('trackUnsubscribed', track, { kind: 'audio' }, remote);
    assert.equal(
      driver
        .getParticipants?.()
        .find((item) => item.identity === 'remote-2')?.audioTrack,
      null,
    );

    const left: string[] = [];
    driver.on?.('participantdisconnected', (payload) => {
      left.push(payload.identity);
    });
    room.participants.delete('remote-2');
    room.emit('participantDisconnected', remote);
    assert.deepEqual(left, ['remote-2']);
    assert.equal(
      driver.getParticipants?.().some((item) => item.identity === 'remote-2'),
      false,
    );

    await driver.disconnect();
  });
});

describe('LiveRtcSessionController', () => {
  it('switches CDN -> RTC -> CDN, preserving source and recording duration', async () => {
    const { player, drivers, source } = await setupCdnPlayer();
    const clock = { time: 0 };
    const scheduler = new FakeScheduler();
    const driver = new FakeLiveKitDriver(clock);
    const controller = new LiveRtcSessionController({
      player,
      driver,
      scheduler,
      now: () => clock.time,
    });

    const modes: RtcSessionMode[] = [];
    const switchCompletions: Array<{
      direction: 'to-rtc' | 'to-cdn';
      durationMs: number;
    }> = [];
    const errors: RtcSwitchError[] = [];
    controller.on('statechange', (payload) => modes.push(payload.mode));
    controller.on('switchcomplete', (payload) => {
      switchCompletions.push({
        direction: payload.direction,
        durationMs: payload.durationMs,
      });
    });
    controller.on('error', (error) => errors.push(error));

    // MUST NOT connect before the viewer is approved for co-hosting.
    assert.equal(controller.mode, 'cdn');
    assert.equal(driver.connectCalls.length, 0);
    assert.equal(player.state, 'playing');

    const rtcResult = await controller.switchToRtc({
      wsUrl: 'wss://rtc.example.com',
      token: 'room-token',
      roomName: 'room-1',
      enableAudio: true,
      enableVideo: true,
    });

    assert.equal(controller.mode, 'rtc');
    assert.equal(controller.roomName, 'room-1');
    assert.equal(controller.retainedSource, source);
    assert.equal(controller.audioEnabled, true);
    assert.equal(controller.videoEnabled, true);
    assert.equal(controller.microphoneEnabled, true);
    assert.equal(controller.cameraEnabled, true);
    assert.deepEqual(modes, ['switching-to-rtc', 'rtc']);
    assert.deepEqual(driver.connectCalls, [
      { wsUrl: 'wss://rtc.example.com', token: 'room-token' },
    ]);
    assert.deepEqual(driver.micCalls, [true]);
    assert.deepEqual(driver.cameraCalls, [true]);
    assert.equal(controller.lastSwitchDurationMs, 120);
    assert.equal(rtcResult.durationMs, 120);
    assert.equal(rtcResult.mode, 'rtc');
    assert.equal(rtcResult.lastSwitchDurationMs, 120);
    assert.deepEqual(switchCompletions, [
      { direction: 'to-rtc', durationMs: 120 },
    ]);
    assert.equal(errors.length, 0);

    // CDN player is paused and unloaded, its adapter destroyed.
    assert.equal(player.state, 'paused');
    assert.equal(first(drivers).pauseCalls >= 1, true);
    assert.equal(first(drivers).destroyCalls, 1);
    assert.equal(player.currentSource, source);

    // Mute/unmute control is delegated to the active driver.
    await controller.setMicrophoneEnabled(false);
    assert.deepEqual(driver.micCalls, [true, false]);
    assert.equal(controller.audioEnabled, false);
    await controller.setCameraEnabled(false);
    assert.deepEqual(driver.cameraCalls, [true, false]);
    assert.equal(controller.videoEnabled, false);

    const cdnResult = await controller.switchToCdn();
    assert.equal(controller.mode, 'cdn');
    assert.equal(controller.roomName, null);
    assert.equal(controller.audioEnabled, false);
    assert.equal(controller.videoEnabled, false);
    assert.equal(driver.releaseCalls, 1);
    assert.equal(driver.disconnectCalls, 1);
    assert.equal(cdnResult.mode, 'cdn');
    assert.equal(cdnResult.direction, 'to-cdn');

    assert.deepEqual(modes, [
      'switching-to-rtc',
      'rtc',
      'switching-to-cdn',
      'cdn',
    ]);
    assert.equal(player.state, 'playing');
    assert.equal(player.activeUrl, source.url);
    assert.equal(player.currentSource, source);
    assert.equal(drivers.length, 2);
    assert.equal(last(drivers).loads.length, 1);
    assert.equal(first(last(drivers).loads).url, source.url);
    assert.equal(last(drivers).playCalls, 1);
    assert.equal(controller.lastSwitchDurationMs, 120);
    assert.equal(switchCompletions.length, 2);
    assert.equal(last(switchCompletions).direction, 'to-cdn');
    assert.equal(errors.length, 0);
  });

  it('supports positional constructor, driverFactory lazy creation and disabled media flags', async () => {
    const { player, drivers } = await setupCdnPlayer();
    const clock = { time: 0 };
    const scheduler = new FakeScheduler();
    const driver = new FakeLiveKitDriver(clock);
    let created = 0;
    const controller = new LiveRtcSessionController(
      player as RtcCdnPlayerLike,
      {
        driverFactory: () => {
          created += 1;
          return driver;
        },
        scheduler,
        now: () => clock.time,
      },
    );
    assert.equal(created, 0);
    assert.equal(driver.connectCalls.length, 0);

    await controller.switchToRtc({
      wsUrl: 'wss://rtc.example.com',
      token: 'token',
      roomName: 'room-disabled-media',
      enableAudio: false,
      enableVideo: false,
    });
    assert.equal(created, 1);
    assert.deepEqual(driver.micCalls, [false]);
    assert.deepEqual(driver.cameraCalls, [false]);
    assert.equal(controller.audioEnabled, false);
    assert.equal(controller.videoEnabled, false);

    await controller.switchToCdn();
    assert.equal(player.state, 'playing');
    assert.equal(drivers.length, 2);
    assert.equal(last(drivers).playCalls, 1);
  });

  it('rolls back to CDN playback and emits a non-fatal error when connect fails', async () => {
    const { player, drivers, source } = await setupCdnPlayer();
    const clock = { time: 0 };
    const scheduler = new FakeScheduler();
    const driver = new FakeLiveKitDriver(clock);
    driver.connectImpl = () => {
      throw new Error('room access denied');
    };
    const controller = new LiveRtcSessionController(player, driver, {
      scheduler,
      now: () => clock.time,
    });
    const errors: RtcSwitchError[] = [];
    const modes: RtcSessionMode[] = [];
    controller.on('error', (error) => errors.push(error));
    controller.on('statechange', (payload) => modes.push(payload.mode));

    await assert.rejects(
      () =>
        controller.switchToRtc({
          wsUrl: 'wss://rtc.example.com',
          token: 'bad-token',
          roomName: 'room-fail',
        }),
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        isRtcSwitchError(error) &&
        error.code === 'RTC_CONNECT_FAILED' &&
        error.fatal === false &&
        error.rollbackFailed === false,
    );

    assert.equal(controller.mode, 'cdn');
    assert.deepEqual(modes, ['switching-to-rtc', 'cdn']);
    assert.equal(errors.length, 1);
    assert.equal(first(errors).code, 'RTC_CONNECT_FAILED');
    assert.equal(first(errors).fatal, false);
    assert.equal(first(errors).rollbackFailed, false);
    assert.equal(controller.lastSwitchDurationMs, null);
    assert.equal(controller.retainedSource, source);

    // The CDN player is restored and playing, preventing a black screen.
    assert.equal(player.state, 'playing');
    assert.equal(player.activeUrl, source.url);
    assert.equal(drivers.length, 2);
    assert.equal(first(drivers).destroyCalls, 1);
    assert.equal(last(drivers).loads.length, 1);
    assert.equal(last(drivers).playCalls, 1);
    assert.equal(driver.disconnectCalls >= 1, true);
    assert.equal(driver.releaseCalls >= 1, true);

    // Controller is usable again after rollback.
    driver.connectImpl = null;
    clock.time = 0;
    await controller.switchToRtc({
      wsUrl: 'wss://rtc.example.com',
      token: 'good-token',
      roomName: 'room-retry',
    });
    assert.equal(controller.mode, 'rtc');
    assert.equal(controller.roomName, 'room-retry');
    assert.equal(controller.lastSwitchDurationMs, 120);
  });

  it('times out after the default 1000ms, rolls back CDN and cleans up late connects', async () => {
    const { player, drivers, source } = await setupCdnPlayer();
    const clock = { time: 0 };
    const scheduler = new FakeScheduler();
    const driver = new FakeLiveKitDriver(clock);
    const connectGate = createDeferred();
    driver.connectImpl = () => connectGate.promise;
    const controller = new LiveRtcSessionController({
      player,
      driver,
      scheduler,
      now: () => clock.time,
    });
    const errors: RtcSwitchError[] = [];
    controller.on('error', (error) => errors.push(error));
    assert.equal(DEFAULT_RTC_SWITCH_TIMEOUT_MS, 1000);

    const promise = controller.switchToRtc({
      wsUrl: 'wss://rtc.example.com',
      token: 'token',
      roomName: 'room-timeout',
    });
    const expectation = assert.rejects(
      promise,
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_CONNECT_TIMEOUT' &&
        error.timeoutMs === 1000 &&
        error.fatal === false &&
        error.rollbackFailed === false,
    );

    await flushAsync();
    assert.equal(scheduler.pendingCount, 1);
    scheduler.advance(999);
    await flushAsync();
    assert.equal(controller.mode, 'switching-to-rtc');

    scheduler.advance(1);
    await expectation;
    assert.equal(scheduler.pendingCount, 0);
    assert.equal(controller.mode, 'cdn');
    assert.equal(errors.length, 1);
    assert.equal(first(errors).code, 'RTC_CONNECT_TIMEOUT');
    assert.equal(first(errors).timeoutMs, 1000);
    assert.equal(player.state, 'playing');
    assert.equal(player.activeUrl, source.url);
    assert.equal(drivers.length, 2);
    assert.equal(last(drivers).playCalls, 1);

    // If the underlying connect resolves late, it must be disconnected.
    const disconnectsBeforeLateResolve = driver.disconnectCalls;
    connectGate.resolve();
    await flushAsync();
    await flushAsync();
    assert.equal(driver.disconnectCalls > disconnectsBeforeLateResolve, true);
  });

  it('respects a custom timeoutMs on switchToRtc', async () => {
    const { player } = await setupCdnPlayer();
    const clock = { time: 0 };
    const scheduler = new FakeScheduler();
    const driver = new FakeLiveKitDriver(clock);
    driver.connectImpl = () => new Promise<void>(() => undefined);
    const controller = new LiveRtcSessionController({
      player,
      driver,
      scheduler,
      now: () => clock.time,
    });
    const errors: RtcSwitchError[] = [];
    controller.on('error', (error) => errors.push(error));

    const promise = controller.switchToRtc({
      wsUrl: 'wss://rtc.example.com',
      token: 'token',
      timeoutMs: 250,
    });
    const expectation = assert.rejects(
      promise,
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_CONNECT_TIMEOUT' &&
        error.timeoutMs === 250,
    );
    await flushAsync();
    assert.equal(scheduler.pendingCount, 1);
    scheduler.advance(250);
    await expectation;
    assert.equal(controller.mode, 'cdn');
    assert.equal(player.state, 'playing');
    assert.equal(first(errors).timeoutMs, 250);
  });

  it('reports RTC_CDN_RESTORE_FAILED without deadlocking when rollback load fails', async () => {
    const clock = { time: 0 };
    const scheduler = new FakeScheduler();
    const driver = new FakeLiveKitDriver(clock);
    // Fail the second CDN load (the rollback attempt).
    let attempts = 0;
    const factory: KernelAdapterFactory = (kernel) => {
      attempts += 1;
      const cdnDriver = new FakeCdnDriver();
      if (attempts === 2) {
        cdnDriver.loadError = new Error('CDN unavailable');
      }
      return createKernelAdapter(kernel, { driver: cdnDriver });
    };
    const freshPlayer = new UnifiedMediaPlayer({
      platform: 'pc-chromium',
      adapterFactory: factory,
      createUI: false,
    });
    const source = makeSource();
    await freshPlayer.load(source);
    await freshPlayer.play();

    driver.connectImpl = () => {
      throw new Error('connect failed');
    };
    const controller = new LiveRtcSessionController(freshPlayer, driver, {
      scheduler,
      now: () => clock.time,
    });
    const errors: RtcSwitchError[] = [];
    controller.on('error', (error) => errors.push(error));

    await assert.rejects(
      () =>
        controller.switchToRtc({
          wsUrl: 'wss://rtc.example.com',
          token: 'token',
        }),
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_CONNECT_FAILED' &&
        error.rollbackFailed === true,
    );
    assert.equal(controller.mode, 'cdn');
    assert.equal(errors.length, 1);
    assert.equal(first(errors).rollbackFailed, true);
    assert.equal(attempts, 2);
  });

  it('rejects invalid arguments and invalid state transitions without switching', async () => {
    const { player, drivers } = await setupCdnPlayer();
    const clock = { time: 0 };
    const scheduler = new FakeScheduler();
    const driver = new FakeLiveKitDriver(clock);
    const controller = new LiveRtcSessionController({
      player,
      driver,
      scheduler,
      now: () => clock.time,
    });

    await assert.rejects(
      () =>
        controller.switchToRtc({
          wsUrl: '   ',
          token: 'token',
        }),
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_INVALID_ARGUMENT',
    );
    await assert.rejects(
      () =>
        controller.switchToRtc({
          wsUrl: 'wss://rtc.example.com',
          token: '',
        }),
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_INVALID_ARGUMENT',
    );
    await assert.rejects(
      () =>
        controller.switchToRtc({
          wsUrl: 'wss://rtc.example.com',
          token: 'token',
          timeoutMs: -1,
        }),
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_INVALID_ARGUMENT',
    );
    assert.equal(controller.mode, 'cdn');
    assert.equal(driver.connectCalls.length, 0);
    assert.equal(player.state, 'playing');

    const noop = await controller.switchToCdn();
    assert.equal(noop.success, true);
    assert.equal(noop.mode, 'cdn');
    assert.equal(drivers.length, 1);

    await assert.rejects(
      async () => {
        await controller.setMicrophoneEnabled(true);
      },
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_INVALID_STATE',
    );
    await assert.rejects(
      async () => {
        await controller.setCameraEnabled(true);
      },
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_INVALID_STATE',
    );

    assert.throws(
      () =>
        new LiveRtcSessionController({
          driver,
        }),
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_INVALID_ARGUMENT',
    );
  });

  it('rejects concurrent switches while a transition is in flight', async () => {
    const { player } = await setupCdnPlayer();
    const clock = { time: 0 };
    const scheduler = new FakeScheduler();
    const driver = new FakeLiveKitDriver(clock);
    const connectGate = createDeferred();
    driver.connectImpl = () => connectGate.promise;
    const controller = new LiveRtcSessionController({
      player,
      driver,
      scheduler,
      now: () => clock.time,
    });

    const pending = controller.switchToRtc({
      wsUrl: 'wss://rtc.example.com',
      token: 'token',
    });
    await flushAsync();
    assert.equal(controller.mode, 'switching-to-rtc');
    await assert.rejects(
      () =>
        controller.switchToRtc({
          wsUrl: 'wss://rtc.example.com',
          token: 'other-token',
        }),
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_INVALID_STATE',
    );
    await assert.rejects(
      () => controller.switchToCdn(),
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_INVALID_STATE',
    );
    connectGate.resolve();
    await pending;
    assert.equal(controller.mode, 'rtc');
  });

  it('integrates with the default LiveKitRoomDriver and releases local tracks on switchToCdn', async () => {
    const { player, drivers, source } = await setupCdnPlayer();
    const room = new FakeRoom();
    const remote = room.addRemoteParticipant('remote-9', 'Remote 9');
    room.participants.set('remote-9', remote);
    const driver = createLiveKitDriver({ room });
    const clock = { time: 0 };
    const scheduler = new FakeScheduler();
    const controller = new LiveRtcSessionController({
      player,
      driver,
      scheduler,
      now: () => clock.time,
    });

    const participantEvents: string[] = [];
    controller.on('participantschange', (payload) => {
      for (const participant of payload.participants) {
        participantEvents.push(participant.identity);
      }
    });

    await controller.switchToRtc({
      wsUrl: 'wss://rtc.example.com',
      token: 'token',
      roomName: 'room-integrated',
      enableAudio: true,
      enableVideo: true,
    });
    assert.equal(controller.mode, 'rtc');
    assert.equal(room.connectCalls.length, 1);
    assert.deepEqual(room.localParticipant.microphoneCalls, [true]);
    assert.deepEqual(room.localParticipant.cameraCalls, [true]);
    assert.equal(
      controller.participants.some((item) => item.identity === 'local-user'),
      true,
    );
    assert.equal(
      controller.participants.some((item) => item.identity === 'remote-9'),
      true,
    );
    assert.ok(participantEvents.includes('local-user'));

    await controller.switchToCdn();
    assert.equal(controller.mode, 'cdn');
    assert.equal(room.disconnectCalls, 1);
    assert.equal(room.localParticipant.micTrack.stopCalls, 1);
    assert.equal(room.localParticipant.micTrack.mediaStopCalls, 1);
    assert.equal(room.localParticipant.cameraTrack.stopCalls, 1);
    assert.equal(room.localParticipant.cameraTrack.mediaStopCalls, 1);
    assert.equal(driver.isConnected, false);
    assert.equal(player.state, 'playing');
    assert.equal(player.activeUrl, source.url);
    assert.equal(drivers.length, 2);
    assert.deepEqual(controller.participants, []);
  });

  it('destroys the controller, disconnects the driver and rejects later calls', async () => {
    const { player } = await setupCdnPlayer();
    const clock = { time: 0 };
    const scheduler = new FakeScheduler();
    const driver = new FakeLiveKitDriver(clock);
    const controller = new LiveRtcSessionController({
      player,
      driver,
      scheduler,
      now: () => clock.time,
    });
    const modes: RtcSessionMode[] = [];
    let destroyEvents = 0;
    controller.on('statechange', (payload) => modes.push(payload.mode));
    controller.on('destroy', () => {
      destroyEvents += 1;
    });
    await controller.switchToRtc({
      wsUrl: 'wss://rtc.example.com',
      token: 'token',
      roomName: 'room-destroy',
    });

    await controller.destroy();
    assert.equal(controller.mode, 'destroyed');
    assert.equal(controller.isDestroyed, true);
    assert.equal(driver.releaseCalls, 1);
    assert.equal(driver.disconnectCalls, 1);
    assert.equal(destroyEvents, 1);
    assert.deepEqual(modes, [
      'switching-to-rtc',
      'rtc',
      'destroyed',
    ]);
    assert.equal(controller.participants.length, 0);

    await controller.destroy();
    assert.equal(driver.disconnectCalls, 1);

    await assert.rejects(
      async () => {
        await controller.switchToCdn();
      },
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_DESTROYED',
    );
    await assert.rejects(
      () =>
        controller.switchToRtc({
          wsUrl: 'wss://rtc.example.com',
          token: 'token',
        }),
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_DESTROYED',
    );
    await assert.rejects(
      async () => {
        await controller.setMicrophoneEnabled(true);
      },
      (error: unknown) =>
        error instanceof RtcSwitchError &&
        error.code === 'RTC_DESTROYED',
    );
  });

  it('surfaces driver errors while connected and supports driver participants events', async () => {
    const { player } = await setupCdnPlayer();
    const clock = { time: 0 };
    const scheduler = new FakeScheduler();
    const driver = new FakeLiveKitDriver(clock);
    const controller = new LiveRtcSessionController(player, driver, {
      scheduler,
      now: () => clock.time,
    });
    const errors: RtcSwitchError[] = [];
    const participantChanges: number[] = [];
    controller.on('error', (error) => errors.push(error));
    controller.on('participantschange', (payload) => {
      participantChanges.push(payload.participants.length);
    });

    await controller.switchToRtc({
      wsUrl: 'wss://rtc.example.com',
      token: 'token',
    });
    const error = new RtcSwitchError('remote track failed', {
      code: 'RTC_OPERATION_FAILED',
      fatal: false,
    });
    driver.emit('error', error);
    assert.deepEqual(errors, [error]);

    driver.participantsList = [
      {
        identity: 'remote-1',
        name: 'Remote',
        isLocal: false,
        isSpeaking: true,
        tracks: [],
      },
    ];
    driver.emit('participantschange', {
      participants: driver.participantsList,
    });
    assert.equal(controller.participants.length, 1);
    assert.equal(controller.participants[0]?.identity, 'remote-1');
    assert.ok(participantChanges.includes(1));

    // Errors received during switching are represented by the switch failure.
    const errorsBefore = errors.length;
    driver.participantsList = [];
    await controller.switchToCdn();
    assert.equal(errors.length, errorsBefore);
  });
});
