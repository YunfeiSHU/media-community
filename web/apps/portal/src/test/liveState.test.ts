import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  DANMAKU_COLORS,
  DEMO_DANMAKU_PHRASES,
  MAX_MIC_SEATS,
  addContribution,
  appendChatMessage,
  applyForMic,
  approveApplicant,
  canApproveMoreSeats,
  createGiftMessage,
  createInitialRoomState,
  createSeedChat,
  createSeedContributions,
  formatLevelBadge,
  formatMicSlotSummary,
  hydrateRoomUiStateFromBackend,
  ignoreApplicant,
  removeSeat,
  seatCount,
  toggleSeatMic,
} from '../lib/liveState.ts';
import type { LiveRoomUiState, MicSeat } from '../lib/liveState.ts';

test('createInitialRoomState seeds host, cohost and pending applicants', () => {
  const state = createInitialRoomState('林晨', '沐沐', 1000);
  assert.equal(state.seats.length, 2);
  assert.equal(state.seats[0]?.role, 'host');
  assert.equal(state.seats[0]?.name, '林晨');
  assert.equal(state.seats[1]?.role, 'cohost');
  assert.equal(state.seats[1]?.name, '沐沐');
  assert.equal(state.applicants.length, 3);
  assert.ok(state.applicants.every((item) => item.status === 'pending'));
  assert.equal(seatCount(state), 2);
  assert.equal(formatMicSlotSummary(state), '2/9');
  assert.equal(MAX_MIC_SEATS, 9);
});

test('approveApplicant handles success, duplicates, missing applicants and full seats', () => {
  const state = createInitialRoomState('林晨', '沐沐', 1000);
  const approved = approveApplicant(state, 'uid_qianxia', 2000);
  assert.equal(approved.approved, true);
  assert.equal(approved.reason, '');
  assert.equal(approved.state.seats.length, 3);
  assert.equal(approved.state.seats[2]?.uid, 'uid_qianxia');
  assert.equal(approved.state.seats[2]?.role, 'guest');
  assert.equal(approved.state.applicants.find((item) => item.uid === 'uid_qianxia')?.status, 'approved');

  const duplicate = approveApplicant(approved.state, 'uid_qianxia');
  assert.equal(duplicate.approved, false);
  assert.match(duplicate.reason, /已在连麦席位/);

  const missing = approveApplicant(state, 'uid_unknown');
  assert.equal(missing.approved, false);
  assert.match(missing.reason, /未找到/);

  const fullSeats: MicSeat[] = Array.from({ length: MAX_MIC_SEATS }, (_, index) => ({
    uid: `u${index}`,
    name: `User ${index}`,
    role: index === 0 ? 'host' : 'guest',
    micEnabled: true,
    joinedAt: 1000 + index,
  }));
  const fullState: LiveRoomUiState = {
    seats: fullSeats,
    applicants: [{ uid: 'uid_wait', name: 'Wait', level: 10, status: 'pending', appliedAt: 1000 }],
  };
  assert.equal(canApproveMoreSeats(fullState), false);
  assert.equal(canApproveMoreSeats(fullState, 0), false);
  assert.equal(canApproveMoreSeats({ seats: fullSeats.slice(0, 8), applicants: [] }, 1), true);
  const fullResult = approveApplicant(fullState, 'uid_wait');
  assert.equal(fullResult.approved, false);
  assert.match(fullResult.reason, /最多 9 席/);
});

test('ignore, toggle mic and remove seat keep room state consistent', () => {
  const state = createInitialRoomState('林晨', '沐沐', 1000);
  const ignored = ignoreApplicant(state, 'uid_xiaolu');
  assert.equal(ignored.applicants.find((item) => item.uid === 'uid_xiaolu')?.status, 'ignored');
  assert.equal(state.applicants.find((item) => item.uid === 'uid_xiaolu')?.status, 'pending');

  const approved = approveApplicant(state, 'uid_aze', 2000).state;
  const muted = toggleSeatMic(approved, 'uid_aze');
  assert.equal(muted.seats.find((seat) => seat.uid === 'uid_aze')?.micEnabled, false);
  const unmuted = toggleSeatMic(muted, 'uid_aze');
  assert.equal(unmuted.seats.find((seat) => seat.uid === 'uid_aze')?.micEnabled, true);

  const hostRemoved = removeSeat(unmuted, 'uid_host');
  assert.equal(hostRemoved, unmuted);
  const removed = removeSeat(unmuted, 'uid_aze');
  assert.equal(removed.seats.some((seat) => seat.uid === 'uid_aze'), false);
  assert.equal(removed.applicants.find((item) => item.uid === 'uid_aze')?.status, 'ignored');
  assert.equal(removed.seats.length, 2);
});

