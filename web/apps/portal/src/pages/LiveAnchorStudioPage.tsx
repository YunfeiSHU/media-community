import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  Camera,
  CameraOff,
  CheckCircle,
  Clock,
  Copy,
  Eye,
  EyeOff,
  Info,
  Mic,
  MicOff,
  Plus,
  Power,
  RefreshCw,
  Settings,
  Shield,
  TriangleAlert,
  Users,
  Volume2,
  VolumeX,
  X,
  Zap,
} from 'lucide-react';
import type { RouteMatch } from '../lib/routes.ts';
import type { LiveRoom } from '../lib/types.ts';
import type { LiveRoomUiState, MicApplicant, MicSeat } from '../lib/liveState.ts';
import {
  MAX_MIC_SEATS,
  approveApplicant,
  applyForMic,
  createInitialRoomState,
  ignoreApplicant,
  removeSeat,
  toggleSeatMic,
} from '../lib/liveState.ts';
import { api } from '../lib/api.ts';
import { normalizeCreateLiveRoomResponse } from '../lib/adapters.ts';
import { getSafeStorage, rememberCreatedRoom } from '../lib/sessions.ts';
import { formatClock } from '../lib/format.ts';
import { computePkProgress } from '@media/player-sdk';
import { LivePreviewCanvas } from '../components/LivePreviewCanvas.tsx';
import { Avatar } from '../components/Avatar.tsx';
import { Modal } from '../components/Modal.tsx';
import { ToastViewport, useToast } from '../components/Toast.tsx';
import { Spinner } from '../components/ui.tsx';
import { copyToClipboard } from '../utils/clipboard.ts';
import { errorText, formatCompactK, maskSecret, randomToken } from '../utils/misc.ts';

export interface LiveAnchorStudioPageProps {
  route: RouteMatch;
  navigate: (to: string, options?: { replace?: boolean }) => void;
  reducedMotion: boolean;
}

const EXTRA_APPLICANTS = [
  { uid: 'uid_qingning', name: '青柠', level: 22 },
  { uid: 'uid_beian', name: '北岸', level: 17 },
  { uid: 'uid_nanfeng', name: '南风', level: 29 },
  { uid: 'uid_muzi', name: '木子', level: 12 },
];

function buildLocalRoom(title: string, maxMicSlots: number, startedAtUnix: number): LiveRoom {
  const roomId = `room_${Math.floor(883000 + Math.random() * 9000)}`;
  return {
    roomId,
    anchorUid: 'uid_host',
    title,
    streamKey: `sk_${randomToken('live').slice(3, 18)}`,
    status: 'live',
    srsApp: 'live',
    srsStream: roomId,
    livekitRoomName: `lk_${roomId}`,
    egressId: `eg_${roomId.slice(-6)}`,
    dvrVideoId: '',
    maxMicSlots,
    activeMicUids: ['uid_host', 'uid_cohost'],
    startedAtUnix,
  };
}

