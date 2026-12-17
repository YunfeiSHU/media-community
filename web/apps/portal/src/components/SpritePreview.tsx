import { useEffect, useRef } from 'react';
import type { CoverSpec } from '../lib/catalog.ts';
import { drawSceneFrame } from './canvasScenes.ts';

const COLS = 10;
const ROWS = 6;
const FRAME_W = 160;
const FRAME_H = 90;

export interface SpritePreviewProps {
  cover: CoverSpec;
  seed: string;
  frameIndex: number;
}

/**
 * Hover preview backed by a procedurally generated 10x6 sprite sheet
 * (60 frames, matching a 60-cell Shaka thumbnail track).
 */
export function SpritePreview({ cover, seed, frameIndex }: SpritePreviewProps) {
  const sheetRef = useRef<HTMLCanvasElement | null>(null);
  const canvasRef = useRef<HTMLCanvasElement | null>(null);

  useEffect(() => {
    const sheet = document.createElement('canvas');
    sheet.width = COLS * FRAME_W;
    sheet.height = ROWS * FRAME_H;
    const sheetCtx = sheet.getContext('2d');
    if (!sheetCtx) {
      return;
    }
    const total = COLS * ROWS;
    for (let index = 0; index < total; index += 1) {
      const col = index % COLS;
      const row = Math.floor(index / COLS);
      sheetCtx.save();
      sheetCtx.translate(col * FRAME_W, row * FRAME_H);
      drawSceneFrame(sheetCtx, FRAME_W, FRAME_H, {
        scene: cover.scene,
        hue: cover.hue,
        accent: cover.accent,
        secondary: cover.secondary,
        seed,
        time: index * 0.14,
        progress: index / total,
      });
      sheetCtx.restore();
    }
    sheetRef.current = sheet;
    const visible = canvasRef.current;
    if (!visible) {
      return;
    }
    const ctx = visible.getContext('2d');
    if (!ctx) {
      return;
    }
    const idx = ((Math.floor(frameIndex) % total) + total) % total;
    const col = idx % COLS;
    const row = Math.floor(idx / COLS);
    ctx.clearRect(0, 0, visible.width, visible.height);
    ctx.drawImage(sheet, col * FRAME_W, row * FRAME_H, FRAME_W, FRAME_H, 0, 0, visible.width, visible.height);
  }, [cover.scene, cover.hue, cover.accent, cover.secondary, seed, frameIndex]);

  useEffect(() => {
    const sheet = sheetRef.current;
    const visible = canvasRef.current;
    if (!sheet || !visible) {
      return;
    }
    const ctx = visible.getContext('2d');
    if (!ctx) {
      return;
    }
    const total = COLS * ROWS;
    const idx = ((Math.floor(frameIndex) % total) + total) % total;
    const col = idx % COLS;
    const row = Math.floor(idx / COLS);
    ctx.clearRect(0, 0, visible.width, visible.height);
    ctx.drawImage(sheet, col * FRAME_W, row * FRAME_H, FRAME_W, FRAME_H, 0, 0, visible.width, visible.height);
  }, [frameIndex]);

  return (
    <canvas
      ref={canvasRef}
      width={352}
      height={198}
      className="sprite-preview-canvas"
      aria-label="进度条雪碧图预览帧"
    />
  );
}
