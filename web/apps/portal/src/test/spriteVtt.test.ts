import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  findSpriteCueAtTime,
  isSpriteVttUrl,
  parseSpriteVtt,
} from '../utils/spriteVtt.ts';
import type { SpriteVttCue } from '../utils/spriteVtt.ts';

const VTT_URL = '/minio-vod/vod-media/vid_42/sprites/sprites.vtt';

test('isSpriteVttUrl recognizes .vtt sprite sheets only', () => {
  assert.equal(isSpriteVttUrl('/minio-vod/vod-media/vid_42/sprites/sprites.vtt'), true);
  assert.equal(isSpriteVttUrl('sprites.vtt'), true);
  assert.equal(isSpriteVttUrl('https://cdn.test/vod/sprites.VTT?v=1#frag'), true);
  assert.equal(isSpriteVttUrl('/minio-vod/vod-media/vid_42/sprite.jpg'), false);
  assert.equal(isSpriteVttUrl('/minio-vod/vod-media/vid_42/sprite_01.jpg?x=1'), false);
  assert.equal(isSpriteVttUrl(''), false);
  assert.equal(isSpriteVttUrl('   '), false);
});

test('parseSpriteVtt parses multi-page WebVTT cues and resolves relative image URLs', () => {
  const vtt = [
    'WEBVTT',
    '',
    'Cue-1',
    '00:00:00.000 --> 00:00:05.000',
    'sprite_01.jpg#xywh=0,0,160,90',
    '',
    '00:00:05.000 --> 00:00:10.000 align:start',
    'sprite_01.jpg#xywh=160,0,160,90',
    '',
    '00:10.000 --> 00:15.000',
    'sprite_02.jpg#xywh=0,0,160,90',
    '',
  ].join('\r\n');

  const cues = parseSpriteVtt(vtt, VTT_URL);
  assert.equal(cues.length, 3);
  assert.deepEqual(cues[0], {
    startSec: 0,
    endSec: 5,
    imageUrl: '/minio-vod/vod-media/vid_42/sprites/sprite_01.jpg',
    x: 0,
    y: 0,
    w: 160,
    h: 90,
  });
  assert.deepEqual(cues[1], {
    startSec: 5,
    endSec: 10,
    imageUrl: '/minio-vod/vod-media/vid_42/sprites/sprite_01.jpg',
    x: 160,
    y: 0,
    w: 160,
    h: 90,
  });
  assert.deepEqual(cues[2], {
    startSec: 10,
    endSec: 15,
    imageUrl: '/minio-vod/vod-media/vid_42/sprites/sprite_02.jpg',
    x: 0,
    y: 0,
    w: 160,
    h: 90,
  });
});

test('parseSpriteVtt resolves subdirectory, root-relative and absolute image URLs', () => {
  const vtt = [
    'WEBVTT',
    '',
    '00:00:00.000 --> 00:00:05.000',
    'pages/sprite_01.jpg#xywh=1,2,3,4',
    '',
    '00:00:05.000 --> 00:00:10.000',
    '../shared/sprite_02.jpg#xywh=5,6,7,8',
    '',
    '00:00:10.000 --> 00:00:15.000',
    '/assets/sprite_03.jpg#xywh=9,10,11,12',
    '',
    '00:00:15.000 --> 00:00:20.000',
    'https://cdn.example.test/vod/sprite_04.jpg#xywh=13,14,15,16',
    '',
  ].join('\n');

  const cues = parseSpriteVtt(vtt, 'https://portal.test/minio-vod/vod/vid_42/sprites.vtt');
  assert.equal(cues.length, 4);
  assert.equal(cues[0]?.imageUrl, 'https://portal.test/minio-vod/vod/vid_42/pages/sprite_01.jpg');
  assert.equal(cues[1]?.imageUrl, 'https://portal.test/minio-vod/vod/shared/sprite_02.jpg');
  assert.equal(cues[2]?.imageUrl, 'https://portal.test/assets/sprite_03.jpg');
  assert.equal(cues[3]?.imageUrl, 'https://cdn.example.test/vod/sprite_04.jpg');

  const relativeCues = parseSpriteVtt(
    ['WEBVTT', '', '00:00:00.000 --> 00:00:05.000', 'pages/sprite_01.jpg#xywh=1,2,3,4'].join('\n'),
    '/minio-vod/vod/sprite.vtt?version=2',
  );
  assert.equal(relativeCues[0]?.imageUrl, '/minio-vod/vod/pages/sprite_01.jpg');
});

