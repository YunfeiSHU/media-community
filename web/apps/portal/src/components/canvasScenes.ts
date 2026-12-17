/**
 * Procedural canvas scene renderers for the local synthetic demo stream
 * (used when no real SRS / LiveKit ingest is available) and sprite previews.
 * All drawing is done in a 640x360 coordinate space and scaled to the target.
 */

import type { CoverScene } from '../lib/catalog.ts';
import { hashString } from '../lib/format.ts';

function rand(seed: string, index: number): number {
  return (hashString(`${seed}#${index}`) % 10000) / 10000;
}

function roundRect(
  ctx: CanvasRenderingContext2D,
  x: number,
  y: number,
  width: number,
  height: number,
  radius: number,
): void {
  const r = Math.max(0, Math.min(radius, width / 2, height / 2));
  ctx.beginPath();
  ctx.moveTo(x + r, y);
  ctx.arcTo(x + width, y, x + width, y + height, r);
  ctx.arcTo(x + width, y + height, x, y + height, r);
  ctx.arcTo(x, y + height, x, y, r);
  ctx.arcTo(x, y, x + width, y, r);
  ctx.closePath();
}

function drawStars(
  ctx: CanvasRenderingContext2D,
  seed: string,
  count: number,
  time: number,
  maxY = 350,
): void {
  for (let index = 0; index < count; index += 1) {
    const x = rand(seed, index * 7) * 640;
    const y = rand(seed, index * 7 + 1) * maxY;
    const r = 0.4 + rand(seed, index * 7 + 2) * 1.5;
    const base = 0.35 + rand(seed, index * 7 + 3) * 0.6;
    const twinkle = 0.82 + 0.18 * Math.sin(time * (0.8 + rand(seed, index * 7 + 4) * 1.6) + index);
    ctx.fillStyle = `rgba(248, 250, 252, ${(base * twinkle).toFixed(3)})`;
    ctx.beginPath();
    ctx.arc(x, y, r, 0, Math.PI * 2);
    ctx.fill();
  }
}

function drawPlanet(
  ctx: CanvasRenderingContext2D,
  cx: number,
  cy: number,
  radius: number,
  hue: number,
  accent: string,
  secondary: string,
  progress: number,
  ringed: boolean,
): void {
  // Atmosphere glow.
  const glow = ctx.createRadialGradient(cx, cy, radius * 0.82, cx, cy, radius * 1.42);
  glow.addColorStop(0, `${accent}55`);
  glow.addColorStop(0.55, `${secondary}22`);
  glow.addColorStop(1, 'rgba(0,0,0,0)');
  ctx.fillStyle = glow;
  ctx.beginPath();
  ctx.arc(cx, cy, radius * 1.45, 0, Math.PI * 2);
  ctx.fill();

  const body = ctx.createRadialGradient(
    cx - radius * 0.42,
    cy - radius * 0.46,
    radius * 0.05,
    cx,
    cy,
    radius * 1.05,
  );
  body.addColorStop(0, `hsl(${hue + 18} 82% 76%)`);
  body.addColorStop(0.36, `hsl(${hue + 8} 64% 46%)`);
  body.addColorStop(0.72, `hsl(${hue} 54% 22%)`);
  body.addColorStop(1, '#05070f');
  ctx.fillStyle = body;
  ctx.beginPath();
  ctx.arc(cx, cy, radius, 0, Math.PI * 2);
  ctx.fill();

  // Cloud bands.
  ctx.save();
  ctx.beginPath();
  ctx.arc(cx, cy, radius * 0.98, 0, Math.PI * 2);
  ctx.clip();
  for (let band = 0; band < 5; band += 1) {
    ctx.strokeStyle = band % 2 === 0 ? 'rgba(248,250,252,0.16)' : `${accent}33`;
    ctx.lineWidth = 4 + band * 1.6;
    ctx.beginPath();
    const y = cy - radius * 0.62 + band * radius * 0.32;
    ctx.moveTo(cx - radius * 1.1, y + Math.sin(progress * 6 + band) * 4);
    ctx.bezierCurveTo(
      cx - radius * 0.4,
      y - 10 + Math.sin(progress * 5 + band) * 5,
      cx + radius * 0.4,
      y + 12,
      cx + radius * 1.1,
      y - 4,
    );
    ctx.stroke();
  }
  ctx.restore();

  if (ringed) {
    ctx.save();
    ctx.translate(cx, cy);
    ctx.rotate(-0.32);
    ctx.strokeStyle = `${accent}99`;
    ctx.lineWidth = 5;
    ctx.beginPath();
    ctx.ellipse(0, 0, radius * 1.74, radius * 0.38, 0, 0, Math.PI * 2);
    ctx.stroke();
    ctx.strokeStyle = 'rgba(248,250,252,0.24)';
    ctx.lineWidth = 1.5;
    ctx.beginPath();
    ctx.ellipse(0, 0, radius * 1.56, radius * 0.3, 0, 0, Math.PI * 2);
    ctx.stroke();
    ctx.restore();
  }
}

