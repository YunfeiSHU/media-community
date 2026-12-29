/**
 * Media library sidebar extracted from `VodUploadStudioPage.tsx` (REQ-12.3).
 */

import type { MouseEvent } from 'react';
import { CheckCircle, CircleAlert, Clock, ListVideo } from 'lucide-react';
import { buildVodPath } from '../../lib/routes.ts';
import type { VideoStatus } from '../../lib/types.ts';
import type { VodCardModel } from '../../lib/catalog.ts';
import { formatDuration } from '../../lib/format.ts';
import { resolveMinioAssetUrl } from '../../lib/streamUrl.ts';
import { MediaCover } from '../MediaCover.tsx';
import { Spinner } from '../ui.tsx';
import type { UploadPhase } from './VodUploadFormPanels.tsx';

export type LibraryFilter = 'all' | 'ready' | 'transcoding' | 'auditing';

function statusTone(
  status: VideoStatus,
): 'success' | 'warning' | 'info' | 'danger' | 'neutral' {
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

const FILTERS: Array<{ id: LibraryFilter; label: string }> = [
  { id: 'all', label: '全部' },
  { id: 'ready', label: '已就绪' },
  { id: 'transcoding', label: '转码中' },
  { id: 'auditing', label: '审核中' },
];

export interface VodUploadLibrarySidebarProps {
  cardsCount: number;
  filteredCards: readonly VodCardModel[];
  libraryFilter: LibraryFilter;
  setLibraryFilter: (filter: LibraryFilter) => void;
  libraryError: string | null;
  libraryLoading: boolean;
  backendVideosCount: number;
  uploadPhase: UploadPhase;
  activeVideoId: string;
  onNavigate: (to: string) => void;
  onInspectStatus: (label: string) => void;
}

export function VodUploadLibrarySidebar(props: VodUploadLibrarySidebarProps) {
  const {
    cardsCount,
    filteredCards,
    libraryFilter,
    setLibraryFilter,
    libraryError,
    libraryLoading,
    backendVideosCount,
    uploadPhase,
    activeVideoId,
    onNavigate,
    onInspectStatus,
  } = props;

  return (
    <aside className="panel-card library-card" aria-label="我的点播媒资库">
      <div className="library-head">
        <h2 className="panel-title">
          <ListVideo size={18} aria-hidden="true" />
          <span>我的点播媒资库</span>
        </h2>
        <span className="library-count tabular-nums">{cardsCount} 个媒资</span>
      </div>

      <div className="library-filters" role="tablist" aria-label="媒资状态筛选">
        {FILTERS.map((filter) => (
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

      {libraryLoading && backendVideosCount === 0 ? (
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
            const status = card.status;
            const tone = statusTone(status);
            const activePipelineCard =
              uploadPhase === 'pipeline' && card.id === activeVideoId;
            const label = card.statusLabel;
            const ready = status === 'ready';
            return (
              <li
                key={card.id}
                className={`asset-row ${activePipelineCard ? 'is-active-task' : ''}`.trim()}
              >
                <div className="asset-cover-wrap">
                  <MediaCover
                    cover={card.cover}
                    className="asset-cover"
                    imageUrl={resolveMinioAssetUrl(card.coverImageUrl)}
                    label={card.title}
                  />
                  <span className="asset-duration tabular-nums">
                    {formatDuration(card.durationSec)}
                  </span>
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
                      onNavigate(buildVodPath(card.id));
                    } else {
                      onInspectStatus(label);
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
  );
}
