import fs from 'node:fs';
import path from 'node:path';
import { expect, test } from '@playwright/test';

const tmpBuildDir = path.resolve(process.cwd(), '../.tmp-build');
const clipPath = path.join(tmpBuildDir, 'makeheroine-test.mp4');
const hlsDir = path.join(tmpBuildDir, 'makeheroine-hls');
const hlsIndexPath = path.join(hlsDir, 'index.m3u8');

test.describe('GiliGili 点播与测试视频', () => {
  test('首页展示 GiliGili 品牌并正常播放裁剪后的 HLS 点播片段', async ({ page }) => {
    test.skip(!fs.existsSync(hlsIndexPath), '缺少 .tmp-build/makeheroine-hls 测试切片');

    await page.route('**/__demo-vod/**', async (route) => {
      const url = route.request().url();
      if (url.endsWith('.m3u8')) {
        await route.fulfill({
          status: 200,
          contentType: 'application/vnd.apple.mpegurl',
          body: fs.readFileSync(hlsIndexPath),
        });
        return;
      }
      const segName = path.basename(new URL(url).pathname);
      const segPath = path.join(hlsDir, segName);
      if (segName.endsWith('.ts') && fs.existsSync(segPath)) {
        await route.fulfill({
          status: 200,
          contentType: 'video/mp2t',
          body: fs.readFileSync(segPath),
        });
        return;
      }
      await route.abort();
    });

    await page.goto('/');
    await expect(page).toHaveTitle('GiliGili');
    await expect(page.getByText('GiliGili').first()).toBeVisible();

    await page.locator('a[href^="/video/"]').first().click();
    await expect(page).toHaveURL(/\/video\/\d+/);

    const video = page.locator('video').first();
    await expect(video).toBeVisible();

    // 等待 hls.js 加载切片并解析出 1280x720 真实视频尺寸与时长
    await expect
      .poll(
        async () =>
          video.evaluate((el: HTMLVideoElement) => ({
            readyState: el.readyState,
            width: el.videoWidth,
            height: el.videoHeight,
            duration: el.duration,
          })),
        { timeout: 15_000 },
      )
      .toMatchObject({
        width: 1280,
        height: 720,
      });

    // 静音起播并校验播放进度推进
    await video.evaluate(async (el: HTMLVideoElement) => {
      el.muted = true;
      await el.play();
    });
    await expect
      .poll(async () => video.evaluate((el: HTMLVideoElement) => el.currentTime), { timeout: 10_000 })
      .toBeGreaterThan(0.1);
  });

  test('投稿页可选择裁剪后的 makeheroine-test.mp4 片段并校验文件信息', async ({ page }) => {
    test.skip(!fs.existsSync(clipPath), '缺少 .tmp-build/makeheroine-test.mp4 测试片段');

    await page.goto('/');
    await page.getByRole('link', { name: '登录' }).click();
    await page.getByPlaceholder('1xxxxxxxxxx').fill('13800000000');
    await page.getByPlaceholder('8–20 位').fill('password123');
    await page.getByRole('button', { name: '登录' }).click();
    await expect(page.getByRole('link', { name: '演示用户' })).toBeVisible();

    await page.goto('/upload');
    await page.getByPlaceholder('给视频起个标题').fill('MakeHeroine 片段点播测试');
    await page.locator('input[type="file"][accept*=".mp4"]').setInputFiles(clipPath);

    await expect(page.getByText(/makeheroine-test\.mp4/)).toBeVisible();
    await expect(page.getByRole('button', { name: '开始上传' })).toBeEnabled();
  });
});
