import fs from 'node:fs';
import path from 'node:path';
import { defineConfig } from '@playwright/test';

// Reuse the locally cached Chromium build when its revision differs from the
// one pinned by the installed Playwright package (avoids downloading browsers).
function resolveCachedChromium(): string | undefined {
  const override = process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH?.trim();
  if (override && fs.existsSync(override)) {
    return override;
  }
  const localAppData = process.env.LOCALAPPDATA;
  if (!localAppData) {
    return undefined;
  }
  const browsersRoot = path.join(localAppData, 'ms-playwright');
  if (!fs.existsSync(browsersRoot)) {
    return undefined;
  }
  const revisions = fs
    .readdirSync(browsersRoot)
    .filter((name) => /^chromium-\d+$/.test(name))
    .sort();
  for (const revision of revisions.reverse()) {
    const candidate = path.join(browsersRoot, revision, 'chrome-win64', 'chrome.exe');
    if (fs.existsSync(candidate)) {
      return candidate;
    }
  }
  return undefined;
}

const cachedChromium = resolveCachedChromium();

export default defineConfig({
  testDir: './e2e',
  testIgnore:
    process.env.PLAYWRIGHT_INCLUDE_PHASE11 === '1'
      ? ['studio-quality.spec.ts']
      : ['studio-quality.spec.ts', 'linkmic-pk-ui.spec.ts'],
  workers: 1,
  fullyParallel: false,
  retries: 0,
  timeout: 60_000,
  reporter: [
    ['list'],
    [
      'json',
      {
        outputFile:
          process.env.PLAYWRIGHT_JSON_OUTPUT_NAME?.trim() || 'test-results/results.json',
      },
    ],
  ],
  expect: {
    timeout: 15_000,
  },
  use: {
    baseURL:
      process.env.PLAYWRIGHT_BASE_URL?.trim() || 'http://127.0.0.1:5173',
    trace: 'on',
    screenshot: 'only-on-failure',
    launchOptions: {
      ...(cachedChromium ? { executablePath: cachedChromium } : {}),
      args: [
        '--use-fake-ui-for-media-stream',
        '--use-fake-device-for-media-stream',
      ],
    },
  },
});
