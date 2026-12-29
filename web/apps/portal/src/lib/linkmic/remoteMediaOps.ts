/**
 * Remote audio/video track attachment, autoplay unlock, WebAudio metering,
 * LiveKit room event wiring and RTP stats sampling for `LinkMicRtcController`
 * (extracted from `linkMicRtc.ts` in REQ-12.3).
 */

import { ConnectionState, RoomEvent, Track } from 'livekit-client';
import type {
  LocalAudioTrack,
  RemoteAudioTrack,
  RemoteParticipant,
  RemoteTrack,
  RemoteTrackPublication,
  RemoteVideoTrack,
  Room,
} from 'livekit-client';
import {
  isAutoplayBlockedError,
  iterateStatsReport,
  mapConnectionState,
  type LinkMicControllerContext,
} from './helpers.ts';

export function syncCanPlaybackAudioOp(
  ctx: LinkMicControllerContext,
  room: Room | null,
): void {
  if (!room) {
    return;
  }
  const value = (room as unknown as { canPlaybackAudio?: unknown }).canPlaybackAudio;
  if (typeof value === 'boolean') {
    ctx.canPlaybackAudio = value;
  }
}

function markPlaybackSuccessIfAllPlaying(ctx: LinkMicControllerContext): void {
  if (ctx.remoteAudioElements.size === 0) {
    return;
  }
  for (const element of ctx.remoteAudioElements.values()) {
    if (element.paused) {
      return;
    }
  }
  if (!ctx.canPlaybackAudio) {
    ctx.canPlaybackAudio = true;
    ctx.emit();
  }
}

function attachRemoteAnalyser(
  ctx: LinkMicControllerContext,
  key: string,
  identity: string,
  track: RemoteAudioTrack,
): void {
  if (ctx.remoteAnalysers.has(key)) {
    return;
  }
  try {
    const mediaStreamTrack = track.mediaStreamTrack;
    if (!mediaStreamTrack || typeof MediaStream === 'undefined') {
      return;
    }
    const audioContext = ctx.ensureAudioContext();
    if (audioContext.state === 'suspended') {
      void audioContext.resume().catch(() => undefined);
    }
    const stream = new MediaStream([mediaStreamTrack]);
    const source = audioContext.createMediaStreamSource(stream);
    const analyser = audioContext.createAnalyser();
    analyser.fftSize = 256;
    source.connect(analyser);
    // Read-only level metering: never route remote audio to destination.
    ctx.remoteAnalysers.set(key, { identity, source, analyser });
  } catch {
    // Remote level falls back to participant.audioLevel when analyser fails.
  }
}

function cleanupRemoteAnalyser(ctx: LinkMicControllerContext, key: string): void {
  const entry = ctx.remoteAnalysers.get(key);
  if (!entry) {
    return;
  }
  try {
    entry.source.disconnect();
  } catch {
    // Ignore disconnect errors while tearing down.
  }
  try {
    entry.analyser.disconnect();
  } catch {
    // Ignore disconnect errors while tearing down.
  }
  ctx.remoteAnalysers.delete(key);
}

export function removeRemoteEntryOp(ctx: LinkMicControllerContext, key: string): void {
  const element = ctx.remoteAudioElements.get(key);
  const track = ctx.remoteAudioTracks.get(key);
  if (element) {
    try {
      element.remove();
    } catch {
      // Ignore element removal errors while tearing down.
    }
  }
  if (track) {
    try {
      track.detach();
    } catch {
      // Ignore detach errors while tearing down.
    }
  }
  cleanupRemoteAnalyser(ctx, key);
  ctx.remoteAudioElements.delete(key);
  ctx.remoteAudioTracks.delete(key);
}

export function attachRemoteAudioOp(
  ctx: LinkMicControllerContext,
  track: RemoteAudioTrack,
  publication: RemoteTrackPublication,
  participant: RemoteParticipant,
): void {
  const key =
    publication.trackSid ||
    track.sid ||
    `${participant.identity}:${String(publication.source ?? 'audio')}`;
  if (ctx.remoteAudioElements.has(key)) {
    return;
  }
  if (typeof document === 'undefined' || !document.body) {
    return;
  }
  const element = track.attach() as HTMLAudioElement;
  element.autoplay = true;
  element.controls = false;
  element.muted = false;
  element.volume = ctx.remoteVolume;
  (element as HTMLAudioElement & { playsInline?: boolean }).playsInline = true;
  element.style.display = 'none';
  element.dataset.linkmicIdentity = participant.identity;
  document.body.appendChild(element);
  ctx.remoteAudioElements.set(key, element);
  ctx.remoteAudioTracks.set(key, track);
  attachRemoteAnalyser(ctx, key, participant.identity, track);
  try {
    const playAttempt = element.play();
    if (playAttempt && typeof playAttempt.catch === 'function') {
      playAttempt.then(
        () => {
          markPlaybackSuccessIfAllPlaying(ctx);
        },
        (error: unknown) => {
          if (isAutoplayBlockedError(error)) {
            ctx.canPlaybackAudio = false;
            ctx.emit();
          }
        },
      );
    }
  } catch (error) {
    if (isAutoplayBlockedError(error)) {
      ctx.canPlaybackAudio = false;
    }
  }
  ctx.emit();
}

