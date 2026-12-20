import { useEffect, useMemo, useRef, useState } from 'react';
import type { CoverSpec } from '../lib/catalog.ts';
import { drawSceneFrame } from './canvasScenes.ts';
import {
  findSpriteCueAtTime,
  isSpriteVttUrl,
  parseSpriteVtt,
} from '../utils/spriteVtt.ts';
import type { SpriteVttCue } from '../utils/spriteVtt.ts';

const COLS = 10;
const ROWS = 6;
const FRAME_W = 160;
const FRAME_H = 90;

export interface SpritePreviewProps {
  cover: CoverSpec;
  seed: string;
  frameIndex: number;
  /** Optional real MinIO 10x6 `sprite.jpg` URL or multi-page `sprites.vtt` URL. */
  spriteUrl?: string;
  /** Real playback position (seconds) used to pick a WebVTT sprite cue. */
  timeSec?: number;
}

interface CachedSpriteImage {
  image: HTMLImageElement;
  status: 'loading' | 'loaded' | 'error';
  listeners: Set<() => void>;
}

const spriteImageCache = new Map<string, CachedSpriteImage>();

function getSpriteImage(url: string): CachedSpriteImage {
  const cached = spriteImageCache.get(url);
  if (cached) {
    return cached;
  }
  const image = new Image();
  image.crossOrigin = 'anonymous';
  const entry: CachedSpriteImage = {
    image,
    status: 'loading',
    listeners: new Set(),
  };
  spriteImageCache.set(url, entry);
  const settle = (status: 'loaded' | 'error'): void => {
    entry.status = status;
    if (status === 'error' && spriteImageCache.get(url) === entry) {
      spriteImageCache.delete(url);
    }
    const listeners = Array.from(entry.listeners);
    entry.listeners.clear();
    for (const listener of listeners) {
      listener();
    }
  };
  image.onload = () => settle('loaded');
  image.onerror = () => settle('error');
  image.src = url;
  return entry;
}

interface CachedSpriteVtt {
  status: 'loading' | 'loaded' | 'error';
  cues: SpriteVttCue[];
  listeners: Set<() => void>;
}

const spriteVttCache = new Map<string, CachedSpriteVtt>();

function getSpriteVtt(url: string): CachedSpriteVtt {
  const cached = spriteVttCache.get(url);
  if (cached) {
    return cached;
  }
  const entry: CachedSpriteVtt = {
    status: 'loading',
    cues: [],
    listeners: new Set(),
  };
  spriteVttCache.set(url, entry);
  const settle = (status: 'loaded' | 'error', cues: SpriteVttCue[]): void => {
    entry.status = status;
    entry.cues = cues;
    if (status === 'error' && spriteVttCache.get(url) === entry) {
      spriteVttCache.delete(url);
    }
    const listeners = Array.from(entry.listeners);
    entry.listeners.clear();
    for (const listener of listeners) {
      listener();
    }
  };
  if (typeof fetch !== 'function') {
    settle('error', []);
    return entry;
  }
  void fetch(url)
    .then((response) => {
      if (!response.ok) {
        throw new Error(`HTTP ${response.status}`);
      }
      return response.text();
    })
    .then((text) => {
      if (spriteVttCache.get(url) !== entry) {
        return;
      }
      settle('loaded', parseSpriteVtt(text, url));
    })
    .catch(() => {
      if (spriteVttCache.get(url) === entry) {
        settle('error', []);
      }
    });
  return entry;
}

/**
 * Hover preview backed by the real MinIO 10x6 `sprite.jpg` when available,
 * falling back seamlessly to a procedurally generated 10x6 sprite sheet
 * (60 frames, matching a 60-cell Shaka thumbnail track).
 */
