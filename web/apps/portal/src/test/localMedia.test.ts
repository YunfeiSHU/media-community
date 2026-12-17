import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { mkdtemp, mkdir, rm, writeFile } from 'node:fs/promises';
import path from 'node:path';
import {
  buildLocalMediaManifest,
  createLocalMediaMiddleware,
  getLocalMediaDir,
  listLocalMediaFiles,
  naturalCompareFileNames,
  parseEpisodeFromFileName,
  parseRangeHeader,
  resolveMediaFilePath,
  sortLocalMediaFileNames,
} from '../lib/localMediaServer.ts';
import {
  clearLocalMediaCache,
  fetchLocalMediaManifest,
  normalizeLocalMediaManifest,
  pickLocalMediaFileForRoom,
  resolveLocalMediaEpisodeFile,
} from '../lib/localMedia.ts';
import type { LocalMediaFile, LocalMediaManifest } from '../lib/localMedia.ts';

test('parseRangeHeader parses closed, open-ended and suffix ranges', () => {
  assert.deepEqual(parseRangeHeader(undefined, 100), { kind: 'full' });
  assert.deepEqual(parseRangeHeader('', 100), { kind: 'full' });
  assert.deepEqual(parseRangeHeader(null, 100), { kind: 'full' });

  assert.deepEqual(parseRangeHeader('bytes=0-0', 1), { kind: 'range', start: 0, end: 0 });
  assert.deepEqual(parseRangeHeader('bytes=10-20', 1000), { kind: 'range', start: 10, end: 20 });
  assert.deepEqual(parseRangeHeader('bytes=0-99', 100), { kind: 'range', start: 0, end: 99 });
  assert.deepEqual(parseRangeHeader('bytes=100-', 1000), { kind: 'range', start: 100, end: 999 });
  assert.deepEqual(parseRangeHeader('bytes=-100', 1000), { kind: 'range', start: 900, end: 999 });
  assert.deepEqual(parseRangeHeader('bytes=-5000', 1000), { kind: 'range', start: 0, end: 999 });
  assert.deepEqual(parseRangeHeader('bytes=900-5000', 1000), { kind: 'range', start: 900, end: 999 });
  assert.deepEqual(parseRangeHeader('BYTES = 1-2'.replace(' = ', '='), 10), {
    kind: 'range',
    start: 1,
    end: 2,
  });
});

test('parseRangeHeader rejects out-of-bounds and malformed ranges', () => {
  const size = 1000;
  const invalid = [
    'bytes=1000-',
    'bytes=1001-1005',
    'bytes=500-400',
    'bytes=-0',
    'bytes=-',
    'bytes=',
    'bytes=abc-def',
    'bytes=0-1,3-4',
    'items=0-10',
    'bytes=999999999999999999999-',
  ];
  for (const header of invalid) {
    assert.equal(parseRangeHeader(header, size).kind, 'invalid', `expected invalid: ${header}`);
  }
  assert.equal(parseRangeHeader('bytes=0-0', 0).kind, 'invalid');
  assert.equal(parseRangeHeader('bytes=-10', 0).kind, 'invalid');
  assert.equal(parseRangeHeader('bytes=0-1', Number.NaN).kind, 'invalid');
});

test('natural filename sorting orders 1.mp4 ~ 12.mp4 numerically', () => {
  const sorted = sortLocalMediaFileNames([
    '10.mp4',
    '2.mp4',
    '12.mp4',
    '1.mp4',
    '3.mp4',
    '11.mp4',
  ]);
  assert.deepEqual(sorted, ['1.mp4', '2.mp4', '3.mp4', '10.mp4', '11.mp4', '12.mp4']);
  assert.ok(naturalCompareFileNames('2.mp4', '10.mp4') < 0);
  assert.ok(naturalCompareFileNames('10.mp4', '2.mp4') > 0);
  assert.equal(naturalCompareFileNames('1.mp4', '1.mp4'), 0);
  assert.ok(naturalCompareFileNames('Episode2.mp4', 'Episode10.mp4') < 0);
  assert.equal(parseEpisodeFromFileName('12.mp4'), 12);
  assert.equal(parseEpisodeFromFileName('02.mp4'), 2);
  assert.equal(parseEpisodeFromFileName('trailer.mp4'), 0);
});

