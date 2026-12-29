import { useEffect, useState } from 'react';
import { api, type RoomQuality } from '../lib/api.ts';

export function RoomQualityPanel({ id, title }: { id: string; title?: string }) {
  const [data, setData] = useState<RoomQuality | null>();
  const [revision, setRevision] = useState(0);
  useEffect(() => {
    let closed = false;
    let timer: number;
    const poll = async () => {
      const result = await api.studioQuality(id).catch(() => null);
      if (closed) return;
      setData(result);
      timer = window.setTimeout(poll, 10000);
    };
    void poll();
    return () => { closed = true; window.clearTimeout(timer); };
  }, [id, revision]);
  const duration = data ? data.playMs + data.stallMs : 0;
  return <section className="panel-card ops-card" aria-label="房间播放质量">
    <div className="ops-head">
      <h2 className="panel-title">房间播放质量</h2>
      <button className="btn btn-secondary btn-sm" onClick={() => setRevision(n => n + 1)}>刷新质量</button>
    </div>
    <span>{title ? title + ' · ' : ''}最近 3 分钟 · 仅观测</span>
    {!data ? <p>{data === null ? '服务端质量数据不可用' : '正在查询…'}</p> : <>
      {data.sessions ? <>
        <strong>卡顿时长占比　{duration ? (100 * data.stallMs / duration).toFixed(1) + '%' : '—'}</strong>
        <p>播放会话　{data.sessions}　发生错误　{data.errors}</p>
        <p>平均起播耗时　{data.starts ? Math.round(data.ttffSumMs / data.starts) + ' ms' : '—'}</p>
        <span>最近样本　{new Date(data.latestMs).toLocaleTimeString()}</span>
      </> : <p>暂无播放样本</p>}
      <span>{data.source === 'memory' ? '服务端内存 · 重启后清空' : 'ClickHouse'} · 每 10 秒更新</span>
    </>}
  </section>;
}
