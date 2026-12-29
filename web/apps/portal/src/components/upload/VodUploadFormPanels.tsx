/**
 * Upload dropzone, security configuration form, and Temporal pipeline progress
 * cards extracted from `VodUploadStudioPage.tsx` (REQ-12.3).
 */

import type {
  ChangeEvent,
  DragEvent,
  FormEvent,
  KeyboardEvent,
  MutableRefObject,
} from 'react';
import {
  CheckCircle,
  CircleAlert,
  CloudUpload,
  Copy,
  FileVideo,
  Film,
  Info,
  Lock,
  Shield,
  Sparkles,
  Wand2,
  X,
} from 'lucide-react';
import type { VideoStatus, VodUploadMode } from '../../lib/types.ts';
import { formatBytes, shortHash } from '../../lib/format.ts';
import { shouldUseSampledFingerprint } from '../../utils/fileFingerprint.ts';
import {
  TRANSCODING_STATUS_HINT,
  type UploadPipelineStepDefinition,
} from '../../utils/uploadPipelineSteps.ts';
import { Spinner, ToggleSwitch } from '../ui.tsx';

export type UploadPhase =
  | 'idle'
  | 'requesting'
  | 'uploading'
  | 'completing'
  | 'pipeline'
  | 'done'
  | 'error';

const PIPELINE_STEP_ICONS = [CloudUpload, Film, Lock, Shield] as const;

export interface VodUploadDropzoneAndFormProps {
  fileInputRef: MutableRefObject<HTMLInputElement | null>;
  dragActive: boolean;
  setDragActive: (active: boolean) => void;
  busy: boolean;
  hashing: boolean;
  selectedName: string;
  selectedFile: File | null;
  sizeBytes: number;
  sha256: string;
  instantHit: boolean;
  title: string;
  setTitle: (value: string) => void;
  enableDrm: boolean;
  setEnableDrm: (value: boolean) => void;
  enableDualWatermark: boolean;
  setEnableDualWatermark: (value: boolean) => void;
  enableHevc: boolean;
  setEnableHevc: (value: boolean) => void;
  uploadError: string | null;
  submitLabel: string;
  onOpenPicker: () => void;
  onFileInput: (event: ChangeEvent<HTMLInputElement>) => void;
  onDrop: (event: DragEvent<HTMLDivElement>) => void;
  onApplySampleSource: () => void;
  onCopySha: () => void;
  onSubmit: (event: FormEvent<HTMLFormElement>) => void;
}

