import { useCallback, useEffect, useRef, useState } from 'react';
import { CheckCircle, CircleAlert, Info, TriangleAlert, X } from 'lucide-react';

export type ToastTone = 'info' | 'success' | 'warning' | 'error';

export interface ToastItem {
  id: number;
  tone: ToastTone;
  title: string;
  message?: string;
}

export interface ToastApi {
  toasts: ToastItem[];
  push: (toast: { tone?: ToastTone; title: string; message?: string }) => void;
  dismiss: (id: number) => void;
}

export function useToast(): ToastApi {
  const [toasts, setToasts] = useState<ToastItem[]>([]);
  const nextId = useRef(0);
  const timers = useRef<Map<number, number>>(new Map());

  const dismiss = useCallback((id: number) => {
    setToasts((prev) => prev.filter((item) => item.id !== id));
    const timer = timers.current.get(id);
    if (timer !== undefined) {
      window.clearTimeout(timer);
      timers.current.delete(id);
    }
  }, []);

  const push = useCallback<ToastApi['push']>(
    (toast) => {
      nextId.current += 1;
      const id = nextId.current;
      const item: ToastItem = {
        id,
        tone: toast.tone ?? 'info',
        title: toast.title,
        message: toast.message,
      };
      setToasts((prev) => [...prev.slice(-3), item]);
      const timer = window.setTimeout(() => {
        setToasts((prev) => prev.filter((entry) => entry.id !== id));
        timers.current.delete(id);
      }, 3800);
      timers.current.set(id, timer);
    },
    [],
  );

  useEffect(() => {
    const pending = timers.current;
    return () => {
      for (const timer of pending.values()) {
        window.clearTimeout(timer);
      }
      pending.clear();
    };
  }, []);

  return { toasts, push, dismiss };
}

const TONE_ICON = {
  info: Info,
  success: CheckCircle,
  warning: TriangleAlert,
  error: CircleAlert,
} as const;

const TONE_LABEL = {
  info: '提示',
  success: '成功',
  warning: '注意',
  error: '错误',
} as const;

export function ToastViewport({ toasts, onDismiss }: { toasts: readonly ToastItem[]; onDismiss: (id: number) => void }) {
  if (toasts.length === 0) {
    return null;
  }
  return (
    <div className="toast-viewport" role="region" aria-label="消息通知">
      {toasts.map((toast) => {
        const Icon = TONE_ICON[toast.tone];
        return (
          <div key={toast.id} className={`toast-item toast-${toast.tone}`} role="status">
            <Icon size={18} className="toast-icon" aria-hidden="true" />
            <div className="toast-content">
              <div className="toast-title">
                <span className="sr-only">{TONE_LABEL[toast.tone]}：</span>
                {toast.title}
              </div>
              {toast.message ? <div className="toast-message">{toast.message}</div> : null}
            </div>
            <button
              type="button"
              className="toast-close"
              aria-label="关闭通知"
              onClick={() => onDismiss(toast.id)}
            >
              <X size={14} aria-hidden="true" />
            </button>
          </div>
        );
      })}
    </div>
  );
}
