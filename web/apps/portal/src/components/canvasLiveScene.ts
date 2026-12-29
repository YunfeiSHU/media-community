/**
 * Procedural synthetic live studio / PK split canvas renderer
 * (extracted from `canvasScenes.ts` in REQ-12.3).
 */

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

  const glow = ctx.createRadialGradient(cx, 150, 20, cx, 150, 210);
  glow.addColorStop(0, `${accent}55`);
  glow.addColorStop(0.55, `${secondary}22`);
  glow.addColorStop(1, 'rgba(0,0,0,0)');
  ctx.fillStyle = glow;
  ctx.fillRect(x, 0, width, 360);

  ctx.save();
  ctx.shadowColor = accent;
  ctx.shadowBlur = 18;
  ctx.fillStyle = side === 'left' ? `${accent}cc` : `${accent}bb`;
  const stripX = side === 'left' ? x + 20 : x + width - 32;
  roundRect(ctx, stripX, 56, 12, 210, 6);
  ctx.fill();
  ctx.restore();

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

  const bob = Math.sin(time * 0.9 + (side === 'left' ? 0 : 1.4)) * 2.5;
  const headX = cx + (side === 'left' ? 6 : -6);
  const headY = 152 + bob;
  ctx.fillStyle = '#15151f';
  ctx.strokeStyle = `${accent}88`;
  ctx.lineWidth = 2;
  ctx.beginPath();
  ctx.moveTo(cx - 104, 356);
  ctx.quadraticCurveTo(cx - 96, 246 + bob, cx, 232 + bob);
  ctx.quadraticCurveTo(cx + 96, 246 + bob, cx + 104, 356);
  ctx.closePath();
  ctx.fill();
  ctx.stroke();
  ctx.fillStyle = '#1b1b27';
  roundRect(ctx, headX - 20, headY + 42, 40, 54, 18);
  ctx.fill();
  ctx.fillStyle = '#1e1e2b';
  ctx.beginPath();
  ctx.arc(headX, headY, 48, 0, Math.PI * 2);
  ctx.fill();
  ctx.strokeStyle = `${accent}99`;
  ctx.lineWidth = 2;
  ctx.stroke();
  ctx.fillStyle = '#0c0c14';
  ctx.beginPath();
  ctx.arc(headX, headY - 12, 47, Math.PI * 1.06, Math.PI * 1.94);
  ctx.quadraticCurveTo(headX + 16, headY - 34, headX - 40, headY - 8);
  ctx.fill();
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
  ctx.fillStyle = 'rgba(248,250,252,0.07)';
  ctx.beginPath();
  ctx.ellipse(headX - 4, headY + 6, 30, 36, 0, 0, Math.PI * 2);
  ctx.fill();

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

  ctx.fillStyle = '#09090f';
  ctx.fillRect(x, 328, width, 32);
  ctx.fillStyle = `${accent}33`;
  ctx.fillRect(x, 328, width, 2);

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

  const bottom = ctx.createLinearGradient(0, 250, 0, 360);
  bottom.addColorStop(0, 'rgba(0,0,0,0)');
  bottom.addColorStop(1, 'rgba(0,0,0,0.55)');
  ctx.fillStyle = bottom;
  ctx.fillRect(0, 250, 640, 110);
  ctx.restore();
}
