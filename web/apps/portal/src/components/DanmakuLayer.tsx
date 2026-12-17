import { useEffect, useRef } from 'react';
import { CanvasDanmakuEngine } from '@media/danmaku-engine';
import type { CanvasRenderingContextLike, DanmakuInput } from '@media/danmaku-engine';

export interface DanmakuItem extends DanmakuInput {
  id: string;
  text: string;
}

export interface DanmakuLayerProps {
  items: readonly DanmakuItem[];
  enabled: boolean;
  reducedMotion?: boolean;
}

/** z-30 Canvas danmaku renderer backed by CanvasDanmakuEngine (no DOM nodes). */
export function DanmakuLayer({ items, enabled, reducedMotion = false }: DanmakuLayerProps) {
  const hostRef = useRef<HTMLDivElement | null>(null);
  const canvasRef = useRef<HTMLCanvasElement | null>(null);
  const engineRef = useRef<CanvasDanmakuEngine | null>(null);
  const processedRef = useRef(0);
  const enabledRef = useRef(enabled);
  enabledRef.current = enabled;
  void reducedMotion;

  useEffect(() => {
    const host = hostRef.current;
    const canvas = canvasRef.current;
    if (!host || !canvas) {
      return undefined;
    }
    const context = canvas.getContext('2d');
    if (!context) {
      return undefined;
    }
    const rect = host.getBoundingClientRect();
    let width = Math.max(1, Math.round(rect.width || host.clientWidth || 640));
    let height = Math.max(1, Math.round(rect.height || host.clientHeight || 360));
    const dpr = Math.min(2, window.devicePixelRatio || 1);
    canvas.width = Math.round(width * dpr);
    canvas.height = Math.round(height * dpr);
    context.setTransform(dpr, 0, 0, dpr, 0, 0);

    let engine: CanvasDanmakuEngine;
    try {
      engine = new CanvasDanmakuEngine({
        context: context as unknown as CanvasRenderingContextLike,
        width,
        height,
        areaRatio: 0.42,
        fontSize: 22,
        opacity: 0.95,
      });
    } catch {
      return undefined;
    }
    engineRef.current = engine;
    processedRef.current = 0;

    if (!enabledRef.current) {
      engine.pause();
    }

    const resizeObserver = typeof ResizeObserver !== 'undefined'
      ? new ResizeObserver(() => {
          const nextRect = host.getBoundingClientRect();
          width = Math.max(1, Math.round(nextRect.width || host.clientWidth || 640));
          height = Math.max(1, Math.round(nextRect.height || host.clientHeight || 360));
          canvas.width = Math.round(width * dpr);
          canvas.height = Math.round(height * dpr);
          context.setTransform(dpr, 0, 0, dpr, 0, 0);
          engine.resize(width, height);
        })
      : null;
    resizeObserver?.observe(host);

    let raf = 0;
    let destroyed = false;
    const frame = (now: number): void => {
      if (destroyed) {
        return;
      }
      raf = requestAnimationFrame(frame);
      engine.step(now);
    };
    raf = requestAnimationFrame(frame);

    return () => {
      destroyed = true;
      cancelAnimationFrame(raf);
      resizeObserver?.disconnect();
      engine.destroy();
      engineRef.current = null;
    };
  }, []);

  // Enqueue newly arrived danmaku.
  useEffect(() => {
    const engine = engineRef.current;
    if (!engine) {
      return;
    }
    if (items.length < processedRef.current) {
      processedRef.current = 0;
    }
    for (let index = processedRef.current; index < items.length; index += 1) {
      const item = items[index];
      if (!item) {
        continue;
      }
      if (enabled) {
        engine.enqueue({
          id: item.id,
          text: item.text,
          color: item.color,
          mode: item.mode ?? 'scroll',
          fontSize: item.fontSize,
          opacity: item.opacity,
          isVip: item.isVip,
          isPaid: item.isPaid,
        });
      }
    }
    processedRef.current = items.length;
  }, [items, enabled]);

  // Toggle engine pause / resume.
  useEffect(() => {
    const engine = engineRef.current;
    if (!engine) {
      return;
    }
    if (enabled) {
      engine.resume();
    } else {
      engine.pause();
      engine.clear();
    }
  }, [enabled]);

  return (
    <div
      ref={hostRef}
      className={`player-layer layer-danmaku z-30 ${enabled ? '' : 'is-hidden'}`.trim()}
      aria-hidden={!enabled}
    >
      <canvas ref={canvasRef} className="danmaku-canvas" width="640" height="360" />
    </div>
  );
}
