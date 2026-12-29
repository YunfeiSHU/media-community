import { defineConfig } from '@playwright/test';
import base from './playwright.config';

export default defineConfig(base, {
  testIgnore: [],
  testMatch: 'studio-quality.spec.ts',
  globalSetup: './e2e/studio-setup.ts',
  use: { baseURL: 'http://127.0.0.1:15173', trace: 'off' },
});
