import type { FormEvent, MutableRefObject } from 'react';
import { Gift, Send, Smile } from 'lucide-react';
import { DANMAKU_COLORS, formatLevelBadge } from '../../lib/liveState.ts';
import type { ChatMessage, ContributionEntry } from '../../lib/liveState.ts';
import { formatCurrency, formatTimestamp } from '../../lib/format.ts';
import { Avatar } from '../Avatar.tsx';
import { Spinner } from '../ui.tsx';
import { colorLabel } from './liveRoomHelpers.ts';

export interface LiveInteractSidebarProps {
  activeTab: 'chat' | 'rank';
  onChangeTab: (tab: 'chat' | 'rank') => void;
  topContributors: ContributionEntry[];
  contributions: ContributionEntry[];
  messages: ChatMessage[];
  chatListRef: MutableRefObject<HTMLDivElement | null>;
  chatInput: string;
  onChangeChatInput: (value: string) => void;
  colorIndex: number;
  onCycleColor: () => void;
  sendingDanmaku: boolean;
  onSubmitDanmaku: (event: FormEvent<HTMLFormElement>) => void;
  selfMicUid: string;
}

export function LiveInteractSidebar({
  activeTab,
  onChangeTab,
  topContributors,
  contributions,
  messages,
  chatListRef,
  chatInput,
  onChangeChatInput,
  colorIndex,
  onCycleColor,
  sendingDanmaku,
  onSubmitDanmaku,
  selfMicUid,
}: LiveInteractSidebarProps) {
  const activeColor = DANMAKU_COLORS[colorIndex % DANMAKU_COLORS.length] ?? '#F8FAFC';

  return (
    <aside className="live-side-panel" aria-label="直播间互动面板">
      <div className="side-tabs" role="tablist" aria-label="互动面板切换">
        <button
          type="button"
          role="tab"
          aria-selected={activeTab === 'chat'}
          className={`side-tab ${activeTab === 'chat' ? 'is-active' : ''}`.trim()}
          onClick={() => onChangeTab('chat')}
        >
          实时聊天
        </button>
        <button
          type="button"
          role="tab"
          aria-selected={activeTab === 'rank'}
          className={`side-tab ${activeTab === 'rank' ? 'is-active' : ''}`.trim()}
          onClick={() => onChangeTab('rank')}
        >
          贡献榜
        </button>
      </div>

      {activeTab === 'chat' ? (
        <div className="side-pane chat-pane" role="tabpanel" aria-label="实时聊天">
          {topContributors.length > 0 ? (
            <div className="podium" aria-label="贡献榜前三">
              {topContributors.map((entry, index) => {
                const ring = index === 0 ? 'gold' : index === 1 ? 'silver' : 'bronze';
                return (
                  <div key={entry.uid} className="podium-item">
                    <Avatar name={entry.name} hue={entry.hue} size={44} ring={ring} />
                    <span className="podium-rank tabular-nums">No.{index + 1}</span>
                    <span className="podium-name">{entry.name}</span>
                  </div>
                );
              })}
            </div>
          ) : null}

          <div
            className="chat-list"
            ref={chatListRef}
            role="log"
            aria-live="polite"
            aria-label="聊天消息"
          >
            {messages.length === 0 ? (
              <p className="queue-empty chat-empty">
                暂无实时消息，发送弹幕后将通过后端实时广播
              </p>
            ) : null}
            {messages.map((message) => (
              <div
                key={message.id}
                className={`chat-message ${message.kind === 'gift' ? 'chat-message-gift' : ''} ${message.isSelf ? 'is-self' : ''}`.trim()}
              >
                {message.kind === 'gift' ? (
                  <>
                    <span className="chat-level lv-high tabular-nums">
                      {formatLevelBadge(message.level)}
                    </span>
                    <span className="chat-user">{message.user}</span>
                    <Gift size={14} className="chat-gift-icon" aria-hidden="true" />
                    <span className="chat-text chat-gift-text">{message.text}</span>
                    <span className="chat-time tabular-nums">
                      {formatTimestamp(message.timestamp)}
                    </span>
                  </>
                ) : (
                  <>
                    <span
                      className={`chat-level tabular-nums ${message.level >= 40 ? 'lv-high' : message.level >= 25 ? 'lv-mid' : 'lv-low'}`}
                    >
                      {formatLevelBadge(message.level)}
                    </span>
                    <span className="chat-user">{message.user}</span>
                    <span className="chat-text">{message.text}</span>
                  </>
                )}
              </div>
            ))}
          </div>

          <form className="chat-input-row" onSubmit={onSubmitDanmaku}>
            <button
              type="button"
              className="chat-color-btn"
              aria-label={`切换弹幕颜色，当前 ${colorLabel(activeColor)}`}
              title="切换弹幕颜色"
              onClick={onCycleColor}
            >
              <Smile size={18} aria-hidden="true" style={{ color: activeColor }} />
            </button>
            <input
              type="text"
              className="chat-input"
              value={chatInput}
              maxLength={60}
              onChange={(event) => onChangeChatInput(event.target.value)}
              placeholder="发条弹幕互动..."
              aria-label="弹幕输入框"
            />
            <button
              type="submit"
              className="btn btn-primary btn-sm chat-send-btn"
              disabled={chatInput.trim() === '' || sendingDanmaku}
            >
              {sendingDanmaku ? <Spinner size={14} /> : <Send size={14} aria-hidden="true" />}
              <span>发送</span>
            </button>
          </form>
        </div>
      ) : null}

      {activeTab === 'rank' ? (
        <div className="side-pane rank-pane" role="tabpanel" aria-label="贡献榜">
          <div className="rank-summary">
            <strong>实时贡献榜</strong>
            <span>礼物结算后即时更新</span>
          </div>
          {contributions.length === 0 ? (
            <p className="queue-empty">暂无贡献记录，送出礼物后将实时上榜</p>
          ) : (
            <ol className="rank-list">
              {contributions.map((entry, index) => (
                <li
                  key={entry.uid}
                  className={`rank-row ${entry.uid === selfMicUid ? 'is-self' : ''}`.trim()}
                >
                  <span
                    className={`rank-index tabular-nums ${index < 3 ? 'is-top' : ''}`.trim()}
                  >
                    {String(index + 1).padStart(2, '0')}
                  </span>
                  <Avatar name={entry.name} hue={entry.hue} size={34} />
                  <span className="rank-name">
                    {entry.name}
                    {entry.uid === selfMicUid ? '（我）' : ''}
                  </span>
                  {entry.uid !== entry.name ? (
                    <span className="rank-uid tabular-nums">{entry.uid}</span>
                  ) : null}
                  <span className="rank-score tabular-nums">
                    {formatCurrency(entry.scoreCents)}
                  </span>
                </li>
              ))}
            </ol>
          )}
        </div>
      ) : null}
    </aside>
  );
}
