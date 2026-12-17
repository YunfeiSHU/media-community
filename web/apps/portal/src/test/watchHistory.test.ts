import { test } from 'node:test';
import assert from 'node:assert/strict';
import type { WatchHistoryItem } from '../lib/types.ts';
import type { WatchHistoryStorageLike } from '../lib/watchHistory.ts';
import {
  WATCH_HISTORY_MAX_ITEMS,
  WATCH_HISTORY_STORAGE_KEY,
  clearLocalWatchHistory,
  computeWatchProgress,
  formatRelativeWatchTime,
  groupWatchHistoryByDate,
  mergeWatchHistory,
  readLocalWatchHistory,
  removeLocalWatchHistory,
  resolveResumePosition,
  upsertLocalWatchHistory,
} from '../lib/watchHistory.ts';

function createMemoryStorage(): WatchHistoryStorageLike & { data: Map<string, string> } {
  const data = new Map<string, string>();
  return {
    data,
    getItem: (key) => data.get(key) ?? null,
    setItem: (key, value) => {
      data.set(key, value);
    },
    removeItem: (key) => {
      data.delete(key);
    },
  };
}

function makeItem(overrides: Partial<WatchHistoryItem> = {}): WatchHistoryItem {
  return {
    userUid: 'guest',
    videoId: 'vid_1',
    episode: 1,
    positionSec: 30,
    durationSec: 100,
    progressPercent: 30,
    completed: false,
    title: '测试影片',
    coverPath: '/vod-media/cover.jpg',
    watchedAtUnix: 1_700_000_000,
    ...overrides,
  };
}

test('computeWatchProgress computes rounded 0..100 percent and >=95% completion', () => {
  assert.deepEqual(computeWatchProgress(0, 100), { progressPercent: 0, completed: false });
  assert.deepEqual(computeWatchProgress(50, 100), { progressPercent: 50, completed: false });
  assert.deepEqual(computeWatchProgress(94, 100), { progressPercent: 94, completed: false });
  assert.deepEqual(computeWatchProgress(95, 100), { progressPercent: 95, completed: true });
  assert.deepEqual(computeWatchProgress(99, 100), { progressPercent: 99, completed: true });
  assert.deepEqual(computeWatchProgress(150, 100), { progressPercent: 100, completed: true });
  assert.deepEqual(computeWatchProgress(-10, 100), { progressPercent: 0, completed: false });
  assert.deepEqual(computeWatchProgress(2, 3), { progressPercent: 67, completed: false });
  assert.deepEqual(computeWatchProgress(1, 3), { progressPercent: 33, completed: false });
  assert.deepEqual(computeWatchProgress(10, 0), { progressPercent: 0, completed: false });
  assert.deepEqual(computeWatchProgress(10, -5), { progressPercent: 0, completed: false });
  assert.deepEqual(computeWatchProgress(Number.NaN, 100), { progressPercent: 0, completed: false });
});

