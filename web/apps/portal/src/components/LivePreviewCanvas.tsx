import { useEffect, useRef } from 'react';
import { drawLiveFrame } from './canvasScenes.ts';

export interface LivePreviewCanvasProps {
  split?: boolean;
  seed?: string;
  playing?: boolean;
  reducedMotion?: boolean;
  className?: string;
}

/** Animated canvas used as the LiveKit preview surface in the anchor studio. */
export function LivePreviewCanvas({
  split = true,
  seed = 'studio-preview',
  playing = true,
  reducedMotion = false,
  className = '',
}: LivePreviewCanvasProps) {
  const canvasRef = useRef<HTMLCanvasElement | null>(null);

  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) {
      return undefined;
    }
    const ctx = canvas.getContext('2d');
    if (!ctx) {
      return undefined;
    }
    const resize = (): void => {
      const rect = canvas.getBoundingClientRect();
      const dpr = Math.min(2, window.devicePixelRatio || 1);
      const width = Math.max(320, Math.round(rect.width * dpr));
      const height = Math.max(180, Math.round(rect.height * dpr));
      if (canvas.width !== width || canvas.height !== height) {
        canvas.width = width;
        canvas.height = height;
      }
    };
    resize();
    const observer = typeof ResizeObserver !== 'undefined' ? new ResizeObserver(resize) : null;
    observer?.observe(canvas);

    let raf = 0;
    let destroyed = false;
    let elapsed = 0;
    let lastNow = performance.now();
    let lastDraw = 0;
    let drewStatic = false;

    const draw = (time: number): void => {
      drawLiveFrame(ctx, canvas.width, canvas.height, {
        split,
        seed,
        time,
        speakingSide: split ? (Math.floor(time / 2) % 2 === 0 ? 'left' : 'right') : 'left',
      });
    };

    const frame = (now: number): void => {
      if (destroyed) {
        return;
      }
      raf = requestAnimationFrame(frame);
      const dt = Math.min(0.1, Math.max(0, (now - lastNow) / 1000));
      lastNow = now;
      if (playing && !reducedMotion) {
        elapsed += dt;
      }
      if (reducedMotion) {
        if (drewStatic) {
          return;
        }
        drewStatic = true;
        draw(0);
        return;
      }
      if (now - lastDraw < 33) {
        return;
      }
      lastDraw = now;
      draw(elapsed);
    };
    draw(0);
    raf = requestAnimationFrame(frame);

    return () => {
      destroyed = true;
      cancelAnimationFrame(raf);
      observer?.disconnect();
    };
  }, [split, seed, playing, reducedMotion]);

  return <canvas ref={canvasRef} className={`live-preview-canvas ${className}`.trim()} aria-label="LiveKit 实时预览画面" />;
}