export function detachRemoteAudioOp(
  ctx: LinkMicControllerContext,
  trackSid: string,
): void {
  removeRemoteEntryOp(ctx, trackSid);
  ctx.emit();
}

export function attachExistingRemoteAudioOp(ctx: LinkMicControllerContext): void {
  const room = ctx.room;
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
        attachRemoteAudioOp(
          ctx,
          track as RemoteAudioTrack,
          publication as unknown as RemoteTrackPublication,
          participant,
        );
      }
    }
  }
}

export function clearRemoteAudioOp(ctx: LinkMicControllerContext): void {
  const keys = new Set<string>([
    ...ctx.remoteAudioElements.keys(),
    ...ctx.remoteAudioTracks.keys(),
    ...ctx.remoteAnalysers.keys(),
  ]);
  for (const key of keys) {
    removeRemoteEntryOp(ctx, key);
  }
  ctx.remoteAudioElements.clear();
  ctx.remoteAudioTracks.clear();
  ctx.remoteAnalysers.clear();
}

export async function unlockAudioPlaybackOp(
  ctx: LinkMicControllerContext,
): Promise<boolean> {
  let ok = true;
  let audioContext = ctx.audioContext;
  if (!audioContext) {
    try {
      audioContext = ctx.ensureAudioContext();
    } catch {
      audioContext = null;
    }
  }
  if (audioContext) {
    try {
      await audioContext.resume();
    } catch {
      ok = false;
    }
  }
  const room = ctx.room;
  if (room) {
    const startAudio = (room as unknown as { startAudio?: () => Promise<void> })
      .startAudio;
    if (typeof startAudio === 'function') {
      try {
        await startAudio.call(room);
      } catch {
        ok = false;
      }
    }
    syncCanPlaybackAudioOp(ctx, room);
  }
  for (const element of Array.from(ctx.remoteAudioElements.values())) {
    try {
      element.muted = false;
      element.volume = ctx.remoteVolume;
      await element.play();
    } catch {
      ok = false;
    }
  }
  if (ok) {
    ctx.canPlaybackAudio = true;
  }
  ctx.emit();
  return ok;
}

export function bindRoomEventsOp(ctx: LinkMicControllerContext, room: Room): void {
  room.on(RoomEvent.ConnectionStateChanged, (state) => {
    ctx.connectionState = String(state);
    ctx.status = mapConnectionState(state);
    if (state === ConnectionState.Connected) {
      ctx.startLevelPolling();
      ctx.startStatsPolling();
    }
    if (state === ConnectionState.Disconnected) {
      ctx.stopLevelPolling();
      ctx.stopStatsPolling();
    }
    ctx.emit();
  });
  room.on(RoomEvent.Connected, () => {
    ctx.status = 'connected';
    ctx.connectionState = String(ConnectionState.Connected);
    ctx.error = '';
    syncCanPlaybackAudioOp(ctx, room);
    ctx.startLevelPolling();
    ctx.startStatsPolling();
    attachExistingRemoteAudioOp(ctx);
    void ctx.refreshAudioInputDevices();
    ctx.emit();
  });
  room.on(RoomEvent.Reconnecting, () => {
    ctx.status = 'reconnecting';
    ctx.connectionState = String(ConnectionState.Reconnecting);
    ctx.emit();
  });
  room.on(RoomEvent.Reconnected, () => {
    ctx.status = 'connected';
    ctx.connectionState = String(ConnectionState.Connected);
    syncCanPlaybackAudioOp(ctx, room);
    ctx.startStatsPolling();
    ctx.emit();
  });
  room.on(RoomEvent.Disconnected, () => {
    ctx.status = 'disconnected';
    ctx.connectionState = String(ConnectionState.Disconnected);
    ctx.stopLevelPolling();
    ctx.stopStatsPolling();
    clearRemoteAudioOp(ctx);
    ctx.clearRemoteVideo();
    ctx.resetRtcStats();
    ctx.emit();
  });
  room.on(RoomEvent.ParticipantConnected, () => {
    ctx.emit();
  });
  room.on(RoomEvent.ParticipantDisconnected, (participant) => {
    const keys = new Set<string>([
      ...ctx.remoteAudioElements.keys(),
      ...ctx.remoteAudioTracks.keys(),
      ...ctx.remoteAnalysers.keys(),
    ]);
    for (const key of keys) {
      const identity =
        ctx.remoteAudioElements.get(key)?.dataset.linkmicIdentity ??
        ctx.remoteAnalysers.get(key)?.identity;
      if (identity === participant.identity) {
        removeRemoteEntryOp(ctx, key);
      }
    }
    for (const [key, entry] of Array.from(ctx.remoteVideoTracks.entries())) {
      if (entry.identity === participant.identity) {
        try {
          entry.track.detach();
        } catch {
          // Ignore detach errors on teardown.
        }
        ctx.remoteVideoTracks.delete(key);
      }
    }
    ctx.emit();
  });
  room.on(
    RoomEvent.TrackSubscribed,
    (
      track: RemoteTrack,
      publication: RemoteTrackPublication,
      participant: RemoteParticipant,
    ) => {
      if (track.kind === Track.Kind.Audio) {
        attachRemoteAudioOp(ctx, track as RemoteAudioTrack, publication, participant);
        return;
      }
      if (track.kind === Track.Kind.Video) {
        const key =
          publication.trackSid ||
          track.sid ||
          `${participant.identity}:${String(publication.source ?? 'video')}`;
        ctx.remoteVideoTracks.set(key, {
          identity: participant.identity,
          track: track as RemoteVideoTrack,
        });
        ctx.emit();
      }
    },
  );
  room.on(
    RoomEvent.TrackUnsubscribed,
    (track: RemoteTrack, publication: RemoteTrackPublication) => {
      if (track.kind === Track.Kind.Audio) {
        detachRemoteAudioOp(ctx, publication.trackSid);
        return;
      }
      if (track.kind === Track.Kind.Video) {
        const key = publication.trackSid || track.sid || '';
        const entry = ctx.remoteVideoTracks.get(key);
        if (entry) {
          try {
            entry.track.detach();
          } catch {
            // Ignore detach errors.
          }
          ctx.remoteVideoTracks.delete(key);
          ctx.emit();
        }
      }
    },
  );
  room.on(RoomEvent.TrackMuted, () => ctx.emit());
  room.on(RoomEvent.TrackUnmuted, () => ctx.emit());
  room.on(RoomEvent.LocalTrackPublished, () => ctx.emit());
  room.on(RoomEvent.LocalTrackUnpublished, () => ctx.emit());
  room.on(RoomEvent.ActiveSpeakersChanged, () => ctx.emit());
  room.on(RoomEvent.AudioPlaybackStatusChanged, () => {
    syncCanPlaybackAudioOp(ctx, room);
    ctx.emit();
  });
}

