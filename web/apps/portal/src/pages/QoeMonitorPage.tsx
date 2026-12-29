import { RoomQualityPanel } from '../components/RoomQualityPanel.tsx';
import { readRememberedRooms, getSafeStorage } from '../lib/sessions.ts';
import { useEffect, useState } from 'react';
import { Activity, RefreshCw, Cpu } from 'lucide-react';
import { probeHevcHardwareSupport } from '@media/player-sdk';
import type { RouteMatch } from '../lib/routes.ts';
import { readSamples, QOE_CHANGE, QOE_KEY } from '../lib/playbackQoe.ts';

interface QoeMonitorPageProps {
  route: RouteMatch;
  navigate: (to: string) => void;
  reducedMotion: boolean;
}

const labels = { pending: '待确认', accepted: '已接收', failed: '上报失败', local: '仅本地' };

export function QoeMonitorPage({ navigate }: QoeMonitorPageProps) {
  const [room] = useState(() => readRememberedRooms(getSafeStorage())[0]);
  const [samples, setSamples] = useState(readSamples);
  const [filter, setFilter] = useState('');
  const [probe, setProbe] = useState('');
  const [revision, setRevision] = useState(0);

  useEffect(() => {
    const update = () => setSamples(readSamples());
    const sync = (e: StorageEvent) => { if (e.key === QOE_KEY || !e.key) update(); };
    window.addEventListener('storage', sync);
    window.addEventListener(QOE_CHANGE, update);
    update();
    return () => {
      window.removeEventListener('storage', sync);
      window.removeEventListener(QOE_CHANGE, update);
    };
  }, []);

  useEffect(() => {
    let closed = false;
    setProbe('');
    void probeHevcHardwareSupport().then(result => {
      if (!closed) setProbe(result.hevcSupported ? '支持 HEVC 硬解' : '未确认硬解支持 · ' + result.reason);
    }).catch(() => { if (!closed) setProbe('当前浏览器无法检测'); });
    return () => { closed = true; };
  }, [revision]);

  const events = samples.filter(row => row.event.resource_id.startsWith(filter));
  const starts = events.filter(row => row.event.ttff_ms > 0);
  const mean = starts.reduce((sum, row) => sum + row.event.ttff_ms, 0) / starts.length;
  const stalled = events.filter(row => row.event.stall_count > 0).length;
  const errors = events.filter(row => row.event.error_code > 0).length;
  const accepted = events.filter(row => row.status === 'accepted').length;
  const rate = (n: number) => events.length ? (100 * n / events.length).toFixed(1) + '%' : '—';
  const recent = starts.slice(0, 20).reverse();
  const peak = Math.max(1, ...recent.map(row => row.event.ttff_ms));
  const metrics = [
    ['平均起播耗时', starts.length ? Math.round(mean) + ' ms' : '—'],
    ['发生卡顿的样本', rate(stalled)],
    ['媒体错误率', rate(errors)],
    import.meta.env.VITE_QOE_REPORT_REGION?.trim()
      ? ['服务端确认接收', accepted + ' / ' + events.filter(row => row.status !== 'local').length]
      : ['本地样本', String(events.length)],
  ];

  return (
    <div className="page quality-page">
      <header className="ops-head">
        <h1><Activity /> 播放质量</h1>
        <div className="category-pills">
          {['全部', '直播', '点播'].map((label, i) => {
            const prefix = ['', 'live:', 'vod:'][i] ?? '';
            return <button key={label} aria-pressed={filter === prefix}
              className={'category-pill' + (filter === prefix ? ' is-active' : '')}
              onClick={() => setFilter(prefix)}>{label}</button>;
          })}
        </div>
      </header>
      {room && filter !== 'vod:' && <RoomQualityPanel id={room.roomId} title={room.title} />}
      <p>本浏览器最近 50 条播放记录 · 播放结束、切换片源或离开播放器时更新</p>
      <div className="ops-metrics">
        {metrics.map(([title, value]) => <section className="panel-card ops-card" key={title}>
          <span>{title}</span><strong>{value}</strong>
        </section>)}
      </div>
      {recent.length > 1 && (
        <section className="panel-card ops-card">
          <div className="ops-head">
            <h2 className="panel-title">起播耗时趋势</h2>
            <span>最近 {recent.length} 次有效起播 · 峰值 {peak} ms</span>
          </div>
          <div className="ops-bars">
            {recent.map(({ event }) => (
              <div key={event.session_id} style={{ height: (100 * event.ttff_ms / peak) + '%' }}
                title={new Date(event.timestamp_ms).toLocaleString() + ' · ' + event.ttff_ms + ' ms'} />
            ))}
          </div>
          <div className="ops-head"><span>较早</span><span>最新</span></div>
        </section>
      )}
      <section className="panel-card ops-card">
        <div className="ops-head">
          <h2 className="panel-title">播放明细</h2>
          <span>{events.length} 条样本</span>
        </div>
        {!events.length ? <div className="ops-empty">
          <Activity size={36} />
          <h3>暂无{filter === 'live:' ? '直播' : filter ? '点播' : ''}播放记录</h3>
          <p>播放一段视频后返回这里，查看起播耗时、卡顿和上报结果。</p>
          <button className="btn btn-primary" onClick={() => navigate('/')}>去首页选内容</button>
        </div> : <div className="ops-table">
          <table>
            <thead><tr>{['采样时间','资源','线路','起播耗时','卡顿次数','卡顿时长','错误码','上报状态'].map(label =>
              <th key={label}>{label}</th>)}</tr></thead>
            <tbody>{events.map(({event: e, status}) => <tr key={e.session_id}>
              <td>{new Date(e.timestamp_ms).toLocaleString()}</td>
              <td>{e.resource_id}</td><td>{e.cdn_provider || '未知'}</td>
              <td>{e.ttff_ms ? e.ttff_ms + ' ms' : '—'}</td>
              <td>{e.stall_count}</td><td>{e.stall_duration_ms} ms</td>
              <td>{e.error_code || '—'}</td>
              <td className={status === 'accepted' ? 'ops-ok' : status === 'failed' ? 'ops-error' : ''}>{labels[status]}</td>
            </tr>)}</tbody>
          </table>
        </div>}
        <p>起播耗时从 play 到首次 playing。统计排除启动和拖动进度条时的等待。</p>
        <p>{import.meta.env.VITE_QOE_REPORT_REGION?.trim()
          ? '无法识别线路的记录仅保存在本地。'
          : '本地统计模式 · 未配置上报区域，样本仅保存在此浏览器。'}</p>
      </section>
      <section className="panel-card ops-head">
        <h2 className="panel-title"><Cpu size={18} /> 本机解码能力</h2>
        <span>{probe || '检测中…'}</span>
        <button className="btn btn-secondary btn-sm" disabled={!probe} onClick={() => setRevision(n => n + 1)}>
          <RefreshCw size={14} /> 重新检测
        </button>
      </section>
    </div>
  );
}
