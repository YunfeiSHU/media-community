import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  clearMultipartCheckpoint,
  multipartCheckpointKey,
  normalizePartEtag,
  readMultipartCheckpoint,
  saveMultipartCheckpoint,
  sliceFileForPart,
  uploadFileMultipart,
} from '../lib/multipartUpload.ts';
import type {
  MultipartCheckpoint,
  MultipartProgressSnapshot,
  MultipartStorageLike,
} from '../lib/multipartUpload.ts';
import type { SignedUploadPart } from '../lib/types.ts';

class MemoryStorage implements MultipartStorageLike {
  private readonly values = new Map<string, string>();

  getItem(key: string): string | null {
    return this.values.get(key) ?? null;
  }

  setItem(key: string, value: string): void {
    this.values.set(key, value);
  }

  removeItem(key: string): void {
    this.values.delete(key);
  }
}

function makeFile(size: number): Blob {
  return new Blob([new Uint8Array(size)]);
}

function makeSignedParts(partNumbers: readonly number[]): SignedUploadPart[] {
  return partNumbers.map((partNumber) => ({
    partNumber,
    uploadUrl: `https://minio.test/part/${partNumber}`,
    expiresAtUnix: 1_900_000_000,
  }));
}

test('sliceFileForPart slices 1-based parts and clamps out-of-range requests', async () => {
  const file = new Blob([new Uint8Array([1, 2, 3, 4, 5, 6, 7])]);
  const first = sliceFileForPart(file, 1, 3);
  const second = sliceFileForPart(file, 2, 3);
  const last = sliceFileForPart(file, 3, 3);
  assert.equal(first.size, 3);
  assert.equal(second.size, 3);
  assert.equal(last.size, 1);
  assert.deepEqual([...new Uint8Array(await first.arrayBuffer())], [1, 2, 3]);
  assert.deepEqual([...new Uint8Array(await second.arrayBuffer())], [4, 5, 6]);
  assert.deepEqual([...new Uint8Array(await last.arrayBuffer())], [7]);

  assert.equal(sliceFileForPart(file, 4, 3).size, 0);
  assert.equal(sliceFileForPart(file, 0, 3).size, 0);
  assert.equal(sliceFileForPart(file, -1, 3).size, 0);
  assert.equal(sliceFileForPart(file, 1, 0).size, 0);
  assert.equal(sliceFileForPart(file, 1, 100).size, 7);
  assert.equal(sliceFileForPart(file, 2, 100).size, 0);
  assert.equal(sliceFileForPart(makeFile(0), 1, 8).size, 0);
});

test('normalizePartEtag trims whitespace, weak prefix and quotes', () => {
  assert.equal(normalizePartEtag('"abc123"'), 'abc123');
  assert.equal(normalizePartEtag('  W/"def456"  '), 'def456');
  assert.equal(normalizePartEtag('abc'), 'abc');
  assert.equal(normalizePartEtag('""'), '');
  assert.equal(normalizePartEtag(null), '');
  assert.equal(normalizePartEtag(undefined), '');
  assert.equal(normalizePartEtag(''), '');
});

test('multipart checkpoints persist, validate and clear by sha256 + sizeBytes', () => {
  const storage = new MemoryStorage();
  const checkpoint: MultipartCheckpoint = {
    uploadId: 'up_cp_1',
    sha256: 'sha_cp_1',
    sizeBytes: 1000,
    partSizeBytes: 400,
    totalParts: 3,
    uploadedParts: [{ partNumber: 2, etag: '"etag-2"', sizeBytes: 400 }],
    updatedAtUnix: 123,
  };
  saveMultipartCheckpoint(storage, checkpoint);
  assert.deepEqual(readMultipartCheckpoint(storage, 'sha_cp_1', 1000), {
    ...checkpoint,
    uploadedParts: [{ partNumber: 2, etag: 'etag-2', sizeBytes: 400 }],
  });
  assert.equal(readMultipartCheckpoint(storage, 'sha_cp_1', 999), null);
  assert.equal(readMultipartCheckpoint(storage, 'other_sha', 1000), null);
  assert.equal(readMultipartCheckpoint(null, 'sha_cp_1', 1000), null);

  storage.setItem(multipartCheckpointKey('sha_cp_1', 1000), '{not-json');
  assert.equal(readMultipartCheckpoint(storage, 'sha_cp_1', 1000), null);

  saveMultipartCheckpoint(storage, checkpoint);
  clearMultipartCheckpoint(storage, 'sha_cp_1', 1000);
  assert.equal(storage.getItem(multipartCheckpointKey('sha_cp_1', 1000)), null);
});

