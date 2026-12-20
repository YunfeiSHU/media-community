import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  FALLBACK_FINGERPRINT_PREFIX,
  FINGERPRINT_SAMPLE_BYTES,
  FULL_HASH_MAX_BYTES,
  SAMPLED_FINGERPRINT_PREFIX,
  computeFileFingerprint,
  shouldUseSampledFingerprint,
} from '../utils/fileFingerprint.ts';

function makeFakeLargeFile(name: string, size: number, lastModified: number): {
  file: {
    name: string;
    size: number;
    lastModified: number;
    slice(start?: number, end?: number): Blob;
    arrayBuffer(): Promise<ArrayBuffer>;
  };
  sliceCalls: Array<[number | undefined, number | undefined]>;
  fullReads: () => number;
} {
  const sliceCalls: Array<[number | undefined, number | undefined]> = [];
  let fullReads = 0;
  const chunk = new Uint8Array([1, 2, 3, 4, 5, 6, 7, 8]).buffer;
  return {
    file: {
      name,
      size,
      lastModified,
      slice(start?: number, end?: number) {
        sliceCalls.push([start, end]);
        return {
          arrayBuffer: async () => chunk.slice(0),
        } as unknown as Blob;
      },
      async arrayBuffer() {
        fullReads += 1;
        throw new Error('full file must not be read for large files');
      },
    },
    sliceCalls,
    fullReads: () => fullReads,
  };
}

test('shouldUseSampledFingerprint switches above 16MB', () => {
  assert.equal(shouldUseSampledFingerprint(1024), false);
  assert.equal(shouldUseSampledFingerprint(FULL_HASH_MAX_BYTES), false);
  assert.equal(shouldUseSampledFingerprint(FULL_HASH_MAX_BYTES + 1), true);
});

test('computeFileFingerprint samples first/last 4MB for large files without full reads', async () => {
  const size = 454 * 1024 * 1024;
  const { file, sliceCalls, fullReads } = makeFakeLargeFile('1.mp4', size, 1_700_000_000_000);
  const digest = await computeFileFingerprint(file);
  assert.equal(SAMPLED_FINGERPRINT_PREFIX, 's1:');
  assert.equal(FALLBACK_FINGERPRINT_PREFIX, 'fb:');
  assert.match(digest, /^s1:[0-9a-f]{64}$/);
  assert.equal(digest.startsWith(SAMPLED_FINGERPRINT_PREFIX), true);
  assert.equal(fullReads(), 0);
  assert.equal(sliceCalls.length, 2);
  assert.deepEqual(sliceCalls[0], [0, FINGERPRINT_SAMPLE_BYTES]);
  assert.deepEqual(sliceCalls[1], [-FINGERPRINT_SAMPLE_BYTES, undefined]);

  const otherName = makeFakeLargeFile('2.mp4', size, 1_700_000_000_000);
  const otherDigest = await computeFileFingerprint(otherName.file);
  assert.notEqual(otherDigest, digest);

  const otherMtime = makeFakeLargeFile('1.mp4', size, 1_700_000_000_001);
  const otherMtimeDigest = await computeFileFingerprint(otherMtime.file);
  assert.notEqual(otherMtimeDigest, digest);
});

test('computeFileFingerprint hashes small files in full', async () => {
  let fullReads = 0;
  const smallFile = {
    name: 'small.mp4',
    size: 1024,
    lastModified: 1,
    slice(): Blob {
      throw new Error('small files should not be sampled');
    },
    async arrayBuffer(): Promise<ArrayBuffer> {
      fullReads += 1;
      return new Uint8Array([1, 2, 3, 4]).buffer;
    },
  };
  const digest = await computeFileFingerprint(smallFile);
  assert.match(digest, /^[0-9a-f]{64}$/);
  assert.equal(digest.startsWith(SAMPLED_FINGERPRINT_PREFIX), false);
  assert.equal(digest.startsWith(FALLBACK_FINGERPRINT_PREFIX), false);
  assert.equal(fullReads, 1);
});