test('resolveMediaFilePath blocks path traversal and non-mp4 names', () => {
  const mediaDir = path.resolve(process.cwd(), 'media-root');
  const valid = resolveMediaFilePath(mediaDir, '1.mp4');
  assert.equal(valid.ok, true);
  if (valid.ok) {
    assert.equal(valid.filePath, path.resolve(mediaDir, '1.mp4'));
    assert.equal(path.dirname(valid.filePath), mediaDir);
  }

  const badNames = [
    '',
    '../secret.mp4',
    '..\\secret.mp4',
    'sub/1.mp4',
    'sub\\1.mp4',
    '..%2Fsecret.mp4',
    'C:evil.mp4',
    'C:\\evil.mp4',
    '/etc/passwd.mp4',
    'evil.txt',
    '.mp4',
    '.',
    '..',
    'bad\u0000.mp4',
  ];
  for (const name of badNames) {
    const result = resolveMediaFilePath(mediaDir, name);
    assert.equal(result.ok, false, `expected rejection: ${name}`);
    if (!result.ok) {
      assert.equal(result.status, 400);
    }
  }
});

test('getLocalMediaDir reads env override and falls back to default path', () => {
  assert.equal(getLocalMediaDir({ VITE_LOCAL_MEDIA_DIR: '' }), 'D:\\MakeHeroine_MP4');
  assert.equal(
    getLocalMediaDir({ VITE_LOCAL_MEDIA_DIR: ' D:\\CustomMedia ' }),
    'D:\\CustomMedia',
  );
});

