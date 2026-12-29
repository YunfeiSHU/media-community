import { test, expect } from '@playwright/test';

const HOOK_BASE = process.env.PHASE11_LIVE_HOOK_URL || 'http://127.0.0.1:19811';
const HOOK_SECRET = process.env.PHASE11_SRS_HOOK_SECRET || 'phase11-e2e-secret';
const EGRESS_TOKEN = process.env.PHASE11_EGRESS_TOKEN || 'phase11-egress-token';

test('Phase 11 全链路实机验收：无冲突混流连麦、审批门禁、PK 送礼能量条与 RTC 超时自动回滚 CDN', async ({
  page,
  request,
}) => {
  const pageErrors: string[] = [];
  page.on('pageerror', (err) => pageErrors.push(err.message));

  // 1. 主播在真实 /studio/live 控台创建主场房间
  await page.goto('/studio/live');
  await page.locator('#studio-room-title').fill('Phase11 联调主场');
  const createRespPromise = page.waitForResponse(
    (r) => new URL(r.url()).pathname === '/api/v1/live/rooms' && r.request().method() === 'POST',
  );
  await page.getByRole('button', { name: '创建房间', exact: true }).click();
  const createResp = await createRespPromise;
  expect(createResp.status()).toBe(200);
  const createdBody = (await createResp.json()) as {
    room: { roomId: string; streamKey: string; srsApp: string; srsStream: string };
  };
  const homeRoomId = createdBody.room.roomId;
  expect(homeRoomId).toBeTruthy();

  // 通过真实 SRS on_publish Webhook 让主场房间进入 LIVE 状态
  const pubHome = await request.post(
    `${HOOK_BASE}/v1/hooks/srs/publish?hook_secret=${encodeURIComponent(HOOK_SECRET)}`,
    {
      data: {
        action: 'on_publish',
        client_id: 'obs-home-1',
        app: createdBody.room.srsApp || 'live',
        stream: createdBody.room.srsStream || homeRoomId,
        param: `?key=${createdBody.room.streamKey}`,
      },
    },
  );
  expect(pubHome.status()).toBe(200);
  expect((await pubHome.json()).code ?? 0).toBe(0);

  // 2. 主播选择 PK 分屏布局并点击“开启连麦”，验证无冲突 _mix 流返回
  await page.getByRole('button', { name: 'PK 分屏', exact: true }).click();
  const startLinkMicPromise = page.waitForResponse(
    (r) =>
      new URL(r.url()).pathname === `/api/v1/live/rooms/${homeRoomId}/link-mic/start` &&
      r.request().method() === 'POST',
  );
  await page.getByRole('button', { name: '开启连麦', exact: true }).click();
  const startLinkMicResp = await startLinkMicPromise;
  expect(startLinkMicResp.status()).toBe(200);
  const startLinkMicBody = (await startLinkMicResp.json()) as { mixSrsStream?: string };
  expect(startLinkMicBody.mixSrsStream).toBe(`${homeRoomId}_mix`);
  await expect(page.getByText(`混流旁路：${homeRoomId}_mix`)).toBeVisible();

  // 模拟 LiveKit Egress 以独立 egress_token 推流 <roomId>_mix（零流名冲突）
  const badMix = await request.post(
    `${HOOK_BASE}/v1/hooks/srs/publish?hook_secret=${encodeURIComponent(HOOK_SECRET)}`,
    {
      data: {
        action: 'on_publish',
        client_id: 'egress-bad',
        app: 'live',
        stream: `${homeRoomId}_mix`,
        param: '?egress_token=wrong',
      },
    },
  );
  expect((await badMix.json()).code).toBe(403);
  const okMix = await request.post(
    `${HOOK_BASE}/v1/hooks/srs/publish?hook_secret=${encodeURIComponent(HOOK_SECRET)}`,
    {
      data: {
        action: 'on_publish',
        client_id: 'egress-mix-1',
        app: 'live',
        stream: `${homeRoomId}_mix`,
        param: `?egress_token=${encodeURIComponent(EGRESS_TOKEN)}`,
      },
    },
  );
  expect((await okMix.json()).code ?? 0).toBe(0);

  // 3. REQ-11.1 安全红线：未获审批游客直接 JoinLinkMic 必须返回 403 FORBIDDEN
  const unapprovedJoin = await request.post(`/api/v1/live/rooms/${homeRoomId}/link-mic/join`, {
    headers: { 'X-LinkMic-Guest-ID': 'guest_unapproved1' },
    data: {},
  });
  expect(unapprovedJoin.status()).toBe(403);

  // 4. 创建客场房间并完成 PK 邀请 -> 接受 -> 送礼实时加分
  const awayRes = await request.post('/api/v1/live/rooms', {
    headers: { 'X-LinkMic-Guest-ID': 'guest_awayanchor' },
    data: { title: 'Phase11 客场', maxMicSlots: 4 },
  });
  expect(awayRes.status()).toBe(200);
  const awayRoom = ((await awayRes.json()) as { room: { roomId: string; streamKey: string } }).room;
  const pubAway = await request.post(
    `${HOOK_BASE}/v1/hooks/srs/publish?hook_secret=${encodeURIComponent(HOOK_SECRET)}`,
    {
      data: {
        action: 'on_publish',
        client_id: 'obs-away-1',
        app: 'live',
        stream: awayRoom.roomId,
        param: `?key=${awayRoom.streamKey}`,
      },
    },
  );
  expect((await pubAway.json()).code ?? 0).toBe(0);

  await page.getByLabel('对手房间号').fill(awayRoom.roomId);
  const pkStartPromise = page.waitForResponse(
    (r) => new URL(r.url()).pathname === `/api/v1/live/rooms/${homeRoomId}/pk/start`,
  );
  await page.getByRole('button', { name: '发起 PK', exact: true }).click();
  const pkStartResp = await pkStartPromise;
  expect(pkStartResp.status()).toBe(200);
  const pkId = ((await pkStartResp.json()) as { session: { pkId: string } }).session.pkId;

  // 客场主播接受 PK
  const acceptResp = await request.post(`/api/v1/live/pk/${pkId}/accept`, {
    headers: { 'X-LinkMic-Guest-ID': 'guest_awayanchor' },
    data: {},
  });
  expect(acceptResp.status()).toBe(200);

  // 观众先充值再给主场送礼，验证真实 PK 计分联动
  await request.post('/api/v1/interact/wallet/recharge', {
    headers: { 'X-LinkMic-Guest-ID': 'guest_viewer1' },
    data: { amountCents: 100000, idempotencyKey: `rech-${Date.now()}` },
  });
  const giftResp = await request.post(`/api/v1/interact/rooms/${homeRoomId}/gifts`, {
    headers: { 'X-LinkMic-Guest-ID': 'guest_viewer1' },
    data: {
      receiverUid: 'guest',
      giftId: 'crown',
      quantity: 1,
      idempotencyKey: `gift-${Date.now()}`,
    },
  });
  expect(giftResp.status()).toBe(200);
  const giftJson = (await giftResp.json()) as { totalCents?: string | number };
  expect(Number(giftJson.totalCents)).toBe(5200);

  // 5. 观众进入直播间：验证 EnterLiveRoom 混流路由 + PK z-40 能量条真实渲染 + 申请连麦
  const viewerPage = await page.context().newPage();
  viewerPage.on('pageerror', (err) => pageErrors.push(err.message));
  const enterPromise = viewerPage.waitForResponse(
    (r) => new URL(r.url()).pathname === `/api/v1/live/rooms/${homeRoomId}/enter`,
  );
  await viewerPage.goto(`/live/${homeRoomId}?micUid=guest_viewer1`);
  const enterResp = await enterPromise;
  expect(enterResp.status()).toBe(200);
  const enterBody = (await enterResp.json()) as {
    room?: { mixSrsStream?: string; linkmicEnabled?: boolean };
    activePk?: { pkId?: string; homeScoreCents?: string | number };
  };
  expect(enterBody.room?.mixSrsStream).toBe(`${homeRoomId}_mix`);
  expect(enterBody.room?.linkmicEnabled).toBe(true);
  expect(Number(enterBody.activePk?.homeScoreCents)).toBe(5200);

  // PK 能量条可见且包含实时 52 分（5200 分 = 52 币）
  await expect(viewerPage.locator('.pk-overlay')).toBeVisible();
  await expect(viewerPage.locator('.pk-overlay')).toContainText('52');

  // 观众点击“申请连麦” -> 按钮变为“待主播审批…”
  await viewerPage.getByRole('button', { name: '申请连麦', exact: true }).click();
  await expect(viewerPage.getByRole('button', { name: '待主播审批…', exact: true })).toBeVisible();

  // 6. 主播在控台刷新审批队列并点击“同意”
  await page.getByRole('button', { name: '刷新队列', exact: true }).click();
  await expect(page.getByText('guest_viewer1')).toBeVisible();
  const approvePromise = page.waitForResponse(
    (r) => new URL(r.url()).pathname === `/api/v1/live/rooms/${homeRoomId}/link-mic/approve`,
  );
  await page.getByRole('button', { name: '同意', exact: true }).click();
  expect((await approvePromise).status()).toBe(200);

  // 7. 审批通过后 JoinLinkMic 成功拿到 LiveKit Token；浏览器端再次点击“申请连麦”检测到 APPROVED 后自动发起切麦，
  // 在无真实 LiveKit WS 时于 <1s 内自动回滚至 CDN 播放并展示非致命提示，零未捕获异常。
  const joinAfterApprove = await request.post(`/api/v1/live/rooms/${homeRoomId}/link-mic/join`, {
    headers: { 'X-LinkMic-Guest-ID': 'guest_viewer1' },
    data: {},
  });
  expect(joinAfterApprove.status()).toBe(200);
  const joinJson = (await joinAfterApprove.json()) as { rtcToken?: string; livekitRoomName?: string };
  expect(joinJson.rtcToken).toBeTruthy();
  expect(joinJson.livekitRoomName).toBe(`lk_${homeRoomId}`);

  await viewerPage.reload();
  await expect(viewerPage.locator('.pk-overlay')).toBeVisible();
  await viewerPage.getByRole('button', { name: '申请连麦', exact: true }).click();
  await expect(
    viewerPage.getByText(/已自动回滚至 CDN 播放|已保持 CDN 观看/),
  ).toBeVisible({ timeout: 10_000 });
  await expect(viewerPage.locator('.pk-overlay')).toBeVisible();

  await viewerPage.close();
  expect(pageErrors).toEqual([]);
});
