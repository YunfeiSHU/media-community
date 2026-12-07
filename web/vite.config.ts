import { defineConfig, type Plugin } from 'vite';
import react from '@vitejs/plugin-react';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath, URL } from 'node:url';

/** 开发/预览模式下将 /__demo-vod/ 映射到本地裁剪的测试 HLS 切片，避免离线预览时无画面。 */
function localDemoVodPlugin(): Plugin {
  const hlsDir = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../.tmp-build/makeheroine-hls');
  const serve = (reqUrl: string | undefined, res: import('node:http').ServerResponse, next: () => void) => {
    if (!reqUrl?.startsWith('/__demo-vod/')) return next();
    const rel = reqUrl.replace('/__demo-vod/', '').split('?')[0];
    const target = path.resolve(hlsDir, rel);
    if (!target.startsWith(hlsDir) || !fs.existsSync(target)) return next();
    res.setHeader(
      'Content-Type',
      rel.endsWith('.m3u8') ? 'application/vnd.apple.mpegurl' : 'video/mp2t',
    );
    fs.createReadStream(target).pipe(res);
  };
  return {
    name: 'local-demo-vod',
    configureServer(server) {
      server.middlewares.use((req, res, next) => serve(req.url, res, next));
    },
    configurePreviewServer(server) {
      server.middlewares.use((req, res, next) => serve(req.url, res, next));
    },
  };
}

// 开发环境统一走代理：浏览器只看到 http://localhost:5173，
// 因此页面与接口同源，不触发 CORS 预检（生产由 Nginx 同源反代，道理相同）。
export default defineConfig({
  base: process.env.VITE_STATIC_CDN_BASE || '/',
  plugins: [react(), localDemoVodPlugin()],
  resolve: {
    // 用 import.meta.url 而不是 __dirname：本文件是 ESM，__dirname 不存在
    alias: { '@': fileURLToPath(new URL('./src', import.meta.url)) },
  },
  server: {
    port: 5173,
    watch: {
      // Windows 上编辑器/脚本工具会在项目内写临时目录，Vite 的 chokidar 对
      // `.tmp-*.tmpdir` 做 watch 会抛 EBUSY 直接把 dev server 打挂（实测）。
      ignored: ['**/*.tmpdir/**', '**/.tmp-*', '**/tmp-*.mjs'],
    },
    proxy: {
      '/api': { target: 'http://localhost:8000', changeOrigin: true },
      '/ws': { target: 'ws://localhost:8000', ws: true },
      '/media': { target: 'http://localhost:9000', changeOrigin: true },
      '/live': { target: 'http://localhost:8088', changeOrigin: true },
    },
  },
  build: {
    sourcemap: false,
    rollupOptions: {
      output: {
        manualChunks: {
          // 播放器体积大，只在播放页动态 import，这里单独拆包避免拖累首屏
          hls: ['hls.js'],
        },
      },
    },
  },
});
