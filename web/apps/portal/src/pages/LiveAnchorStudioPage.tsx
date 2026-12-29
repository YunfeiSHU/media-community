import { useEffect, useMemo, useState } from 'react';
import { Copy, Eye, EyeOff, Plus, Radio, RefreshCw } from 'lucide-react';
import type { RouteMatch } from '../lib/routes.ts';
import type { LinkMicApplication, LiveRoom, PkSession } from '../lib/types.ts';
import { api, ApiError } from '../lib/api.ts';
import {
  normalizeCreateLiveRoomResponse,
  normalizeLinkMicApplication,
  normalizePkSession,
  normalizeStartLinkMic,
  normalizeStopLinkMic,
} from '../lib/adapters.ts';
import { getSafeStorage, readRememberedRooms, rememberCreatedRoom } from '../lib/sessions.ts';
import { formatSrsStreamMeta, srsViewerCount } from '../lib/srsStreams.ts';
import type { SrsActiveStream } from '../lib/srsStreams.ts';
import { buildLivePath } from '../lib/routes.ts';
import { RoomQualityPanel } from "../components/RoomQualityPanel.tsx";
import { StudioPreview } from '../components/StudioPreview.tsx';
import { ToastViewport, useToast } from '../components/Toast.tsx';
import { Spinner } from '../components/ui.tsx';
import { copyToClipboard } from '../utils/clipboard.ts';
import { errorText, maskSecret } from '../utils/misc.ts';

export interface LiveAnchorStudioPageProps {
  route: RouteMatch;
  navigate: (to: string, options?: { replace?: boolean }) => void;
  reducedMotion: boolean;
}

function derivePushUrl(room: LiveRoom | null): string {
  if (!room || room.roomId.trim() === '') {
    return '';
  }
  if (room.pushBase) return room.pushBase + '?key=' + room.streamKey;
  const app = room.srsApp || 'live';
  const stream = room.srsStream || room.roomId;
  const keyQuery = room.streamKey ? `?key=${room.streamKey}` : '';
  return `rtmp://127.0.0.1:1935/${app}/${stream}${keyQuery}`;
}

