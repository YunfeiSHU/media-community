import { test, expect } from '@playwright/test';

test('主播快照隔离、直播间增量质检和缺测降级', async ({ page, request }) => {
  const requests: string[] = [];
  const evidence = process.env.STUDIO_EVIDENCE_DIR;
  page.on('request', r => requests.push(r.url()));
  await page.goto('/studio/live');
  await page.locator('#studio-room-title').fill('联调测试场');
  const created = page.waitForResponse(r => r.url().endsWith('/api/v1/live/rooms') && r.request().method() === 'POST');
  await page.getByRole('button', { name: '创建房间', exact: true }).click();
  const response = await created;
  expect(response.ok()).toBeTruthy();
  const body = await response.json();
  const id = body.room.roomId ?? body.room.room_id;
  const path = '/api/v1/studio/rooms/' + id;
  const hook = 'http://127.0.0.1:19801/v1/hooks/srs/';
  const action = async (name: string, client: string) => {
    const res = await request.post(hook + name + '?hook_secret=local-playwright', {
      data: { app: 'live', stream: id, client_id: client, action: 'on_' + name,
        param: '?key=' + (body.room.streamKey ?? body.room.stream_key) },
    });
    expect(res.ok()).toBe(true);
    expect((await res.json()).code ?? 0).toBe(0);
  };
  await action('publish', 'publisher-a');
  const old = (await (await page.request.get(path + '/snapshot')).json()).publishId;
  expect(old).toBeTruthy();
  await action('publish', 'publisher-b');
  await action('unpublish', 'publisher-a');
  const panel = page.getByRole('region', { name: '房间播放质量' });
  await expect(panel).toContainText('暂无播放样本');
  const snap = await page.request.get(path + '/snapshot');
  expect(snap.ok()).toBeTruthy();
  expect((await snap.json()).status).toBe('ROOM_STATUS_LIVE');
  expect((await snap.json()).media).toBe('unknown');
  const publishId = (await snap.json()).publishId;
  expect(publishId).not.toBe(old);
  const stop = path + '/stop';
  expect((await request.post(stop, { data: { publishId } })).status()).toBe(403);
  expect((await page.request.post(stop, { data: { publishId: old } })).status()).toBe(409);
  await page.getByRole('button', { name: '重新检测' }).click();
  const end = page.getByRole('button', { name: '结束当前推流' });
  await expect(end).toBeEnabled();
  page.once('dialog', d => d.accept());
  const receipt = page.waitForResponse(r => r.url().endsWith('/stop'));
  await end.click();
  expect((await receipt).status()).toBe(202);
  await expect(page.getByRole('button', { name: '等待断流确认' })).toBeDisabled();
  expect((await page.request.post(stop, { data: { publishId } })).status()).toBe(202);
  expect(await (await request.get('http://127.0.0.1:19989/test-kicks')).json())
    .toEqual(['/api/v1/clients/publisher-b']);
  await action('unpublish', 'publisher-b');
  expect((await (await page.request.get(path + '/snapshot')).json()).status).toBe('ROOM_STATUS_IDLE');
  await page.getByRole('button', { name: '重新检测' }).click();
  await expect(page.getByRole('button', { name: '等待断流确认' })).toHaveCount(0);
  await action('publish', 'publisher-c');
  expect((await page.request.post(stop, { data: { publishId } })).status()).toBe(409);
  expect((await (await page.request.get(path + '/snapshot')).json()).status).toBe('ROOM_STATUS_LIVE');
  expect(await snap.text()).not.toMatch(/streamKey|stream_key|pushUrl|token/i);
  expect((await request.get(path + '/quality')).status()).toBe(403);
  expect((await request.get(path + '/snapshot')).status()).toBe(403);
  expect(requests.some(url => url.includes('/enter') || url.includes('/srs-api/'))).toBeFalsy();

  // Inject deterministic telemetry through the real HTTP ingest, replaying the same event.
  const sample = { session_id: 'case1', event_id: 'case1-1', kind: 'interval',
    resource_id: 'live:' + id, cdn_provider: 'srs', region: 'local',
    play_ms: 9200, stall_duration_ms: 800, ttff_ms: 320, timestamp_ms: Date.now() };
  for (const event of [sample, sample, { ...sample, session_id: 'other', resource_id: 'live:other' }]) {
    const res = await page.request.post('/qoe/v1/report', { data: { events: [event] } });
    expect((await res.json()).accepted).toBe(1);
  }
  await panel.getByRole('button').click();
  await expect(panel).toContainText('8.0%');
  await expect(panel).toContainText('320 ms');
  if (evidence) await panel.screenshot({ path: evidence + '/studio-panel.png' });
  await page.goto('/monitor/qoe');
  await expect(panel).toContainText('8.0%');
  await expect(panel).toContainText('播放会话　1');
  await page.getByRole('button', { name: '点播', exact: true }).click();
  await expect(panel).toHaveCount(0);
  await page.getByRole('button', { name: '直播', exact: true }).click();
  await expect(panel).toContainText('8.0%');
  await page.setViewportSize({ width: 390, height: 844 });
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
  if (evidence) await page.screenshot({ path: evidence + '/quality-mobile.png', fullPage: true });
  await page.route('**/quality', r => r.fulfill({ status: 503, body: '{}' }));
  await panel.getByRole('button').click();
  await expect(panel).toContainText('服务端质量数据不可用');
  await expect(panel).not.toContainText('8.0%');
});

test('浏览器实际播放中产生心跳并在暂停后结算', async ({ page }) => {
  await page.goto('/monitor/qoe');
  const rows = await page.evaluate(async () => {
    const modulePath = '/src/lib/playbackQoe.ts';
    const { observePlayback } = await import(modulePath);
    const events: Array<Record<string, number>> = [];
    const video = document.createElement('video');
    const canvas = document.createElement('canvas');
    const ctx = canvas.getContext('2d')!;
    video.srcObject = canvas.captureStream(15);
    video.muted = true;
    const timer = setInterval(() => ctx.fillRect(0, 0, 20, 20), 60);
    const stop = observePlayback(video, 'live:test', 'local', () => {}, undefined,
      (event: Record<string, number>) => events.push(event));
    await video.play();
    await new Promise(r => setTimeout(r, 10500));
    const beforeEnd = events.length;
    video.pause();
    stop();
    clearInterval(timer);
    return { events, beforeEnd };
  });
  expect(rows.beforeEnd).toBe(1);
  expect(rows.events[0]?.play_ms).toBeGreaterThan(9000);
  expect(rows.events[0]?.stall_duration_ms).toBe(0);
});
