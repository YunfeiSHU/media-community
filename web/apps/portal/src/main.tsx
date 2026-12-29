import { createRoot } from 'react-dom/client';
import App from './App.tsx';
import './styles/global.css';
import './styles/player.css';
import './styles/pages.css';
import './styles/lobby.css';
import './styles/operations.css';

const container = document.getElementById('root');
if (!container) {
  throw new Error('Root element #root not found');
}

// Only the dual-listener gateway advertises this worker.
const navigation = performance.getEntriesByType('navigation')[0] as PerformanceNavigationTiming | undefined;
if ('serviceWorker' in navigator && location.protocol === 'https:' && navigation?.serverTiming) {
  void navigator.serviceWorker.getRegistration('/').then(async current => {
    const script = new URL('/vod-fallback.js', location.origin).href;
    const existing = current?.active ?? current?.waiting ?? current?.installing;
    if (existing && existing.scriptURL !== script) return;
    if (navigation.serverTiming.some(t => t.name === 'vodFallback')) {
      await navigator.serviceWorker.register(script);
    } else {
      await current?.unregister();
    }
  }).catch(() => { /* Browser-managed protocol fallback remains available. */ });
}

createRoot(container).render(<App />);
