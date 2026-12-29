const {test} = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');
const source = fs.readFileSync(__dirname + '/vod-fallback.js', 'utf8');
const origin = 'https://vod.test:8443';
const path = '/minio-vod/vod-media/demo/seg.m4s?sig=a%2Bb';

function setup(fetch) {
  let handle;
  const self = {
    location: new URL(origin),
    addEventListener(type, fn) { if (type === 'fetch') handle = fn; },
  };
  vm.runInNewContext(source, {
    self, fetch, tcpPort: 8444, performance, setTimeout, clearTimeout,
    URL, Headers, Response, AbortController, ReadableStream,
  });
  return (url = path, options) => {
    let response;
    handle({request: new Request(origin + url, options), respondWith(p) { response = p; }});
    return response;
  };
}

test('leaves manifests, DRM, APIs and Authorization requests alone', () => {
  const load = setup(assert.fail);
  for (const url of ['/api/session', '/drm/license', path.replace('.m4s', '.m3u8')]) {
    assert.equal(load(url), undefined);
  }
  assert.equal(load(path, {headers: {Authorization: 'Bearer fake'}}), undefined);
});

test('hedges stalled headers once, preserves Range and stays on TCP', async () => {
  let attempts = 0;
  const load = setup(async (url, options) => {
    if (url instanceof Request) {
      attempts++;
      return new Promise((_, reject) => options.signal.addEventListener('abort', () => reject(Error())));
    }
    assert.equal(url.href, 'https://vod.test:8444' + path);
    assert.equal(options.headers.get('Range'), 'bytes=0-1');
    return new Response('ab', {status: 206});
  });
  for (let i = 0; i < 2; i++) {
    const res = await load(path, {headers: {Range: 'bytes=0-1'}});
    assert.equal(await res.text(), 'ab');
  }
  assert.equal(attempts, 1);
});

for (const mode of ['resume', 'changed', 'wrong-range', 'healthy']) {
  test('segment body: ' + mode, async () => {
    let retries = 0;
    const load = setup(async (url, options) => {
      if (url instanceof Request) {
        return new Response(new ReadableStream({
          start(c) {
            c.enqueue(Buffer.from('ab'));
            if (mode === 'healthy') { c.enqueue(Buffer.from('cd')); c.close(); }
            else if (mode !== 'resume') setTimeout(() => c.error(Error('disconnect')), 10);
          },
        }), {headers: {'Content-Length': '4', 'Accept-Ranges': 'bytes', ETag: '"one"'}});
      }
      retries++;
      assert.equal(options.headers.get('Range'), 'bytes=2-');
      return new Response('cd', {status: 206, headers: {
        'Content-Range': mode === 'wrong-range' ? 'bytes 1-2/4' : 'bytes 2-3/4',
        ETag: mode === 'changed' ? '"two"' : '"one"',
      }});
    });
    const res = await load();
    if (mode === 'changed' || mode === 'wrong-range') await assert.rejects(res.text());
    else assert.equal(await res.text(), 'abcd');
    assert.equal(retries, mode === 'healthy' ? 0 : 1);
  });
}