test('applyForMic validates, updates existing applicants and ignores seated users', () => {
  const state = createInitialRoomState('林晨', '沐沐', 1000);
  assert.equal(applyForMic(state, { uid: '   ', name: 'Blank' }), state);
  assert.equal(applyForMic(state, { uid: 'uid_host', name: 'Host' }), state);

  const added = applyForMic(state, { uid: 'uid_new', name: '新观众', level: 9, note: '申请上麦' }, 5000);
  const applicant = added.applicants.find((item) => item.uid === 'uid_new');
  assert.equal(applicant?.level, 9);
  assert.equal(applicant?.note, '申请上麦');
  assert.equal(applicant?.appliedAt, 5000);
  assert.equal(added.applicants.length, 4);

  const ignored = ignoreApplicant(added, 'uid_new');
  const reapplied = applyForMic(ignored, { uid: 'uid_new', name: '新观众', note: '再次申请' }, 6000);
  const reapplicant = reapplied.applicants.find((item) => item.uid === 'uid_new');
  assert.equal(reapplicant?.status, 'pending');
  assert.equal(reapplicant?.appliedAt, 6000);
  assert.equal(reapplicant?.note, '再次申请');
});

test('chat helpers append with limit and create seed data', () => {
  const seed = createSeedChat(1000);
  assert.equal(seed.length, 7);
  assert.ok(seed.some((item) => item.kind === 'gift'));

  const messages = Array.from({ length: 5 }, (_, index) => ({
    id: `m${index}`,
    user: 'u',
    level: 1,
    text: `t${index}`,
    kind: 'chat' as const,
    timestamp: index,
  }));
  const appended = appendChatMessage(messages, {
    id: 'm5',
    user: 'u',
    level: 1,
    text: 't5',
    kind: 'chat',
    timestamp: 5,
  }, 4);
  assert.equal(appended.length, 4);
  assert.deepEqual(appended.map((item) => item.id), ['m2', 'm3', 'm4', 'm5']);

  const gift = createGiftMessage({
    id: 'g1',
    user: '夜航星',
    level: 24,
    giftName: '火箭',
    giftCount: 2,
    now: 1234,
  });
  assert.equal(gift.kind, 'gift');
  assert.equal(gift.text, '送出 火箭 x2');
  assert.equal(gift.timestamp, 1234);
  assert.equal(gift.level, 24);
});

test('contribution helpers rank, accumulate and ignore invalid amounts', () => {
  const seed = createSeedContributions();
  assert.equal(seed.length, 3);
  assert.ok((seed[0]?.scoreCents ?? 0) >= (seed[1]?.scoreCents ?? 0));

  const updated = addContribution(seed, {
    uid: 'uid_qianxia',
    name: '浅夏',
    amountCents: 500_000,
  });
  assert.equal(updated[0]?.uid, 'uid_qianxia');
  assert.equal(updated[0]?.scoreCents, 628_800);

  const added = addContribution(updated, {
    uid: 'uid_me',
    name: '夜航星',
    amountCents: 101,
    hue: 340,
  });
  assert.equal(added.some((entry) => entry.uid === 'uid_me'), true);
  assert.equal(added.find((entry) => entry.uid === 'uid_me')?.scoreCents, 101);

  const untouched = addContribution(seed, { uid: 'uid_zero', name: 'Zero', amountCents: 0 });
  assert.deepEqual(untouched, seed);
  assert.notEqual(untouched, seed);
});

test('format helpers and exported constants', () => {
  assert.equal(formatLevelBadge(28), 'Lv.28');
  assert.equal(formatLevelBadge(0), 'Lv.1');
  assert.equal(formatLevelBadge(3.9), 'Lv.3');
  assert.ok(DANMAKU_COLORS.includes('#F8FAFC'));
  assert.ok(DANMAKU_COLORS.length >= 6);
  assert.ok(DEMO_DANMAKU_PHRASES.length >= 8);
});

