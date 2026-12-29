import { useCallback, useEffect, useRef } from 'react';
import type { VodPlaybackSession } from '../../lib/types.ts';
import { api } from '../../lib/api.ts';
import { resolveVodDashUrl, resolveVodHlsUrl } from '../../lib/streamUrl.ts';
import { providerLabel } from '../../utils/misc.ts';
import type { LineOption } from '../PlayerStage.tsx';

export const VOD_SUBTITLES = ['中/英', '中', '英', '关闭'] as const;

export interface VodPlaybackSnapshot {
  videoId: string;
  episode: number;
  currentTime: number;
  duration: number;
  title: string;
  coverPath: string;
  ready: boolean;
}

export function buildVodLineOptions(
  session: VodPlaybackSession | null,
  minioHlsUrl: string,
  minioDashUrl: string,
): LineOption[] {
  if (!session) {
    return [];
  }
  const source = session.hlsLines.length > 0 ? session.hlsLines : session.dashLines;
  const usingDashLines = session.hlsLines.length === 0 && session.dashLines.length > 0;
  const mappedLines = source
    .slice()
    .sort((left, right) => left.priority - right.priority)
    .map((line, index) => {
      const mappedUrl = usingDashLines
        ? resolveVodDashUrl(null, [line]) || line.url
        : resolveVodHlsUrl(null, [line]) || line.url;
      return {
        id: `vod-${index}-${line.provider}`,
        provider: line.provider,
        label: `线路${index + 1} · ${providerLabel(line.provider)}`,
        url: mappedUrl,
        priority: line.priority,
      };
    })
    .filter((line) => line.url !== '');
  const defaultLineUrl = minioHlsUrl || minioDashUrl;
  if (mappedLines.length === 0 && defaultLineUrl !== '') {
    return [
      {
        id: 'vod-minio-cmaf',
        provider: 'minio',
        label: '线路1 · 默认线路',
        url: defaultLineUrl,
        priority: 1,
      },
    ];
  }
  return mappedLines;
}

export function useVodWatchHistoryReporter(params: {
  snapshot: VodPlaybackSnapshot;
  playing: boolean;
}) {
  const { snapshot, playing } = params;
  const playbackRef = useRef<VodPlaybackSnapshot>(snapshot);
  playbackRef.current = snapshot;
  const previousPlayingRef = useRef(playing);

  const reportWatchProgress = useCallback(
    (override?: { positionSec?: number; durationSec?: number }) => {
      const current = playbackRef.current;
      if (!current.ready || current.videoId === '') {
        return;
      }
      const positionRaw = override?.positionSec ?? current.currentTime;
      const durationRaw = override?.durationSec ?? current.duration;
      const positionSec = Math.max(
        0,
        Math.floor(Number.isFinite(positionRaw) ? positionRaw : 0),
      );
      const durationSec = Math.max(
        0,
        Math.floor(Number.isFinite(durationRaw) ? durationRaw : 0),
      );
      if (positionSec <= 0) {
        return;
      }
      void api
        .recordVodWatchHistory(current.videoId, {
          episode: current.episode,
          positionSec,
          durationSec,
          title: current.title,
          coverPath: current.coverPath,
        })
        .catch(() => undefined);
    },
    [],
  );

  const reportWatchProgressRef = useRef(reportWatchProgress);
  reportWatchProgressRef.current = reportWatchProgress;

  useEffect(() => {
    if (previousPlayingRef.current && !playing) {
      reportWatchProgressRef.current();
    }
    previousPlayingRef.current = playing;
  }, [playing]);

  useEffect(() => {
    if (!playing || !snapshot.ready || snapshot.videoId === '') {
      return undefined;
    }
    const timer = window.setInterval(() => {
      reportWatchProgressRef.current();
    }, 5000);
    return () => window.clearInterval(timer);
  }, [playing, snapshot.ready, snapshot.videoId]);

  useEffect(() => {
    return () => {
      reportWatchProgressRef.current();
    };
  }, []);

  useEffect(() => {
    if (typeof window === 'undefined') {
      return undefined;
    }
    const handlePageHide = (): void => {
      reportWatchProgressRef.current();
    };
    window.addEventListener('pagehide', handlePageHide);
    return () => window.removeEventListener('pagehide', handlePageHide);
  }, []);

  return { reportWatchProgress, reportWatchProgressRef };
}
