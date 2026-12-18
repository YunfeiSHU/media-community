/**
 * Browser S3/MinIO multipart upload scheduler.
 *
 * Pure scheduler module: it does not require DOM globals at import time and
 * accepts injectable `uploadPart`, `sleep`, `now` and `storage` hooks so the
 * concurrency window, retry backoff, checkpoint resume and progress accounting
 * can be covered by fast `node --test` unit tests.
 */

import type { SignedUploadPart, UploadedPart } from './types.ts';
import { normalizePartEtag, putFileToPresignedUrl } from './minioUpload.ts';

export { normalizePartEtag };

export interface MultipartStorageLike {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
  removeItem?(key: string): void;
}

export interface MultipartCheckpoint {
  uploadId: string;
  sha256: string;
  sizeBytes: number;
  partSizeBytes: number;
  totalParts: number;
  uploadedParts: UploadedPart[];
  updatedAtUnix: number;
}

export interface MultipartProgressSnapshot {
  uploadedBytes: number;
  totalBytes: number;
  percent: number;
  completedParts: number;
  totalParts: number;
  speedBytesPerSec: number;
}

export type MultipartSignPartsFn = (partNumbers: number[]) => Promise<SignedUploadPart[]>;

export type MultipartUploadPartFn = (
  part: SignedUploadPart,
  blob: Blob,
  options: { signal?: AbortSignal; onProgress?: (percent: number) => void },
) => Promise<{ etag?: string } | void>;

export type MultipartSleepFn = (ms: number, signal?: AbortSignal) => Promise<void>;

export interface UploadFileMultipartOptions {
  file: Blob;
  videoId: string;
  uploadId: string;
  partSizeBytes: number;
  totalParts: number;
  initialUploadedParts?: readonly UploadedPart[];
  sha256?: string;
  concurrency?: number;
  signBatchSize?: number;
  maxRetries?: number;
  retryBaseDelayMs?: number;
  signal?: AbortSignal;
  signParts: MultipartSignPartsFn;
  uploadPart?: MultipartUploadPartFn;
  onProgress?: (snapshot: MultipartProgressSnapshot) => void;
  storage?: MultipartStorageLike | null;
  sleep?: MultipartSleepFn;
  now?: () => number;
}

const CHECKPOINT_KEY_PREFIX = 'portal.multipartUpload.v1';

function isFiniteNumber(value: unknown): value is number {
  return typeof value === 'number' && Number.isFinite(value);
}

function toInteger(value: unknown, fallback = 0): number {
  if (isFiniteNumber(value)) {
    return Math.trunc(value);
  }
  if (typeof value === 'string' && value.trim() !== '') {
    const parsed = Number(value);
    return Number.isFinite(parsed) ? Math.trunc(parsed) : fallback;
  }
  return fallback;
}

function defaultCheckpointStorage(): MultipartStorageLike | null {
  try {
    const scope = globalThis as unknown as { localStorage?: MultipartStorageLike };
    return scope.localStorage ?? null;
  } catch {
    return null;
  }
}

function createAbortError(): Error {
  const error = new Error('分片上传已取消');
  error.name = 'AbortError';
  return error;
}

function isAbortError(error: unknown): boolean {
  return (
    typeof error === 'object' &&
    error !== null &&
    (error as { name?: unknown }).name === 'AbortError'
  );
}

function defaultSleep(ms: number, signal?: AbortSignal): Promise<void> {
  const delay = Math.max(0, ms);
  if (delay === 0) {
    return Promise.resolve();
  }
  return new Promise((resolve) => {
    if (signal?.aborted) {
      resolve();
      return;
    }
    let timer: ReturnType<typeof globalThis.setTimeout> | null = null;
    function finish(): void {
      if (timer !== null) {
        globalThis.clearTimeout(timer);
        timer = null;
      }
      signal?.removeEventListener('abort', onAbort);
      resolve();
    }
    function onAbort(): void {
      finish();
    }
    timer = globalThis.setTimeout(finish, delay);
    signal?.addEventListener('abort', onAbort, { once: true });
  });
}

export function multipartCheckpointKey(sha256: string, sizeBytes: number): string {
  return `${CHECKPOINT_KEY_PREFIX}:${sha256.trim()}:${sizeBytes}`;
}

