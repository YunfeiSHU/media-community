import { useEffect, useState } from 'react';
import { Link, useLocation, useNavigate } from 'react-router-dom';
import { useAuthStore } from '@/features/auth/store';
import { useThemeStore } from '@/shared/store/theme';
import { Avatar } from '@/shared/ui/Avatar';
import { Icon, type IconName } from '@/shared/ui/Icon';
import { HeaderBanner } from './HeaderBanner';

interface NavItem {
  to: string;
  label: string;
  icon: IconName;
  exact?: boolean;
}

/**
 * 顶部导航：
 * - 首页桌面端呈现 B 站式「155px 氛围 Banner + 悬浮透明 64px 顶栏」，向下滚动后自动切换实体毛玻璃吸顶；
 * - 内页与移动端保持 64px 实体吸顶导航。
 */
export function SiteHeader() {
  const navigate = useNavigate();
  const location = useLocation();
  const [keyword, setKeyword] = useState('');
  const [scrolled, setScrolled] = useState(false);

  const status = useAuthStore((state) => state.status);
  const user = useAuthStore((state) => state.user);
  const logout = useAuthStore((state) => state.logout);
  const theme = useThemeStore((state) => state.theme);
  const toggleTheme = useThemeStore((state) => state.toggle);

  const isHome = location.pathname === '/';

  useEffect(() => {
    if (!isHome) {
      setScrolled(false);
      return;
    }
    const onScroll = () => setScrolled(window.scrollY > 90);
    onScroll();
    window.addEventListener('scroll', onScroll, { passive: true });
    return () => window.removeEventListener('scroll', onScroll);
  }, [isHome]);

  const returnTo = encodeURIComponent(location.pathname + location.search);

  const items: NavItem[] = [
    { to: '/', label: '首页', icon: 'tv', exact: true },
    { to: '/streams', label: '直播', icon: 'live' },
    { to: '/shop', label: '商城', icon: 'shop' },
    ...(status === 'authed'
      ? [
          { to: '/orders', label: '订单', icon: 'order' as IconName },
          { to: '/streams/manage', label: '开播', icon: 'live' as IconName },
          { to: '/studio/videos', label: '创作', icon: 'settings' as IconName },
          ...(user?.role === 'ADMIN'
            ? [{ to: '/admin', label: '管理', icon: 'alert' as IconName }]
            : []),
        ]
      : []),
  ];

  function isActive(item: NavItem): boolean {
    return item.exact ? location.pathname === item.to : location.pathname.startsWith(item.to);
  }

  function submit(event: React.FormEvent) {
    event.preventDefault();
    const q = keyword.trim();
    if (q) navigate(`/search?q=${encodeURIComponent(q)}`);
  }

  async function handleLogout() {
    await logout();
    navigate('/', { replace: true });
  }

  // 桌面端首页未滚动时为悬浮在 Banner 上的透明白色文字导航
  const overlayDesktop = isHome && !scrolled;

  const barPositionCls = isHome
    ? overlayDesktop
      ? 'sticky top-0 z-30 border-b border-line bg-card/95 backdrop-blur lg:fixed lg:inset-x-0 lg:top-0 lg:border-b-0 lg:bg-transparent lg:backdrop-blur-none'
      : 'sticky top-0 z-30 border-b border-line bg-card/95 shadow-card backdrop-blur lg:fixed lg:inset-x-0 lg:top-0'
    : 'sticky top-0 z-30 border-b border-line bg-card/95 backdrop-blur';

  return (
    <header className="relative">
      {isHome && <HeaderBanner />}

      <div className={`${barPositionCls} transition-colors duration-150`}>
        <div className="mx-auto flex h-header max-w-content items-center gap-3 px-4 sm:px-6">
          {/* 移动端 & 吸顶/内页品牌标识 */}
          <Link
            to="/"
            className={`flex shrink-0 items-center gap-2 text-base font-bold tracking-tight ${
              overlayDesktop ? 'text-ink lg:hidden' : 'text-ink'
            }`}
          >
            <span className="grid h-7 w-7 place-items-center rounded-[7px] bg-brand text-white">
              <Icon name="tv" size={16} />
            </span>
            <span>GiliGili</span>
          </Link>

          {/* 桌面主导航 */}
          <nav className="hidden shrink-0 items-center gap-0.5 lg:flex">
            {items.map((item) => {
              const active = isActive(item);
              const linkCls = overlayDesktop
                ? active
                  ? 'text-white font-semibold'
                  : 'text-white/95 hover:text-white'
                : active
                  ? 'bg-subtle font-medium text-brand'
                  : 'text-ink-secondary hover:bg-subtle hover:text-ink';
              return (
                <Link
                  key={item.to}
                  to={item.to}
                  className={`inline-flex h-8 shrink-0 items-center gap-1.5 rounded-[8px] px-2.5 text-[14px] transition-colors ${linkCls}`}
                >
                  <Icon name={item.icon} size={16} />
                  {item.label}
                </Link>
              );
            })}
          </nav>

          {/* B 站风格圆角矩形搜索框 */}
          <form
            onSubmit={submit}
            className="relative mx-auto min-w-[160px] flex-1 max-w-[360px]"
            role="search"
          >
            <label className="sr-only" htmlFor="site-search">
              搜索视频
            </label>
            <input
              id="site-search"
              value={keyword}
              onChange={(event) => setKeyword(event.target.value)}
              placeholder="搜索视频"
              className={`h-10 w-full rounded-[8px] border pl-3.5 pr-11 text-[14px] outline-none transition-colors ${
                overlayDesktop
                  ? 'border-line bg-subtle text-ink placeholder:text-ink-tertiary lg:border-white/30 lg:bg-white/90 lg:text-[#18191C] lg:placeholder:text-[#61666D] lg:focus:bg-white'
                  : 'border-transparent bg-subtle text-ink placeholder:text-ink-tertiary focus:border-brand focus:bg-card'
              }`}
            />
            <button
              type="submit"
              aria-label="搜索"
              className={`absolute right-1.5 top-1/2 grid h-8 w-8 -translate-y-1/2 place-items-center rounded-[6px] transition-colors ${
                overlayDesktop
                  ? 'text-ink-secondary hover:bg-black/5 lg:text-[#18191C]'
                  : 'text-ink-secondary hover:bg-black/5 dark:hover:bg-white/10'
              }`}
            >
              <Icon name="search" size={16} />
            </button>
          </form>

          {/* 右侧操作入口 */}
          <div className="flex shrink-0 items-center gap-2">
            <button
              type="button"
              onClick={toggleTheme}
              aria-label={theme === 'dark' ? '切换到浅色模式' : '切换到深色模式'}
              className={`grid h-9 w-9 place-items-center rounded-full transition-colors ${
                overlayDesktop
                  ? 'text-ink-secondary hover:bg-subtle lg:text-white/95 lg:hover:bg-white/15'
                  : 'text-ink-secondary hover:bg-subtle hover:text-ink'
              }`}
            >
              <Icon name={theme === 'dark' ? 'sun' : 'moon'} size={18} />
            </button>

            {status === 'authed' ? (
              <>
                <Link
                  to="/space"
                  className="flex items-center gap-2 rounded-full transition-transform hover:scale-105"
                  aria-label={user?.nickname ?? '我的空间'}
                >
                  <Avatar
                    src={user?.avatar}
                    alt={user?.nickname ?? '我的头像'}
                    className="h-9 w-9 ring-2 ring-white/40"
                  />
                </Link>
                <button
                  type="button"
                  onClick={() => void handleLogout()}
                  aria-label="退出登录"
                  title="退出登录"
                  className={`grid h-9 w-9 place-items-center rounded-full transition-colors ${
                    overlayDesktop
                      ? 'text-ink-tertiary hover:bg-subtle lg:text-white/90 lg:hover:bg-white/15'
                      : 'text-ink-tertiary hover:bg-subtle hover:text-ink'
                  }`}
                >
                  <Icon name="logout" size={17} />
                </button>
                <Link
                  to="/upload"
                  className="hidden h-[34px] items-center gap-1.5 rounded-[8px] bg-brand px-4 text-[13px] font-medium text-white transition-colors hover:bg-brand-hover sm:inline-flex"
                >
                  <Icon name="upload" size={15} />
                  投稿
                </Link>
              </>
            ) : (
              <>
                <Link
                  to={`/login?returnTo=${returnTo}`}
                  className="grid h-9 w-9 shrink-0 place-items-center rounded-full bg-brand-blue text-[12px] font-semibold text-white shadow-sm transition-opacity hover:opacity-90"
                >
                  登录
                </Link>
                <Link
                  to="/upload"
                  className="hidden h-[34px] items-center gap-1.5 rounded-[8px] bg-brand px-4 text-[13px] font-medium text-white transition-colors hover:bg-brand-hover sm:inline-flex"
                >
                  <Icon name="upload" size={15} />
                  投稿
                </Link>
              </>
            )}
          </div>
        </div>

        {/* 移动端第二行：横向滚动的胶囊导航 */}
        <nav className="no-scrollbar flex gap-1 overflow-x-auto border-t border-divider bg-card/95 px-3 py-1.5 lg:hidden">
          {items.map((item) => (
            <Link
              key={item.to}
              to={item.to}
              className={`inline-flex h-8 shrink-0 items-center gap-1.5 rounded-full px-3 text-sm transition-colors ${
                isActive(item)
                  ? 'bg-subtle font-medium text-brand'
                  : 'text-ink-secondary hover:bg-subtle hover:text-ink'
              }`}
            >
              <Icon name={item.icon} size={15} />
              {item.label}
            </Link>
          ))}
        </nav>
      </div>
    </header>
  );
}
