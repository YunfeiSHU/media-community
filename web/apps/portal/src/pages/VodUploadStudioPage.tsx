import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { ChangeEvent, DragEvent, FormEvent } from 'react';
import type { RouteMatch } from '../lib/routes.ts';
import type { UploadedPart, VideoAsset, VideoStatus, VodUploadMode } from '../lib/types.ts';
import { mergeVodCards } from '../lib/catalog.ts';
import { getSafeStorage } from '../lib/sessions.ts';
import { api } from '../lib/api.ts';
import {
  normalizeCompleteUpload,
  normalizeListVodVideos,
  normalizeUploadSession,
} from '../lib/adapters.ts';
import { shortHash } from '../lib/format.ts';
import { copyToClipboard } from '../utils/clipboard.ts';
import { errorText, sha256Hex } from '../utils/misc.ts';
import {
  computeFileFingerprint,
  shouldUseSampledFingerprint,
} from '../utils/fileFingerprint.ts';
import { clearMultipartCheckpoint } from '../lib/multipartUpload.ts';
import {
  buildUploadPipelineSteps,
  statusToPipelinePercent,
} from '../utils/uploadPipelineSteps.ts';
import { ToastViewport, useToast } from '../components/Toast.tsx';
import {
  VodUploadDropzoneAndForm,
  VodUploadPipelineCard,
  type UploadPhase,
} from '../components/upload/VodUploadFormPanels.tsx';
import {
  VodUploadLibrarySidebar,
  type LibraryFilter,
} from '../components/upload/VodUploadLibrarySidebar.tsx';
import {
  SAMPLE_SOURCE,
  computePipelinePercent,
  executeVodUploadTransfer,
  resolvePipelineStepStatus,
  resolvePipelineStepSubtext,
  resolveSubmitLabel,
  resolveUploadModeLabel,
} from '../components/upload/vodUploadHelpers.ts';

export interface VodUploadStudioPageProps {
  route: RouteMatch;
  navigate: (to: string, options?: { replace?: boolean }) => void;
  reducedMotion: boolean;
}