test('uploadFileMultipart bounds the concurrency window and returns sorted parts', async () => {
  const file = makeFile(100);
  const signBatches: number[][] = [];
  const partNumbers: number[] = [];
  let active = 0;
  let maxActive = 0;
  let uploadCalls = 0;

  const parts = await uploadFileMultipart({
    file,
    videoId: 'vod_1',
    uploadId: 'up_1',
    partSizeBytes: 10,
    totalParts: 10,
    concurrency: 3,
    signBatchSize: 16,
    maxRetries: 0,
    storage: null,
    signParts: async (numbers) => {
      signBatches.push([...numbers]);
      return makeSignedParts(numbers);
    },
    uploadPart: async (part) => {
      uploadCalls += 1;
      active += 1;
      maxActive = Math.max(maxActive, active);
      partNumbers.push(part.partNumber);
      await new Promise((resolve) => setTimeout(resolve, 5));
      active -= 1;
      return { etag: `"e${part.partNumber}"` };
    },
  });

  assert.ok(maxActive <= 3, `expected max concurrency <= 3, got ${maxActive}`);
  assert.equal(maxActive, 3);
  assert.equal(uploadCalls, 10);
  assert.deepEqual(signBatches, [[1, 2, 3, 4, 5, 6, 7, 8, 9, 10]]);
  assert.deepEqual(
    parts.map((part) => part.partNumber),
    [1, 2, 3, 4, 5, 6, 7, 8, 9, 10],
  );
  assert.deepEqual(
    parts.map((part) => part.etag),
    ['e1', 'e2', 'e3', 'e4', 'e5', 'e6', 'e7', 'e8', 'e9', 'e10'],
  );
  assert.ok(parts.every((part) => part.sizeBytes === 10));
  assert.equal(partNumbers.length, 10);
});

test('uploadFileMultipart merges server and local checkpoint parts to resume', async () => {
  const storage = new MemoryStorage();
  const file = makeFile(40);
  saveMultipartCheckpoint(storage, {
    uploadId: 'up_resume',
    sha256: 'sha_resume',
    sizeBytes: 40,
    partSizeBytes: 10,
    totalParts: 4,
    uploadedParts: [
      { partNumber: 1, etag: 'local-1', sizeBytes: 10 },
      { partNumber: 2, etag: 'cp-2', sizeBytes: 10 },
    ],
    updatedAtUnix: 1,
  });

  const signBatches: number[][] = [];
  const uploadedPartNumbers: number[] = [];
  const parts = await uploadFileMultipart({
    file,
    videoId: 'vod_1',
    uploadId: 'up_resume',
    partSizeBytes: 10,
    totalParts: 4,
    sha256: 'sha_resume',
    storage,
    concurrency: 2,
    maxRetries: 0,
    initialUploadedParts: [
      { partNumber: 1, etag: 'server-1', sizeBytes: 10 },
      { partNumber: 3, etag: 'server-3', sizeBytes: 10 },
    ],
    signParts: async (numbers) => {
      signBatches.push([...numbers]);
      return makeSignedParts(numbers);
    },
    uploadPart: async (part) => {
      uploadedPartNumbers.push(part.partNumber);
      return { etag: `"uploaded-${part.partNumber}"` };
    },
  });

  assert.deepEqual(signBatches, [[4]]);
  assert.deepEqual(uploadedPartNumbers, [4]);
  assert.deepEqual(
    parts.map((part) => ({ partNumber: part.partNumber, etag: part.etag })),
    [
      { partNumber: 1, etag: 'server-1' },
      { partNumber: 2, etag: 'cp-2' },
      { partNumber: 3, etag: 'server-3' },
      { partNumber: 4, etag: 'uploaded-4' },
    ],
  );
  assert.equal(readMultipartCheckpoint(storage, 'sha_resume', 40), null);
});

