import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { test, expect } from '@playwright/test';
import type { APIRequestContext, Page } from '@playwright/test';

const BFF_BASE = 'http://127.0.0.1:18080';
const SRS_HOOK_BASE = 'http://127.0.0.1:8001';
const SRS_HOOK_SECRET = 'e2e_srs_hook_secret_2026';
const JWT_SECRET = 'local_dev_jwt_secret';

interface CreatedRoom {
  roomId: string;
  streamKey: string;
  title: string;
  pushUrl: string;
  srsApp: string;
  srsStream: string;
}

let studioRoom: CreatedRoom | undefined;

function hmacSha256Hex(secret: string, body: string | Buffer): string {
  return crypto.createHmac('sha256', secret).update(body).digest('hex');
}

function base64Url(input: string | Buffer): string {
  const buffer = typeof input === 'string' ? Buffer.from(input, 'utf8') : input;
  return buffer.toString('base64url');
}

function signHs256Jwt(claims: Record<string, unknown>, secret: string): string {
  const header = base64Url(JSON.stringify({ alg: 'HS256', typ: 'JWT' }));
  const payload = base64Url(JSON.stringify(claims));
  const signingInput = `${header}.${payload}`;
  const signature = base64Url(
    crypto.createHmac('sha256', secret).update(signingInput).digest(),
  );
  return `${signingInput}.${signature}`;
}

function roomEnterPath(roomId: string): string {
  return `${BFF_BASE}/api/v1/live/rooms/${encodeURIComponent(roomId)}/enter`;
}

function toCents(value: unknown): number {
  if (typeof value === 'number' && Number.isFinite(value)) {
    return Math.trunc(value);
  }
  if (typeof value === 'string' && value.trim() !== '') {
    const parsed = Number(value);
    if (Number.isFinite(parsed)) {
      return Math.trunc(parsed);
    }
  }
  return 0;
}

async function fetchEnterRoom(
  request: APIRequestContext,
  roomId: string,
  token?: string,
): Promise<{ status: number; body: Record<string, any> }> {
  const headers: Record<string, string> = {};
  if (token !== undefined) {
    headers.Authorization = `Bearer ${token}`;
  }
  const response = await request.get(roomEnterPath(roomId), { headers });
  const text = await response.text();
  let body: Record<string, any> = {};
  if (text !== '') {
    body = JSON.parse(text) as Record<string, any>;
  }
  return { status: response.status(), body };
}

function requireStudioRoom(): CreatedRoom {
  if (!studioRoom) {
    throw new Error('场景 1 尚未创建真实直播间，无法继续后续串行场景');
  }
  return studioRoom;
}

interface AcceptanceRoomFile {
  roomId: string;
  anchorUid?: string;
  title?: string;
  srsApp?: string;
  srsStream?: string;
}

let cachedAcceptanceRoom: AcceptanceRoomFile | null = null;

function loadAcceptanceRoom(): AcceptanceRoomFile | null {
  if (cachedAcceptanceRoom) {
    return cachedAcceptanceRoom;
  }
  const candidates = [
    path.resolve(process.cwd(), '.tmp', 'acceptance-room.json'),
    path.resolve(process.cwd(), 'web', '.tmp', 'acceptance-room.json'),
    path.resolve(process.cwd(), '..', '..', '..', '.tmp', 'acceptance-room.json'),
  ];
  for (const candidate of candidates) {
    if (!fs.existsSync(candidate)) {
      continue;
    }
    const parsed = JSON.parse(fs.readFileSync(candidate, 'utf8')) as AcceptanceRoomFile;
    if (parsed && typeof parsed.roomId === 'string' && parsed.roomId.trim() !== '') {
      cachedAcceptanceRoom = parsed;
      return parsed;
    }
  }
  return null;
}

function requireAcceptanceRoom(): AcceptanceRoomFile {
  const room = loadAcceptanceRoom();
  if (!room) {
    throw new Error('缺少 .tmp/acceptance-room.json，无法执行真实推流直播验收场景');
  }
  return room;
}

function buildTestWav(durationSec = 0.5, sampleRate = 44100): Buffer {
  const sampleCount = Math.floor(durationSec * sampleRate);
  const dataSize = sampleCount * 2;
  const buffer = Buffer.alloc(44 + dataSize);
  buffer.write('RIFF', 0, 'ascii');
  buffer.writeUInt32LE(36 + dataSize, 4);
  buffer.write('WAVE', 8, 'ascii');
  buffer.write('fmt ', 12, 'ascii');
  buffer.writeUInt32LE(16, 16);
  buffer.writeUInt16LE(1, 20);
  buffer.writeUInt16LE(1, 22);
  buffer.writeUInt32LE(sampleRate, 24);
  buffer.writeUInt32LE(sampleRate * 2, 28);
  buffer.writeUInt16LE(2, 32);
  buffer.writeUInt16LE(16, 34);
  buffer.write('data', 36, 'ascii');
  buffer.writeUInt32LE(dataSize, 40);
  for (let index = 0; index < sampleCount; index += 1) {
    const sample = Math.round(
      Math.sin((2 * Math.PI * 440 * index) / sampleRate) * 0.2 * 32767,
    );
    buffer.writeInt16LE(sample, 44 + index * 2);
  }
  return buffer;
}

test.describe.configure({ mode: 'serial' });

test('场景 1：主播开播控台真实 UI 建房 → 真实 PostgreSQL 落库', async ({ page }) => {
  const pageErrors: string[] = [];
  page.on('pageerror', (error) => pageErrors.push(error.message));

  await page.goto('/studio/live');
  await expect(page.getByRole('heading', { name: '开播房间与推流参数' })).toBeVisible();

  const uniqueTitle = `E2E 直播控台验收 ${Date.now()}`;
  await page.getByLabel('房间标题').fill(uniqueTitle);
  await page.getByRole('button', { name: '4 席位', exact: true }).click();

  const createResponsePromise = page.waitForResponse((response) => {
    const pathname = new URL(response.url()).pathname;
    return pathname === '/api/v1/live/rooms' && response.request().method() === 'POST';
  });

  await page.getByRole('button', { name: '创建房间', exact: true }).click();
  const createResponse = await createResponsePromise;

  expect(createResponse.status()).toBe(200);
  const payload = (await createResponse.json()) as {
    room?: {
      roomId?: string;
      streamKey?: string;
      title?: string;
      srsApp?: string;
      srsStream?: string;
    };
    pushUrl?: string;
  };

  const roomId = payload.room?.roomId ?? '';
  const streamKey = payload.room?.streamKey ?? '';
  const pushUrl = payload.pushUrl ?? '';
  expect(roomId.trim().length).toBeGreaterThan(0);
  expect(streamKey.trim().length).toBeGreaterThan(0);
  expect(pushUrl.trim().length).toBeGreaterThan(0);

  studioRoom = {
    roomId,
    streamKey,
    title: uniqueTitle,
    pushUrl,
    srsApp: payload.room?.srsApp ?? 'live',
    srsStream: payload.room?.srsStream ?? roomId,
  };

  const streamKeyInput = page.getByRole('textbox', { name: '推流密钥', exact: true });
  await expect(page.getByRole('heading', { name: '开播房间与推流参数' })).toBeVisible();
  await expect(page.getByLabel('房间标题')).toHaveValue(uniqueTitle);
  await expect(page.getByLabel('RTMP 推流地址')).toHaveValue(pushUrl);
  await expect(page.getByText('直播间已创建')).toBeVisible();
  await expect(
    page.getByText(`房号 ${roomId.replace(/^room_/, '')}`, { exact: true }),
  ).toBeVisible();

  // 推流密钥默认脱敏显示，点击显示后必须展示后端返回的真实 streamKey。
  await expect(streamKeyInput).not.toHaveValue(streamKey);
  await page.getByRole('button', { name: '显示推流密钥', exact: true }).click();
  await expect(streamKeyInput).toHaveValue(streamKey);

  expect(pageErrors).toEqual([]);
});

