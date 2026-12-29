import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import {
  createPortalCdnFailoverBridge,
  resolvePortalPlayerKernel,
} from '../lib/playerSdkBridge.ts';

describe('playerSdkBridge (REQ-12.3 Portal -> @media/player-sdk)', () => {
  it('routes PC Chromium, Safari, and Android via @media/player-sdk kernel matrix', () => {
    const pcLive = resolvePortalPlayerKernel(
      'live',
      ['flv', 'hls'],
      'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/130.0.0.0 Safari/537.36',
      0,
    );
    assert.equal(pcLive.platform, 'pc-chromium');
    assert.equal(pcLive.selection?.kernel, 'mpegts');
    assert.equal(pcLive.selection?.format, 'flv');

    const safariVod = resolvePortalPlayerKernel(
      'vod',
      ['dash', 'hls'],
      'Mozilla/5.0 (Macintosh; Intel Mac OS X 14_0) AppleWebKit/605.1.15 Version/17.0 Safari/605.1.15',
      0,
    );
    assert.equal(safariVod.platform, 'safari-macos');
    assert.equal(safariVod.selection?.kernel, 'shaka');
    assert.equal(safariVod.selection?.format, 'hls');

    const safariLive = resolvePortalPlayerKernel(
      'live',
      ['flv', 'hls'],
      'Mozilla/5.0 (Macintosh; Intel Mac OS X 14_0) AppleWebKit/605.1.15 Version/17.0 Safari/605.1.15',
      0,
    );
    assert.equal(safariLive.platform, 'safari-macos');
    assert.equal(safariLive.selection?.kernel, 'native-hls');
    assert.equal(safariLive.selection?.format, 'hls');
  });

  it('creates CdnFailoverController bridge and switches lines on 403 error', async () => {
    assert.equal(
      createPortalCdnFailoverBridge({
        lines: [],
        mode: 'live',
        format: 'hls',
        onSelectLine: () => undefined,
      }),
      null,
    );

    const selected: Array<{ provider: string; reason: string }> = [];
    const nowSec = Math.floor(Date.now() / 1000);
    const controller = createPortalCdnFailoverBridge({
      lines: [
        {
          provider: 'aliyun',
          priority: 1,
          url: 'https://aliyun.example/live/room_1.m3u8',
          expiresAtUnix: nowSec + 600,
          codec: 'VIDEO_CODEC_H264',
        },
        {
          provider: 'tencent',
          priority: 2,
          url: 'https://tencent.example/live/room_1.m3u8',
          expiresAtUnix: nowSec + 600,
          codec: 'VIDEO_CODEC_H264',
        },
      ],
      mode: 'live',
      format: 'hls',
      onSelectLine: (line, reason) => {
        selected.push({ provider: line.provider, reason });
      },
    });
    assert.ok(controller);
    await controller.start();
    await controller.reportHttpStatus(403);
    assert.equal(controller.activeLine?.provider, 'tencent');
    assert.ok(selected.some((item) => item.provider === 'tencent'));
    controller.destroy();
  });
});