test('local watch history persists, upserts, preserves snapshots, caps at 100 and clears', () => {
  const storage = createMemoryStorage();
  assert.deepEqual(readLocalWatchHistory(storage), []);

  // Storage-first calling convention.
  const afterFirst = upsertLocalWatchHistory(storage, {
    videoId: 'vid_a',
    episode: 0,
    positionSec: 30,
    durationSec: 100,
    title: '影片 A',
    coverPath: '/vod-media/a.jpg',
    watchedAtUnix: 1000,
  });
  assert.equal(afterFirst.length, 1);
  assert.equal(afterFirst[0]?.episode, 1);
  assert.equal(afterFirst[0]?.progressPercent, 30);
  assert.equal(afterFirst[0]?.completed, false);
  assert.equal(afterFirst[0]?.userUid, 'guest');
  assert.ok(storage.data.has(WATCH_HISTORY_STORAGE_KEY));

  // Item-first calling convention + snapshot preservation on upsert.
  const afterUpsert = upsertLocalWatchHistory(
    {
      videoId: 'vid_a',
      episode: 2,
      positionSec: 60,
      durationSec: 100,
      watchedAtUnix: 2000,
    },
    storage,
  );
  assert.equal(afterUpsert.length, 1);
  assert.equal(afterUpsert[0]?.episode, 2);
  assert.equal(afterUpsert[0]?.positionSec, 60);
  assert.equal(afterUpsert[0]?.progressPercent, 60);
  assert.equal(afterUpsert[0]?.title, '影片 A');
  assert.equal(afterUpsert[0]?.coverPath, '/vod-media/a.jpg');

  // Completed threshold is computed locally.
  const completed = upsertLocalWatchHistory(storage, {
    videoId: 'vid_a',
    positionSec: 96,
    durationSec: 100,
    watchedAtUnix: 3000,
  });
  assert.equal(completed[0]?.progressPercent, 96);
  assert.equal(completed[0]?.completed, true);

  // Cap at WATCH_HISTORY_MAX_ITEMS and sort newest-first.
  for (let index = 0; index < WATCH_HISTORY_MAX_ITEMS + 5; index += 1) {
    upsertLocalWatchHistory(storage, {
      videoId: `vid_cap_${index}`,
      positionSec: 10,
      durationSec: 100,
      watchedAtUnix: 4000 + index,
    });
  }
  const capped = readLocalWatchHistory(storage);
  assert.equal(capped.length, WATCH_HISTORY_MAX_ITEMS);
  assert.equal(capped[0]?.videoId, `vid_cap_${WATCH_HISTORY_MAX_ITEMS + 4}`);
  for (let index = 1; index < capped.length; index += 1) {
    assert.ok((capped[index - 1]?.watchedAtUnix ?? 0) >= (capped[index]?.watchedAtUnix ?? 0));
  }

  // Remove supports both argument orders.
  const afterRemove = removeLocalWatchHistory(storage, `vid_cap_${WATCH_HISTORY_MAX_ITEMS + 4}`);
  assert.equal(afterRemove.length, WATCH_HISTORY_MAX_ITEMS - 1);
  assert.ok(!afterRemove.some((item) => item.videoId === `vid_cap_${WATCH_HISTORY_MAX_ITEMS + 4}`));
  const removeByVideoFirst = removeLocalWatchHistory(
    `vid_cap_${WATCH_HISTORY_MAX_ITEMS + 3}`,
    storage,
  );
  assert.ok(!removeByVideoFirst.some((item) => item.videoId === `vid_cap_${WATCH_HISTORY_MAX_ITEMS + 3}`));

  // Clear removes everything.
  clearLocalWatchHistory(storage);
  assert.deepEqual(readLocalWatchHistory(storage), []);
  assert.equal(storage.data.has(WATCH_HISTORY_STORAGE_KEY), false);

  // Corrupt storage degrades to empty list.
  storage.setItem(WATCH_HISTORY_STORAGE_KEY, '{not-json');
  assert.deepEqual(readLocalWatchHistory(storage), []);
  storage.setItem(WATCH_HISTORY_STORAGE_KEY, JSON.stringify([{ videoId: '' }, null, makeItem()]));
  assert.equal(readLocalWatchHistory(storage).length, 1);
});

test('mergeWatchHistory dedupes by videoId keeping newest watchedAtUnix and sorts desc', () => {
  const remote = [
    makeItem({ videoId: 'a', watchedAtUnix: 100, title: 'remote-a' }),
    makeItem({ videoId: 'b', watchedAtUnix: 300, title: 'remote-b' }),
    makeItem({ videoId: 'd', watchedAtUnix: 500, title: 'remote-tie' }),
  ];
  const local = [
    makeItem({ videoId: 'a', watchedAtUnix: 200, title: 'local-a' }),
    makeItem({ videoId: 'c', watchedAtUnix: 150, title: 'local-c' }),
    makeItem({ videoId: 'd', watchedAtUnix: 500, title: 'local-tie' }),
  ];
  const merged = mergeWatchHistory(remote, local);
  assert.deepEqual(
    merged.map((item) => item.videoId),
    ['d', 'b', 'a', 'c'],
  );
  assert.equal(merged.find((item) => item.videoId === 'a')?.title, 'local-a');
  assert.equal(merged.find((item) => item.videoId === 'd')?.title, 'remote-tie');
  assert.deepEqual(mergeWatchHistory(undefined, null), []);
});

