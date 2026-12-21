import { useEffect, useState } from 'react';
import type { FormEvent, MouseEvent } from 'react';
import {
  Clapperboard,
  Globe,
  Radio,
  Search,
  UploadCloud,
  UserRound,
} from 'lucide-react';
import type { RouteMatch } from '../lib/routes.ts';
import { NAV_ITEMS, isNavItemActive } from '../lib/routes.ts';
import { Avatar } from './Avatar.tsx';

export interface TopNavProps {
  route: RouteMatch;
  navigate: (to: string, options?: { replace?: boolean }) => void;
}

function brandFor(route: RouteMatch): { title: string; suffix: string } {
  switch (route.name) {
    case 'vod':
    case 'vodDetail':
    case 'history':
      return { title: 'CINEVAULT', suffix: '' };
    case 'live':
    case 'liveRoom':
    case 'linkMic':
    case 'linkMicRoom':
      return { title: 'LIVE STREAM', suffix: '' };
    case 'upload':
      return { title: 'STREAMING', suffix: '创作中心' };
    case 'liveStudio':
      return { title: 'STREAMING', suffix: '开播控台' };
    case 'qoe':
      return { title: 'STREAMING', suffix: '质量与调度中心' };
    default:
      return { title: 'STREAMING', suffix: '' };
  }
}

export function TopNav({ route, navigate }: TopNavProps) {
  const brand = brandFor(route);
  const [query, setQuery] = useState(route.query.q ?? '');

  useEffect(() => {
    setQuery(route.query.q ?? '');
  }, [route.query.q]);

  const submitSearch = (event: FormEvent<HTMLFormElement>): void => {
    event.preventDefault();
    const trimmed = query.trim();
    navigate(trimmed === '' ? '/' : `/?q=${encodeURIComponent(trimmed)}`);
  };

  const goTo = (to: string) => (event: MouseEvent<HTMLAnchorElement>) => {
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) {
      return;
    }
    event.preventDefault();
    navigate(to);
  };

  const primaryAction = (): void => {
    if (route.name === 'upload') {
      const dropzone = document.getElementById('upload-dropzone');
      if (dropzone) {
        dropzone.scrollIntoView({ behavior: 'smooth', block: 'center' });
      } else {
        navigate('/studio/upload');
      }
      return;
    }
    navigate('/studio/live');
  };

  return (
    <header className="top-nav">
      <div className="top-nav-inner">
        <a href="/" className="brand" onClick={goTo('/')} aria-label="STREAMING 首页">
          <span className="brand-mark" aria-hidden="true">
            <Clapperboard size={18} strokeWidth={2.4} />
          </span>
          <span className="brand-text">
            <span className="brand-title">{brand.title}</span>
            {brand.suffix ? <span className="brand-suffix">{brand.suffix}</span> : null}
          </span>
        </a>

        <nav className="nav-links" aria-label="主导航">
          {NAV_ITEMS.map((item) => {
            const active = isNavItemActive(item, route);
            return (
              <a
                key={item.to}
                href={item.to}
                className={`nav-link ${active ? 'is-active' : ''}`.trim()}
                aria-current={active ? 'page' : undefined}
                onClick={goTo(item.to)}
              >
                {item.label}
              </a>
            );
          })}
        </nav>

        <form className="nav-search" role="search" onSubmit={submitSearch}>
          <Search size={16} className="nav-search-icon" aria-hidden="true" />
          <input
            type="search"
            value={query}
            onChange={(event) => setQuery(event.target.value)}
            placeholder={
              route.name === 'vod' || route.name === 'vodDetail' || route.name === 'history'
                ? '搜索 4K 影片、剧集…'
                : '搜索直播、电影或主播'
            }
            aria-label="搜索直播、影视或主播"
            className="nav-search-input"
          />
        </form>

        <div className={`nav-actions ${route.name === 'qoe' ? 'nav-actions-compact' : ''}`.trim()}>
          {route.name === 'qoe' ? (
            <>
              <span className="nav-status-chip">
                <Globe size={14} aria-hidden="true" />
                <span>华东 · 电信</span>
              </span>
              <span className="nav-status-chip nav-status-live">
                <span className="live-dot" aria-hidden="true" />
                <span>实时心跳 10s</span>
              </span>
            </>
          ) : null}
          {route.name === 'liveStudio' ? (
            <span className="nav-status-chip nav-status-broadcast">
              <span className="live-dot" aria-hidden="true" />
              <span className="tabular-nums">直播中 00:42:18</span>
            </span>
          ) : null}
          {route.name === 'live' || route.name === 'liveRoom' ? (
            <button
              type="button"
              className="btn btn-secondary btn-sm nav-action-btn"
              onClick={() => navigate('/monitor/qoe')}
            >
              <UserRound size={15} aria-hidden="true" />
              <span>消息</span>
            </button>
          ) : null}
          <span className="nav-avatar" title="当前用户：夜航星">
            <Avatar name="夜航星" hue={340} size={32} ring="live" />
          </span>
          <button type="button" className="btn btn-primary btn-sm nav-cta" onClick={primaryAction}>
            {route.name === 'upload' ? (
              <>
                <UploadCloud size={15} aria-hidden="true" />
                <span>上传视频</span>
              </>
            ) : (
              <>
                <Radio size={15} aria-hidden="true" />
                <span>我要开播</span>
              </>
            )}
          </button>
        </div>
      </div>

      <nav className="mobile-nav-strip" aria-label="移动端主导航">
        {NAV_ITEMS.map((item) => {
          const active = isNavItemActive(item, route);
          return (
            <a
              key={item.to}
              href={item.to}
              className={`mobile-nav-link ${active ? 'is-active' : ''}`.trim()}
              aria-current={active ? 'page' : undefined}
              onClick={goTo(item.to)}
            >
              {item.label}
            </a>
          );
        })}
      </nav>
    </header>
  );
}