export function SpritePreview({
  cover,
  seed,
  frameIndex,
  spriteUrl,
  timeSec,
}: SpritePreviewProps) {
  const sheetRef = useRef<HTMLCanvasElement | null>(null);
  const canvasRef = useRef<HTMLCanvasElement | null>(null);
  const resolvedSpriteUrl = typeof spriteUrl === 'string' ? spriteUrl.trim() : '';
  const isVttSprite = isSpriteVttUrl(resolvedSpriteUrl);
  const [loadedSprite, setLoadedSprite] = useState<{ url: string; image: HTMLImageElement } | null>(
    null,
  );
  const [loadedVtt, setLoadedVtt] = useState<{ url: string; cues: SpriteVttCue[] } | null>(null);

  useEffect(() => {
    if (!isVttSprite || resolvedSpriteUrl === '') {
      setLoadedVtt(null);
      return undefined;
    }
    const entry = getSpriteVtt(resolvedSpriteUrl);
    if (entry.status === 'loaded') {
      setLoadedVtt({ url: resolvedSpriteUrl, cues: entry.cues });
      return undefined;
    }
    if (entry.status === 'error') {
      setLoadedVtt(null);
      return undefined;
    }
    let cancelled = false;
    const onSettled = (): void => {
      if (cancelled) {
        return;
      }
      setLoadedVtt(
        entry.status === 'loaded' ? { url: resolvedSpriteUrl, cues: entry.cues } : null,
      );
    };
    entry.listeners.add(onSettled);
    return () => {
      cancelled = true;
      entry.listeners.delete(onSettled);
    };
  }, [isVttSprite, resolvedSpriteUrl]);

  const activeCue = useMemo<SpriteVttCue | null>(() => {
    if (!isVttSprite || !loadedVtt || loadedVtt.url !== resolvedSpriteUrl) {
      return null;
    }
    const time = typeof timeSec === 'number' && Number.isFinite(timeSec) ? timeSec : 0;
    return findSpriteCueAtTime(loadedVtt.cues, time);
  }, [isVttSprite, loadedVtt, resolvedSpriteUrl, timeSec]);

  const effectiveImageUrl = isVttSprite ? activeCue?.imageUrl ?? '' : resolvedSpriteUrl;

  useEffect(() => {
    if (effectiveImageUrl === '' || typeof Image === 'undefined') {
      setLoadedSprite(null);
      return undefined;
    }
    const entry = getSpriteImage(effectiveImageUrl);
    if (entry.status === 'loaded') {
      setLoadedSprite({ url: effectiveImageUrl, image: entry.image });
      return undefined;
    }
    if (entry.status === 'error') {
      setLoadedSprite(null);
      return undefined;
    }
    let cancelled = false;
    const onSettled = (): void => {
      if (cancelled) {
        return;
      }
      setLoadedSprite(
        entry.status === 'loaded' ? { url: effectiveImageUrl, image: entry.image } : null,
      );
    };
    entry.listeners.add(onSettled);
    return () => {
      cancelled = true;
      entry.listeners.delete(onSettled);
    };
  }, [effectiveImageUrl]);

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
  }, [cover.scene, cover.hue, cover.accent, cover.secondary, seed]);

  useEffect(() => {
    const visible = canvasRef.current;
    if (!visible) {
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
    const realImage =
      loadedSprite && loadedSprite.url === effectiveImageUrl ? loadedSprite.image : null;
    if (isVttSprite) {
      if (
        activeCue &&
        realImage &&
        realImage.naturalWidth > 0 &&
        realImage.naturalHeight > 0 &&
        activeCue.x + activeCue.w <= realImage.naturalWidth &&
        activeCue.y + activeCue.h <= realImage.naturalHeight
      ) {
        ctx.drawImage(
          realImage,
          activeCue.x,
          activeCue.y,
          activeCue.w,
          activeCue.h,
          0,
          0,
          visible.width,
          visible.height,
        );
        return;
      }
    } else if (realImage && realImage.naturalWidth > 0 && realImage.naturalHeight > 0) {
      const tileWidth = realImage.naturalWidth / COLS;
      const tileHeight = realImage.naturalHeight / ROWS;
      ctx.drawImage(
        realImage,
        col * tileWidth,
        row * tileHeight,
        tileWidth,
        tileHeight,
        0,
        0,
        visible.width,
        visible.height,
      );
      return;
    }
    const sheet = sheetRef.current;
    if (!sheet) {
      return;
    }
    ctx.drawImage(sheet, col * FRAME_W, row * FRAME_H, FRAME_W, FRAME_H, 0, 0, visible.width, visible.height);
  }, [
    frameIndex,
    loadedSprite,
    activeCue,
    effectiveImageUrl,
    isVttSprite,
    resolvedSpriteUrl,
    cover.scene,
    cover.hue,
    cover.accent,
    cover.secondary,
    seed,
  ]);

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