function normalizeCheckpointParts(rawParts: unknown): UploadedPart[] {
  if (!Array.isArray(rawParts)) {
    return [];
  }
  const parts: UploadedPart[] = [];
  for (const item of rawParts) {
    if (!item || typeof item !== 'object') {
      continue;
    }
    const raw = item as {
      partNumber?: unknown;
      part_number?: unknown;
      etag?: unknown;
      sizeBytes?: unknown;
      size_bytes?: unknown;
    };
    const partNumber = toInteger(raw.partNumber ?? raw.part_number, 0);
    if (partNumber < 1) {
      continue;
    }
    const sizeBytes = Math.max(0, toInteger(raw.sizeBytes ?? raw.size_bytes, 0));
    parts.push({
      partNumber,
      etag: normalizePartEtag(typeof raw.etag === 'string' ? raw.etag : ''),
      sizeBytes,
    });
  }
  return parts.sort((left, right) => left.partNumber - right.partNumber);
}

export function readMultipartCheckpoint(
  storage: MultipartStorageLike | null | undefined,
  sha256: string,
  sizeBytes: number,
): MultipartCheckpoint | null {
  if (!storage) {
    return null;
  }
  const sha = sha256.trim();
  if (sha === '') {
    return null;
  }
  let parsed: unknown;
  try {
    const raw = storage.getItem(multipartCheckpointKey(sha, sizeBytes));
    if (!raw) {
      return null;
    }
    parsed = JSON.parse(raw);
  } catch {
    return null;
  }
  if (!parsed || typeof parsed !== 'object') {
    return null;
  }
  const record = parsed as Partial<MultipartCheckpoint>;
  const uploadId = typeof record.uploadId === 'string' ? record.uploadId.trim() : '';
  const partSizeBytes = toInteger(record.partSizeBytes, 0);
  const totalParts = toInteger(record.totalParts, 0);
  if (uploadId === '' || partSizeBytes <= 0 || totalParts <= 0) {
    return null;
  }
  if (typeof record.sha256 === 'string' && record.sha256.trim() !== sha) {
    return null;
  }
  if (isFiniteNumber(record.sizeBytes) && record.sizeBytes !== sizeBytes) {
    return null;
  }
  return {
    uploadId,
    sha256: sha,
    sizeBytes,
    partSizeBytes,
    totalParts,
    uploadedParts: normalizeCheckpointParts(record.uploadedParts),
    updatedAtUnix: isFiniteNumber(record.updatedAtUnix)
      ? Math.trunc(record.updatedAtUnix)
      : 0,
  };
}

export function saveMultipartCheckpoint(
  storage: MultipartStorageLike | null | undefined,
  checkpoint: MultipartCheckpoint,
): void {
  if (!storage) {
    return;
  }
  const sha = checkpoint.sha256.trim();
  if (sha === '') {
    return;
  }
  try {
    storage.setItem(
      multipartCheckpointKey(sha, checkpoint.sizeBytes),
      JSON.stringify({
        ...checkpoint,
        sha256: sha,
        uploadedParts: [...checkpoint.uploadedParts]
          .map((part) => ({
            partNumber: toInteger(part.partNumber, 0),
            etag: normalizePartEtag(part.etag),
            sizeBytes: Math.max(0, toInteger(part.sizeBytes, 0)),
          }))
          .filter((part) => part.partNumber >= 1)
          .sort((left, right) => left.partNumber - right.partNumber),
      }),
    );
  } catch {
    // Storage quota / private mode errors are non-fatal.
  }
}

export function clearMultipartCheckpoint(
  storage: MultipartStorageLike | null | undefined,
  sha256: string,
  sizeBytes: number,
): void {
  if (!storage) {
    return;
  }
  const sha = sha256.trim();
  if (sha === '') {
    return;
  }
  try {
    const key = multipartCheckpointKey(sha, sizeBytes);
    if (typeof storage.removeItem === 'function') {
      storage.removeItem(key);
    } else {
      storage.setItem(key, '');
    }
  } catch {
    // Ignore storage cleanup errors.
  }
}

