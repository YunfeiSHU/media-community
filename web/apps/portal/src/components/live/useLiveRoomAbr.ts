import { useCallback, useEffect, useRef, useState } from 'react';
import type { Dispatch, SetStateAction } from 'react';
import type { LiveRoomSession } from '../../lib/types.ts';
import { api } from '../../lib/api.ts';
import {
  fetchSrsActiveStreams,
  findSrsAbrStreamsForRoom,
  findSrsStreamForRoom,
} from '../../lib/srsStreams.ts';
import type { SrsActiveStream } from '../../lib/srsStreams.ts';
import { isAutoQualityId } from '../../lib/qualityControl.ts';
import type { ActiveHlsLevel, HlsLevelInfo } from '../../lib/qualityControl.ts';
import {
  isLiveDerivedQualityReady,
  LIVE_ABR_DERIVED_POLL_INTERVAL_MS,
  LIVE_ABR_DERIVED_POLL_TIMEOUT_MS,
  LIVE_ABR_RENEW_INTERVAL_MS,
  normalizeLiveDerivedQualityId,
  planLiveQualitySelection,
  resolveDerivedPollOutcome,
  shouldRefreshHlsMaster,
  shouldRenewLiveAbr,
} from '../../lib/liveAbrStrategy.ts';
import { errorText } from '../../utils/misc.ts';
import type { LineOption, QualityOption } from '../PlayerStage.tsx';
import { lineProtocolFor } from './liveRoomHelpers.ts';

export interface ToastPayload {
  tone: 'info' | 'success' | 'warning' | 'error';
  title: string;
  message?: string;
}

export interface UseLiveRoomAbrParams {
  session: LiveRoomSession | null;
  effectiveRoomId: string;
  isRoomLive: boolean;
  abrMasterHlsUrl: string;
  abrRoomIdentity: { roomId: string; srsApp: string; srsStream: string };
  liveAbrStreams: ReturnType<typeof findSrsAbrStreamsForRoom>;
  activeDerivedQualities: string[];
  liveQualityOptions: readonly QualityOption[];
  liveSources: { flvUrl: string; hlsUrl: string };
  lines: LineOption[];
  activeLineId: string;
  setActiveLineId: Dispatch<SetStateAction<string>>;
  qualityId: string;
  setQualityId: Dispatch<SetStateAction<string>>;
  liveProtocol: 'flv' | 'hls';
  setLiveProtocol: Dispatch<SetStateAction<'flv' | 'hls'>>;
  effectiveProtocol: 'flv' | 'hls';
  liveHlsLevels: HlsLevelInfo[];
  setLiveHlsLevels: Dispatch<SetStateAction<HlsLevelInfo[]>>;
  setActiveLiveHlsLevel: Dispatch<SetStateAction<ActiveHlsLevel | null>>;
  setSrsStreams: Dispatch<SetStateAction<SrsActiveStream[]>>;
  setMatchedSrsStream: Dispatch<SetStateAction<SrsActiveStream | null>>;
  setStreamError: Dispatch<SetStateAction<string | null>>;
  push: (toast: ToastPayload) => void;
}

