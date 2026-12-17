import { defineConfig } from 'vite';
import type { Plugin } from 'vite';
import react from '@vitejs/plugin-react';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { createLocalMediaMiddleware } from './src/lib/localMediaServer.ts';

const portalRoot = fileURLToPath(new URL('.', import.meta.url));
const repoRoot = path.resolve(portalRoot, '../../..');

function localMediaPlugin(): Plugin {
  return {
    name: 'portal-local-media-server',
    configureServer(server) {
      server.middlewares.use(createLocalMediaMiddleware());
    },
    configurePreviewServer(server) {
      server.middlewares.use(createLocalMediaMiddleware());
    },
  };
}

export default defineConfig({
  plugins: [localMediaPlugin(), react()],
  resolve: {
    alias: {
      '@media/player-sdk': fileURLToPath(
        new URL('../../packages/player-sdk/src/index.ts', import.meta.url),
      ),
      '@media/danmaku-engine': fileURLToPath(
        new URL('../../packages/danmaku-engine/src/index.ts', import.meta.url),
      ),
    },
  },
  server: {
    host: '127.0.0.1',
    port: 5173,
    strictPort: true,
    fs: {
      allow: [repoRoot],
    },
    proxy: {
      '/api': {
        target: process.env.VITE_BFF_TARGET || 'http://127.0.0.1:18080',
        changeOrigin: true,
      },
      '/qoe': {
        target: process.env.VITE_QOE_TARGET || 'http://127.0.0.1:8003',
        changeOrigin: true,
      },
    },
  },
  preview: {
    host: '127.0.0.1',
    port: 5173,
    strictPort: true,
  },
});