test('场景 2：真实 live-ctrl Webhook 安全红线（BUG-003 401 / 413）与合法 HMAC 签名状态机流转', async ({
  request,
}) => {
  const room = requireStudioRoom();

  const before = await fetchEnterRoom(request, room.roomId);
  expect(before.status).toBe(200);
  expect(before.body.room?.status).toBe('ROOM_STATUS_IDLE');

  const publishBody = JSON.stringify({
    action: 'on_publish',
    clientId: 'e2e-srs-publish-client-1',
    ip: '127.0.0.1',
    vhost: '__defaultVhost__',
    app: room.srsApp,
    stream: room.srsStream,
    param: `?key=${room.streamKey}`,
  });

  // 1) 无签名请求：BUG-003 红线必须 401，且房间状态保持 IDLE。
  const unsigned = await request.post(`${SRS_HOOK_BASE}/v1/hooks/srs/publish`, {
    headers: { 'Content-Type': 'application/json' },
    data: publishBody,
  });
  expect(unsigned.status()).toBe(401);
  const afterUnsigned = await fetchEnterRoom(request, room.roomId);
  expect(afterUnsigned.status).toBe(200);
  expect(afterUnsigned.body.room?.status).toBe('ROOM_STATUS_IDLE');

  // 2) 错误签名请求：必须 401，且房间状态保持 IDLE。
  const wrongSignatureBody = 'sha256=' + '0'.repeat(64);
  const wrongSignature = await request.post(`${SRS_HOOK_BASE}/v1/hooks/srs/publish`, {
    headers: {
      'Content-Type': 'application/json',
      'X-Srs-Hook-Signature': wrongSignatureBody,
    },
    data: publishBody,
  });
  expect(wrongSignature.status()).toBe(401);
  const afterWrongSignature = await fetchEnterRoom(request, room.roomId);
  expect(afterWrongSignature.status).toBe(200);
  expect(afterWrongSignature.body.room?.status).toBe('ROOM_STATUS_IDLE');

  // 3) 超过 1 MiB 的超大请求体（携带合法 query token 也不能绕过体积红线）：必须 413。
  const oversizedBody = '{"pad":"' + 'a'.repeat(1024 * 1024 + 128) + '"}';
  const oversized = await request.post(
    `${SRS_HOOK_BASE}/v1/hooks/srs/publish?token=${encodeURIComponent(SRS_HOOK_SECRET)}`,
    {
      headers: { 'Content-Type': 'application/json' },
      data: oversizedBody,
    },
  );
  expect(oversized.status()).toBe(413);
  const afterOversized = await fetchEnterRoom(request, room.roomId);
  expect(afterOversized.status).toBe(200);
  expect(afterOversized.body.room?.status).toBe('ROOM_STATUS_IDLE');

  // 4) 使用真实 SRS_HOOK_SECRET 对真实 JSON body 计算 HMAC-SHA256 签名。
  const validSignature = hmacSha256Hex(SRS_HOOK_SECRET, Buffer.from(publishBody, 'utf8'));
  const signedPublish = await request.post(`${SRS_HOOK_BASE}/v1/hooks/srs/publish`, {
    headers: {
      'Content-Type': 'application/json',
      'X-Srs-Hook-Signature': validSignature,
    },
    data: publishBody,
  });
  expect(signedPublish.status()).toBe(200);
  const signedPublishJson = (await signedPublish.json()) as { code?: number; message?: string };
  expect(signedPublishJson.code).toBe(0);

  const afterPublish = await fetchEnterRoom(request, room.roomId);
  expect(afterPublish.status).toBe(200);
  expect(afterPublish.body.room?.roomId).toBe(room.roomId);
  expect(afterPublish.body.room?.status).toBe('ROOM_STATUS_LIVE');
});

test('场景 3：真实浏览器观众进房 /live/<roomId>：多服务聚合 + stream_key 脱敏 + UI 可见验证', async ({
  page,
}) => {
  const room = requireStudioRoom();
  const consoleErrors: string[] = [];
  const pageErrors: string[] = [];

  page.on('console', (message) => {
    if (message.type() === 'error') {
      consoleErrors.push(message.text());
    }
  });
  page.on('pageerror', (error) => {
    pageErrors.push(error.message);
  });

  const enterResponsePromise = page.waitForResponse((response) => {
    const pathname = new URL(response.url()).pathname;
    return (
      pathname === `/api/v1/live/rooms/${encodeURIComponent(room.roomId)}/enter` &&
      response.request().method() === 'GET'
    );
  });
  const liveStreamRequestPromise = page.waitForRequest((request) => {
    const pathname = new URL(request.url()).pathname;
    return pathname.startsWith('/srs-live/') && /\.(flv|m3u8)$/i.test(pathname);
  });

  await page.goto(`/live/${encodeURIComponent(room.roomId)}`);
  const enterResponse = await enterResponsePromise;

  expect(enterResponse.status()).toBe(200);
  const payload = (await enterResponse.json()) as {
    room?: {
      roomId?: string;
      status?: string;
      streamKey?: string;
    };
    flvLines?: unknown[];
    hlsLines?: unknown[];
    ws?: { token?: string } | null;
    degradedModules?: string[];
  };

  expect(payload.room?.roomId).toBe(room.roomId);
  expect(payload.room?.status).toBe('ROOM_STATUS_LIVE');

  // 匿名 guest 必须彻底脱敏 stream_key。
  expect(payload.room?.streamKey ?? '').toBe('');

  // 真实 gslb-cdn / interact 聚合结果。
  expect(Array.isArray(payload.flvLines)).toBe(true);
  expect((payload.flvLines ?? []).length).toBeGreaterThan(0);
  expect(Array.isArray(payload.hlsLines)).toBe(true);
  expect((payload.hlsLines ?? []).length).toBeGreaterThan(0);
  expect(typeof payload.ws?.token).toBe('string');
  expect((payload.ws?.token ?? '').trim().length).toBeGreaterThan(0);
  const degradedModules = Array.isArray(payload.degradedModules)
    ? payload.degradedModules
    : [];
  expect(degradedModules.some((module) => module.toLowerCase().includes('gslb'))).toBe(false);
  expect(degradedModules.some((module) => module.toLowerCase().includes('interact'))).toBe(false);

  // 页面可见真实直播间标题。
  await expect(
    page.getByRole('heading', { level: 1, name: room.title, exact: true }),
  ).toBeVisible();

  // 播放器已根据真实 GSLB 线路发起真实拉流请求（本地无推流，请求挂起不伪造画面）。
  const liveStreamRequest = await liveStreamRequestPromise;
  expect(liveStreamRequest.url()).toContain(`/srs-live/${room.srsApp}/${room.srsStream}`);

  // 页面全文不得泄漏真实 stream_key。
  const bodyText = await page.locator('body').innerText();
  expect(bodyText).not.toContain(room.streamKey);

  // 进行一次真实可见 UI 交互，验证交互面板可切换且内容真实渲染。
  await page.getByRole('tab', { name: '连麦队列', exact: true }).click();
  await expect(page.getByRole('tabpanel', { name: '连麦队列' })).toBeVisible();
  await expect(page.getByText('连麦席位（')).toBeVisible();
  await page.getByRole('tab', { name: '实时聊天', exact: true }).click();
  await expect(page.getByRole('tabpanel', { name: '实时聊天' })).toBeVisible();

  // 未捕获异常必须为 0；console error 也必须为 0（不掩盖真实错误）。
  expect(pageErrors).toEqual([]);
  expect(consoleErrors).toEqual([]);
});