function drawCrowd(ctx: CanvasRenderingContext2D, seed: string, color = '#030304'): void {
  ctx.fillStyle = color;
  for (let index = 0; index < 28; index += 1) {
    const x = 4 + index * 23 + rand(seed, index + 300) * 10;
    const y = 318 - rand(seed, index + 320) * 12;
    const r = 7 + rand(seed, index + 340) * 4;
    ctx.beginPath();
    ctx.arc(x, y, r, 0, Math.PI * 2);
    ctx.fill();
    roundRect(ctx, x - r - 2, 326, r * 2 + 4, 40, r);
    ctx.fill();
  }
}

export interface SceneFrameOptions {
  scene: CoverScene;
  hue: number;
  accent: string;
  secondary: string;
  seed: string;
  time: number;
  progress: number;
}

export function drawSceneFrame(
  ctx: CanvasRenderingContext2D,
  width: number,
  height: number,
  options: SceneFrameOptions,
): void {
  if (width <= 0 || height <= 0) {
    return;
  }
  const { scene, hue, accent, secondary, seed, time, progress } = options;
  const t = Number.isFinite(time) ? time : 0;
  const p = Number.isFinite(progress) ? Math.min(1, Math.max(0, progress)) : 0;

  ctx.save();
  ctx.scale(width / 640, height / 360);

  // Shared night sky backdrop.
  const sky = ctx.createLinearGradient(0, 0, 0, 360);
  sky.addColorStop(0, `hsl(${hue} 48% 12%)`);
  sky.addColorStop(0.55, `hsl(${hue} 42% 6%)`);
  sky.addColorStop(1, '#030305');
  ctx.fillStyle = sky;
  ctx.fillRect(0, 0, 640, 360);

  if (scene === 'space' || scene === 'planet' || scene === 'nebula' || scene === 'ocean') {
    // Nebula haze.
    const neb1 = ctx.createRadialGradient(300, 120, 10, 300, 120, 310);
    neb1.addColorStop(0, `${secondary}55`);
    neb1.addColorStop(0.5, `${accent}22`);
    neb1.addColorStop(1, 'rgba(0,0,0,0)');
    ctx.fillStyle = neb1;
    ctx.fillRect(0, 0, 640, 360);

    drawStars(ctx, seed, 120, t);

    if (scene === 'nebula') {
      ctx.save();
      ctx.translate(320, 170);
      ctx.rotate(-0.3 + Math.sin(t * 0.15) * 0.03);
      const swirl = ctx.createRadialGradient(0, 0, 20, 0, 0, 240);
      swirl.addColorStop(0, `${accent}66`);
      swirl.addColorStop(0.45, `${secondary}44`);
      swirl.addColorStop(1, 'rgba(0,0,0,0)');
      ctx.fillStyle = swirl;
      ctx.scale(1, 0.36);
      ctx.beginPath();
      ctx.arc(0, 0, 240, 0, Math.PI * 2);
      ctx.fill();
      ctx.restore();
    }

    if (scene === 'ocean') {
      const moon = ctx.createRadialGradient(468, 82, 4, 468, 82, 76);
      moon.addColorStop(0, 'rgba(248,250,252,0.9)');
      moon.addColorStop(0.5, 'rgba(186,230,253,0.35)');
      moon.addColorStop(1, 'rgba(0,0,0,0)');
      ctx.fillStyle = moon;
      ctx.beginPath();
      ctx.arc(468, 82, 76, 0, Math.PI * 2);
      ctx.fill();
      const sea = ctx.createLinearGradient(0, 205, 0, 360);
      sea.addColorStop(0, '#08243a');
      sea.addColorStop(1, '#020812');
      ctx.fillStyle = sea;
      ctx.fillRect(0, 205, 640, 155);
      for (let row = 0; row < 6; row += 1) {
        ctx.strokeStyle = row % 2 === 0 ? `${secondary}66` : `${accent}55`;
        ctx.lineWidth = 2;
        ctx.beginPath();
        for (let x = 0; x <= 640; x += 20) {
          const y = 228 + row * 22 + Math.sin((x + t * 24 + row * 40) / 46) * 4;
          if (x === 0) {
            ctx.moveTo(x, y);
          } else {
            ctx.lineTo(x, y);
          }
        }
        ctx.stroke();
      }
    } else {
      const cx = 420 + Math.sin(t * 0.12 + p * 2) * 8;
      const cy = scene === 'nebula' ? 122 : 150;
      const radius = scene === 'planet' ? 122 : 96;
      drawPlanet(ctx, cx, cy, radius, hue, accent, secondary, p * 8 + t * 0.1, scene !== 'nebula');
      if (scene === 'space') {
        // Floating astronaut silhouette.
        const ax = 122 + Math.sin(t * 0.4) * 4;
        const ay = 258 + Math.cos(t * 0.32) * 3;
        ctx.save();
        ctx.translate(ax, ay);
        ctx.fillStyle = '#070c18';
        ctx.strokeStyle = `${secondary}bb`;
        ctx.lineWidth = 2;
        ctx.beginPath();
        ctx.arc(0, 0, 17, 0, Math.PI * 2);
        ctx.fill();
        ctx.stroke();
        roundRect(ctx, -12, 17, 24, 42, 9);
        ctx.fill();
        ctx.stroke();
        ctx.beginPath();
        ctx.arc(0, 0, 10, 0, Math.PI * 2);
        ctx.fillStyle = `${secondary}55`;
        ctx.fill();
        ctx.restore();
      }
    }

    // Cinematic cockpit vignette.
    const top = ctx.createLinearGradient(0, 0, 0, 88);
    top.addColorStop(0, 'rgba(2,3,6,0.88)');
    top.addColorStop(1, 'rgba(2,3,6,0)');
    ctx.fillStyle = top;
    ctx.fillRect(0, 0, 640, 90);
    const bottom = ctx.createLinearGradient(0, 268, 0, 360);
    bottom.addColorStop(0, 'rgba(2,3,6,0)');
    bottom.addColorStop(1, 'rgba(2,3,6,0.88)');
    ctx.fillStyle = bottom;
    ctx.fillRect(0, 268, 640, 92);
  } else if (scene === 'city' || scene === 'racing') {
    // Moon / haze.
    const glow = ctx.createRadialGradient(320, 220, 30, 320, 220, 320);
    glow.addColorStop(0, `${accent}44`);
    glow.addColorStop(1, 'rgba(0,0,0,0)');
    ctx.fillStyle = glow;
    ctx.fillRect(0, 0, 640, 360);
    ctx.fillStyle = 'rgba(248,250,252,0.14)';
    ctx.beginPath();
    ctx.arc(520, 72, 36, 0, Math.PI * 2);
    ctx.fill();

    for (let index = 0; index < 12; index += 1) {
      const bw = 42 + rand(seed, index) * 46;
      const bh = 92 + rand(seed, index + 20) * 150;
      const bx = index * 58 - 14;
      const by = 360 - bh;
      ctx.fillStyle = `hsl(${hue + (index % 3) * 12} 36% ${7 + (index % 4) * 2}%)`;
      ctx.fillRect(bx, by, bw, bh);
      const cols = Math.max(2, Math.floor(bw / 16));
      const rows = Math.max(2, Math.floor(bh / 18));
      for (let row = 0; row < rows; row += 1) {
        for (let col = 0; col < cols; col += 1) {
          const n = index * 31 + row * 7 + col;
          if (rand(seed, n) < 0.48) {
            continue;
          }
          const flicker = rand(seed, n + 5) > 0.92 ? 0.55 + Math.sin(t * 3 + n) * 0.35 : 0.8;
          ctx.fillStyle =
            rand(seed, n + 3) > 0.72 ? secondary : rand(seed, n + 9) > 0.6 ? '#f59e0b' : accent;
          ctx.globalAlpha = (0.18 + rand(seed, n + 6) * 0.55) * flicker;
          ctx.fillRect(bx + 6 + col * (bw / cols), by + 7 + row * (bh / rows), Math.max(2, bw / cols - 5), Math.max(2, bh / rows - 7));
        }
      }
      ctx.globalAlpha = 1;
      if (index % 3 === 0) {
        ctx.fillStyle = `${accent}cc`;
        roundRect(ctx, bx + bw / 2 - 5, by + 10, 10, bh * 0.36, 3);
        ctx.fill();
        ctx.fillStyle = 'rgba(248,250,252,0.75)';
        ctx.fillRect(bx + bw / 2 - 2, by + 14, 4, bh * 0.3);
      }
    }

    if (scene === 'racing') {
      const road = ctx.createLinearGradient(0, 220, 0, 360);
      road.addColorStop(0, '#111118');
      road.addColorStop(1, '#050507');
      ctx.fillStyle = road;
      ctx.beginPath();
      ctx.moveTo(160, 360);
      ctx.lineTo(286, 226);
      ctx.lineTo(352, 226);
      ctx.lineTo(486, 360);
      ctx.closePath();
      ctx.fill();
      ctx.strokeStyle = `${accent}99`;
      ctx.lineWidth = 3;
      ctx.beginPath();
      ctx.moveTo(286, 226);
      ctx.lineTo(228, 360);
      ctx.stroke();
      ctx.strokeStyle = `${secondary}99`;
      ctx.beginPath();
      ctx.moveTo(352, 226);
      ctx.lineTo(414, 360);
      ctx.stroke();
      ctx.fillStyle = '#f8fafc';
      for (let dash = 0; dash < 5; dash += 1) {
        const y = 240 + dash * 24;
        const scale = 0.3 + dash * 0.16;
        ctx.fillRect(320 - 2 * scale, y, 4 * scale, 12 * scale);
      }
      // Speed light streaks.
      for (let index = 0; index < 8; index += 1) {
        const y = 236 + index * 13;
        const x = ((t * (180 + index * 22) + index * 90) % 780) - 70;
        ctx.fillStyle = index % 2 === 0 ? `${accent}88` : `${secondary}88`;
        ctx.fillRect(x, y, 46 + index * 6, 2);
      }
      // Car silhouette.
      const carX = 320 + Math.sin(t * 0.7) * 10;
      ctx.fillStyle = '#0e0e15';
      roundRect(ctx, carX - 70, 274, 140, 40, 14);
      ctx.fill();
      ctx.strokeStyle = `${accent}88`;
      ctx.lineWidth = 2;
      ctx.stroke();
      ctx.fillStyle = '#050507';
      ctx.beginPath();
      ctx.arc(carX - 40, 316, 13, 0, Math.PI * 2);
      ctx.arc(carX + 40, 316, 13, 0, Math.PI * 2);
      ctx.fill();
    } else {
      const road = ctx.createLinearGradient(0, 300, 0, 360);
      road.addColorStop(0, '#0a0a0f');
      road.addColorStop(1, '#020204');
      ctx.fillStyle = road;
      ctx.fillRect(0, 300, 640, 60);
      ctx.fillStyle = `${accent}44`;
      ctx.fillRect(0, 304, 640, 2);
      ctx.fillStyle = `${secondary}44`;
      ctx.fillRect(0, 322, 640, 2);
      const wet = ctx.createRadialGradient(320, 342, 10, 320, 342, 230);
      wet.addColorStop(0, `${accent}55`);
      wet.addColorStop(1, 'rgba(0,0,0,0)');
      ctx.fillStyle = wet;
      ctx.fillRect(0, 300, 640, 60);
    }
  } else if (scene === 'music' || scene === 'radio' || scene === 'console') {
    const glow = ctx.createRadialGradient(320, 150, 20, 320, 150, 310);
    glow.addColorStop(0, `${accent}66`);
    glow.addColorStop(0.5, `${secondary}22`);
    glow.addColorStop(1, 'rgba(0,0,0,0)');
    ctx.fillStyle = glow;
    ctx.fillRect(0, 0, 640, 360);
    for (let index = 0; index < 16; index += 1) {
      const x = 30 + rand(seed, index + 40) * 580;
      const y = 30 + rand(seed, index + 60) * 280;
      const r = 4 + rand(seed, index + 80) * 12;
      const drift = Math.sin(t * 0.5 + index) * 6;
      ctx.fillStyle = index % 2 === 0 ? accent : secondary;
      ctx.globalAlpha = 0.1 + rand(seed, index + 90) * 0.18;
      ctx.beginPath();
      ctx.arc(x + drift, y, r, 0, Math.PI * 2);
      ctx.fill();
    }
    ctx.globalAlpha = 1;
    if (scene === 'music') {
      ctx.strokeStyle = `${accent}55`;
      ctx.lineWidth = 2;
      for (let ring = 0; ring < 3; ring += 1) {
        ctx.beginPath();
        ctx.arc(320, 122, 76 + ring * 44 + Math.sin(t * 1.4 + ring) * 4, 0, Math.PI * 2);
        ctx.stroke();
      }
      ctx.fillStyle = '#f8fafc';
      ctx.fillRect(318, 150, 4, 140);
      ctx.fillStyle = '#12121a';
      ctx.strokeStyle = secondary;
      ctx.lineWidth = 3;
      roundRect(ctx, 300, 126, 40, 64, 20);
      ctx.fill();
      ctx.stroke();
      ctx.fillStyle = '#12121a';
      ctx.strokeStyle = 'rgba(248,250,252,0.55)';
      ctx.lineWidth = 3;
      ctx.beginPath();
      ctx.moveTo(320, 286);
      ctx.lineTo(268, 320);
      ctx.moveTo(320, 286);
      ctx.lineTo(372, 320);
      ctx.stroke();
      // Floating notes (shapes, no emoji).
      for (let note = 0; note < 4; note += 1) {
        const nx = 470 + note * 24 + Math.sin(t + note) * 8;
        const ny = 140 - ((t * 12 + note * 40) % 120);
        ctx.fillStyle = note % 2 === 0 ? accent : secondary;
        ctx.globalAlpha = 0.55;
        ctx.beginPath();
        ctx.ellipse(nx, ny, 7, 5, -0.4, 0, Math.PI * 2);
        ctx.fill();
        ctx.fillRect(nx + 5, ny - 24, 2, 24);
        ctx.globalAlpha = 1;
      }
    } else if (scene === 'radio') {
      ctx.fillStyle = '#0b1020';
      ctx.strokeStyle = `${secondary}77`;
      ctx.lineWidth = 2;
      roundRect(ctx, 330, 42, 250, 170, 12);
      ctx.fill();
      ctx.stroke();
      ctx.fillStyle = 'rgba(248,250,252,0.28)';
      ctx.beginPath();
      ctx.arc(520, 86, 22, 0, Math.PI * 2);
      ctx.fill();
      for (let index = 0; index < 9; index += 1) {
        const h = 50 + rand(seed, index + 4) * 40 + Math.sin(t * 1.8 + index) * 5;
        ctx.fillStyle = index % 2 === 0 ? accent : secondary;
        ctx.globalAlpha = 0.45;
        ctx.fillRect(346 + index * 25, 190 - h, 14, h);
      }
      ctx.globalAlpha = 1;
      ctx.fillStyle = '#12111b';
      ctx.strokeStyle = `${secondary}66`;
      roundRect(ctx, 150, 242, 330, 72, 12);
      ctx.fill();
      ctx.stroke();
      ctx.fillStyle = '#0b0b12';
      ctx.strokeStyle = `${secondary}aa`;
      roundRect(ctx, 190, 186, 18, 66, 9);
      ctx.fill();
      ctx.stroke();
      ctx.beginPath();
      ctx.arc(199, 182, 16, 0, Math.PI * 2);
      ctx.fill();
      ctx.stroke();
      const lamp = ctx.createRadialGradient(430, 132, 4, 430, 132, 66);
      lamp.addColorStop(0, 'rgba(245,158,11,0.45)');
      lamp.addColorStop(1, 'rgba(245,158,11,0)');
      ctx.fillStyle = lamp;
      ctx.beginPath();
      ctx.arc(430, 132, 66, 0, Math.PI * 2);
      ctx.fill();
    } else {
      ctx.fillStyle = '#0a0f1c';
      ctx.strokeStyle = `${secondary}88`;
      ctx.lineWidth = 2;
      roundRect(ctx, 340, 64, 220, 130, 10);
      ctx.fill();
      ctx.stroke();
      for (let index = 0; index < 6; index += 1) {
        const h = 30 + rand(seed, index) * 70 + Math.sin(t * 1.6 + index) * 4;
        ctx.fillStyle = index % 2 === 0 ? secondary : accent;
        ctx.globalAlpha = 0.78;
        roundRect(ctx, 362 + index * 30, 180 - h, 16, h, 3);
        ctx.fill();
      }
      ctx.globalAlpha = 1;
      ctx.fillStyle = '#101018';
      ctx.strokeStyle = `${secondary}66`;
      roundRect(ctx, 120, 228, 400, 64, 14);
      ctx.fill();
      ctx.stroke();
      ctx.fillStyle = '#0a0a10';
      ctx.strokeStyle = secondary;
      ctx.lineWidth = 3;
      ctx.beginPath();
      ctx.arc(200, 260, 26, 0, Math.PI * 2);
      ctx.fill();
      ctx.stroke();
      ctx.strokeStyle = accent;
      ctx.beginPath();
      ctx.arc(438, 260, 26, 0, Math.PI * 2);
      ctx.fill();
      ctx.stroke();
    }
  } else {
    // stage / concert / tech
    const isTech = scene === 'tech';
    const glow = ctx.createRadialGradient(320, 150, 20, 320, 150, 310);
    glow.addColorStop(0, `${accent}66`);
    glow.addColorStop(0.5, `${secondary}22`);
    glow.addColorStop(1, 'rgba(0,0,0,0)');
    ctx.fillStyle = glow;
    ctx.fillRect(0, 0, 640, 360);

    // Light beams sweeping.
    for (let index = 0; index < 7; index += 1) {
      const baseX = 50 + index * 92;
      const sway = Math.sin(t * 0.7 + index * 0.8) * 26;
      const beamColor = index % 3 === 0 ? '#f8fafc' : index % 2 === 0 ? accent : secondary;
      const beam = ctx.createLinearGradient(0, 30, 0, 320);
      beam.addColorStop(0, `${beamColor}44`);
      beam.addColorStop(1, 'rgba(0,0,0,0)');
      ctx.fillStyle = beam;
      ctx.beginPath();
      ctx.moveTo(baseX, 34);
      ctx.lineTo(baseX + 22, 34);
      ctx.lineTo(baseX + 110 + sway, 320);
      ctx.lineTo(baseX - 80 + sway, 320);
      ctx.closePath();
      ctx.fill();
    }

    ctx.fillStyle = 'rgba(11,11,16,0.85)';
    ctx.fillRect(0, 36, 640, 10);
    ctx.fillStyle = `${secondary}44`;
    ctx.fillRect(0, 70, 640, 4);

    if (isTech) {
      ctx.fillStyle = '#071120';
      ctx.strokeStyle = `${secondary}99`;
      ctx.lineWidth = 2;
      roundRect(ctx, 176, 106, 288, 142, 12);
      ctx.fill();
      ctx.stroke();
      ctx.strokeStyle = secondary;
      ctx.lineWidth = 3;
      ctx.beginPath();
      ctx.arc(320, 176, 44 + Math.sin(t * 1.2) * 2, 0, Math.PI * 2);
      ctx.stroke();
      ctx.fillStyle = `${secondary}88`;
      ctx.beginPath();
      ctx.arc(320, 176, 22, 0, Math.PI * 2);
      ctx.fill();
      ctx.fillStyle = accent;
      roundRect(ctx, 200, 126, 62, 8, 4);
      ctx.fill();
      ctx.fillStyle = 'rgba(248,250,252,0.35)';
      roundRect(ctx, 200, 218, 120, 6, 3);
      ctx.fill();
    } else {
      ctx.fillStyle = '#090912';
      ctx.strokeStyle = `${accent}66`;
      ctx.lineWidth = 2;
      roundRect(ctx, 196, 98, 248, 128, 10);
      ctx.fill();
      ctx.stroke();
      ctx.fillStyle = `${accent}33`;
      roundRect(ctx, 214, 116, 212, 92, 6);
      ctx.fill();
      for (let index = 0; index < 4; index += 1) {
        const h = 18 + rand(seed, index + 120) * 46 + Math.sin(t * 2 + index) * 4;
        ctx.fillStyle = index % 2 === 0 ? accent : secondary;
        ctx.globalAlpha = 0.78;
        roundRect(ctx, 232 + index * 46, 196 - h, 28, h, 3);
        ctx.fill();
      }
      ctx.globalAlpha = 1;
    }

    // Stage edge + crowd.
    ctx.fillStyle = '#050507';
    ctx.fillRect(0, 286, 640, 74);
    ctx.fillStyle = `${accent}66`;
    ctx.fillRect(0, 286, 640, 2);
    drawCrowd(ctx, seed);
    // Glow sticks.
    for (let index = 0; index < 12; index += 1) {
      const x = 12 + index * 54 + rand(seed, index + 400) * 20;
      const y = 292 + rand(seed, index + 420) * 10;
      const wave = Math.sin(t * 3 + index) * 3;
      ctx.fillStyle = index % 2 === 0 ? accent : secondary;
      ctx.globalAlpha = 0.85;
      ctx.fillRect(x, y + wave, 3, 18);
    }
    ctx.globalAlpha = 1;
    ctx.fillStyle = 'rgba(2,2,3,0.85)';
    ctx.fillRect(0, 338, 640, 22);
  }

  // Subtle moving vignette / film grain shimmer.
  const vignette = ctx.createRadialGradient(320, 180, 160, 320, 180, 420);
  vignette.addColorStop(0, 'rgba(0,0,0,0)');
  vignette.addColorStop(1, 'rgba(0,0,0,0.48)');
  ctx.fillStyle = vignette;
  ctx.fillRect(0, 0, 640, 360);

  ctx.restore();
}