test('uploadFileMultipart signs only missing parts in batches of at most signBatchSize', async () => {
  const file = makeFile(400);
  const signBatches: number[][] = [];
  const uploadedPartNumbers: number[] = [];

  const parts = await uploadFileMultipart({
    file,
    videoId: 'vod_1',
    uploadId: 'up_batch',
    partSizeBytes: 10,
    totalParts: 40,
    concurrency: 8,
    signBatchSize: 16,
    maxRetries: 0,
    storage: null,
    initialUploadedParts: [{ partNumber: 1, etag: 'server-1', sizeBytes: 10 }],
    signParts: async (numbers) => {
      signBatches.push([...numbers]);
      return makeSignedParts(numbers);
    },
    uploadPart: async (part) => {
      uploadedPartNumbers.push(part.partNumber);
      return { etag: `e${part.partNumber}` };
    },
  });

  assert.deepEqual(
    signBatches.map((batch) => batch.length),
    [16, 16, 7],
  );
  assert.ok(signBatches.every((batch) => batch.length <= 16));
  assert.deepEqual(
    signBatches.flat(),
    Array.from({ length: 39 }, (_, index) => index + 2),
  );
  assert.equal(uploadedPartNumbers.length, 39);
  assert.equal(parts.length, 40);
  assert.deepEqual(
    parts.map((part) => part.partNumber),
    Array.from({ length: 40 }, (_, index) => index + 1),
  );
  assert.equal(parts[0]?.etag, 'server-1');
});

test('uploadFileMultipart retries a failed part with exponential backoff', async () => {
  const file = makeFile(20);
  const delays: number[] = [];
  const attempts = new Map<number, number>();

  const parts = await uploadFileMultipart({
    file,
    videoId: 'vod_1',
    uploadId: 'up_retry_ok',
    partSizeBytes: 10,
    totalParts: 2,
    concurrency: 1,
    maxRetries: 3,
    retryBaseDelayMs: 25,
    storage: null,
    signParts: async (numbers) => makeSignedParts(numbers),
    sleep: async (ms) => {
      delays.push(ms);
    },
    uploadPart: async (part) => {
      const attempt = (attempts.get(part.partNumber) ?? 0) + 1;
      attempts.set(part.partNumber, attempt);
      if (part.partNumber === 2 && attempt <= 2) {
        throw new Error('transient network error');
      }
      return { etag: `e${part.partNumber}` };
    },
  });

  assert.equal(attempts.get(1), 1);
  assert.equal(attempts.get(2), 3);
  assert.deepEqual(delays, [25, 50]);
  assert.deepEqual(
    parts.map((part) => part.etag),
    ['e1', 'e2'],
  );
});

test('uploadFileMultipart fails after maxRetries and resumes from the persisted checkpoint', async () => {
  const storage = new MemoryStorage();
  const file = makeFile(30);
  const delays: number[] = [];
  let failedPartAttempts = 0;

  await assert.rejects(
    () =>
      uploadFileMultipart({
        file,
        videoId: 'vod_1',
        uploadId: 'up_fail_resume',
        partSizeBytes: 10,
        totalParts: 3,
        sha256: 'sha_fail_resume',
        storage,
        concurrency: 1,
        maxRetries: 2,
        retryBaseDelayMs: 10,
        signParts: async (numbers) => makeSignedParts(numbers),
        sleep: async (ms) => {
          delays.push(ms);
        },
        uploadPart: async (part) => {
          if (part.partNumber === 2) {
            failedPartAttempts += 1;
            throw new Error('disk full');
          }
          return { etag: `e${part.partNumber}` };
        },
      }),
    /disk full/,
  );

  assert.equal(failedPartAttempts, 3);
  assert.deepEqual(delays, [10, 20]);
  const checkpoint = readMultipartCheckpoint(storage, 'sha_fail_resume', 30);
  assert.equal(checkpoint?.uploadId, 'up_fail_resume');
  assert.deepEqual(
    checkpoint?.uploadedParts.map((part) => part.partNumber),
    [1],
  );

  const resumeBatches: number[][] = [];
  const parts = await uploadFileMultipart({
    file,
    videoId: 'vod_1',
    uploadId: 'up_fail_resume',
    partSizeBytes: 10,
    totalParts: 3,
    sha256: 'sha_fail_resume',
    storage,
    concurrency: 1,
    maxRetries: 0,
    signParts: async (numbers) => {
      resumeBatches.push([...numbers]);
      return makeSignedParts(numbers);
    },
    uploadPart: async (part) => ({ etag: `e${part.partNumber}` }),
  });

  assert.deepEqual(resumeBatches, [[2, 3]]);
  assert.deepEqual(
    parts.map((part) => part.etag),
    ['e1', 'e2', 'e3'],
  );
  assert.equal(readMultipartCheckpoint(storage, 'sha_fail_resume', 30), null);
});

