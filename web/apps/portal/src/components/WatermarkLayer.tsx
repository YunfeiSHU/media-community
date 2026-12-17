import { useEffect, useRef } from 'react';
import { DynamicWatermarkGuard } from '@media/player-sdk';
import type { WatermarkContainerLike, WatermarkNodeLike, WatermarkCanvasContextLike } from '@media/player-sdk';
import type { WatermarkConfig } from '../lib/types.ts';

export interface WatermarkLayerProps {
  displayText: string;
  config?: WatermarkConfig | null;
  paused?: boolean;
  onTamperDetected?: (reason: string) => void;
}

/** z-20 anti-screen-recording dynamic watermark backed by DynamicWatermarkGuard. */
export function WatermarkLayer({ displayText, config, paused = false, onTamperDetected }: WatermarkLayerProps) {
  const hostRef = useRef<HTMLDivElement | null>(null);
  const canvasRef = useRef<HTMLCanvasElement | null>(null);
  const tamperRef = useRef(onTamperDetected);
  tamperRef.current = onTamperDetected;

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
    canvas.width = Math.max(1, Math.round(rect.width || host.clientWidth || 640));
    canvas.height = Math.max(1, Math.round(rect.height || host.clientHeight || 360));

    const container: WatermarkContainerLike = {
      get style() {
        return host.style;
      },
      contains(node: unknown) {
        return node === canvas || (node instanceof Node && host.contains(node));
      },
      appendChild(node: WatermarkNodeLike) {
        if (node instanceof Node) {
          return host.appendChild(node);
        }
        return node;
      },
      clientWidth: host.clientWidth,
      clientHeight: host.clientHeight,
    };

    let guard: DynamicWatermarkGuard | null = null;
    try {
      guard = new DynamicWatermarkGuard({
        displayText,
        container,
        node: canvas as unknown as WatermarkNodeLike,
        context: context as unknown as WatermarkCanvasContextLike,
        opacity: config?.opacity ?? 0.2,
        fontSize: config?.fontSizePx ?? 16,
        driftIntervalMs: config?.driftIntervalMs ?? 4000,
        onTamperDetected: (event) => {
          tamperRef.current?.(event.reason);
        },
      });
      guard.bindPlayer({
        pause: () => {
          return Promise.resolve();
        },
      });
    } catch {
      // Guard failures must not break playback.
      guard = null;
    }

    const resizeObserver = typeof ResizeObserver !== 'undefined'
      ? new ResizeObserver(() => {
          const currentRect = host.getBoundingClientRect();
          const width = Math.max(1, Math.round(currentRect.width || host.clientWidth || 640));
          const height = Math.max(1, Math.round(currentRect.height || host.clientHeight || 360));
          if (canvas.width !== width || canvas.height !== height) {
            canvas.width = width;
            canvas.height = height;
          }
          guard?.checkIntegrity();
        })
      : null;
    resizeObserver?.observe(host);

    return () => {
      resizeObserver?.disconnect();
      guard?.destroy();
    };
  }, [displayText, config?.opacity, config?.fontSizePx, config?.driftIntervalMs]);

  return (
    <div
      ref={hostRef}
      className={`player-layer layer-watermark z-20 ${paused ? 'is-paused' : ''}`.trim()}
      aria-hidden="true"
    >
      <canvas ref={canvasRef} className="watermark-canvas" width="640" height="360" />
    </div>
  );
}