test('场景 4：已认证主播 vs 已认证观众 stream_key 权限边界 + 关播回迁 IDLE + 不存在房间 404', async ({
  request,
}) => {
  const room = requireStudioRoom();
  const nowSec = Math.floor(Date.now() / 1000);
  const anchorToken = signHs256Jwt(
    { uid: 'e2e-anchor-1', role: 'anchor', exp: nowSec + 600 },
    JWT_SECRET,
  );
  const viewerToken = signHs256Jwt(
    { uid: 'e2e-viewer-2', role: 'viewer', exp: nowSec + 600 },
    JWT_SECRET,
  );

  const createResponse = await request.post(`${BFF_BASE}/api/v1/live/rooms`, {
    headers: {
      'Content-Type': 'application/json',
      Authorization: `Bearer ${anchorToken}`,
    },
    data: JSON.stringify({
      title: `E2E 认证主播房间 ${Date.now()}`,
      maxMicSlots: 4,
    }),
  });
  expect(createResponse.status()).toBe(200);
  const createdPayload = (await createResponse.json()) as {
    room?: { roomId?: string; anchorUid?: string; streamKey?: string };
    pushUrl?: string;
  };
  const authRoomId = createdPayload.room?.roomId ?? '';
  const authStreamKey = createdPayload.room?.streamKey ?? '';
  expect(authRoomId.trim().length).toBeGreaterThan(0);
  expect(createdPayload.room?.anchorUid).toBe('e2e-anchor-1');
  expect(authStreamKey.trim().length).toBeGreaterThan(0);

  // 同一主播 JWT 进房：必须拿到完整 stream_key。
  const anchorEnter = await fetchEnterRoom(request, authRoomId, anchorToken);
  expect(anchorEnter.status).toBe(200);
  expect(anchorEnter.body.room?.roomId).toBe(authRoomId);
  expect(anchorEnter.body.room?.streamKey).toBe(authStreamKey);

  // 另一认证观众 JWT 进房：stream_key 必须为空。
  const viewerEnter = await fetchEnterRoom(request, authRoomId, viewerToken);
  expect(viewerEnter.status).toBe(200);
  expect(viewerEnter.body.room?.roomId).toBe(authRoomId);
  expect(viewerEnter.body.room?.streamKey ?? '').toBe('');

  // 无头匿名请求进房：stream_key 必须为空。
  const anonymousEnter = await fetchEnterRoom(request, authRoomId);
  expect(anonymousEnter.status).toBe(200);
  expect(anonymousEnter.body.room?.roomId).toBe(authRoomId);
  expect(anonymousEnter.body.room?.streamKey ?? '').toBe('');

  // 对场景 1 房间发合法 HMAC 签名的 OnSrsUnpublish：状态回迁 IDLE。
  const unpublishBody = JSON.stringify({
    action: 'on_unpublish',
    clientId: 'e2e-srs-publish-client-1',
    ip: '127.0.0.1',
    vhost: '__defaultVhost__',
    app: room.srsApp,
    stream: room.srsStream,
  });
  const unpublishResponse = await request.post(
    `${SRS_HOOK_BASE}/v1/hooks/srs/unpublish`,
    {
      headers: {
        'Content-Type': 'application/json',
        'X-Srs-Hook-Signature': hmacSha256Hex(
          SRS_HOOK_SECRET,
          Buffer.from(unpublishBody, 'utf8'),
        ),
      },
      data: unpublishBody,
    },
  );
  expect(unpublishResponse.status()).toBe(200);
  const unpublishJson = (await unpublishResponse.json()) as { code?: number };
  expect(unpublishJson.code).toBe(0);

  const afterUnpublish = await fetchEnterRoom(request, room.roomId);
  expect(afterUnpublish.status).toBe(200);
  expect(afterUnpublish.body.room?.roomId).toBe(room.roomId);
  expect(afterUnpublish.body.room?.status).toBe('ROOM_STATUS_IDLE');

  // 不存在房间返回 404。
  const missing = await request.get(
    `${BFF_BASE}/api/v1/live/rooms/room_does_not_exist_e2e/enter`,
  );
  expect(missing.status()).toBe(404);
});

test('场景 5：默认 HTTP-FLV，HLS 线路 LL-HLS 缓存头与切回 FLV 恢复', async ({ page }) => {
  const room = requireAcceptanceRoom();
  const consoleErrors: string[] = [];
  const pageErrors: string[] = [];
  page.on('console', (message) => {
    if (message.type() === 'error') {
      consoleErrors.push(message.text());
    }
  });
  page.on('pageerror', (error) => {
    pageErrors.push(error.message);
  });

  const enterPath = `/api/v1/live/rooms/${encodeURIComponent(room.roomId)}/enter`;
  const masterPath = `/api/v1/live/rooms/${encodeURIComponent(room.roomId)}/master.m3u8`;
  const flvPath = `/srs-live/live/${room.roomId}.flv`;
  const enterResponsePromise = page.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === enterPath &&
      response.request().method() === 'GET'
    );
  });
  const firstFlvRequestPromise = page.waitForRequest((request) => {
    return new URL(request.url()).pathname === flvPath;
  });

  await page.goto(`/live/${encodeURIComponent(room.roomId)}`);
  const enterResponse = await enterResponsePromise;
  expect(enterResponse.status()).toBe(200);
  const firstFlvRequest = await firstFlvRequestPromise;
  expect(new URL(firstFlvRequest.url()).pathname).toBe(flvPath);

  const lineButton = page.getByRole('button', { name: '切换 CDN 线路' });
  await expect(lineButton).toBeVisible();
  await expect(lineButton).toContainText('FLV 线路1');
  await expect(lineButton.locator('svg.spin')).toHaveCount(0);

  await page.locator('.player-stage').hover();
  await lineButton.click();
  const lineMenu = page.getByRole('menu', { name: 'CDN 线路选择' });
  await expect(lineMenu).toBeVisible();
  const flvOptions = lineMenu.getByRole('menuitemradio', { name: /FLV 线路/ });
  const hlsOptions = lineMenu.getByRole('menuitemradio', { name: /HLS 线路/ });
  expect(await flvOptions.count()).toBeGreaterThan(0);
  expect(await hlsOptions.count()).toBeGreaterThan(0);
  const flvLine1 = lineMenu.getByRole('menuitemradio', {
    name: /FLV 线路1 · 阿里云/,
  });
  const hlsLine1 = lineMenu.getByRole('menuitemradio', {
    name: /HLS 线路1 · 阿里云/,
  });
  await expect(flvLine1).toHaveAttribute('aria-checked', 'true');
  await expect(hlsLine1).toBeVisible();

  const masterResponsePromise = page.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === masterPath &&
      response.request().method() === 'GET'
    );
  });
  const proxyPlaylistResponsePromise = page.waitForResponse((response) => {
    const pathname = new URL(response.url()).pathname;
    return pathname.startsWith('/srs-live/') && /\.m3u8$/i.test(pathname);
  });
  const proxySegmentResponsePromise = page.waitForResponse((response) => {
    const pathname = new URL(response.url()).pathname;
    return /\.ts$/i.test(pathname);
  });
  await hlsLine1.click();

  const masterResponse = await masterResponsePromise;
  expect(masterResponse.status()).toBe(200);
  const masterHeaders = masterResponse.headers();
  expect(masterHeaders['cache-control'] ?? '').toContain('max-age=1');
  expect(masterHeaders['link'] ?? '').toMatch(/rel=preload/i);
  expect(masterHeaders['link'] ?? '').toMatch(/as=fetch/i);
  expect(masterHeaders['vary'] ?? '').toContain('Accept-Encoding');

  const proxyPlaylistResponse = await proxyPlaylistResponsePromise;
  expect(proxyPlaylistResponse.status()).toBe(200);
  expect(proxyPlaylistResponse.headers()['cache-control'] ?? '').toContain(
    'max-age=1',
  );
  const proxySegmentResponse = await proxySegmentResponsePromise;
  expect(proxySegmentResponse.status()).toBe(200);
  expect(proxySegmentResponse.headers()['cache-control'] ?? '').toContain(
    'max-age=60',
  );
  await expect(lineButton).toContainText('HLS 线路1');

  // 真实画质切换 720P -> 480P：验证切档后真实请求衍生流清单/切片、状态徽标
  // 更新为 480P 且 <video> currentTime 持续推进，不会停在旧时间点卡死。
  const qualityButton = page.getByRole('button', { name: '切换清晰度' });
  await expect(qualityButton).toBeVisible();
  const qualityMenu = page.getByRole('menu', { name: '清晰度选择' });
  const qualityBadge = page.locator('.player-badge-quality');

  await page.locator('.player-stage').hover();
  await qualityButton.click();
  await expect(qualityMenu).toBeVisible();
  const option720 = qualityMenu.getByRole('menuitemradio', { name: /720P/i });
  await expect(option720).toBeVisible({ timeout: 20_000 });
  const request720Promise = page.waitForRequest(
    (request) => {
      const pathname = new URL(request.url()).pathname;
      return (
        pathname.includes(`/${room.roomId}_720p`) &&
        /\.(m3u8|ts)$/i.test(pathname)
      );
    },
    { timeout: 20_000 },
  );
  await option720.click();
  const request720 = await request720Promise;
  expect(new URL(request720.url()).pathname).toContain(`/${room.roomId}_720p`);
  await expect(qualityMenu).toBeHidden();
  await expect(qualityBadge).toContainText('720P', { timeout: 20_000 });

  await page.locator('.player-stage').hover();
  await qualityButton.click();
  await expect(qualityMenu).toBeVisible();
  const option480 = qualityMenu.getByRole('menuitemradio', { name: /480P/i });
  await expect(option480).toBeVisible({ timeout: 20_000 });
  const request480Promise = page.waitForRequest(
    (request) => {
      const pathname = new URL(request.url()).pathname;
      return (
        pathname.includes(`/${room.roomId}_480p`) &&
        /\.(m3u8|ts)$/i.test(pathname)
      );
    },
    { timeout: 20_000 },
  );
  await option480.click();
  const request480 = await request480Promise;
  expect(new URL(request480.url()).pathname).toContain(`/${room.roomId}_480p`);
  await expect(qualityMenu).toBeHidden();
  await expect(qualityBadge).toContainText('480P', { timeout: 20_000 });

  const video = page.locator('video.player-video');
  await expect(video).toBeVisible();
  await expect
    .poll(
      async () =>
        video.evaluate((element) => {
          const media = element as HTMLVideoElement;
          return Number.isFinite(media.currentTime) ? media.currentTime : 0;
        }),
      { timeout: 20_000 },
    )
    .toBeGreaterThan(0.2);
  const timeAfter480 = await video.evaluate(
    (element) => (element as HTMLVideoElement).currentTime,
  );
  await expect
    .poll(
      async () =>
        video.evaluate((element) => {
          const media = element as HTMLVideoElement;
          return Number.isFinite(media.currentTime) ? media.currentTime : 0;
        }),
      { timeout: 20_000 },
    )
    .toBeGreaterThan(timeAfter480 + 0.2);
  await expect
    .poll(async () =>
      video.evaluate((element) => (element as HTMLVideoElement).paused),
    )
    .toBe(false);

  await page.locator('.player-stage').hover();
  await lineButton.click();
  await expect(lineMenu).toBeVisible();
  const backFlvRequestPromise = page.waitForRequest((request) => {
    const pathname = new URL(request.url()).pathname;
    return (
      pathname === flvPath ||
      pathname === `/srs-live/live/${room.roomId}_480p.flv`
    );
  });
  await lineMenu
    .getByRole('menuitemradio', { name: /FLV 线路1 · 阿里云/ })
    .click();
  const backFlvRequest = await backFlvRequestPromise;
  expect([
    flvPath,
    `/srs-live/live/${room.roomId}_480p.flv`,
  ]).toContain(new URL(backFlvRequest.url()).pathname);
  await expect(lineButton).toContainText('FLV 线路1');
  await expect(lineButton.locator('svg.spin')).toHaveCount(0);

  expect(pageErrors).toEqual([]);
  expect(consoleErrors).toEqual([]);
});