export function VodUploadDropzoneAndForm(props: VodUploadDropzoneAndFormProps) {
  const {
    fileInputRef,
    dragActive,
    setDragActive,
    busy,
    hashing,
    selectedName,
    selectedFile,
    sizeBytes,
    sha256,
    instantHit,
    title,
    setTitle,
    enableDrm,
    setEnableDrm,
    enableDualWatermark,
    setEnableDualWatermark,
    enableHevc,
    setEnableHevc,
    uploadError,
    submitLabel,
    onOpenPicker,
    onFileInput,
    onDrop,
    onApplySampleSource,
    onCopySha,
    onSubmit,
  } = props;

  return (
    <>
      <div
        id="upload-dropzone"
        className={`panel-card dropzone-card ${dragActive ? 'is-dragging' : ''}`.trim()}
        role="button"
        tabIndex={0}
        aria-label="拖拽或点击选择 MP4 / MOV 视频文件"
        onClick={(event) => {
          if ((event.target as HTMLElement).closest('button')) return;
          onOpenPicker();
        }}
        onKeyDown={(event: KeyboardEvent<HTMLDivElement>) => {
          if (event.key === 'Enter' || event.key === ' ') {
            event.preventDefault();
            onOpenPicker();
          }
        }}
        onDragOver={(event) => {
          event.preventDefault();
          setDragActive(true);
        }}
        onDragLeave={() => setDragActive(false)}
        onDrop={onDrop}
      >
        <input
          ref={fileInputRef}
          type="file"
          className="sr-only"
          accept="video/mp4,video/quicktime,.mp4,.mov"
          aria-label="选择视频文件"
          onChange={onFileInput}
        />
        <div className="dropzone-inner">
          <span className="dropzone-icon" aria-hidden="true">
            <CloudUpload size={30} />
          </span>
          <h2 className="dropzone-title">
            拖拽 MP4 / MOV 视频至此，或点击选择文件
          </h2>
          <p className="dropzone-subtitle">支持分片断点续传 · SHA256 秒传校验</p>
          <div className="dropzone-actions">
            <button
              type="button"
              className="btn btn-primary"
              disabled={busy}
              onClick={(event) => {
                event.stopPropagation();
                onOpenPicker();
              }}
            >
              <FileVideo size={16} aria-hidden="true" />
              <span>选择文件</span>
            </button>
            <button
              type="button"
              className="btn btn-secondary"
              disabled={busy || hashing}
              onClick={(event) => {
                event.stopPropagation();
                onApplySampleSource();
              }}
            >
              {hashing && !selectedFile ? (
                <Spinner size={15} />
              ) : (
                <Wand2 size={15} aria-hidden="true" />
              )}
              <span>一键示例片源</span>
            </button>
          </div>

          {hashing ? (
            <div className="selected-file-row" role="status">
              <Spinner size={15} />
              <span>正在计算 SHA256 / 采样指纹…</span>
            </div>
          ) : null}

          {!hashing && selectedName ? (
            <div
              className="selected-file-row"
              onClick={(event) => event.stopPropagation()}
            >
              <FileVideo
                size={17}
                className="selected-file-icon"
                aria-hidden="true"
              />
              <div className="selected-file-info">
                <span className="selected-file-name">{selectedName}</span>
                <span className="selected-file-meta tabular-nums">
                  {formatBytes(sizeBytes)}
                  {sha256
                    ? selectedFile && shouldUseSampledFingerprint(selectedFile.size)
                      ? ` · 采样指纹(首尾4MB) ${shortHash(sha256, 18)}`
                      : ` · SHA256 ${shortHash(sha256, 18)}`
                    : ' · 待计算 SHA256'}
                </span>
              </div>
              {instantHit ? (
                <span className="instant-hit-badge">
                  <Sparkles size={13} aria-hidden="true" />
                  <span>秒传命中</span>
                </span>
              ) : null}
              {sha256 ? (
                <button
                  type="button"
                  className="icon-button"
                  aria-label="复制 SHA256 校验值"
                  onClick={(event) => {
                    event.stopPropagation();
                    onCopySha();
                  }}
                >
                  <Copy size={15} aria-hidden="true" />
                </button>
              ) : null}
            </div>
          ) : null}
        </div>
      </div>

      <form className="panel-card config-card" onSubmit={onSubmit}>
        <h2 className="panel-title">基础与安全配置</h2>
        <label className="field-label" htmlFor="upload-title-input">
          视频标题
        </label>
        <input
          id="upload-title-input"
          type="text"
          className="text-input"
          value={title}
          onChange={(event) => setTitle(event.target.value)}
          placeholder="输入视频标题"
          maxLength={80}
          disabled={busy}
        />

        <div className="switch-list">
          <div className="switch-row">
            <div className="switch-copy">
              <span className="switch-label">
                启用 Multi-DRM 加密（CMAF + CBCS）
              </span>
              <span className="switch-desc">
                对 4K 片源启用 Widevine / FairPlay / PlayReady 多终端保护
              </span>
            </div>
            <ToggleSwitch
              checked={enableDrm}
              onChange={setEnableDrm}
              label="启用 Multi-DRM 加密（CMAF + CBCS）"
              disabled={busy}
            />
          </div>
          <div className="switch-row">
            <div className="switch-copy">
              <span className="switch-label">
                注入防录屏双水印（暗水印 + 动态明水印）
              </span>
              <span className="switch-desc">
                Forensic 暗水印嵌入 + 播放端 UID 动态漂移明水印
              </span>
            </div>
            <ToggleSwitch
              checked={enableDualWatermark}
              onChange={setEnableDualWatermark}
              label="注入防录屏双水印（暗水印 + 动态明水印）"
              disabled={busy}
            />
          </div>
          <div className="switch-row">
            <div className="switch-copy">
              <span className="switch-label">下发 H.265 / HEVC 高效编码</span>
              <span className="switch-desc">
                在支持硬解的终端优先下发 HEVC，节省约 32% 带宽
              </span>
            </div>
            <ToggleSwitch
              checked={enableHevc}
              onChange={setEnableHevc}
              label="下发 H.265 / HEVC 高效编码"
              disabled={busy}
            />
          </div>
        </div>

        {uploadError ? (
          <div className="inline-alert inline-alert-error" role="alert">
            <CircleAlert size={16} aria-hidden="true" />
            <span>{uploadError}</span>
          </div>
        ) : null}

        <div className="config-footer">
          <span className="config-hint">
            提交后通过 AWS SigV4 预签名 PUT 直传 MinIO，并由后端 FFmpeg 打包 CMAF HLS
          </span>
          <button
            type="submit"
            className="btn btn-primary btn-lg"
            disabled={busy || hashing}
          >
            {busy ? (
              <Spinner size={16} />
            ) : (
              <CloudUpload size={17} aria-hidden="true" />
            )}
            <span>{submitLabel}</span>
          </button>
        </div>
      </form>
    </>
  );
}

