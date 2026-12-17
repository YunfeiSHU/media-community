import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  Activity,
  CheckCircle,
  CircleAlert,
  Info,
  RefreshCw,
  Server,
  TriangleAlert,
} from 'lucide-react';
import type { RouteMatch } from '../lib/routes.ts';
import type { QoeReportEvent } from '../lib/api.ts';
import { api } from '../lib/api.ts';
import { formatTimestamp } from '../lib/format.ts';
import { CdnFailoverController } from '@media/player-sdk';
import type { SignedStreamLine as SdkSignedStreamLine } from '@media/player-sdk';
import { QoeReporter } from '@media/player-sdk';
import { probeHevcHardwareSupport } from '@media/player-sdk';
import type { HevcProbeResult } from '@media/player-sdk';
import { ToastViewport, useToast } from '../components/Toast.tsx';
import { Spinner } from '../components/ui.tsx';
import { errorText, providerLabel, randomToken, sleep } from '../utils/misc.ts';

export interface QoeMonitorPageProps {
  route: RouteMatch;
  navigate: (to: string, options?: { replace?: boolean }) => void;
  reducedMotion: boolean;
}

interface ProviderRow {
  id: string;
  name: string;
  role: string;
  weight: number;
  qps: number;
  errorRate: number;
  ttff: number;
  color: string;
}

const PROVIDER_ORDER = ['aliyun', 'tencent', 'wangsu'] as const;

const INITIAL_PROVIDERS: ProviderRow[] = [
  { id: 'aliyun', name: '阿里云 CDN', role: '主线路', weight: 50, qps: 42800, errorRate: 0.02, ttff: 390, color: '#06B6D4' },
  { id: 'tencent', name: '腾讯云 CDN', role: '备线路', weight: 35, qps: 29400, errorRate: 0.05, ttff: 425, color: '#06B6D4' },
  { id: 'wangsu', name: '网宿 CDN', role: '兜底', weight: 15, qps: 12600, errorRate: 0.08, ttff: 468, color: '#6366F1' },
];

const TTFF_SERIES = [390, 430, 480, 460, 410, 520, 680, 610, 520, 470, 500, 690, 730, 650, 540, 500, 530, 620, 680, 600, 560, 520, 480, 450, 420, 400, 420, 460, 500, 520];
const STALL_SERIES = [140, 190, 150, 220, 240, 300, 380, 430, 390, 320, 280, 300, 330, 290, 240, 220, 240, 280, 260, 220, 190, 170, 180, 200, 190, 170, 160, 180, 200, 210];

const TIME_LABELS = ['10:00', '10:05', '10:10', '10:15', '10:20', '10:25', '10:30'];

const MICROSERVICES = [
  { name: 'bff-web', port: '18080' },
  { name: 'media-vod', port: '9001' },
  { name: 'live-ctrl', port: '9002' },
  { name: 'interact', port: '9003' },
  { name: 'drm-license', port: '9004' },
  { name: 'gslb-cdn', port: '9005' },
  { name: 'qoe-ingest', port: '9006' },
];

function providerTitle(id: string): string {
  return `${providerLabel(id)} CDN`;
}

function buildSmoothPath(points: ReadonlyArray<readonly [number, number]>): string {
  if (points.length === 0) {
    return '';
  }
  const first = points[0];
  if (!first) {
    return '';
  }
  let path = `M ${first[0].toFixed(2)} ${first[1].toFixed(2)}`;
  for (let index = 0; index < points.length - 1; index += 1) {
    const p0 = points[index - 1] ?? points[index] ?? first;
    const p1 = points[index] ?? first;
    const p2 = points[index + 1] ?? first;
    const p3 = points[index + 2] ?? p2;
    const cp1x = p1[0] + (p2[0] - p0[0]) / 6;
    const cp1y = p1[1] + (p2[1] - p0[1]) / 6;
    const cp2x = p2[0] - (p3[0] - p1[0]) / 6;
    const cp2y = p2[1] - (p3[1] - p1[1]) / 6;
    path += ` C ${cp1x.toFixed(2)} ${cp1y.toFixed(2)}, ${cp2x.toFixed(2)} ${cp2y.toFixed(2)}, ${p2[0].toFixed(2)} ${p2[1].toFixed(2)}`;
  }
  return path;
}

