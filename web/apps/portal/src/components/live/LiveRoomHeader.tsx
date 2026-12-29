import { Check, Mic, PhoneOff, Plus, Share2, Users, X } from 'lucide-react';
import { formatCount } from '../../lib/format.ts';
import { Avatar } from '../Avatar.tsx';
import { LiveBadge } from '../ui.tsx';

export interface LiveRoomHeaderProps {
  title: string;
  anchorName: string;
  viewers: number;
  roomNo: string;
  wsStatusMeta: { tone: string; label: string };
  followed: boolean;
  onFollow: () => void;
  onShare: () => void;
  inRoomRtcActive: boolean;
  linkMicAvailable: boolean;
  linkMicBusy: boolean;
  linkMicApplyState: 'idle' | 'pending' | 'approved' | 'rejected';
  onApplyOrJoinLinkMic: () => void;
  onLeaveLinkMic: () => void;
  onOpenLinkMicStudio: () => void;
  onBackToLiveHall: () => void;
}

export function LiveRoomHeader({
  title,
  anchorName,
  viewers,
  roomNo,
  wsStatusMeta,
  followed,
  onFollow,
  onShare,
  inRoomRtcActive,
  linkMicAvailable,
  linkMicBusy,
  linkMicApplyState,
  onApplyOrJoinLinkMic,
  onLeaveLinkMic,
  onOpenLinkMicStudio,
  onBackToLiveHall,
}: LiveRoomHeaderProps) {
  return (
    <header className="live-room-header">
      <div className="live-host-block">
        <Avatar name={anchorName} hue={345} size={46} ring="live" online />
        <div className="live-host-text">
          <div className="live-title-row">
            <h1 className="live-room-title">{title}</h1>
            <LiveBadge />
          </div>
          <div className="live-meta-row">
            <span className="live-meta-item live-anchor-name">主播: {anchorName}</span>
            <span className="live-meta-item">
              <Users size={14} aria-hidden="true" />
              <span className="tabular-nums">{formatCount(viewers)} 在线</span>
            </span>
            <span className="live-meta-item tabular-nums">房号: {roomNo}</span>
            <span
              className={`live-ws-status is-${wsStatusMeta.tone}`}
              role="status"
              aria-live="polite"
              title="Centrifugo WebSocket 实时互动通道"
            >
              <span className="live-ws-dot" aria-hidden="true" />
              <span>{wsStatusMeta.label}</span>
            </span>
          </div>
        </div>
      </div>
      <div className="live-header-actions">
        <button
          type="button"
          className={`btn btn-sm ${followed ? 'btn-secondary' : 'btn-primary'}`}
          onClick={onFollow}
          aria-pressed={followed}
        >
          {followed ? <Check size={15} aria-hidden="true" /> : <Plus size={15} aria-hidden="true" />}
          <span>{followed ? '已关注' : '关注'}</span>
        </button>
        <button type="button" className="btn btn-secondary btn-sm" onClick={onShare}>
          <Share2 size={15} aria-hidden="true" />
          <span>分享</span>
        </button>
        {inRoomRtcActive ? (
          <button
            type="button"
            className="btn btn-sm btn-primary"
            disabled={linkMicBusy}
            onClick={onLeaveLinkMic}
          >
            <PhoneOff size={14} aria-hidden="true" />
            <span>下麦</span>
          </button>
        ) : linkMicAvailable ? (
          <button
            type="button"
            className="btn btn-sm btn-primary"
            disabled={linkMicBusy || linkMicApplyState === 'pending'}
            onClick={onApplyOrJoinLinkMic}
          >
            <Mic size={14} aria-hidden="true" />
            <span>
              {linkMicApplyState === 'pending'
                ? '待主播审批…'
                : linkMicApplyState === 'approved'
                  ? '立即上麦'
                  : '申请连麦'}
            </span>
          </button>
        ) : null}
        <button
          type="button"
          className="btn btn-sm btn-cyan-outline live-linkmic-entry"
          onClick={onOpenLinkMicStudio}
        >
          <span>进入连麦测试室</span>
        </button>
        <button
          type="button"
          className="icon-button live-mobile-close"
          aria-label="返回直播大厅"
          onClick={onBackToLiveHall}
        >
          <X size={19} aria-hidden="true" />
        </button>
      </div>
    </header>
  );
}