test('manifest and streaming middleware serve 206 ranges without buffering files', async () => {
  const tempDir = await mkdtemp(path.join(process.cwd(), '.tmp-local-media-'));
  const fileOne = Buffer.from(Array.from({ length: 100 }, (_, index) => index));
  const fileTwo = Buffer.from('abcdefghij');
  const fileTen = Buffer.from('0123456789');
  let server: ReturnType<typeof createServer> | null = null;
  try {
    await writeFile(path.join(tempDir, '10.mp4'), fileTen);
    await writeFile(path.join(tempDir, '2.mp4'), fileTwo);
    await writeFile(path.join(tempDir, '1.mp4'), fileOne);
    await writeFile(path.join(tempDir, 'ignore.txt'), 'not media');
    await mkdir(path.join(tempDir, 'nested'));
    await writeFile(path.join(tempDir, 'nested', '3.mp4'), 'nested should be ignored');

    const files = await listLocalMediaFiles(tempDir);
    assert.deepEqual(
      files.map((item) => item.name),
      ['1.mp4', '2.mp4', '10.mp4'],
    );
    assert.deepEqual(
      files.map((item) => item.episode),
      [1, 2, 10],
    );
    assert.deepEqual(
      files.map((item) => item.sizeBytes),
      [100, 10, 10],
    );
    assert.deepEqual(
      files.map((item) => item.url),
      ['/media-local/1.mp4', '/media-local/2.mp4', '/media-local/10.mp4'],
    );

    const manifest = await buildLocalMediaManifest(tempDir);
    assert.equal(manifest.available, true);
    assert.equal(manifest.count, 3);
    assert.equal(manifest.files.length, 3);

    const missingManifest = await buildLocalMediaManifest(path.join(tempDir, 'missing-dir'));
    assert.deepEqual(missingManifest, { available: false, count: 0, files: [] });
    assert.deepEqual(await listLocalMediaFiles(path.join(tempDir, 'missing-dir')), []);

    const middleware = createLocalMediaMiddleware({ mediaDir: tempDir });
    server = createServer((req, res) => {
      middleware(req, res, () => {
        res.statusCode = 404;
        res.setHeader('Content-Type', 'text/plain; charset=utf-8');
        res.end('fallthrough');
      });
    });
    await new Promise<void>((resolve) => {
      server?.listen(0, '127.0.0.1', () => resolve());
    });
    const address = server.address();
    assert.ok(address && typeof address !== 'string');
    const base = `http://127.0.0.1:${address.port}`;

    const manifestResponse = await fetch(`${base}/media-local/manifest.json`);
    assert.equal(manifestResponse.status, 200);
    const manifestJson = (await manifestResponse.json()) as {
      available: boolean;
      count: number;
      files: LocalMediaFile[];
    };
    assert.equal(manifestJson.available, true);
    assert.equal(manifestJson.count, 3);
    assert.deepEqual(
      manifestJson.files.map((item) => item.name),
      ['1.mp4', '2.mp4', '10.mp4'],
    );

    const fullResponse = await fetch(`${base}/media-local/1.mp4`);
    assert.equal(fullResponse.status, 200);
    assert.equal(fullResponse.headers.get('content-type'), 'video/mp4');
    assert.equal(fullResponse.headers.get('accept-ranges'), 'bytes');
    assert.equal(fullResponse.headers.get('content-length'), '100');
    assert.equal(fullResponse.headers.get('content-range'), null);
    assert.deepEqual(Buffer.from(await fullResponse.arrayBuffer()), fileOne);

    const rangeResponse = await fetch(`${base}/media-local/1.mp4`, {
      headers: { Range: 'bytes=10-19' },
    });
    assert.equal(rangeResponse.status, 206);
    assert.equal(rangeResponse.headers.get('content-type'), 'video/mp4');
    assert.equal(rangeResponse.headers.get('accept-ranges'), 'bytes');
    assert.equal(rangeResponse.headers.get('content-range'), 'bytes 10-19/100');
    assert.equal(rangeResponse.headers.get('content-length'), '10');
    assert.deepEqual(Buffer.from(await rangeResponse.arrayBuffer()), fileOne.subarray(10, 20));

    const openRangeResponse = await fetch(`${base}/media-local/1.mp4`, {
      headers: { Range: 'bytes=95-' },
    });
    assert.equal(openRangeResponse.status, 206);
    assert.equal(openRangeResponse.headers.get('content-range'), 'bytes 95-99/100');
    assert.equal(openRangeResponse.headers.get('content-length'), '5');
    assert.deepEqual(Buffer.from(await openRangeResponse.arrayBuffer()), fileOne.subarray(95));

    const suffixResponse = await fetch(`${base}/media-local/1.mp4`, {
      headers: { Range: 'bytes=-10' },
    });
    assert.equal(suffixResponse.status, 206);
    assert.equal(suffixResponse.headers.get('content-range'), 'bytes 90-99/100');
    assert.equal(suffixResponse.headers.get('content-length'), '10');
    assert.deepEqual(Buffer.from(await suffixResponse.arrayBuffer()), fileOne.subarray(90));

    const clampResponse = await fetch(`${base}/media-local/1.mp4`, {
      headers: { Range: 'bytes=90-500' },
    });
    assert.equal(clampResponse.status, 206);
    assert.equal(clampResponse.headers.get('content-range'), 'bytes 90-99/100');
    assert.equal(clampResponse.headers.get('content-length'), '10');

    const invalidRangeResponse = await fetch(`${base}/media-local/1.mp4`, {
      headers: { Range: 'bytes=200-300' },
    });
    assert.equal(invalidRangeResponse.status, 416);
    assert.equal(invalidRangeResponse.headers.get('content-range'), 'bytes */100');
    assert.equal(invalidRangeResponse.headers.get('accept-ranges'), 'bytes');

    const malformedRangeResponse = await fetch(`${base}/media-local/1.mp4`, {
      headers: { Range: 'bytes=abc' },
    });
    assert.equal(malformedRangeResponse.status, 416);

    const traversalResponse = await fetch(`${base}/media-local/..%2F..%2Fsecret.mp4`);
    assert.equal(traversalResponse.status, 400);
    const backslashResponse = await fetch(`${base}/media-local/..%5Csecret.mp4`);
    assert.equal(backslashResponse.status, 400);
    const nestedResponse = await fetch(`${base}/media-local/nested/3.mp4`);
    assert.equal(nestedResponse.status, 400);
    const missingResponse = await fetch(`${base}/media-local/missing.mp4`);
    assert.equal(missingResponse.status, 404);
    const fallthroughResponse = await fetch(`${base}/not-media`);
    assert.equal(fallthroughResponse.status, 404);
    assert.equal(await fallthroughResponse.text(), 'fallthrough');
  } finally {
    if (server) {
      await new Promise<void>((resolve) => server?.close(() => resolve()));
    }
    await rm(tempDir, { recursive: true, force: true });
  }
});

