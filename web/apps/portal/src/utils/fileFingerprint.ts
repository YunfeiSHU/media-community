/**
 * Memory-safe fingerprinting for local video files.
 *
 * Files <= 16 MB are hashed in full. Larger files (e.g. 300~500 MB episodes)
 * only sample the first 4 MB + last 4 MB plus name/size/mtime, so the browser
 * never loads the whole file into memory.
 */

import { sha256Hex } from './misc.ts';

export const FULL_HASH_MAX_BYTES = 16 * 1024 * 1024;
export const FINGERPRINT_SAMPLE_BYTES = 4 * 1024 * 1024;
export const SAMPLED_FINGERPRINT_PREFIX = 's1:';
export const FALLBACK_FINGERPRINT_PREFIX = 'fb:';

export interface FingerprintFileLike {
  name: string;
  size: number;
  lastModified?: number;
  slice(start?: number, end?: number): Blob;
  arrayBuffer(): Promise<ArrayBuffer>;
}

export function shouldUseSampledFingerprint(sizeBytes: number): boolean {
  return Number.isFinite(sizeBytes) && sizeBytes > FULL_HASH_MAX_BYTES;
}

export async function computeFileFingerprint(file: FingerprintFileLike): Promise<string> {
  if (!shouldUseSampledFingerprint(file.size)) {
    const buffer = await file.arrayBuffer();
    return sha256Hex(buffer);
  }

  const headBuffer = await file.slice(0, FINGERPRINT_SAMPLE_BYTES).arrayBuffer();
  const headDigest = await sha256Hex(new Uint8Array(headBuffer));
  const tailBuffer = await file.slice(-FINGERPRINT_SAMPLE_BYTES).arrayBuffer();
  const tailDigest = await sha256Hex(new Uint8Array(tailBuffer));
  const metadata = [
    file.name,
    String(file.size),
    String(file.lastModified ?? 0),
    String(headBuffer.byteLength),
    String(tailBuffer.byteLength),
  ].join('|');
  const digest = await sha256Hex(`${metadata}|${headDigest}|${tailDigest}`);
  return `${SAMPLED_FINGERPRINT_PREFIX}${digest}`;
}
