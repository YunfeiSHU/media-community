import type { MutableRefObject } from 'react';
import { Mic, MicOff, PhoneOff, Video, VideoOff } from 'lucide-react';
import type { RtcSessionMode } from '@media/player-sdk';
import type { LinkMicRtcSnapshot } from '../../lib/linkMicRtc.ts';
import { Avatar } from '../Avatar.tsx';
import { uidHue } from './liveRoomHelpers.ts';

export interface LiveLinkMicBarProps {
  rtcMode: RtcSessionMode;
  rtcSnapshot: LinkMicRtcSnapshot;
  selfDisplayName: string;
  selfMicUid: string;
  linkMicBusy: boolean;
  localVideoRef: MutableRefObject<HTMLVideoElement | null>;
  remoteVideoRefs: MutableRefObject<Map<string, HTMLVideoElement | null>>;
  onToggleMute: () => void;
  onToggleCamera: () => void;
  onLeave: () => void;
}

export function LiveLinkMicBar({
  rtcMode,
  rtcSnapshot,
  selfDisplayName,
  selfMicUid,
  linkMicBusy,
  localVideoRef,
  remoteVideoRefs,
  onToggleMute,
  onToggleCamera,
  onLeave,
}: LiveLinkMicBarProps) {
  return (
    <div className="live-rtc-overlay" role="region" aria-label="直播间实时音视频连麦">
      <div className="live-rtc-stage-grid">
        <div className="live-rtc-tile is-local">
          {rtcSnapshot.cameraEnabled ? (
            <video
              ref={localVideoRef}
              autoPlay
              muted
              playsInline
              className="live-rtc-video"
            />
          ) : (
            <div className="live-rtc-audio-placeholder">
              <Avatar name={selfDisplayName} hue={uidHue(selfMicUid)} size={54} online />
              <span>{selfDisplayName}（语音连麦中）</span>
            </div>
          )}
        </div>
        {rtcSnapshot.remoteVideoIdentities.map((identity) => (
          <div key={identity} className="live-rtc-tile">
            <video
              ref={(el) => {
                remoteVideoRefs.current.set(identity, el);
              }}
              autoPlay
              playsInline
              className="live-rtc-video"
            />
            <span className="live-rtc-tile-label">{identity}</span>
          </div>
        ))}
      </div>
      <div className="live-rtc-bar">
        <span className="live-rtc-badge">
          {rtcMode === 'switching-to-rtc' ? '正在 <1s 切入 RTC…' : 'RTC 连麦互通中 · CDN 已静默暂停'}
        </span>
        <div className="live-rtc-controls">
          <button
            type="button"
            className="btn btn-secondary btn-sm"
            onClick={onToggleMute}
          >
            {rtcSnapshot.localMuted ? <MicOff size={14} /> : <Mic size={14} />}
            <span>{rtcSnapshot.localMuted ? '取消静音' : '静音'}</span>
          </button>
          <button
            type="button"
            className="btn btn-secondary btn-sm"
            onClick={onToggleCamera}
          >
            {rtcSnapshot.cameraEnabled ? <VideoOff size={14} /> : <Video size={14} />}
            <span>{rtcSnapshot.cameraEnabled ? '关闭摄像头' : '开启摄像头'}</span>
          </button>
          <button
            type="button"
            className="btn btn-primary btn-sm"
            disabled={linkMicBusy}
            onClick={onLeave}
          >
            <PhoneOff size={14} />
            <span>下麦恢复 CDN</span>
          </button>
        </div>
      </div>
    </div>
  );
}
