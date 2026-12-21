import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createServer, request as httpRequest } from 'node:http';
import type { IncomingHttpHeaders } from 'node:http';
import { mkdtemp, rm, writeFile } from 'node:fs/promises';
import path from 'node:path';
import {
  DEFAULT_LINKMIC_AUDIO_FILE,
  LOCAL_AUDIO_INFO_PATH,
  LOCAL_AUDIO_SAMPLE_PATH,
  createLocalMediaMiddleware,
  getLocalLinkMicAudioFile,
  resolveLocalAudioFile,
} from '../lib/localMediaServer.ts';

test('getLocalLinkMicAudioFile honors env override and defaults to the Botan voice file', () => {
  assert.equal(getLocalLinkMicAudioFile({}), DEFAULT_LINKMIC_AUDIO_FILE);
  assert.equal(
    getLocalLinkMicAudioFile({ VITE_LINKMIC_AUDIO_FILE: '' }),
    DEFAULT_LINKMIC_AUDIO_FILE,
  );
  assert.equal(
    getLocalLinkMicAudioFile({ VITE_LINKMIC_AUDIO_FILE: ' D:\\voice\\botan.mp3 ' }),
    'D:\\voice\\botan.mp3',
  );
  assert.ok(DEFAULT_LINKMIC_AUDIO_FILE.endsWith('botan-r6-neko-opening.mp3'));
  assert.equal(resolveLocalAudioFile({ audioFile: ' C:\\voice\\x.mp3 ' }), ' C:\\voice\\x.mp3 '.trim());
  assert.equal(resolveLocalAudioFile({ audioFile: () => 'C:\\voice\\f.mp3' }), 'C:\\voice\\f.mp3');
});

interface SimpleHttpResponse {
  status: number;
  headers: IncomingHttpHeaders;
  body: Buffer;
}

function sendHttpRequest(
  port: number,
  urlPath: string,
  options: { method?: string; headers?: Record<string, string> } = {},
): Promise<SimpleHttpResponse> {
  return new Promise((resolve, reject) => {
    const req = httpRequest(
      {
        hostname: '127.0.0.1',
        port,
        path: urlPath,
        method: options.method ?? 'GET',
        headers: options.headers,
      },
      (res) => {
        const chunks: Buffer[] = [];
        res.on('data', (chunk: Buffer | string) => {
          chunks.push(typeof chunk === 'string' ? Buffer.from(chunk) : chunk);
        });
        res.on('end', () => {
          resolve({
            status: res.statusCode ?? 0,
            headers: res.headers,
            body: Buffer.concat(chunks),
          });
        });
      },
    );
    req.on('error', reject);
    req.end();
  });
}

