/**
 * Presentational panels, level meter and sessionStorage credential helpers
 * extracted from `LinkMicStudioPage.tsx` (REQ-12.3).
 */

import type { ChangeEvent, ReactNode } from 'react';
import {
  ArrowLeft,
  Check,
  Copy,
  Mic,
  MicOff,
  Square,
  TriangleAlert,
  Upload,
  Volume2,
} from 'lucide-react';
import { buildLivePath } from '../../lib/routes.ts';
import type { JoinLinkMicResult } from '../../lib/types.ts';
import { formatMicSlotSummary, type LiveRoomUiState } from '../../lib/liveState.ts';
import {
  isLinkMicPeerGuestId,
  resolveLinkMicStorageKey,
  type LinkMicAudioProcessingOptions,
  type LinkMicRtcSnapshot,
} from '../../lib/linkMicRtc.ts';
import { Avatar } from '../Avatar.tsx';

export interface StoredLinkMicCredential extends JoinLinkMicResult {
  roomId: string;
}

export interface RoomOption {
  roomId: string;
  title: string;
  live: boolean;
}

export interface RoomMeta {
  roomId: string;
  title: string;
  anchorUid: string;
  maxMicSlots: number;
}

export const AUDIO_PROCESSING_OPTIONS: ReadonlyArray<{
  key: keyof LinkMicAudioProcessingOptions;
  label: string;
}> = [
  { key: 'echoCancellation', label: '回声消除 AEC' },
  { key: 'noiseSuppression', label: '降噪 NS' },
  { key: 'autoGainControl', label: '自动增益 AGC' },
];

export const DEFAULT_SELF_LINK_MIC_UID = 'guest';

function getSessionStorage(): Storage | null {
  try {
    return typeof window !== 'undefined' ? window.sessionStorage : null;
  } catch {
    return null;
  }
}

function linkMicStorageKey(
  roomId: string,
  guestId: string = DEFAULT_SELF_LINK_MIC_UID,
): string {
  const key = resolveLinkMicStorageKey(roomId, guestId);
  return key !== '' ? key : `media_portal_linkmic:${roomId.trim()}`;
}

export function readStoredLinkMicCredential(
  roomId: string,
  guestId: string = DEFAULT_SELF_LINK_MIC_UID,
): StoredLinkMicCredential | null {
  const id = roomId.trim();
  const storage = getSessionStorage();
  if (id === '' || !storage) return null;
  try {
    const raw = storage.getItem(linkMicStorageKey(id, guestId));
    if (!raw) return null;
    const parsed = JSON.parse(raw) as Partial<StoredLinkMicCredential> | null;
    const livekitRoomName =
      typeof parsed?.livekitRoomName === 'string' ? parsed.livekitRoomName.trim() : '';
    const rtcToken = typeof parsed?.rtcToken === 'string' ? parsed.rtcToken.trim() : '';
    if (livekitRoomName === '' || rtcToken === '') return null;
    return {
      roomId:
        typeof parsed?.roomId === 'string' && parsed.roomId.trim() !== ''
          ? parsed.roomId
          : id,
      livekitRoomName,
      rtcToken,
    };
  } catch {
    return null;
  }
}

export function writeStoredLinkMicCredential(
  roomId: string,
  credential: JoinLinkMicResult,
  guestId: string = DEFAULT_SELF_LINK_MIC_UID,
): void {
  const id = roomId.trim();
  const storage = getSessionStorage();
  if (id === '' || !storage) return;
  try {
    storage.setItem(
      linkMicStorageKey(id, guestId),
      JSON.stringify({
        roomId: id,
        livekitRoomName: credential.livekitRoomName,
        rtcToken: credential.rtcToken,
      }),
    );
  } catch {
    // Non-fatal.
  }
}

export function removeStoredLinkMicCredential(
  roomId: string,
  guestId: string = DEFAULT_SELF_LINK_MIC_UID,
): void {
  const id = roomId.trim();
  const storage = getSessionStorage();
  if (id === '' || !storage) return;
  try {
    storage.removeItem(linkMicStorageKey(id, guestId));
  } catch {
    // Non-fatal.
  }
}

export function LevelMeter({
  value,
  label,
  tone,
}: {
  value: number;
  label: string;
  tone: 'cyan' | 'emerald';
}) {
  const normalized = Number.isFinite(value)
    ? Math.max(0, Math.min(100, Math.round(value)))
    : 0;
  const segments = 24;
  const lit = Math.round((normalized / 100) * segments);
  return (
    <div
      className={`lms-meter lms-meter-${tone}`}
      role="meter"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={normalized}
    >
      {Array.from({ length: segments }, (_, index) => (
        <span
          key={index}
          className={`lms-meter-seg ${index < lit ? 'is-lit' : ''}`.trim()}
        />
      ))}
    </div>
  );
}

