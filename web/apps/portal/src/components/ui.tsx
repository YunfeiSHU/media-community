import type { ReactNode } from 'react';
import { LoaderCircle } from 'lucide-react';

export function Spinner({ size = 16, className = '' }: { size?: number; className?: string }) {
  return <LoaderCircle size={size} className={`spin ${className}`.trim()} aria-hidden="true" />;
}

export function LiveBadge({ label = 'LIVE', compact = false }: { label?: string; compact?: boolean }) {
  return (
    <span className={`live-badge ${compact ? 'live-badge-compact' : ''}`.trim()}>
      <span className="live-dot" aria-hidden="true" />
      <span className="tabular-nums">{label}</span>
    </span>
  );
}

export function TagChip({ children, tone = 'default' }: { children: ReactNode; tone?: 'default' | 'accent' | 'cyan' | 'muted' }) {
  return <span className={`tag-chip tag-chip-${tone}`}>{children}</span>;
}

export interface ToggleSwitchProps {
  checked: boolean;
  onChange: (checked: boolean) => void;
  label: string;
  disabled?: boolean;
}

export function ToggleSwitch({ checked, onChange, label, disabled = false }: ToggleSwitchProps) {
  return (
    <button
      type="button"
      role="switch"
      aria-checked={checked}
      aria-label={label}
      disabled={disabled}
      className={`toggle-switch ${checked ? 'is-on' : ''}`.trim()}
      onClick={() => onChange(!checked)}
    >
      <span className="toggle-knob" aria-hidden="true" />
    </button>
  );
}

export function StatusPill({
  tone,
  children,
  icon,
}: {
  tone: 'success' | 'warning' | 'danger' | 'info' | 'neutral';
  children: ReactNode;
  icon?: ReactNode;
}) {
  return (
    <span className={`status-pill status-pill-${tone}`}>
      {icon}
      <span>{children}</span>
    </span>
  );
}
