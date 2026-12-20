import type { VideoStatus } from '../lib/types.ts';

export interface UploadPipelineStepDefinition {
  id: 1 | 2 | 3 | 4;
  title: string;
  start: number;
  end: number;
}

export const TRANSCODING_STATUS_HINT =
  '后端正在执行转码、切片与产物上传（请勿重复点击提交）';

/**
 * Build the 4-step Temporal DAG pipeline display model. The third step title
 * reflects whether Shaka Packager encrypts with CBCS (DRM) or emits dual
 * plaintext CMAF manifests.
 */
export function buildUploadPipelineSteps(enableDrm: boolean): UploadPipelineStepDefinition[] {
  return [
    { id: 1, title: '分片直传 MinIO', start: 0, end: 20 },
    { id: 2, title: 'FFmpeg 多码率转码', start: 20, end: 65 },
    {
      id: 3,
      title: enableDrm ? 'Shaka CBCS 加密切片与上传' : 'Shaka CMAF 双清单切片与上传',
      start: 65,
      end: 88,
    },
    { id: 4, title: '内容安全审核与上架', start: 88, end: 100 },
  ];
}

/**
 * Map backend video status to pipeline percentage. TRANSCODING maps to 50
 * (inside step 2's 20..65 range) so the UI never claims FFmpeg finished and
 * step 3 is active while encoding is still running.
 */
export function statusToPipelinePercent(status: VideoStatus): number {
  switch (status) {
    case 'uploading':
      return 20;
    case 'transcoding':
      return 50;
    case 'auditing':
      return 88;
    case 'ready':
    case 'failed':
    case 'blocked':
      return 100;
    default:
      return 35;
  }
}