export interface LinkMicStudioBodyProps {
  effectiveRoomId: string;
  selectedRoomId: string;
  selectableRooms: readonly RoomOption[];
  rtcSnapshot: LinkMicRtcSnapshot;
  rtcStatusLabel: string;
  identityLabel: string;
  liveState: LiveRoomUiState;
  maxMicSlots: number;
  primaryAction: ReactNode;
  requireApproval: boolean;
  setRequireApproval: (value: boolean) => void;
  selfMicUid: string;
  selfDisplayName: string;
  localPublishLabel: string;
  pendingApplicantsCount: number;
  busy: boolean;
  hasCredential: boolean;
  isMicPublishing: boolean;
  isFilePublishing: boolean;
  remoteVolumePercent: number;
  onSelectRoom: (event: ChangeEvent<HTMLSelectElement>) => void;
  onCopyInviteLink: () => void;
  onNavigate: (to: string) => void;
  onLeaveLinkMic: (uid: string) => void;
  onApproveApplicant: (uid: string) => void;
  onRejectApplicant: (uid: string) => void;
  onUnlockAudio: () => void;
  onSelectDevice: (deviceId: string) => void;
  onToggleAudioProcessing: (
    key: keyof LinkMicAudioProcessingOptions,
    enabled: boolean,
  ) => void;
  onToggleMicrophone: () => void;
  onToggleMute: () => void;
  onToggleMonitor: () => void;
  onFileChange: (event: ChangeEvent<HTMLInputElement>) => void;
  onStopAudio: () => void;
  onRemoteVolumeChange: (event: ChangeEvent<HTMLInputElement>) => void;
}

