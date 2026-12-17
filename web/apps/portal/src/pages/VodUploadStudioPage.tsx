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
} from 'lucide-react';
import type { RouteMatch } from '../lib/routes.ts';
import { buildVodPath } from '../lib/routes.ts';
import type { UploadedVideoRecord } from '../utils/uploadStore.ts';
import {
  readUploadedVideos,
  uploadedRecordToVideoAsset,
  upsertUploadedVideo,
} from '../utils/uploadStore.ts';
import type { VideoAsset, VideoStatus } from '../lib/types.ts';
import type { VodCardModel } from '../lib/catalog.ts';
import { DEMO_VOD_ASSETS, mergeVodCards } from '../lib/catalog.ts';
import { UPLOAD_DRAFT_KEY, getSafeStorage } from '../lib/sessions.ts';
import { api } from '../lib/api.ts';
import {
  normalizeCompleteUpload,
  normalizeListVodVideos,
  normalizeUploadSession,
} from '../lib/adapters.ts';
import { formatBytes, formatDuration, shortHash } from '../lib/format.ts';
import { copyToClipboard } from '../utils/clipboard.ts';
import { errorText, randomToken, sha256Hex } from '../utils/misc.ts';
import { computeFileFingerprint, shouldUseSampledFingerprint } from '../utils/fileFingerprint.ts';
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

