/** Lightweight path-based routing helpers (no external router dependency). */

export type RouteName =
  | 'home'
  | 'live'
  | 'liveRoom'
  | 'linkMic'
  | 'linkMicRoom'
  | 'vod'
  | 'vodDetail'
  | 'history'
  | 'upload'
  | 'liveStudio'
  | 'qoe'
  | 'notFound';

export type NavSection =
  | 'home'
  | 'live'
  | 'linkMic'
  | 'vod'
  | 'history'
  | 'upload'
  | 'liveStudio'
  | 'qoe';

export interface RouteMatch {
  name: RouteName;
  pathname: string;
  params: Record<string, string>;
  query: Record<string, string>;
  search: string;
}

export interface NavItem {
  label: string;
  to: string;
  section: NavSection;
}

export const NAV_ITEMS: readonly NavItem[] = [
  { label: '首页', to: '/', section: 'home' },
  { label: '直播', to: '/live', section: 'live' },
  { label: '连麦测试', to: '/link-mic', section: 'linkMic' },
  { label: '点播', to: '/vod', section: 'vod' },
  { label: '历史', to: '/history', section: 'history' },
  { label: '上传工作台', to: '/studio/upload', section: 'upload' },
  { label: '开播控台', to: '/studio/live', section: 'liveStudio' },
  { label: 'QoE监控', to: '/monitor/qoe', section: 'qoe' },
];

export function parseQueryString(search: string): Record<string, string> {
  const params = new URLSearchParams(search.startsWith('?') ? search.slice(1) : search);
  const result: Record<string, string> = {};
  for (const [key, value] of params.entries()) {
    result[key] = value;
  }
  return result;
}

function safeDecode(value: string): string {
  try {
    return decodeURIComponent(value);
  } catch {
    return value;
  }
}

function normalizePathname(pathname: string): string {
  if (!pathname || pathname === '/') {
    return '/';
  }
  const trimmed = pathname.replace(/\/+$/, '');
  return trimmed === '' ? '/' : trimmed;
}

export function matchRoute(pathname: string, search = ''): RouteMatch {
  const normalized = normalizePathname(pathname);
  const query = parseQueryString(search);
  const base = {
    pathname: normalized,
    query,
    search,
  };

  if (normalized === '/') {
    return { ...base, name: 'home', params: {} };
  }
  if (normalized === '/live') {
    return { ...base, name: 'live', params: {} };
  }
  const liveMatch = /^\/live\/([^/]+)$/.exec(normalized);
  if (liveMatch?.[1]) {
    return { ...base, name: 'liveRoom', params: { roomId: safeDecode(liveMatch[1]) } };
  }
  if (normalized === '/link-mic') {
    return { ...base, name: 'linkMic', params: {} };
  }
  const linkMicMatch = /^\/link-mic\/([^/]+)$/.exec(normalized);
  if (linkMicMatch?.[1]) {
    return { ...base, name: 'linkMicRoom', params: { roomId: safeDecode(linkMicMatch[1]) } };
  }
  if (normalized === '/vod') {
    return { ...base, name: 'vod', params: {} };
  }
  const vodMatch = /^\/vod\/([^/]+)$/.exec(normalized);
  if (vodMatch?.[1]) {
    return { ...base, name: 'vodDetail', params: { videoId: safeDecode(vodMatch[1]) } };
  }
  if (normalized === '/history') {
    return { ...base, name: 'history', params: {} };
  }
  if (normalized === '/studio/upload') {
    return { ...base, name: 'upload', params: {} };
  }
  if (normalized === '/studio/live') {
    return { ...base, name: 'liveStudio', params: {} };
  }
  if (normalized === '/monitor/qoe') {
    return { ...base, name: 'qoe', params: {} };
  }
  return { ...base, name: 'notFound', params: {} };
}

export function buildLivePath(roomId?: string): string {
  if (!roomId) {
    return '/live';
  }
  return `/live/${encodeURIComponent(roomId)}`;
}

export function buildLinkMicPath(roomId?: string, guestId?: string): string {
  const id = typeof roomId === 'string' ? roomId.trim() : '';
  if (id === '') {
    return '/link-mic';
  }
  const base = `/link-mic/${encodeURIComponent(id)}`;
  const guest = typeof guestId === 'string' ? guestId.trim() : '';
  if (guest === '') {
    return base;
  }
  return `${base}?micUid=${encodeURIComponent(guest)}`;
}

export function buildVodPath(videoId?: string, episode?: number, positionSec?: number): string {
  if (!videoId) {
    return '/vod';
  }
  const base = `/vod/${encodeURIComponent(videoId)}`;
  const params: string[] = [];
  if (typeof episode === 'number' && Number.isFinite(episode) && episode > 0) {
    params.push(`ep=${Math.floor(episode)}`);
  }
  if (typeof positionSec === 'number' && Number.isFinite(positionSec) && positionSec > 0) {
    params.push(`t=${Math.floor(positionSec)}`);
  }
  if (params.length === 0) {
    return base;
  }
  return `${base}?${params.join('&')}`;
}

export function resolveNavSection(name: RouteName): NavSection | null {
  switch (name) {
    case 'home':
      return 'home';
    case 'live':
    case 'liveRoom':
      return 'live';
    case 'linkMic':
    case 'linkMicRoom':
      return 'linkMic';
    case 'vod':
    case 'vodDetail':
      return 'vod';
    case 'history':
      return 'history';
    case 'upload':
      return 'upload';
    case 'liveStudio':
      return 'liveStudio';
    case 'qoe':
      return 'qoe';
    default:
      return null;
  }
}

export function isNavItemActive(item: NavItem, route: RouteMatch): boolean {
  return resolveNavSection(route.name) === item.section;
}
