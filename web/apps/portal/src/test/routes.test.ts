import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  NAV_ITEMS,
  buildLinkMicPath,
  buildLivePath,
  buildVodPath,
  isNavItemActive,
  matchRoute,
  parseQueryString,
  resolveNavSection,
} from '../lib/routes.ts';

test('parseQueryString parses with and without leading question mark', () => {
  assert.deepEqual(parseQueryString('?a=1&b=hello%20world&empty='), {
    a: '1',
    b: 'hello world',
    empty: '',
  });
  assert.deepEqual(parseQueryString('ep=3&q=%E6%98%9F%E9%99%85'), {
    ep: '3',
    q: '星际',
  });
  assert.deepEqual(parseQueryString(''), {});
});

test('matchRoute resolves static and dynamic routes', () => {
  const home = matchRoute('/', '');
  assert.equal(home.name, 'home');
  assert.deepEqual(home.params, {});
  assert.equal(home.pathname, '/');

  const live = matchRoute('/live', '?room=1');
  assert.equal(live.name, 'live');
  assert.equal(live.query.room, '1');

  const liveRoom = matchRoute('/live/room_882941/', '');
  assert.equal(liveRoom.name, 'liveRoom');
  assert.equal(liveRoom.pathname, '/live/room_882941');
  assert.equal(liveRoom.params.roomId, 'room_882941');

  const encodedLive = matchRoute('/live/room%20one');
  assert.equal(encodedLive.params.roomId, 'room one');

  const vod = matchRoute('/vod');
  assert.equal(vod.name, 'vod');

  const vodDetail = matchRoute('/vod/vod_demo_star_03', '?ep=4');
  assert.equal(vodDetail.name, 'vodDetail');
  assert.equal(vodDetail.params.videoId, 'vod_demo_star_03');
  assert.equal(vodDetail.query.ep, '4');
  assert.equal(vodDetail.search, '?ep=4');

  const history = matchRoute('/history');
  assert.equal(history.name, 'history');
  assert.deepEqual(history.params, {});

  assert.equal(matchRoute('/studio/upload').name, 'upload');
  assert.equal(matchRoute('/studio/live').name, 'liveStudio');
  assert.equal(matchRoute('/monitor/qoe').name, 'qoe');
  const linkMic = matchRoute('/link-mic');
  assert.equal(linkMic.name, 'linkMic');
  assert.deepEqual(linkMic.params, {});
  const linkMicRoom = matchRoute('/link-mic/room_882941/', '?micUid=guest_peer2');
  assert.equal(linkMicRoom.name, 'linkMicRoom');
  assert.equal(linkMicRoom.pathname, '/link-mic/room_882941');
  assert.equal(linkMicRoom.params.roomId, 'room_882941');
  assert.equal(linkMicRoom.query.micUid, 'guest_peer2');
  const encodedLinkMic = matchRoute('/link-mic/room%20one');
  assert.equal(encodedLinkMic.name, 'linkMicRoom');
  assert.equal(encodedLinkMic.params.roomId, 'room one');
  const malformedLinkMic = matchRoute('/link-mic/%E0%A4%A');
  assert.equal(malformedLinkMic.name, 'linkMicRoom');
  assert.equal(malformedLinkMic.params.roomId, '%E0%A4%A');
  assert.equal(matchRoute('/unknown/path').name, 'notFound');
  assert.equal(matchRoute('').name, 'home');
});

test('matchRoute tolerates malformed percent encoding', () => {
  const matched = matchRoute('/live/%E0%A4%A');
  assert.equal(matched.name, 'liveRoom');
  assert.equal(matched.params.roomId, '%E0%A4%A');
});

test('buildLivePath and buildVodPath generate stable URLs', () => {
  assert.equal(buildLivePath(), '/live');
  assert.equal(buildLivePath(''), '/live');
  assert.equal(buildLivePath('room_882941'), '/live/room_882941');
  assert.equal(buildLivePath('room/with space'), '/live/room%2Fwith%20space');

  assert.equal(buildVodPath(), '/vod');
  assert.equal(buildVodPath('vod_demo_star_03'), '/vod/vod_demo_star_03');
  assert.equal(buildVodPath('vod_demo_star_03', 4), '/vod/vod_demo_star_03?ep=4');
  assert.equal(buildVodPath('vod_demo_star_03', 0), '/vod/vod_demo_star_03');
  assert.equal(buildVodPath('vod_demo_star_03', Number.NaN), '/vod/vod_demo_star_03');
  // Third parameter appends &t= preserving 2-argument backward compatibility.
  assert.equal(
    buildVodPath('vod_demo_star_03', 4, 125.9),
    '/vod/vod_demo_star_03?ep=4&t=125',
  );
  assert.equal(
    buildVodPath('vod_demo_star_03', undefined, 90.8),
    '/vod/vod_demo_star_03?t=90',
  );
  assert.equal(
    buildVodPath('vod_demo_star_03', 0, 0),
    '/vod/vod_demo_star_03',
  );
  assert.equal(
    buildVodPath('vod_demo_star_03', Number.NaN, Number.NaN),
    '/vod/vod_demo_star_03',
  );
});