export function LinkMicStudioBody(props: LinkMicStudioBodyProps) {
  const {
    effectiveRoomId,
    selectedRoomId,
    selectableRooms,
    rtcSnapshot,
    rtcStatusLabel,
    identityLabel,
    liveState,
    maxMicSlots,
    primaryAction,
    requireApproval,
    setRequireApproval,
    selfMicUid,
    selfDisplayName,
    localPublishLabel,
    pendingApplicantsCount,
    busy,
    hasCredential,
    isMicPublishing,
    isFilePublishing,
    remoteVolumePercent,
    onSelectRoom,
    onCopyInviteLink,
    onNavigate,
    onLeaveLinkMic,
    onApproveApplicant,
    onRejectApplicant,
    onUnlockAudio,
    onSelectDevice,
    onToggleAudioProcessing,
    onToggleMicrophone,
    onToggleMute,
    onToggleMonitor,
    onFileChange,
    onStopAudio,
    onRemoteVolumeChange,
  } = props;

  return (
    <>
      <header className="lms-toolbar">
        <div className="lms-toolbar-title">
          <h1>LiveKit 实时语音连麦测试室</h1>
        </div>
        <div className="lms-toolbar-meta">
          <label className="lms-room-select-field">
            <span className="sr-only">选择连麦测试房间</span>
            <select
              className="lms-room-select"
              aria-label="选择连麦测试房间"
              value={selectedRoomId}
              onChange={onSelectRoom}
            >
              {effectiveRoomId === '' ? (
                <option value="">正在探测活跃房间…</option>
              ) : null}
              {selectableRooms.map((option) => (
                <option key={option.roomId} value={option.roomId}>
                  {option.roomId}
                  {option.live ? ' (LIVE)' : ''}
                  {option.title ? ` · ${option.title}` : ''}
                </option>
              ))}
            </select>
          </label>
          <span
            className={`linkmic-rtc-status lms-status-pill is-${rtcSnapshot.status}`}
            role="status"
            aria-live="polite"
          >
            LiveKit 状态：{rtcStatusLabel}
          </span>
          <span className="lms-identity-pill">当前身份：{identityLabel}</span>
        </div>
        <div className="lms-toolbar-actions">
          <button
            type="button"
            className="btn btn-cyan btn-sm"
            onClick={onCopyInviteLink}
          >
            <Copy size={14} aria-hidden="true" />
            <span>复制双人互麦邀请链接</span>
          </button>
          <button
            type="button"
            className="btn btn-secondary btn-sm"
            onClick={() => onNavigate(buildLivePath(effectiveRoomId || undefined))}
          >
            <ArrowLeft size={14} aria-hidden="true" />
            <span>返回直播间</span>
          </button>
        </div>
      </header>

      <div className="lms-layout">
        <aside className="lms-panel lms-panel-left" aria-label="连麦席位与审批控制">
          <h2 className="lms-panel-title">连麦席位与审批控制</h2>
          <div className="lms-seat-head">
            <span className="lms-seat-summary">
              连麦席位（{formatMicSlotSummary(liveState, maxMicSlots)}）
            </span>
            {primaryAction}
          </div>

          <label
            className="approval-toggle lms-approval-toggle"
            htmlFor="linkmic-studio-approval"
          >
            <input
              id="linkmic-studio-approval"
              type="checkbox"
              aria-label="需房主审批授权"
              checked={requireApproval}
              onChange={(event) => setRequireApproval(event.target.checked)}
            />
            <span>需房主审批授权</span>
            <span className="approval-toggle-state">
              {requireApproval ? '开启：申请后需房主同意' : '关闭：开放连麦'}
            </span>
          </label>

          <section className="lms-seat-section" aria-label="已上麦席位">
            <h3>已上麦席位</h3>
            <ul className="seat-list">
              {liveState.seats.map((seat) => (
                <li key={seat.uid} className="seat-row">
                  <Avatar
                    name={seat.name}
                    hue={seat.role === 'host' ? 345 : 200}
                    size={32}
                  />
                  <div className="seat-info">
                    <span className="seat-name">{seat.name}</span>
                    <span className="seat-role">
                      {seat.role === 'host' ? '房主' : '连麦嘉宾'}
                    </span>
                  </div>
                  <span
                    className={`seat-mic ${seat.micEnabled ? 'is-on' : 'is-off'}`.trim()}
                  >
                    {seat.micEnabled ? (
                      <Mic size={15} aria-label="麦克风开启" />
                    ) : (
                      <MicOff size={15} aria-label="已闭麦" />
                    )}
                  </span>
                  {seat.uid === selfMicUid ? (
                    <button
                      type="button"
                      className="btn btn-secondary btn-sm seat-leave-btn"
                      disabled={busy}
                      onClick={() => onLeaveLinkMic(seat.uid)}
                    >
                      下麦
                    </button>
                  ) : null}
                </li>
              ))}
            </ul>
          </section>

          <section className="lms-seat-section" aria-label="申请队列">
            <h3>申请队列（{pendingApplicantsCount}）</h3>
            {liveState.applicants.length === 0 ? (
              <p className="queue-empty">暂无连麦申请</p>
            ) : (
              <ul className="applicant-list">
                {liveState.applicants.map((applicant) => (
                  <li key={applicant.uid} className="applicant-row">
                    <Avatar
                      name={applicant.name}
                      hue={(applicant.level * 37) % 360}
                      size={30}
                    />
                    <div className="applicant-info">
                      <span className="applicant-name">{applicant.name}</span>
                      {applicant.note ? (
                        <span className="applicant-note">{applicant.note}</span>
                      ) : null}
                    </div>
                    <span className={`applicant-status status-${applicant.status}`}>
                      {applicant.status === 'pending'
                        ? '待审批'
                        : applicant.status === 'approved'
                          ? '已同意'
                          : '已忽略'}
                    </span>
                    {applicant.status === 'pending' ? (
                      <div className="applicant-actions">
                        <button
                          type="button"
                          className="btn btn-primary btn-sm"
                          disabled={busy}
                          onClick={() => onApproveApplicant(applicant.uid)}
                        >
                          同意上麦（房主授权）
                        </button>
                        <button
                          type="button"
                          className="btn btn-secondary btn-sm"
                          disabled={busy}
                          onClick={() => onRejectApplicant(applicant.uid)}
                        >
                          拒绝
                        </button>
                      </div>
                    ) : null}
                  </li>
                ))}
              </ul>
            )}
          </section>
        </aside>

        <section
          className="lms-panel lms-panel-center"
          aria-label="双端语音舞台与实时链路诊断"
        >
          <h2 className="lms-panel-title">双端语音舞台与实时链路诊断</h2>

          {!rtcSnapshot.canPlaybackAudio ? (
            <div className="lms-playback-bar is-warning" role="alert">
              <TriangleAlert size={16} aria-hidden="true" />
              <span>浏览器拦截了远端音频自动播放，点击右侧按钮立即开启声音</span>
              <button
                type="button"
                className="btn btn-sm lms-unlock-btn"
                onClick={onUnlockAudio}
              >
                点击开启远端声音
              </button>
            </div>
          ) : rtcSnapshot.status === 'connected' ? (
            <div className="lms-playback-bar is-ok" role="status">
              <Check size={16} aria-hidden="true" />
              <span>远端语音输出正常 · 已解锁自动播放</span>
            </div>
          ) : (
            <div className="lms-playback-bar is-idle" role="status">
              <Volume2 size={16} aria-hidden="true" />
              <span>接入 LiveKit 语音后将在此检测远端扬声器输出</span>
            </div>
          )}

          {isLinkMicPeerGuestId(selfMicUid) && rtcSnapshot.status !== 'connected' ? (
            <div className="lms-invite-guide" role="status">
              <span>
                受邀身份 <code>{selfMicUid}</code>
                ：点击一键上麦并接入语音，即可实时收听对方声音
              </span>
            </div>
          ) : null}

          <div className="lms-voice-stage">
            <article
              className={`lms-voice-card lms-voice-card-self ${rtcSnapshot.localLevel > 5 ? 'is-speaking' : ''}`.trim()}
            >
              <div className="lms-voice-avatar-wrap">
                <span className="lms-voice-halo" aria-hidden="true" />
                <Avatar name={selfDisplayName} hue={200} size={64} />
              </div>
              <div className="lms-voice-name">我 · {selfDisplayName}（本端）</div>
              <span
                className="lms-voice-state"
                data-local-publish-state={rtcSnapshot.publishingSource}
              >
                {localPublishLabel}
              </span>
              <LevelMeter
                value={rtcSnapshot.localLevel}
                label="本端音量电平"
                tone="cyan"
              />
              <div className="lms-voice-level-row">
                <span className="tabular-nums">
                  本地电平 {rtcSnapshot.localLevel}%
                </span>
              </div>
            </article>

            {rtcSnapshot.remoteMembers.length === 0 ? (
              <div className="lms-voice-waiting">
                <Volume2 size={22} aria-hidden="true" />
                <strong>等待远端成员接入</strong>
                <p>
                  复制双人互麦邀请链接发给对方，在另一浏览器窗口打开并上麦，即可实时互听。
                </p>
              </div>
            ) : (
              rtcSnapshot.remoteMembers.map((member) => (
                <article
                  key={member.identity}
                  className={`lms-voice-card lms-voice-card-remote ${member.audioLevel > 5 ? 'is-speaking' : ''}`.trim()}
                  data-remote-identity={member.identity}
                >
                  <div className="lms-voice-avatar-wrap">
                    <span className="lms-voice-halo" aria-hidden="true" />
                    <Avatar name={member.identity} hue={150} size={64} />
                  </div>
                  <div className="lms-voice-name">远端成员 · {member.identity}</div>
                  <span className="lms-voice-state">
                    {member.muted ? '已闭麦' : '正在接收远端音频'}
                  </span>
                  <LevelMeter
                    value={member.audioLevel}
                    label={`${member.identity} 远端音量电平`}
                    tone="emerald"
                  />
                  <div className="lms-voice-level-row">
                    <span className="tabular-nums">
                      远端电平 {member.audioLevel}%
                    </span>
                    <Volume2 size={14} aria-hidden="true" />
                  </div>
                </article>
              ))
            )}
          </div>

          <div className="lms-diagnostics" aria-label="WebRTC 实时链路诊断">
            <div className="lms-diag-card">
              <span className="lms-diag-label">信令通道</span>
              <strong
                className="lms-diag-value"
                data-linkmic-diagnostic="signaling"
              >
                /livekit-ws
              </strong>
            </div>
            <div className="lms-diag-card">
              <span className="lms-diag-label">远端订阅轨</span>
              <strong className="lms-diag-value tabular-nums">
                <span data-linkmic-diagnostic="subscribed-tracks">
                  {rtcSnapshot.subscribedAudioTracks}
                </span>{' '}
                路
              </strong>
            </div>
            <div className="lms-diag-card">
              <span className="lms-diag-label">上行音频包</span>
              <strong
                className="lms-diag-value tabular-nums"
                data-linkmic-diagnostic="outbound-packets"
              >
                {rtcSnapshot.outboundAudioPackets}
              </strong>
            </div>
            <div className="lms-diag-card">
              <span className="lms-diag-label">下行接收包</span>
              <strong
                className="lms-diag-value tabular-nums"
                data-linkmic-diagnostic="inbound-packets"
              >
                {rtcSnapshot.inboundAudioPackets}
              </strong>
            </div>
          </div>
        </section>

        <aside
          className="lms-panel lms-panel-right"
          aria-label="音频输入、3A 处理与输出控制台"
        >
          <h2 className="lms-panel-title">音频输入、3A 处理与输出控制台</h2>

          <section className="lms-card" aria-label="麦克风实时采集">
            <h3>麦克风实时采集</h3>
            <label className="lms-field">
              <span>麦克风输入设备</span>
              <select
                className="lms-device-select"
                aria-label="选择麦克风设备"
                value={rtcSnapshot.selectedDeviceId}
                onChange={(event) => onSelectDevice(event.target.value)}
              >
                <option value="">系统默认麦克风</option>
                {rtcSnapshot.audioInputDevices.map((device) => (
                  <option key={device.deviceId} value={device.deviceId}>
                    {device.label}
                  </option>
                ))}
              </select>
            </label>

            <div className="lms-3a-row" role="group" aria-label="麦克风 3A 音频处理">
              {AUDIO_PROCESSING_OPTIONS.map((option) => {
                const checked = rtcSnapshot.audioProcessing[option.key];
                return (
                  <label
                    key={option.key}
                    className={`lms-chip ${checked ? 'is-on' : ''}`.trim()}
                  >
                    <input
                      type="checkbox"
                      aria-label={option.label}
                      checked={checked}
                      onChange={(event) =>
                        onToggleAudioProcessing(option.key, event.target.checked)
                      }
                    />
                    <span>{option.label}</span>
                    {checked ? <Check size={12} aria-hidden="true" /> : null}
                  </label>
                );
              })}
            </div>

            <div className="lms-mic-actions">
              <button
                type="button"
                className={`btn btn-sm ${isMicPublishing ? 'btn-danger' : 'btn-primary'}`.trim()}
                onClick={onToggleMicrophone}
              >
                {isMicPublishing ? (
                  <Square size={13} aria-hidden="true" />
                ) : (
                  <Mic size={14} aria-hidden="true" />
                )}
                <span>{isMicPublishing ? '停止麦克风' : '麦克风上麦'}</span>
              </button>
              <button
                type="button"
                className="btn btn-secondary btn-sm"
                onClick={onToggleMute}
              >
                {rtcSnapshot.localMuted ? (
                  <Mic size={14} aria-hidden="true" />
                ) : (
                  <MicOff size={14} aria-hidden="true" />
                )}
                <span>{rtcSnapshot.localMuted ? '开麦' : '闭麦'}</span>
              </button>
            </div>

            <div className="lms-monitor-row">
              <div className="lms-monitor-text">
                <strong>
                  本地监听（耳返）：{rtcSnapshot.monitorEnabled ? '开' : '关'}
                </strong>
                <p>麦克风默认关耳返防啸叫，戴耳机可开启试音</p>
              </div>
              <button
                type="button"
                className={`lms-switch ${rtcSnapshot.monitorEnabled ? 'is-on' : ''}`.trim()}
                aria-label="本地监听开/关"
                aria-pressed={rtcSnapshot.monitorEnabled}
                onClick={onToggleMonitor}
              >
                <span className="lms-switch-knob" aria-hidden="true" />
              </button>
            </div>
          </section>

          <section className="lms-card" aria-label="本地音频单次推流">
            <h3>本地音频单次推流</h3>
            <div className="lms-file-actions">
              <label className="btn btn-secondary btn-sm lms-file-label">
                <Upload size={14} aria-hidden="true" />
                <span>上传本地音频上麦</span>
                <input
                  type="file"
                  accept="audio/*"
                  className="linkmic-file-input"
                  aria-label="上传本地音频上麦"
                  onChange={onFileChange}
                />
              </label>
              {isFilePublishing ? (
                <button
                  type="button"
                  className="btn btn-secondary btn-sm"
                  onClick={onStopAudio}
                >
                  <Square size={13} aria-hidden="true" />
                  <span>停止音频</span>
                </button>
              ) : null}
            </div>
            {isFilePublishing ? (
              <p className="lms-file-status">
                正在推流：{rtcSnapshot.publishingLabel || '本地音频'}
              </p>
            ) : null}
            <p className="lms-card-hint">上传后单次推流，播完自动停止</p>
          </section>

          <section className="lms-card" aria-label="远端输出音量">
            <h3>远端输出音量</h3>
            <div className="lms-volume-row">
              <Volume2 size={16} aria-hidden="true" />
              <input
                type="range"
                min={0}
                max={100}
                step={1}
                aria-label="远端输出音量"
                value={remoteVolumePercent}
                disabled={!hasCredential}
                onChange={onRemoteVolumeChange}
              />
              <span className="tabular-nums lms-volume-value">
                {remoteVolumePercent}%
              </span>
            </div>
            <button
              type="button"
              className="btn btn-secondary btn-sm lms-unlock-remote"
              onClick={onUnlockAudio}
            >
              <Volume2 size={14} aria-hidden="true" />
              <span>测试/解锁远端声音</span>
            </button>
          </section>
        </aside>
      </div>
    </>
  );
}
