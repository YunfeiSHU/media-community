import { Outlet } from 'react-router-dom';
import { SiteHeader } from '@/widgets/site-header/SiteHeader';

export function SiteLayout() {
  return (
    <div className="flex min-h-full flex-col bg-page">
      <SiteHeader />
      <main className="mx-auto w-full max-w-content flex-1 px-4 py-5 sm:px-6 lg:px-8">
        <Outlet />
      </main>
      <footer className="border-t border-line py-6 text-center text-meta text-ink-tertiary">
        GiliGili · 音视频互动社区
      </footer>
    </div>
  );
}