export interface LiveFrameOptions {
  split: boolean;
  seed: string;
  time: number;
  leftHue?: number;
  rightHue?: number;
  accent?: string;
  secondary?: string;
  speakingSide?: 'left' | 'right' | 'none';
}

function drawRoomHalf(
  ctx: CanvasRenderingContext2D,
  x: number,
  width: number,
  hue: number,
  accent: string,
  secondary: string,
  seedHalf: string,
  time: number,
  side: 'left' | 'right',
  speaking: boolean,
): void {
  const cx = x + width / 2;
  const bg = ctx.createLinearGradient(x, 0, x + width, 360);
  bg.addColorStop(0, `hsl(${hue} 42% 15%)`);
  bg.addColorStop(0.55, `hsl(${hue} 38% 8%)`);
  bg.addColorStop(1, '#040406');
  ctx.fillStyle = bg;
  ctx.fillRect(x, 0, width, 360);

  // Wall ambient glow.
  const glow = ctx.createRadialGradient(cx, 150, 20, cx, 150, 210);
  glow.addColorStop(0, `${accent}55`);
  glow.addColorStop(0.55, `${secondary}22`);
  glow.addColorStop(1, 'rgba(0,0,0,0)');
  ctx.fillStyle = glow;
  ctx.fillRect(x, 0, width, 360);

  // Neon strip on the wall.
  ctx.save();
  ctx.shadowColor = accent;
  ctx.shadowBlur = 18;
  ctx.fillStyle = side === 'left' ? `${accent}cc` : `${accent}bb`;
  const stripX = side === 'left' ? x + 20 : x + width - 32;
  roundRect(ctx, stripX, 56, 12, 210, 6);
  ctx.fill();
  ctx.restore();

  // Bokeh lights.
  for (let index = 0; index < 10; index += 1) {
    const bx = x + 16 + rand(seedHalf, index + 30) * (width - 32);
    const by = 30 + rand(seedHalf, index + 50) * 240;
    const r = 5 + rand(seedHalf, index + 70) * 12;
    ctx.fillStyle = index % 2 === 0 ? accent : secondary;
    ctx.globalAlpha = 0.12 + rand(seedHalf, index + 90) * 0.18;
    ctx.beginPath();
    ctx.arc(bx, by, r, 0, Math.PI * 2);
    ctx.fill();
  }
  ctx.globalAlpha = 1;

  // Speaker / monitor rectangles.
  ctx.fillStyle = '#0c0c12';
  ctx.strokeStyle = `${secondary}66`;
  ctx.lineWidth = 2;
  roundRect(ctx, side === 'left' ? x + width - 110 : x + 24, 150, 72, 96, 8);
  ctx.fill();
  ctx.stroke();
  ctx.fillStyle = `${secondary}88`;
  ctx.beginPath();
  ctx.arc(side === 'left' ? x + width - 74 : x + 60, 198, 18, 0, Math.PI * 2);
  ctx.fill();
  ctx.fillStyle = '#050507';
  ctx.beginPath();
  ctx.arc(side === 'left' ? x + width - 74 : x + 60, 198, 8, 0, Math.PI * 2);
  ctx.fill();

  // Chair back.
  const chairX = cx - 74;
  const chairY = 134;
  ctx.fillStyle = '#08080d';
  ctx.strokeStyle = `${accent}55`;
  ctx.lineWidth = 3;
  roundRect(ctx, chairX, chairY, 148, 224, 54);
  ctx.fill();
  ctx.stroke();
  ctx.fillStyle = '#101018';
  roundRect(ctx, chairX + 16, chairY + 18, 116, 176, 44);
  ctx.fill();

  // Person silhouette (head + shoulders), subtle idle bob.
  const bob = Math.sin(time * 0.9 + (side === 'left' ? 0 : 1.4)) * 2.5;
  const headX = cx + (side === 'left' ? 6 : -6);
  const headY = 152 + bob;
  ctx.fillStyle = '#15151f';
  ctx.strokeStyle = `${accent}88`;
  ctx.lineWidth = 2;
  // Shoulders.
  ctx.beginPath();
  ctx.moveTo(cx - 104, 356);
  ctx.quadraticCurveTo(cx - 96, 246 + bob, cx, 232 + bob);
  ctx.quadraticCurveTo(cx + 96, 246 + bob, cx + 104, 356);
  ctx.closePath();
  ctx.fill();
  ctx.stroke();
  // Neck.
  ctx.fillStyle = '#1b1b27';
  roundRect(ctx, headX - 20, headY + 42, 40, 54, 18);
  ctx.fill();
  // Head.
  ctx.fillStyle = '#1e1e2b';
  ctx.beginPath();
  ctx.arc(headX, headY, 48, 0, Math.PI * 2);
  ctx.fill();
  ctx.strokeStyle = `${accent}99`;
  ctx.lineWidth = 2;
  ctx.stroke();
  // Hair / cap accent.
  ctx.fillStyle = '#0c0c14';
  ctx.beginPath();
  ctx.arc(headX, headY - 12, 47, Math.PI * 1.06, Math.PI * 1.94);
  ctx.quadraticCurveTo(headX + 16, headY - 34, headX - 40, headY - 8);
  ctx.fill();
  // Headphone band + cups.
  ctx.strokeStyle = accent;
  ctx.lineWidth = 8;
  ctx.beginPath();
  ctx.arc(headX, headY, 58, Math.PI * 1.12, Math.PI * 1.88);
  ctx.stroke();
  ctx.fillStyle = '#0b0b12';
  ctx.strokeStyle = accent;
  ctx.lineWidth = 4;
  roundRect(ctx, headX - 76, headY - 16, 24, 52, 12);
  ctx.fill();
  ctx.stroke();
  roundRect(ctx, headX + 52, headY - 16, 24, 52, 12);
  ctx.fill();
  ctx.stroke();
  // Soft facial highlight.
  ctx.fillStyle = 'rgba(248,250,252,0.07)';
  ctx.beginPath();
  ctx.ellipse(headX - 4, headY + 6, 30, 36, 0, 0, Math.PI * 2);
  ctx.fill();

  // Microphone arm + capsule.
  const micX = side === 'left' ? cx + 92 : cx - 92;
  ctx.strokeStyle = '#26263a';
  ctx.lineWidth = 6;
  ctx.beginPath();
  ctx.moveTo(x + (side === 'left' ? width - 30 : 30), 272);
  ctx.lineTo(micX, 226);
  ctx.stroke();
  ctx.fillStyle = '#0c0c14';
  ctx.strokeStyle = accent;
  ctx.lineWidth = 3;
  roundRect(ctx, micX - 18, 196, 36, 56, 18);
  ctx.fill();
  ctx.stroke();

  // Desk edge.
  ctx.fillStyle = '#09090f';
  ctx.fillRect(x, 328, width, 32);
  ctx.fillStyle = `${accent}33`;
  ctx.fillRect(x, 328, width, 2);

  // Speaking waveform bars.
  for (let index = 0; index < 9; index += 1) {
    const energy = speaking ? 0.55 + 0.45 * Math.sin(time * 7 + index * 1.1) : 0.16;
    const height = 6 + (Math.sin(time * 3 + index) * 0.5 + 0.5) * 18 * energy;
    ctx.fillStyle = index % 2 === 0 ? accent : secondary;
    ctx.globalAlpha = 0.75;
    roundRect(ctx, cx - 60 + index * 14, 344 - height, 6, height, 3);
    ctx.fill();
  }
  ctx.globalAlpha = 1;
}

