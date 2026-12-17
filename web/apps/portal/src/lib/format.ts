/** Pure formatting utilities shared by pages and tests. */

export function parseInt64(value: unknown, fallback = 0): number {
  if (typeof value === 'number') {
    return Number.isFinite(value) ? Math.trunc(value) : fallback;
  }
  if (typeof value === 'string') {
    const trimmed = value.trim();
    if (trimmed === '') {
      return fallback;
    }
    const parsed = Number(trimmed);
    return Number.isFinite(parsed) ? Math.trunc(parsed) : fallback;
  }
  return fallback;
}

export function clamp(value: number, min: number, max: number): number {
  if (!Number.isFinite(value)) {
    return min;
  }
  return Math.min(max, Math.max(min, value));
}

function pad2(value: number): string {
  return String(Math.max(0, Math.floor(value))).padStart(2, '0');
}

/**
 * Formats seconds as `mm:ss` or `hh:mm:ss` (when total >= 1 hour or
 * `forceHours` is requested). Always render with tabular-nums in UI.
 */
export function formatClock(
  totalSeconds: number,
  options: { forceHours?: boolean } = {},
): string {
  const safe = Number.isFinite(totalSeconds) ? Math.max(0, totalSeconds) : 0;
  const whole = Math.floor(safe);
  const hours = Math.floor(whole / 3600);
  const minutes = Math.floor((whole % 3600) / 60);
  const seconds = whole % 60;
  if (hours > 0 || options.forceHours) {
    return `${pad2(hours)}:${pad2(minutes)}:${pad2(seconds)}`;
  }
  return `${pad2(minutes)}:${pad2(seconds)}`;
}

export function formatDuration(totalSeconds: number): string {
  return formatClock(totalSeconds, { forceHours: false });
}

export function formatClockLong(totalSeconds: number): string {
  return formatClock(totalSeconds, { forceHours: true });
}

export function formatCount(value: number): string {
  if (!Number.isFinite(value) || value < 0) {
    return '0';
  }
  if (value >= 100_000_000) {
    const text = (value / 100_000_000).toFixed(1).replace(/\.0$/, '');
    return `${text}亿`;
  }
  if (value >= 10_000) {
    const text = (value / 10_000).toFixed(1).replace(/\.0$/, '');
    return `${text}万`;
  }
  if (value >= 1000) {
    return `${Math.round(value / 100) / 10}k`;
  }
  return String(Math.round(value));
}

export function formatViews(value: number): string {
  return `${formatCount(value)}次播放`;
}

/** Prices are stored in cents; gift UI displays whole yuan when possible. */
export function formatGiftPrice(priceCents: number): string {
  if (!Number.isFinite(priceCents)) {
    return '0';
  }
  const yuan = priceCents / 100;
  if (Number.isInteger(yuan)) {
    return String(yuan);
  }
  return yuan.toFixed(2).replace(/\.?0+$/, '');
}

export function formatCurrency(cents: number, symbol = '¥'): string {
  const safe = Number.isFinite(cents) ? cents / 100 : 0;
  return `${symbol}${safe.toFixed(2)}`;
}

export function formatCompactScore(cents: number): string {
  const yuan = Math.max(0, cents) / 100;
  return formatCount(yuan);
}

export function formatPercent(value: number, digits = 2): string {
  if (!Number.isFinite(value)) {
    return '0%';
  }
  return `${value.toFixed(digits)}%`;
}

export function formatMs(value: number): string {
  if (!Number.isFinite(value)) {
    return '-- ms';
  }
  return `${Math.round(value)} ms`;
}

export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) {
    return '0 B';
  }
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let value = bytes;
  let index = 0;
  while (value >= 1024 && index < units.length - 1) {
    value /= 1024;
    index += 1;
  }
  const digits = index === 0 ? 0 : value >= 100 ? 0 : value >= 10 ? 1 : 2;
  return `${value.toFixed(digits)} ${units[index] ?? 'B'}`;
}

export function shortHash(value: string, length = 12): string {
  const clean = value.trim();
  if (clean.length <= length) {
    return clean;
  }
  return `${clean.slice(0, length)}…`;
}

export function maskUidLabel(uid: string): string {
  const raw = uid.trim();
  if (raw === '') {
    return 'u-****';
  }
  if (raw.includes('*')) {
    return raw;
  }
  const digits = raw.replace(/\D/g, '');
  if (digits.length >= 7) {
    return `${digits.slice(0, 3)}****${digits.slice(-2)}`;
  }
  const chars = Array.from(raw);
  if (chars.length <= 2) {
    return 'u-****';
  }
  const first = chars[0] ?? '';
  const last = chars[chars.length - 1] ?? '';
  return `${first}****${last}`;
}

export function formatTimestamp(ms: number): string {
  const date = new Date(ms);
  if (Number.isNaN(date.getTime())) {
    return '--:--:--';
  }
  return `${pad2(date.getHours())}:${pad2(date.getMinutes())}:${pad2(date.getSeconds())}`;
}

export function formatStepNumber(value: number): string {
  return String(Math.max(1, Math.floor(value))).padStart(2, '0');
}

/** Deterministic 32-bit hash used for demo art seeds. */
export function hashString(input: string): number {
  let hash = 2166136261;
  for (let index = 0; index < input.length; index += 1) {
    hash ^= input.charCodeAt(index);
    hash = Math.imul(hash, 16777619);
  }
  return hash >>> 0;
}