export interface VodUploadPipelineCardProps {
  taskTitle: string;
  uploadPhase: UploadPhase;
  currentVideoStatus: VideoStatus;
  pipelinePercent: number;
  uploadMode: VodUploadMode | null;
  uploadModeLabel: string;
  uploadProgress: number;
  multipartCompletedParts: number;
  multipartTotalParts: number;
  uploadedBytes: number;
  totalUploadBytes: number;
  sizeBytes: number;
  uploadSpeedBps: number;
  resumedUpload: boolean;
  resumedSkippedParts: number;
  cancelling: boolean;
  onCancelUpload: () => void;
  pipelineSteps: readonly UploadPipelineStepDefinition[];
  stepStatus: (
    index: number,
    step: UploadPipelineStepDefinition,
  ) => 'done' | 'active' | 'pending';
  stepSubtext: (index: number, status: 'done' | 'active' | 'pending') => string;
  workflowId: string;
}

export function VodUploadPipelineCard(props: VodUploadPipelineCardProps) {
  const {
    taskTitle,
    uploadPhase,
    currentVideoStatus,
    pipelinePercent,
    uploadMode,
    uploadModeLabel,
    uploadProgress,
    multipartCompletedParts,
    multipartTotalParts,
    uploadedBytes,
    totalUploadBytes,
    sizeBytes,
    uploadSpeedBps,
    resumedUpload,
    resumedSkippedParts,
    cancelling,
    onCancelUpload,
    pipelineSteps,
    stepStatus,
    stepSubtext,
    workflowId,
  } = props;

  return (
    <section className="panel-card pipeline-card" aria-label="转码流水线进度">
      <div className="pipeline-head">
        <h2 className="panel-title">当前任务：{taskTitle || '等待提交新片源'}</h2>
        <span
          className={`pipeline-percent tabular-nums ${uploadPhase === 'done' ? 'is-done' : ''}`.trim()}
        >
          {pipelinePercent}%
        </span>
      </div>
      <div
        className="pipeline-progress"
        role="progressbar"
        aria-label="Temporal DAG 转码流水线进度"
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={pipelinePercent}
      >
        <div
          className="pipeline-progress-fill"
          style={{ width: `${pipelinePercent}%` }}
        />
      </div>

      {uploadPhase === 'pipeline' && currentVideoStatus === 'transcoding' ? (
        <div className="pipeline-status-hint" role="status">
          <Info size={14} aria-hidden="true" />
          <span>{TRANSCODING_STATUS_HINT}</span>
        </div>
      ) : null}

      {uploadPhase === 'uploading' ? (
        <div className="direct-upload-progress-wrap" role="status">
          <div className="direct-upload-progress-head">
            <span className="upload-progress-title">
              {uploadModeLabel ? (
                <span className={`upload-mode-badge is-${uploadMode ?? 'single'}`.trim()}>
                  {uploadModeLabel}
                </span>
              ) : null}
              <span>
                {uploadMode === 'multipart'
                  ? 'MinIO 分片并发直传进度'
                  : 'MinIO 预签名直传进度'}
              </span>
            </span>
            <span className="tabular-nums">{Math.round(uploadProgress)}%</span>
          </div>
          <div
            className="direct-upload-progress"
            role="progressbar"
            aria-label="MinIO 直传上传进度"
            aria-valuemin={0}
            aria-valuemax={100}
            aria-valuenow={Math.round(uploadProgress)}
          >
            <div
              className="direct-upload-progress-fill"
              style={{ width: `${uploadProgress}%` }}
            />
          </div>
          <div className="direct-upload-progress-meta">
            {uploadMode === 'multipart' ? (
              <span className="tabular-nums">
                {multipartCompletedParts} / {multipartTotalParts} 分片
              </span>
            ) : null}
            <span className="tabular-nums">
              {formatBytes(uploadedBytes)} /{' '}
              {formatBytes(totalUploadBytes || sizeBytes)}
            </span>
            <span className="tabular-nums">{formatBytes(uploadSpeedBps)}/s</span>
            {uploadMode === 'multipart' && resumedUpload ? (
              <span className="upload-resume-hint">
                断点续传已恢复（已跳过 {resumedSkippedParts} / {multipartTotalParts}{' '}
                分片）
              </span>
            ) : null}
            <button
              type="button"
              className="btn btn-secondary btn-sm upload-cancel-btn"
              disabled={cancelling}
              onClick={onCancelUpload}
            >
              <X size={13} aria-hidden="true" />
              <span>{cancelling ? '正在取消…' : '取消上传'}</span>
            </button>
          </div>
        </div>
      ) : null}

      <div className="pipeline-steps">
        {pipelineSteps.map((step, index) => {
          const status = stepStatus(index, step);
          const Icon = PIPELINE_STEP_ICONS[index] ?? Shield;
          return (
            <div key={step.id} className={`pipeline-step is-${status}`}>
              <div className="pipeline-step-node" aria-hidden="true">
                {status === 'done' ? (
                  <CheckCircle size={22} />
                ) : status === 'active' ? (
                  <Spinner size={20} />
                ) : (
                  <Icon size={20} />
                )}
              </div>
              <div className="pipeline-step-title">
                <span className="tabular-nums">{step.id}.</span> {step.title}
              </div>
              <div className="pipeline-step-sub">{stepSubtext(index, status)}</div>
              {index < pipelineSteps.length - 1 ? (
                <span
                  className={`pipeline-connector ${status === 'done' ? 'is-done' : ''}`.trim()}
                  aria-hidden="true"
                />
              ) : null}
            </div>
          );
        })}
      </div>

      <div className="pipeline-foot">
        {workflowId ? (
          <span className="pipeline-workflow">
            <Info size={14} aria-hidden="true" />
            Temporal Workflow：<code>{workflowId}</code>
          </span>
        ) : (
          <span className="pipeline-workflow">
            <Info size={14} aria-hidden="true" />
            选择片源并提交后，将展示 4 步 Temporal DAG 流水线进度
          </span>
        )}
        {uploadPhase === 'done' ? (
          <span className="pipeline-done-badge">
            <CheckCircle size={14} aria-hidden="true" /> 已上架
          </span>
        ) : uploadPhase === 'error' ? (
          <span className="pipeline-error-badge">
            <CircleAlert size={14} aria-hidden="true" /> 执行失败
          </span>
        ) : null}
      </div>
    </section>
  );
}
