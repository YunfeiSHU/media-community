/**
 * Presentational panels and capability helpers extracted from `VodPlayerPage.tsx`
 * (REQ-12.3).
 */

import type { MouseEvent } from 'react';
import {
  Film,
  Flag,
  Lock,
  Play,
  Share2,
  Star,
  ThumbsUp,
} from 'lucide-react';
import { buildVodPath } from '../../lib/routes.ts';
import type { WatchHistoryItem } from '../../lib/types.ts';
import type { VodDisplayModel } from '../../lib/sessions.ts';
import type { VodCardModel } from '../../lib/catalog.ts';
import { api } from '../../lib/api.ts';
import { normalizeListWatchHistoryResponse } from '../../lib/adapters.ts';
import { formatCount, formatDuration, formatViews } from '../../lib/format.ts';
import { resolveMinioAssetUrl } from '../../lib/streamUrl.ts';
import { MediaCover } from '../MediaCover.tsx';
import { Spinner } from '../ui.tsx';

export function detectPlaybackCapabilities(): {
  shakaSupported: boolean;
  preferNativeHls: boolean;
} {
  if (typeof window === 'undefined' || typeof document === 'undefined') {
    return { shakaSupported: false, preferNativeHls: false };
  }
  const win = window as unknown as {
    MediaSource?: unknown;
    WebKitMediaSource?: unknown;
  };
  const hasMse =
    typeof win.MediaSource !== 'undefined' ||
    typeof win.WebKitMediaSource !== 'undefined';
  const ua =
    typeof navigator !== 'undefined' && typeof navigator.userAgent === 'string'
      ? navigator.userAgent
      : '';
  const isIos = /iPad|iPhone|iPod/i.test(ua);
  const isSafari =
    isIos || (/Safari\//i.test(ua) && !/Chrome|Chromium|CriOS|Edg|Android/i.test(ua));
  let hasNativeHls = false;
  try {
    const video = document.createElement('video');
    hasNativeHls = video.canPlayType('application/vnd.apple.mpegurl') !== '';
  } catch {
    hasNativeHls = false;
  }
  const preferNativeHls = isSafari && hasNativeHls;
  return {
    shakaSupported: !preferNativeHls && hasMse,
    preferNativeHls,
  };
}

export async function loadBackendWatchHistoryItem(
  videoId: string,
): Promise<WatchHistoryItem | null> {
  try {
    const raw = await api.listVodWatchHistory({ page: 1, pageSize: 100 });
    const remote = normalizeListWatchHistoryResponse(raw).items;
    return remote.find((item) => item.videoId === videoId) ?? null;
  } catch {
    return null;
  }
}

export function VodLoadingState() {
  return (
    <div className="page vod-page">
      <div className="vod-loading-card" role="status">
        <Spinner size={26} />
        <div>
          <h1>正在加载影片</h1>
          <p>正在获取播放地址与画质信息…</p>
        </div>
      </div>
    </div>
  );
}

export function VodEmptyState({
  routeVideoId,
  loadError,
  navigate,
}: {
  routeVideoId: string;
  loadError: string | null;
  navigate: (to: string) => void;
}) {
  return (
    <div className="page vod-page">
      <div className="empty-state vod-empty-state">
        <Film size={40} aria-hidden="true" />
        <h1>{routeVideoId ? '无法加载该点播媒资' : '暂无 MinIO 点播媒资'}</h1>
        <p>
          {loadError
            ? `后端接口返回错误：${loadError}`
            : '后端 GET /api/v1/vod/videos?onlyReady=true 暂未返回 READY 视频，请先在上传工作台直传视频并等待 FFmpeg 打包完成。'}
        </p>
        <div className="not-found-actions">
          <button
            type="button"
            className="btn btn-primary"
            onClick={() => navigate('/studio/upload')}
          >
            前往上传工作台
          </button>
          <button
            type="button"
            className="btn btn-secondary"
            onClick={() => navigate('/')}
          >
            返回首页
          </button>
        </div>
      </div>
    </div>
  );
}

export interface VodInfoSectionProps {
  display: VodDisplayModel;
  episodeTitle: string;
  liked: boolean;
  likes: number;
  favorited: boolean;
  onLike: () => void;
  onFavorite: () => void;
  onShare: () => void;
  onReport: () => void;
}

export function VodInfoSection(props: VodInfoSectionProps) {
  const {
    display,
    episodeTitle,
    liked,
    likes,
    favorited,
    onLike,
    onFavorite,
    onShare,
    onReport,
  } = props;

  return (
    <section className="vod-info" aria-label="影片信息">
      <div className="vod-title-row">
        <div className="vod-title-block">
          <h1 className="vod-title">{episodeTitle}</h1>
          <div className="vod-meta-line">
            <span className="tabular-nums">{display.rating.toFixed(1)} 分</span>
            <span>{formatViews(display.views)}</span>
            <span className="tabular-nums">{display.year}</span>
            {display.drm ? (
              <span className="vod-protected-note">
                <Lock size={12} aria-hidden="true" />
                版权保护
              </span>
            ) : null}
          </div>
        </div>
        <div className="vod-action-row">
          <button
            type="button"
            className={`vod-action-btn ${liked ? 'is-active' : ''}`.trim()}
            aria-pressed={liked}
            onClick={onLike}
          >
            <ThumbsUp size={17} aria-hidden="true" />
            <span>点赞</span>
            <span className="tabular-nums">{formatCount(likes)}</span>
          </button>
          <button
            type="button"
            className={`vod-action-btn ${favorited ? 'is-active' : ''}`.trim()}
            aria-pressed={favorited}
            onClick={onFavorite}
          >
            <Star size={17} aria-hidden="true" />
            <span>{favorited ? '已收藏' : '收藏'}</span>
          </button>
          <button type="button" className="vod-action-btn" onClick={onShare}>
            <Share2 size={17} aria-hidden="true" />
            <span>分享</span>
          </button>
          <button type="button" className="vod-action-btn" onClick={onReport}>
            <Flag size={17} aria-hidden="true" />
            <span>举报</span>
          </button>
        </div>
      </div>

      <div className="vod-tags">
        {display.tags.map((tag) => (
          <span key={tag} className="vod-tag">
            {tag}
          </span>
        ))}
      </div>

      {display.description.trim() !== '' ? (
        <p className="vod-description">{display.description}</p>
      ) : null}
    </section>
  );
}

export interface VodSidePanelProps {
  videoId: string;
  episode: number;
  episodeList: readonly number[];
  related: readonly VodCardModel[];
  playing: boolean;
  onSelectEpisode: (ep: number) => void;
  onGoRelated: (id: string) => (event: MouseEvent<HTMLAnchorElement>) => void;
  onResumePlay: () => void;
}

export function VodSidePanel(props: VodSidePanelProps) {
  const {
    videoId,
    episode,
    episodeList,
    related,
    playing,
    onSelectEpisode,
    onGoRelated,
    onResumePlay,
  } = props;

  return (
    <aside className="vod-side-panel" aria-label="选集与相关推荐">
      <section className="vod-episodes" aria-label="选集">
        <h2 className="side-section-title">选集 (1-{episodeList.length})</h2>
        <div className="episode-grid" role="group" aria-label="剧集列表">
          {episodeList.map((ep) => {
            const active = ep === episode;
            return (
              <button
                key={ep}
                type="button"
                className={`episode-btn ${active ? 'is-active' : ''}`.trim()}
                aria-label={`播放第 ${String(ep).padStart(2, '0')} 集`}
                aria-current={active ? 'true' : undefined}
                onClick={() => onSelectEpisode(ep)}
              >
                <span className="episode-number tabular-nums">
                  {String(ep).padStart(2, '0')}
                </span>
                {active ? <span className="episode-playing">播放中</span> : null}
              </button>
            );
          })}
        </div>
      </section>

      <section className="vod-related" aria-label="相关推荐">
        <h2 className="side-section-title">片库其他影片</h2>
        {related.length === 0 ? (
          <p className="related-empty">暂无其他已上架影片</p>
        ) : (
          <ul className="related-list">
            {related.map((asset) => (
              <li key={asset.id}>
                <a
                  href={buildVodPath(asset.id)}
                  className="related-card"
                  onClick={onGoRelated(asset.id)}
                >
                  <div className="related-cover-wrap">
                    <MediaCover
                      cover={asset.cover}
                      className="related-cover"
                      imageUrl={resolveMinioAssetUrl(asset.coverImageUrl)}
                      label={asset.title}
                    />
                    <span className="related-duration tabular-nums">
                      {formatDuration(asset.durationSec)}
                    </span>
                  </div>
                  <div className="related-info">
                    <span className="related-title">{asset.title}</span>
                    <span className="related-meta tabular-nums">
                      {asset.drm ? 'DRM 加密' : asset.resolution || '点播'}
                    </span>
                  </div>
                </a>
              </li>
            ))}
          </ul>
        )}
      </section>

      <div className="vod-side-cta">
        <a
          href={buildVodPath(videoId)}
          className="btn btn-secondary btn-sm"
          onClick={(event) => {
            event.preventDefault();
            if (!playing) {
              onResumePlay();
            }
          }}
        >
          <Play size={14} aria-hidden="true" />
          <span>继续播放本集</span>
        </a>
      </div>
    </aside>
  );
}
