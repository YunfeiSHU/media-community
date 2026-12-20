import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { MouseEvent } from 'react';
import { CircleAlert, Filter, History, Play, RefreshCw, RotateCcw, SearchX, Trash2 } from 'lucide-react';
import type { RouteMatch } from '../lib/routes.ts';
import { buildVodPath } from '../lib/routes.ts';
import type { CoverSpec } from '../lib/catalog.ts';
import type { WatchHistoryItem } from '../lib/types.ts';
import { clamp, formatDuration, hashString } from '../lib/format.ts';
import { api } from '../lib/api.ts';
import { normalizeListWatchHistoryResponse } from '../lib/adapters.ts';
import {
  formatRelativeWatchTime,
  groupWatchHistoryByDate,
} from '../lib/watchHistory.ts';
import { errorText } from '../utils/misc.ts';
import { resolveMinioAssetUrl } from '../lib/streamUrl.ts';
import { MediaCover } from '../components/MediaCover.tsx';
import { Modal } from '../components/Modal.tsx';
import { ToastViewport, useToast } from '../components/Toast.tsx';
import { Spinner } from '../components/ui.tsx';

export interface WatchHistoryPageProps {
  route: RouteMatch;
  navigate: (to: string, options?: { replace?: boolean }) => void;
  reducedMotion: boolean;
}

const HISTORY_COVER_SCENES: readonly CoverSpec['scene'][] = [
  'space',
  'nebula',
  'city',
  'planet',
  'ocean',
];

function coverForHistoryItem(item: WatchHistoryItem): CoverSpec {
  const seed = `${item.videoId}:${item.title}`;
  const hash = hashString(seed);
  const scene = HISTORY_COVER_SCENES[hash % HISTORY_COVER_SCENES.length] ?? 'space';
  return {
    scene,
    hue: hash % 360,
    accent: '#E11D48',
    secondary: '#06B6D4',
    seed: item.videoId || item.title || 'watch-history',
  };
}

function pad2(value: number): string {
  return String(Math.max(0, Math.floor(value))).padStart(2, '0');
}

function looksEpisodic(item: WatchHistoryItem): boolean {
  return item.episode > 1 || /第\s*\d+\s*集|EP\s*\d+/i.test(item.title);
}

function formatHistoryMeta(item: WatchHistoryItem): string {
  const parts: string[] = [];
  if (looksEpisodic(item)) {
    parts.push(`第 ${pad2(item.episode)} 集`);
  }
  if (item.completed) {
    parts.push(
      item.durationSec > 0 ? `已看完 · ${formatDuration(item.durationSec)}` : '已看完',
    );
  } else if (item.positionSec > 0 || item.durationSec > 0) {
    parts.push(
      `上次看到 ${formatDuration(item.positionSec)} · 已看 ${Math.round(clamp(item.progressPercent, 0, 100))}%`,
    );
  } else {
    parts.push('尚未开始播放');
  }
  return parts.join(' · ');
}