export function drawLiveFrame(
  ctx: CanvasRenderingContext2D,
  width: number,
  height: number,
  options: LiveFrameOptions,
): void {
  if (width <= 0 || height <= 0) {
    return;
  }
  const { split, seed, time, leftHue = 345, rightHue = 200 } = options;
  const accent = options.accent ?? '#E11D48';
  const secondary = options.secondary ?? '#06B6D4';
  ctx.save();
  ctx.scale(width / 640, height / 360);

  if (split) {
    const speakerLeft = options.speakingSide !== 'right';
    drawRoomHalf(ctx, 0, 320, leftHue, accent, secondary, `${seed}-left`, time, 'left', speakerLeft);
    drawRoomHalf(ctx, 320, 320, rightHue, secondary, accent, `${seed}-right`, time, 'right', !speakerLeft);
    // Divider with luminous seam.
    const seam = ctx.createLinearGradient(320, 0, 320, 360);
    seam.addColorStop(0, `${accent}00`);
    seam.addColorStop(0.35, `${accent}cc`);
    seam.addColorStop(0.65, `${secondary}cc`);
    seam.addColorStop(1, `${secondary}00`);
    ctx.strokeStyle = seam;
    ctx.lineWidth = 3;
    ctx.beginPath();
    ctx.moveTo(320, 0);
    ctx.lineTo(320, 360);
    ctx.stroke();
  } else {
    drawRoomHalf(ctx, 0, 640, leftHue, accent, secondary, `${seed}-solo`, time, 'left', true);
  }

  // Soft bottom vignette for overlay readability.
  const bottom = ctx.createLinearGradient(0, 250, 0, 360);
  bottom.addColorStop(0, 'rgba(0,0,0,0)');
  bottom.addColorStop(1, 'rgba(0,0,0,0.55)');
  ctx.fillStyle = bottom;
  ctx.fillRect(0, 250, 640, 110);
  ctx.restore();
}