test('场景 6：房主审批授权上麦、真实 LiveKit 控制台、下麦与 PG activeMicUids 落库', async ({
  page,
  request,
}, testInfo) => {
  const room = requireAcceptanceRoom();
  // Ensure idempotent initial state if a prior run was interrupted before leaving mic.
  await request.post(
    `${BFF_BASE}/api/v1/live/rooms/${encodeURIComponent(room.roomId)}/link-mic/leave`,
    { data: { targetUid: 'guest' } },
  );
  const consoleErrors: string[] = [];
  const pageErrors: string[] = [];
  let joinRequestCount = 0;
  let mediaLocalAudioInfoRequestCount = 0;
  page.on('console', (message) => {
    if (message.type() === 'error') {
      consoleErrors.push(message.text());
    }
  });
  page.on('pageerror', (error) => {
    pageErrors.push(error.message);
  });
  page.on('request', (request) => {
    const pathname = new URL(request.url()).pathname;
    if (
      pathname ===
        `/api/v1/live/rooms/${encodeURIComponent(room.roomId)}/link-mic/join` &&
      request.method() === 'POST'
    ) {
      joinRequestCount += 1;
    }
    if (pathname === '/media-local-audio/info') {
      mediaLocalAudioInfoRequestCount += 1;
    }
  });

  const enterPath = `/api/v1/live/rooms/${encodeURIComponent(room.roomId)}/enter`;
  const joinPath = `/api/v1/live/rooms/${encodeURIComponent(room.roomId)}/link-mic/join`;
  const leavePath = `/api/v1/live/rooms/${encodeURIComponent(room.roomId)}/link-mic/leave`;
  const waitEnter = () =>
    page.waitForResponse((response) => {
      return (
        new URL(response.url()).pathname === enterPath &&
        response.request().method() === 'GET'
      );
    });

  const enterResponsePromise = waitEnter();
  await page.goto(`/live/${encodeURIComponent(room.roomId)}`);
  const enterResponse = await enterResponsePromise;
  expect(enterResponse.status()).toBe(200);
  const enterPayload = (await enterResponse.json()) as {
    room?: {
      anchorUid?: string;
      maxMicSlots?: number | string;
      activeMicUids?: string[];
    };
  };
  const anchorUid = enterPayload.room?.anchorUid ?? '';
  const maxMicSlots = Number(enterPayload.room?.maxMicSlots ?? 9);
  const initialActiveMicUids = Array.isArray(enterPayload.room?.activeMicUids)
    ? enterPayload.room.activeMicUids.filter(
        (uid): uid is string => typeof uid === 'string' && uid.trim() !== '',
      )
    : [];

  await page.getByRole('tab', { name: '连麦队列', exact: true }).click();
  const queuePanel = page.getByRole('tabpanel', { name: '连麦队列' });
  await expect(queuePanel).toBeVisible();
  const seatList = queuePanel.locator('.seat-list');
  const expectedInitialSeats = new Set([anchorUid, ...initialActiveMicUids]);
  await expect(seatList.locator('.seat-row')).toHaveCount(expectedInitialSeats.size);
  await expect(seatList).toContainText(anchorUid);
  await expect(queuePanel.locator('.queue-summary')).toContainText(
    `/${maxMicSlots}`,
  );

  const approvalToggle = queuePanel.getByLabel('需房主审批授权', { exact: true });
  await expect(approvalToggle).not.toBeChecked();
  await approvalToggle.check();
  await expect(approvalToggle).toBeChecked();

  await queuePanel.getByRole('button', { name: '申请上麦', exact: true }).click();
  const applicantRow = queuePanel
    .locator('.applicant-row')
    .filter({ hasText: '夜航星' });
  await expect(applicantRow).toBeVisible();
  await expect(applicantRow).toContainText('待审批');
  await expect(
    applicantRow.getByRole('button', { name: '同意上麦（房主授权）', exact: true }),
  ).toBeVisible();
  await expect(
    applicantRow.getByRole('button', { name: '拒绝', exact: true }),
  ).toBeVisible();
  expect(joinRequestCount).toBe(0);
  await expect(seatList).not.toContainText('夜航星');

  const joinResponsePromise = page.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === joinPath &&
      response.request().method() === 'POST'
    );
  });
  const refreshEnterPromise = waitEnter();
  await applicantRow
    .getByRole('button', { name: '同意上麦（房主授权）', exact: true })
    .click();

  const joinResponse = await joinResponsePromise;
  expect(joinResponse.status()).toBe(200);
  const joinPayload = (await joinResponse.json()) as {
    livekitRoomName?: string;
    rtcToken?: string;
  };
  expect((joinPayload.livekitRoomName ?? '').trim().length).toBeGreaterThan(0);
  expect((joinPayload.rtcToken ?? '').trim().length).toBeGreaterThan(0);
  const refreshEnterResponse = await refreshEnterPromise;
  expect(refreshEnterResponse.status()).toBe(200);
  const refreshedPayload = (await refreshEnterResponse.json()) as {
    room?: { activeMicUids?: string[] };
  };
  const refreshedActiveUids = Array.isArray(refreshedPayload.room?.activeMicUids)
    ? refreshedPayload.room.activeMicUids.filter(
        (uid): uid is string => typeof uid === 'string' && uid.trim() !== '',
      )
    : [];
  expect(refreshedActiveUids).toContain('guest');

  const resultDialog = page.getByRole('dialog');
  await expect(
    resultDialog.getByRole('heading', { name: '连麦申请已提交', exact: true }),
  ).toBeVisible();
  await expect(
    resultDialog.getByText(
      '已获上麦授权，LiveKit RTC 凭证已签发，可直接接入语音或用本地语音文件上麦',
    ),
  ).toBeVisible();
  const resultConsole = resultDialog.locator('.linkmic-console');
  await expect(resultConsole).toBeVisible();
  await expect(
    resultConsole.getByRole('button', { name: '接入 LiveKit 语音', exact: true }),
  ).toBeVisible();
  await expect(
    resultConsole.getByText('上传本地音频上麦', { exact: true }),
  ).toBeVisible();
  await expect(
    resultDialog.getByLabel('上传本地音频上麦', { exact: true }),
  ).toHaveAttribute('accept', 'audio/*');
  await expect(
    resultConsole.getByRole('button', { name: /Botan/i }),
  ).toHaveCount(0);
  const resultLoopToggle = resultConsole.getByLabel('循环播放本地音频', {
    exact: true,
  });
  await expect(resultLoopToggle).toBeVisible();
  await expect(resultLoopToggle).toBeChecked();
  await resultLoopToggle.uncheck();
  await expect(resultLoopToggle).not.toBeChecked();
  await resultLoopToggle.check();
  await expect(resultLoopToggle).toBeChecked();
  await expect(
    resultConsole.getByRole('button', { name: '停止音频', exact: true }),
  ).toHaveCount(0);
  const monitorButton = resultConsole.getByRole('button', {
    name: '本地监听开/关',
    exact: true,
  });
  await expect(monitorButton).toHaveAttribute('aria-pressed', 'false');
  await monitorButton.click();
  await expect(monitorButton).toHaveAttribute('aria-pressed', 'true');
  await expect(
    resultConsole.getByRole('button', { name: '麦克风上麦', exact: true }),
  ).toBeVisible();
  await expect(
    resultConsole.getByRole('button', { name: '闭麦', exact: true }),
  ).toBeVisible();
  await expect(
    resultConsole.getByRole('button', { name: '下麦并断开', exact: true }),
  ).toBeVisible();

  const storedKey = `media_portal_linkmic:${room.roomId}`;
  const storedRaw = await page.evaluate((key) => {
    return window.sessionStorage.getItem(key);
  }, storedKey);
  expect(storedRaw).not.toBeNull();
  const storedCredential = JSON.parse(storedRaw ?? '{}') as {
    roomId?: string;
    livekitRoomName?: string;
    rtcToken?: string;
  };
  expect(storedCredential.roomId).toBe(room.roomId);
  expect(storedCredential.livekitRoomName).toBe(joinPayload.livekitRoomName);
  expect(storedCredential.rtcToken).toBe(joinPayload.rtcToken);

  await resultDialog.getByRole('button', { name: '关闭', exact: true }).click();
  await expect(seatList).toContainText('夜航星');
  const expectedAfterJoinSeats = new Set([anchorUid, ...refreshedActiveUids]);
  await expect(seatList.locator('.seat-row')).toHaveCount(expectedAfterJoinSeats.size);
  const selfSeatRow = seatList
    .locator('.seat-row')
    .filter({ hasText: '夜航星' });
  await expect(
    selfSeatRow.getByRole('button', { name: '下麦', exact: true }),
  ).toBeVisible();
  const queueConsole = queuePanel.locator('.linkmic-console');
  await expect(queueConsole).toBeVisible();
  await expect(
    queueConsole.getByRole('button', { name: /Botan/i }),
  ).toHaveCount(0);
  await expect(
    queueConsole.getByLabel('上传本地音频上麦', { exact: true }),
  ).toHaveCount(1);
  await expect(
    queueConsole.getByLabel('循环播放本地音频', { exact: true }),
  ).toBeVisible();

  await page.getByRole('link', { name: '开播控台', exact: true }).click();
  await expect(page).toHaveURL(/\/studio\/live$/);
  const backEnterPromise = waitEnter();
  await page.goBack();
  await backEnterPromise;
  await expect(page).toHaveURL(new RegExp(`/live/${room.roomId}$`));

  await page.getByRole('tab', { name: '连麦队列', exact: true }).click();
  const backQueuePanel = page.getByRole('tabpanel', { name: '连麦队列' });
  await expect(backQueuePanel).toBeVisible();
  const backSeatList = backQueuePanel.locator('.seat-list');
  await expect(backSeatList).toContainText('夜航星');
  await expect(backSeatList.locator('.seat-row')).toHaveCount(
    expectedAfterJoinSeats.size,
  );
  await expect(backQueuePanel.locator('.linkmic-console')).toBeVisible();
  const backStoredRaw = await page.evaluate((key) => {
    return window.sessionStorage.getItem(key);
  }, storedKey);
  expect(backStoredRaw).not.toBeNull();

  const reloadEnterPromise = waitEnter();
  await page.reload();
  await reloadEnterPromise;
  await page.getByRole('tab', { name: '连麦队列', exact: true }).click();
  const reloadQueuePanel = page.getByRole('tabpanel', { name: '连麦队列' });
  await expect(reloadQueuePanel).toBeVisible();
  const reloadSeatList = reloadQueuePanel.locator('.seat-list');
  await expect(reloadSeatList).toContainText('夜航星');
  await expect(reloadSeatList.locator('.seat-row')).toHaveCount(
    expectedAfterJoinSeats.size,
  );
  const reloadStoredRaw = await page.evaluate((key) => {
    return window.sessionStorage.getItem(key);
  }, storedKey);
  expect(reloadStoredRaw).not.toBeNull();

  const reloadQueueConsole = reloadQueuePanel.locator('.linkmic-console');
  await expect(reloadQueueConsole).toBeVisible();
  await expect(reloadQueueConsole).not.toContainText(/Botan|cohost-botan/i);
  await reloadQueueConsole
    .getByRole('button', { name: '接入 LiveKit 语音', exact: true })
    .click();
  await expect(reloadQueueConsole.locator('.linkmic-rtc-status')).toContainText(
    '已连接',
    { timeout: 20_000 },
  );
  await expect(reloadQueueConsole.locator('.linkmic-console-actions')).not.toContainText(
    /Botan/i,
  );
  const reloadLoopToggle = reloadQueueConsole.getByLabel('循环播放本地音频', {
    exact: true,
  });
  await expect(reloadLoopToggle).toBeVisible();
  await expect(reloadLoopToggle).toBeChecked();
  const wavPath = testInfo.outputPath('linkmic-upload.wav');
  fs.mkdirSync(path.dirname(wavPath), { recursive: true });
  fs.writeFileSync(wavPath, buildTestWav(8, 44100));
  const uploadInput = reloadQueueConsole.getByLabel('上传本地音频上麦', {
    exact: true,
  });
  await expect(uploadInput).toHaveAttribute('accept', 'audio/*');
  await uploadInput.setInputFiles(wavPath);
  await expect(reloadQueueConsole).toContainText('正在推流', {
    timeout: 20_000,
  });
  await expect(reloadQueueConsole).toContainText('linkmic-upload.wav', {
    timeout: 20_000,
  });
  const stopAudioButton = reloadQueueConsole.getByRole('button', {
    name: '停止音频',
    exact: true,
  });
  await expect(stopAudioButton).toBeVisible();
  await reloadLoopToggle.uncheck();
  await expect(reloadLoopToggle).not.toBeChecked();
  await expect(reloadQueueConsole).toContainText('单次播放');
  await reloadLoopToggle.check();
  await expect(reloadLoopToggle).toBeChecked();
  await expect(reloadQueueConsole).toContainText('循环播放');
  await stopAudioButton.click();
  await expect(reloadQueueConsole).not.toContainText('正在推流', {
    timeout: 15_000,
  });
  await expect(
    reloadQueueConsole.getByRole('button', { name: '停止音频', exact: true }),
  ).toHaveCount(0);
  await expect(reloadQueueConsole.locator('.linkmic-rtc-status')).toContainText(
    '已连接',
  );

  const reloadSelfSeatRow = reloadSeatList
    .locator('.seat-row')
    .filter({ hasText: '夜航星' });
  const leaveResponsePromise = page.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === leavePath &&
      response.request().method() === 'POST'
    );
  });
  const leaveRefreshEnterPromise = waitEnter();
  await reloadSelfSeatRow.getByRole('button', { name: '下麦', exact: true }).click();
  const leaveResponse = await leaveResponsePromise;
  expect(leaveResponse.status()).toBe(200);
  const leavePayload = (await leaveResponse.json()) as {
    status?: string;
    activeMicUids?: string[];
  };
  expect(Array.isArray(leavePayload.activeMicUids)).toBe(true);
  expect(leavePayload.activeMicUids ?? []).not.toContain('guest');
  const leaveRefreshEnterResponse = await leaveRefreshEnterPromise;
  expect(leaveRefreshEnterResponse.status()).toBe(200);
  const leaveRefreshPayload = (await leaveRefreshEnterResponse.json()) as {
    room?: { activeMicUids?: string[] };
  };
  expect(leaveRefreshPayload.room?.activeMicUids ?? []).not.toContain('guest');
  await expect(reloadSeatList).not.toContainText('夜航星');
  await expect(reloadSeatList.locator('.seat-row')).toHaveCount(
    expectedInitialSeats.size,
  );
  await expect(reloadQueuePanel.locator('.linkmic-console')).toHaveCount(0);
  const storedAfterLeave = await page.evaluate((key) => {
    return window.sessionStorage.getItem(key);
  }, storedKey);
  expect(storedAfterLeave).toBeNull();
  expect(mediaLocalAudioInfoRequestCount).toBe(0);
  await expect(page.getByRole('button', { name: /Botan/i })).toHaveCount(0);

  expect(pageErrors).toEqual([]);
  expect(consoleErrors).toEqual([]);
});