test('buildLinkMicPath generates studio root, room and guest invite URLs', () => {
  assert.equal(buildLinkMicPath(), '/link-mic');
  assert.equal(buildLinkMicPath(''), '/link-mic');
  assert.equal(buildLinkMicPath('   '), '/link-mic');
  assert.equal(buildLinkMicPath('room_882941'), '/link-mic/room_882941');
  assert.equal(buildLinkMicPath('room/with space'), '/link-mic/room%2Fwith%20space');
  assert.equal(
    buildLinkMicPath('room_882941', 'guest_peer2'),
    '/link-mic/room_882941?micUid=guest_peer2',
  );
  assert.equal(
    buildLinkMicPath('room_882941', ''),
    '/link-mic/room_882941',
  );
  assert.equal(
    buildLinkMicPath('room_882941', '   '),
    '/link-mic/room_882941',
  );
  assert.equal(
    buildLinkMicPath('room_882941', 'guest a/b'),
    '/link-mic/room_882941?micUid=guest%20a%2Fb',
  );
  // guestId without roomId cannot form a room-scoped invite URL.
  assert.equal(buildLinkMicPath(undefined, 'guest_peer2'), '/link-mic');
});

test('resolveNavSection maps routes to navigation sections', () => {
  assert.equal(resolveNavSection('home'), 'home');
  assert.equal(resolveNavSection('live'), 'live');
  assert.equal(resolveNavSection('liveRoom'), 'live');
  assert.equal(resolveNavSection('linkMic'), 'linkMic');
  assert.equal(resolveNavSection('linkMicRoom'), 'linkMic');
  assert.equal(resolveNavSection('vod'), 'vod');
  assert.equal(resolveNavSection('vodDetail'), 'vod');
  assert.equal(resolveNavSection('history'), 'history');
  assert.equal(resolveNavSection('upload'), 'upload');
  assert.equal(resolveNavSection('liveStudio'), 'liveStudio');
  assert.equal(resolveNavSection('qoe'), 'qoe');
  assert.equal(resolveNavSection('notFound'), null);
});

test('NAV_ITEMS and isNavItemActive cover all sections', () => {
  assert.equal(NAV_ITEMS.length, 8);
  assert.deepEqual(
    NAV_ITEMS.map((item) => item.section),
    ['home', 'live', 'linkMic', 'vod', 'history', 'upload', 'liveStudio', 'qoe'],
  );
  const liveIndex = NAV_ITEMS.findIndex((item) => item.section === 'live');
  const linkMicIndex = NAV_ITEMS.findIndex((item) => item.section === 'linkMic');
  assert.equal(linkMicIndex, liveIndex + 1);
  assert.equal(NAV_ITEMS[linkMicIndex]?.label, '连麦测试');
  assert.equal(NAV_ITEMS[linkMicIndex]?.to, '/link-mic');
  const vodIndex = NAV_ITEMS.findIndex((item) => item.section === 'vod');
  const historyIndex = NAV_ITEMS.findIndex((item) => item.section === 'history');
  const uploadIndex = NAV_ITEMS.findIndex((item) => item.section === 'upload');
  assert.ok(vodIndex >= 0 && historyIndex === vodIndex + 1 && uploadIndex === historyIndex + 1);
  assert.equal(NAV_ITEMS[historyIndex]?.label, '历史');
  assert.equal(NAV_ITEMS[historyIndex]?.to, '/history');

  const liveRoomRoute = matchRoute('/live/room_1');
  const activeLabels = NAV_ITEMS.filter((item) => isNavItemActive(item, liveRoomRoute)).map(
    (item) => item.label,
  );
  assert.deepEqual(activeLabels, ['直播']);

  const linkMicRoute = matchRoute('/link-mic/room_1');
  const linkMicActiveLabels = NAV_ITEMS.filter((item) =>
    isNavItemActive(item, linkMicRoute),
  ).map((item) => item.label);
  assert.deepEqual(linkMicActiveLabels, ['连麦测试']);
  assert.equal(isNavItemActive(NAV_ITEMS[linkMicIndex]!, matchRoute('/link-mic')), true);
  assert.equal(isNavItemActive(NAV_ITEMS[linkMicIndex]!, liveRoomRoute), false);

  const historyRoute = matchRoute('/history');
  assert.equal(isNavItemActive(NAV_ITEMS[historyIndex]!, historyRoute), true);
  assert.equal(
    NAV_ITEMS.filter((item) => isNavItemActive(item, historyRoute)).map((item) => item.label).join(','),
    '历史',
  );

  const uploadRoute = matchRoute('/studio/upload');
  assert.equal(isNavItemActive(NAV_ITEMS[uploadIndex]!, uploadRoute), true);
  assert.equal(isNavItemActive(NAV_ITEMS[0]!, uploadRoute), false);
  assert.equal(isNavItemActive(NAV_ITEMS[0]!, matchRoute('/missing')), false);
});
