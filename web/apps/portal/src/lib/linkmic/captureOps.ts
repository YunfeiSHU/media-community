/**
 * Local microphone 3A capture, one-shot audio file publishing, ear-return
 * monitoring, mute control and camera track lifecycle operations
 * (extracted from `linkMicRtc.ts` in REQ-12.3).
 */

import { ConnectionState, LocalAudioTrack, Track, VideoPresets } from 'livekit-client';
import type { AudioCaptureOptions } from 'livekit-client';
import {
  FILE_MONITOR_GAIN,
  MICROPHONE_MONITOR_GAIN,
  ensureMicrophoneAvailable,
  formatMicrophoneError,
  type LinkMicControllerContext,
  type PublishedFileState,
  type PublishedMicrophoneState,
} from './helpers.ts';

function selectedDeviceLabel(ctx: LinkMicControllerContext): string {
  if (ctx.selectedDeviceId === '') {
    return '';
  }
  const selected = ctx.audioInputDevices.find(
    (device) => device.deviceId === ctx.selectedDeviceId,
  );
  return selected?.label.trim() ?? '';
}

function buildAudioCaptureOptions(
  ctx: LinkMicControllerContext,
): AudioCaptureOptions {
  return {
    deviceId: ctx.selectedDeviceId || undefined,
    echoCancellation: ctx.audioProcessing.echoCancellation,
    noiseSuppression: ctx.audioProcessing.noiseSuppression,
    autoGainControl: ctx.audioProcessing.autoGainControl,
  };
}

function createMicrophoneAudioGraph(
  ctx: LinkMicControllerContext,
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
  monitorGain.gain.value = ctx.localMuted ? 0 : MICROPHONE_MONITOR_GAIN;
  source.connect(analyser);
  source.connect(monitorGain);
  return { mediaStream, source, analyser, monitorGain };
}

