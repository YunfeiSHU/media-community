import crypto from 'node:crypto';
import { test, expect } from '@playwright/test';
import type { APIRequestContext } from '@playwright/test';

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