test('hydrateRoomUiStateFromBackend builds real host and deduped active mic guests', () => {
  const state = hydrateRoomUiStateFromBackend(
    {
      anchorUid: 'anchor-makeine-live',
      anchorName: '败犬女主主播',
      activeMicUids: ['guest', 'cohost-botan', 'guest', '  ', 'anchor-makeine-live'],
      maxMicSlots: 8,
    },
    { selfUid: 'guest', selfName: '夜航星', now: 5000 },
  );
  assert.deepEqual(
    state.seats.map((seat) => ({
      uid: seat.uid,
      name: seat.name,
      role: seat.role,
      micEnabled: seat.micEnabled,
    })),
    [
      {
        uid: 'anchor-makeine-live',
        name: '败犬女主主播',
        role: 'host',
        micEnabled: true,
      },
      {
        uid: 'guest',
        name: '夜航星',
        role: 'guest',
        micEnabled: true,
      },
      {
        uid: 'cohost-botan',
        name: 'cohost-botan',
        role: 'guest',
        micEnabled: true,
      },
    ],
  );
  assert.deepEqual(state.applicants, []);
  assert.equal(state.seats[0]?.joinedAt, 5000 - 600_000);
  assert.equal(seatCount(state), 3);
  assert.equal(formatMicSlotSummary(state, 8), '3/8');
});

test('hydrateRoomUiStateFromBackend keeps only the real host when no mics are active', () => {
  const state = hydrateRoomUiStateFromBackend({
    anchorUid: 'anchor_real',
    activeMicUids: [],
    maxMicSlots: 4,
  });
  assert.equal(state.seats.length, 1);
  assert.equal(state.seats[0]?.uid, 'anchor_real');
  assert.equal(state.seats[0]?.name, 'anchor_real');
  assert.equal(state.seats[0]?.role, 'host');
  assert.deepEqual(state.applicants, []);
  assert.equal(formatMicSlotSummary(state, 4), '1/4');
  assert.equal(formatMicSlotSummary(state), '1/9');
});

test('hydrateRoomUiStateFromBackend maps self uid to selfName even for host or guest', () => {
  const asHost = hydrateRoomUiStateFromBackend(
    { anchorUid: 'guest', activeMicUids: ['other-guest'] },
    { selfUid: 'guest', selfName: '夜航星' },
  );
  assert.equal(asHost.seats[0]?.name, '夜航星');
  assert.equal(asHost.seats[0]?.role, 'host');
  assert.equal(asHost.seats[1]?.uid, 'other-guest');
  assert.equal(asHost.seats[1]?.role, 'guest');
});

test('formatMicSlotSummary honors real maxMicSlots and falls back to MAX_MIC_SEATS', () => {
  const state = hydrateRoomUiStateFromBackend({
    anchorUid: 'anchor',
    activeMicUids: ['guest-a', 'guest-b'],
    maxMicSlots: 4,
  });
  assert.equal(formatMicSlotSummary(state, 4), '3/4');
  assert.equal(formatMicSlotSummary(state, 8), '3/8');
  assert.equal(formatMicSlotSummary(state), '3/9');
  assert.equal(formatMicSlotSummary(state, 0), '3/9');
  assert.equal(formatMicSlotSummary(state, -2), '3/9');
  assert.equal(formatMicSlotSummary(state, Number.NaN), '3/9');
});

test('host approval queue flow: pending applicant needs approval, reject or leave', () => {
  const initial = hydrateRoomUiStateFromBackend(
    { anchorUid: 'anchor-1', activeMicUids: [], maxMicSlots: 4 },
    { selfUid: 'guest', selfName: '夜航星', now: 1000 },
  );
  const pending = applyForMic(
    initial,
    { uid: 'guest', name: '夜航星', level: 24, note: '观众申请连麦（待房主审批授权）' },
    2000,
  );
  assert.equal(pending.seats.length, 1);
  assert.equal(pending.applicants.length, 1);
  assert.equal(pending.applicants[0]?.status, 'pending');
  assert.equal(pending.applicants[0]?.uid, 'guest');

  const rejected = ignoreApplicant(pending, 'guest');
  assert.equal(rejected.applicants[0]?.status, 'ignored');
  assert.equal(rejected.seats.length, 1);

  const reapplied = applyForMic(rejected, { uid: 'guest', name: '夜航星', level: 24 }, 3000);
  const approved = approveApplicant(reapplied, 'guest', 4000);
  assert.equal(approved.approved, true);
  assert.equal(approved.state.applicants[0]?.status, 'approved');
  assert.equal(approved.state.seats.some((seat) => seat.uid === 'guest'), true);
  assert.equal(approved.state.seats.find((seat) => seat.uid === 'guest')?.role, 'guest');

  const afterLeave = removeSeat(approved.state, 'guest');
  assert.equal(afterLeave.seats.some((seat) => seat.uid === 'guest'), false);
  assert.equal(formatMicSlotSummary(afterLeave, 4), '1/4');
});
