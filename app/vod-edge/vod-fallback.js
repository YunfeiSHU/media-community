// tcpPort is injected by vod-edge. Keep manifests on the primary origin so
// relative URIs, DRM and player credentials retain their original base URL.
let preferTcpUntil = 0;
const hedgeMs = 250;
const stallMs = 400;
const cooldownMs = 30000;

self.addEventListener('install', event => event.waitUntil(self.skipWaiting()));
self.addEventListener('activate', event => event.waitUntil(self.clients.claim()));
self.addEventListener('fetch', event => {
  const req = event.request;
  const url = new URL(req.url);
  if (req.method !== 'GET' || req.mode !== 'cors' || url.origin !== self.location.origin ||
      !/^\/minio-vod\/vod-media\/.+\.(m4s|mp4|ts)$/i.test(url.pathname) ||
      req.headers.has('authorization') || req.headers.has('if-range')) return;
  url.port = String(tcpPort);
  event.respondWith(loadSegment(req, url));
});

async function loadSegment(req, url) {
  const preferTcp = performance.now() < preferTcpUntil;
  const primary = new AbortController();
  const backup = new AbortController();
  const cancel = () => { primary.abort(); backup.abort(); };
  req.signal.addEventListener('abort', cancel, { once: true });
  if (req.signal.aborted) cancel();
  const normal = () => fetch(req, {signal: primary.signal});
  const tcp = async (headers = req.headers, signal = backup.signal) => {
    const res = await fetch(url, {
      signal, mode: 'cors', redirect: 'error', cache: req.cache,
      credentials: req.credentials === 'omit' ? 'omit' : 'include', headers,
    });
    if (!res.ok) {
      res.body?.cancel();
      throw new Error('TCP media unavailable');
    }
    return res;
  };
  // Never restart a progressing download just because the segment is large.
  // Launch at most one extra GET, and only while still waiting for headers.
  const first = preferTcp ? tcp : normal;
  const second = preferTcp ? normal : tcp;
  let timer;
  let wake;
  const delay = new Promise(resolve => {
    wake = resolve;
    timer = setTimeout(resolve, hedgeMs);
  });
  try {
    const winner = await Promise.any([
      first().then(res => ({res, viaTcp: preferTcp}), err => { wake(); throw err; }),
      delay.then(() => second()).then(res => ({res, viaTcp: !preferTcp})),
    ]);
    if (winner.viaTcp) {
      primary.abort();
      if (!preferTcp) preferTcpUntil = performance.now() + cooldownMs;
    } else {
      backup.abort();
      preferTcpUntil = 0;
      return watchBody(req, winner.res, tcp, primary);
    }
    return winner.res;
  } finally {
    clearTimeout(timer);
  }
}

// Only splice immutable, uncompressed, full segments. A slow consumer doesn't
// trigger a retry: the timer only runs while a read is actually pending.
function watchBody(req, res, tcp, primary) {
  const length = Number(res.headers.get('Content-Length'));
  const tag = res.headers.get('ETag');
  if (!res.body || res.status !== 200 || req.headers.has('Range') ||
      !Number.isSafeInteger(length) || length <= 0 || !tag?.startsWith('"') ||
      res.headers.has('Content-Encoding') || res.headers.get('Accept-Ranges') !== 'bytes') {
    return res;
  }
  let reader = res.body.getReader();
  let offset = 0;
  let attempted = false;
  const resume = new AbortController();
  req.signal.addEventListener('abort', () => resume.abort(), {once: true});
  async function remainder() {
    const headers = new Headers(req.headers);
    headers.set('Range', 'bytes=' + offset + '-');
    const part = await tcp(headers, resume.signal);
    const expected = 'bytes ' + offset + '-' + (length - 1) + '/' + length;
    if (part.status !== 206 || part.headers.get('Content-Range') !== expected ||
        part.headers.get('ETag') !== tag || !part.body) {
      resume.abort();
      throw new Error('Invalid TCP segment range or entity');
    }
    return part.body.getReader();
  }
  const stream = new ReadableStream({
    async pull(controller) {
      const pending = reader.read();
      let chunk;
      if (!attempted && offset < length) {
        let timer;
        const timeout = new Promise(resolve => { timer = setTimeout(resolve, stallMs); });
        chunk = await Promise.race([pending.catch(() => undefined), timeout]);
        clearTimeout(timer);
        if (!chunk && !req.signal.aborted) {
          attempted = true;
          // Keep the primary read alive if the alternate is unavailable.
          const next = await Promise.any([pending, remainder()]);
          if ('read' in next) {
            primary.abort();
            reader = next;
            preferTcpUntil = performance.now() + cooldownMs;
            chunk = await reader.read();
          } else {
            resume.abort();
            chunk = next;
          }
        }
      }
      chunk ??= await pending;
      if (chunk.done) {
        if (offset !== length) throw new Error('Incomplete media segment');
        controller.close();
      } else {
        offset += chunk.value.byteLength;
        controller.enqueue(chunk.value);
      }
    },
    cancel() { primary.abort(); resume.abort(); return reader.cancel(); },
  });
  return new Response(stream, { headers: res.headers, status: res.status, statusText: res.statusText });
}
