import { createServer } from 'node:http';
import path from 'node:path';
import { spawn, type ChildProcess } from 'node:child_process';
import { setTimeout as wait } from 'node:timers/promises';

const env = {
  DATABASE_URL: '', REDIS_ADDR: '', KAFKA_BROKERS: '', CLICKHOUSE_HTTP_URL: '',
  APP_ENV: 'test', SRS_HOOK_SECRET: 'local-playwright', SRS_API_URL: 'http://127.0.0.1:19989',
  LIVE_GRPC_ADDR: '127.0.0.1:19902', LIVE_WEBHOOK_ADDR: '127.0.0.1:19801',
  BFF_HTTP_ADDR: '127.0.0.1:19800', QOE_HTTP_ADDR: '127.0.0.1:19803',
  QOE_GRPC_ADDR: '127.0.0.1:19906', VITE_BFF_TARGET: 'http://127.0.0.1:19800',
  VITE_QOE_TARGET: 'http://127.0.0.1:19803', VITE_QOE_REPORT_REGION: 'local',
};

// Retain handles to exactly the test processes, including on Windows.
export default async function setup() {
  const children: ChildProcess[] = [];
  // Test double for the external media node. Never report a fake healthy stream.
  const kicks: string[] = [];
  const srs = createServer((req, res) => {
    if (req.method === 'DELETE' && req.url?.startsWith('/api/v1/clients/')) {
      kicks.push(req.url);
      res.end('{"code":0}');
    } else if (req.url === '/test-kicks') {
      res.end(JSON.stringify(kicks));
    } else {
      res.writeHead(503).end();
    }
  });
  await new Promise<void>((resolve, reject) => {
    srs.once('error', reject);
    srs.listen(19989, '127.0.0.1', resolve);
  });
  const close = async () => {
    srs.close();
    srs.closeAllConnections();
    await Promise.all(children.reverse().map(async child => {
      if (child.exitCode !== null || child.signalCode !== null || !child.pid) return;
      const closed = new Promise<void>(resolve => child.once('exit', () => resolve()));
      child.kill();
      await closed;
    }));
  };
  try {
    for (const name of ['live-ctrl', 'qoe-ingest', 'bff-web', 'vite']) {
      const vite = name === 'vite';
      const file = vite ? process.execPath : path.resolve('../../../.playwright-cli',
        name + (process.platform === 'win32' ? '.exe' : ''));
      const child = spawn(file, vite ? ['node_modules/vite/bin/vite.js', '--port', '15173'] : [],
        { env: { ...process.env, ...env }, windowsHide: true, stdio: 'inherit' });
      children.push(child);
      await new Promise<void>((resolve, reject) => {
        child.once('spawn', resolve);
        child.once('error', reject);
      });
    }
    for (let n = 0; n < 100; n++) {
      if (children.some(c => c.exitCode !== null)) throw new Error('Test process exited early');
      const ready = await Promise.all(['15173/', '19803/healthz', '19800/healthz'].map(
        url => fetch('http://127.0.0.1:' + url).then(r => r.ok, () => false)));
      if (ready.every(Boolean)) return close;
      await wait(200);
    }
    throw new Error('Studio test stack unavailable');
  } catch (error) {
    await close();
    throw error;
  }
}