const PIPELINE_STEPS = [
  { id: 1, title: '分片直传 MinIO', start: 0, end: 20, Icon: CloudUpload },
  { id: 2, title: 'FFmpeg 多码率转码', start: 20, end: 65, Icon: Film },
  { id: 3, title: 'Shaka CBCS 加密切片', start: 65, end: 88, Icon: Lock },
  { id: 4, title: '内容安全审核与上架', start: 88, end: 100, Icon: Shield },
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
  const [uploadError, setUploadError] = useState<string | null>(null);
  const [taskTitle, setTaskTitle] = useState('');
  const [workflowId, setWorkflowId] = useState('');
  const [activeVideoId, setActiveVideoId] = useState('');
  const [instantHit, setInstantHit] = useState(false);
  const [degraded, setDegraded] = useState(false);

  const [uploadedRecords, setUploadedRecords] = useState<UploadedVideoRecord[]>(() => readUploadedVideos());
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
      setBackendVideos(normalizeListVodVideos(raw).videos);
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
    return mergeVodCards([...uploadedAssets, ...backendVideos], DEMO_VOD_ASSETS);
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
        const digest = await sha256Hex(`${file.name}:${file.size}:${file.lastModified}`);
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
    try {
      const digest = await sha256Hex(SAMPLE_SOURCE.seedText);
      if (!mountedRef.current) {
        return;
      }
      setSha256(digest);
      push({
        tone: 'info',
        title: '已填充示例片源',
        message: `${SAMPLE_SOURCE.filename} · ${formatBytes(SAMPLE_SOURCE.sizeBytes)} · SHA256 ${shortHash(digest, 16)}`,
      });
    } finally {
      if (mountedRef.current) {
        setHashing(false);
      }
    }
  };

  // Pipeline progress simulation.
  useEffect(() => {
    if (uploadPhase !== 'pipeline') {
      return undefined;
    }
    const timer = window.setInterval(() => {
      setPipelineProgress((prev) => {
        const step = prev < 20 ? 7 : prev < 65 ? 3.6 : prev < 88 ? 2.6 : 2;
        return Math.min(100, prev + step);
      });
    }, 300);
    return () => window.clearInterval(timer);
  }, [uploadPhase]);

  // Completion side effects.
  useEffect(() => {
    if (uploadPhase !== 'pipeline' || pipelineProgress < 100) {
      return;
    }
    setUploadPhase('done');
    setUploadedRecords((prev) => {
      const target = prev.find((item) => item.videoId === activeVideoId);
      if (!target) {
        return prev;
      }
      return upsertUploadedVideo({ ...target, status: 'ready' });
    });
    push({
      tone: 'success',
      title: '转码流水线已完成',
      message: `${taskTitle || '新媒资'} 已通过内容安全审核并上架点播片库`,
    });
    void refreshLibrary();
  }, [uploadPhase, pipelineProgress, activeVideoId, taskTitle, push, refreshLibrary]);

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
      push({ tone: 'warning', title: '请先选择视频文件', message: '可以点击“选择文件”或“一键示例片源”' });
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
    setActiveVideoId('');
    setInstantHit(false);
    setDegraded(false);
    setTaskTitle(trimmedTitle);
    setUploadPhase('requesting');

    let uploadSession;
    let degradedHere = false;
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
        push({
          tone: 'success',
          title: 'SHA256 秒传命中',
          message: '云端已存在相同分片，跳过重复上传',
        });
      }
    } catch (error) {
      degradedHere = true;
      const demoId = `vod_demo_upload_${Date.now().toString(36)}`;
      uploadSession = {
        videoId: demoId,
        instantHit: false,
        uploadUrl: '',
        tusEndpoint: '',
        rawObjectKey: `raw/${demoId}/${filename}`,
        expiresAtUnix: Math.floor(Date.now() / 1000) + 3600,
      };
      push({
        tone: 'warning',
        title: 'BFF 上传接口不可用',
        message: `${errorText(error)}，已切换本地演示上传流水线`,
      });
    }

    if (!mountedRef.current) {
      return;
    }
    setInstantHit(uploadSession.instantHit);
    setActiveVideoId(uploadSession.videoId);
    setUploadPhase('uploading');

    // Simulated chunked upload progress (presigned URL / TUS protocol).
    await new Promise<void>((resolve) => {
      let progress = 0;
      const timer = window.setInterval(() => {
        progress = Math.min(100, progress + 10 + Math.random() * 12);
        if (mountedRef.current) {
          setUploadProgress(Math.round(progress));
        }
        if (progress >= 100) {
          window.clearInterval(timer);
          resolve();
        }
      }, 110);
    });

    if (!mountedRef.current) {
      return;
    }
    setUploadPhase('completing');
    let wfId = '';
    try {
      const rawDone = await api.completeVodUpload(uploadSession.videoId, uploadSession.rawObjectKey);
      const completed = normalizeCompleteUpload(rawDone);
      wfId = completed.workflowId;
      if (wfId === '') {
        wfId = randomToken('wf');
      }
    } catch (error) {
      degradedHere = true;
      wfId = `wf_demo_${Date.now().toString(36)}`;
      push({
        tone: 'warning',
        title: '完成上传接口不可用',
        message: `${errorText(error)}，已启动本地演示 Temporal 工作流`,
      });
    }
    if (!mountedRef.current) {
      return;
    }
    setWorkflowId(wfId);
    setDegraded(degradedHere);
    const record: UploadedVideoRecord = {
      videoId: uploadSession.videoId,
      title: trimmedTitle,
      filename,
      sizeBytes: size,
      sha256: digest,
      drmEnabled: enableDrm,
      hevcEnabled: enableHevc,
      workflowId: wfId,
      status: 'transcoding',
      createdAtUnix: Math.floor(Date.now() / 1000),
    };
    setUploadedRecords(upsertUploadedVideo(record));
    setPipelineProgress(0);
    setUploadPhase('pipeline');
    push({
      tone: 'info',
      title: '已提交 Temporal 转码流水线',
      message: `Workflow ${wfId} · 4 步 DAG 执行中`,
    });
  };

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
    if (uploadPhase === 'pipeline' && card.id === activeVideoId) {
      return pipelineProgress >= 88 ? 'auditing' : 'transcoding';
    }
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
          ? Math.max(1, Math.round(uploadProgress * 0.18))
          : uploadPhase === 'requesting' || uploadPhase === 'completing'
            ? 1
            : 0;

  const stepStatus = (index: number, step: (typeof PIPELINE_STEPS)[number]): 'done' | 'active' | 'pending' => {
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
      return `上传中 ${Math.round(uploadProgress)}%`;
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
        ? `上传分片 ${uploadProgress}%`
        : uploadPhase === 'requesting'
          ? '申请上传凭证…'
          : '提交转码…'
    : '提交并开始转码';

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
                {degraded
                  ? '当前为本地演示流水线（BFF 不可达）'
                  : '提交后由 Temporal 编排 4 步转码流水线'}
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

            <div className="pipeline-steps">
              {PIPELINE_STEPS.map((step, index) => {
                const status = stepStatus(index, step);
                const Icon = step.Icon;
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
                    {index < PIPELINE_STEPS.length - 1 ? (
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
              <span>BFF 媒资接口不可用（{libraryError}），当前展示演示媒资库</span>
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
                  ? pipelineProgress >= 88
                    ? '审核中'
                    : `转码中 ${Math.round(pipelineProgress)}%`
                  : card.statusLabel;
                const ready = status === 'ready';
                return (
                  <li key={card.id} className={`asset-row ${activePipelineCard ? 'is-active-task' : ''}`.trim()}>
                    <div className="asset-cover-wrap">
                      <MediaCover cover={card.cover} className="asset-cover" />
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
                            message: 'Temporal 流水线处理完成后将自动上架可播放',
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
