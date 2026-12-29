import { describe, it } from 'node:test';
import assert from 'node:assert/strict';

import { PortalApiClient } from '../lib/api.ts';
import {
  buildFallbackLiveSession,
  normalizeEnterLiveRoomResponse,
  normalizeGiftResult,
  normalizeLinkMicApplication,
  normalizePkSession,
  normalizeStartLinkMic,
  normalizeStopLinkMic,
} from '../lib/adapters.ts';
import {
  parseCentrifugoPublication,
  parseLinkMicSystemEvent,
  parsePkSystemEvent,
  parseStreamRouteChangedEvent,
} from '../lib/centrifugoClient.ts';
import {
  applyPkSystemEvent,
  applyStreamRouteToSession,
  createLiveRoomRtcBridge,
  toLivePkOverlay,
} from '../lib/liveRtcBridge.ts';
import { LinkMicRtcController } from '../lib/linkMicRtc.ts';
import type {
  LiveKitDriver,
  RtcCdnPlayerLike,
  RtcSessionMode,
} from '../../../../packages/player-sdk/src/rtc-switcher.ts';

function mockFetch(handler: (url: string, init?: RequestInit) => { status?: number; body: unknown }): typeof fetch {
  return (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : input.toString();
    const res = handler(url, init);
    return new Response(JSON.stringify(res.body), {
      status: res.status ?? 200,
      headers: { 'Content-Type': 'application/json' },
    });
  }) as typeof fetch;
}

describe('REQ-11.3 PortalApiClient link-mic & PK endpoints', () => {
  it('calls all 10 link-mic approval and PK REST routes accurately', async () => {
    const calls: Array<{ url: string; method: string; body: unknown; headers: Record<string, string> }> = [];
    const client = new PortalApiClient({
      baseUrl: 'http://bff.test',
      fetchImpl: mockFetch((url, init) => {
        const headers: Record<string, string> = {};
        if (init?.headers && typeof init.headers === 'object' && !Array.isArray(init.headers)) {
          for (const [k, v] of Object.entries(init.headers as Record<string, string>)) {
            headers[k] = v;
          }
        }
        calls.push({
          url,
          method: init?.method ?? 'GET',
          body: typeof init?.body === 'string' ? JSON.parse(init.body) : null,
          headers,
        });
        return { body: {} };
      }),
    });

    await client.startLinkMic('room_1', { layout: 'pk-split', guestUids: ['guest_a'] });
    await client.stopLinkMic('room_1');
    await client.applyLinkMic('room_1', { guestId: 'guest_abc' });
    await client.listLinkMicApplications('room_1');
    await client.approveLinkMic('room_1', 'guest_abc');
    await client.rejectLinkMic('room_1', 'guest_xyz');
    await client.startPkBattle('room_1', { awayRoomId: 'room_2', durationSec: 180 });
    await client.acceptPkBattle('pk_99');
    await client.endPkBattle('pk_99');
    await client.getActivePkSession('room_1');

    assert.equal(calls.length, 10);
    assert.equal(calls[0]?.url, 'http://bff.test/api/v1/live/rooms/room_1/link-mic/start');
    assert.deepEqual(calls[0]?.body, { guestUids: ['guest_a'], layout: 'pk-split' });
    assert.equal(calls[1]?.url, 'http://bff.test/api/v1/live/rooms/room_1/link-mic/stop');
    assert.equal(calls[2]?.url, 'http://bff.test/api/v1/live/rooms/room_1/link-mic/apply');
    assert.equal(calls[2]?.headers['X-LinkMic-Guest-ID'], 'guest_abc');
    assert.equal(calls[3]?.method, 'GET');
    assert.equal(calls[3]?.url, 'http://bff.test/api/v1/live/rooms/room_1/link-mic/applications');
    assert.deepEqual(calls[4]?.body, { applicantUid: 'guest_abc' });
    assert.equal(calls[5]?.url, 'http://bff.test/api/v1/live/rooms/room_1/link-mic/reject');
    assert.deepEqual(calls[6]?.body, { awayRoomId: 'room_2', durationSec: 180 });
    assert.equal(calls[7]?.url, 'http://bff.test/api/v1/live/pk/pk_99/accept');
    assert.equal(calls[8]?.url, 'http://bff.test/api/v1/live/pk/pk_99/end');
    assert.equal(calls[9]?.url, 'http://bff.test/api/v1/live/rooms/room_1/pk');
  });
});

