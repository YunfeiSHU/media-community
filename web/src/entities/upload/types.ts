export type VideoStatus =
  | 'DRAFT'
  | 'TRANSCODING'
  | 'READY'
  | 'PUBLISHED'
  | 'OFFLINE'
  | 'FAILED';

export interface UploadPart {
  partNumber: number;
  size: number;
  etag: string;
}

/** 初始化 / 查询进度 / 上传分片三类接口共用的完整快照。 */
export interface UploadSession {
  videoId: number;
  uploadId: string;
  objectKey: string;
  ext: string;
  fileSize: number;
  partSize: number;
  totalParts: number;
  uploadedParts: UploadPart[];
  uploadedBytes: number;
  uploadedCount: number;
  completed: boolean;
}

export interface TranscodeInfo {
  videoId: number;
  taskId: number;
  status: 'PENDING' | 'RUNNING' | 'SUCCESS' | 'FAILED' | string;
  progress: number;
  profiles: string[];
  message: string;
}

export interface PresignedPartURL {
  partNumber: number;
  url: string;
}

export interface PresignPartsResult {
  videoId: number;
  uploadId: string;
  expiresInSec: number;
  parts: PresignedPartURL[];
}

export interface UploadedImage {
  url: string;
  width: number;
  height: number;
  sizeBytes: number;
  variants: Record<string, string>;
}

export interface PersistedUpload {
  videoId: number;
  uploadId: string;
  fileName: string;
  fileSize: number;
  /**
   * 文件的 `lastModified`（毫秒）。续传时和 size 一起校验，防止用户选了
   * 「同名、同大小、内容不同」的文件，把旧分片和新文件混在一起。
   * 旧版本写入的记录可能没有这个字段，读的时候按可选处理。
   */
  fileModifiedAt?: number;
}
