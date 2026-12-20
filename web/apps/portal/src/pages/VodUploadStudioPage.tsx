import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { ChangeEvent, DragEvent, FormEvent, KeyboardEvent, MouseEvent } from 'react';
import {
  CheckCircle,
  CircleAlert,
  Clock,
  CloudUpload,
  Copy,
  FileVideo,
  Film,
  Info,
  ListVideo,
  Lock,
  Shield,
  Sparkles,
  Wand2,
  X,
} from 'lucide-react';
import type { RouteMatch } from '../lib/routes.ts';
import { buildVodPath } from '../lib/routes.ts';
import type { UploadedVideoRecord } from '../utils/uploadStore.ts';
import {
  readUploadedVideos,
  reconcileUploadedVideos,
  uploadedRecordToVideoAsset,
  upsertUploadedVideo,
} from '../utils/uploadStore.ts';
import type { UploadedPart, VideoAsset, VideoStatus, VodUploadMode } from '../lib/types.ts';
import type { VodCardModel } from '../lib/catalog.ts';
import { mergeVodCards } from '../lib/catalog.ts';
import { UPLOAD_DRAFT_KEY, getSafeStorage } from '../lib/sessions.ts';
import { api } from '../lib/api.ts';
import {
  normalizeCompleteUpload,
  normalizeListVodVideos,
  normalizeSignVodUploadParts,
  normalizeUploadSession,
} from '../lib/adapters.ts';
import { formatBytes, formatDuration, shortHash } from '../lib/format.ts';
import { copyToClipboard } from '../utils/clipboard.ts';
import { errorText, sha256Hex } from '../utils/misc.ts';
import { computeFileFingerprint, shouldUseSampledFingerprint } from '../utils/fileFingerprint.ts';
import { putFileToPresignedUrl } from '../lib/minioUpload.ts';
import { clearMultipartCheckpoint, uploadFileMultipart } from '../lib/multipartUpload.ts';
import { resolveMinioAssetUrl } from '../lib/streamUrl.ts';
import type { UploadPipelineStepDefinition } from '../utils/uploadPipelineSteps.ts';
import {
  TRANSCODING_STATUS_HINT,
  buildUploadPipelineSteps,
  statusToPipelinePercent,
} from '../utils/uploadPipelineSteps.ts';
import { MediaCover } from '../components/MediaCover.tsx';
import { ToastViewport, useToast } from '../components/Toast.tsx';
import { Spinner, ToggleSwitch } from '../components/ui.tsx';

export interface VodUploadStudioPageProps {
  route: RouteMatch;
  navigate: (to: string, options?: { replace?: boolean }) => void;
  reducedMotion: boolean;
}

type UploadPhase = 'idle' | 'requesting' | 'uploading' | 'completing' | 'pipeline' | 'done' | 'error';
type LibraryFilter = 'all' | 'ready' | 'transcoding' | 'auditing';

const SAMPLE_SOURCE = {
  title: '星际纪元：第04集 视界边缘 (4K HDR)',
  filename: 'interstellar_ep04_4k_hdr.mp4',
  sizeBytes: 2_684_354_560,
  seedText: 'streaming-demo-sample-interstellar-ep04-4k-hdr',
};

const PIPELINE_STEP_ICONS = [
  CloudUpload,
  Film,
  Lock,
  Shield,
] as const;

function statusTone(status: VideoStatus): 'success' | 'warning' | 'info' | 'danger' | 'neutral' {
  switch (status) {
    case 'ready':
      return 'success';
    case 'transcoding':
    case 'uploading':
      return 'warning';
    case 'auditing':
      return 'info';
    case 'blocked':
    case 'failed':
      return 'danger';
    default:
      return 'neutral';
  }
}

