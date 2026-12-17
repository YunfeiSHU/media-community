import { useEffect, useRef, useState } from 'react';
import type { RefObject } from 'react';
import type { CoverSpec } from '../lib/catalog.ts';
import { drawLiveFrame, drawSceneFrame } from '../components/canvasScenes.ts';

export interface DemoVideoStreamOptions {
  mode: 'live' | 'vod';
  cover: CoverSpec;
  seed: string;
  split: boolean;
  playing: boolean;
  reducedMotion: boolean;
  /** When false, no canvas / captureStream / rAF is created (real <video> mode). */
  enabled?: boolean;
}

export interface DemoVideoStreamHandle {
  videoRef: RefObject<HTMLVideoElement | null>;
  hostRef: RefObject<HTMLDivElement | null>;
  fallbackActive: boolean;
}

/**
 * Feeds a synthetic Canvas / MediaStream into the z-10 <video> element.
 * Falls back to rendering the canvas directly if canvas.captureStream is
 * unavailable or autoplay is blocked.
 */
export function useDemoVideoStream(options: DemoVideoStreamOptions): DemoVideoStreamHandle {
  const videoRef = useRef<HTMLVideoElement | null>(null);
  const hostRef = useRef<HTMLDivElement | null>(null);
  const [fallbackActive, setFallbackActive] = useState(false);
  const latestRef = useRef(options);
  latestRef.current = options;
  const enabled = options.enabled !== false;

  useEffect(() => {
    if (!enabled) {
      setFallbackActive(false);
      return undefined;
    }
    const video = videoRef.current;
    const host = hostRef.current;
    if (!video || !host) {
      return undefined;
    }
    const canvas = document.createElement('canvas');
    canvas.width = 1280;
    canvas.height = 720;
    const ctx = canvas.getContext('2d');
    if (!ctx) {
      return undefined;
    }
    const latest = latestRef;
    let stream: MediaStream | null = null;
    let raf = 0;
    let destroyed = false;
    let elapsed = 0;
    let lastNow = performance.now();
    let lastDrawAt = 0;
    let lastStaticKey = '';

    const draw = (time: number): void => {
      const current = latest.current;
      if (current.mode === 'live') {
        drawLiveFrame(ctx, canvas.width, canvas.height, {
          split: current.split,
          seed: current.seed,
          time,
        });
      } else {
        drawSceneFrame(ctx, canvas.width, canvas.height, {
          scene: current.cover.scene,
          hue: current.cover.hue,
          accent: current.cover.accent,
          secondary: current.cover.secondary,
          seed: current.seed || current.cover.seed,
          time,
          progress: (time * 0.012) % 1,
        });
      }
    };

    const enableFallback = (): void => {
      if (destroyed) {
        return;
      }
      try {
        video.pause();
      } catch {
        // Ignore pause errors on fallback.
      }
      video.srcObject = null;
      video.style.display = 'none';
      canvas.className = 'player-video demo-fallback-canvas';
      if (canvas.parentNode !== host) {
        host.appendChild(canvas);
      }
      setFallbackActive(true);
    };

    // Initial frame.
    draw(0);

    const capture = (canvas as HTMLCanvasElement & {
      captureStream?: (frameRate?: number) => MediaStream;
    }).captureStream;
    if (typeof capture === 'function') {
      try {
        stream = capture.call(canvas, 30);
        video.muted = true;
        video.playsInline = true;
        video.srcObject = stream;
        const playResult = video.play();
        if (playResult && typeof playResult.catch === 'function') {
          playResult.catch(() => {
            enableFallback();
          });
        }
      } catch {
        enableFallback();
      }
    } else {
      enableFallback();
    }

    const frame = (now: number): void => {
      if (destroyed) {
        return;
      }
      raf = requestAnimationFrame(frame);
      const current = latest.current;
      const dt = Math.min(0.1, Math.max(0, (now - lastNow) / 1000));
      lastNow = now;
      if (current.playing && !current.reducedMotion) {
        elapsed += dt;
      }
      if (current.reducedMotion) {
        const key = [
          current.mode,
          current.seed,
          current.split ? '1' : '0',
          current.cover.scene,
          current.cover.hue,
          current.cover.accent,
        ].join('|');
        if (key === lastStaticKey) {
          return;
        }
        lastStaticKey = key;
        draw(elapsed);
        return;
      }
      if (now - lastDrawAt < 30) {
        return;
      }
      lastDrawAt = now;
      draw(elapsed);
    };
    raf = requestAnimationFrame(frame);

    return () => {
      destroyed = true;
      cancelAnimationFrame(raf);
      if (stream) {
        for (const track of stream.getTracks()) {
          track.stop();
        }
      }
      try {
        video.pause();
      } catch {
        // Ignore.
      }
      video.srcObject = null;
      if (canvas.parentNode) {
        canvas.parentNode.removeChild(canvas);
      }
    };
  }, [enabled]);

  // Keep the <video> element in sync with the play/pause state.
  useEffect(() => {
    if (!enabled) {
      return;
    }
    const video = videoRef.current;
    if (!video) {
      return;
    }
    video.muted = true;
    if (fallbackActive) {
      return;
    }
    if (options.playing) {
      const result = video.play();
      if (result && typeof result.catch === 'function') {
        result.catch(() => undefined);
      }
    } else {
      try {
        video.pause();
      } catch {
        // Ignore.
      }
    }
  }, [enabled, options.playing, fallbackActive]);

  return { videoRef, hostRef, fallbackActive };
}
