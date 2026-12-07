import { Link } from 'react-router-dom';
import { useThemeStore } from '@/shared/store/theme';

/**
 * 首页顶部 155px 氛围插画 Banner（对标 B 站网页端秋林/星空头图 + 左下角小电视标识）。
 * 使用纯内联 SVG 绘制，零外链依赖，支持浅色（秋日暖林）与深色（静谧夜林）双模式。
 */
export function HeaderBanner() {
  const theme = useThemeStore((state) => state.theme);
  const dark = theme === 'dark';

  return (
    <div
      aria-hidden
      className="relative hidden h-[155px] w-full overflow-hidden select-none lg:block"
    >
      <svg
        viewBox="0 0 1600 155"
        preserveAspectRatio="xMidYMid slice"
        className="h-full w-full"
      >
        <defs>
          <linearGradient id="bili-sky" x1="0" y1="0" x2="1" y2="1">
            {dark ? (
              <>
                <stop offset="0%" stopColor="#141824" />
                <stop offset="50%" stopColor="#1F2437" />
                <stop offset="100%" stopColor="#1A2639" />
              </>
            ) : (
              <>
                <stop offset="0%" stopColor="#D69E4E" />
                <stop offset="48%" stopColor="#E6B86A" />
                <stop offset="100%" stopColor="#8CA47A" />
              </>
            )}
          </linearGradient>
          <radialGradient id="bili-sun" cx="56%" cy="32%" r="42%">
            <stop offset="0%" stopColor={dark ? '#60A5FA' : '#FFF7D6'} stopOpacity={dark ? '0.24' : '0.78'} />
            <stop offset="100%" stopColor={dark ? '#1E293B' : '#E6B86A'} stopOpacity="0" />
          </radialGradient>
        </defs>

        <rect width="1600" height="155" fill="url(#bili-sky)" />
        <rect width="1600" height="155" fill="url(#bili-sun)" />

        {/* 远景山林与步道 */}
        <path
          d="M0 112 Q 260 82 540 105 T 1120 96 T 1600 108 V 155 H 0 Z"
          fill={dark ? '#141925' : '#9E7742'}
          fillOpacity="0.48"
        />
        <path
          d="M0 126 Q 380 104 820 122 T 1600 116 V 155 H 0 Z"
          fill={dark ? '#0F131C' : '#6A5B3E'}
          fillOpacity="0.65"
        />
        <path
          d="M740 155 Q 815 112 870 96 L 892 96 Q 875 122 930 155 Z"
          fill={dark ? '#283044' : '#E5D3A8'}
          fillOpacity="0.52"
        />

        {/* 树干剪影（模拟 B 站秋日林荫透视感） */}
        <g fill={dark ? '#0B0E15' : '#4E3824'} fillOpacity="0.72">
          <rect x="70" y="0" width="22" height="155" />
          <rect x="195" y="0" width="14" height="155" />
          <rect x="330" y="0" width="18" height="155" />
          <rect x="1190" y="0" width="18" height="155" />
          <rect x="1340" y="0" width="24" height="155" />
          <rect x="1485" y="0" width="16" height="155" />
        </g>

        {/* 树冠与光斑 */}
        <g fill={dark ? '#243049' : '#F0B654'} fillOpacity={dark ? '0.45' : '0.48'}>
          <circle cx="88" cy="18" r="68" />
          <circle cx="235" cy="10" r="56" />
          <circle cx="1220" cy="14" r="64" />
          <circle cx="1370" cy="22" r="76" />
          <circle cx="1510" cy="12" r="58" />
        </g>

        {/* 飘落红叶 / 星尘粒子 */}
        <g fill={dark ? '#93C5FD' : '#FB7299'} fillOpacity={dark ? '0.55' : '0.72'}>
          <ellipse cx="420" cy="58" rx="5" ry="2.5" transform="rotate(-24 420 58)" />
          <ellipse cx="640" cy="82" rx="4.5" ry="2" transform="rotate(18 640 82)" />
          <ellipse cx="980" cy="64" rx="5" ry="2.2" transform="rotate(-14 980 64)" />
          <ellipse cx="1110" cy="94" rx="4" ry="2" transform="rotate(32 1110 94)" />
          <ellipse cx="520" cy="118" rx="4" ry="2" transform="rotate(-35 520 118)" />
        </g>
      </svg>

      {/* 顶部暗色梯度遮罩，确保白色文字导航高对比可读 */}
      <div className="bili-header-scrim pointer-events-none absolute inset-x-0 top-0 h-20" />
      <div className="pointer-events-none absolute inset-x-0 bottom-0 h-12 bg-gradient-to-t from-black/35 to-transparent" />

      {/* 左下角品牌标识（对应 B 站 Banner .inner-logo） */}
      <div className="pointer-events-none absolute inset-x-0 bottom-4 mx-auto max-w-content px-6">
        <Link
          to="/"
          tabIndex={-1}
          className="pointer-events-auto inline-flex items-center gap-2.5 text-white drop-shadow-sm"
        >
          <span className="grid h-9 w-9 place-items-center rounded-[10px] bg-brand text-white shadow">
            <svg viewBox="0 0 24 24" width={20} height={20} fill="none" stroke="currentColor" strokeWidth={2.2} strokeLinecap="round" strokeLinejoin="round">
              <path d="M8 3l4 4 4-4M4 7h16a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V9a2 2 0 0 1 2-2Z" />
              <path d="M9 12v3M15 12v3" />
            </svg>
          </span>
          <span className="text-[22px] font-bold tracking-tight">GiliGili</span>
        </Link>
      </div>
    </div>
  );
}
