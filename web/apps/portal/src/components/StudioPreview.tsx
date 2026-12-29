import { useEffect, useRef, useState } from 'react';
import Hls from 'hls.js';

export function StudioPreview({ app, name }: { app: string; name: string }) {
  const ref = useRef<HTMLVideoElement>(null);
  const [failed, setFailed] = useState(false);
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    const video = ref.current;
    if (!video) return;
    const src = '/srs-live/' + encodeURIComponent(app) + '/' + encodeURIComponent(name) + '.m3u8';
    let hls: Hls | undefined;
    const fail = () => setFailed(true);
    const timer = window.setTimeout(fail, 20000);
    const ready = () => { window.clearTimeout(timer); setFailed(false); };
    video.addEventListener('error', fail);
    video.addEventListener('canplay', ready);
    if (video.canPlayType('application/vnd.apple.mpegurl')) {
      video.src = src;
    } else if (Hls.isSupported()) {
      hls = new Hls();
      hls.on(Hls.Events.ERROR, (_, data) => { if (data.fatal) fail(); });
      hls.loadSource(src);
      hls.attachMedia(video);
    } else fail();
    return () => {
      window.clearTimeout(timer);
      video.removeEventListener('error', fail);
      video.removeEventListener('canplay', ready);
      hls?.destroy();
      video.removeAttribute('src');
      video.load();
    };
  }, [app, name, attempt]);

  return <>
    <video ref={ref} controls autoPlay muted playsInline aria-label="直播回看监视器" />
    {failed && <div className="ops-standby">
      <p>已检测到推流，HLS 预览暂不可用。</p>
      <button className="btn btn-secondary" onClick={() => { setFailed(false); setAttempt(n => n + 1); }}>重试预览</button>
    </div>}
  </>;
}