export function WatchHistoryPage({ navigate, reducedMotion }: WatchHistoryPageProps) {
  const { toasts, push, dismiss } = useToast();
  const [items, setItems] = useState<WatchHistoryItem[]>([]);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [query, setQuery] = useState('');
  const [onlyUnfinished, setOnlyUnfinished] = useState(false);
  const [clearConfirmOpen, setClearConfirmOpen] = useState(false);
  const mountedRef = useRef(true);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const loadHistory = useCallback(async () => {
    setLoading(true);
    setLoadError(null);
    try {
      const raw = await api.listVodWatchHistory({ page: 1, pageSize: 100 });
      if (!mountedRef.current) {
        return;
      }
      const remote = normalizeListWatchHistoryResponse(raw).items;
      setItems(remote);
    } catch (error) {
      if (mountedRef.current) {
        setItems([]);
        setLoadError(errorText(error, '获取后端观看历史失败'));
      }
    } finally {
      if (mountedRef.current) {
        setLoading(false);
      }
    }
  }, []);

  useEffect(() => {
    void loadHistory();
  }, [loadHistory]);

  const go = (to: string) => (event: MouseEvent<HTMLAnchorElement>) => {
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) {
      return;
    }
    event.preventDefault();
    navigate(to);
  };

  const resetFilters = (): void => {
    setQuery('');
    setOnlyUnfinished(false);
  };

  const handleDeleteItem = useCallback(
    (item: WatchHistoryItem) => async (event: MouseEvent<HTMLButtonElement>) => {
      event.preventDefault();
      event.stopPropagation();
      try {
        await api.deleteVodWatchHistory(item.videoId);
        if (!mountedRef.current) {
          return;
        }
        setItems((previous) => previous.filter((entry) => entry.videoId !== item.videoId));
        push({
          tone: 'success',
          title: '已删除观看记录',
          message: item.title.trim() !== '' ? `《${item.title.trim()}》` : undefined,
        });
      } catch (error) {
        if (!mountedRef.current) {
          return;
        }
        push({
          tone: 'error',
          title: '删除观看记录失败',
          message: errorText(error, '后端接口返回错误'),
        });
      }
    },
    [push],
  );

  const handleConfirmClear = useCallback(async () => {
    setClearConfirmOpen(false);
    try {
      await api.clearVodWatchHistory();
      if (!mountedRef.current) {
        return;
      }
      setItems([]);
      push({ tone: 'success', title: '观影历史已清空' });
    } catch (error) {
      if (!mountedRef.current) {
        return;
      }
      push({
        tone: 'error',
        title: '清空历史失败',
        message: errorText(error, '后端接口返回错误'),
      });
    }
  }, [push]);

  const trimmedQuery = query.trim().toLowerCase();
  const filtered = useMemo(
    () =>
      items.filter((item) => {
        if (onlyUnfinished && item.completed) {
          return false;
        }
        if (trimmedQuery !== '') {
          const haystack = `${item.title} ${item.videoId}`.toLowerCase();
          if (!haystack.includes(trimmedQuery)) {
            return false;
          }
        }
        return true;
      }),
    [items, onlyUnfinished, trimmedQuery],
  );

  const groups = useMemo(
    () => groupWatchHistoryByDate(filtered, Date.now()),
    [filtered],
  );

  const hasAnyHistory = items.length > 0;
  const hasFilteredHistory = filtered.length > 0;

  return (
    <div className={`page history-page ${reducedMotion ? 'reduce-motion' : ''}`.trim()}>
      <div className="history-shell">
        <header className="history-toolbar">
          <div className="history-heading">
            <h1 className="history-title">观看历史</h1>
            <span className="history-count tabular-nums">共 {items.length} 部影片</span>
          </div>
          <div className="history-controls">
            <label className="history-filter">
              <Filter size={14} className="history-filter-icon" aria-hidden="true" />
              <input
                type="search"
                className="history-filter-input"
                value={query}
                onChange={(event) => setQuery(event.target.value)}
                placeholder="筛选已看影片…"
                aria-label="筛选已看影片"
              />
            </label>
            <button
              type="button"
              className={`history-toggle ${onlyUnfinished ? 'is-on' : ''}`.trim()}
              role="switch"
              aria-checked={onlyUnfinished}
              onClick={() => setOnlyUnfinished((previous) => !previous)}
            >
              <span className="history-toggle-track" aria-hidden="true">
                <span className="history-toggle-thumb" />
              </span>
              <span>仅看未播完</span>
            </button>
            <button
              type="button"
              className="history-clear-btn"
              onClick={() => setClearConfirmOpen(true)}
              disabled={!hasAnyHistory}
            >
              <Trash2 size={14} aria-hidden="true" />
              <span>清空历史</span>
            </button>
          </div>
        </header>

        {loadError ? (
          <div className="inline-alert inline-alert-error" role="alert">
            <CircleAlert size={18} aria-hidden="true" />
            <div className="inline-alert-text">
              <strong>无法从后端读取观看历史</strong>
              <span>{loadError}</span>
            </div>
            <button type="button" className="btn btn-secondary btn-sm" onClick={() => void loadHistory()}>
              <RefreshCw size={14} aria-hidden="true" />
              <span>重试</span>
            </button>
          </div>
        ) : null}

        {loading && items.length === 0 ? (
          <div className="loading-inline history-loading" role="status">
            <Spinner size={16} />
            <span>正在整理观看记录…</span>
          </div>
        ) : !hasAnyHistory ? (
          <div className="empty-state history-empty">
            <History size={40} aria-hidden="true" />
            <h2>还没有观看记录</h2>
            <p>在点播影院播放过的影片会自动保存在这里，方便随时接着上次的进度继续观看。</p>
            <button
              type="button"
              className="btn btn-primary history-empty-btn"
              onClick={() => navigate('/vod')}
            >
              <Play size={16} aria-hidden="true" fill="currentColor" />
              <span>前往点播影院</span>
            </button>
          </div>
        ) : !hasFilteredHistory ? (
          <div className="empty-state history-empty">
            <SearchX size={40} aria-hidden="true" />
            <h2>没有符合条件的影片</h2>
            <p>试试更换关键词，或者关闭「仅看未播完」后再看看。</p>
            <button type="button" className="btn btn-secondary history-empty-btn" onClick={resetFilters}>
              <span>重置筛选</span>
            </button>
          </div>
        ) : (
          <div className="history-timeline">
            {groups.map((group) => (
              <section
                key={group.label}
                className="history-group"
                aria-label={`${group.label}的观看记录`}
              >
                <div className="history-group-label">
                  <span
                    className={`history-node ${group.label === '今天' ? 'is-today' : ''}`.trim()}
                    aria-hidden="true"
                  />
                  <span>{group.label}</span>
                </div>
                <div className="history-group-items">
                  {group.items.map((item) => {
                    const completed = item.completed;
                    const href = buildVodPath(
                      item.videoId,
                      item.episode,
                      completed ? undefined : item.positionSec,
                    );
                    const title = item.title.trim() !== '' ? item.title.trim() : item.videoId;
                    const coverImageUrl = resolveMinioAssetUrl(item.coverPath);
                    const progressWidth = completed
                      ? 100
                      : clamp(item.progressPercent, 0, 100);
                    const badgeText = completed
                      ? '已看完'
                      : item.durationSec > 0
                        ? `${formatDuration(item.positionSec)} / ${formatDuration(item.durationSec)}`
                        : formatDuration(item.positionSec);
                    return (
                      <article key={item.videoId} className="history-card">
                        <a
                          href={href}
                          className="history-card-main"
                          onClick={go(href)}
                          aria-label={`${completed ? '重新观看' : '继续观看'} ${title}`}
                        >
                          <div className="history-cover-wrap">
                            <MediaCover
                              cover={coverForHistoryItem(item)}
                              className="history-cover"
                              imageUrl={coverImageUrl}
                              label={title}
                            />
                            <div className="history-cover-progress" aria-hidden="true">
                              <span style={{ width: `${progressWidth}%` }} />
                            </div>
                            <span className="history-cover-badge tabular-nums">{badgeText}</span>
                          </div>
                          <div className="history-card-info">
                            <h2 className="history-card-title">{title}</h2>
                            <p className="history-card-meta tabular-nums">{formatHistoryMeta(item)}</p>
                            <p className="history-card-time tabular-nums">
                              {formatRelativeWatchTime(item.watchedAtUnix)}
                            </p>
                          </div>
                        </a>
                        <div className="history-card-actions">
                          <a href={href} className="history-resume-btn" onClick={go(href)}>
                            {completed ? (
                              <RotateCcw size={14} aria-hidden="true" />
                            ) : (
                              <Play size={14} aria-hidden="true" fill="currentColor" />
                            )}
                            <span>{completed ? '重新观看' : '继续观看'}</span>
                          </a>
                          <button
                            type="button"
                            className="history-delete-btn"
                            aria-label={`删除 ${title} 的观看记录`}
                            title="删除观看记录"
                            onClick={handleDeleteItem(item)}
                          >
                            <Trash2 size={16} aria-hidden="true" />
                          </button>
                        </div>
                      </article>
                    );
                  })}
                </div>
              </section>
            ))}
          </div>
        )}
      </div>

      <Modal
        open={clearConfirmOpen}
        title="清空观看历史"
        onClose={() => setClearConfirmOpen(false)}
        footer={
          <>
            <button
              type="button"
              className="btn btn-secondary"
              onClick={() => setClearConfirmOpen(false)}
            >
              取消
            </button>
            <button type="button" className="btn btn-danger" onClick={() => void handleConfirmClear()}>
              <Trash2 size={14} aria-hidden="true" />
              <span>清空历史</span>
            </button>
          </>
        }
      >
        <p className="history-clear-copy">
          清空后将移除全部 {items.length} 部影片的观看进度与断点记录，且无法恢复。
        </p>
      </Modal>

      <ToastViewport toasts={toasts} onDismiss={dismiss} />
    </div>
  );
}