export function LiveAnchorStudioPage({ reducedMotion }: LiveAnchorStudioPageProps) {
  const { toasts, push, dismiss } = useToast();
  const startedInitial = useMemo(() => Math.floor(Date.now() / 1000) - 2538, []);
  const [roomTitle, setRoomTitle] = useState('深夜巅峰连麦 · 声优PK对决');
  const [maxMicSlots, setMaxMicSlots] = useState(9);
  const [room, setRoom] = useState<LiveRoom>(() => ({
    roomId: 'room_882941',
    anchorUid: 'uid_host',
    title: '深夜巅峰连麦 · 声优PK对决',
    streamKey: 'sk_demo_882941_stream',
    status: 'live',
    srsApp: 'live',
    srsStream: 'room_882941',
    livekitRoomName: 'lk_room_882941',
    egressId: 'eg_882941',
    dvrVideoId: '',
    maxMicSlots: 9,
    activeMicUids: ['uid_host', 'uid_cohost'],
    startedAtUnix: startedInitial,
  }));
  const [pushUrl, setPushUrl] = useState('rtmp://localhost:1935/live/room_882941');
  const [creatingRoom, setCreatingRoom] = useState(false);
  const [showKey, setShowKey] = useState(false);
  const [live, setLive] = useState(true);
  const [elapsed, setElapsed] = useState(2538);

  const [roomState, setRoomState] = useState<LiveRoomUiState>(() => {
    let state = createInitialRoomState('林晨', '沐沐');
    for (const applicant of EXTRA_APPLICANTS) {
      state = applyForMic(state, applicant);
    }
    return state;
  });

  const [micOn, setMicOn] = useState(true);
  const [cameraOn, setCameraOn] = useState(true);
  const [speakerOn, setSpeakerOn] = useState(true);
  const [volume, setVolume] = useState(0.75);
  const [telemetry, setTelemetry] = useState({ fps: 60, bitrate: 6000, rtt: 28 });

  const [pkActive, setPkActive] = useState(false);
  const [pkCountdown, setPkCountdown] = useState(300);
  const [pkHome, setPkHome] = useState(142800);
  const [pkAway, setPkAway] = useState(103400);
  const [pkResult, setPkResult] = useState<string | null>(null);

  const [emergencyOpen, setEmergencyOpen] = useState(false);
  const [emergencyCountdown, setEmergencyCountdown] = useState<number | null>(null);
  const [emergencyElapsed, setEmergencyElapsed] = useState<string | null>(null);

  const closeTimerRef = useRef<number | null>(null);

  useEffect(() => {
    return () => {
      if (closeTimerRef.current !== null) {
        window.clearTimeout(closeTimerRef.current);
      }
    };
  }, []);

  // Live elapsed timer + telemetry jitter.
  useEffect(() => {
    if (!live) {
      return undefined;
    }
    const clock = window.setInterval(() => {
      setElapsed((prev) => prev + 1);
    }, 1000);
    const telemetryTimer = window.setInterval(() => {
      setTelemetry({
        fps: Math.random() > 0.25 ? 60 : 59,
        bitrate: 5960 + Math.floor(Math.random() * 90),
        rtt: 22 + Math.floor(Math.random() * 16),
      });
    }, 1600);
    return () => {
      window.clearInterval(clock);
      window.clearInterval(telemetryTimer);
    };
  }, [live]);

  // 5-minute PK countdown and score drift.
  useEffect(() => {
    if (!pkActive) {
      return undefined;
    }
    const timer = window.setInterval(() => {
      setPkCountdown((prev) => Math.max(0, prev - 1));
      setPkHome((prev) => prev + 90 + Math.floor(Math.random() * 320));
      setPkAway((prev) => prev + 70 + Math.floor(Math.random() * 280));
    }, 1000);
    return () => window.clearInterval(timer);
  }, [pkActive]);

  useEffect(() => {
    if (pkActive && pkCountdown <= 0) {
      setPkActive(false);
      const winner = pkHome >= pkAway ? '红方 林晨' : '蓝方 沐沐';
      setPkResult(`${winner} 胜出 · ${formatCompactK(pkHome)} : ${formatCompactK(pkAway)}`);
      push({
        tone: 'info',
        title: '5 分钟 PK 已结束',
        message: `${winner} 胜出（${formatCompactK(pkHome)} : ${formatCompactK(pkAway)}）`,
      });
    }
  }, [pkActive, pkCountdown, pkHome, pkAway, push]);

  // 3-second emergency cut-off drill.
  useEffect(() => {
    if (emergencyCountdown === null) {
      return undefined;
    }
    if (emergencyCountdown <= 0) {
      setEmergencyCountdown(null);
      setEmergencyElapsed('1.8');
      setLive(false);
      setPkActive(false);
      push({
        tone: 'error',
        title: '紧急断流演练完成',
        message: 'SRS 推流与 Egress 混流已熔断（耗时 1.8s ≤ 3s），内容安全状态已标记',
      });
      return undefined;
    }
    const timer = window.setTimeout(() => {
      setEmergencyCountdown((prev) => (prev === null ? null : prev - 1));
    }, 800);
    return () => window.clearTimeout(timer);
  }, [emergencyCountdown, push]);

  const handleCreateRoom = async (): Promise<void> => {
    if (creatingRoom) {
      return;
    }
    const trimmedTitle = roomTitle.trim() || '未命名直播间';
    setCreatingRoom(true);
    try {
      const raw = await api.createLiveRoom({ title: trimmedTitle, maxMicSlots });
      const created = normalizeCreateLiveRoomResponse(raw);
      if (created.room.roomId === '') {
        throw new Error('BFF 未返回 roomId');
      }
      const nextPush = created.pushUrl || `rtmp://localhost:1935/live/${created.room.roomId}`;
      const nextKey = created.room.streamKey || `sk_${randomToken('live').slice(3, 18)}`;
      const now = Math.floor(Date.now() / 1000);
      const nextRoom: LiveRoom = {
        ...created.room,
        title: created.room.title || trimmedTitle,
        streamKey: nextKey,
        status: created.room.status === 'unknown' || created.room.status === 'idle' ? 'live' : created.room.status,
        srsApp: created.room.srsApp || 'live',
        srsStream: created.room.srsStream || created.room.roomId,
        livekitRoomName: created.room.livekitRoomName || `lk_${created.room.roomId}`,
        maxMicSlots,
        startedAtUnix: created.room.startedAtUnix || now,
      };
      setRoom(nextRoom);
      setRoomTitle(nextRoom.title);
      setPushUrl(nextPush);
      setShowKey(false);
      setLive(true);
      setElapsed(0);
      setEmergencyElapsed(null);
      setPkActive(false);
      setPkCountdown(300);
      rememberCreatedRoom(getSafeStorage(), nextRoom);
      push({
        tone: 'success',
        title: '直播间已创建',
        message: `房号 ${nextRoom.roomId} · RTMP 推流地址与密钥已生成`,
      });
    } catch (error) {
      const now = Math.floor(Date.now() / 1000);
      const fallback = buildLocalRoom(trimmedTitle, maxMicSlots, now);
      setRoom(fallback);
      setRoomTitle(fallback.title);
      setPushUrl(`rtmp://localhost:1935/live/${fallback.roomId}`);
      setShowKey(false);
      setLive(true);
      setElapsed(0);
      setEmergencyElapsed(null);
      setPkActive(false);
      setPkCountdown(300);
      rememberCreatedRoom(getSafeStorage(), fallback);
      push({
        tone: 'warning',
        title: 'BFF 创建房间失败',
        message: `${errorText(error)}，已生成本地演示推流地址与密钥`,
      });
    } finally {
      setCreatingRoom(false);
    }
  };

  const handleCopy = async (label: string, value: string): Promise<void> => {
    const ok = await copyToClipboard(value);
    push({
      tone: ok ? 'success' : 'error',
      title: ok ? `${label}已复制` : `${label}复制失败`,
      message: ok ? undefined : '请手动选择并复制输入框内容',
    });
  };

  const handleApprove = (applicant: MicApplicant): void => {
    const result = approveApplicant(roomState, applicant.uid);
    if (!result.approved) {
      push({ tone: 'warning', title: '无法同意上麦', message: result.reason });
      return;
    }
    setRoomState(result.state);
    push({ tone: 'success', title: `${applicant.name} 已上麦`, message: '已下发 LiveKit 推流权限' });
  };

  const handleIgnore = (applicant: MicApplicant): void => {
    setRoomState((prev) => ignoreApplicant(prev, applicant.uid));
    push({ tone: 'info', title: `已忽略 ${applicant.name} 的连麦申请` });
  };

  const handleToggleSeatMic = (seat: MicSeat): void => {
    setRoomState((prev) => toggleSeatMic(prev, seat.uid));
  };

  const handleRemoveSeat = (seat: MicSeat): void => {
    setRoomState((prev) => removeSeat(prev, seat.uid));
    push({ tone: 'info', title: `${seat.name} 已下麦` });
  };

  const handleTogglePk = (): void => {
    if (pkActive) {
      setPkActive(false);
      setPkResult('PK 演练已提前结束');
      push({ tone: 'info', title: '已结束 5 分钟 PK 演练' });
      return;
    }
    setPkActive(true);
    setPkCountdown(300);
    setPkResult(null);
    push({ tone: 'info', title: '已开启 5 分钟 PK 演练', message: '红方 林晨 VS 蓝方 沐沐' });
  };

  const handleToggleLive = (): void => {
    if (emergencyCountdown !== null) {
      return;
    }
    if (live) {
      setLive(false);
      setPkActive(false);
      push({ tone: 'info', title: '已结束下播', message: 'DVR 录制已归档，RTMP 推流已断开' });
      return;
    }
    setLive(true);
    setElapsed(0);
    setEmergencyElapsed(null);
    push({ tone: 'success', title: '已开始直播', message: 'RTMP 推流已就绪，Egress 混流已开启' });
  };

  const startEmergencyDrill = (): void => {
    setEmergencyOpen(false);
    if (emergencyCountdown !== null) {
      return;
    }
    if (!live) {
      push({ tone: 'warning', title: '当前未在直播中', message: '请先开始直播后再执行紧急断流演练' });
      return;
    }
    setEmergencyCountdown(3);
    push({ tone: 'warning', title: '紧急断流演练已启动', message: '将在 3 秒内熔断 SRS 推流与 Egress 混流' });
  };

  const pct = computePkProgress(pkHome, pkAway);
  const seats = roomState.seats;
  const pendingApplicants = roomState.applicants.filter((item) => item.status === 'pending');
  const safetyLabel =
    emergencyCountdown !== null
      ? `熔断中 ${emergencyCountdown}s`
      : !live
        ? '已断流'
        : pkActive
          ? 'PK 演练中'
          : '正常';
  const safetyTone =
    emergencyCountdown !== null ? 'warning' : !live ? 'danger' : pkActive ? 'info' : 'success';

  return (
    <div className="page studio-page">
      <div className="studio-layout">
        <div className="studio-left">
          <section className="panel-card preview-card" aria-label="LiveKit 实时预览与遥测">
            <div className="studio-preview-stage">
              <LivePreviewCanvas
                split
                seed={`studio-${room.roomId}`}
                playing={live && emergencyCountdown === null}
                reducedMotion={reducedMotion}
              />
              <div className="studio-preview-overlays">
                <div className="studio-preview-top">
                  <span className={`preview-status-pill ${live ? '' : 'is-offline'}`.trim()}>
                    <span className="live-dot" aria-hidden="true" />
                    <span>{live ? 'LIVE · 低延迟连麦模式 (LiveKit <500ms)' : 'OFFLINE · 直播已结束'}</span>
                  </span>
                  <span className="preview-telemetry tabular-nums">
                    {telemetry.fps} FPS · {telemetry.bitrate} kbps · RTT {telemetry.rtt}ms
                  </span>
                </div>
                <div className="studio-preview-labels" aria-hidden="true">
                  <span>主播：林晨</span>
                  <span>主播：沐沐</span>
                </div>
                {!live ? (
                  <div className="studio-offline-mask">
                    <Power size={30} aria-hidden="true" />
                    <span>{emergencyCountdown !== null ? `正在熔断推流… ${emergencyCountdown}s` : '直播已结束'}</span>
                  </div>
                ) : null}
              </div>
            </div>

            <div className="studio-preview-controls">
              <div className="preview-control-left">
                <button
                  type="button"
                  className={`icon-button preview-control-btn ${micOn ? 'is-on' : 'is-off'}`.trim()}
                  aria-label={micOn ? '关闭麦克风' : '开启麦克风'}
                  aria-pressed={micOn}
                  onClick={() => setMicOn((prev) => !prev)}
                >
                  {micOn ? <Mic size={18} aria-hidden="true" /> : <MicOff size={18} aria-hidden="true" />}
                </button>
                <button
                  type="button"
                  className={`icon-button preview-control-btn ${cameraOn ? 'is-on' : 'is-off'}`.trim()}
                  aria-label={cameraOn ? '关闭摄像头' : '开启摄像头'}
                  aria-pressed={cameraOn}
                  onClick={() => setCameraOn((prev) => !prev)}
                >
                  {cameraOn ? <Camera size={18} aria-hidden="true" /> : <CameraOff size={18} aria-hidden="true" />}
                </button>
                <button
                  type="button"
                  className={`icon-button preview-control-btn ${speakerOn ? 'is-on' : 'is-off'}`.trim()}
                  aria-label={speakerOn ? '静音监听' : '开启监听'}
                  aria-pressed={speakerOn}
                  onClick={() => setSpeakerOn((prev) => !prev)}
                >
                  {speakerOn ? <Volume2 size={18} aria-hidden="true" /> : <VolumeX size={18} aria-hidden="true" />}
                </button>
                <input
                  type="range"
                  className="volume-slider preview-volume"
                  min={0}
                  max={1}
                  step={0.05}
                  value={speakerOn ? volume : 0}
                  aria-label="监听音量"
                  onChange={(event) => {
                    const next = Number(event.target.value);
                    setVolume(next);
                    setSpeakerOn(next > 0);
                  }}
                />
                <button
                  type="button"
                  className="icon-button preview-control-btn"
                  aria-label="音频与推流设置"
                  onClick={() => push({ tone: 'info', title: 'LiveKit 采集设备已就绪', message: '当前使用默认麦克风与摄像头（60 FPS · 6000 kbps）' })}
                >
                  <Settings size={18} aria-hidden="true" />
                </button>
              </div>
              <div className="preview-control-right">
                <button
                  type="button"
                  className="btn btn-cyan btn-sm"
                  onClick={handleTogglePk}
                  disabled={!live || emergencyCountdown !== null}
                >
                  <Zap size={15} aria-hidden="true" />
                  <span>{pkActive ? '结束连麦 PK' : '发起连麦 PK'}</span>
                </button>
                <button
                  type="button"
                  className={`btn btn-sm ${live ? 'btn-primary' : 'btn-success'}`.trim()}
                  onClick={handleToggleLive}
                  disabled={emergencyCountdown !== null}
                >
                  <Power size={15} aria-hidden="true" />
                  <span>{live ? '结束下播' : '开始直播'}</span>
                </button>
              </div>
            </div>
          </section>

          <section className="panel-card room-card" aria-label="开播房间与推流参数">
            <div className="panel-head-row">
              <h2 className="panel-title">开播房间与推流参数</h2>
              <div className="room-card-actions">
                <span className="room-id-chip tabular-nums">房号 {room.roomId.replace(/^room_/, '')}</span>
                <button
                  type="button"
                  className="btn btn-secondary btn-sm"
                  onClick={() => void handleCreateRoom()}
                  disabled={creatingRoom}
                >
                  {creatingRoom ? <Spinner size={14} /> : <Plus size={15} aria-hidden="true" />}
                  <span>{creatingRoom ? '创建中…' : '创建房间'}</span>
                </button>
              </div>
            </div>

            <div className="room-form-grid">
              <div className="form-field form-field-title">
                <label className="field-label" htmlFor="studio-room-title">
                  房间标题
                </label>
                <input
                  id="studio-room-title"
                  type="text"
                  className="text-input"
                  value={roomTitle}
                  maxLength={60}
                  onChange={(event) => setRoomTitle(event.target.value)}
                  placeholder="输入直播间标题"
                />
              </div>

              <div className="form-field">
                <span className="field-label">最大连麦席位</span>
                <div className="slot-options" role="group" aria-label="最大连麦席位">
                  {[4, 9].map((slots) => (
                    <button
                      key={slots}
                      type="button"
                      className={`slot-option ${maxMicSlots === slots ? 'is-active' : ''}`.trim()}
                      aria-pressed={maxMicSlots === slots}
                      onClick={() => setMaxMicSlots(slots)}
                    >
                      {slots} 席位
                    </button>
                  ))}
                </div>
              </div>

              <div className="form-field">
                <label className="field-label" htmlFor="studio-push-url">
                  RTMP 推流地址
                </label>
                <div className="copy-input-row">
                  <input
                    id="studio-push-url"
                    type="text"
                    className="text-input copy-input tabular-nums"
                    value={pushUrl}
                    readOnly
                  />
                  <button
                    type="button"
                    className="btn btn-secondary btn-sm copy-btn"
                    onClick={() => void handleCopy('RTMP 推流地址', pushUrl)}
                  >
                    <Copy size={14} aria-hidden="true" />
                    <span>一键复制</span>
                  </button>
                </div>
              </div>

              <div className="form-field">
                <label className="field-label" htmlFor="studio-stream-key">
                  推流密钥
                </label>
                <div className="copy-input-row">
                  <input
                    id="studio-stream-key"
                    type="text"
                    className="text-input copy-input tabular-nums"
                    value={showKey ? room.streamKey : maskSecret(room.streamKey)}
                    readOnly
                  />
                  <button
                    type="button"
                    className="icon-button"
                    aria-label={showKey ? '隐藏推流密钥' : '显示推流密钥'}
                    onClick={() => setShowKey((prev) => !prev)}
                  >
                    {showKey ? <EyeOff size={17} aria-hidden="true" /> : <Eye size={17} aria-hidden="true" />}
                  </button>
                  <button
                    type="button"
                    className="btn btn-secondary btn-sm copy-btn"
                    onClick={() => void handleCopy('推流密钥', room.streamKey)}
                  >
                    <Copy size={14} aria-hidden="true" />
                    <span>一键复制</span>
                  </button>
                </div>
              </div>
            </div>

            <div className="room-status-row">
              <span className={`egress-chip ${live ? 'is-ok' : 'is-off'}`.trim()}>
                {live ? <CheckCircle size={15} aria-hidden="true" /> : <X size={15} aria-hidden="true" />}
                <span>{live ? 'Egress 混流回推 SRS 正常' : 'Egress 混流已停止'}</span>
              </span>
              <span className="room-elapsed tabular-nums">
                {live ? `已播 ${formatClock(elapsed)}` : '未开播'}
              </span>
              <button
                type="button"
                className="btn btn-secondary btn-sm room-refresh-btn"
                onClick={() => void handleCreateRoom()}
                disabled={creatingRoom}
              >
                <RefreshCw size={14} aria-hidden="true" />
                <span>重建房间</span>
              </button>
            </div>
          </section>
        </div>

        <div className="studio-right">
          <section className="panel-card seats-card" aria-label="连麦席位与申请队列">
            <div className="panel-head-row">
              <h2 className="panel-title">
                连麦席位与申请队列
                <span className="seats-count tabular-nums">
                  （{seats.length}/{MAX_MIC_SEATS}）
                </span>
              </h2>
              <button
                type="button"
                className="icon-button"
                aria-label="连麦设置"
                onClick={() => push({ tone: 'info', title: '连麦席位上限 9 席', message: '支持 720P 视频与 48kHz 音频连麦，超过 9 席将拒绝审批' })}
              >
                <Settings size={17} aria-hidden="true" />
              </button>
            </div>

            <div className="seat-scroll">
              <ul className="studio-seat-list">
                {seats.map((seat) => (
                  <li key={seat.uid} className="studio-seat-card">
                    <Avatar
                      name={seat.name}
                      hue={seat.role === 'host' ? 345 : seat.role === 'cohost' ? 205 : 150}
                      size={40}
                    />
                    <div className="studio-seat-info">
                      <div className="studio-seat-name-row">
                        <span className="studio-seat-name">{seat.name}</span>
                        <span className="studio-seat-role">
                          {seat.uid === 'uid_host' ? '房主' : seat.role === 'cohost' ? '连麦中' : '连麦嘉宾'}
                        </span>
                      </div>
                      <div className={`mic-bars ${seat.micEnabled ? 'is-on' : 'is-muted'}`.trim()} aria-hidden="true">
                        {Array.from({ length: 6 }, (_, index) => (
                          <span key={index} style={{ animationDelay: `${index * 90}ms` }} />
                        ))}
                      </div>
                    </div>
                    {seat.uid === 'uid_host' ? (
                      <span className="seat-host-mic is-on" aria-label="房主麦克风已开启">
                        <Mic size={17} aria-hidden="true" />
                      </span>
                    ) : (
                      <div className="studio-seat-actions">
                        <button
                          type="button"
                          className="btn btn-secondary btn-xs"
                          aria-label={seat.micEnabled ? `闭麦 ${seat.name}` : `开麦 ${seat.name}`}
                          onClick={() => handleToggleSeatMic(seat)}
                        >
                          {seat.micEnabled ? <MicOff size={14} aria-hidden="true" /> : <Mic size={14} aria-hidden="true" />}
                          <span>{seat.micEnabled ? '闭麦' : '开麦'}</span>
                        </button>
                        <button
                          type="button"
                          className="btn btn-secondary btn-xs"
                          aria-label={`下麦 ${seat.name}`}
                          onClick={() => handleRemoveSeat(seat)}
                        >
                          <span>下麦</span>
                        </button>
                      </div>
                    )}
                  </li>
                ))}
              </ul>

              <div className="applicant-head">
                <h3>
                  <Users size={14} aria-hidden="true" /> 申请队列（{pendingApplicants.length}）
                </h3>
                <span>最多 {MAX_MIC_SEATS} 席</span>
              </div>

              {pendingApplicants.length === 0 ? (
                <p className="studio-empty">暂无新的连麦申请</p>
              ) : (
                <ul className="studio-applicant-list">
                  {pendingApplicants.map((applicant) => (
                    <li key={applicant.uid} className="studio-applicant-card">
                      <Avatar name={applicant.name} hue={(applicant.level * 37) % 360} size={38} />
                      <div className="studio-applicant-info">
                        <span className="studio-applicant-name">
                          {applicant.name}
                          <span className="level-chip tabular-nums">Lv.{applicant.level}</span>
                        </span>
                        <span className="studio-applicant-note">{applicant.note || '申请上麦'}</span>
                      </div>
                      <div className="studio-applicant-actions">
                        <button
                          type="button"
                          className="btn btn-accent-soft btn-xs"
                          aria-label={`同意 ${applicant.name} 上麦`}
                          onClick={() => handleApprove(applicant)}
                        >
                          <CheckCircle size={14} aria-hidden="true" />
                          <span>同意上麦</span>
                        </button>
                        <button
                          type="button"
                          className="btn btn-secondary btn-xs"
                          aria-label={`忽略 ${applicant.name} 的申请`}
                          onClick={() => handleIgnore(applicant)}
                        >
                          <span>忽略</span>
                        </button>
                      </div>
                    </li>
                  ))}
                </ul>
              )}
            </div>
          </section>

          <section className="panel-card pk-safety-card" aria-label="PK 对战与安全控流">
            <h2 className="panel-title">PK 对战与安全控流</h2>

            <div className="pk-control-row">
              <div>
                <span className="field-label">PK 对战模式</span>
                <div className="pk-mode-sub">5 分钟一局 · 能量值实时累加</div>
              </div>
              <button
                type="button"
                className={`btn btn-sm pk-toggle-btn ${pkActive ? 'btn-cyan' : 'btn-secondary'}`.trim()}
                onClick={handleTogglePk}
                disabled={!live || emergencyCountdown !== null}
              >
                <Zap size={14} aria-hidden="true" />
                <span>{pkActive ? '结束 5 分钟 PK' : '开启 5 分钟 PK'}</span>
              </button>
            </div>

            <div className="studio-pk-card">
              <div className="studio-pk-score">
                <div className="studio-pk-side is-home">
                  <span className="studio-pk-name">RED</span>
                  <span className="studio-pk-value tabular-nums">{formatCompactK(pkHome)}</span>
                </div>
                <div className="studio-pk-timer">
                  <span className="pk-countdown tabular-nums">{formatClock(pkCountdown)}</span>
                  <span className="studio-pk-vs">VS</span>
                </div>
                <div className="studio-pk-side is-away">
                  <span className="studio-pk-name">BLUE</span>
                  <span className="studio-pk-value tabular-nums">{formatCompactK(pkAway)}</span>
                </div>
              </div>
              <div className="pk-track studio-pk-track">
                <div
                  className="pk-bar pk-bar-home"
                  style={{ width: `${pct.homePercent}%`, background: pct.homeColor }}
                />
                <div
                  className="pk-bar pk-bar-away"
                  style={{ width: `${pct.awayPercent}%`, background: pct.awayColor }}
                />
              </div>
              {pkResult ? <div className="pk-result-line">{pkResult}</div> : null}
            </div>

            <div className="safety-row">
              <span className="field-label">内容安全状态</span>
              <span className={`safety-badge safety-${safetyTone}`}>
                <Shield size={14} aria-hidden="true" />
                <span>{safetyLabel}</span>
              </span>
            </div>

            <button
              type="button"
              className="btn btn-danger-outline emergency-btn"
              onClick={() => setEmergencyOpen(true)}
              disabled={!live || emergencyCountdown !== null}
              aria-busy={emergencyCountdown !== null}
            >
              {emergencyCountdown !== null ? (
                <>
                  <Spinner size={16} />
                  <span>断流熔断中… {emergencyCountdown}s</span>
                </>
              ) : (
                <>
                  <TriangleAlert size={16} aria-hidden="true" />
                  <span>紧急断流（≤3s 熔断）</span>
                </>
              )}
            </button>
            {emergencyElapsed ? (
              <div className="emergency-result">
                <Info size={13} aria-hidden="true" />
                <span>上次熔断耗时 {emergencyElapsed}s（目标 ≤ 3s）</span>
              </div>
            ) : null}
          </section>
        </div>
      </div>

      <Modal
        open={emergencyOpen}
        title="紧急断流演练"
        onClose={() => setEmergencyOpen(false)}
        footer={
          <>
            <button type="button" className="btn btn-secondary" onClick={() => setEmergencyOpen(false)}>
              取消
            </button>
            <button type="button" className="btn btn-danger" onClick={startEmergencyDrill}>
              <TriangleAlert size={15} aria-hidden="true" />
              <span>立即熔断</span>
            </button>
          </>
        }
      >
        <div className="modal-info-list">
          <p>确认执行紧急断流演练？系统将在 3 秒内完成以下熔断动作：</p>
          <ul>
            <li>断开 RTMP 推流并通知 SRS 关闭房间 {room.roomId}</li>
            <li>停止 Egress 混流录制并回写 DVR 媒资</li>
            <li>中止进行中的连麦 PK 与 RTC 会话</li>
            <li>内容安全状态标记为「已断流」，可在结束后重新开播</li>
          </ul>
        </div>
      </Modal>

      <ToastViewport toasts={toasts} onDismiss={dismiss} />
    </div>
  );
}
