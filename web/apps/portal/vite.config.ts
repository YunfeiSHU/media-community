import { defineConfig } from 'vite';
import type { Plugin, ProxyOptions } from 'vite';
import react from '@vitejs/plugin-react';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { createLocalMediaMiddleware } from './src/lib/localMediaServer.ts';

const portalRoot = fileURLToPath(new URL('.', import.meta.url));
const repoRoot = path.resolve(portalRoot, '../../..');

type ViteProxyServer = Parameters<NonNullable<ProxyOptions['configure']>>[0];

function attachSrsCacheHeaders(proxy: ViteProxyServer): void {
  proxy.on('proxyRes', (proxyRes, req) => {
    const responseRequest = proxyRes as typeof proxyRes & {
      req?: { url?: string };
    };
    const rawUrl = String(responseRequest.req?.url ?? req?.url ?? '');
    const pathname = rawUrl.split('?')[0] ?? '';
    if (/\.m3u8$/i.test(pathname)) {
      proxyRes.headers['cache-control'] =
        'public, max-age=1, s-maxage=1, stale-while-revalidate=1';
    } else if (/\.(ts|m4s)$/i.test(pathname)) {
      proxyRes.headers['cache-control'] = 'public, max-age=60, immutable';
    } else if (/\.flv$/i.test(pathname)) {
      proxyRes.headers['cache-control'] = 'no-store';
    }
  });
}

const srsLiveProxy: ProxyOptions = {
  target: process.env.VITE_SRS_TARGET || 'http://127.0.0.1:8080',
  changeOrigin: true,
  rewrite: (requestPath: string) => requestPath.replace(/^\/srs-live/, ''),
  configure: (proxy) => attachSrsCacheHeaders(proxy),
};

// SRS HLS playlists/segments use root-relative `/live/...` URLs. Proxy only
// media requests with an SRS extension so SPA routes like `/live/<roomId>`
// still fall through to the frontend router.
const srsRootLiveProxy: ProxyOptions = {
  target: process.env.VITE_SRS_TARGET || 'http://127.0.0.1:8080',
  changeOrigin: true,
  configure: (proxy) => attachSrsCacheHeaders(proxy),
};

const srsApiProxy = {
  target: process.env.VITE_SRS_API_TARGET || 'http://127.0.0.1:1985',
  changeOrigin: true,
  rewrite: (requestPath: string) => requestPath.replace(/^\/srs-api/, ''),
};

const minioVodProxy = {
  target: process.env.VITE_MINIO_TARGET || 'http://127.0.0.1:9000',
  changeOrigin: true,
  rewrite: (requestPath: string) => requestPath.replace(/^\/minio-vod/, ''),
};

const centrifugoWsProxy = {
  target: process.env.VITE_CENTRIFUGO_TARGET || 'http://127.0.0.1:8100',
  changeOrigin: true,
  ws: true,
  rewrite: (requestPath: string) => requestPath.replace(/^\/centrifugo-ws/, ''),
};

const livekitWsProxy = {
  target: process.env.VITE_LIVEKIT_TARGET || 'ws://127.0.0.1:7880',
  ws: true,
  changeOrigin: true,
  rewrite: (requestPath: string) => requestPath.replace(/^\/livekit-ws/, ''),
};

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
      '/drm': {
        target: process.env.VITE_DRM_TARGET || 'http://127.0.0.1:8002',
        changeOrigin: true,
      },
      '/srs-live': srsLiveProxy,
      '^/live/[^?#]+\\.(flv|m3u8|ts)(\\?.*)?$': srsRootLiveProxy,
      '/srs-api': srsApiProxy,
      '/minio-vod': minioVodProxy,
      '/centrifugo-ws': centrifugoWsProxy,
      '/livekit-ws': livekitWsProxy,
    },
  },
  preview: {
    host: '127.0.0.1',
    port: 5173,
    strictPort: true,
    proxy: {
      '/api': {
        target: process.env.VITE_BFF_TARGET || 'http://127.0.0.1:18080',
        changeOrigin: true,
      },
      '/qoe': {
        target: process.env.VITE_QOE_TARGET || 'http://127.0.0.1:8003',
        changeOrigin: true,
      },
      '/drm': {
        target: process.env.VITE_DRM_TARGET || 'http://127.0.0.1:8002',
        changeOrigin: true,
      },
      '/srs-live': srsLiveProxy,
      '^/live/[^?#]+\\.(flv|m3u8|ts)(\\?.*)?$': srsRootLiveProxy,
      '/srs-api': srsApiProxy,
      '/minio-vod': minioVodProxy,
      '/centrifugo-ws': centrifugoWsProxy,
      '/livekit-ws': livekitWsProxy,
    },
  },
});
