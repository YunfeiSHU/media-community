import { useId } from 'react';

export interface AvatarProps {
  name: string;
  hue?: number;
  size?: number;
  ring?: 'gold' | 'silver' | 'bronze' | 'live' | 'none';
  online?: boolean;
  className?: string;
}

function initialOf(name: string): string {
  const trimmed = (name ?? '').trim();
  if (trimmed === '') {
    return 'U';
  }
  return Array.from(trimmed)[0] ?? 'U';
}

export function Avatar({
  name,
  hue = 330,
  size = 36,
  ring = 'none',
  online = false,
  className = '',
}: AvatarProps) {
  const gradientId = useId().replace(/[^a-zA-Z0-9_-]/g, '');
  const safeHue = Number.isFinite(hue) ? ((hue % 360) + 360) % 360 : 330;
  return (
    <span
      className={`avatar avatar-ring-${ring} ${className}`.trim()}
      style={{ width: size, height: size, fontSize: Math.max(10, Math.round(size * 0.4)) }}
      title={name}
    >
      <svg width={size} height={size} viewBox="0 0 48 48" aria-hidden="true">
        <defs>
          <linearGradient id={`av-${gradientId}`} x1="0" y1="0" x2="1" y2="1">
            <stop offset="0%" stopColor={`hsl(${safeHue} 70% 52%)`} />
            <stop offset="100%" stopColor={`hsl(${(safeHue + 55) % 360} 62% 28%)`} />
          </linearGradient>
        </defs>
        <circle cx="24" cy="24" r="24" fill={`url(#av-${gradientId})`} />
        <circle cx="24" cy="19" r="8" fill="rgba(248,250,252,0.26)" />
        <path d="M8 44c2.4-9 9.4-14 16-14s13.6 5 16 14z" fill="rgba(248,250,252,0.2)" />
      </svg>
      <span className="avatar-initial" aria-hidden="true">
        {initialOf(name)}
      </span>
      {online ? <span className="avatar-online" aria-hidden="true" /> : null}
    </span>
  );
}