export function VodUploadStudioPage({
  route: _route,
  navigate,
  reducedMotion: _reducedMotion,
}: VodUploadStudioPageProps) {
  const { toasts, push, dismiss } = useToast();
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const mountedRef = useRef(true);
  const activeVideoIdRef = useRef('');
  const abortControllerRef = useRef<AbortController | null>(null);
  const uploadContextRef = useRef<{
    videoId: string;
    uploadId: string;
    sha256: string;
    sizeBytes: number;
  } | null>(null);
  const uploadStartedAtRef = useRef(0);

  const [title, setTitle] = useState(SAMPLE_SOURCE.title);
  const [enableDrm, setEnableDrm] = useState(true);
  const [enableDualWatermark, setEnableDualWatermark] = useState(true);
  const [enableHevc, setEnableHevc] = useState(true);
  const [hydrated, setHydrated] = useState(false);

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

  const [uploadedRecords, setUploadedRecords] = useState<UploadedVideoRecord[]>(() => readUploadedVideos());
  const [backendVideos, setBackendVideos] = useState<VideoAsset[]>([]);
  const [libraryLoading, setLibraryLoading] = useState(true);
  const [libraryError, setLibraryError] = useState<string | null>(null);
  const [libraryFilter, setLibraryFilter] = useState<LibraryFilter>('all');

  useEffect(() => {
    activeVideoIdRef.current = activeVideoId;
  }, [activeVideoId]);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  // Restore draft configuration.
  useEffect(() => {
    const storage = getSafeStorage();
    if (storage) {
      try {
        const raw = storage.getItem(UPLOAD_DRAFT_KEY);
        if (raw) {
          const draft = JSON.parse(raw) as {
            title?: unknown;
            enableDrm?: unknown;
            enableDualWatermark?: unknown;
            enableHevc?: unknown;
          };
          if (typeof draft.title === 'string' && draft.title.trim() !== '') {
            setTitle(draft.title);
          }
          if (typeof draft.enableDrm === 'boolean') {
            setEnableDrm(draft.enableDrm);
          }
          if (typeof draft.enableDualWatermark === 'boolean') {
            setEnableDualWatermark(draft.enableDualWatermark);
          }
          if (typeof draft.enableHevc === 'boolean') {
            setEnableHevc(draft.enableHevc);
          }
        }
      } catch {
        // Ignore corrupt drafts.
      }
    }
    setHydrated(true);
  }, []);

  useEffect(() => {
    if (!hydrated) {
      return;
    }
    const storage = getSafeStorage();
    if (!storage) {
      return;
    }
    try {
      storage.setItem(
        UPLOAD_DRAFT_KEY,
        JSON.stringify({ title, enableDrm, enableDualWatermark, enableHevc }),
      );
    } catch {
      // Ignore storage errors.
    }
  }, [hydrated, title, enableDrm, enableDualWatermark, enableHevc]);

  const refreshLibrary = useCallback(async () => {
    setLibraryLoading(true);
    try {
      const raw = await api.listVodVideos({ page: 1, pageSize: 50 });
      if (!mountedRef.current) {
        return;
      }
      const listResult = normalizeListVodVideos(raw);
      setBackendVideos(listResult.videos);
      setUploadedRecords(
        reconcileUploadedVideos(listResult.videos, {
          preserveVideoId: activeVideoIdRef.current,
          isCompleteList: listResult.page.total <= listResult.videos.length,
        }),
      );
      setLibraryError(null);
    } catch (error) {
      if (!mountedRef.current) {
        return;
      }
      setBackendVideos([]);
      setLibraryError(errorText(error, 'BFF 媒资接口不可用'));
    } finally {
      if (mountedRef.current) {
        setLibraryLoading(false);
      }
    }
  }, []);

  useEffect(() => {
    void refreshLibrary();
  }, [refreshLibrary]);

  const cards = useMemo(() => {
    const uploadedAssets = uploadedRecords.map(uploadedRecordToVideoAsset);
    // Backend MinIO records win over local cache so real coverUrl/duration/status show.
    return mergeVodCards([...backendVideos, ...uploadedAssets], []);
  }, [uploadedRecords, backendVideos]);

  const busy =
    uploadPhase === 'requesting' ||
    uploadPhase === 'uploading' ||
    uploadPhase === 'completing' ||
    uploadPhase === 'pipeline';

  const acceptFile = useCallback(
    async (file: File): Promise<void> => {
      const lower = file.name.toLowerCase();
      const looksVideo =
        file.type.startsWith('video/') ||
        lower.endsWith('.mp4') ||
        lower.endsWith('.mov');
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
      setSizeBytes(file.size);
      setSha256('');
      setInstantHit(false);
      setUploadError(null);
      setUploadMode(null);
      setResumedUpload(false);
      setResumedSkippedParts(0);
      setMultipartTotalParts(0);
      setMultipartCompletedParts(0);
      setUploadedBytes(0);
      setTotalUploadBytes(file.size);
      setUploadSpeedBps(0);
      setHashing(true);
      try {
        const digest = await computeFileFingerprint(file);
        if (!mountedRef.current) {
          return;
        }
        setSha256(digest);
        const sampled = shouldUseSampledFingerprint(file.size);
        push({
          tone: 'success',
          title: sampled ? '大文件采样指纹已计算' : 'SHA256 校验值已计算',
          message: `${file.name}${sampled ? ' · 首尾 4MB 采样（避免整文件读入内存）' : ''} · ${shortHash(digest, 18)}`,
        });
      } catch {
        const digest = `fb:${await sha256Hex(`${file.name}:${file.size}:${file.lastModified}`)}`;
        if (mountedRef.current) {
          setSha256(digest);
        }
      } finally {
        if (mountedRef.current) {
          setHashing(false);
        }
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
    setInstantHit(false);
    setUploadError(null);
    setUploadMode(null);
    setResumedUpload(false);
    setResumedSkippedParts(0);
    setMultipartTotalParts(0);
    setMultipartCompletedParts(0);
    setUploadedBytes(0);
    setTotalUploadBytes(SAMPLE_SOURCE.sizeBytes);
    setUploadSpeedBps(0);
    try {
      const digest = await sha256Hex(SAMPLE_SOURCE.seedText);
      if (!mountedRef.current) {
        return;
      }
      setSha256(digest);
      push({
        tone: 'info',
        title: '已填充示例片源',
        message: `${SAMPLE_SOURCE.filename}（仅示例信息，提交前请选择真实视频文件直传 MinIO）`,
      });
    } finally {
      if (mountedRef.current) {
        setHashing(false);
      }
    }
  };

  // Poll the real backend VOD list every 1.5s until FFmpeg finishes packaging
  // the MinIO CMAF HLS files and the asset reaches READY (or FAILED/BLOCKED).
  useEffect(() => {
    if (uploadPhase !== 'pipeline' || activeVideoId === '') {
      return undefined;
    }
    let cancelled = false;
    let timer: number | null = null;
    let finished = false;

    const poll = async (): Promise<void> => {
      if (cancelled || !mountedRef.current) {
        return;
      }
      try {
        const raw = await api.listVodVideos({ page: 1, pageSize: 100 });
        if (cancelled || !mountedRef.current) {
          return;
        }
        const listResult = normalizeListVodVideos(raw);
        const videos = listResult.videos;
        setBackendVideos(videos);
        setUploadedRecords(
          reconcileUploadedVideos(videos, {
            preserveVideoId: activeVideoId,
            isCompleteList: listResult.page.total <= videos.length,
          }),
        );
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
      if (timer !== null) {
        window.clearTimeout(timer);
      }
    };
  }, [uploadPhase, activeVideoId, taskTitle, push]);

  const runUploadFlow = async (event?: FormEvent<HTMLFormElement>): Promise<void> => {
    event?.preventDefault();
    if (busy) {
      return;
    }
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
        if (selectedFile) {
          digest = await computeFileFingerprint(selectedFile);
        } else {
          digest = await sha256Hex(selectedName);
        }
      } catch {
        digest = await sha256Hex(selectedName);
      }
      setSha256(digest);
      setHashing(false);
    }
    const filename = selectedName;
    const size = sizeBytes || selectedFile?.size || 0;

    setUploadError(null);
    setUploadProgress(0);
    setPipelineProgress(0);
    setWorkflowId('');
    activeVideoIdRef.current = '';
    setActiveVideoId('');
    setInstantHit(false);
    setUploadMode(null);
    setResumedUpload(false);
    setResumedSkippedParts(0);
    setMultipartTotalParts(0);
    setMultipartCompletedParts(0);
    setUploadedBytes(0);
    setTotalUploadBytes(size);
    setUploadSpeedBps(0);
    setCancelling(false);
    setTaskTitle(trimmedTitle);
    setUploadPhase('requesting');

    let uploadSession;
    try {
      const raw = await api.createVodUpload({
        title: trimmedTitle,
        filename,
        sizeBytes: size,
        sha256: digest,
        enableDrm,
      });
      uploadSession = normalizeUploadSession(raw);
      if (uploadSession.videoId === '') {
        throw new Error('BFF 未返回 videoId');
      }
      if (uploadSession.instantHit) {
        if (uploadSession.resumed) {
          push({
            tone: 'info',
            title: '相同视频正在转码/审核中',
            message: `已复用进行中任务（${uploadSession.videoId}），跳过重复上传与转码`,
          });
        } else {
          push({
            tone: 'success',
            title: 'SHA256 秒传命中',
            message: '云端已存在相同分片，跳过重复上传',
          });
        }
      }
    } catch (error) {
      if (!mountedRef.current) {
        return;
      }
      const message = `申请 MinIO 上传凭证失败：${errorText(error)}`;
      setUploadError(message);
      setUploadPhase('error');
      push({
        tone: 'error',
        title: '创建上传会话失败',
        message,
      });
      return;
    }

    if (!mountedRef.current) {
      return;
    }
    setInstantHit(uploadSession.instantHit);
    activeVideoIdRef.current = uploadSession.videoId;
    setActiveVideoId(uploadSession.videoId);
    const record: UploadedVideoRecord = {
      videoId: uploadSession.videoId,
      title: trimmedTitle,
      filename,
      sizeBytes: size,
      sha256: digest,
      drmEnabled: enableDrm,
      hevcEnabled: enableHevc,
      workflowId: '',
      status: 'uploading',
      createdAtUnix: Math.floor(Date.now() / 1000),
    };
    setUploadedRecords(upsertUploadedVideo(record));

    const multipartUploadId = uploadSession.uploadId ?? '';
    const multipartPartSizeBytes = uploadSession.partSizeBytes ?? 0;
    const multipartTotalParts = uploadSession.totalParts ?? 0;
    const isMultipart =
      uploadSession.uploadMode === 'multipart' &&
      multipartUploadId !== '' &&
      multipartPartSizeBytes > 0 &&
      multipartTotalParts > 0;
    const resumed = isMultipart && uploadSession.resumed === true;
    const skippedParts = resumed
      ? Math.min(
          multipartTotalParts,
          new Set((uploadSession.uploadedParts ?? []).map((part) => part.partNumber)).size,
        )
      : 0;

    if (uploadSession.instantHit && uploadSession.uploadUrl === '') {
      setUploadProgress(100);
      if (uploadSession.resumed) {
        // Attached to an existing in-flight TRANSCODING/AUDITING job for the
        // same owner + fingerprint + size; skip PUT and resume polling status.
        setPipelineProgress(statusToPipelinePercent('transcoding'));
        setCurrentVideoStatus('transcoding');
        setUploadPhase('pipeline');
        return;
      }
      // Backend already has a READY asset with this fingerprint; skip PUT and
      // verify via the real list endpoint.
      setPipelineProgress(statusToPipelinePercent('ready'));
      setCurrentVideoStatus('ready');
      setUploadPhase('pipeline');
      push({
        tone: 'info',
        title: '秒传命中，校验后端媒资状态',
        message: `videoId ${uploadSession.videoId}`,
      });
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
    setMultipartTotalParts(multipartTotalParts);
    setMultipartCompletedParts(skippedParts);
    setTotalUploadBytes(size);
    if (resumed) {
      push({
        tone: 'info',
        title: `断点续传已恢复（已跳过 ${skippedParts} / ${multipartTotalParts} 分片）`,
        message: `继续上传剩余 ${Math.max(0, multipartTotalParts - skippedParts)} 个分片`,
      });
    }

    const controller = new AbortController();
    abortControllerRef.current = controller;
    uploadContextRef.current = isMultipart
      ? {
          videoId: uploadSession.videoId,
          uploadId: multipartUploadId,
          sha256: digest,
          sizeBytes: size,
        }
      : null;
    uploadStartedAtRef.current = Date.now();
    setUploadPhase('uploading');
    setUploadProgress(0);
    let uploadedParts: UploadedPart[] | undefined;
    try {
      if (isMultipart) {
        uploadedParts = await uploadFileMultipart({
          file: selectedFile,
          videoId: uploadSession.videoId,
          uploadId: multipartUploadId,
          partSizeBytes: multipartPartSizeBytes,
          totalParts: multipartTotalParts,
          initialUploadedParts: uploadSession.uploadedParts ?? [],
          sha256: digest,
          signal: controller.signal,
          signParts: async (partNumbers) => {
            const rawParts = await api.signVodUploadParts(
              uploadSession.videoId,
              multipartUploadId,
              partNumbers,
            );
            return normalizeSignVodUploadParts(rawParts);
          },
          onProgress: (snapshot) => {
            if (!mountedRef.current) {
              return;
            }
            setUploadProgress(snapshot.percent);
            setUploadedBytes(snapshot.uploadedBytes);
            setTotalUploadBytes(snapshot.totalBytes);
            setMultipartCompletedParts(snapshot.completedParts);
            setUploadSpeedBps(snapshot.speedBytesPerSec);
          },
        });
      } else {
        await putFileToPresignedUrl(uploadSession.uploadUrl, selectedFile, {
          signal: controller.signal,
          onProgress: (percent) => {
            if (!mountedRef.current) {
              return;
            }
            setUploadProgress(percent);
            const loaded = Math.round((size * percent) / 100);
            setUploadedBytes(loaded);
            const elapsedMs = Math.max(1, Date.now() - uploadStartedAtRef.current);
            setUploadSpeedBps(Math.round((loaded * 1000) / elapsedMs));
          },
        });
      }
      if (mountedRef.current) {
        setUploadProgress(100);
        if (isMultipart) {
          setUploadedBytes(size);
          setMultipartCompletedParts(multipartTotalParts);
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
      if (!mountedRef.current) {
        return;
      }
      const message = `MinIO 预签名直传失败：${errorText(error)}`;
      setUploadError(message);
      setUploadPhase('error');
      setUploadSpeedBps(0);
      push({ tone: 'error', title: 'MinIO 直传失败', message });
      return;
    } finally {
      if (abortControllerRef.current === controller) {
        abortControllerRef.current = null;
      }
      if (uploadContextRef.current?.uploadId === multipartUploadId) {
        uploadContextRef.current = null;
      }
    }

    if (!mountedRef.current) {
      return;
    }
    setUploadPhase('completing');
    let wfId = '';
    let completedStatus: VideoStatus = 'transcoding';
    try {
      const rawDone = await api.completeVodUpload(
        uploadSession.videoId,
        uploadSession.rawObjectKey,
        isMultipart
          ? { uploadId: multipartUploadId, parts: uploadedParts ?? [] }
          : undefined,
      );
      const completed = normalizeCompleteUpload(rawDone);
      wfId = completed.workflowId;
      completedStatus = completed.status;
    } catch (error) {
      if (!mountedRef.current) {
        return;
      }
      const message = `提交后端转码流水线失败：${errorText(error)}`;
      setUploadError(message);
      setUploadPhase('error');
      push({
        tone: 'error',
        title: '完成上传失败',
        message,
      });
      return;
    }
    if (!mountedRef.current) {
      return;
    }
    setWorkflowId(wfId);
    const nextStatus: VideoStatus =
      completedStatus === 'unknown' || completedStatus === 'uploading'
        ? 'transcoding'
        : completedStatus;
    setUploadedRecords(upsertUploadedVideo({ ...record, workflowId: wfId, status: nextStatus }));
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
    if (!controller) {
      return;
    }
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
    if (mountedRef.current) {
      setCancelling(false);
    }
    push({
      tone: 'info',
      title: '已取消上传',
      message:
        context && context.uploadId !== ''
          ? '已中止在途分片并清理 MinIO 临时碎片与本地断点'
          : '已中止在途 MinIO 直传请求',
    });
  }, [push]);

  const handleFileInput = (event: ChangeEvent<HTMLInputElement>): void => {
    const file = event.target.files?.[0];
    event.target.value = '';
    if (file) {
      void acceptFile(file);
    }
  };

  const handleDrop = (event: DragEvent<HTMLDivElement>): void => {
    event.preventDefault();
    setDragActive(false);
    const file = event.dataTransfer.files?.[0];
    if (file) {
      void acceptFile(file);
    }
  };

  const openPicker = (): void => {
    if (busy) {
      push({ tone: 'warning', title: '当前有任务进行中', message: '请等待转码流水线完成' });
      return;
    }
    fileInputRef.current?.click();
  };

  const effectiveStatus = (card: VodCardModel): VideoStatus => {
    return card.status;
  };

  const filteredCards = cards.filter((card) => {
    if (libraryFilter === 'all') {
      return true;
    }
    const status = effectiveStatus(card);
    if (libraryFilter === 'ready') {
      return status === 'ready';
    }
    if (libraryFilter === 'transcoding') {
      return status === 'transcoding' || status === 'uploading';
    }
    return status === 'auditing';
  });

  const pipelinePercent =
    uploadPhase === 'done'
      ? 100
      : uploadPhase === 'pipeline'
        ? Math.round(pipelineProgress)
        : uploadPhase === 'uploading'
          ? Math.max(1, Math.min(20, Math.round(uploadProgress * 0.2)))
          : uploadPhase === 'requesting' || uploadPhase === 'completing'
            ? 1
            : uploadPhase === 'error'
              ? Math.round(pipelineProgress)
              : 0;

  const pipelineSteps = useMemo(() => buildUploadPipelineSteps(enableDrm), [enableDrm]);

  const stepStatus = (index: number, step: UploadPipelineStepDefinition): 'done' | 'active' | 'pending' => {
    if (uploadPhase === 'done' || pipelinePercent >= step.end) {
      return 'done';
    }
    if (uploadPhase === 'idle' || uploadPhase === 'error') {
      return 'pending';
    }
    if (uploadPhase === 'pipeline') {
      return pipelinePercent >= step.start ? 'active' : 'pending';
    }
    if (uploadPhase === 'uploading' || uploadPhase === 'requesting') {
      return index === 0 ? 'active' : 'pending';
    }
    if (uploadPhase === 'completing') {
      return index <= 1 ? 'active' : 'pending';
    }
    return 'pending';
  };

  const stepSubtext = (index: number, status: 'done' | 'active' | 'pending'): string => {
    if (status === 'done') {
      return '已完成';
    }
    if (status === 'pending') {
      return '等待中';
    }
    if (index === 0 && uploadPhase === 'uploading') {
      return uploadMode === 'multipart'
        ? `分片直传中 ${Math.round(uploadProgress)}%`
        : `MinIO 直传中 ${Math.round(uploadProgress)}%`;
    }
    if (index === 0 && uploadPhase === 'requesting') {
      return '申请上传凭证…';
    }
    if (uploadPhase === 'pipeline' && index === 1) {
      return `进行中 ${pipelinePercent}%`;
    }
    return '进行中';
  };

  const copySha = async (): Promise<void> => {
    const ok = await copyToClipboard(sha256);
    push({ tone: ok ? 'success' : 'error', title: ok ? 'SHA256 已复制' : '复制失败' });
  };

  const submitLabel = busy
    ? uploadPhase === 'pipeline'
      ? `流水线执行中 ${pipelinePercent}%`
      : uploadPhase === 'uploading'
        ? uploadMode === 'multipart'
          ? `分片直传中 ${Math.round(uploadProgress)}%`
          : `MinIO 直传中 ${Math.round(uploadProgress)}%`
        : uploadPhase === 'requesting'
          ? '申请上传凭证…'
          : '提交转码…'
    : '提交并开始转码';

  const uploadModeLabel =
    uploadMode === 'multipart'
      ? resumedUpload
        ? '断点续传'
        : 'S3 分片并发直传'
      : uploadMode === 'single'
        ? '单次极速直传'
        : '';

  const filters: Array<{ id: LibraryFilter; label: string }> = [
    { id: 'all', label: '全部' },
    { id: 'ready', label: '已就绪' },
    { id: 'transcoding', label: '转码中' },
    { id: 'auditing', label: '审核中' },
  ];

  return (
    <div className="page upload-page">
      <div className="upload-layout">
        <div className="upload-main-column">
          <div
            id="upload-dropzone"
            className={`panel-card dropzone-card ${dragActive ? 'is-dragging' : ''}`.trim()}
            role="button"
            tabIndex={0}
            aria-label="拖拽或点击选择 MP4 / MOV 视频文件"
            onClick={(event) => {
              if ((event.target as HTMLElement).closest('button')) {
                return;
              }
              openPicker();
            }}
            onKeyDown={(event: KeyboardEvent<HTMLDivElement>) => {
              if (event.key === 'Enter' || event.key === ' ') {
                event.preventDefault();
                openPicker();
              }
            }}
            onDragOver={(event) => {
              event.preventDefault();
              setDragActive(true);
            }}
            onDragLeave={() => setDragActive(false)}
            onDrop={handleDrop}
          >
            <input
              ref={fileInputRef}
              type="file"
              className="sr-only"
              accept="video/mp4,video/quicktime,.mp4,.mov"
              aria-label="选择视频文件"
              onChange={handleFileInput}
            />
            <div className="dropzone-inner">
              <span className="dropzone-icon" aria-hidden="true">
                <CloudUpload size={30} />
              </span>
              <h2 className="dropzone-title">拖拽 MP4 / MOV 视频至此，或点击选择文件</h2>
              <p className="dropzone-subtitle">支持分片断点续传 · SHA256 秒传校验</p>
              <div className="dropzone-actions">
                <button
                  type="button"
                  className="btn btn-primary"
                  disabled={busy}
                  onClick={(event) => {
                    event.stopPropagation();
                    openPicker();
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
                    void applySampleSource();
                  }}
                >
                  {hashing && !selectedFile ? <Spinner size={15} /> : <Wand2 size={15} aria-hidden="true" />}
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
                  <FileVideo size={17} className="selected-file-icon" aria-hidden="true" />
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
                        void copySha();
                      }}
                    >
                      <Copy size={15} aria-hidden="true" />
                    </button>
                  ) : null}
                </div>
              ) : null}
            </div>
          </div>

          <form className="panel-card config-card" onSubmit={(event) => void runUploadFlow(event)}>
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
                  <span className="switch-label">启用 Multi-DRM 加密（CMAF + CBCS）</span>
                  <span className="switch-desc">对 4K 片源启用 Widevine / FairPlay / PlayReady 多终端保护</span>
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
                  <span className="switch-label">注入防录屏双水印（暗水印 + 动态明水印）</span>
                  <span className="switch-desc">Forensic 暗水印嵌入 + 播放端 UID 动态漂移明水印</span>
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
                  <span className="switch-desc">在支持硬解的终端优先下发 HEVC，节省约 32% 带宽</span>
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
              <button type="submit" className="btn btn-primary btn-lg" disabled={busy || hashing}>
                {busy ? <Spinner size={16} /> : <CloudUpload size={17} aria-hidden="true" />}
                <span>{submitLabel}</span>
              </button>
            </div>
          </form>

          <section className="panel-card pipeline-card" aria-label="转码流水线进度">
            <div className="pipeline-head">
              <h2 className="panel-title">
                当前任务：{taskTitle || '等待提交新片源'}
              </h2>
              <span className={`pipeline-percent tabular-nums ${uploadPhase === 'done' ? 'is-done' : ''}`.trim()}>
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
              <div className="pipeline-progress-fill" style={{ width: `${pipelinePercent}%` }} />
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
                    {formatBytes(uploadedBytes)} / {formatBytes(totalUploadBytes || sizeBytes)}
                  </span>
                  <span className="tabular-nums">{formatBytes(uploadSpeedBps)}/s</span>
                  {uploadMode === 'multipart' && resumedUpload ? (
                    <span className="upload-resume-hint">
                      断点续传已恢复（已跳过 {resumedSkippedParts} / {multipartTotalParts} 分片）
                    </span>
                  ) : null}
                  <button
                    type="button"
                    className="btn btn-secondary btn-sm upload-cancel-btn"
                    disabled={cancelling}
                    onClick={() => void cancelUpload()}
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
                      <span className={`pipeline-connector ${status === 'done' ? 'is-done' : ''}`.trim()} aria-hidden="true" />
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
        </div>

        <aside className="panel-card library-card" aria-label="我的点播媒资库">
          <div className="library-head">
            <h2 className="panel-title">
              <ListVideo size={18} aria-hidden="true" />
              <span>我的点播媒资库</span>
            </h2>
            <span className="library-count tabular-nums">{cards.length} 个媒资</span>
          </div>

          <div className="library-filters" role="tablist" aria-label="媒资状态筛选">
            {filters.map((filter) => (
              <button
                key={filter.id}
                type="button"
                role="tab"
                aria-selected={libraryFilter === filter.id}
                className={`library-filter ${libraryFilter === filter.id ? 'is-active' : ''}`.trim()}
                onClick={() => setLibraryFilter(filter.id)}
              >
                {filter.label}
              </button>
            ))}
          </div>

          {libraryError ? (
            <div className="library-note" role="status">
              <CircleAlert size={14} aria-hidden="true" />
              <span>BFF 媒资接口不可用（{libraryError}）</span>
            </div>
          ) : null}

          {libraryLoading && backendVideos.length === 0 ? (
            <div className="library-loading" role="status">
              <Spinner size={16} />
              <span>正在同步媒资库…</span>
            </div>
          ) : filteredCards.length === 0 ? (
            <div className="library-empty">
              <p>当前筛选条件下暂无媒资</p>
            </div>
          ) : (
            <ul className="asset-list">
              {filteredCards.map((card) => {
                const status = effectiveStatus(card);
                const tone = statusTone(status);
                const activePipelineCard = uploadPhase === 'pipeline' && card.id === activeVideoId;
                const label = activePipelineCard
                  ? card.statusLabel
                  : card.statusLabel;
                const ready = status === 'ready';
                return (
                  <li key={card.id} className={`asset-row ${activePipelineCard ? 'is-active-task' : ''}`.trim()}>
                    <div className="asset-cover-wrap">
                      <MediaCover
                        cover={card.cover}
                        className="asset-cover"
                        imageUrl={resolveMinioAssetUrl(card.coverImageUrl)}
                        label={card.title}
                      />
                      <span className="asset-duration tabular-nums">{formatDuration(card.durationSec)}</span>
                    </div>
                    <div className="asset-info">
                      <h3 className="asset-title">{card.title}</h3>
                      <div className="asset-tags">
                        <span>{card.resolution || '4K UHD'}</span>
                        <span>H.265</span>
                        {card.drm ? <span>DRM</span> : null}
                      </div>
                      <div className="asset-status-row">
                        <span className={`asset-status asset-status-${tone}`}>
                          {tone === 'success' ? (
                            <CheckCircle size={13} aria-hidden="true" />
                          ) : tone === 'warning' ? (
                            <Spinner size={12} />
                          ) : tone === 'info' ? (
                            <Clock size={13} aria-hidden="true" />
                          ) : (
                            <CircleAlert size={13} aria-hidden="true" />
                          )}
                          <span>{label}</span>
                        </span>
                      </div>
                    </div>
                    <button
                      type="button"
                      className="btn btn-secondary btn-sm asset-action"
                      onClick={(event: MouseEvent<HTMLButtonElement>) => {
                        event.stopPropagation();
                        if (ready) {
                          navigate(buildVodPath(card.id));
                        } else {
                          push({
                            tone: 'info',
                            title: `任务状态：${label}`,
                            message: '后端 FFmpeg CMAF 打包完成后将自动推进到 READY 可播放',
                          });
                        }
                      }}
                    >
                      {ready ? '进入播放' : '查看详情'}
                    </button>
                  </li>
                );
              })}
            </ul>
          )}
        </aside>
      </div>

      <ToastViewport toasts={toasts} onDismiss={dismiss} />
    </div>
  );
}