function cleanupMicrophoneNodes(state: PublishedMicrophoneState): void {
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

function stopLocalTrack(localTrack: LocalAudioTrack): void {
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

function cleanupFileNodes(state: PublishedFileState): void {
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

export async function stopFileSourceOp(ctx: LinkMicControllerContext): Promise<void> {
  const state = ctx.fileState;
  if (!state) {
    return;
  }
  ctx.fileState = null;
  const room = ctx.room;
  if (room && room.state === ConnectionState.Connected && state.publication) {
    try {
      await room.localParticipant.unpublishTrack(state.localTrack, true);
    } catch {
      // Ignore unpublish errors while stopping.
    }
  }
  cleanupFileNodes(state);
  stopLocalTrack(state.localTrack);
  if (ctx.publishingSource === 'file') {
    ctx.publishingSource = 'none';
    ctx.publishingLabel = '';
    ctx.emit();
  }
}

export async function stopMicrophoneOp(ctx: LinkMicControllerContext): Promise<void> {
  const state = ctx.micState;
  ctx.micState = null;
  const room = ctx.room;
  if (state) {
    if (room && room.state === ConnectionState.Connected) {
      try {
        await room.localParticipant.unpublishTrack(state.localTrack, true);
      } catch {
        // Ignore unpublish errors while stopping.
      }
    }
    cleanupMicrophoneNodes(state);
    stopLocalTrack(state.localTrack);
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
  ctx.micPublication = null;
  if (ctx.publishingSource === 'microphone') {
    ctx.publishingSource = 'none';
    ctx.publishingLabel = '';
    ctx.localMuted = false;
    ctx.emit();
  }
}

export async function startMicrophoneCaptureOp(
  ctx: LinkMicControllerContext,
): Promise<void> {
  const room = ctx.room;
  if (!room || room.state !== ConnectionState.Connected) {
    throw new Error('LiveKit 语音尚未连接');
  }
  await stopFileSourceOp(ctx);
  ensureMicrophoneAvailable();
  const audioContext = ctx.ensureAudioContext();
  if (audioContext.state === 'suspended') {
    try {
      await audioContext.resume();
    } catch {
      // Resume errors are non-fatal; publishing can proceed.
    }
  }
  let localTrack: LocalAudioTrack;
  try {
    localTrack = await ctx.microphoneTrackFactory(buildAudioCaptureOptions(ctx));
  } catch (error) {
    throw new Error(formatMicrophoneError(error));
  }
  const graph = createMicrophoneAudioGraph(ctx, localTrack, audioContext);
  const deviceLabel = selectedDeviceLabel(ctx);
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
  ctx.micState = state;
  try {
    const publication = await room.localParticipant.publishTrack(localTrack, {
      name: label,
      source: Track.Source.Microphone,
    });
    if (ctx.micState !== state) {
      try {
        await room.localParticipant.unpublishTrack(localTrack, true);
      } catch {
        // Ignore late unpublish errors.
      }
      cleanupMicrophoneNodes(state);
      stopLocalTrack(localTrack);
      return;
    }
    state.publication = publication;
    ctx.micPublication = publication;
    ctx.publishingSource = 'microphone';
    ctx.publishingLabel = label;
    ctx.localMuted = false;
    if (ctx.monitorEnabled) {
      try {
        state.monitorGain.gain.value = MICROPHONE_MONITOR_GAIN;
        state.monitorGain.connect(audioContext.destination);
      } catch {
        // Ignore connect errors if the audio context is closing.
      }
    }
    await ctx.refreshAudioInputDevices();
    ctx.emit();
  } catch (error) {
    if (ctx.micState === state) {
      ctx.micState = null;
    }
    cleanupMicrophoneNodes(state);
    stopLocalTrack(localTrack);
    throw new Error(formatMicrophoneError(error));
  }
}

async function replaceMicrophoneTrackOp(
  ctx: LinkMicControllerContext,
  previous: PublishedMicrophoneState,
  captureOptions: AudioCaptureOptions,
): Promise<void> {
  const room = ctx.room;
  if (!room || room.state !== ConnectionState.Connected) {
    return;
  }
  const audioContext = ctx.ensureAudioContext();
  const wasMuted = ctx.localMuted;
  const keepMonitor = ctx.monitorEnabled;
  let nextTrack: LocalAudioTrack;
  try {
    nextTrack = await ctx.microphoneTrackFactory(captureOptions);
  } catch (error) {
    throw new Error(formatMicrophoneError(error));
  }
  if (ctx.micState !== previous) {
    stopLocalTrack(nextTrack);
    return;
  }
  try {
    await room.localParticipant.unpublishTrack(previous.localTrack, true);
  } catch {
    // Ignore unpublish errors while replacing the capture track.
  }
  cleanupMicrophoneNodes(previous);
  stopLocalTrack(previous.localTrack);
  const graph = createMicrophoneAudioGraph(ctx, nextTrack, audioContext);
  const deviceLabel = selectedDeviceLabel(ctx);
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
  ctx.micState = nextState;
  try {
    const publication = await room.localParticipant.publishTrack(nextTrack, {
      name: label,
      source: Track.Source.Microphone,
    });
    if (ctx.micState !== nextState) {
      try {
        await room.localParticipant.unpublishTrack(nextTrack, true);
      } catch {
        // Ignore late unpublish errors.
      }
      cleanupMicrophoneNodes(nextState);
      stopLocalTrack(nextTrack);
      return;
    }
    nextState.publication = publication;
    ctx.micPublication = publication;
    ctx.publishingSource = 'microphone';
    ctx.publishingLabel = label;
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
    await ctx.refreshAudioInputDevices();
    ctx.emit();
  } catch (error) {
    if (ctx.micState === nextState) {
      ctx.micState = null;
    }
    cleanupMicrophoneNodes(nextState);
    stopLocalTrack(nextTrack);
    throw new Error(formatMicrophoneError(error));
  }
}

export async function rebuildMicrophoneCaptureOp(
  ctx: LinkMicControllerContext,
): Promise<void> {
  const state = ctx.micState;
  if (!state) {
    return;
  }
  const room = ctx.room;
  if (!room || room.state !== ConnectionState.Connected) {
    return;
  }
  const audioContext = ctx.ensureAudioContext();
  const captureOptions = buildAudioCaptureOptions(ctx);
  const wasMuted = ctx.localMuted;
  const keepMonitor = ctx.monitorEnabled;
  if (typeof state.localTrack.restartTrack === 'function') {
    try {
      await state.localTrack.restartTrack(captureOptions);
    } catch (error) {
      throw new Error(formatMicrophoneError(error));
    }
    if (ctx.micState !== state) {
      return;
    }
    cleanupMicrophoneNodes(state);
    const graph = createMicrophoneAudioGraph(ctx, state.localTrack, audioContext);
    state.mediaStream = graph.mediaStream;
    state.source = graph.source;
    state.analyser = graph.analyser;
    state.monitorGain = graph.monitorGain;
    const deviceLabel = selectedDeviceLabel(ctx);
    const trackLabel =
      typeof state.localTrack.mediaStreamTrack?.label === 'string'
        ? state.localTrack.mediaStreamTrack.label.trim()
        : '';
    state.label = deviceLabel || trackLabel || '麦克风';
    ctx.publishingLabel = state.label;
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
    await ctx.refreshAudioInputDevices();
    ctx.emit();
    return;
  }
  await replaceMicrophoneTrackOp(ctx, state, captureOptions);
}

export async function publishAudioFileOp(
  ctx: LinkMicControllerContext,
  file: File | Blob,
  label?: string,
): Promise<void> {
  if (!file) {
    throw new Error('未选择语音文件');
  }
  await ctx.ensureConnected();
  const room = ctx.room;
  if (!room || room.state !== ConnectionState.Connected) {
    throw new Error('LiveKit 语音尚未连接');
  }
  await stopFileSourceOp(ctx);
  if (ctx.publishingSource === 'microphone' || room.localParticipant.isMicrophoneEnabled) {
    await stopMicrophoneOp(ctx);
  }
  const audioContext = ctx.ensureAudioContext();
  try {
    await audioContext.resume();
  } catch {
    // Resume errors are non-fatal; decodeAudioData still works.
  }
  const arrayBuffer = await file.arrayBuffer();
  const decoded = await audioContext.decodeAudioData(arrayBuffer.slice(0));
  const source = audioContext.createBufferSource();
  source.buffer = decoded;
  source.loop = false;
  const destination = audioContext.createMediaStreamDestination();
  const monitorGain = audioContext.createGain();
  monitorGain.gain.value = FILE_MONITOR_GAIN;
  if (!ctx.monitorPreferenceTouched) {
    ctx.monitorEnabled = true;
  }
  source.connect(destination);
  source.connect(monitorGain);
  if (ctx.monitorEnabled) {
    monitorGain.connect(audioContext.destination);
  }
  const streamTrack = destination.stream.getAudioTracks()[0];
  if (!streamTrack) {
    cleanupFileNodes({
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
  ctx.fileState = state;
  source.onended = () => {
    if (ctx.fileState !== state) {
      return;
    }
    void stopFileSourceOp(ctx);
  };
  try {
    const publication = await room.localParticipant.publishTrack(localTrack, {
      name: resolvedLabel,
      source: Track.Source.Microphone,
    });
    if (ctx.fileState !== state) {
      try {
        await room.localParticipant.unpublishTrack(localTrack, true);
      } catch {
        // Ignore late unpublish errors.
      }
      cleanupFileNodes(state);
      return;
    }
    state.publication = publication;
  } catch (error) {
    if (ctx.fileState === state) {
      ctx.fileState = null;
    }
    cleanupFileNodes(state);
    try {
      localTrack.stop();
    } catch {
      // Ignore stop errors.
    }
    throw error;
  }
  try {
    await audioContext.resume();
    source.start(0);
  } catch {
    // Keep publication alive only if source started.
  }
  ctx.publishingSource = 'file';
  ctx.publishingLabel = resolvedLabel;
  ctx.localMuted = false;
  ctx.emit();
}

export async function publishAudioUrlOp(
  ctx: LinkMicControllerContext,
  url: string,
  label?: string,
): Promise<void> {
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
  await publishAudioFileOp(ctx, file, guessedName);
}

export async function setMutedOp(
  ctx: LinkMicControllerContext,
  muted: boolean,
): Promise<void> {
  const nextMuted = muted === true;
  const room = ctx.room;
  const fileTrack = ctx.fileState?.localTrack ?? null;
  let micTrack: LocalAudioTrack | null = null;
  if (ctx.micState) {
    micTrack = ctx.micState.localTrack;
  } else {
    const candidate =
      ctx.micPublication?.audioTrack ??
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
      // Keep UI state in sync if mute races teardown.
    }
  }
  if (ctx.fileState) {
    ctx.fileState.monitorGain.gain.value = nextMuted ? 0 : FILE_MONITOR_GAIN;
  }
  if (ctx.micState) {
    ctx.micState.monitorGain.gain.value = nextMuted ? 0 : MICROPHONE_MONITOR_GAIN;
  }
  ctx.localMuted = nextMuted;
  ctx.emit();
}

export function setMonitorEnabledOp(
  ctx: LinkMicControllerContext,
  enabled: boolean,
): void {
  ctx.monitorPreferenceTouched = true;
  ctx.monitorEnabled = enabled === true;
  const audioContext = ctx.audioContext;
  const fileState = ctx.fileState;
  if (fileState && audioContext) {
    try {
      fileState.monitorGain.disconnect();
    } catch {
      // Ignore disconnect errors.
    }
    if (ctx.monitorEnabled) {
      try {
        fileState.monitorGain.gain.value = ctx.localMuted ? 0 : FILE_MONITOR_GAIN;
        fileState.monitorGain.connect(audioContext.destination);
      } catch {
        // Ignore connect errors if audio context is closed.
      }
    }
  }
  const micState = ctx.micState;
  if (micState && audioContext) {
    try {
      micState.monitorGain.disconnect();
    } catch {
      // Ignore disconnect errors.
    }
    if (ctx.monitorEnabled) {
      try {
        micState.monitorGain.gain.value = ctx.localMuted
          ? 0
          : MICROPHONE_MONITOR_GAIN;
        micState.monitorGain.connect(audioContext.destination);
      } catch {
        // Ignore connect errors if audio context is closed.
      }
    }
  }
  ctx.emit();
}

export async function setCameraEnabledOp(
  ctx: LinkMicControllerContext,
  enabled: boolean,
): Promise<void> {
  if (!enabled) {
    await stopCameraOp(ctx);
    return;
  }
  await ctx.ensureConnected();
  const room = ctx.room;
  if (!room || room.state !== ConnectionState.Connected) {
    throw new Error('LiveKit 房间尚未连接');
  }
  if (ctx.localVideoTrack && ctx.cameraEnabled) {
    ctx.emit();
    return;
  }
  const track = await ctx.cameraTrackFactory({
    resolution: VideoPresets.h540.resolution,
  });
  try {
    const publication = await room.localParticipant.publishTrack(track, {
      name: 'camera',
      source: Track.Source.Camera,
    });
    ctx.localVideoTrack = track;
    ctx.localVideoPublication = publication;
    ctx.cameraEnabled = true;
    ctx.emit();
  } catch (error) {
    try {
      track.stop();
    } catch {
      // Ignore stop errors.
    }
    try {
      track.mediaStreamTrack?.stop?.();
    } catch {
      // Ignore hardware release errors.
    }
    throw error;
  }
}

export async function stopCameraOp(ctx: LinkMicControllerContext): Promise<void> {
  const track = ctx.localVideoTrack;
  const room = ctx.room;
  ctx.localVideoTrack = null;
  ctx.localVideoPublication = null;
  ctx.cameraEnabled = false;
  if (track) {
    if (room && room.state === ConnectionState.Connected) {
      try {
        await room.localParticipant.unpublishTrack(track, true);
      } catch {
        // Ignore unpublish errors during teardown.
      }
    }
    try {
      track.detach();
    } catch {
      // Ignore detach errors.
    }
    try {
      track.stop();
    } catch {
      // Ignore stop errors.
    }
    try {
      track.mediaStreamTrack?.stop?.();
    } catch {
      // Ignore underlying track stop errors.
    }
  }
  ctx.emit();
}