function collectOutboundAudioTracks(ctx: LinkMicControllerContext): LocalAudioTrack[] {
  const tracks: LocalAudioTrack[] = [];
  const seen = new Set<unknown>();
  const add = (track: LocalAudioTrack | null | undefined): void => {
    if (!track || seen.has(track)) {
      return;
    }
    const getter = (track as unknown as { getRTCStatsReport?: unknown })
      .getRTCStatsReport;
    if (typeof getter !== 'function') {
      return;
    }
    seen.add(track);
    tracks.push(track);
  };
  add(ctx.fileState?.localTrack);
  add(ctx.micState?.localTrack);
  const room = ctx.room;
  if (room) {
    for (const publication of room.localParticipant.audioTrackPublications.values()) {
      add(publication.audioTrack as LocalAudioTrack | undefined);
    }
  }
  return tracks;
}

export async function sampleRtcStatsOp(ctx: LinkMicControllerContext): Promise<void> {
  let outboundPackets = 0;
  for (const track of collectOutboundAudioTracks(ctx)) {
    try {
      const getter = (
        track as unknown as {
          getRTCStatsReport: () => Promise<RTCStatsReport | undefined>;
        }
      ).getRTCStatsReport;
      const report = await getter.call(track);
      iterateStatsReport(report, (record) => {
        if (record.type !== 'outbound-rtp') {
          return;
        }
        const kind = record.kind ?? record.mediaType;
        if (kind === 'video') {
          return;
        }
        const packets = Number(record.packetsSent);
        if (Number.isFinite(packets) && packets > 0) {
          outboundPackets += packets;
        }
      });
    } catch {
      // Stats reads can fail transiently during renegotiation.
    }
  }

  let inboundPackets = 0;
  let inboundBytes = 0;
  for (const track of new Set(ctx.remoteAudioTracks.values())) {
    try {
      const getter = (
        track as unknown as {
          getRTCStatsReport?: () => Promise<RTCStatsReport | undefined>;
        }
      ).getRTCStatsReport;
      if (typeof getter !== 'function') {
        continue;
      }
      const report = await getter.call(track);
      iterateStatsReport(report, (record) => {
        if (record.type !== 'inbound-rtp') {
          return;
        }
        const kind = record.kind ?? record.mediaType;
        if (kind === 'video') {
          return;
        }
        const packets = Number(record.packetsReceived);
        if (Number.isFinite(packets) && packets > 0) {
          inboundPackets += packets;
        }
        const bytes = Number(record.bytesReceived);
        if (Number.isFinite(bytes) && bytes > 0) {
          inboundBytes += bytes;
        }
      });
    } catch {
      // Stats reads can fail transiently during renegotiation.
    }
  }

  if (
    outboundPackets === ctx.outboundAudioPackets &&
    inboundPackets === ctx.inboundAudioPackets &&
    inboundBytes === ctx.inboundAudioBytes
  ) {
    return;
  }
  ctx.outboundAudioPackets = outboundPackets;
  ctx.inboundAudioPackets = inboundPackets;
  ctx.inboundAudioBytes = inboundBytes;
  ctx.emit();
}
