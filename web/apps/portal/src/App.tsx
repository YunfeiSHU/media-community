import { lazy, Suspense, useCallback, useEffect, useState } from 'react';
import { Compass, Home } from 'lucide-react';
import type { RouteMatch } from './lib/routes.ts';
import { matchRoute } from './lib/routes.ts';
import { useReducedMotion } from './hooks/useReducedMotion.ts';
import { TopNav } from './components/TopNav.tsx';
import { HomeLobbyPage } from './pages/HomeLobbyPage.tsx';

const LiveRoomPage = lazy(() =>
  import('./pages/LiveRoomPage.tsx').then(module => ({ default: module.LiveRoomPage })),
);
const VodPlayerPage = lazy(() =>
  import('./pages/VodPlayerPage.tsx').then(module => ({ default: module.VodPlayerPage })),
);
const VodUploadStudioPage = lazy(() =>
  import('./pages/VodUploadStudioPage.tsx').then(module => ({ default: module.VodUploadStudioPage })),
);
const LiveAnchorStudioPage = lazy(() =>
  import('./pages/LiveAnchorStudioPage.tsx').then(module => ({ default: module.LiveAnchorStudioPage })),
);
const QoeMonitorPage = lazy(() =>
  import('./pages/QoeMonitorPage.tsx').then(module => ({ default: module.QoeMonitorPage })),
);
const WatchHistoryPage = lazy(() =>
  import('./pages/WatchHistoryPage.tsx').then(module => ({ default: module.WatchHistoryPage })),
);
const LinkMicStudioPage = lazy(() =>
  import('./pages/LinkMicStudioPage.tsx').then(module => ({ default: module.LinkMicStudioPage })),
);

interface LocationState {
  pathname: string;
  search: string;
}

function readLocation(): LocationState {
  if (typeof window === 'undefined') {
    return { pathname: '/', search: '' };
  }
  return { pathname: window.location.pathname, search: window.location.search };
}

const PAGE_TITLES: Record<string, string> = {
  home: 'STREAMING · 媒体平台',
  live: 'LIVE STREAM · 直播大厅',
  liveRoom: 'LIVE STREAM · 直播间',
  linkMic: 'LIVE STREAM · 连麦测试室',
  linkMicRoom: 'LIVE STREAM · 连麦测试室',
  vod: 'CINEVAULT · 4K 点播影院',
  vodDetail: 'CINEVAULT · 播放',
  history: 'CINEVAULT · 观看历史',
  upload: 'STREAMING 创作中心 · 上传工作台',
  liveStudio: 'STREAMING 开播控台',
  qoe: 'STREAMING 播放质量',
  notFound: 'STREAMING · 页面不存在',
};

export default function App() {
  const [location, setLocation] = useState<LocationState>(() => readLocation());
  const reducedMotion = useReducedMotion();
  const route: RouteMatch = matchRoute(location.pathname, location.search);

  useEffect(() => {
    const onPopState = (): void => {
      setLocation(readLocation());
    };
    window.addEventListener('popstate', onPopState);
    return () => window.removeEventListener('popstate', onPopState);
  }, []);

  useEffect(() => {
    document.title = PAGE_TITLES[route.name] ?? PAGE_TITLES.home ?? 'STREAMING';
  }, [route.name]);

  const navigate = useCallback((to: string, options: { replace?: boolean } = {}) => {
    if (typeof window === 'undefined') {
      return;
    }
    const current = `${window.location.pathname}${window.location.search}`;
    if (to === current) {
      return;
    }
    try {
      if (options.replace) {
        window.history.replaceState(null, '', to);
      } else {
        window.history.pushState(null, '', to);
      }
    } catch {
      window.location.assign(to);
      return;
    }
    setLocation(readLocation());
    if (!options.replace) {
      window.scrollTo({ top: 0, behavior: 'auto' });
    }
  }, []);

  const renderPage = () => {
    switch (route.name) {
      case 'home':
        return <HomeLobbyPage route={route} navigate={navigate} reducedMotion={reducedMotion} />;
      case 'live':
      case 'liveRoom':
        return <LiveRoomPage route={route} navigate={navigate} reducedMotion={reducedMotion} />;
      case 'linkMic':
      case 'linkMicRoom':
        return <LinkMicStudioPage route={route} navigate={navigate} reducedMotion={reducedMotion} />;
      case 'vod':
      case 'vodDetail':
        return <VodPlayerPage route={route} navigate={navigate} reducedMotion={reducedMotion} />;
      case 'history':
        return <WatchHistoryPage route={route} navigate={navigate} reducedMotion={reducedMotion} />;
      case 'upload':
        return <VodUploadStudioPage route={route} navigate={navigate} reducedMotion={reducedMotion} />;
      case 'liveStudio':
        return <LiveAnchorStudioPage route={route} navigate={navigate} reducedMotion={reducedMotion} />;
      case 'qoe':
        return <QoeMonitorPage route={route} navigate={navigate} reducedMotion={reducedMotion} />;
      default:
        return <NotFoundPage navigate={navigate} />;
    }
  };

  return (
    <div className="app-shell" data-route={route.name}>
      <TopNav route={route} navigate={navigate} />
      <main className="app-main">
        <Suspense fallback={<div className="page" role="status">正在加载页面…</div>}>
          {renderPage()}
        </Suspense>
      </main>
    </div>
  );
}

function NotFoundPage({ navigate }: { navigate: (to: string) => void }) {
  return (
    <div className="page not-found-page">
      <div className="empty-state">
        <Compass size={42} aria-hidden="true" />
        <h1>页面走丢了</h1>
        <p>你访问的路径不存在，或者直播 / 点播房间已经被移除。</p>
        <div className="not-found-actions">
          <button type="button" className="btn btn-primary" onClick={() => navigate('/')}>
            <Home size={16} aria-hidden="true" />
            <span>返回首页</span>
          </button>
          <button type="button" className="btn btn-secondary" onClick={() => navigate('/live')}>
            <span>进入直播大厅</span>
          </button>
        </div>
      </div>
    </div>
  );
}