test('uploadFileMultipart aborts in-flight parts immediately without retrying', async () => {
  const file = makeFile(20);
  const controller = new AbortController();
  let uploadSignal: AbortSignal | undefined;
  let sleepCalls = 0;
  let startedResolve: () => void = () => {};
  const started = new Promise<void>((resolve) => {
    startedResolve = resolve;
  });

  const pending = uploadFileMultipart({
    file,
    videoId: 'vod_1',
    uploadId: 'up_abort',
    partSizeBytes: 10,
    totalParts: 2,
    concurrency: 2,
    maxRetries: 3,
    storage: null,
    signal: controller.signal,
    signParts: async (numbers) => makeSignedParts(numbers),
    sleep: async () => {
      sleepCalls += 1;
    },
    uploadPart: (_part, _blob, uploadOptions) => {
      uploadSignal = uploadOptions.signal;
      startedResolve();
      return new Promise((_resolve, reject) => {
        const onAbort = (): void => {
          const error = new Error('aborted');
          error.name = 'AbortError';
          reject(error);
        };
        if (uploadOptions.signal?.aborted) {
          onAbort();
        } else {
          uploadOptions.signal?.addEventListener('abort', onAbort, { once: true });
        }
      });
    },
  });

  await started;
  controller.abort();
  await assert.rejects(
    pending,
    (error: unknown) => {
      assert.equal((error as Error).name, 'AbortError');
      return true;
    },
  );
  assert.equal(uploadSignal?.aborted, true);
  assert.equal(sleepCalls, 0);
});

test('uploadFileMultipart skips signing and upload when signal is already aborted', async () => {
  const controller = new AbortController();
  controller.abort();
  let signCalls = 0;
  let uploadCalls = 0;

  await assert.rejects(
    () =>
      uploadFileMultipart({
        file: makeFile(20),
        videoId: 'vod_1',
        uploadId: 'up_preabort',
        partSizeBytes: 10,
        totalParts: 2,
        storage: null,
        signal: controller.signal,
        signParts: async (numbers) => {
          signCalls += 1;
          return makeSignedParts(numbers);
        },
        uploadPart: async () => {
          uploadCalls += 1;
          return { etag: 'e' };
        },
      }),
    (error: unknown) => {
      assert.equal((error as Error).name, 'AbortError');
      return true;
    },
  );
  assert.equal(signCalls, 0);
  assert.equal(uploadCalls, 0);
});

test('uploadFileMultipart aggregates uploaded bytes monotonically and computes speed', async () => {
  const file = makeFile(200);
  let currentTime = 0;
  const snapshots: MultipartProgressSnapshot[] = [];

  const parts = await uploadFileMultipart({
    file,
    videoId: 'vod_1',
    uploadId: 'up_progress',
    partSizeBytes: 100,
    totalParts: 2,
    concurrency: 1,
    maxRetries: 0,
    storage: null,
    now: () => currentTime,
    signParts: async (numbers) => makeSignedParts(numbers),
    uploadPart: async (part, _blob, uploadOptions) => {
      if (part.partNumber === 1) {
        currentTime = 1000;
        uploadOptions.onProgress?.(50);
        uploadOptions.onProgress?.(100);
      } else {
        currentTime = 3000;
        uploadOptions.onProgress?.(50);
        uploadOptions.onProgress?.(100);
      }
      return { etag: `e${part.partNumber}` };
    },
    onProgress: (snapshot) => {
      snapshots.push({ ...snapshot });
    },
  });

  assert.equal(parts.length, 2);
  assert.ok(
    snapshots.some(
      (snapshot) =>
        snapshot.uploadedBytes === 50 &&
        snapshot.completedParts === 0 &&
        snapshot.speedBytesPerSec === 50,
    ),
  );
  assert.ok(
    snapshots.some(
      (snapshot) => snapshot.uploadedBytes === 150 && snapshot.completedParts === 1,
    ),
  );
  for (let index = 1; index < snapshots.length; index += 1) {
    assert.ok(
      (snapshots[index]?.uploadedBytes ?? 0) >= (snapshots[index - 1]?.uploadedBytes ?? 0),
    );
  }
  const last = snapshots[snapshots.length - 1];
  assert.deepEqual(
    {
      uploadedBytes: last?.uploadedBytes,
      totalBytes: last?.totalBytes,
      percent: last?.percent,
      completedParts: last?.completedParts,
      totalParts: last?.totalParts,
      speedBytesPerSec: last?.speedBytesPerSec,
    },
    {
      uploadedBytes: 200,
      totalBytes: 200,
      percent: 100,
      completedParts: 2,
      totalParts: 2,
      speedBytesPerSec: Math.round((200 * 1000) / 3000),
    },
  );
});