describe('REQ-11.3 adapters and Centrifugo room_sys parsers', () => {
  it('normalizes EnterLiveRoom activePk, link-mic fields, and gift totalCents', () => {
    const session = normalizeEnterLiveRoomResponse(
      {
        room: {
          roomId: 'room_1',
          anchorUid: 'anchor_1',
          title: '连麦夜场',
          status: 'ROOM_STATUS_LINK_MIC',
          srsApp: 'live',
          srsStream: 'room_1',
          linkmicEnabled: true,
          mixSrsStream: 'room_1_mix',
          linkmicLayout: 'pk-split',
        },
        activePk: {
          pkId: 'pk_1',
          homeRoomId: 'room_1',
          awayRoomId: 'room_2',
          homeAnchorUid: 'anchor_1',
          awayAnchorUid: 'anchor_2',
          status: 'PK_SESSION_STATUS_ACTIVE',
          durationSec: 300,
          startedAtUnix: '1700000000',
          endsAtUnix: '1700000300',
          homeScoreCents: '5200',
          awayScoreCents: '18800',
        },
      },
      'room_1',
    );
    assert.equal(session.room.linkmicEnabled, true);
    assert.equal(session.room.mixSrsStream, 'room_1_mix');
    assert.equal(session.room.linkmicLayout, 'pk-split');
    assert.equal(session.activePk?.pkId, 'pk_1');
    assert.equal(session.activePk?.homeScoreCents, 5200);
    assert.equal(session.activePk?.awayScoreCents, 18800);

    const overlay = toLivePkOverlay(session.activePk, 1700000100);
    assert.deepEqual(overlay, {
      homeName: 'anchor_1',
      awayName: 'anchor_2',
      homeScore: 52,
      awayScore: 188,
      countdownSeconds: 200,
    });

    const app = normalizeLinkMicApplication({
      applicationId: 'app_1',
      roomId: 'room_1',
      applicantUid: 'guest_1',
      status: 'LINK_MIC_APPLICATION_STATUS_APPROVED',
      createdAtUnix: '100',
      decidedAtUnix: '105',
    });
    assert.equal(app?.status, 'approved');
    assert.equal(normalizeStartLinkMic({ livekitRoomName: 'lk_1', egressId: 'EG_1', anchorRtcToken: 'tok', mixSrsStream: 'room_1_mix' }).mixSrsStream, 'room_1_mix');
    assert.equal(normalizeStopLinkMic({ status: 'ROOM_STATUS_LIVE', stoppedEgressId: 'EG_1' }).status, 'live');
    assert.equal(normalizeGiftResult({ ledgerId: 'l1', remainingBalanceCents: '8000', totalCents: '1000' }).totalCents, 1000);
    assert.equal(normalizePkSession(null), null);
  });

  it('parses stream_route_changed, pk_score_update, and linkmic_application_decided events', () => {
    const routePub = parseCentrifugoPublication('room_sys:room_1', {
      type: 'system_event',
      event_type: 'stream_route_changed',
      room_id: 'room_1',
      payload: {
        room_id: 'room_1',
        mode: 'mix',
        srs_app: 'live',
        srs_stream: 'room_1_mix',
        flv_path: '/live/room_1_mix.flv',
        hls_path: '/live/room_1_mix.m3u8',
      },
      timestamp_ms: 1700000001000,
    });
    assert.equal(routePub?.kind, 'system');
    const route = routePub?.kind === 'system' ? parseStreamRouteChangedEvent(routePub) : null;
    assert.equal(route?.mode, 'mix');
    assert.equal(route?.srsStream, 'room_1_mix');

    const baseSession = buildFallbackLiveSession('room_1');
    const switched = applyStreamRouteToSession(baseSession, route!);
    assert.equal(switched.room.mixSrsStream, 'room_1_mix');
    assert.match(switched.flvLines[0]!.url, /\/live\/room_1_mix\.flv$/);
    assert.match(switched.hlsLines[0]!.url, /\/live\/room_1_mix\.m3u8$/);

    const pkPub = parseCentrifugoPublication('room_sys:room_1', {
      type: 'system_event',
      event_type: 'pk_score_update',
      room_id: 'room_1',
      payload: {
        pk_id: 'pk_1',
        home_room_id: 'room_1',
        away_room_id: 'room_2',
        home_anchor_uid: 'anchor_1',
        away_anchor_uid: 'anchor_2',
        status: 'PK_SESSION_STATUS_ACTIVE',
        duration_sec: 300,
        started_at_unix: 1000,
        ends_at_unix: 1300,
        home_score_cents: 15000,
        away_score_cents: 8000,
      },
    });
    const pkEv = pkPub?.kind === 'system' ? parsePkSystemEvent(pkPub) : null;
    assert.equal(pkEv?.action, 'score_update');
    const updatedPk = applyPkSystemEvent(null, pkEv!);
    assert.equal(updatedPk?.homeScoreCents, 15000);
    assert.equal(updatedPk?.awayScoreCents, 8000);

    const settledPub = parseCentrifugoPublication('room_sys:room_1', {
      type: 'system_event',
      event_type: 'pk_settled',
      room_id: 'room_1',
      payload: { pk_id: 'pk_1', status: 'PK_SESSION_STATUS_SETTLED' },
    });
    const settledEv = settledPub?.kind === 'system' ? parsePkSystemEvent(settledPub) : null;
    assert.equal(applyPkSystemEvent(updatedPk, settledEv!), null);

    const appPub = parseCentrifugoPublication('room_sys:room_1', {
      type: 'system_event',
      event_type: 'linkmic_application_decided',
      room_id: 'room_1',
      payload: {
        application_id: 'app_7',
        applicant_uid: 'guest_9',
        status: 'LINK_MIC_APPLICATION_STATUS_APPROVED',
        approved: true,
      },
    });
    const appEv = appPub?.kind === 'system' ? parseLinkMicSystemEvent(appPub) : null;
    assert.equal(appEv?.action, 'application_decided');
    assert.equal(appEv?.approved, true);
    assert.equal(appEv?.applicantUid, 'guest_9');
  });
});