/** Slices a 1-based part from a file, clamping out-of-range requests to an empty blob. */
export function sliceFileForPart(
  file: Blob,
  partNumber: number,
  partSizeBytes: number,
): Blob {
  if (!Number.isFinite(partNumber) || !Number.isFinite(partSizeBytes)) {
    return file.slice(0, 0);
  }
  const number = Math.floor(partNumber);
  const size = Math.floor(partSizeBytes);
  if (number < 1 || size <= 0) {
    return file.slice(0, 0);
  }
  const start = (number - 1) * size;
  if (start >= file.size) {
    return file.slice(file.size, file.size);
  }
  return file.slice(start, Math.min(file.size, start + size));
}

function expectedPartBytes(fileSize: number, partNumber: number, partSizeBytes: number): number {
  if (!Number.isFinite(fileSize) || fileSize <= 0 || partSizeBytes <= 0 || partNumber < 1) {
    return 0;
  }
  const start = (partNumber - 1) * partSizeBytes;
  if (start >= fileSize) {
    return 0;
  }
  return Math.min(fileSize, start + partSizeBytes) - start;
}

function mergeUploadedPart(
  target: Map<number, UploadedPart>,
  part: UploadedPart,
  totalParts: number,
  fileSize: number,
  partSizeBytes: number,
  authoritative: boolean,
): void {
  const partNumber = toInteger(part.partNumber, 0);
  if (partNumber < 1 || partNumber > totalParts) {
    return;
  }
  const geometrySize = expectedPartBytes(fileSize, partNumber, partSizeBytes);
  const hintedSize = Math.max(0, toInteger(part.sizeBytes, 0));
  const sizeBytes = geometrySize > 0 ? geometrySize : hintedSize;
  const etag = normalizePartEtag(part.etag);
  const existing = target.get(partNumber);
  const resolvedEtag = etag !== '' ? etag : existing?.etag ?? '';
  if (existing && !authoritative && resolvedEtag === '') {
    return;
  }
  target.set(partNumber, { partNumber, etag: resolvedEtag, sizeBytes });
}

function sortedParts(parts: Map<number, UploadedPart>): UploadedPart[] {
  return [...parts.values()].sort((left, right) => left.partNumber - right.partNumber);
}

async function runPool(
  items: readonly number[],
  concurrency: number,
  worker: (item: number) => Promise<void>,
  signal: AbortSignal,
  onFatal: () => void,
): Promise<void> {
  let cursor = 0;
  let hasError = false;
  let firstError: unknown = null;
  const runnerCount = Math.min(concurrency, items.length);
  const runners: Promise<void>[] = [];
  for (let index = 0; index < runnerCount; index += 1) {
    runners.push(
      (async () => {
        while (true) {
          if (hasError) {
            return;
          }
          if (signal.aborted) {
            hasError = true;
            firstError = createAbortError();
            return;
          }
          const itemIndex = cursor;
          cursor += 1;
          if (itemIndex >= items.length) {
            return;
          }
          const item = items[itemIndex];
          if (item === undefined) {
            return;
          }
          try {
            await worker(item);
          } catch (error) {
            if (!hasError) {
              hasError = true;
              firstError = error;
              onFatal();
            }
            return;
          }
        }
      })(),
    );
  }
  await Promise.all(runners);
  if (hasError) {
    throw firstError;
  }
}