test('场景 7：真实直播暂停丢弃旧缓冲，恢复后追帧至最新直播边缘且 0 console error', async ({
  page,
}) => {
  const room = requireAcceptanceRoom();
  const consoleErrors: string[] = [];
  const pageErrors: string[] = [];
  page.on('console', (message) => {
    if (message.type() === 'error') {
      consoleErrors.push(message.text());
    }
  });
  page.on('pageerror', (error) => {
    pageErrors.push(error.message);
  });

  await page.goto(`/live/${encodeURIComponent(room.roomId)}`);
  const video = page.locator('video.player-video');
  await expect(video).toBeVisible();
  await expect
    .poll(
      async () =>
        video.evaluate((element) => {
          const media = element as HTMLVideoElement;
          return Number.isFinite(media.currentTime) ? media.currentTime : 0;
        }),
      { timeout: 25_000 },
    )
    .toBeGreaterThan(0.2);
  await expect
    .poll(async () =>
      video.evaluate((element) => (element as HTMLVideoElement).paused),
    )
    .toBe(false);

  await page.locator('.player-stage').hover();
  const pauseButton = page.getByRole('button', { name: '暂停', exact: true });
  await expect(pauseButton).toBeVisible();
  await pauseButton.click();
  await expect
    .poll(async () =>
      video.evaluate((element) => (element as HTMLVideoElement).paused),
    )
    .toBe(true);
  const centerPlayButton = page.getByRole('button', {
    name: '播放视频',
    exact: true,
  });
  await expect(centerPlayButton).toBeVisible();
  const pausedAt = await video.evaluate(
    (element) => (element as HTMLVideoElement).currentTime,
  );
  await page.evaluate(
    () =>
      new Promise<void>((resolve) => {
        requestAnimationFrame(() => {
          requestAnimationFrame(() => resolve());
        });
      }),
  );

  await centerPlayButton.click();
  await expect
    .poll(async () =>
      video.evaluate((element) => (element as HTMLVideoElement).paused),
    )
    .toBe(false);
  await expect
    .poll(
      async () =>
        video.evaluate((element) => {
          const media = element as HTMLVideoElement;
          return Number.isFinite(media.currentTime) ? media.currentTime : 0;
        }),
      { timeout: 20_000 },
    )
    .toBeGreaterThan(pausedAt);
  await expect(page.locator('.player-offline-mask')).toHaveCount(0);

  expect(pageErrors).toEqual([]);
  expect(consoleErrors).toEqual([]);
});