test('parseSpriteVtt tolerates malformed lines without dropping valid cues', () => {
  const vtt = [
    'WEBVTT',
    'NOTE this is a comment',
    'not a timing line --> 00:00:05.000',
    'sprite_01.jpg#xywh=0,0,160,90',
    '',
    '00:00:00.000 --> 00:00:05.000',
    'sprite_01.jpg#xywh=0,0,160,90',
    '',
    '00:00:05.000 --> 00:00:10.000',
    'missing sprite marker',
    '',
    '00:00:10.000 --> 00:00:15.000',
    'sprite_02.jpg#xywh=0,0,0,90',
    '',
    '00:00:15.000 --> 00:00:20.000',
    'sprite_03.jpg#xywh=bad,values',
    '',
    '00:00:20.000 --> 00:00:15.000',
    'sprite_04.jpg#xywh=0,0,160,90',
    '',
    '00:00:20.000 --> 00:00:25.000',
    'sprite_05.jpg#xywh=10,20,160,90',
    '',
  ].join('\n');

  const cues = parseSpriteVtt(vtt, VTT_URL);
  assert.equal(cues.length, 2);
  assert.equal(cues[0]?.imageUrl, '/minio-vod/vod-media/vid_42/sprites/sprite_01.jpg');
  assert.equal(cues[1]?.imageUrl, '/minio-vod/vod-media/vid_42/sprites/sprite_05.jpg');
  assert.equal(cues[1]?.x, 10);
  assert.equal(cues[1]?.y, 20);
  assert.deepEqual(parseSpriteVtt('', VTT_URL), []);
  assert.deepEqual(parseSpriteVtt('WEBVTT\n\nnot valid', VTT_URL), []);
});

test('findSpriteCueAtTime hits cues and clamps first/last boundaries', () => {
  const cues: SpriteVttCue[] = [
    {
      startSec: 0,
      endSec: 5,
      imageUrl: '/sprites/sprite_01.jpg',
      x: 0,
      y: 0,
      w: 160,
      h: 90,
    },
    {
      startSec: 5,
      endSec: 10,
      imageUrl: '/sprites/sprite_01.jpg',
      x: 160,
      y: 0,
      w: 160,
      h: 90,
    },
    {
      startSec: 10,
      endSec: 15,
      imageUrl: '/sprites/sprite_02.jpg',
      x: 0,
      y: 0,
      w: 160,
      h: 90,
    },
  ];

  assert.equal(findSpriteCueAtTime(cues, -3)?.imageUrl, '/sprites/sprite_01.jpg');
  assert.equal(findSpriteCueAtTime(cues, -3)?.x, 0);
  assert.equal(findSpriteCueAtTime(cues, 0)?.x, 0);
  assert.equal(findSpriteCueAtTime(cues, 4.999)?.x, 0);
  assert.equal(findSpriteCueAtTime(cues, 5)?.x, 160);
  assert.equal(findSpriteCueAtTime(cues, 9.5)?.x, 160);
  assert.equal(findSpriteCueAtTime(cues, 10)?.imageUrl, '/sprites/sprite_02.jpg');
  assert.equal(findSpriteCueAtTime(cues, 15)?.imageUrl, '/sprites/sprite_02.jpg');
  assert.equal(findSpriteCueAtTime(cues, 999)?.imageUrl, '/sprites/sprite_02.jpg');
  assert.equal(findSpriteCueAtTime(cues, 999)?.x, 0);
  assert.equal(findSpriteCueAtTime([], 3), null);
});