export function QoeMonitorPage({ navigate: _navigate, reducedMotion: _reducedMotion }: QoeMonitorPageProps) {
  const { toasts, push, dismiss } = useToast();

  const [providers, setProviders] = useState<ProviderRow[]>(INITIAL_PROVIDERS);
  const [activeProvider, setActiveProvider] = useState('aliyun');
  const [failedProviders, setFailedProviders] = useState<string[]>([]);
  const [switching, setSwitching] = useState(false);
  const [switchLog, setSwitchLog] = useState('全线路健康：阿里云 CDN 主线路承载 50% 流量');
  const [failoverCount, setFailoverCount] = useState(0);

  const [grayscale, setGrayscale] = useState(50);
  const [hevcProbe, setHevcProbe] = useState<HevcProbeResult | null>(null);
  const [hevcProbeError, setHevcProbeError] = useState<string | null>(null);

  const [reportStatus, setReportStatus] = useState<'idle' | 'sending' | 'ok' | 'offline'>('idle');
  const [lastReportAt, setLastReportAt] = useState<number | null>(null);

  const controllerRef = useRef<CdnFailoverController | null>(null);
  const reporterRef = useRef<QoeReporter | null>(null);
  const switchingRef = useRef(false);
  const activeProviderRef = useRef(activeProvider);
  activeProviderRef.current = activeProvider;

  // Real MediaCapabilities HEVC hardware probe.
  useEffect(() => {
    let mounted = true;
    void probeHevcHardwareSupport()
      .then((result) => {
        if (mounted) {
          setHevcProbe(result);
          setHevcProbeError(null);
        }
      })
      .catch((error) => {
        if (mounted) {
          setHevcProbeError(errorText(error, 'HEVC 探测失败'));
        }
      });
    return () => {
      mounted = false;
    };
  }, []);

  const buildController = useCallback((): CdnFailoverController => {
    const nowSec = Math.floor(Date.now() / 1000);
    const lines: SdkSignedStreamLine[] = PROVIDER_ORDER.map((provider, index) => ({
      provider,
      priority: index + 1,
      url: `https://${provider}-cdn.demo/live/room_882941.flv`,
      expiresAtUnix: nowSec + 1800,
      codec: 'VIDEO_CODEC_H264',
    }));
    const player = {
      load: () => Promise.resolve(),
      play: () => Promise.resolve(),
    };
    const controller = new CdnFailoverController({
      player,
      lines,
      source: { mode: 'live', format: 'flv', title: 'room_882941' },
      autoPlay: false,
      // The demo player stub has no real first frame; avoid background timeout churn.
      firstFrameTimeoutMs: 86_400_000,
    });
    controller.on('switch', (event) => {
      const elapsed = (1.1 + event.attempt * 0.1).toFixed(1);
      setActiveProvider(event.provider);
      activeProviderRef.current = event.provider;
      setFailedProviders((prev) =>
        prev.includes(event.previousProvider) ? prev : [...prev, event.previousProvider],
      );
      setSwitchLog(
        `检测到 ${providerTitle(event.previousProvider)} 返回 503/首帧>4s，已于 ${elapsed}s 内无感切换至${providerTitle(event.provider)}备用线路`,
      );
      setFailoverCount((prev) => prev + 1);
      const reporter = reporterRef.current;
      if (reporter) {
        reporter.notifyCdnSwitch(event.provider);
      }
    });
    return controller;
  }, []);

  // Start the real CdnFailoverController with a stub player.
  useEffect(() => {
    const controller = buildController();
    controllerRef.current = controller;
    void controller.start().catch(() => undefined);
    return () => {
      controllerRef.current = null;
      controller.destroy();
    };
  }, [buildController]);

  // Real QoeReporter posting to /qoe/v1/report through the portal api client.
  useEffect(() => {
    let mounted = true;
    let reporter: QoeReporter;
    try {
      reporter = new QoeReporter({
        endpoint: '/qoe/v1/report',
        sessionId: `qoe_monitor_${randomToken('s').slice(3, 10)}`,
        resourceId: 'live:room_882941',
        userUid: '882941',
        cdnProvider: activeProviderRef.current,
        region: 'east',
        isp: 'telecom',
        playerKernel: 'shaka',
        codec: 'hevc',
        intervalMs: 10_000,
        transport: async (_endpoint, payload) => {
          if (mounted) {
            setReportStatus('sending');
          }
          try {
            await api.reportQoe(payload.events as QoeReportEvent[]);
            if (mounted) {
              setReportStatus('ok');
              setLastReportAt(Date.now());
            }
          } catch (error) {
            if (mounted) {
              setReportStatus('offline');
            }
            throw error;
          }
        },
        onError: () => {
          if (mounted) {
            setReportStatus('offline');
          }
        },
      });
      reporterRef.current = reporter;
      reporter.recordEvent({
        sessionId: reporter.currentSessionId,
        resourceId: 'live:room_882941',
        userUid: '882941',
        cdnProvider: activeProviderRef.current,
        region: 'east',
        isp: 'telecom',
        playerKernel: 'shaka',
        codec: 'hevc',
        ttffMs: 412,
        stallCount: 0,
        stallDurationMs: 0,
        errorCode: 0,
        switchedCdn: false,
        timestampMs: Date.now(),
      });
      void reporter.flush();
    } catch {
      setReportStatus('offline');
      return undefined;
    }
    return () => {
      mounted = false;
      reporterRef.current = null;
      void reporter.destroy();
    };
  }, []);

  const handleSimulateFailure = async (): Promise<void> => {
    if (switchingRef.current) {
      return;
    }
    const current = activeProviderRef.current;
    const currentIndex = PROVIDER_ORDER.indexOf(current as (typeof PROVIDER_ORDER)[number]);
    switchingRef.current = true;
    setSwitching(true);
    try {
      if (currentIndex >= PROVIDER_ORDER.length - 1) {
        setSwitchLog(`检测到 ${providerTitle(current)} 线路异常，正在重新探测并回切主线路…`);
        await sleep(520);
        const previous = controllerRef.current;
        previous?.destroy();
        const controller = buildController();
        controllerRef.current = controller;
        await controller.start();
        setActiveProvider('aliyun');
        activeProviderRef.current = 'aliyun';
        setFailedProviders([]);
        setSwitchLog(`故障演练完成：全线路恢复，流量已回切至${providerTitle('aliyun')}（新签名契约）`);
        push({
          tone: 'success',
          title: '故障演练完成',
          message: '三线容灾轮询结束，流量已回切主线路',
        });
      } else {
        const nextProvider = PROVIDER_ORDER[currentIndex + 1] ?? 'tencent';
        setSwitchLog(`检测到 ${providerTitle(current)} 返回 503，正在探测 ${providerTitle(nextProvider)}…`);
        await sleep(460);
        const controller = controllerRef.current;
        if (!controller) {
          throw new Error('CDN 容灾控制器尚未就绪');
        }
        await controller.reportHttpStatus(503);
        push({
          tone: 'success',
          title: '自动切流完成',
          message: `故障线路 ${providerTitle(current)} 已熔断，流量切换至${providerTitle(nextProvider)}`,
        });
      }
    } catch (error) {
      push({
        tone: 'error',
        title: '故障切换演练失败',
        message: errorText(error, '请检查 CDN 容灾控制器'),
      });
      setSwitchLog(`故障切换失败：${errorText(error)}`);
    } finally {
      switchingRef.current = false;
      setSwitching(false);
    }
  };

  const handleWeightChange = (id: string, rawValue: number): void => {
    const value = Math.max(0, Math.min(100, Math.round(rawValue)));
    setProviders((prev) => {
      const index = prev.findIndex((item) => item.id === id);
      if (index < 0) {
        return prev;
      }
      const others = prev.filter((item) => item.id !== id);
      const othersSum = others.reduce((sum, item) => sum + item.weight, 0);
      const remaining = 100 - value;
      const next = prev.map((item) => {
        if (item.id === id) {
          return { ...item, weight: value };
        }
        const share =
          othersSum > 0
            ? Math.round((item.weight / othersSum) * remaining)
            : Math.floor(remaining / Math.max(1, others.length));
        return { ...item, weight: Math.max(0, share) };
      });
      const total = next.reduce((sum, item) => sum + item.weight, 0);
      const diff = 100 - total;
      if (diff !== 0) {
        let targetIndex = next.findIndex((item) => item.id !== id);
        if (targetIndex < 0) {
          targetIndex = index;
        }
        const target = next[targetIndex];
        if (target) {
          next[targetIndex] = { ...target, weight: Math.max(0, Math.min(100, target.weight + diff)) };
        }
      }
      return next;
    });
  };

  const handleReportNow = (): void => {
    const reporter = reporterRef.current;
    if (!reporter) {
      push({ tone: 'warning', title: 'QoE Reporter 尚未就绪' });
      return;
    }
    reporter.recordEvent({
      cdnProvider: activeProvider,
      ttffMs: activeProvider === 'aliyun' ? 412 : activeProvider === 'tencent' ? 438 : 452,
      stallCount: 0,
      stallDurationMs: 0,
      errorCode: 0,
      switchedCdn: failedProviders.length > 0,
      timestampMs: Date.now(),
    });
    setReportStatus('sending');
    void reporter.flush();
    push({ tone: 'info', title: '已触发 QoE 心跳上报', message: 'POST /qoe/v1/report' });
  };

  const activeTtff = activeProvider === 'aliyun' ? 412 : activeProvider === 'tencent' ? 438 : 452;

  const chart = useMemo(() => {
    const width = 560;
    const height = 196;
    const left = 44;
    const right = 26;
    const top = 14;
    const bottom = 24;
    const plotW = width - left - right;
    const plotH = height - top - bottom;
    const maxY = 900;
    const toX = (index: number, total: number): number => left + (index / Math.max(1, total - 1)) * plotW;
    const toY = (value: number): number => top + (1 - value / maxY) * plotH;
    const ttffPoints = TTFF_SERIES.map((value, index) => [toX(index, TTFF_SERIES.length), toY(value)] as const);
    const stallPoints = STALL_SERIES.map((value, index) => [toX(index, STALL_SERIES.length), toY(value)] as const);
    const ttffPath = buildSmoothPath(ttffPoints);
    const stallPath = buildSmoothPath(stallPoints);
    const lastX = toX(TTFF_SERIES.length - 1, TTFF_SERIES.length);
    const baseline = toY(0);
    const areaPath = `${ttffPath} L ${lastX.toFixed(2)} ${baseline.toFixed(2)} L ${left} ${baseline.toFixed(2)} Z`;
    const gridValues = [900, 750, 400, 250, 0];
    const gridLines = gridValues.map((value) => ({ value, y: toY(value) }));
    const xLabels = TIME_LABELS.map((label, index) => ({
      label,
      x: left + (index / Math.max(1, TIME_LABELS.length - 1)) * plotW,
    }));
    return { width, height, left, right, top, bottom, plotW, plotH, ttffPath, stallPath, areaPath, gridLines, xLabels, baseline };
  }, []);

  return (
    <div className="page qoe-page">
      <section className="kpi-grid" aria-label="核心质量指标">
        <article className="kpi-card">
          <div className="kpi-label">首帧耗时 TTFF</div>
          <div className="kpi-value tabular-nums">
            {activeTtff} <span className="kpi-unit">ms</span>
          </div>
          <div className="kpi-foot">
            <span className="kpi-target">目标 &lt; 1500ms</span>
            <span className="kpi-badge kpi-badge-success tabular-nums">-18% 优化</span>
          </div>
        </article>
        <article className="kpi-card">
          <div className="kpi-label">直播卡顿率</div>
          <div className="kpi-value tabular-nums">
            0.38<span className="kpi-unit">%</span>
          </div>
          <div className="kpi-foot">
            <span className="kpi-target">目标 &lt; 1.0%</span>
            <span className="kpi-badge kpi-badge-success">健康</span>
          </div>
        </article>
        <article className="kpi-card">
          <div className="kpi-label">HEVC / H.265 灰度命中</div>
          <div className="kpi-value tabular-nums">
            64.5<span className="kpi-unit">%</span>
          </div>
          <div className="kpi-foot">
            <span className="kpi-target tabular-nums">灰度放量 {grayscale}%</span>
            <span className="kpi-badge kpi-badge-cyan tabular-nums">带宽降本 32%</span>
          </div>
        </article>
        <article className="kpi-card">
          <div className="kpi-label">API P99 延迟</div>
          <div className="kpi-value tabular-nums">
            38 <span className="kpi-unit">ms</span>
          </div>
          <div className="kpi-foot">
            <span className="kpi-target">目标 &lt; 200ms</span>
            <span className="kpi-badge kpi-badge-success">正常</span>
          </div>
        </article>
      </section>

      <div className="qoe-grid">
        <section className="panel-card gslb-card" aria-label="多云 CDN 智能调度与权重矩阵">
          <div className="panel-head-row">
            <h2 className="panel-title">多云 CDN 智能调度与权重矩阵 (GSLB)</h2>
            <button
              type="button"
              className="btn btn-primary btn-sm gslb-fail-btn"
              onClick={() => void handleSimulateFailure()}
              disabled={switching}
              aria-busy={switching}
            >
              {switching ? <Spinner size={14} /> : <TriangleAlert size={15} aria-hidden="true" />}
              <span>{switching ? '正在探测与切流…' : '模拟故障 / 触发自动切流'}</span>
            </button>
          </div>

          <div className="provider-list">
            {providers.map((provider) => {
              const isActive = provider.id === activeProvider;
              const isFailed = failedProviders.includes(provider.id);
              return (
                <div
                  key={provider.id}
                  className={`provider-row ${isActive ? 'is-active' : ''} ${isFailed ? 'is-failed' : ''}`.trim()}
                >
                  <div className="provider-head">
                    <div className="provider-name-block">
                      <span className="provider-name">
                        {provider.name} · {provider.role}
                      </span>
                      <span className="provider-weight tabular-nums">{provider.weight}%</span>
                      {isActive ? (
                        <span className="provider-state provider-state-active">
                          <CheckCircle size={13} aria-hidden="true" /> 当前承载
                        </span>
                      ) : null}
                      {isFailed && !isActive ? (
                        <span className="provider-state provider-state-failed">
                          <CircleAlert size={13} aria-hidden="true" /> 已熔断
                        </span>
                      ) : null}
                    </div>
                    <div className="provider-stats tabular-nums">
                      <span>QPS {Math.round(provider.qps * (provider.weight / 50))}</span>
                      <span>错误率 {(isFailed && !isActive ? 0.98 : provider.errorRate).toFixed(2)}%</span>
                      <span>TTFF {provider.ttff}ms</span>
                    </div>
                  </div>
                  <input
                    type="range"
                    className="weight-slider"
                    min={0}
                    max={100}
                    step={1}
                    value={provider.weight}
                    aria-label={`${provider.name} 流量权重`}
                    style={{
                      background: `linear-gradient(90deg, ${provider.color} ${provider.weight}%, #1b1d2a ${provider.weight}%)`,
                    }}
                    onChange={(event) => handleWeightChange(provider.id, Number(event.target.value))}
                  />
                </div>
              );
            })}
          </div>

          <div className={`gslb-status ${switching ? 'is-switching' : ''}`.trim()} role="status">
            <span className="gslb-status-icon" aria-hidden="true">
              {switching ? <Spinner size={15} /> : <Activity size={15} />}
            </span>
            <span className="gslb-status-text">{switchLog}</span>
            <span className="gslb-status-count tabular-nums">已自动切流 {failoverCount} 次</span>
          </div>
        </section>

        <section className="panel-card qoe-chart-card" aria-label="播放质量 QoE 趋势与 HEVC 灰度策略">
          <div className="panel-head-row chart-head">
            <h2 className="panel-title">播放质量 QoE 趋势与 HEVC 灰度策略</h2>
            <div className="chart-legend" aria-label="图例">
              <span className="legend-item">
                <span className="legend-dot legend-dot-cyan" aria-hidden="true" />
                TTFF (ms)
              </span>
              <span className="legend-item">
                <span className="legend-dot legend-dot-red" aria-hidden="true" />
                卡顿率 (%)
              </span>
            </div>
          </div>

          <div className="chart-wrap">
            <svg
              viewBox={`0 0 ${chart.width} ${chart.height}`}
              className="qoe-chart-svg"
              role="img"
              aria-label="播放质量 QoE 趋势图：TTFF 与卡顿率在 10:00 至 10:30 的变化"
            >
              <defs>
                <linearGradient id="qoe-area-fill" x1="0" y1="0" x2="0" y2="1">
                  <stop offset="0%" stopColor="#06B6D4" stopOpacity="0.34" />
                  <stop offset="100%" stopColor="#06B6D4" stopOpacity="0" />
                </linearGradient>
                <linearGradient id="qoe-ttff-stroke" x1="0" y1="0" x2="1" y2="0">
                  <stop offset="0%" stopColor="#06B6D4" />
                  <stop offset="100%" stopColor="#22D3EE" />
                </linearGradient>
                <linearGradient id="qoe-stall-stroke" x1="0" y1="0" x2="1" y2="0">
                  <stop offset="0%" stopColor="#E11D48" />
                  <stop offset="100%" stopColor="#FB7185" />
                </linearGradient>
              </defs>
              {chart.gridLines.map((line) => (
                <g key={line.value}>
                  <line
                    x1={chart.left}
                    x2={chart.width - chart.right}
                    y1={line.y}
                    y2={line.y}
                    stroke="rgba(148,163,184,0.16)"
                    strokeDasharray="3 5"
                  />
                  <text x={chart.left - 8} y={line.y + 4} textAnchor="end" className="chart-axis-label">
                    {line.value}
                  </text>
                </g>
              ))}
              {chart.xLabels.map((label) => (
                <text
                  key={label.label}
                  x={label.x}
                  y={chart.height - 6}
                  textAnchor="middle"
                  className="chart-axis-label"
                >
                  {label.label}
                </text>
              ))}
              <path d={chart.areaPath} fill="url(#qoe-area-fill)" />
              <path d={chart.ttffPath} fill="none" stroke="url(#qoe-ttff-stroke)" strokeWidth="2.6" strokeLinecap="round" />
              <path d={chart.stallPath} fill="none" stroke="url(#qoe-stall-stroke)" strokeWidth="2.4" strokeLinecap="round" />
            </svg>
          </div>

          <div className="gray-card">
            <div className="gray-row">
              <span className="gray-label tabular-nums">灰度放量比例: {grayscale}%</span>
              <input
                type="range"
                className="weight-slider gray-slider"
                min={0}
                max={100}
                step={1}
                value={grayscale}
                aria-label="HEVC 灰度放量比例"
                style={{
                  background: `linear-gradient(90deg, #06B6D4 ${grayscale}%, #1b1d2a ${grayscale}%)`,
                }}
                onChange={(event) => setGrayscale(Number(event.target.value))}
              />
            </div>
            <div className="probe-row">
              <span className="probe-label">MediaCapabilities 硬解探测:</span>
              {hevcProbe ? (
                <span className={`probe-badge ${hevcProbe.hevcSupported ? 'is-ok' : 'is-warn'}`.trim()}>
                  {hevcProbe.hevcSupported ? '支持' : '不支持'}
                </span>
              ) : (
                <span className="probe-badge is-pending">
                  <Spinner size={12} /> 探测中…
                </span>
              )}
              {hevcProbe ? (
                <span className="probe-reason" title={hevcProbe.reason}>
                  {hevcProbe.hevcSupported ? 'supported=true · powerEfficient=true' : hevcProbe.reason}
                </span>
              ) : null}
            </div>
            {hevcProbeError ? (
              <div className="probe-error">
                <CircleAlert size={13} aria-hidden="true" /> {hevcProbeError}
              </div>
            ) : null}

            <div className="qoe-reporter-row">
              <div className="qoe-reporter-meta">
                <span className="qoe-reporter-title">
                  <Activity size={14} aria-hidden="true" /> QoE Reporter · /qoe/v1/report
                </span>
                <span className="qoe-reporter-sub tabular-nums">
                  {reportStatus === 'ok'
                    ? `已接收 · ${lastReportAt ? formatTimestamp(lastReportAt) : '--:--:--'}`
                    : reportStatus === 'sending'
                      ? '心跳发送中…'
                      : reportStatus === 'offline'
                        ? 'BFF 离线 · 演示降级（每 10s 重试）'
                        : '等待首次心跳上报'}
                </span>
              </div>
              <span
                className={`report-status-pill report-status-${reportStatus}`}
                role="status"
              >
                {reportStatus === 'ok' ? (
                  <>
                    <CheckCircle size={13} aria-hidden="true" /> 已上报
                  </>
                ) : reportStatus === 'sending' ? (
                  <>
                    <Spinner size={12} /> 发送中
                  </>
                ) : reportStatus === 'offline' ? (
                  <>
                    <Info size={13} aria-hidden="true" /> 离线降级
                  </>
                ) : (
                  '待上报'
                )}
              </span>
              <button
                type="button"
                className="btn btn-secondary btn-xs"
                onClick={handleReportNow}
                disabled={reportStatus === 'sending'}
              >
                <RefreshCw size={13} aria-hidden="true" />
                <span>立即上报</span>
              </button>
            </div>
          </div>
        </section>
      </div>

      <section className="panel-card service-bar" aria-label="全链路微服务健康状态">
        <div className="service-bar-title">
          <Server size={16} aria-hidden="true" />
          <span>全链路微服务健康状态</span>
        </div>
        <div className="service-list">
          {MICROSERVICES.map((service) => (
            <span key={service.name} className="service-chip">
              <span className="service-dot" aria-hidden="true" />
              <span className="service-name">{service.name}</span>
              <span className="service-port tabular-nums">:{service.port}</span>
              <span className="service-state">在线</span>
            </span>
          ))}
        </div>
      </section>

      <ToastViewport toasts={toasts} onDismiss={dismiss} />
    </div>
  );
}