test('groupWatchHistoryByDate groups into 今天 / 昨天 / 更早 and omits empty groups', () => {
  const nowMs = new Date(2026, 4, 10, 12, 0, 0).getTime();
  const todaySec = Math.floor(new Date(2026, 4, 10, 9, 0, 0).getTime() / 1000);
  const yesterdaySec = Math.floor(new Date(2026, 4, 9, 21, 40, 0).getTime() / 1000);
  const earlierSec = Math.floor(new Date(2026, 3, 28, 10, 0, 0).getTime() / 1000);

  const groups = groupWatchHistoryByDate(
    [
      makeItem({ videoId: 'old', watchedAtUnix: earlierSec }),
      makeItem({ videoId: 'today-old', watchedAtUnix: todaySec }),
      makeItem({ videoId: 'yesterday', watchedAtUnix: yesterdaySec }),
      makeItem({ videoId: 'today-new', watchedAtUnix: todaySec + 600 }),
    ],
    nowMs,
  );
  assert.deepEqual(
    groups.map((group) => group.label),
    ['今天', '昨天', '更早'],
  );
  assert.deepEqual(
    groups[0]?.items.map((item) => item.videoId),
    ['today-new', 'today-old'],
  );
  assert.deepEqual(
    groups[1]?.items.map((item) => item.videoId),
    ['yesterday'],
  );
  assert.deepEqual(
    groups[2]?.items.map((item) => item.videoId),
    ['old'],
  );

  const onlyToday = groupWatchHistoryByDate(
    [makeItem({ videoId: 'today', watchedAtUnix: todaySec })],
    nowMs,
  );
  assert.deepEqual(
    onlyToday.map((group) => group.label),
    ['今天'],
  );
  assert.deepEqual(groupWatchHistoryByDate([], nowMs), []);
});

test('resolveResumePosition honors explicit ?t=, same-episode unfinished breakpoints and safety guards', () => {
  // Explicit URL time always wins (including string and fractional values).
  assert.equal(resolveResumePosition(120.8, null, 1), 120);
  assert.equal(resolveResumePosition('90.5', null, 1), 90);
  assert.equal(
    resolveResumePosition('45', makeItem({ episode: 3, positionSec: 300 }), 3),
    45,
  );

  // Falls back to saved breakpoint when same episode, unfinished, >=5s, far from end.
  assert.equal(
    resolveResumePosition(undefined, makeItem({ episode: 2, positionSec: 120.9, durationSec: 600 }), 2),
    120,
  );
  assert.equal(
    resolveResumePosition('', makeItem({ episode: 1, positionSec: 5, durationSec: 600 }), 1),
    5,
  );

  // No resume when missing, different episode, completed, too early, too close to end, or invalid.
  assert.equal(resolveResumePosition(undefined, null, 1), 0);
  assert.equal(resolveResumePosition('abc', null, 1), 0);
  assert.equal(
    resolveResumePosition(undefined, makeItem({ episode: 2, positionSec: 120, durationSec: 600 }), 1),
    0,
  );
  assert.equal(
    resolveResumePosition(undefined, makeItem({ completed: true, positionSec: 120, durationSec: 600 }), 1),
    0,
  );
  assert.equal(
    resolveResumePosition(undefined, makeItem({ positionSec: 4, durationSec: 600 }), 1),
    0,
  );
  assert.equal(
    resolveResumePosition(undefined, makeItem({ positionSec: 595, durationSec: 600 }), 1),
    0,
  );
  assert.equal(
    resolveResumePosition(undefined, makeItem({ positionSec: 590, durationSec: 600 }), 1),
    590,
  );
  assert.equal(
    resolveResumePosition(undefined, makeItem({ positionSec: 600, durationSec: 600 }), 1),
    0,
  );
});

test('formatRelativeWatchTime formats 刚刚 / 分钟 / 小时 / 昨天 / MM-DD HH:mm', () => {
  const nowMs = new Date(2026, 4, 10, 12, 0, 0).getTime();
  const sec = (date: Date): number => Math.floor(date.getTime() / 1000);

  assert.equal(formatRelativeWatchTime(sec(new Date(nowMs - 30_000)), nowMs), '刚刚');
  assert.equal(formatRelativeWatchTime(sec(new Date(nowMs - 10 * 60_000)), nowMs), '10 分钟前');
  assert.equal(formatRelativeWatchTime(sec(new Date(nowMs - 2 * 3600_000)), nowMs), '2 小时前');
  assert.equal(
    formatRelativeWatchTime(sec(new Date(2026, 4, 9, 21, 40, 0)), nowMs),
    '昨天 21:40',
  );
  assert.equal(
    formatRelativeWatchTime(sec(new Date(2026, 3, 28, 9, 5, 0)), nowMs),
    '04-28 09:05',
  );
  assert.equal(formatRelativeWatchTime(0, nowMs), '');
});
