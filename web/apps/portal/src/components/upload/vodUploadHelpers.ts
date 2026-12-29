import type { UploadedPart, UploadSession, VodUploadMode } from '../../lib/types.ts';
import { api } from '../../lib/api.ts';
import { normalizeSignVodUploadParts } from '../../lib/adapters.ts';
import { putFileToPresignedUrl } from '../../lib/minioUpload.ts';
import { uploadFileMultipart } from '../../lib/multipartUpload.ts';
import type { UploadPipelineStepDefinition } from '../../utils/uploadPipelineSteps.ts';
import type { UploadPhase } from './VodUploadFormPanels.tsx';

export const SAMPLE_SOURCE = {
  title: '星际纪元：第04集 视界边缘 (4K HDR)',
  filename: 'interstellar_ep04_4k_hdr.mp4',
  sizeBytes: 2_684_354_560,
  seedText: 'streaming-demo-sample-interstellar-ep04-4k-hdr',
};

export function computePipelinePercent(
  uploadPhase: UploadPhase,
  uploadProgress: number,
  pipelineProgress: number,
): number {
  if (uploadPhase === 'done') return 100;
  if (uploadPhase === 'pipeline') return Math.round(pipelineProgress);
  if (uploadPhase === 'uploading') {
    return Math.max(1, Math.min(20, Math.round(uploadProgress * 0.2)));
  }
  if (uploadPhase === 'requesting' || uploadPhase === 'completing') return 1;
  if (uploadPhase === 'error') return Math.round(pipelineProgress);
  return 0;
}

export function resolvePipelineStepStatus(
  uploadPhase: UploadPhase,
  pipelinePercent: number,
  index: number,
  step: UploadPipelineStepDefinition,
): 'done' | 'active' | 'pending' {
  if (uploadPhase === 'done' || pipelinePercent >= step.end) return 'done';
  if (uploadPhase === 'idle' || uploadPhase === 'error') return 'pending';
  if (uploadPhase === 'pipeline') return pipelinePercent >= step.start ? 'active' : 'pending';
  if (uploadPhase === 'uploading' || uploadPhase === 'requesting') {
    return index === 0 ? 'active' : 'pending';
  }
  if (uploadPhase === 'completing') return index <= 1 ? 'active' : 'pending';
  return 'pending';
}

export function resolvePipelineStepSubtext(
  uploadPhase: UploadPhase,
  uploadMode: VodUploadMode | null,
  uploadProgress: number,
  pipelinePercent: number,
  index: number,
  status: 'done' | 'active' | 'pending',
): string {
  if (status === 'done') return '已完成';
  if (status === 'pending') return '等待中';
  if (index === 0 && uploadPhase === 'uploading') {
    return uploadMode === 'multipart'
      ? `分片直传中 ${Math.round(uploadProgress)}%`
      : `MinIO 直传中 ${Math.round(uploadProgress)}%`;
  }
  if (index === 0 && uploadPhase === 'requesting') return '申请上传凭证…';
  if (uploadPhase === 'pipeline' && index === 1) return `进行中 ${pipelinePercent}%`;
  return '进行中';
}

export function resolveSubmitLabel(
  busy: boolean,
  uploadPhase: UploadPhase,
  uploadMode: VodUploadMode | null,
  uploadProgress: number,
  pipelinePercent: number,
): string {
  if (!busy) return '提交并开始转码';
  if (uploadPhase === 'pipeline') return `流水线执行中 ${pipelinePercent}%`;
  if (uploadPhase === 'uploading') {
    return uploadMode === 'multipart'
      ? `分片直传中 ${Math.round(uploadProgress)}%`
      : `MinIO 直传中 ${Math.round(uploadProgress)}%`;
  }
  if (uploadPhase === 'requesting') return '申请上传凭证…';
  return '提交转码…';
}

export function resolveUploadModeLabel(
  uploadMode: VodUploadMode | null,
  resumedUpload: boolean,
): string {
  if (uploadMode === 'multipart') {
    return resumedUpload ? '断点续传' : 'S3 分片并发直传';
  }
  if (uploadMode === 'single') return '单次极速直传';
  return '';
}

export async function executeVodUploadTransfer(params: {
  file: File;
  uploadSession: UploadSession;
  isMultipart: boolean;
  multipartUploadId: string;
  multipartPartSizeBytes: number;
  multipartTotalParts: number;
  digest: string;
  size: number;
  signal: AbortSignal;
  startedAtMs: number;
  onProgress: (update: {
    percent: number;
    uploadedBytes: number;
    totalBytes: number;
    completedParts?: number;
    speedBytesPerSec: number;
  }) => void;
}): Promise<UploadedPart[] | undefined> {
  const {
    file,
    uploadSession,
    isMultipart,
    multipartUploadId,
    multipartPartSizeBytes,
    multipartTotalParts,
    digest,
    size,
    signal,
    startedAtMs,
    onProgress,
  } = params;

  if (isMultipart) {
    return uploadFileMultipart({
      file,
      videoId: uploadSession.videoId,
      uploadId: multipartUploadId,
      partSizeBytes: multipartPartSizeBytes,
      totalParts: multipartTotalParts,
      initialUploadedParts: uploadSession.uploadedParts ?? [],
      sha256: digest,
      signal,
      signParts: async (partNumbers) => {
        const rawParts = await api.signVodUploadParts(
          uploadSession.videoId,
          multipartUploadId,
          partNumbers,
        );
        return normalizeSignVodUploadParts(rawParts);
      },
      onProgress: (snapshot) => {
        onProgress({
          percent: snapshot.percent,
          uploadedBytes: snapshot.uploadedBytes,
          totalBytes: snapshot.totalBytes,
          completedParts: snapshot.completedParts,
          speedBytesPerSec: snapshot.speedBytesPerSec,
        });
      },
    });
  }

  await putFileToPresignedUrl(uploadSession.uploadUrl, file, {
    signal,
    onProgress: (percent) => {
      const loaded = Math.round((size * percent) / 100);
      const elapsedMs = Math.max(1, Date.now() - startedAtMs);
      onProgress({
        percent,
        uploadedBytes: loaded,
        totalBytes: size,
        speedBytesPerSec: Math.round((loaded * 1000) / elapsedMs),
      });
    },
  });
  return undefined;
}
