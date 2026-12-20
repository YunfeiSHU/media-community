/**
 * Pure WebVTT thumbnail-sprite helpers.
 *
 * Parses multi-page Shaka/FairPlay-style sprite cue sheets such as:
 *
 *   WEBVTT
 *
 *   00:00:00.000 --> 00:00:05.000
 *   sprite_01.jpg#xywh=0,0,160,90
 *
 * Kept free of DOM / React imports so it can run under `node --test`.
 */

export interface SpriteVttCue {
  startSec: number;
  endSec: number;
  imageUrl: string;
  x: number;
  y: number;
  w: number;
  h: number;
}

export function isSpriteVttUrl(url: string): boolean {
  const trimmed = typeof url === 'string' ? url.trim() : '';
  if (trimmed === '') {
    return false;
  }
  try {
    const parsed = new URL(trimmed, 'http://portal.local');
    return /\.vtt$/i.test(parsed.pathname);
  } catch {
    return /\.vtt(?:[?#]|$)/i.test(trimmed);
  }
}

const TIMING_LINE_RE =
  /^\s*((?:\d{1,3}:)?\d{1,2}:\d{1,2}(?:[.,]\d{1,3})?)\s*-->\s*((?:\d{1,3}:)?\d{1,2}:\d{1,2}(?:[.,]\d{1,3})?)(?:\s+.*)?$/;
const XYWH_RE = /^(\d+)\s*,\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)$/;

function parseVttTimestamp(raw: string): number | null {
  const trimmed = (raw ?? '').trim();
  if (trimmed === '') {
    return null;
  }
  const parts = trimmed.split(':');
  if (parts.length !== 2 && parts.length !== 3) {
    return null;
  }
  let hours = 0;
  let minutes = 0;
  let secondsPart = '';
  if (parts.length === 3) {
    const hoursRaw = parts[0] ?? '';
    const minutesRaw = parts[1] ?? '';
    if (!/^\d{1,3}$/.test(hoursRaw) || !/^\d{1,2}$/.test(minutesRaw)) {
      return null;
    }
    hours = Number(hoursRaw);
    minutes = Number(minutesRaw);
    secondsPart = parts[2] ?? '';
    if (minutes >= 60) {
      return null;
    }
  } else {
    const minutesRaw = parts[0] ?? '';
    if (!/^\d{1,3}$/.test(minutesRaw)) {
      return null;
    }
    minutes = Number(minutesRaw);
    secondsPart = parts[1] ?? '';
  }
  const secondsMatch = /^(\d{1,2})(?:[.,](\d{1,3}))?$/.exec(secondsPart);
  if (!secondsMatch) {
    return null;
  }
  const seconds = Number(secondsMatch[1]);
  if (!Number.isFinite(seconds) || seconds >= 60) {
    return null;
  }
  const fraction = (secondsMatch[2] ?? '').padEnd(3, '0');
  const millis = fraction === '' ? 0 : Number(fraction);
  const total = hours * 3600 + minutes * 60 + seconds + millis / 1000;
  return Number.isFinite(total) && total >= 0 ? total : null;
}

function resolveVttAssetUrl(rawFile: string, vttUrl: string): string {
  const file = (rawFile ?? '').trim();
  if (file === '') {
    return '';
  }
  if (/^[a-z][a-z0-9+.-]*:/i.test(file) || file.startsWith('//')) {
    return file;
  }
  const baseRaw = (vttUrl ?? '').trim();
  if (baseRaw === '') {
    return file;
  }
  const baseHasScheme = /^[a-z][a-z0-9+.-]*:/i.test(baseRaw);
  const baseProtocolRelative = baseRaw.startsWith('//');
  try {
    let normalizedBase: string;
    if (baseProtocolRelative) {
      normalizedBase = `http:${baseRaw}`;
    } else if (baseHasScheme) {
      normalizedBase = baseRaw;
    } else {
      normalizedBase = `http://portal.local${baseRaw.startsWith('/') ? '' : '/'}${baseRaw}`;
    }
    const resolved = new URL(file, normalizedBase);
    if (baseHasScheme || baseProtocolRelative) {
      return resolved.toString();
    }
    return `${resolved.pathname}${resolved.search}`;
  } catch {
    return '';
  }
}

function parseSpriteCuePayload(
  line: string,
  startSec: number,
  endSec: number,
  vttUrl: string,
): SpriteVttCue | null {
  const marker = '#xywh=';
  const markerIndex = line.indexOf(marker);
  if (markerIndex <= 0) {
    return null;
  }
  const rawFile = line.slice(0, markerIndex).trim();
  const rawBox = line.slice(markerIndex + marker.length).trim();
  const boxMatch = XYWH_RE.exec(rawBox);
  if (!boxMatch) {
    return null;
  }
  const x = Number(boxMatch[1]);
  const y = Number(boxMatch[2]);
  const w = Number(boxMatch[3]);
  const h = Number(boxMatch[4]);
  if (
    !Number.isFinite(x) ||
    !Number.isFinite(y) ||
    !Number.isFinite(w) ||
    !Number.isFinite(h) ||
    x < 0 ||
    y < 0 ||
    w <= 0 ||
    h <= 0
  ) {
    return null;
  }
  const imageUrl = resolveVttAssetUrl(rawFile, vttUrl);
  if (imageUrl === '') {
    return null;
  }
  return { startSec, endSec, imageUrl, x, y, w, h };
}

/**
 * Parses a WebVTT sprite cue sheet into cues with resolved image URLs.
 * Malformed timestamps / payload lines are skipped without throwing.
 */
export function parseSpriteVtt(vttText: string, vttUrl: string): SpriteVttCue[] {
  const text = typeof vttText === 'string' ? vttText : '';
  if (text.trim() === '') {
    return [];
  }
  const lines = text
    .replace(/^\uFEFF/, '')
    .replace(/\r\n?/g, '\n')
    .split('\n');
  const parsed: Array<{ cue: SpriteVttCue; order: number }> = [];
  let index = 0;
  let order = 0;
  while (index < lines.length) {
    const line = lines[index] ?? '';
    const timingMatch = TIMING_LINE_RE.exec(line);
    if (!timingMatch) {
      index += 1;
      continue;
    }
    const startSec = parseVttTimestamp(timingMatch[1] ?? '');
    const endSec = parseVttTimestamp(timingMatch[2] ?? '');
    index += 1;
    const payload: string[] = [];
    while (index < lines.length) {
      const payloadLine = lines[index] ?? '';
      if (payloadLine.trim() === '' || TIMING_LINE_RE.test(payloadLine)) {
        break;
      }
      payload.push(payloadLine);
      index += 1;
    }
    if (startSec === null || endSec === null || endSec < startSec) {
      continue;
    }
    const imageLine = payload.find((item) => item.includes('#xywh='));
    if (!imageLine) {
      continue;
    }
    const cue = parseSpriteCuePayload(imageLine, startSec, endSec, vttUrl);
    if (!cue) {
      continue;
    }
    parsed.push({ cue, order });
    order += 1;
  }
  return parsed
    .slice()
    .sort(
      (left, right) =>
        left.cue.startSec - right.cue.startSec || left.order - right.order,
    )
    .map((entry) => entry.cue);
}

/**
 * Finds the sprite cue for a playback time. Times before the first cue or
 * after the last cue are clamped to the first/last cue respectively.
 */
export function findSpriteCueAtTime(
  cues: readonly SpriteVttCue[],
  timeSec: number,
): SpriteVttCue | null {
  if (!Array.isArray(cues) || cues.length === 0) {
    return null;
  }
  const ordered = cues
    .slice()
    .sort((left, right) => left.startSec - right.startSec || left.endSec - right.endSec);
  const first = ordered[0]!;
  const last = ordered[ordered.length - 1]!;
  const time = Number.isFinite(timeSec) ? timeSec : 0;
  if (time <= first.startSec) {
    return first;
  }
  if (time >= last.endSec) {
    return last;
  }
  let previous: SpriteVttCue | null = null;
  for (const cue of ordered) {
    if (time < cue.startSec) {
      return previous ?? cue;
    }
    if (time < cue.endSec) {
      return cue;
    }
    previous = cue;
  }
  return previous ?? last;
}
