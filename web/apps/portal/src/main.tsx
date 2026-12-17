import { createRoot } from 'react-dom/client';
import App from './App.tsx';
import './styles/global.css';
import './styles/player.css';
import './styles/pages.css';

const container = document.getElementById('root');
if (!container) {
  throw new Error('Root element #root not found');
}

createRoot(container).render(<App />);