export function VodUploadStudioPage({
  route: _route,
  navigate,
  reducedMotion: _reducedMotion,
}: VodUploadStudioPageProps) {
  const { toasts, push, dismiss } = useToast();
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const mountedRef = useRef(true);
  const abortControllerRef = useRef<AbortController | null>(null);
  const uploadContextRef = useRef<{
    videoId: string;
    uploadId: string;
    sha256: string;
    sizeBytes: number;
  } | null>(null);
  const uploadStartedAtRef = useRef(0);

  const [title, setTitle] = useState('');
  const [enableDrm, setEnableDrm] = useState(true);
  const [enableDualWatermark, setEnableDualWatermark] = useState(true);
  const [enableHevc, setEnableHevc] = useState(true);

  const [selectedFile, setSelectedFile] = useState<File | null>(null);
  const [selectedName, setSelectedName] = useState('');
  const [sizeBytes, setSizeBytes] = useState(0);
  const [sha256, setSha256] = useState('');
  const [hashing, setHashing] = useState(false);
  const [dragActive, setDragActive] = useState(false);

  const [uploadPhase, setUploadPhase] = useState<UploadPhase>('idle');
  const [uploadProgress, setUploadProgress] = useState(0);
  const [pipelineProgress, setPipelineProgress] = useState(0);
  const [currentVideoStatus, setCurrentVideoStatus] = useState<VideoStatus | null>(null);
  const [uploadError, setUploadError] = useState<string | null>(null);
  const [taskTitle, setTaskTitle] = useState('');
  const [workflowId, setWorkflowId] = useState('');
  const [activeVideoId, setActiveVideoId] = useState('');
  const [instantHit, setInstantHit] = useState(false);
  const [uploadMode, setUploadMode] = useState<VodUploadMode | null>(null);
  const [resumedUpload, setResumedUpload] = useState(false);
  const [resumedSkippedParts, setResumedSkippedParts] = useState(0);
  const [multipartTotalParts, setMultipartTotalParts] = useState(0);
  const [multipartCompletedParts, setMultipartCompletedParts] = useState(0);
  const [uploadedBytes, setUploadedBytes] = useState(0);
  const [totalUploadBytes, setTotalUploadBytes] = useState(0);
  const [uploadSpeedBps, setUploadSpeedBps] = useState(0);
  const [cancelling, setCancelling] = useState(false);

  const [backendVideos, setBackendVideos] = useState<VideoAsset[]>([]);
  const [libraryLoading, setLibraryLoading] = useState(true);
  const [libraryError, setLibraryError] = useState<string | null>(null);
  const [libraryFilter, setLibraryFilter] = useState<LibraryFilter>('all');

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const refreshLibrary = useCallback(async () => {
    setLibraryLoading(true);
    try {
      const raw = await api.listVodVideos({ page: 1, pageSize: 50 });
      if (!mountedRef.current) return;
      setBackendVideos(normalizeListVodVideos(raw).videos);
      setLibraryError(null);
    } catch (error) {
      if (!mountedRef.current) return;
      setBackendVideos([]);
      setLibraryError(errorText(error, 'BFF 媒资接口不可用'));
    } finally {
      if (mountedRef.current) setLibraryLoading(false);
    }
  }, []);

  useEffect(() => {
    void refreshLibrary();
  }, [refreshLibrary]);

  const cards = useMemo(() => mergeVodCards(backendVideos, []), [backendVideos]);
  const busy =
    uploadPhase === 'requesting' ||
    uploadPhase === 'uploading' ||
    uploadPhase === 'completing' ||
    uploadPhase === 'pipeline';

  const resetTransferMetrics = (totalSize: number): void => {
    setInstantHit(false);
    setUploadError(null);
    setUploadMode(null);
    setResumedUpload(false);
    setResumedSkippedParts(0);
    setMultipartTotalParts(0);
    setMultipartCompletedParts(0);
    setUploadedBytes(0);
    setTotalUploadBytes(totalSize);
    setUploadSpeedBps(0);
  };

  const acceptFile = useCallback(
    async (file: File): Promise<void> => {
      const lower = file.name.toLowerCase();
      const looksVideo =
        file.type.startsWith('video/') || lower.endsWith('.mp4') || lower.endsWith('.mov');
      if (!looksVideo) {
        push({ tone: 'error', title: '不支持的文件类型', message: '仅支持 MP4 / MOV 视频文件' });
        return;
      }
      if (busy) {
        push({ tone: 'warning', title: '当前有任务进行中', message: '请等待转码流水线完成后再选择新片源' });
        return;
      }
      setSelectedFile(file);
      setSelectedName(file.name);
      setTitle((prev) => (prev.trim() === '' ? file.name.replace(/\.[^.]+$/, '') : prev));
      setSizeBytes(file.size);
      setSha256('');
      resetTransferMetrics(file.size);
      setHashing(true);
      try {
        const digest = await computeFileFingerprint(file);
        if (!mountedRef.current) return;
        setSha256(digest);
        const sampled = shouldUseSampledFingerprint(file.size);
        push({
          tone: 'success',
          title: sampled ? '大文件采样指纹已计算' : 'SHA256 校验值已计算',
          message: `${file.name}${sampled ? ' · 首尾 4MB 采样（避免整文件读入内存）' : ''} · ${shortHash(digest, 18)}`,
        });
      } catch {
        const digest = `fb:${await sha256Hex(`${file.name}:${file.size}:${file.lastModified}`)}`;
        if (mountedRef.current) setSha256(digest);
      } finally {
        if (mountedRef.current) setHashing(false);
      }
    },
    [busy, push],
  );

  const applySampleSource = async (): Promise<void> => {
    if (busy) {
      push({ tone: 'warning', title: '当前有任务进行中', message: '请等待转码流水线完成' });
      return;
    }
    setHashing(true);
    setSelectedFile(null);
    setSelectedName(SAMPLE_SOURCE.filename);
    setSizeBytes(SAMPLE_SOURCE.sizeBytes);
    setSha256('');
    setTitle(SAMPLE_SOURCE.title);
    resetTransferMetrics(SAMPLE_SOURCE.sizeBytes);
    try {
      const digest = await sha256Hex(SAMPLE_SOURCE.seedText);
      if (!mountedRef.current) return;
      setSha256(digest);
      push({
        tone: 'info',
        title: '已填充示例片源',
        message: `${SAMPLE_SOURCE.filename}（仅示例信息，提交前请选择真实视频文件直传 MinIO）`,
      });
    } finally {
      if (mountedRef.current) setHashing(false);
    }
  };

  // Poll the real backend VOD list every 1.5s until FFmpeg finishes CMAF packaging.
  useEffect(() => {
    if (uploadPhase !== 'pipeline' || activeVideoId === '') return undefined;
    let cancelled = false;
    let timer: number | null = null;
    let finished = false;

    const poll = async (): Promise<void> => {
      if (cancelled || !mountedRef.current) return;
      try {
        const raw = await api.listVodVideos({ page: 1, pageSize: 100 });
        if (cancelled || !mountedRef.current) return;
        const videos = normalizeListVodVideos(raw).videos;
        setBackendVideos(videos);
        setLibraryError(null);
        const target = videos.find((video) => video.videoId === activeVideoId);
        if (target) {
          setPipelineProgress(statusToPipelinePercent(target.status));
          setCurrentVideoStatus(target.status);
          if (target.status === 'ready') {
            finished = true;
            setUploadError(null);
            setPipelineProgress(100);
            setUploadPhase('done');
            push({
              tone: 'success',
              title: '转码流水线已完成',
              message: `${taskTitle || '新媒资'} 已由 FFmpeg 打包 CMAF HLS 并上架点播片库`,
            });
            return;
          }
          if (target.status === 'failed' || target.status === 'blocked') {
            finished = true;
            setPipelineProgress(100);
            setUploadError(
              target.status === 'blocked'
                ? '后端内容审核拦截了该媒资'
                : '后端 FFmpeg 转码流水线执行失败',
            );
            setUploadPhase('error');
            push({
              tone: 'error',
              title: '转码流水线失败',
              message: `${taskTitle || '新媒资'} 状态：${target.status}`,
            });
            return;
          }
        }
      } catch (error) {
        if (!cancelled && mountedRef.current) {
          setLibraryError(errorText(error, '轮询 BFF 媒资状态失败'));
        }
      } finally {
        if (!cancelled && !finished) {
          timer = window.setTimeout(() => {
            void poll();
          }, 1500);
        }
      }
    };
    void poll();
    return () => {
      cancelled = true;
      if (timer !== null) window.clearTimeout(timer);
    };
  }, [uploadPhase, activeVideoId, taskTitle, push]);

  const runUploadFlow = async (event?: FormEvent<HTMLFormElement>): Promise<void> => {
    event?.preventDefault();
    if (busy) return;
    const trimmedTitle = title.trim();
    if (trimmedTitle === '') {
      push({ tone: 'warning', title: '请填写视频标题', message: '标题将展示在点播片库与播放页' });
      return;
    }
    if (!selectedName) {
      push({ tone: 'warning', title: '请先选择视频文件', message: 'MinIO 预签名直传需要读取真实视频文件内容' });
      return;
    }
    if (!selectedFile) {
      const message = '请先选择真实的 MP4 / MOV 文件，示例信息无法执行 MinIO 预签名直传';
      setUploadError(message);
      setUploadPhase('error');
      push({ tone: 'error', title: '缺少真实视频文件', message });
      return;
    }
    if (hashing) {
      push({ tone: 'info', title: 'SHA256 计算中', message: '请等待校验值计算完成后再提交' });
      return;
    }
    let digest = sha256;
    if (digest === '') {
      setHashing(true);
      try {
        digest = await computeFileFingerprint(selectedFile);
      } catch {
        digest = await sha256Hex(selectedName);
      }
      setSha256(digest);
      setHashing(false);
    }
    const size = sizeBytes || selectedFile.size || 0;

    resetTransferMetrics(size);
    setUploadProgress(0);
    setPipelineProgress(0);
    setWorkflowId('');
    setActiveVideoId('');
    setCancelling(false);
    setTaskTitle(trimmedTitle);
    setUploadPhase('requesting');

    let uploadSession;
    try {
      const raw = await api.createVodUpload({
        title: trimmedTitle,
        filename: selectedName,
        sizeBytes: size,
        sha256: digest,
        enableDrm,
      });
      uploadSession = normalizeUploadSession(raw);
      if (uploadSession.videoId === '') throw new Error('BFF 未返回 videoId');
      if (uploadSession.instantHit) {
        push(
          uploadSession.resumed
            ? {
                tone: 'info',
                title: '相同视频正在转码/审核中',
                message: `已复用进行中任务（${uploadSession.videoId}），跳过重复上传与转码`,
              }
            : {
                tone: 'success',
                title: 'SHA256 秒传命中',
                message: '云端已存在相同分片，跳过重复上传',
              },
        );
      }
    } catch (error) {
      if (!mountedRef.current) return;
      const message = `申请 MinIO 上传凭证失败：${errorText(error)}`;
      setUploadError(message);
      setUploadPhase('error');
      push({ tone: 'error', title: '创建上传会话失败', message });
      return;
    }

    if (!mountedRef.current) return;
    setInstantHit(uploadSession.instantHit);
    setActiveVideoId(uploadSession.videoId);
    void refreshLibrary();

    const multipartUploadId = uploadSession.uploadId ?? '';
    const multipartPartSizeBytes = uploadSession.partSizeBytes ?? 0;
    const totalParts = uploadSession.totalParts ?? 0;
    const isMultipart =
      uploadSession.uploadMode === 'multipart' &&
      multipartUploadId !== '' &&
      multipartPartSizeBytes > 0 &&
      totalParts > 0;
    const resumed = isMultipart && uploadSession.resumed === true;
    const skippedParts = resumed
      ? Math.min(
          totalParts,
          new Set((uploadSession.uploadedParts ?? []).map((part) => part.partNumber)).size,
        )
      : 0;

    if (uploadSession.instantHit && uploadSession.uploadUrl === '') {
      setUploadProgress(100);
      const nextStatus: VideoStatus = uploadSession.resumed ? 'transcoding' : 'ready';
      setPipelineProgress(statusToPipelinePercent(nextStatus));
      setCurrentVideoStatus(nextStatus);
      setUploadPhase('pipeline');
      if (!uploadSession.resumed) {
        push({
          tone: 'info',
          title: '秒传命中，校验后端媒资状态',
          message: `videoId ${uploadSession.videoId}`,
        });
      }
      return;
    }
    if (!isMultipart && uploadSession.uploadUrl === '') {
      const message = 'BFF 未返回 MinIO 预签名 uploadUrl，无法直传';
      setUploadError(message);
      setUploadPhase('error');
      push({ tone: 'error', title: '缺少预签名上传地址', message });
      return;
    }

    setUploadMode(isMultipart ? 'multipart' : 'single');
    setResumedUpload(resumed);
    setResumedSkippedParts(skippedParts);
    setMultipartTotalParts(totalParts);
    setMultipartCompletedParts(skippedParts);
    setTotalUploadBytes(size);
    if (resumed) {
      push({
        tone: 'info',
        title: `断点续传已恢复（已跳过 ${skippedParts} / ${totalParts} 分片）`,
        message: `继续上传剩余 ${Math.max(0, totalParts - skippedParts)} 个分片`,
      });
    }

    const controller = new AbortController();
    abortControllerRef.current = controller;
    uploadContextRef.current = isMultipart
      ? { videoId: uploadSession.videoId, uploadId: multipartUploadId, sha256: digest, sizeBytes: size }
      : null;
    uploadStartedAtRef.current = Date.now();
    setUploadPhase('uploading');
    setUploadProgress(0);

    let uploadedParts: UploadedPart[] | undefined;
    try {
      uploadedParts = await executeVodUploadTransfer({
        file: selectedFile,
        uploadSession,
        isMultipart,
        multipartUploadId,
        multipartPartSizeBytes,
        multipartTotalParts: totalParts,
        digest,
        size,
        signal: controller.signal,
        startedAtMs: uploadStartedAtRef.current,
        onProgress: (update) => {
          if (!mountedRef.current) return;
          setUploadProgress(update.percent);
          setUploadedBytes(update.uploadedBytes);
          setTotalUploadBytes(update.totalBytes);
          if (typeof update.completedParts === 'number') {
            setMultipartCompletedParts(update.completedParts);
          }
          setUploadSpeedBps(update.speedBytesPerSec);
        },
      });
      if (mountedRef.current) {
        setUploadProgress(100);
        if (isMultipart) {
          setUploadedBytes(size);
          setMultipartCompletedParts(totalParts);
        }
      }
    } catch (error) {
      if (controller.signal.aborted) {
        if (mountedRef.current) {
          setUploadPhase('idle');
          setUploadProgress(0);
          setUploadedBytes(0);
          setUploadSpeedBps(0);
        }
        return;
      }
      if (!mountedRef.current) return;
      const message = `MinIO 预签名直传失败：${errorText(error)}`;
      setUploadError(message);
      setUploadPhase('error');
      setUploadSpeedBps(0);
      push({ tone: 'error', title: 'MinIO 直传失败', message });
      return;
    } finally {
      if (abortControllerRef.current === controller) abortControllerRef.current = null;
      if (uploadContextRef.current?.uploadId === multipartUploadId) uploadContextRef.current = null;
    }

    if (!mountedRef.current) return;
    setUploadPhase('completing');
    let wfId = '';
    let completedStatus: VideoStatus = 'transcoding';
    try {
      const rawDone = await api.completeVodUpload(
        uploadSession.videoId,
        uploadSession.rawObjectKey,
        isMultipart ? { uploadId: multipartUploadId, parts: uploadedParts ?? [] } : undefined,
      );
      const completed = normalizeCompleteUpload(rawDone);
      wfId = completed.workflowId;
      completedStatus = completed.status;
    } catch (error) {
      if (!mountedRef.current) return;
      const message = `提交后端转码流水线失败：${errorText(error)}`;
      setUploadError(message);
      setUploadPhase('error');
      push({ tone: 'error', title: '完成上传失败', message });
      return;
    }
    if (!mountedRef.current) return;
    setWorkflowId(wfId);
    const nextStatus: VideoStatus =
      completedStatus === 'unknown' || completedStatus === 'uploading'
        ? 'transcoding'
        : completedStatus;
    void refreshLibrary();
    setPipelineProgress(statusToPipelinePercent(nextStatus));
    setCurrentVideoStatus(nextStatus);
    setUploadPhase('pipeline');
    push({
      tone: 'info',
      title: '已提交后端 FFmpeg CMAF 转码流水线',
      message: wfId
        ? `Workflow ${wfId} · 正在轮询后端媒资状态`
        : `videoId ${uploadSession.videoId} · 正在轮询后端媒资状态`,
    });
  };

  const cancelUpload = useCallback(async (): Promise<void> => {
    const controller = abortControllerRef.current;
    if (!controller) return;
    const context = uploadContextRef.current;
    setCancelling(true);
    controller.abort();
    abortControllerRef.current = null;
    uploadContextRef.current = null;
    if (context && context.uploadId !== '') {
      try {
        await api.abortVodUpload(context.videoId, context.uploadId);
      } catch (error) {
        push({
          tone: 'warning',
          title: '清理 MinIO 分片碎片失败',
          message: errorText(error, '请稍后由存储生命周期规则自动清理'),
        });
      }
      clearMultipartCheckpoint(getSafeStorage(), context.sha256, context.sizeBytes);
    }
    if (mountedRef.current) setCancelling(false);
    void refreshLibrary();
    push({
      tone: 'info',
      title: '已取消上传',
      message:
        context && context.uploadId !== ''
          ? '已中止在途分片并清理 MinIO 临时碎片与本地断点'
          : '已中止在途 MinIO 直传请求',
    });
  }, [push, refreshLibrary]);

  const handleFileInput = (event: ChangeEvent<HTMLInputElement>): void => {
    const file = event.target.files?.[0];
    event.target.value = '';
    if (file) void acceptFile(file);
  };

  const handleDrop = (event: DragEvent<HTMLDivElement>): void => {
    event.preventDefault();
    setDragActive(false);
    const file = event.dataTransfer.files?.[0];
    if (file) void acceptFile(file);
  };

  const openPicker = (): void => {
    if (busy) {
      push({ tone: 'warning', title: '当前有任务进行中', message: '请等待转码流水线完成' });
      return;
    }
    fileInputRef.current?.click();
  };

  const filteredCards = cards.filter((card) => {
    if (libraryFilter === 'all') return true;
    if (libraryFilter === 'ready') return card.status === 'ready';
    if (libraryFilter === 'transcoding') {
      return card.status === 'transcoding' || card.status === 'uploading';
    }
    return card.status === 'auditing';
  });

  const pipelinePercent = computePipelinePercent(uploadPhase, uploadProgress, pipelineProgress);
  const pipelineSteps = useMemo(() => buildUploadPipelineSteps(enableDrm), [enableDrm]);
  const submitLabel = resolveSubmitLabel(busy, uploadPhase, uploadMode, uploadProgress, pipelinePercent);
  const uploadModeLabel = resolveUploadModeLabel(uploadMode, resumedUpload);

  const copySha = async (): Promise<void> => {
    const ok = await copyToClipboard(sha256);
    push({ tone: ok ? 'success' : 'error', title: ok ? 'SHA256 已复制' : '复制失败' });
  };

  return (
    <div className="page upload-page">
      <div className="upload-layout">
        <div className="upload-main-column">
          <VodUploadDropzoneAndForm
            fileInputRef={fileInputRef}
            dragActive={dragActive}
            setDragActive={setDragActive}
            busy={busy}
            hashing={hashing}
            selectedName={selectedName}
            selectedFile={selectedFile}
            sizeBytes={sizeBytes}
            sha256={sha256}
            instantHit={instantHit}
            title={title}
            setTitle={setTitle}
            enableDrm={enableDrm}
            setEnableDrm={setEnableDrm}
            enableDualWatermark={enableDualWatermark}
            setEnableDualWatermark={setEnableDualWatermark}
            enableHevc={enableHevc}
            setEnableHevc={setEnableHevc}
            uploadError={uploadError}
            submitLabel={submitLabel}
            onOpenPicker={openPicker}
            onFileInput={handleFileInput}
            onDrop={handleDrop}
            onApplySampleSource={() => void applySampleSource()}
            onCopySha={() => void copySha()}
            onSubmit={(event) => void runUploadFlow(event)}
          />

          <VodUploadPipelineCard
            taskTitle={taskTitle}
            uploadPhase={uploadPhase}
            currentVideoStatus={currentVideoStatus ?? 'uploading'}
            pipelinePercent={pipelinePercent}
            uploadMode={uploadMode}
            uploadModeLabel={uploadModeLabel}
            uploadProgress={uploadProgress}
            multipartCompletedParts={multipartCompletedParts}
            multipartTotalParts={multipartTotalParts}
            uploadedBytes={uploadedBytes}
            totalUploadBytes={totalUploadBytes}
            sizeBytes={sizeBytes}
            uploadSpeedBps={uploadSpeedBps}
            resumedUpload={resumedUpload}
            resumedSkippedParts={resumedSkippedParts}
            cancelling={cancelling}
            onCancelUpload={() => void cancelUpload()}
            pipelineSteps={pipelineSteps}
            stepStatus={(index, step) =>
              resolvePipelineStepStatus(uploadPhase, pipelinePercent, index, step)
            }
            stepSubtext={(index, status) =>
              resolvePipelineStepSubtext(
                uploadPhase,
                uploadMode,
                uploadProgress,
                pipelinePercent,
                index,
                status,
              )
            }
            workflowId={workflowId}
          />
        </div>

        <VodUploadLibrarySidebar
          cardsCount={cards.length}
          filteredCards={filteredCards}
          libraryFilter={libraryFilter}
          setLibraryFilter={setLibraryFilter}
          libraryError={libraryError}
          libraryLoading={libraryLoading}
          backendVideosCount={backendVideos.length}
          uploadPhase={uploadPhase}
          activeVideoId={activeVideoId}
          onNavigate={(to) => navigate(to)}
          onInspectStatus={(label) =>
            push({
              tone: 'info',
              title: `任务状态：${label}`,
              message: '后端 FFmpeg CMAF 打包完成后将自动推进到 READY 可播放',
            })
          }
        />
      </div>

      <ToastViewport toasts={toasts} onDismiss={dismiss} />
    </div>
  );
}