export function LiveAnchorStudioPage({ navigate }: LiveAnchorStudioPageProps) {
  const { toasts, push, dismiss } = useToast();
  const initialRoom = useMemo(() => readRememberedRooms(getSafeStorage())[0] ?? null, []);
  const [roomTitle, setRoomTitle] = useState(initialRoom?.title ?? '');
  const [maxMicSlots, setMaxMicSlots] = useState(initialRoom?.maxMicSlots ?? 9);
  const [room, setRoom] = useState<LiveRoom | null>(initialRoom);
  const [pushUrl, setPushUrl] = useState(() => derivePushUrl(initialRoom));
  const [creatingRoom, setCreatingRoom] = useState(false);
  const [showKey, setShowKey] = useState(false);

  const [stream, setStream] = useState<SrsActiveStream | null>(null);
  const [status, setStatus] = useState(initialRoom ? '检测中' : '等待创建房间');
  const [refresh, setRefresh] = useState(0);
  const [checkedAt, setCheckedAt] = useState('');
  const [members, setMembers] = useState<string[] | null>(null);
  const [busy, setBusy] = useState(false);
  const [publication, setPublication] = useState('');
  const [stopping, setStopping] = useState(false);
  const [linkMicEnabled, setLinkMicEnabled] = useState(Boolean(initialRoom?.linkmicEnabled));
  const [linkMicLayout, setLinkMicLayout] = useState<'grid' | 'speaker' | 'pk-split'>(
    (initialRoom?.linkmicLayout as 'grid' | 'speaker' | 'pk-split') || 'grid',
  );
  const [mixSrsStream, setMixSrsStream] = useState(initialRoom?.mixSrsStream ?? '');
  const [applications, setApplications] = useState<LinkMicApplication[]>([]);
  const [pkSession, setPkSession] = useState<PkSession | null>(null);
  const [pkAwayRoomId, setPkAwayRoomId] = useState('');
  const [pkDurationSec, setPkDurationSec] = useState(300);


  useEffect(() => {
    if (!room) return;
    let closed = false;
    let timer: number;
    const check = async () => {
      try {
        const data = await api.studioSnapshot(room.roomId);
        if (closed) return;
        if (data.roomId !== room.roomId) throw new Error('房间已变更');
        const banned = data.status === 'ROOM_STATUS_BANNED';
        setStream(!banned && data.stream ? { ...data.stream, roomId: room.roomId, url: '' } : null);
        setMembers(banned ? [] : data.activeMicUids);
        setLinkMicEnabled(data.status === 'ROOM_STATUS_LINK_MIC');
        setPublication(data.publishId ?? '');
        setStopping(Boolean(data.stopping));
        setCheckedAt(new Date(data.observedAt).toLocaleTimeString());
        setStatus(banned ? '已封禁' : data.stopping ? '等待断流确认'
          : data.media === 'unknown' ? (data.publishId ? '已开播 · 推流状态未知' : '推流状态未知')
          : data.media === 'active' ? '直播中' : '等待推流');
      } catch {
        if (closed) return;
        setStream(null);
        setPublication('');
        setStopping(false);
        setStatus('检测失败，推流状态未知');
        setMembers(null);
        setCheckedAt('');
      }
      timer = window.setTimeout(check, 5000);
    };
    void check();
    return () => { closed = true; window.clearTimeout(timer); };
  }, [room, refresh]);

  const stopPublish = async () => {
    if (!room || !publication || busy || stopping) return;
    if (!window.confirm('确认结束当前推流？请同时关闭推流软件的自动重连，以免再次开播。')) return;
    setBusy(true);
    try {
      await api.stopPublish(room.roomId, publication);
      setStopping(true);
      setStatus('等待断流确认');
    } catch (error) {
      push({ tone: 'error', title: error instanceof ApiError && error.status === 409
        ? '推流已变更，未结束新连接' : '停播尚未确认，请检查推流状态' });
    } finally {
      setBusy(false);
      setRefresh(n => n + 1);
    }
  };

  const moderate = async (targetUid: string, muteOnly: boolean) => {
    if (!room || busy) return;
    if (!muteOnly && !window.confirm('确认让 ' + targetUid + ' 下麦？')) return;
    setBusy(true);
    try {
      await api.leaveLinkMic(room.roomId, { targetUid, muteOnly });
      push({ tone: 'success', title: muteOnly ? '已提交静音请求' : '已提交下麦请求' });

    } catch (error) {
      push({ tone: 'error', title: '连麦操作失败', message: errorText(error, '请稍后重试') });
    } finally {
      setBusy(false);
      setRefresh(n => n + 1);
    }
  };

  const refreshLinkMicAndPk = async (roomId: string) => {
    try {
      const [appsRaw, pkRaw] = await Promise.allSettled([
        api.listLinkMicApplications(roomId),
        api.getActivePkSession(roomId),
      ]);
      if (appsRaw.status === 'fulfilled') {
        const list = (appsRaw.value.applications ?? [])
          .map((item) => normalizeLinkMicApplication(item))
          .filter((item): item is LinkMicApplication => item !== null && item.status === 'pending');
        setApplications(list);
      }
      if (pkRaw.status === 'fulfilled') {
        setPkSession(normalizePkSession(pkRaw.value.session));
      }
    } catch {
      // Non-fatal background refresh.
    }
  };

  const handleToggleLinkMic = async () => {
    if (!room || busy) return;
    setBusy(true);
    try {
      if (linkMicEnabled) {
        const res = normalizeStopLinkMic(await api.stopLinkMic(room.roomId));
        setLinkMicEnabled(false);
        setMixSrsStream('');
        setApplications([]);
        push({
          tone: 'success',
          title: '连麦已关闭',
          message: res.stoppedEgressId ? `已停止混流任务 ${res.stoppedEgressId}` : '已恢复原流观看',
        });
      } else {
        const res = normalizeStartLinkMic(
          await api.startLinkMic(room.roomId, { layout: linkMicLayout }),
        );
        setLinkMicEnabled(true);
        setMixSrsStream(res.mixSrsStream);
        push({
          tone: 'success',
          title: '连麦已开启',
          message: res.mixSrsStream
            ? `混流旁路 ${res.mixSrsStream} 已就绪（布局：${linkMicLayout}）`
            : `布局：${linkMicLayout}`,
        });
        await refreshLinkMicAndPk(room.roomId);
      }
    } catch (error) {
      push({ tone: 'error', title: linkMicEnabled ? '关闭连麦失败' : '开启连麦失败', message: errorText(error, '请先确认直播已推流') });
    } finally {
      setBusy(false);
      setRefresh(n => n + 1);
    }
  };

  const handleDecideApplication = async (applicantUid: string, approve: boolean) => {
    if (!room || busy) return;
    setBusy(true);
    try {
      if (approve) {
        await api.approveLinkMic(room.roomId, applicantUid);
        push({ tone: 'success', title: `已批准 ${applicantUid} 上麦` });
      } else {
        await api.rejectLinkMic(room.roomId, applicantUid);
        push({ tone: 'info', title: `已拒绝 ${applicantUid} 连麦申请` });
      }
      setApplications((prev) => prev.filter((item) => item.applicantUid !== applicantUid));
    } catch (error) {
      push({ tone: 'error', title: '审批操作失败', message: errorText(error, '请稍后重试') });
    } finally {
      setBusy(false);
    }
  };

  const handleStartPk = async () => {
    if (!room || busy) return;
    const away = pkAwayRoomId.trim();
    if (away === '') {
      push({ tone: 'warning', title: '请输入对手房间号' });
      return;
    }
    setBusy(true);
    try {
      const raw = await api.startPkBattle(room.roomId, { awayRoomId: away, durationSec: pkDurationSec });
      const next = normalizePkSession(raw.session);
      setPkSession(next);
      push({ tone: 'success', title: 'PK 邀请已发出', message: `对手房间 ${away} · 时长 ${pkDurationSec}s` });
    } catch (error) {
      push({ tone: 'error', title: '发起 PK 失败', message: errorText(error, '请确认双方房间均在直播中') });
    } finally {
      setBusy(false);
    }
  };

  const handleAcceptPk = async () => {
    if (!pkSession || busy) return;
    setBusy(true);
    try {
      const raw = await api.acceptPkBattle(pkSession.pkId);
      setPkSession(normalizePkSession(raw.session));
      push({ tone: 'success', title: '已接受 PK，对战开始！' });
    } catch (error) {
      push({ tone: 'error', title: '接受 PK 失败', message: errorText(error, '请稍后重试') });
    } finally {
      setBusy(false);
    }
  };

  const handleEndPk = async () => {
    if (!pkSession || busy) return;
    setBusy(true);
    try {
      await api.endPkBattle(pkSession.pkId);
      setPkSession(null);
      push({ tone: 'success', title: 'PK 对战已结束' });
    } catch (error) {
      push({ tone: 'error', title: '结束 PK 失败', message: errorText(error, '请稍后重试') });
    } finally {
      setBusy(false);
    }
  };

  const handleCreateRoom = async (): Promise<void> => {
    if (creatingRoom || stream || publication || busy) {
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
      const nextKey = created.room.streamKey.trim();
      if (nextKey === '') {
        throw new Error('BFF 未返回推流密钥');
      }
      const nextRoom: LiveRoom = {
        ...created.room,
        pushBase: created.pushUrl.trim().split('?')[0] ?? '',
        title: created.room.title.trim() || trimmedTitle,
        streamKey: nextKey,
        status: created.room.status === 'unknown' ? 'idle' : created.room.status,
        srsApp: created.room.srsApp || 'live',
        srsStream: created.room.srsStream || created.room.roomId,
        maxMicSlots,
      };
      const nextPush = created.pushUrl.trim() || derivePushUrl(nextRoom);
      setRoom(nextRoom);
      setRoomTitle(nextRoom.title);
      setPushUrl(nextPush);
      setShowKey(false);
      setStream(null);
      setMembers(null);
      setCheckedAt('');
      setStatus('检测中');
      rememberCreatedRoom(getSafeStorage(), nextRoom);
      push({
        tone: 'success',
        title: '直播间已创建',
        message: `房号 ${nextRoom.roomId} · RTMP 推流地址与密钥已生成`,
      });
    } catch (error) {
      push({
        tone: 'error',
        title: '创建房间失败',
        message: errorText(error, '请稍后重试'),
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


  return (
    <div className="page studio-page">
      <div className="studio-layout">
        <div className="studio-left">
          <section className="panel-card preview-card">
            <div className="ops-head">
              <h2 className="panel-title"><Radio size={18} /> 推流监看</h2>
              <span role="status" className={stream ? 'ops-ok' : ''}>{status}</span>
            </div>
            <div className="studio-preview-stage">
              {stream ? <StudioPreview app={stream.app} name={stream.name} /> :
                <div className="ops-standby">
                  <Radio size={40} />
                  <strong>{room ? room.title : '准备开播'}</strong>
                  <p>{room ? '使用 OBS 或 FFmpeg 推流后，这里会显示直播画面。' : '创建房间，获取 RTMP 推流地址和密钥。'}</p>
                </div>}
            </div>
            <div className="ops-head">
              <span>{stream ? formatSrsStreamMeta(stream) : checkedAt ? '上次检测 ' + checkedAt : '每 5 秒检测推流状态'}</span>
              <button className="btn btn-secondary btn-sm" disabled={!room} onClick={() => setRefresh(n => n + 1)}>
                <RefreshCw size={14} /> 重新检测
              </button>
            </div>
          </section>
          <section className="panel-card room-card" aria-label="开播房间与推流参数">
            <div className="panel-head-row">
              <h2 className="panel-title">开播房间与推流参数</h2>
              <div className="room-card-actions">
                <span className="room-id-chip tabular-nums">
                  房号 {room ? room.roomId.replace(/^room_/, '') : '待创建'}
                </span>
                <button
                  type="button"
                  className="btn btn-secondary btn-sm"
                  onClick={() => void handleCreateRoom()}
                  disabled={creatingRoom || busy || Boolean(stream || publication)}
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
                    type={showKey ? 'text' : 'password'}
                    className="text-input copy-input tabular-nums"
                    autoComplete="off"
                    value={pushUrl}
                    readOnly
                  />
                  <button
                    type="button"
                    className="btn btn-secondary btn-sm copy-btn"
                    disabled={!room}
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
                    value={showKey ? (room?.streamKey ?? '') : maskSecret(room?.streamKey ?? '')}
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
                    disabled={!room}
                    onClick={() => void handleCopy('推流密钥', room?.streamKey ?? '')}
                  >
                    <Copy size={14} aria-hidden="true" />
                    <span>一键复制</span>
                  </button>
                </div>
              </div>
            </div>


          </section>
        </div>
        <aside className="studio-right">
          <section className="panel-card ops-card">
            <h2 className="panel-title">直播概况</h2>
            <p>当前房间　{room?.title || '尚未创建'}</p>
            <p>观看连接　{stream ? srsViewerCount(stream) : '—'}</p>
            <p>接收流量　{stream ? (stream.recvBytes / 1048576).toFixed(1) + ' MB' : '—'}</p>
            <button className="btn btn-primary" disabled={!stream || !room}
              onClick={() => room && navigate(buildLivePath(room.roomId))}>进入直播间</button>
            {publication && <button className="btn btn-secondary" disabled={busy || stopping}
              onClick={() => void stopPublish()}>{stopping ? '等待断流确认' : '结束当前推流'}</button>}
          </section>
          {room && <RoomQualityPanel key={room.roomId} id={room.roomId} />}
          <section className="panel-card ops-card" aria-label="连麦与 PK 控制">
            <div className="ops-head">
              <h2 className="panel-title">连麦与 PK 控制</h2>
              <button
                type="button"
                className="btn btn-secondary btn-sm"
                disabled={!room || busy}
                onClick={() => room && void refreshLinkMicAndPk(room.roomId)}
              >
                <RefreshCw size={13} /> 刷新队列
              </button>
            </div>
            <div className="slot-options" role="group" aria-label="混流布局">
              {(['grid', 'speaker', 'pk-split'] as const).map((layout) => (
                <button
                  key={layout}
                  type="button"
                  className={`slot-option ${linkMicLayout === layout ? 'is-active' : ''}`.trim()}
                  aria-pressed={linkMicLayout === layout}
                  onClick={() => setLinkMicLayout(layout)}
                >
                  {layout === 'grid' ? '宫格' : layout === 'speaker' ? '主讲' : 'PK 分屏'}
                </button>
              ))}
            </div>
            <button
              type="button"
              className={`btn ${linkMicEnabled ? 'btn-secondary' : 'btn-primary'}`}
              disabled={!room || busy}
              onClick={() => void handleToggleLinkMic()}
            >
              {linkMicEnabled ? '关闭连麦' : '开启连麦'}
            </button>
            {mixSrsStream ? <p className="tabular-nums">混流旁路：{mixSrsStream}</p> : null}

            <div className="ops-subblock">
              <strong>待审批连麦申请（{applications.length}）</strong>
              {applications.length === 0 ? (
                <p>暂无待审批申请</p>
              ) : (
                applications.map((app) => (
                  <div className="ops-member" key={app.applicationId || app.applicantUid}>
                    <span>{app.applicantUid}</span>
                    <button
                      type="button"
                      className="btn btn-primary btn-sm"
                      disabled={busy}
                      onClick={() => void handleDecideApplication(app.applicantUid, true)}
                    >
                      同意
                    </button>
                    <button
                      type="button"
                      className="btn btn-secondary btn-sm"
                      disabled={busy}
                      onClick={() => void handleDecideApplication(app.applicantUid, false)}
                    >
                      拒绝
                    </button>
                  </div>
                ))
              )}
            </div>

            <div className="ops-subblock">
              <strong>PK 对战</strong>
              {pkSession ? (
                <div className="ops-pk-active">
                  <p className="tabular-nums">
                    状态：{pkSession.status === 'active' ? '进行中' : '等待接受'} · 主方 {Math.round(pkSession.homeScoreCents / 100)} : 客方 {Math.round(pkSession.awayScoreCents / 100)}
                  </p>
                  <div className="ops-member">
                    {pkSession.status === 'invited' && room && pkSession.awayRoomId === room.roomId ? (
                      <button type="button" className="btn btn-primary btn-sm" disabled={busy} onClick={() => void handleAcceptPk()}>
                        接受 PK
                      </button>
                    ) : null}
                    <button type="button" className="btn btn-secondary btn-sm" disabled={busy} onClick={() => void handleEndPk()}>
                      {pkSession.status === 'invited' ? '取消邀请' : '结束 PK'}
                    </button>
                  </div>
                </div>
              ) : (
                <div className="ops-pk-form">
                  <input
                    type="text"
                    className="text-input"
                    value={pkAwayRoomId}
                    onChange={(event) => setPkAwayRoomId(event.target.value)}
                    placeholder="对手房间号（如 room_xxx）"
                    aria-label="对手房间号"
                  />
                  <div className="ops-member">
                    <select
                      className="text-input"
                      aria-label="PK 时长"
                      value={pkDurationSec}
                      onChange={(event) => setPkDurationSec(Number(event.target.value) || 300)}
                    >
                      <option value={60}>1 分钟</option>
                      <option value={180}>3 分钟</option>
                      <option value={300}>5 分钟</option>
                    </select>
                    <button type="button" className="btn btn-primary btn-sm" disabled={!room || busy} onClick={() => void handleStartPk()}>
                      发起 PK
                    </button>
                  </div>
                </div>
              )}
            </div>
          </section>
          <section className="panel-card ops-card">
            <h2 className="panel-title">连麦成员</h2>
            {!room ? '等待创建房间' : !members ? '暂未获取到成员信息' : !members.length ? '暂无连麦成员' :
              members.map(uid => <div className="ops-member" key={uid}>
                <span>{uid}</span>
                <button className="btn btn-secondary btn-sm" disabled={busy} onClick={() => void moderate(uid, true)}>静音</button>
                <button className="btn btn-secondary btn-sm" disabled={busy} onClick={() => void moderate(uid, false)}>下麦</button>
              </div>)}
            <button className="btn btn-secondary" onClick={() => navigate('/link-mic')}>进入连麦测试室</button>
          </section>
          <section className="panel-card ops-card">
            <h2 className="panel-title">如何开播</h2>
            <p>1. 设置标题和席位，创建直播间。</p>
            <p>2. 复制完整 RTMP 地址到推流工具。地址已包含密钥时，无需再次拼接。</p>
            <p>3. 在推流工具中开始或停止推流。关闭此页面不会中断直播。</p>
          </section>
        </aside>
      </div>
      <ToastViewport toasts={toasts} onDismiss={dismiss} />
    </div>
  );
}
