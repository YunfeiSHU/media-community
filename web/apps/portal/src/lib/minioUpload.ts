/**
 * Browser direct upload to MinIO using an AWS SigV4 presigned PUT URL.
 * Progress is driven by real `xhr.upload.onprogress` events.
 */

export interface PutFileToPresignedUrlOptions {
  onProgress?: (percent: number) => void;
  onRequestCreated?: (xhr: XMLHttpRequest) => void;
  timeoutMs?: number;
  signal?: AbortSignal;
}

/** Normalizes an S3 ETag header / value by trimming whitespace, optional `W/` and quotes. */
export function normalizePartEtag(raw: string | null | undefined): string {
  if (typeof raw !== 'string') {
    return '';
  }
  let value = raw.trim();
  if (value.startsWith('W/') || value.startsWith('w/')) {
    value = value.slice(2).trim();
  }
  if (value.length >= 2 && value.startsWith('"') && value.endsWith('"')) {
    value = value.slice(1, -1);
  }
  return value.trim();
}

export function putFileToPresignedUrl(
  uploadUrl: string,
  file: Blob,
  options: PutFileToPresignedUrlOptions = {},
): Promise<{ etag: string }> {
  return new Promise<{ etag: string }>((resolve, reject) => {
    const url = uploadUrl.trim();
    if (url === '') {
      reject(new Error('缺少 MinIO 预签名 uploadUrl'));
      return;
    }
    if (options.signal?.aborted) {
      reject(new Error('MinIO 直传已取消'));
      return;
    }
    if (typeof XMLHttpRequest === 'undefined') {
      reject(new Error('当前环境不支持 XMLHttpRequest 直传 MinIO'));
      return;
    }
    const xhr = new XMLHttpRequest();
    let settled = false;
    const signal = options.signal;
    const cleanup = (): void => {
      signal?.removeEventListener('abort', onAbort);
    };
    const settleResolve = (value: { etag: string }): void => {
      if (settled) {
        return;
      }
      settled = true;
      cleanup();
      resolve(value);
    };
    const settleReject = (error: Error): void => {
      if (settled) {
        return;
      }
      settled = true;
      cleanup();
      reject(error);
    };
    const onAbort = (): void => {
      try {
        xhr.abort();
      } catch {
        // Ignore abort errors; the promise is settled below regardless.
      }
      settleReject(new Error('MinIO 直传已取消'));
    };
    signal?.addEventListener('abort', onAbort, { once: true });
    options.onRequestCreated?.(xhr);
    try {
      xhr.open('PUT', url, true);
    } catch (error) {
      settleReject(
        new Error(
          `无法发起 MinIO 直传请求：${error instanceof Error ? error.message : String(error)}`,
        ),
      );
      return;
    }
    if (typeof options.timeoutMs === 'number' && options.timeoutMs > 0) {
      xhr.timeout = options.timeoutMs;
    }
    const contentType =
      typeof File !== 'undefined' && file instanceof File && file.type !== ''
        ? file.type
        : 'application/octet-stream';
    try {
      xhr.setRequestHeader('Content-Type', contentType);
    } catch {
      // Some environments disallow setting Content-Type; the presigned URL only
      // signs the host header, so continuing is safe.
    }

    xhr.upload.onprogress = (event: ProgressEvent<EventTarget>) => {
      if (!options.onProgress) {
        return;
      }
      const total = event.lengthComputable && event.total > 0 ? event.total : file.size;
      if (total <= 0) {
        return;
      }
      const percent = Math.max(0, Math.min(100, Math.round((event.loaded / total) * 100)));
      options.onProgress(percent);
    };
    xhr.onload = () => {
      if (xhr.status >= 200 && xhr.status < 300) {
        options.onProgress?.(100);
        let etag = '';
        try {
          etag = normalizePartEtag(xhr.getResponseHeader('ETag'));
        } catch {
          etag = '';
        }
        settleResolve({ etag });
        return;
      }
      const body = (xhr.responseText || '').trim().slice(0, 300);
      settleReject(new Error(`MinIO 直传失败：HTTP ${xhr.status}${body ? ` · ${body}` : ''}`));
    };
    xhr.onerror = () => {
      settleReject(
        new Error(
          'MinIO 直传网络错误或 CORS 被拒绝（请确认 raw-upload 桶允许浏览器来源的 PUT 预检与上传）',
        ),
      );
    };
    xhr.onabort = () => {
      settleReject(new Error('MinIO 直传已取消'));
    };
    xhr.ontimeout = () => {
      settleReject(new Error('MinIO 直传超时'));
    };
    try {
      xhr.send(file);
    } catch (error) {
      settleReject(
        new Error(
          `MinIO 直传发送失败：${error instanceof Error ? error.message : String(error)}`,
        ),
      );
    }
  });
}