export async function uploadFileMultipart(
  options: UploadFileMultipartOptions,
): Promise<UploadedPart[]> {
  const {
    file,
    videoId,
    uploadId,
    partSizeBytes,
    totalParts,
    initialUploadedParts = [],
    sha256 = '',
    concurrency = 4,
    signBatchSize = 16,
    maxRetries = 3,
    retryBaseDelayMs = 400,
    signal: externalSignal,
    signParts,
    onProgress,
    sleep,
    now = () => Date.now(),
  } = options;

  if (!Number.isFinite(partSizeBytes) || partSizeBytes <= 0) {
    throw new Error('分片大小必须大于 0');
  }
  if (!Number.isFinite(totalParts) || totalParts < 1) {
    throw new Error('分片总数必须大于 0');
  }
  if (videoId.trim() === '' || uploadId.trim() === '') {
    throw new Error('缺少 videoId 或 uploadId');
  }

  const partSize = Math.floor(partSizeBytes);
  const total = Math.floor(totalParts);
  const maxConcurrency = Number.isFinite(concurrency)
    ? Math.max(1, Math.floor(concurrency))
    : 4;
  const batchSize = Number.isFinite(signBatchSize)
    ? Math.max(1, Math.floor(signBatchSize))
    : 16;
  const retries = Math.max(0, toInteger(maxRetries, 3));
  const retryBase = Math.max(
    0,
    Number.isFinite(retryBaseDelayMs) ? retryBaseDelayMs : 400,
  );
  const storage =
    options.storage === undefined ? defaultCheckpointStorage() : options.storage;
  const sleepImpl: MultipartSleepFn = sleep ?? defaultSleep;
  const uploadPartImpl: MultipartUploadPartFn =
    options.uploadPart ??
    ((part, blob, uploadOptions) =>
      putFileToPresignedUrl(part.uploadUrl, blob, {
        signal: uploadOptions.signal,
        onProgress: uploadOptions.onProgress,
      }));
  const sha = sha256.trim();

  const internalController = new AbortController();
  const onExternalAbort = (): void => internalController.abort();
  if (externalSignal) {
    if (externalSignal.aborted) {
      internalController.abort();
    } else {
      externalSignal.addEventListener('abort', onExternalAbort, { once: true });
    }
  }
  const effectiveSignal = internalController.signal;

  try {
    if (effectiveSignal.aborted) {
      throw createAbortError();
    }

    const completedMap = new Map<number, UploadedPart>();
    if (storage && sha !== '') {
      const checkpoint = readMultipartCheckpoint(storage, sha, file.size);
      if (
        checkpoint &&
        checkpoint.uploadId === uploadId &&
        checkpoint.partSizeBytes === partSize &&
        checkpoint.totalParts === total
      ) {
        for (const part of checkpoint.uploadedParts) {
          mergeUploadedPart(completedMap, part, total, file.size, partSize, false);
        }
      }
    }
    for (const part of initialUploadedParts) {
      mergeUploadedPart(completedMap, part, total, file.size, partSize, true);
    }

    const totalBytes = Math.max(0, file.size);
    let completedBytes = 0;
    for (const part of completedMap.values()) {
      completedBytes += part.sizeBytes;
    }
    const startCompletedBytes = completedBytes;
    const startTime = now();
    const transferredByPart = new Map<number, number>();
    let lastReportedUploadedBytes = 0;

    const emitProgress = (): void => {
      if (!onProgress) {
        return;
      }
      let activeBytes = 0;
      for (const [partNumber, bytes] of transferredByPart) {
        if (completedMap.has(partNumber)) {
          continue;
        }
        const expected = expectedPartBytes(file.size, partNumber, partSize);
        activeBytes += Math.min(Math.max(0, bytes), expected);
      }
      const candidate = Math.min(totalBytes, completedBytes + activeBytes);
      const uploadedBytes = Math.max(lastReportedUploadedBytes, candidate);
      lastReportedUploadedBytes = uploadedBytes;
      const percent =
        totalBytes > 0
          ? Math.min(100, Math.max(0, (uploadedBytes / totalBytes) * 100))
          : uploadedBytes > 0
            ? 100
            : 0;
      const elapsedMs = now() - startTime;
      const sessionBytes = Math.max(0, uploadedBytes - startCompletedBytes);
      const speedBytesPerSec =
        elapsedMs > 0 ? Math.round((sessionBytes * 1000) / elapsedMs) : 0;
      onProgress({
        uploadedBytes,
        totalBytes,
        percent,
        completedParts: completedMap.size,
        totalParts: total,
        speedBytesPerSec,
      });
    };

    const persistCheckpoint = (): void => {
      if (!storage || sha === '') {
        return;
      }
      saveMultipartCheckpoint(storage, {
        uploadId,
        sha256: sha,
        sizeBytes: file.size,
        partSizeBytes: partSize,
        totalParts: total,
        uploadedParts: sortedParts(completedMap),
        updatedAtUnix: Math.floor(now() / 1000),
      });
    };

    const finishSuccess = (): UploadedPart[] => {
      if (storage && sha !== '') {
        clearMultipartCheckpoint(storage, sha, file.size);
      }
      return sortedParts(completedMap);
    };

    const pending: number[] = [];
    for (let partNumber = 1; partNumber <= total; partNumber += 1) {
      if (!completedMap.has(partNumber)) {
        pending.push(partNumber);
      }
    }

    if (completedMap.size > 0) {
      persistCheckpoint();
    }
    emitProgress();

    if (pending.length === 0) {
      return finishSuccess();
    }

    const uploadSinglePart = async (
      signed: SignedUploadPart,
      partNumber: number,
    ): Promise<string> => {
      const blob = sliceFileForPart(file, partNumber, partSize);
      const expectedSize = expectedPartBytes(file.size, partNumber, partSize);
      let attempt = 0;
      while (true) {
        if (effectiveSignal.aborted) {
          throw createAbortError();
        }
        try {
          const result = await uploadPartImpl(signed, blob, {
            signal: effectiveSignal,
            onProgress: (percent) => {
              if (!Number.isFinite(percent)) {
                return;
              }
              const clamped = Math.max(0, Math.min(100, percent));
              const transferred = Math.floor((expectedSize * clamped) / 100);
              const previous = transferredByPart.get(partNumber) ?? 0;
              if (transferred > previous) {
                transferredByPart.set(partNumber, transferred);
                emitProgress();
              }
            },
          });
          if (effectiveSignal.aborted) {
            throw createAbortError();
          }
          return normalizePartEtag(
            result && typeof result === 'object' ? result.etag ?? '' : '',
          );
        } catch (error) {
          if (effectiveSignal.aborted || isAbortError(error)) {
            throw createAbortError();
          }
          if (attempt >= retries) {
            throw error instanceof Error ? error : new Error(String(error));
          }
          const delay = retryBase * 2 ** attempt;
          attempt += 1;
          await sleepImpl(delay, effectiveSignal);
          if (effectiveSignal.aborted) {
            throw createAbortError();
          }
        }
      }
    };

    for (let offset = 0; offset < pending.length; offset += batchSize) {
      if (effectiveSignal.aborted) {
        throw createAbortError();
      }
      const batchPartNumbers = pending.slice(offset, offset + batchSize);
      const signedList = await signParts(batchPartNumbers);
      if (effectiveSignal.aborted) {
        throw createAbortError();
      }
      const signedMap = new Map<number, SignedUploadPart>();
      for (const part of signedList ?? []) {
        if (!part || typeof part !== 'object') {
          continue;
        }
        const partNumber = toInteger(part.partNumber, 0);
        const uploadUrl = typeof part.uploadUrl === 'string' ? part.uploadUrl.trim() : '';
        if (partNumber < 1 || uploadUrl === '') {
          continue;
        }
        signedMap.set(partNumber, {
          partNumber,
          uploadUrl,
          expiresAtUnix: isFiniteNumber(part.expiresAtUnix)
            ? Math.trunc(part.expiresAtUnix)
            : 0,
        });
      }
      const missingPart = batchPartNumbers.find((partNumber) => !signedMap.has(partNumber));
      if (missingPart !== undefined) {
        throw new Error(`BFF 未返回分片 ${missingPart} 的预签名 URL`);
      }

      await runPool(
        batchPartNumbers,
        maxConcurrency,
        async (partNumber) => {
          const signed = signedMap.get(partNumber);
          if (!signed) {
            throw new Error(`缺少分片 ${partNumber} 的预签名 URL`);
          }
          const etag = await uploadSinglePart(signed, partNumber);
          const expectedSize = expectedPartBytes(file.size, partNumber, partSize);
          completedMap.set(partNumber, {
            partNumber,
            etag,
            sizeBytes: expectedSize,
          });
          transferredByPart.delete(partNumber);
          completedBytes += expectedSize;
          persistCheckpoint();
          emitProgress();
        },
        effectiveSignal,
        () => internalController.abort(),
      );
    }

    return finishSuccess();
  } finally {
    if (externalSignal) {
      externalSignal.removeEventListener('abort', onExternalAbort);
    }
  }
}
