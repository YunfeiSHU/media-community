/** Small shared UI helpers (no DOM dependencies beyond safe optional access). */

import { hashString } from '../lib/format.ts';

export function providerLabel(provider: string): string {
  const key = provider.trim().toLowerCase();
  switch (key) {
    case 'aliyun':
    case 'ali':
      return '阿里云';
    case 'tencent':
    case 'tx':
      return '腾讯云';
    case 'wangsu':
    case 'ws':
      return '网宿';
    case 'huawei':
      return '华为云';
    default:
      return provider || '默认线路';
  }
}

/** 142800 -> "142.8k"; used by PK energy bars and compact counters. */
export function formatCompactK(value: number): string {
  if (!Number.isFinite(value) || value <= 0) {
    return '0';
  }
  if (value >= 1_000_000) {
    return `${(value / 1_000_000).toFixed(1).replace(/\.0$/, '')}M`;
  }
  if (value >= 1000) {
    return `${(value / 1000).toFixed(1).replace(/\.0$/, '')}k`;
  }
  return String(Math.round(value));
}

export function randomToken(prefix: string): string {
  const bytes = new Uint8Array(8);
  const cryptoLike = globalThis.crypto;
  if (cryptoLike && typeof cryptoLike.getRandomValues === 'function') {
    cryptoLike.getRandomValues(bytes);
  } else {
    for (let index = 0; index < bytes.length; index += 1) {
      bytes[index] = Math.floor(Math.random() * 256);
    }
  }
  const hex = Array.from(bytes, (byte) => byte.toString(16).padStart(2, '0')).join('');
  return `${prefix}_${hex}`;
}

export function deterministicHue(seed: string): number {
  return hashString(seed) % 360;
}

export function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => {
    globalThis.setTimeout(resolve, ms);
  });
}

export function errorText(error: unknown, fallback = '操作失败'): string {
  if (error instanceof Error && error.message.trim() !== '') {
    return error.message;
  }
  if (typeof error === 'string' && error.trim() !== '') {
    return error;
  }
  return fallback;
}

export function maskSecret(secret: string): string {
  if (!secret) {
    return 'sk_******';
  }
  const head = secret.slice(0, 3);
  return `${head}${'*'.repeat(Math.max(4, Math.min(8, secret.length - 3)))}`;
}

/** Async SHA-256 hex digest using WebCrypto, with a deterministic fallback. */
export async function sha256Hex(input: ArrayBuffer | Uint8Array | string): Promise<string> {
  let bytes: Uint8Array;
  if (typeof input === 'string') {
    bytes = new TextEncoder().encode(input);
  } else if (input instanceof Uint8Array) {
    bytes = input;
  } else {
    bytes = new Uint8Array(input);
  }
  const subtle = globalThis.crypto?.subtle;
  if (subtle && typeof subtle.digest === 'function') {
    try {
      const digest = await subtle.digest('SHA-256', bytes as unknown as BufferSource);
      return Array.from(new Uint8Array(digest), (byte) => byte.toString(16).padStart(2, '0')).join('');
    } catch {
      // Fall through to deterministic fallback below.
    }
  }
  // Deterministic non-cryptographic fallback for non-secure contexts.
  let h1 = 0x6a09e667;
  let h2 = 0xbb67ae85;
  let h3 = 0x3c6ef372;
  let h4 = 0xa54ff53a;
  for (let index = 0; index < bytes.length; index += 1) {
    const byte = bytes[index] ?? 0;
    h1 = Math.imul(h1 ^ byte, 2654435761) >>> 0;
    h2 = Math.imul(h2 ^ ((byte << 3) | 5), 2246822519) >>> 0;
    h3 = Math.imul(h3 ^ ((byte << 5) | 7), 3266489917) >>> 0;
    h4 = Math.imul(h4 ^ ((byte << 7) | 11), 668265263) >>> 0;
  }
  return [h1, h2, h3, h4]
    .map((part) => part.toString(16).padStart(8, '0'))
    .join('')
    .repeat(2)
    .slice(0, 64);
}