export function useLiveRoomAbr(params: UseLiveRoomAbrParams) {
  const {
    session,
    effectiveRoomId,
    isRoomLive,
    abrMasterHlsUrl,
    abrRoomIdentity,
    liveAbrStreams,
    activeDerivedQualities,
    liveQualityOptions,
    liveSources,
    lines,
    activeLineId,
    setActiveLineId,
    qualityId,
    setQualityId,
    liveProtocol,
    setLiveProtocol,
    effectiveProtocol,
    liveHlsLevels,
    setLiveHlsLevels,
    setActiveLiveHlsLevel,
    setSrsStreams,
    setMatchedSrsStream,
    setStreamError,
    push,
  } = params;

  const [pendingDerivedQuality, setPendingDerivedQuality] = useState<string | null>(null);
  const [hlsRefreshNonce, setHlsRefreshNonce] = useState(0);
  const [lineLoading, setLineLoading] = useState(false);

  const pendingDerivedRef = useRef<{
    roomId: string;
    quality: string;
    cancelled: boolean;
    timer: number | null;
    deadline: number;
  } | null>(null);
  const hlsColdStartRefreshRef = useRef('');

  const cancelPendingDerived = useCallback((): void => {
    const pending = pendingDerivedRef.current;
    if (!pending) {
      return;
    }
    pending.cancelled = true;
    if (pending.timer !== null) {
      window.clearTimeout(pending.timer);
      pending.timer = null;
    }
    pendingDerivedRef.current = null;
    setPendingDerivedQuality(null);
  }, []);

  const resetAbrState = useCallback((): void => {
    cancelPendingDerived();
    hlsColdStartRefreshRef.current = '';
    setHlsRefreshNonce(0);
  }, [cancelPendingDerived]);

  useEffect(() => {
    return () => {
      const pending = pendingDerivedRef.current;
      if (pending) {
        pending.cancelled = true;
        if (pending.timer !== null) {
          window.clearTimeout(pending.timer);
          pending.timer = null;
        }
        pendingDerivedRef.current = null;
      }
    };
  }, []);

  // Refresh the real SRS stream status every 10 seconds so viewer counts stay truthful.
  useEffect(() => {
    const room = session?.room;
    if (!room || room.roomId === '') {
      return undefined;
    }
    let cancelled = false;
    const refresh = async (): Promise<void> => {
      try {
        const streams = await fetchSrsActiveStreams();
        if (cancelled) {
          return;
        }
        setSrsStreams(streams);
        setMatchedSrsStream(findSrsStreamForRoom(streams, room) ?? null);
      } catch {
        // Keep the last known stream state on transient SRS probe failures.
      }
    };
    const timer = window.setInterval(() => {
      void refresh();
    }, 10_000);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
    };
  }, [
    session?.room.roomId,
    session?.room.srsApp,
    session?.room.srsStream,
    setMatchedSrsStream,
    setSrsStreams,
  ]);

  // Switching protocol away from FLV cancels any pending derived auto-switch.
  useEffect(() => {
    if (effectiveProtocol !== 'flv') {
      cancelPendingDerived();
    } else {
      hlsColdStartRefreshRef.current = '';
    }
  }, [effectiveProtocol, cancelPendingDerived]);

  // HLS cold start: poll SRS for newly ready derivatives, then refresh master playlist once.
  useEffect(() => {
    if (!session || !isRoomLive || effectiveRoomId === '' || abrMasterHlsUrl === '') {
      return undefined;
    }
    if (effectiveProtocol !== 'hls') {
      return undefined;
    }
    if (liveHlsLevels.length > 1 || liveAbrStreams.derived.length > 0) {
      return undefined;
    }
    const roomIdentity = session.room;
    let cancelled = false;
    let timer: number | null = null;
    const deadline = Date.now() + LIVE_ABR_DERIVED_POLL_TIMEOUT_MS;
    async function poll(): Promise<void> {
      if (cancelled) {
        return;
      }
      try {
        const streams = await fetchSrsActiveStreams();
        if (cancelled) {
          return;
        }
        setSrsStreams(streams);
        const origin = findSrsStreamForRoom(streams, roomIdentity);
        if (origin) {
          setMatchedSrsStream(origin);
        }
        if (findSrsAbrStreamsForRoom(streams, abrRoomIdentity).derived.length > 0) {
          return;
        }
      } catch {
        // Keep polling until the bounded deadline on transient SRS failures.
      }
      if (!cancelled && Date.now() < deadline) {
        timer = window.setTimeout(() => {
          timer = null;
          void poll();
        }, LIVE_ABR_DERIVED_POLL_INTERVAL_MS);
      }
    }
    timer = window.setTimeout(() => {
      timer = null;
      void poll();
    }, LIVE_ABR_DERIVED_POLL_INTERVAL_MS);
    return () => {
      cancelled = true;
      if (timer !== null) {
        window.clearTimeout(timer);
      }
    };
  }, [
    session,
    isRoomLive,
    effectiveRoomId,
    abrMasterHlsUrl,
    effectiveProtocol,
    liveHlsLevels.length,
    liveAbrStreams.derived.length,
    abrRoomIdentity,
    setMatchedSrsStream,
    setSrsStreams,
  ]);

  useEffect(() => {
    if (!session || !isRoomLive) {
      return;
    }
    if (
      !shouldRefreshHlsMaster({
        effectiveProtocol,
        hlsLevelCount: liveHlsLevels.length,
        hasDerivedStreams: liveAbrStreams.derived.length > 0,
      })
    ) {
      return;
    }
    const signature = liveAbrStreams.derived.map((item) => item.quality).join(',');
    if (signature === '' || hlsColdStartRefreshRef.current === signature) {
      return;
    }
    hlsColdStartRefreshRef.current = signature;
    setHlsRefreshNonce((prev) => prev + 1);
  }, [
    session,
    isRoomLive,
    abrMasterHlsUrl,
    effectiveProtocol,
    liveHlsLevels.length,
    liveAbrStreams.derived,
  ]);

  const liveAbrRenewalEligible = shouldRenewLiveAbr({
    isRoomLive,
    effectiveProtocol,
    qualityId,
    pendingDerivedQuality,
  });
  const liveAbrRenewQualityRef = useRef<string | undefined>(undefined);
  liveAbrRenewQualityRef.current =
    pendingDerivedQuality ??
    (normalizeLiveDerivedQualityId(qualityId) ||
      (qualityId.trim().toLowerCase() !== 'origin' && !isAutoQualityId(qualityId)
        ? qualityId
        : undefined));

  useEffect(() => {
    if (!session || effectiveRoomId === '' || !liveAbrRenewalEligible) {
      return undefined;
    }
    const timer = window.setInterval(() => {
      void api
        .ensureLiveAbr(effectiveRoomId, liveAbrRenewQualityRef.current)
        .catch(() => undefined);
    }, LIVE_ABR_RENEW_INTERVAL_MS);
    return () => {
      window.clearInterval(timer);
    };
  }, [session, effectiveRoomId, liveAbrRenewalEligible]);

  const handleStreamError = useCallback(
    (message: string): void => {
      const fallbackHlsUrl = abrMasterHlsUrl || liveSources.hlsUrl;
      if (liveProtocol === 'flv' && fallbackHlsUrl !== '') {
        cancelPendingDerived();
        setLiveProtocol('hls');
        push({
          tone: 'warning',
          title: 'HTTP-FLV 拉流失败，已自动降级至 LL-HLS',
          message: `${message}（LL-HLS 兜底地址：${fallbackHlsUrl}）`,
        });
        return;
      }
      setStreamError(message);
      push({
        tone: 'error',
        title: '直播流播放失败',
        message,
      });
    },
    [
      liveProtocol,
      cancelPendingDerived,
      abrMasterHlsUrl,
      liveSources.hlsUrl,
      push,
      setLiveProtocol,
      setStreamError,
    ],
  );

  const wakeDerivedQuality = (derivedQuality: string): void => {
    const roomId = effectiveRoomId;
    if (roomId === '') {
      return;
    }
    cancelPendingDerived();
    const pending = {
      roomId,
      quality: derivedQuality,
      cancelled: false,
      timer: null as number | null,
      deadline: Date.now() + LIVE_ABR_DERIVED_POLL_TIMEOUT_MS,
    };
    pendingDerivedRef.current = pending;
    setPendingDerivedQuality(derivedQuality);
    void api.ensureLiveAbr(roomId, derivedQuality).catch(() => undefined);

    const scheduleNext = (): void => {
      if (pending.cancelled || pendingDerivedRef.current !== pending) {
        return;
      }
      pending.timer = window.setTimeout(() => {
        pending.timer = null;
        void poll();
      }, LIVE_ABR_DERIVED_POLL_INTERVAL_MS);
    };
    async function poll(): Promise<void> {
      if (pending.cancelled || pendingDerivedRef.current !== pending) {
        return;
      }
      let streams: SrsActiveStream[] | null = null;
      try {
        streams = await fetchSrsActiveStreams();
      } catch {
        streams = null;
      }
      if (pending.cancelled || pendingDerivedRef.current !== pending) {
        return;
      }
      const abrStreams = streams
        ? findSrsAbrStreamsForRoom(streams, abrRoomIdentity)
        : null;
      const ready = abrStreams
        ? abrStreams.derived.some(
            (item) => normalizeLiveDerivedQualityId(item.quality) === derivedQuality,
          )
        : false;
      const timedOut = Date.now() >= pending.deadline;
      const outcome = resolveDerivedPollOutcome({
        ready,
        timedOut,
        hasAbrMaster: abrMasterHlsUrl !== '',
      });
      if (outcome === 'wait') {
        scheduleNext();
        return;
      }
      pendingDerivedRef.current = null;
      setPendingDerivedQuality(null);
      if (outcome === 'switch-flv') {
        const readyStreams = streams ?? [];
        setSrsStreams(readyStreams);
        if (session?.room) {
          const origin = findSrsStreamForRoom(readyStreams, session.room);
          if (origin) {
            setMatchedSrsStream(origin);
          }
        }
        setQualityId(derivedQuality);
        push({
          tone: 'success',
          title: '低延迟 FLV 子流已就绪',
          message: `已自动切换到 ${derivedQuality.toUpperCase()} 低延迟 FLV 子流`,
        });
        return;
      }
      if (outcome === 'fallback-hls') {
        setQualityId(derivedQuality);
        setLiveProtocol('hls');
        push({
          tone: 'warning',
          title: '子流准备超时，已切换 HLS Master',
          message: `${derivedQuality.toUpperCase()} 衍生子流暂未就绪，已回退到 HLS 自动 ABR 主清单`,
        });
        return;
      }
      push({
        tone: 'warning',
        title: '子流准备超时',
        message: `${derivedQuality.toUpperCase()} 衍生子流仍未就绪，已保持当前原画播放`,
      });
    }
    scheduleNext();
  };

  const handleSelectQuality = (id: string): void => {
    const target = liveQualityOptions.find((item) => item.id === id);
    if (!target) {
      push({
        tone: 'error',
        title: '清晰度切换失败',
        message: '目标清晰度不可用，已保持当前清晰度',
      });
      return;
    }
    const plan = planLiveQualitySelection({
      qualityId: id,
      effectiveProtocol,
      activeDerivedQualities,
      abrMasterHlsUrl,
    });

    if (plan.action === 'origin') {
      cancelPendingDerived();
      if (id === qualityId) return;
      setQualityId(id);
      if (liveProtocol !== effectiveProtocol) setLiveProtocol(effectiveProtocol);
      push({
        tone: 'success',
        title: '已切换原画',
        message: `${target.label}${target.detail ? ` · ${target.detail}` : ''}`,
      });
      return;
    }

    if (plan.action === 'auto') {
      cancelPendingDerived();
      if (id === qualityId) return;
      setQualityId(id);
      if (abrMasterHlsUrl !== '') {
        setLiveProtocol('hls');
        push({
          tone: 'success',
          title: '已切换自动 ABR (HLS)',
          message: 'hls.js 将根据实时带宽自动升降清晰度',
        });
        return;
      }
      push({
        tone: 'success',
        title: '清晰度已切换',
        message: `${target.label}${target.detail ? ` · ${target.detail}` : ''}`,
      });
      return;
    }

    if (plan.derivedQuality === '') {
      cancelPendingDerived();
      if (id === qualityId) return;
      setQualityId(id);
      push({
        tone: 'success',
        title: '清晰度已切换',
        message: `${target.label}${target.detail ? ` · ${target.detail}` : ''}`,
      });
      return;
    }

    if (plan.action === 'hls-quality') {
      cancelPendingDerived();
      if (id === qualityId) return;
      setQualityId(id);
      if (plan.shouldEnsure && effectiveRoomId !== '') {
        void api
          .ensureLiveAbr(effectiveRoomId, plan.derivedQuality || undefined)
          .catch(() => undefined);
      }
      push({
        tone: 'success',
        title: '清晰度已切换',
        message: `${target.label}${target.detail ? ` · ${target.detail}` : ''}`,
      });
      return;
    }

    if (plan.action === 'flv-derived-ready') {
      cancelPendingDerived();
      if (id === qualityId) return;
      setQualityId(id);
      void api.ensureLiveAbr(effectiveRoomId, plan.derivedQuality).catch(() => undefined);
      push({
        tone: 'success',
        title: '已切换低延迟 FLV 子流',
        message: `${target.label}${target.detail ? ` · ${target.detail}` : ''}`,
      });
      return;
    }

    if (plan.waitForDerived) {
      if (qualityId !== id && pendingDerivedRef.current?.quality === plan.derivedQuality) {
        void api.ensureLiveAbr(effectiveRoomId, plan.derivedQuality).catch(() => undefined);
      } else {
        wakeDerivedQuality(plan.derivedQuality);
      }
      push({
        tone: 'warning',
        title: '清晰度准备中',
        message: '正在按需启动多画质转码，先保持原画播放，就绪后自动切换',
      });
    }
  };

  const handleHlsLevelsChange = useCallback(
    (levels: HlsLevelInfo[]): void => {
      setLiveHlsLevels(levels);
    },
    [setLiveHlsLevels],
  );

  const handleActiveLevelChange = useCallback(
    (level: ActiveHlsLevel): void => {
      setActiveLiveHlsLevel(level);
    },
    [setActiveLiveHlsLevel],
  );

  const handleSelectLine = async (id: string): Promise<void> => {
    if (lineLoading || id === activeLineId) {
      return;
    }
    const target = lines.find((line) => line.id === id);
    if (!target) {
      push({
        tone: 'error',
        title: '线路切换失败',
        message: '目标线路不可用，已保持当前线路',
      });
      return;
    }
    cancelPendingDerived();
    setLineLoading(true);
    try {
      const raw = await api.enterLiveRoom(effectiveRoomId, {
        region: target.provider,
        isp: 'telecom',
        hevcSupported: qualityId === 'origin',
      });
      if (!raw || !raw.room) {
        throw new Error('BFF 未返回可用签名流');
      }
      const targetProtocol = lineProtocolFor(target);
      setActiveLineId(id);
      setLiveProtocol(targetProtocol);
      if (targetProtocol === 'flv') {
        setLiveHlsLevels([]);
        setActiveLiveHlsLevel(null);
        const normalizedQuality = qualityId.trim().toLowerCase();
        if (
          isAutoQualityId(qualityId) ||
          (normalizedQuality !== 'origin' &&
            !isLiveDerivedQualityReady(activeDerivedQualities, qualityId))
        ) {
          setQualityId('origin');
        }
      }
      push({
        tone: 'success',
        title: 'CDN 线路已切换',
        message: `当前线路：${target.label}`,
      });
    } catch (error) {
      push({
        tone: 'error',
        title: '线路切换失败',
        message: `${errorText(error)}，已保持当前线路`,
      });
    } finally {
      setLineLoading(false);
    }
  };

  return {
    cancelPendingDerived,
    resetAbrState,
    hlsRefreshNonce,
    lineLoading,
    handleStreamError,
    handleSelectQuality,
    handleSelectLine,
    handleHlsLevelsChange,
    handleActiveLevelChange,
  };
}