test('missing media directory returns available:false and 404 for file requests', async () => {
  const missingDir = path.join(process.cwd(), '.tmp-local-media-missing-dir');
  const middleware = createLocalMediaMiddleware({ mediaDir: missingDir });
  const server = createServer((req, res) => {
    middleware(req, res, () => {
      res.statusCode = 404;
      res.end('fallthrough');
    });
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', () => resolve()));
  const address = server.address();
  assert.ok(address && typeof address !== 'string');
  const base = `http://127.0.0.1:${address.port}`;
  try {
    const manifestResponse = await fetch(`${base}/media-local/manifest.json`);
    assert.equal(manifestResponse.status, 200);
    assert.deepEqual(await manifestResponse.json(), { available: false, count: 0, files: [] });
    const fileResponse = await fetch(`${base}/media-local/1.mp4`);
    assert.equal(fileResponse.status, 404);
  } finally {
    await new Promise<void>((resolve) => server.close(() => resolve()));
  }
});

test('normalizeLocalMediaManifest sanitizes malformed entries and dedupes names', () => {
  assert.deepEqual(normalizeLocalMediaManifest(null), { available: false, count: 0, files: [] });
  assert.deepEqual(normalizeLocalMediaManifest({ available: false, files: [] }), {
    available: false,
    count: 0,
    files: [],
  });
  const manifest = normalizeLocalMediaManifest({
    available: true,
    count: 99,
    files: [
      { name: '1.mp4', episode: 1, sizeBytes: 123, url: '/media-local/1.mp4' },
      { name: '1.mp4', episode: 1, sizeBytes: 123, url: '/media-local/1.mp4' },
      { name: '2.mp4', episode: 'bad', sizeBytes: 'bad' },
      null,
      { name: '', url: '/media-local/empty.mp4' },
    ],
  });
  assert.equal(manifest.available, true);
  assert.equal(manifest.count, 2);
  assert.deepEqual(
    manifest.files.map((item) => item.name),
    ['1.mp4', '2.mp4'],
  );
  assert.equal(manifest.files[1]?.url, '/media-local/2.mp4');
  assert.equal(manifest.files[1]?.episode, 2);
  assert.equal(manifest.files[1]?.sizeBytes, 0);
});

test('fetchLocalMediaManifest caches successful responses and supports force refresh', async () => {
  clearLocalMediaCache();
  let calls = 0;
  const payload = {
    available: true,
    count: 2,
    files: [
      { name: '1.mp4', episode: 1, sizeBytes: 10, url: '/media-local/1.mp4' },
      { name: '2.mp4', episode: 2, sizeBytes: 20, url: '/media-local/2.mp4' },
    ],
  };
  const fetchImpl: typeof fetch = async () => {
    calls += 1;
    return new Response(JSON.stringify(payload), {
      status: 200,
      headers: { 'Content-Type': 'application/json' },
    });
  };
  const [first, second] = await Promise.all([
    fetchLocalMediaManifest({ fetchImpl }),
    fetchLocalMediaManifest({ fetchImpl }),
  ]);
  assert.equal(calls, 1);
  assert.equal(first.available, true);
  assert.equal(first.count, 2);
  assert.equal(second.files.length, 2);
  const cached = await fetchLocalMediaManifest({ fetchImpl });
  assert.equal(calls, 1);
  assert.equal(cached.files[0]?.name, '1.mp4');
  await fetchLocalMediaManifest({ fetchImpl, force: true });
  assert.equal(calls, 2);
  clearLocalMediaCache();
});

test('fetchLocalMediaManifest degrades safely on network or HTTP failures', async () => {
  clearLocalMediaCache();
  const failingFetch: typeof fetch = async () => {
    throw new Error('network down');
  };
  const failed = await fetchLocalMediaManifest({ fetchImpl: failingFetch });
  assert.deepEqual(failed, { available: false, count: 0, files: [] });

  clearLocalMediaCache();
  const errorFetch: typeof fetch = async () =>
    new Response('nope', { status: 500, headers: { 'Content-Type': 'text/plain' } });
  const httpError = await fetchLocalMediaManifest({ fetchImpl: errorFetch });
  assert.deepEqual(httpError, { available: false, count: 0, files: [] });
  clearLocalMediaCache();
});

test('resolveLocalMediaEpisodeFile maps makeine episodes 1..12 and modulo for others', () => {
  const files: LocalMediaFile[] = Array.from({ length: 12 }, (_, index) => ({
    name: `${index + 1}.mp4`,
    episode: index + 1,
    sizeBytes: 100,
    url: `/media-local/${index + 1}.mp4`,
  }));
  const manifest: LocalMediaManifest = { available: true, count: 12, files };

  assert.equal(resolveLocalMediaEpisodeFile(manifest, 'vod_demo_makeine', 1)?.name, '1.mp4');
  assert.equal(resolveLocalMediaEpisodeFile(manifest, 'vod_demo_makeine', 12)?.name, '12.mp4');
  assert.equal(resolveLocalMediaEpisodeFile(manifest, 'vod_demo_makeine', 13), null);
  assert.equal(resolveLocalMediaEpisodeFile(manifest, 'vod_demo_makeine', 0)?.name, '1.mp4');

  assert.equal(resolveLocalMediaEpisodeFile(manifest, 'vod_demo_star_03', 1)?.name, '1.mp4');
  assert.equal(resolveLocalMediaEpisodeFile(manifest, 'vod_demo_star_03', 2)?.name, '2.mp4');
  assert.equal(resolveLocalMediaEpisodeFile(manifest, 'vod_demo_star_03', 13)?.name, '1.mp4');
  assert.equal(resolveLocalMediaEpisodeFile(manifest, 'vod_demo_star_03', 14)?.name, '2.mp4');

  const sparse: LocalMediaManifest = {
    available: true,
    count: 1,
    files: [{ name: '1.mp4', episode: 1, sizeBytes: 10, url: '/media-local/1.mp4' }],
  };
  assert.equal(resolveLocalMediaEpisodeFile(sparse, 'vod_demo_makeine', 2), null);
  assert.equal(resolveLocalMediaEpisodeFile(sparse, 'vod_demo_star_03', 2)?.name, '1.mp4');
  assert.equal(
    resolveLocalMediaEpisodeFile({ available: false, count: 0, files }, 'vod_demo_makeine', 1),
    null,
  );
  assert.equal(resolveLocalMediaEpisodeFile(null, 'vod_demo_makeine', 1), null);
});

test('pickLocalMediaFileForRoom is deterministic by room id hash', () => {
  const files: LocalMediaFile[] = Array.from({ length: 12 }, (_, index) => ({
    name: `${index + 1}.mp4`,
    episode: index + 1,
    sizeBytes: 100,
    url: `/media-local/${index + 1}.mp4`,
  }));
  const manifest: LocalMediaManifest = { available: true, count: 12, files };
  const first = pickLocalMediaFileForRoom(manifest, 'room_882941');
  const second = pickLocalMediaFileForRoom(manifest, 'room_882941');
  assert.ok(first);
  assert.deepEqual(first, second);
  assert.ok(files.some((file) => file.name === first?.name));
  assert.ok(pickLocalMediaFileForRoom(manifest, 'room_other'));
  assert.equal(pickLocalMediaFileForRoom(null, 'room_882941'), null);
  assert.equal(
    pickLocalMediaFileForRoom({ available: false, count: 0, files }, 'room_882941'),
    null,
  );
});