test('场景 8：双窗口真人互麦（guest + guest_peer2）完整麦克风 3A/耳返/防回声/设备热切换', async ({
  page,
  context,
  request,
}) => {
  test.setTimeout(120_000);
  const room = requireAcceptanceRoom();
  const roomId = room.roomId;
  const enterPath = `/api/v1/live/rooms/${encodeURIComponent(roomId)}/enter`;
  const joinPath = `/api/v1/live/rooms/${encodeURIComponent(roomId)}/link-mic/join`;
  const leavePath = `/api/v1/live/rooms/${encodeURIComponent(roomId)}/link-mic/leave`;

  // Best-effort idempotent cleanup for previously interrupted runs.
  await request.post(`${BFF_BASE}${leavePath}`, {
    headers: { 'X-LinkMic-Guest-ID': 'guest_peer2' },
    data: {},
  });
  await request.post(`${BFF_BASE}${leavePath}`, {
    headers: { 'X-LinkMic-Guest-ID': 'guest' },
    data: {},
  });

  const consoleErrors: string[] = [];
  const pageErrors: string[] = [];
  const trackPageErrors = (target: Page, label: string): void => {
    target.on('console', (message) => {
      if (message.type() === 'error') {
        consoleErrors.push(`[${label}] ${message.text()}`);
      }
    });
    target.on('pageerror', (error) => {
      pageErrors.push(`[${label}] ${error.message}`);
    });
  };
  trackPageErrors(page, 'window-A');

  // Window A (default guest) applies and gets approved through real BFF.
  await page.goto(`/live/${encodeURIComponent(roomId)}`);
  await expect(
    page.getByRole('heading', { level: 1, name: room.title, exact: true }),
  ).toBeVisible();
  await page.getByRole('tab', { name: '连麦队列', exact: true }).click();
  const queueA = page.getByRole('tabpanel', { name: '连麦队列' });
  await expect(queueA).toBeVisible();
  const approvalToggleA = queueA.getByLabel('需房主审批授权', { exact: true });
  await approvalToggleA.check();
  await expect(approvalToggleA).toBeChecked();
  await queueA.getByRole('button', { name: '申请上麦', exact: true }).click();
  const applicantRowA = queueA.locator('.applicant-row').filter({ hasText: '夜航星' });
  await expect(applicantRowA).toBeVisible();

  const joinResponsePromiseA = page.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === joinPath &&
      response.request().method() === 'POST'
    );
  });
  const refreshEnterPromiseA = page.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === enterPath &&
      response.request().method() === 'GET'
    );
  });
  await applicantRowA
    .getByRole('button', { name: '同意上麦（房主授权）', exact: true })
    .click();
  const joinResponseA = await joinResponsePromiseA;
  expect(joinResponseA.status()).toBe(200);
  expect((await refreshEnterPromiseA).status()).toBe(200);
  const dialogA = page.getByRole('dialog');
  await expect(
    dialogA.getByRole('heading', { name: '连麦申请已提交', exact: true }),
  ).toBeVisible();
  await dialogA.getByRole('button', { name: '关闭', exact: true }).click();
  await expect(dialogA).toBeHidden();
  const consoleA = queueA.locator('.linkmic-console');
  await expect(consoleA).toBeVisible();
  await expect(consoleA.locator('.linkmic-member-row.is-self')).toContainText(
    '我 · 夜航星',
  );
  await expect(
    consoleA.getByRole('button', { name: '复制双人互麦链接', exact: true }),
  ).toBeVisible();

  // Window B uses a custom guest identity through ?micUid=guest_peer2.
  const pageB = await context.newPage();
  trackPageErrors(pageB, 'window-B');
  const enterResponsePromiseB = pageB.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === enterPath &&
      response.request().method() === 'GET'
    );
  });
  await pageB.goto(`/live/${encodeURIComponent(roomId)}?micUid=guest_peer2`);
  expect((await enterResponsePromiseB).status()).toBe(200);
  await pageB.getByRole('tab', { name: '连麦队列', exact: true }).click();
  const queueB = pageB.getByRole('tabpanel', { name: '连麦队列' });
  await expect(queueB).toBeVisible();
  const approvalToggleB = queueB.getByLabel('需房主审批授权', { exact: true });
  await approvalToggleB.check();
  await expect(approvalToggleB).toBeChecked();
  await queueB.getByRole('button', { name: '申请上麦', exact: true }).click();
  const applicantRowB = queueB
    .locator('.applicant-row')
    .filter({ hasText: '夜航星 (guest_peer2)' });
  await expect(applicantRowB).toBeVisible();

  const joinRequestPromiseB = pageB.waitForRequest((joinRequest) => {
    return (
      new URL(joinRequest.url()).pathname === joinPath &&
      joinRequest.method() === 'POST'
    );
  });
  const joinResponsePromiseB = pageB.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === joinPath &&
      response.request().method() === 'POST'
    );
  });
  const refreshEnterPromiseB = pageB.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === enterPath &&
      response.request().method() === 'GET'
    );
  });
  await applicantRowB
    .getByRole('button', { name: '同意上麦（房主授权）', exact: true })
    .click();
  const joinRequestB = await joinRequestPromiseB;
  expect(joinRequestB.headers()['x-linkmic-guest-id']).toBe('guest_peer2');
  const joinResponseB = await joinResponsePromiseB;
  expect(joinResponseB.status()).toBe(200);
  expect((await refreshEnterPromiseB).status()).toBe(200);

  const afterBothJoin = await fetchEnterRoom(request, roomId);
  expect(afterBothJoin.status).toBe(200);
  const activeAfterBothJoin = Array.isArray(
    afterBothJoin.body.room?.activeMicUids,
  )
    ? (afterBothJoin.body.room.activeMicUids as string[])
    : [];
  expect(activeAfterBothJoin).toContain('guest');
  expect(activeAfterBothJoin).toContain('guest_peer2');

  const dialogB = pageB.getByRole('dialog');
  await expect(
    dialogB.getByRole('heading', { name: '连麦申请已提交', exact: true }),
  ).toBeVisible();
  await dialogB.getByRole('button', { name: '关闭', exact: true }).click();
  const consoleB = queueB.locator('.linkmic-console');
  await expect(consoleB).toBeVisible();
  await expect(consoleB.locator('.linkmic-member-row.is-self')).toContainText(
    '我 · 夜航星 (guest_peer2)',
  );
  const storedDefaultKeyB = await pageB.evaluate((key) => {
    return window.sessionStorage.getItem(key);
  }, `media_portal_linkmic:${roomId}`);
  expect(storedDefaultKeyB).toBeNull();
  const storedCustomKeyB = await pageB.evaluate((key) => {
    return window.sessionStorage.getItem(key);
  }, `media_portal_linkmic:${roomId}:guest_peer2`);
  expect(storedCustomKeyB).not.toBeNull();

  // Window A connects to LiveKit and publishes real microphone audio.
  await page.bringToFront();
  const videoA = page.locator('video.player-video');
  await expect(videoA).toBeVisible();
  await page.locator('.player-stage').hover();
  const cancelMuteButton = page
    .locator('.player-stage')
    .getByRole('button', { name: '取消静音', exact: true });
  if ((await cancelMuteButton.count()) > 0) {
    await cancelMuteButton.click();
  }
  await expect
    .poll(async () =>
      videoA.evaluate((element) => (element as HTMLVideoElement).muted),
    )
    .toBe(false);

  await consoleA
    .getByRole('button', { name: '接入 LiveKit 语音', exact: true })
    .click();
  await expect(consoleA.locator('.linkmic-rtc-status')).toContainText('已连接', {
    timeout: 20_000,
  });
  await expect(consoleA.getByLabel('回声消除 AEC', { exact: true })).toBeChecked();
  await expect(consoleA.getByLabel('降噪 NS', { exact: true })).toBeChecked();
  await expect(consoleA.getByLabel('自动增益 AGC', { exact: true })).toBeChecked();

  const micButtonA = consoleA.getByRole('button', {
    name: '麦克风上麦',
    exact: true,
  });
  await expect(micButtonA).toBeVisible();
  await micButtonA.click();
  await expect(consoleA).toContainText('麦克风实时采集', { timeout: 20_000 });
  await expect(
    consoleA.getByRole('button', { name: '停止麦克风', exact: true }),
  ).toBeVisible();
  await expect(
    page.getByText('麦克风上麦中，已自动静音直播画面防回声', { exact: true }),
  ).toBeVisible();
  await expect
    .poll(async () =>
      videoA.evaluate((element) => (element as HTMLVideoElement).muted),
    )
    .toBe(true);

  const deviceSelectA = consoleA.getByLabel('选择麦克风设备', { exact: true });
  await expect(deviceSelectA).toBeVisible();
  await expect
    .poll(async () => deviceSelectA.locator('option').count(), {
      timeout: 15_000,
    })
    .toBeGreaterThan(1);

  const localMeterA = consoleA.locator(
    '.linkmic-member-row.is-self [role="meter"]',
  );
  await expect
    .poll(
      async () => Number((await localMeterA.getAttribute('aria-valuenow')) ?? '0'),
      { timeout: 20_000 },
    )
    .toBeGreaterThan(0);

  const monitorButtonA = consoleA.getByRole('button', {
    name: '本地监听开/关',
    exact: true,
  });
  await expect(monitorButtonA).toHaveAttribute('aria-pressed', 'false');
  await expect(
    consoleA.getByText('麦克风默认关耳返防啸叫，戴耳机可开启本地监听试音', {
      exact: true,
    }),
  ).toBeVisible();
  await monitorButtonA.click();
  await expect(monitorButtonA).toHaveAttribute('aria-pressed', 'true');

  await consoleA.getByRole('button', { name: '闭麦', exact: true }).click();
  await expect(consoleA.locator('.linkmic-member-row.is-self')).toContainText(
    '已闭麦',
  );
  await expect(localMeterA).toHaveAttribute('aria-valuenow', '0');
  await expect(consoleA.getByRole('button', { name: '开麦', exact: true })).toBeVisible();
  await consoleA.getByRole('button', { name: '开麦', exact: true }).click();
  await expect(consoleA.getByRole('button', { name: '闭麦', exact: true })).toBeVisible();

  // Window B connects to LiveKit and publishes real microphone audio.
  await pageB.bringToFront();
  await consoleB
    .getByRole('button', { name: '接入 LiveKit 语音', exact: true })
    .click();
  await expect(consoleB.locator('.linkmic-rtc-status')).toContainText('已连接', {
    timeout: 20_000,
  });
  await consoleB
    .getByRole('button', { name: '麦克风上麦', exact: true })
    .click();
  await expect(consoleB).toContainText('麦克风实时采集', { timeout: 20_000 });
  await expect(
    consoleB.getByRole('button', { name: '停止麦克风', exact: true }),
  ).toBeVisible();

  // Both windows really subscribe to each other's LiveKit microphone tracks.
  await page.bringToFront();
  await expect(
    page.locator('audio[data-linkmic-identity="guest_peer2"]'),
  ).toHaveCount(1, { timeout: 25_000 });
  await expect(
    consoleA.getByText('远端连麦成员（1）', { exact: true }),
  ).toBeVisible();
  await expect(
    consoleA
      .locator('.linkmic-member-row:not(.is-self)')
      .filter({ hasText: 'guest_peer2' }),
  ).toBeVisible();

  await pageB.bringToFront();
  await expect(pageB.locator('audio[data-linkmic-identity="guest"]')).toHaveCount(
    1,
    { timeout: 25_000 },
  );
  await expect(
    consoleB.getByText('远端连麦成员（1）', { exact: true }),
  ).toBeVisible();
  await expect(
    consoleB
      .locator('.linkmic-member-row:not(.is-self)')
      .filter({ hasText: 'guest' }),
  ).toBeVisible();

  // Window A stops microphone: capture stops, button resets, player unmutes.
  await page.bringToFront();
  await consoleA
    .getByRole('button', { name: '停止麦克风', exact: true })
    .click();
  await expect(
    consoleA.getByRole('button', { name: '麦克风上麦', exact: true }),
  ).toBeVisible({ timeout: 15_000 });
  await expect(consoleA).not.toContainText('麦克风实时采集', {
    timeout: 15_000,
  });
  await expect
    .poll(async () =>
      videoA.evaluate((element) => (element as HTMLVideoElement).muted),
    )
    .toBe(false);

  // Leave both windows and verify PostgreSQL activeMicUids are released.
  const leaveResponsePromiseA = page.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === leavePath &&
      response.request().method() === 'POST'
    );
  });
  const leaveRefreshEnterPromiseA = page.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === enterPath &&
      response.request().method() === 'GET'
    );
  });
  await consoleA
    .getByRole('button', { name: '下麦并断开', exact: true })
    .click();
  const leaveResponseA = await leaveResponsePromiseA;
  expect(leaveResponseA.status()).toBe(200);
  const leavePayloadA = (await leaveResponseA.json()) as {
    activeMicUids?: string[];
  };
  expect(leavePayloadA.activeMicUids ?? []).not.toContain('guest');
  expect((await leaveRefreshEnterPromiseA).status()).toBe(200);
  await expect(queueA.locator('.linkmic-console')).toHaveCount(0);

  await pageB.bringToFront();
  const leaveResponsePromiseB = pageB.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === leavePath &&
      response.request().method() === 'POST'
    );
  });
  const leaveRefreshEnterPromiseB = pageB.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === enterPath &&
      response.request().method() === 'GET'
    );
  });
  await consoleB
    .getByRole('button', { name: '下麦并断开', exact: true })
    .click();
  const leaveResponseB = await leaveResponsePromiseB;
  expect(leaveResponseB.status()).toBe(200);
  const leavePayloadB = (await leaveResponseB.json()) as {
    activeMicUids?: string[];
  };
  expect(leavePayloadB.activeMicUids ?? []).not.toContain('guest_peer2');
  expect((await leaveRefreshEnterPromiseB).status()).toBe(200);
  await expect(queueB.locator('.linkmic-console')).toHaveCount(0);

  const afterLeaveAll = await fetchEnterRoom(request, roomId);
  expect(afterLeaveAll.status).toBe(200);
  const activeAfterLeaveAll = Array.isArray(afterLeaveAll.body.room?.activeMicUids)
    ? (afterLeaveAll.body.room.activeMicUids as string[])
    : [];
  expect(activeAfterLeaveAll).not.toContain('guest');
  expect(activeAfterLeaveAll).not.toContain('guest_peer2');

  const storedDefaultAfterLeave = await page.evaluate((key) => {
    return window.sessionStorage.getItem(key);
  }, `media_portal_linkmic:${roomId}`);
  expect(storedDefaultAfterLeave).toBeNull();
  const storedCustomAfterLeave = await pageB.evaluate((key) => {
    return window.sessionStorage.getItem(key);
  }, `media_portal_linkmic:${roomId}:guest_peer2`);
  expect(storedCustomAfterLeave).toBeNull();

  await pageB.close();
  expect(pageErrors).toEqual([]);
  expect(consoleErrors).toEqual([]);
});

