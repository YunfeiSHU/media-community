import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  DedupTracker,
  parseCentrifugoPublication,
  resolveRoomChannels,
} from '../lib/centrifugoClient.ts';

test('parseCentrifugoPublication parses snake_case and camelCase danmaku payloads', () => {
  const parsed = parseCentrifugoPublication('room_chat:room_1', {
    type: 'danmaku',
    message_id: 'dm_12345678',
    room_id: 'room_1',
    user_uid: 'uid_42',
    content: '神仙对决太强了',
    color: '#FDE047',
    mode: 1,
    timestamp_ms: 1700000000123,
  });
  assert.deepEqual(parsed, {
    kind: 'danmaku',
    id: 'dm_12345678',
    roomId: 'room_1',
    userUid: 'uid_42',
    content: '神仙对决太强了',
    color: '#FDE047',
    mode: 1,
    timestampMs: 1700000000123,
  });

  const camel = parseCentrifugoPublication(
    'room_chat:room_9',
    JSON.stringify({
      type: 'danmaku',
      messageId: 'dm_camel',
      senderUid: 'uid_99',
      text: '全员起飞',
    }),
  );
  assert.equal(camel?.kind, 'danmaku');
  if (camel?.kind === 'danmaku') {
    assert.equal(camel.id, 'dm_camel');
    assert.equal(camel.roomId, 'room_9');
    assert.equal(camel.userUid, 'uid_99');
    assert.equal(camel.content, '全员起飞');
    assert.equal(camel.color, '#F8FAFC');
  }

  assert.equal(
    parseCentrifugoPublication('room_chat:room_1', { type: 'danmaku', content: '   ' }),
    null,
  );
  assert.equal(parseCentrifugoPublication('room_chat:room_1', 'not-json'), null);
});

test('parseCentrifugoPublication parses like batches on chat and system channels', () => {
  const chatLike = parseCentrifugoPublication('room_chat:room_1', {
    type: 'like_batch',
    room_id: 'room_1',
    count: 12,
    window_ms: 300,
    timestamp_ms: 1700000001000,
  });
  assert.deepEqual(chatLike, {
    kind: 'like',
    roomId: 'room_1',
    count: 12,
    windowMs: 300,
    timestampMs: 1700000001000,
  });

  const sysLike = parseCentrifugoPublication('room_sys:room_2', {
    type: 'system_event',
    event_type: 'like_aggregate',
    room_id: 'room_2',
    payload: JSON.stringify({ count: 7 }),
    timestamp_ms: 1700000002000,
  });
  assert.deepEqual(sysLike, {
    kind: 'like',
    roomId: 'room_2',
    count: 7,
    windowMs: 0,
    timestampMs: 1700000002000,
  });
  assert.equal(
    parseCentrifugoPublication('room_chat:room_1', {
      type: 'like_batch',
      count: 0,
    }),
    null,
  );
});

test('parseCentrifugoPublication parses gift broadcasts with ledger ids', () => {
  const parsed = parseCentrifugoPublication('room_gift:room_1', {
    type: 'gift',
    ledger_id: 'ledger_abcdef0123',
    room_id: 'room_1',
    sender_uid: 'uid_sender',
    receiver_uid: 'uid_anchor',
    gift_id: 'rocket',
    quantity: 2,
    unit_price_cents: 18800,
    total_cents: 37600,
    timestamp_ms: 1700000003000,
  });
  assert.deepEqual(parsed, {
    kind: 'gift',
    ledgerId: 'ledger_abcdef0123',
    roomId: 'room_1',
    senderUid: 'uid_sender',
    senderName: 'uid_sender',
    receiverUid: 'uid_anchor',
    giftId: 'rocket',
    quantity: 2,
    unitPriceCents: 18800,
    totalCents: 37600,
    timestampMs: 1700000003000,
  });

  const camel = parseCentrifugoPublication('room_gift:room_1', {
    type: 'gift',
    ledgerId: 'ledger_camel',
    senderUid: 'uid_a',
    senderName: '夜航星',
    giftId: 'heart',
    quantity: 1,
    unitPriceCents: 100,
  });
  assert.equal(camel?.kind, 'gift');
  if (camel?.kind === 'gift') {
    assert.equal(camel.ledgerId, 'ledger_camel');
    assert.equal(camel.senderName, '夜航星');
    assert.equal(camel.totalCents, 100);
  }
  assert.equal(parseCentrifugoPublication('room_gift:room_1', { type: 'gift' }), null);
});

test('parseCentrifugoPublication parses system notices and extracts nested text', () => {
  const notice = parseCentrifugoPublication('room_sys:room_3', {
    type: 'system_event',
    event_type: 'room_notice',
    room_id: 'room_3',
    payload: JSON.stringify({ text: '主播将开启连麦 PK' }),
    timestamp_ms: 1700000004000,
  });
  assert.deepEqual(notice, {
    kind: 'system',
    roomId: 'room_3',
    eventType: 'room_notice',
    text: '主播将开启连麦 PK',
    timestampMs: 1700000004000,
  });

  const empty = parseCentrifugoPublication('room_sys:room_3', {
    type: 'system_event',
    event_type: 'ping',
    payload: '{}',
  });
  assert.equal(empty?.kind, 'system');
  if (empty?.kind === 'system') {
    assert.equal(empty.text, '');
  }
});

test('DedupTracker suppresses duplicates, evicts oldest ids and ignores empty ids', () => {
  const tracker = new DedupTracker(3);
  assert.equal(tracker.claim('dm_1'), true);
  assert.equal(tracker.claim('dm_1'), false);
  tracker.mark('ledger_1');
  assert.equal(tracker.has('ledger_1'), true);
  assert.equal(tracker.claim('ledger_1'), false);
  assert.equal(tracker.claim('dm_2'), true);
  assert.equal(tracker.claim('dm_3'), true);
  assert.equal(tracker.size, 3);
  // Capacity 3: dm_1 was the oldest entry and has been evicted.
  assert.equal(tracker.has('dm_1'), false);
  assert.equal(tracker.claim('dm_1'), true);
  assert.equal(tracker.claim(''), true);
  assert.equal(tracker.claim('  '), true);
  tracker.clear();
  assert.equal(tracker.size, 0);
});

test('resolveRoomChannels prefers token channels and falls back to room namespaces', () => {
  assert.deepEqual(
    resolveRoomChannels('room_1', [' room_chat:room_1 ', 'room_gift:room_1', 'room_chat:room_1']),
    ['room_chat:room_1', 'room_gift:room_1'],
  );
  assert.deepEqual(resolveRoomChannels('room_1', []), [
    'room_chat:room_1',
    'room_gift:room_1',
    'room_sys:room_1',
  ]);
  assert.deepEqual(resolveRoomChannels('room_1', undefined), [
    'room_chat:room_1',
    'room_gift:room_1',
    'room_sys:room_1',
  ]);
  assert.deepEqual(resolveRoomChannels('', []), []);
});