test('audio middleware serves info, full/range streams and graceful missing-file responses', async () => {
  const tempDir = await mkdtemp(path.join(process.cwd(), '.tmp-local-audio-'));
  const audioBytes = Buffer.from(
    Array.from({ length: 128 }, (_, index) => (index * 7) % 256),
  );
  const audioFile = path.join(tempDir, 'botan-test.mp3');
  const missingFile = path.join(tempDir, 'missing-botan.mp3');
  await writeFile(audioFile, audioBytes);

  const middleware = createLocalMediaMiddleware({ audioFile });
  const server = createServer((req, res) => {
    middleware(req, res, () => {
      res.statusCode = 404;
      res.setHeader('Content-Type', 'text/plain; charset=utf-8');
      res.end('fallthrough');
    });
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', () => resolve()));
  const address = server.address();
  assert.ok(address && typeof address !== 'string');
  const port = address.port;

  try {
    const infoResponse = await sendHttpRequest(port, LOCAL_AUDIO_INFO_PATH);
    assert.equal(infoResponse.status, 200);
    assert.equal(infoResponse.headers['content-type'], 'application/json; charset=utf-8');
    assert.equal(infoResponse.headers['cache-control'], 'no-store');
    assert.deepEqual(JSON.parse(infoResponse.body.toString('utf8')), {
      available: true,
      fileName: 'botan-test.mp3',
      url: LOCAL_AUDIO_SAMPLE_PATH,
    });

    const fullResponse = await sendHttpRequest(port, LOCAL_AUDIO_SAMPLE_PATH);
    assert.equal(fullResponse.status, 200);
    assert.equal(fullResponse.headers['content-type'], 'audio/mpeg');
    assert.equal(fullResponse.headers['accept-ranges'], 'bytes');
    assert.equal(fullResponse.headers['content-length'], '128');
    assert.equal(fullResponse.headers['content-range'], undefined);
    assert.deepEqual(fullResponse.body, audioBytes);

    const rangeResponse = await sendHttpRequest(port, LOCAL_AUDIO_SAMPLE_PATH, {
      headers: { Range: 'bytes=10-19' },
    });
    assert.equal(rangeResponse.status, 206);
    assert.equal(rangeResponse.headers['content-type'], 'audio/mpeg');
    assert.equal(rangeResponse.headers['accept-ranges'], 'bytes');
    assert.equal(rangeResponse.headers['content-range'], 'bytes 10-19/128');
    assert.equal(rangeResponse.headers['content-length'], '10');
    assert.deepEqual(rangeResponse.body, audioBytes.subarray(10, 20));

    const suffixRangeResponse = await sendHttpRequest(port, LOCAL_AUDIO_SAMPLE_PATH, {
      headers: { Range: 'bytes=-8' },
    });
    assert.equal(suffixRangeResponse.status, 206);
    assert.equal(suffixRangeResponse.headers['content-range'], 'bytes 120-127/128');
    assert.deepEqual(suffixRangeResponse.body, audioBytes.subarray(120));

    const invalidRangeResponse = await sendHttpRequest(port, LOCAL_AUDIO_SAMPLE_PATH, {
      headers: { Range: 'bytes=500-600' },
    });
    assert.equal(invalidRangeResponse.status, 416);
    assert.equal(invalidRangeResponse.headers['content-range'], 'bytes */128');

    const headResponse = await sendHttpRequest(port, LOCAL_AUDIO_SAMPLE_PATH, {
      method: 'HEAD',
    });
    assert.equal(headResponse.status, 200);
    assert.equal(headResponse.headers['content-length'], '128');

    const fallthroughResponse = await sendHttpRequest(port, '/not-audio');
    assert.equal(fallthroughResponse.status, 404);
    assert.equal(fallthroughResponse.body.toString('utf8'), 'fallthrough');
  } finally {
    await new Promise<void>((resolve) => server.close(() => resolve()));
    await rm(tempDir, { recursive: true, force: true });
  }

  const missingMiddleware = createLocalMediaMiddleware({ audioFile: missingFile });
  const missingServer = createServer((req, res) => {
    missingMiddleware(req, res, () => {
      res.statusCode = 404;
      res.end('fallthrough');
    });
  });
  await new Promise<void>((resolve) => missingServer.listen(0, '127.0.0.1', () => resolve()));
  const missingAddress = missingServer.address();
  assert.ok(missingAddress && typeof missingAddress !== 'string');
  const missingPort = missingAddress.port;
  try {
    const infoResponse = await sendHttpRequest(missingPort, LOCAL_AUDIO_INFO_PATH);
    assert.equal(infoResponse.status, 200);
    assert.deepEqual(JSON.parse(infoResponse.body.toString('utf8')), {
      available: false,
      fileName: 'missing-botan.mp3',
      url: LOCAL_AUDIO_SAMPLE_PATH,
    });
    const sampleResponse = await sendHttpRequest(missingPort, LOCAL_AUDIO_SAMPLE_PATH);
    assert.equal(sampleResponse.status, 404);
    assert.equal(sampleResponse.body.toString('utf8'), 'Audio file not found');
  } finally {
    await new Promise<void>((resolve) => missingServer.close(() => resolve()));
  }
});
