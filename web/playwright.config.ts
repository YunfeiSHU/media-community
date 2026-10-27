import { defineConfig, devices } from '@playwright/test';

/**
 * E2E 配置（mock 模式）。
 *
 * 当前开发沙箱无法启动浏览器（子进程受限），这份配置用于本机执行：
 *   pnpm e2e
 *
 * 默认跑 mock 模式（VITE_USE_MOCK=1），因此不依赖后端；
 * 需要联调真实接口时用 playwright.real.config.ts（VITE_USE_MOCK=0）。
 *
 * 两个刻意的选择：
 *  - `reuseExistingServer: false`：复用 5173 上现成的 dev server 时，无法保证它是不是
 *    以 VITE_USE_MOCK=0 启动的（real 配置会那样起），会把 mock 用例跑成真实接口；
 *  - 端口可用 `E2E_PORT` 覆盖：5173 被占用时换个端口即可，不必先杀别人的进程。
 */
const port = Number(process.env.E2E_PORT ?? 5173);
const baseURL = `http://localhost:${port}`;

export default defineConfig({
  testDir: './e2e',
  timeout: 30_000,
  fullyParallel: true,
  retries: 0,
  reporter: 'list',
  use: {
    baseURL,
    trace: 'on-first-retry',
  },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
  webServer: {
    command: `pnpm dev --port ${port} --strictPort`,
    url: baseURL,
    reuseExistingServer: false,
    timeout: 120_000,
    env: { ...process.env, VITE_USE_MOCK: '1' } as Record<string, string>,
  },
});