describe('REQ-11.3 CDN <-> RTC < 1s smooth switcher and rollback', () => {
  it('pauses CDN before connecting RTC, switches back cleanly, and releases tracks', async () => {
    const events: string[] = [];
    const modes: RtcSessionMode[] = [];
    const cdnAdapter: RtcCdnPlayerLike = {
      currentSource: { url: 'http://srs/live/room_1.flv', format: 'flv', mode: 'live' },
      pause: () => {
        events.push('cdn:pause');
      },
      load: () => {
        events.push('cdn:load');
      },
      play: () => {
        events.push('cdn:play');
      },
    };
    const rtcDriver: LiveKitDriver = {
      connect: async () => {
        events.push('rtc:connect');
      },
      disconnect: async () => {
        events.push('rtc:disconnect');
      },
      setMicrophoneEnabled: async (enabled) => {
        events.push(`rtc:mic:${enabled}`);
      },
      setCameraEnabled: async (enabled) => {
        events.push(`rtc:cam:${enabled}`);
      },
      releaseLocalTracks: async () => {
        events.push('rtc:release');
      },
    };

    const bridge = createLiveRoomRtcBridge({
      cdnAdapter,
      rtcDriver,
      timeoutMs: 500,
      onModeChange: (mode) => modes.push(mode),
    });

    await bridge.switchToLinkMic({
      wsUrl: 'ws://localhost:7880',
      token: 'lk-jwt',
      roomName: 'lk_room_1',
      withCamera: true,
    });
    assert.equal(bridge.mode, 'rtc');
    assert.ok(events.indexOf('cdn:pause') < events.indexOf('rtc:connect'), 'CDN must pause before RTC connects');
    assert.ok(events.includes('rtc:mic:true'));
    assert.ok(events.includes('rtc:cam:true'));

    await bridge.switchBackToCdn();
    assert.equal(bridge.mode, 'cdn');
    assert.ok(events.includes('rtc:release'));
    assert.ok(events.includes('rtc:disconnect'));
    assert.ok(events.includes('cdn:play'));
    assert.deepEqual(modes, ['switching-to-rtc', 'rtc', 'switching-to-cdn', 'cdn']);
    await bridge.destroy();
  });

  it('automatically rolls back to CDN playback when LiveKit connection fails or times out', async () => {
    let cdnRestored = false;
    let rolledBackCode = '';
    const cdnAdapter: RtcCdnPlayerLike = {
      currentSource: { url: 'http://srs/live/room_1.flv', format: 'flv', mode: 'live' },
      pause: () => undefined,
      load: () => undefined,
      play: () => {
        cdnRestored = true;
      },
    };
    const hangingDriver: LiveKitDriver = {
      connect: () => new Promise<void>(() => undefined),
      disconnect: async () => undefined,
      setMicrophoneEnabled: async () => undefined,
      setCameraEnabled: async () => undefined,
      releaseLocalTracks: async () => undefined,
    };

    const bridge = createLiveRoomRtcBridge({
      cdnAdapter,
      rtcDriver: hangingDriver,
      timeoutMs: 40,
      onRollback: (err) => {
        rolledBackCode = err.code;
      },
    });

    await assert.rejects(() =>
      bridge.switchToLinkMic({
        wsUrl: 'ws://localhost:7880',
        token: 'lk-jwt',
        roomName: 'lk_room_1',
      }),
    );
    assert.equal(bridge.mode, 'cdn');
    assert.equal(cdnRestored, true);
    assert.equal(rolledBackCode, 'RTC_CONNECT_TIMEOUT');
    await bridge.destroy();
  });

  it('releases camera hardware track cleanly on stopCamera and disconnect', async () => {
    let trackStopped = false;
    let mediaTrackStopped = false;
    const controller = new LinkMicRtcController({
      roomName: 'lk_cam_test',
      token: 'tok',
    });
    const fakeTrack = {
      stop: () => {
        trackStopped = true;
      },
      detach: () => [],
      attach: () => null,
      mediaStreamTrack: {
        stop: () => {
          mediaTrackStopped = true;
        },
      },
    };
    // Simulate an already-published local video track to verify full hardware cleanup.
    (controller as unknown as { localVideoTrack: unknown; cameraEnabled: boolean }).localVideoTrack = fakeTrack;
    (controller as unknown as { cameraEnabled: boolean }).cameraEnabled = true;

    assert.equal(controller.getSnapshot().cameraEnabled, true);
    await controller.stopCamera();
    assert.equal(controller.getSnapshot().cameraEnabled, false);
    assert.equal(trackStopped, true);
    assert.equal(mediaTrackStopped, true);
    await controller.disconnect();
  });
});
