import { expect, type Page, test } from '@playwright/test';

/** mock 模式下任意手机号 + 密码都能登录 */
async function login(page: Page) {
  await page.goto('/');
  await page.getByRole('link', { name: '登录' }).click();
  await page.getByPlaceholder('1xxxxxxxxxx').fill('13800000000');
  await page.getByPlaceholder('8–20 位').fill('password123');
  await page.getByRole('button', { name: '登录' }).click();
  await expect(page.getByRole('link', { name: '演示用户' })).toBeVisible();
}

test.describe('投稿续传', () => {
  test('同名同大小但修改时间不同的文件会被拒绝', async ({ page }) => {
    await login(page);

    // 模拟上次中断的会话：fileSize 与即将选择的文件一致，只有 lastModified 不同
    await page.addInitScript(() => {
      localStorage.setItem(
        'mp.upload.session',
        JSON.stringify({
          videoId: 1,
          uploadId: '',
          fileName: 'demo.mp4',
          fileSize: 1024,
          fileModifiedAt: 1,
        }),
      );
    });

    await page.goto('/upload');
    await expect(page.getByText('检测到未完成的上传')).toBeVisible();

    // 选了同大小、但修改时间对不上的文件：必须在发起上传前拒绝，避免新旧分片混拼
    await page.locator('input[type="file"]').first().setInputFiles({
      name: 'demo.mp4',
      mimeType: 'video/mp4',
      buffer: Buffer.alloc(1024),
    });

    await expect(page.getByText('文件修改时间与上次不一致')).toBeVisible();
    // 失败后不应清掉续传入口，用户还可以重新选对的文件
    await expect(page.getByText('检测到未完成的上传')).toBeVisible();
  });
});