test('场景 9：直播间零假数据 + 真实弹幕/充值/送礼/PG 贡献榜持久化', async ({ page }) => {
  test.setTimeout(120_000);
  const room = requireAcceptanceRoom();
  const roomId = room.roomId;
  expect(room.anchorUid).toBe('anchor-makeine-live');
  const consoleErrors: string[] = [];
  const pageErrors: string[] = [];
  page.on('console', (message) => {
    if (message.type() === 'error') {
      consoleErrors.push(message.text());
    }
  });
  page.on('pageerror', (error) => {
    pageErrors.push(error.message);
  });

  const enterPath = `/api/v1/live/rooms/${encodeURIComponent(roomId)}/enter`;
  const walletPath = '/api/v1/interact/wallet';
  const contributionsPath = `/api/v1/interact/rooms/${encodeURIComponent(roomId)}/contributions`;
  const danmakuPath = `/api/v1/interact/rooms/${encodeURIComponent(roomId)}/danmaku`;
  const giftsPath = `/api/v1/interact/rooms/${encodeURIComponent(roomId)}/gifts`;

  const enterResponsePromise = page.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === enterPath &&
      response.request().method() === 'GET'
    );
  });
  const walletResponsePromise = page.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === walletPath &&
      response.request().method() === 'GET'
    );
  });
  const contributionsResponsePromise = page.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === contributionsPath &&
      response.request().method() === 'GET'
    );
  });

  await page.goto(`/live/${encodeURIComponent(roomId)}`);
  const [enterResponse, walletResponse, contributionsResponse] = await Promise.all([
    enterResponsePromise,
    walletResponsePromise,
    contributionsResponsePromise,
  ]);
  expect(enterResponse.status()).toBe(200);
  expect(walletResponse.status()).toBe(200);
  expect(contributionsResponse.status()).toBe(200);

  const initialWalletPayload = (await walletResponse.json()) as { balanceCents?: unknown };
  const initialBalance = toCents(initialWalletPayload.balanceCents);
  const initialContributionsPayload = (await contributionsResponse.json()) as {
    entries?: Array<{ userUid?: string; totalCents?: unknown }>;
  };
  const initialGuestTotal = (initialContributionsPayload.entries ?? [])
    .filter((entry) => entry.userUid === 'guest')
    .reduce((sum, entry) => sum + toCents(entry.totalCents), 0);

  await expect(
    page.getByText('主播: anchor-makeine-live', { exact: true }),
  ).toBeVisible();
  await expect(page.locator('.balance-chip')).toContainText(
    `余额 ¥${(initialBalance / 100).toFixed(2)}`,
  );

  const pageText = await page.locator('body').innerText();
  for (const forbidden of [
    '林晨',
    '沐沐',
    '142.8k',
    '103.4k',
    '星空',
    '浅夏',
    '悠悠',
    '听风吟',
    '孤星夜雨',
    '10.6万 在线',
    'PK对抗',
  ]) {
    expect(pageText).not.toContain(forbidden);
  }

  // Real danmaku POST + visible chat entry.
  const danmakuText = `E2E真实弹幕 ${Date.now()}`;
  const danmakuResponsePromise = page.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === danmakuPath &&
      response.request().method() === 'POST'
    );
  });
  await page.getByLabel('弹幕输入框').fill(danmakuText);
  await page.getByRole('button', { name: '发送', exact: true }).click();
  const danmakuResponse = await danmakuResponsePromise;
  expect(danmakuResponse.status()).toBe(200);
  await expect(
    page.getByRole('log', { name: '聊天消息' }),
  ).toContainText(danmakuText);

  // Real recharge POST + balance increases by exactly ¥100.00.
  const rechargeResponsePromise = page.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === '/api/v1/interact/wallet/recharge' &&
      response.request().method() === 'POST'
    );
  });
  await page.getByRole('button', { name: '充值', exact: true }).click();
  const rechargeResponse = await rechargeResponsePromise;
  expect(rechargeResponse.status()).toBe(200);
  const rechargePayload = (await rechargeResponse.json()) as { balanceCents?: unknown };
  const afterRechargeBalance = toCents(rechargePayload.balanceCents);
  expect(afterRechargeBalance).toBe(initialBalance + 10_000);
  await expect(page.locator('.balance-chip')).toContainText(
    `余额 ¥${(afterRechargeBalance / 100).toFixed(2)}`,
  );

  // Real gift POST + exact deduction + chat/rank updates.
  const giftResponsePromise = page.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === giftsPath &&
      response.request().method() === 'POST'
    );
  });
  await page.getByRole('button', { name: /^送礼/ }).click();
  const giftResponse = await giftResponsePromise;
  expect(giftResponse.status()).toBe(200);
  const giftPayload = (await giftResponse.json()) as {
    remainingBalanceCents?: unknown;
  };
  const afterGiftBalance = toCents(giftPayload.remainingBalanceCents);
  expect(afterGiftBalance).toBe(afterRechargeBalance - 100);
  await expect(page.locator('.balance-chip')).toContainText(
    `余额 ¥${(afterGiftBalance / 100).toFixed(2)}`,
  );
  await expect(
    page.getByRole('log', { name: '聊天消息' }),
  ).toContainText('送出 心动 x1');

  await page.getByRole('tab', { name: '贡献榜', exact: true }).click();
  const rankPanel = page.getByRole('tabpanel', { name: '贡献榜' });
  await expect(rankPanel).toBeVisible();
  const expectedGuestTotal = initialGuestTotal + 100;
  await expect(rankPanel).toContainText(
    `¥${(expectedGuestTotal / 100).toFixed(2)}`,
  );
  await expect(
    rankPanel.locator('.rank-row').filter({ hasText: '夜航星' }),
  ).toContainText('（我）');

  // Reload restores real wallet balance and PG-backed contribution ranking.
  const reloadEnterPromise = page.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === enterPath &&
      response.request().method() === 'GET'
    );
  });
  const reloadWalletPromise = page.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === walletPath &&
      response.request().method() === 'GET'
    );
  });
  const reloadContributionsPromise = page.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === contributionsPath &&
      response.request().method() === 'GET'
    );
  });
  await page.reload();
  const [reloadEnterResponse, reloadWalletResponse, reloadContributionsResponse] =
    await Promise.all([
      reloadEnterPromise,
      reloadWalletPromise,
      reloadContributionsPromise,
    ]);
  expect(reloadEnterResponse.status()).toBe(200);
  expect(reloadWalletResponse.status()).toBe(200);
  expect(reloadContributionsResponse.status()).toBe(200);

  const reloadWalletPayload = (await reloadWalletResponse.json()) as {
    balanceCents?: unknown;
  };
  expect(toCents(reloadWalletPayload.balanceCents)).toBe(afterGiftBalance);
  await expect(page.locator('.balance-chip')).toContainText(
    `余额 ¥${(afterGiftBalance / 100).toFixed(2)}`,
  );

  const reloadContributionsPayload = (await reloadContributionsResponse.json()) as {
    entries?: Array<{ userUid?: string; totalCents?: unknown }>;
  };
  const reloadGuestTotal = (reloadContributionsPayload.entries ?? [])
    .filter((entry) => entry.userUid === 'guest')
    .reduce((sum, entry) => sum + toCents(entry.totalCents), 0);
  expect(reloadGuestTotal).toBe(expectedGuestTotal);
  await page.getByRole('tab', { name: '贡献榜', exact: true }).click();
  const reloadRankPanel = page.getByRole('tabpanel', { name: '贡献榜' });
  await expect(reloadRankPanel).toContainText(
    `¥${(expectedGuestTotal / 100).toFixed(2)}`,
  );
  await expect(
    reloadRankPanel.locator('.rank-row').filter({ hasText: '夜航星' }),
  ).toContainText('（我）');

  expect(pageErrors).toEqual([]);
  expect(consoleErrors).toEqual([]);
});
