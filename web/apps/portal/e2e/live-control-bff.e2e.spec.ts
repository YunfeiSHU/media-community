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
    abrMasterHlsUrl?: string;
    abrProfiles?: Array<{ quality?: string }>;
    abrMode?: string;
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
  expect(payload.abrMasterHlsUrl).toBe(
    `/api/v1/live/rooms/${encodeURIComponent(room.roomId)}/master.m3u8`,
  );
  expect(payload.abrMode).toBe('pull_on_demand');
  expect((payload.abrProfiles ?? []).some((profile) => profile.quality === 'origin')).toBe(true);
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
  await expect(page.getByRole('tab', { name: '连麦队列', exact: true })).toHaveCount(0);
  await expect(page.getByRole('button', { name: '申请连麦', exact: true })).toHaveCount(0);
  await expect(
    page.getByRole('button', { name: '进入连麦测试室', exact: true }),
  ).toBeVisible();
  await page.getByRole('tab', { name: '贡献榜', exact: true }).click();
  await expect(page.getByRole('tabpanel', { name: '贡献榜' })).toBeVisible();
  await expect(page.getByText('实时贡献榜')).toBeVisible();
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

test('场景 5：策略 C 原画 FLV 零转码 → 点击 720P 懒触发 → 衍生子流自动切换 → HLS/切回 FLV', async ({
  page,
  request,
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

  const roomId = room.roomId;
  const enterPath = `/api/v1/live/rooms/${encodeURIComponent(room.roomId)}/enter`;
  const abrEnsurePath = `/api/v1/live/rooms/${encodeURIComponent(room.roomId)}/abr/ensure`;
  const masterPath = `/api/v1/live/rooms/${encodeURIComponent(room.roomId)}/master.m3u8`;
  const flvPath = `/srs-live/live/${room.roomId}.flv`;
  let abrEnsureRequestCount = 0;
  page.on('request', (req) => {
    if (
      new URL(req.url()).pathname === abrEnsurePath &&
      req.method() === 'POST'
    ) {
      abrEnsureRequestCount += 1;
    }
  });

  // Strategy C: EnterLiveRoom advertises optional ABR profiles read-only and
  // never triggers transcoding before a viewer requests a derivative or HLS.
  const enterApi = await fetchEnterRoom(request, roomId);
  expect(enterApi.status).toBe(200);
  expect(enterApi.body.abrMode).toBe('pull_on_demand');
  expect(enterApi.body.abrMasterHlsUrl).toBe(masterPath);
  const enterProfiles = Array.isArray(enterApi.body.abrProfiles)
    ? (enterApi.body.abrProfiles as Array<{ quality?: string }>)
    : [];
  const enterProfileQualities = enterProfiles.map((profile) => profile.quality ?? '');
  expect(enterProfileQualities).toContain('origin');
  expect(enterProfileQualities).toContain('720p');
  expect(enterProfileQualities).toContain('480p');

  // Fresh room with no previous derivative/master request must have no MOT
  // derived stream publishing in SRS yet.
  const srsStreamsResponse = await request.get('http://127.0.0.1:1985/api/v1/streams/');
  expect(srsStreamsResponse.status()).toBe(200);
  const srsStreamsPayload = (await srsStreamsResponse.json()) as {
    streams?: Array<{ name?: string }>;
  };
  const derivedNamesBeforeEnter = (srsStreamsPayload.streams ?? [])
    .map((stream) => stream.name ?? '')
    .filter(
      (name) =>
        name === `${roomId}_720p` ||
        name === `${roomId}_480p` ||
        name === `${roomId}_360p`,
    );
  expect(derivedNamesBeforeEnter).toEqual([]);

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
  // Entering the room stays on origin FLV with zero frontend ensure calls.
  expect(abrEnsureRequestCount).toBe(0);

  const lineButton = page.getByRole('button', { name: '切换 CDN 线路' });
  await expect(lineButton).toBeVisible();
  await expect(lineButton).toContainText('FLV 线路1');
  await expect(lineButton.locator('svg.spin')).toHaveCount(0);
  const qualityButton = page.getByRole('button', { name: '切换清晰度' });
  await expect(qualityButton).toBeVisible();
  const qualityMenu = page.getByRole('menu', { name: '清晰度选择' });
  const qualityBadge = page.locator('.player-badge-quality');

  // Strategy C cold start in FLV mode: clicking 720P must not black-screen or
  // force an immediate HLS hop. It wakes on-demand transcoding, polls SRS and
  // auto-switches to the low-latency 720p FLV substream when ready.
  await page.locator('.player-stage').hover();
  await qualityButton.click();
  await expect(qualityMenu).toBeVisible();
  const option720 = qualityMenu.getByRole('menuitemradio', { name: /720P/i });
  await expect(option720).toBeVisible();
  const ensureResponsePromise = page.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === abrEnsurePath &&
      response.request().method() === 'POST' &&
      response.status() === 200
    );
  });
  const flv720RequestPromise = page.waitForRequest(
    (req) =>
      new URL(req.url()).pathname === `/srs-live/live/${roomId}_720p.flv`,
    { timeout: 20_000 },
  );
  await option720.click();
  await expect(
    page.getByText('正在按需启动多画质转码，先保持原画播放，就绪后自动切换'),
  ).toBeVisible();
  const ensureResponse = await ensureResponsePromise;
  expect(ensureResponse.status()).toBe(200);
  const ensurePayload = (await ensureResponse.json()) as {
    mode?: string;
    transcodingActive?: boolean;
    readyQualities?: string[];
    profiles?: Array<{ quality?: string }>;
  };
  expect(ensurePayload.mode).toBe('pull_on_demand');
  expect(Array.isArray(ensurePayload.readyQualities)).toBe(true);
  expect(Array.isArray(ensurePayload.profiles)).toBe(true);
  const flv720Request = await flv720RequestPromise;
  expect(new URL(flv720Request.url()).pathname).toBe(
    `/srs-live/live/${roomId}_720p.flv`,
  );
  await expect(qualityMenu).toBeHidden();
  await expect(qualityBadge).toContainText('720P', { timeout: 20_000 });
  expect(abrEnsureRequestCount).toBeGreaterThanOrEqual(1);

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
  const timeAfterFlv720 = await video.evaluate(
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
    .toBeGreaterThan(timeAfterFlv720 + 0.2);
  await expect
    .poll(async () =>
      video.evaluate((element) => (element as HTMLVideoElement).paused),
    )
    .toBe(false);

  // Switch back to origin FLV: stops derived keepalive and restores origin FLV.
  await page.locator('.player-stage').hover();
  await qualityButton.click();
  await expect(qualityMenu).toBeVisible();
  const backOriginFlvRequestPromise = page.waitForRequest((req) => {
    return new URL(req.url()).pathname === flvPath;
  });
  await qualityMenu
    .getByRole('menuitemradio', { name: /原画/i })
    .click();
  const backOriginFlvRequest = await backOriginFlvRequestPromise;
  expect(new URL(backOriginFlvRequest.url()).pathname).toBe(flvPath);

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
  await page.locator('.player-stage').hover();
  await expect(lineButton).toContainText('HLS 线路1');

  // 真实画质切换 720P -> 480P：验证切档后真实请求衍生流清单/切片、状态徽标
  // 更新为 480P 且 <video> currentTime 持续推进，不会停在旧时间点卡死。
  await page.locator('.player-stage').hover();
  await qualityButton.click();
  await expect(qualityMenu).toBeVisible();
  const hlsOption720 = qualityMenu.getByRole('menuitemradio', { name: /720P/i });
  await expect(hlsOption720).toBeVisible({ timeout: 20_000 });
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
  await hlsOption720.click();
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

test('场景 6：独立连麦测试室房主审批授权上麦、单次推流与刷新保持、下麦释放 PG 麦位', async ({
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
  await page.goto(`/link-mic/${encodeURIComponent(room.roomId)}`);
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

  await expect(
    page.getByRole('heading', { level: 1, name: 'LiveKit 实时语音连麦测试室', exact: true }),
  ).toBeVisible();
  await expect(page.locator('.lms-status-pill')).toContainText('LiveKit 状态：未连接');
  await expect(page.getByText('当前身份：夜航星 (guest)', { exact: true })).toBeVisible();
  await expect(page.getByText('上传后单次推流，播完自动停止', { exact: true })).toBeVisible();
  await expect(page.getByRole('button', { name: '复制双人互麦邀请链接', exact: true })).toBeVisible();
  await expect(page.getByRole('button', { name: '返回直播间', exact: true })).toBeVisible();

  // The studio page must never expose any loop-playback control or wording.
  const initialStudioText = await page.locator('body').innerText();
  expect(initialStudioText).not.toContain('循环播放');
  await expect(page.getByText('循环播放')).toHaveCount(0);
  await expect(page.getByLabel('循环播放本地音频', { exact: true })).toHaveCount(0);
  await expect(page.getByLabel('上传本地音频上麦', { exact: true })).toHaveAttribute(
    'accept',
    'audio/*',
  );

  const leftPanel = page.locator('.lms-panel-left');
  const seatList = leftPanel.locator('.seat-list');
  const expectedInitialSeats = new Set([anchorUid, ...initialActiveMicUids]);
  await expect(seatList.locator('.seat-row')).toHaveCount(expectedInitialSeats.size);
  await expect(seatList).toContainText(anchorUid);
  await expect(leftPanel.locator('.lms-seat-summary')).toContainText(
    `/${maxMicSlots}`,
  );

  const approvalToggle = leftPanel.getByLabel('需房主审批授权', { exact: true });
  await expect(approvalToggle).not.toBeChecked();
  await approvalToggle.check();
  await expect(approvalToggle).toBeChecked();
  await expect(
    leftPanel.getByRole('button', { name: '申请上麦', exact: true }),
  ).toBeVisible();

  await leftPanel.getByRole('button', { name: '申请上麦', exact: true }).click();
  const applicantRow = leftPanel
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

  // Approval auto-signs credentials, connects LiveKit and unlocks audio playback.
  await expect(page.locator('.lms-status-pill')).toContainText('已连接', {
    timeout: 20_000,
  });
  await expect(
    leftPanel.getByRole('button', { name: '下麦并断开', exact: true }),
  ).toBeVisible();
  await expect(leftPanel.locator('.applicant-row')).toHaveCount(0);
  expect(await page.locator('body').innerText()).not.toContain('循环播放');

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

  const expectedAfterJoinSeats = new Set([anchorUid, ...refreshedActiveUids]);
  await expect(seatList.locator('.seat-row')).toHaveCount(expectedAfterJoinSeats.size);
  await expect(seatList).toContainText('夜航星');
  const selfSeatRow = seatList
    .locator('.seat-row')
    .filter({ hasText: '夜航星' });
  await expect(
    selfSeatRow.getByRole('button', { name: '下麦', exact: true }),
  ).toBeVisible();

  await page.getByRole('link', { name: '开播控台', exact: true }).click();
  await expect(page).toHaveURL(/\/studio\/live$/);
  const backEnterPromise = waitEnter();
  await page.goBack();
  await backEnterPromise;
  await expect(page).toHaveURL(new RegExp(`/link-mic/${room.roomId}$`));
  await expect(seatList).toContainText('夜航星');
  await expect(seatList.locator('.seat-row')).toHaveCount(
    expectedAfterJoinSeats.size,
  );
  await expect(page.locator('.lms-status-pill')).toContainText('LiveKit 状态：未连接');
  await expect(
    leftPanel.getByRole('button', { name: '接入 LiveKit 语音', exact: true }),
  ).toBeVisible();
  const backStoredRaw = await page.evaluate((key) => {
    return window.sessionStorage.getItem(key);
  }, storedKey);
  expect(backStoredRaw).not.toBeNull();

  const reloadEnterPromise = waitEnter();
  await page.reload();
  await reloadEnterPromise;
  await expect(seatList).toContainText('夜航星');
  await expect(seatList.locator('.seat-row')).toHaveCount(
    expectedAfterJoinSeats.size,
  );
  const reloadStoredRaw = await page.evaluate((key) => {
    return window.sessionStorage.getItem(key);
  }, storedKey);
  expect(reloadStoredRaw).not.toBeNull();
  await expect(
    leftPanel.getByRole('button', { name: '接入 LiveKit 语音', exact: true }),
  ).toBeVisible();
  await leftPanel
    .getByRole('button', { name: '接入 LiveKit 语音', exact: true })
    .click();
  await expect(page.locator('.lms-status-pill')).toContainText('已连接', {
    timeout: 20_000,
  });

  // Real one-shot WAV upload: no loop option anywhere.
  const wavPath = testInfo.outputPath('linkmic-upload.wav');
  fs.mkdirSync(path.dirname(wavPath), { recursive: true });
  fs.writeFileSync(wavPath, buildTestWav(8, 44100));
  const uploadInput = page.getByLabel('上传本地音频上麦', {
    exact: true,
  });
  await expect(uploadInput).toHaveAttribute('accept', 'audio/*');
  const uploadBodyText = await page.locator('body').innerText();
  expect(uploadBodyText).not.toContain('循环播放');
  await uploadInput.setInputFiles(wavPath);
  await expect(page.locator('.lms-file-status')).toContainText('正在推流', {
    timeout: 20_000,
  });
  await expect(page.locator('.lms-file-status')).toContainText('linkmic-upload.wav');
  await expect(page.locator('.lms-voice-card-self .lms-voice-state')).toContainText(
    '正在推流：linkmic-upload.wav',
    { timeout: 20_000 },
  );
  const stopAudioButton = page.getByRole('button', {
    name: '停止音频',
    exact: true,
  });
  await expect(stopAudioButton).toBeVisible();
  expect(await page.locator('body').innerText()).not.toContain('循环播放');
  await stopAudioButton.click();
  await expect(page.locator('.lms-file-status')).toHaveCount(0, {
    timeout: 15_000,
  });
  await expect(
    page.getByRole('button', { name: '停止音频', exact: true }),
  ).toHaveCount(0);
  await expect(page.locator('.lms-status-pill')).toContainText('已连接');

  const reloadSelfSeatRow = seatList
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
  await expect(seatList).not.toContainText('夜航星');
  await expect(seatList.locator('.seat-row')).toHaveCount(
    expectedInitialSeats.size,
  );
  await expect(page.locator('.lms-status-pill')).toContainText('LiveKit 状态：未连接');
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

test('场景 8：独立连麦测试室双窗口真人互麦（guest + guest_peer2）3A/耳返/设备热切换与真实下行音频包', async ({
  page,
  context,
  request,
}) => {
  test.setTimeout(150_000);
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
  const enterPromiseA = page.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === enterPath &&
      response.request().method() === 'GET'
    );
  });
  await page.goto(`/link-mic/${encodeURIComponent(roomId)}`);
  expect((await enterPromiseA).status()).toBe(200);
  await expect(
    page.getByRole('heading', { level: 1, name: 'LiveKit 实时语音连麦测试室', exact: true }),
  ).toBeVisible();
  await expect(page.getByText('当前身份：夜航星 (guest)', { exact: true })).toBeVisible();

  const leftA = page.locator('.lms-panel-left');
  const approvalToggleA = leftA.getByLabel('需房主审批授权', { exact: true });
  await approvalToggleA.check();
  await expect(approvalToggleA).toBeChecked();
  await leftA.getByRole('button', { name: '申请上麦', exact: true }).click();
  const applicantRowA = leftA
    .locator('.applicant-row')
    .filter({ hasText: '夜航星' });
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
  await expect(page.locator('.lms-status-pill')).toContainText('LiveKit 状态：已连接', {
    timeout: 20_000,
  });
  await expect(
    leftA.getByRole('button', { name: '下麦并断开', exact: true }),
  ).toBeVisible();
  const storedDefaultKeyA = await page.evaluate((key) => {
    return window.sessionStorage.getItem(key);
  }, `media_portal_linkmic:${roomId}`);
  expect(storedDefaultKeyA).not.toBeNull();
  expect(await page.locator('body').innerText()).not.toContain('循环播放');

  // Window B uses a custom guest identity through ?micUid=guest_peer2.
  const pageB = await context.newPage();
  trackPageErrors(pageB, 'window-B');
  const enterResponsePromiseB = pageB.waitForResponse((response) => {
    return (
      new URL(response.url()).pathname === enterPath &&
      response.request().method() === 'GET'
    );
  });
  await pageB.goto(
    `/link-mic/${encodeURIComponent(roomId)}?micUid=guest_peer2`,
  );
  expect((await enterResponsePromiseB).status()).toBe(200);
  await expect(
    pageB.getByRole('heading', { level: 1, name: 'LiveKit 实时语音连麦测试室', exact: true }),
  ).toBeVisible();
  await expect(
    pageB.getByText('当前身份：夜航星 (guest_peer2)', { exact: true }),
  ).toBeVisible();
  await expect(pageB.locator('.lms-invite-guide')).toContainText('受邀身份');
  await expect(pageB.locator('.lms-invite-guide')).toContainText('guest_peer2');

  const leftB = pageB.locator('.lms-panel-left');
  const approvalToggleB = leftB.getByLabel('需房主审批授权', { exact: true });
  await approvalToggleB.check();
  await expect(approvalToggleB).toBeChecked();
  await leftB.getByRole('button', { name: '申请上麦', exact: true }).click();
  const applicantRowB = leftB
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
  await expect(pageB.locator('.lms-status-pill')).toContainText('LiveKit 状态：已连接', {
    timeout: 20_000,
  });
  await expect(
    leftB.getByRole('button', { name: '下麦并断开', exact: true }),
  ).toBeVisible();
  await expect(pageB.locator('.lms-invite-guide')).toHaveCount(0);

  const afterBothJoin = await fetchEnterRoom(request, roomId);
  expect(afterBothJoin.status).toBe(200);
  const activeAfterBothJoin = Array.isArray(
    afterBothJoin.body.room?.activeMicUids,
  )
    ? (afterBothJoin.body.room.activeMicUids as string[])
    : [];
  expect(activeAfterBothJoin).toContain('guest');
  expect(activeAfterBothJoin).toContain('guest_peer2');

  const storedDefaultKeyB = await pageB.evaluate((key) => {
    return window.sessionStorage.getItem(key);
  }, `media_portal_linkmic:${roomId}`);
  expect(storedDefaultKeyB).toBeNull();
  const storedCustomKeyB = await pageB.evaluate((key) => {
    return window.sessionStorage.getItem(key);
  }, `media_portal_linkmic:${roomId}:guest_peer2`);
  expect(storedCustomKeyB).not.toBeNull();

  // Window A: 3A defaults, device list, monitor off by default, mute/unmute and stop.
  await page.bringToFront();
  const rightA = page.locator('.lms-panel-right');
  const selfCardA = page.locator('.lms-voice-card-self');
  await expect(rightA.getByLabel('回声消除 AEC', { exact: true })).toBeChecked();
  await expect(rightA.getByLabel('降噪 NS', { exact: true })).toBeChecked();
  await expect(rightA.getByLabel('自动增益 AGC', { exact: true })).toBeChecked();

  const deviceSelectA = rightA.getByLabel('选择麦克风设备', { exact: true });
  await expect(deviceSelectA).toBeVisible();
  await expect
    .poll(async () => deviceSelectA.locator('option').count(), {
      timeout: 15_000,
    })
    .toBeGreaterThan(1);

  const micButtonA = rightA.getByRole('button', {
    name: '麦克风上麦',
    exact: true,
  });
  await expect(micButtonA).toBeVisible();
  await micButtonA.click();
  await expect(selfCardA.locator('.lms-voice-state')).toContainText(
    '麦克风实时采集',
    { timeout: 20_000 },
  );
  await expect(
    rightA.getByRole('button', { name: '停止麦克风', exact: true }),
  ).toBeVisible();

  const localMeterA = selfCardA.getByRole('meter');
  await expect
    .poll(
      async () => Number((await localMeterA.getAttribute('aria-valuenow')) ?? '0'),
      { timeout: 20_000 },
    )
    .toBeGreaterThan(0);

  const monitorButtonA = rightA.getByRole('button', {
    name: '本地监听开/关',
    exact: true,
  });
  await expect(monitorButtonA).toHaveAttribute('aria-pressed', 'false');
  await expect(
    rightA.getByText('麦克风默认关耳返防啸叫，戴耳机可开启试音', {
      exact: true,
    }),
  ).toBeVisible();
  await monitorButtonA.click();
  await expect(monitorButtonA).toHaveAttribute('aria-pressed', 'true');

  await rightA.getByRole('button', { name: '闭麦', exact: true }).click();
  await expect(selfCardA.locator('.lms-voice-state')).toContainText('已闭麦');
  await expect(localMeterA).toHaveAttribute('aria-valuenow', '0');
  await expect(
    rightA.getByRole('button', { name: '开麦', exact: true }),
  ).toBeVisible();
  await rightA.getByRole('button', { name: '开麦', exact: true }).click();
  await expect(
    rightA.getByRole('button', { name: '闭麦', exact: true }),
  ).toBeVisible();

  // Window B publishes real microphone audio.
  await pageB.bringToFront();
  const rightB = pageB.locator('.lms-panel-right');
  const selfCardB = pageB.locator('.lms-voice-card-self');
  await rightB
    .getByRole('button', { name: '麦克风上麦', exact: true })
    .click();
  await expect(selfCardB.locator('.lms-voice-state')).toContainText(
    '麦克风实时采集',
    { timeout: 20_000 },
  );
  await expect(
    rightB.getByRole('button', { name: '停止麦克风', exact: true }),
  ).toBeVisible();

  // Both windows really subscribe to each other's LiveKit microphone tracks.
  await page.bringToFront();
  const audioA = page.locator('audio[data-linkmic-identity="guest_peer2"]');
  await expect(audioA).toHaveCount(1, { timeout: 25_000 });
  const remoteCardA = page.locator(
    '.lms-voice-card-remote[data-remote-identity="guest_peer2"]',
  );
  await expect(remoteCardA).toBeVisible();
  await expect(remoteCardA).toContainText('远端成员 · guest_peer2');
  await expect(remoteCardA).toContainText('正在接收远端音频');
  await expect(
    page.locator('.lms-playback-bar.is-ok, .lms-playback-bar.is-warning'),
  ).toBeVisible();
  const warningA = page.locator('.lms-playback-bar.is-warning');
  if ((await warningA.count()) > 0) {
    await warningA
      .getByRole('button', { name: '点击开启远端声音', exact: true })
      .click();
  }
  await expect(page.locator('.lms-playback-bar.is-ok')).toContainText(
    '远端语音输出正常 · 已解锁自动播放',
  );
  await expect
    .poll(
      async () =>
        audioA.evaluate((element) => (element as HTMLAudioElement).paused),
      { timeout: 15_000 },
    )
    .toBe(false);
  await expect
    .poll(
      async () =>
        audioA.evaluate((element) => (element as HTMLAudioElement).muted),
      { timeout: 15_000 },
    )
    .toBe(false);
  await expect
    .poll(
      async () =>
        audioA.evaluate((element) => (element as HTMLAudioElement).volume),
      { timeout: 15_000 },
    )
    .toBeGreaterThan(0);
  await expect
    .poll(
      async () =>
        Number(
          await page.locator('[data-linkmic-diagnostic="subscribed-tracks"]').innerText(),
        ),
      { timeout: 15_000 },
    )
    .toBeGreaterThanOrEqual(1);
  await expect
    .poll(
      async () =>
        Number(
          await page.locator('[data-linkmic-diagnostic="inbound-packets"]').innerText(),
        ),
      { timeout: 20_000 },
    )
    .toBeGreaterThan(0);
  await expect
    .poll(
      async () =>
        Number(
          await page.locator('[data-linkmic-diagnostic="outbound-packets"]').innerText(),
        ),
      { timeout: 20_000 },
    )
    .toBeGreaterThan(0);

  await pageB.bringToFront();
  const audioB = pageB.locator('audio[data-linkmic-identity="guest"]');
  await expect(audioB).toHaveCount(1, { timeout: 25_000 });
  const remoteCardB = pageB.locator(
    '.lms-voice-card-remote[data-remote-identity="guest"]',
  );
  await expect(remoteCardB).toBeVisible();
  await expect(remoteCardB).toContainText('远端成员 · guest');
  await expect(remoteCardB).toContainText('正在接收远端音频');
  await expect(
    pageB.locator('.lms-playback-bar.is-ok, .lms-playback-bar.is-warning'),
  ).toBeVisible();
  const warningB = pageB.locator('.lms-playback-bar.is-warning');
  if ((await warningB.count()) > 0) {
    await warningB
      .getByRole('button', { name: '点击开启远端声音', exact: true })
      .click();
  }
  await expect(pageB.locator('.lms-playback-bar.is-ok')).toContainText(
    '远端语音输出正常 · 已解锁自动播放',
  );
  await expect
    .poll(
      async () =>
        audioB.evaluate((element) => (element as HTMLAudioElement).paused),
      { timeout: 15_000 },
    )
    .toBe(false);
  await expect
    .poll(
      async () =>
        audioB.evaluate((element) => (element as HTMLAudioElement).muted),
      { timeout: 15_000 },
    )
    .toBe(false);
  await expect
    .poll(
      async () =>
        audioB.evaluate((element) => (element as HTMLAudioElement).volume),
      { timeout: 15_000 },
    )
    .toBeGreaterThan(0);
  await expect
    .poll(
      async () =>
        Number(
          await pageB.locator('[data-linkmic-diagnostic="inbound-packets"]').innerText(),
        ),
      { timeout: 20_000 },
    )
    .toBeGreaterThan(0);
  await expect
    .poll(
      async () =>
        Number(
          await pageB.locator('[data-linkmic-diagnostic="outbound-packets"]').innerText(),
        ),
      { timeout: 20_000 },
    )
    .toBeGreaterThan(0);

  // Window A stops microphone capture.
  await page.bringToFront();
  await rightA
    .getByRole('button', { name: '停止麦克风', exact: true })
    .click();
  await expect(
    rightA.getByRole('button', { name: '麦克风上麦', exact: true }),
  ).toBeVisible({ timeout: 15_000 });
  await expect(selfCardA.locator('.lms-voice-state')).toHaveText('待采集', {
    timeout: 15_000,
  });
  expect(await page.locator('body').innerText()).not.toContain('循环播放');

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
  await leftA
    .getByRole('button', { name: '下麦并断开', exact: true })
    .click();
  const leaveResponseA = await leaveResponsePromiseA;
  expect(leaveResponseA.status()).toBe(200);
  const leavePayloadA = (await leaveResponseA.json()) as {
    activeMicUids?: string[];
  };
  expect(leavePayloadA.activeMicUids ?? []).not.toContain('guest');
  expect((await leaveRefreshEnterPromiseA).status()).toBe(200);
  await expect(page.locator('.lms-status-pill')).toContainText('LiveKit 状态：未连接');
  await expect(leftA.locator('.seat-list')).not.toContainText('夜航星');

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
  await leftB
    .getByRole('button', { name: '下麦并断开', exact: true })
    .click();
  const leaveResponseB = await leaveResponsePromiseB;
  expect(leaveResponseB.status()).toBe(200);
  const leavePayloadB = (await leaveResponseB.json()) as {
    activeMicUids?: string[];
  };
  expect(leavePayloadB.activeMicUids ?? []).not.toContain('guest_peer2');
  expect((await leaveRefreshEnterPromiseB).status()).toBe(200);
  await expect(pageB.locator('.lms-status-pill')).toContainText('LiveKit 状态：未连接');
  await expect(leftB.locator('.seat-list')).not.toContainText('夜航星');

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
  // Pure live watching UI: only chat/rank tabs and a cyan entry to the studio.
  await expect(page.getByRole('tab')).toHaveCount(2);
  await expect(page.getByRole('tab', { name: '实时聊天', exact: true })).toBeVisible();
  await expect(page.getByRole('tab', { name: '贡献榜', exact: true })).toBeVisible();
  await expect(page.getByRole('tab', { name: '连麦队列', exact: true })).toHaveCount(0);
  await expect(page.getByRole('button', { name: '申请连麦', exact: true })).toHaveCount(0);
  const linkMicEntry = page.getByRole('button', {
    name: '进入连麦测试室',
    exact: true,
  });
  await expect(linkMicEntry).toBeVisible();
  await expect(linkMicEntry).toHaveClass(/btn-cyan-outline/);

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
