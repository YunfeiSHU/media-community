import { Gift } from 'lucide-react';
import { GIFT_CATALOG } from '../../lib/catalog.ts';
import type { GiftItem } from '../../lib/catalog.ts';
import { formatCurrency, formatGiftPrice } from '../../lib/format.ts';
import { giftIconForKey } from '../giftIcons.ts';
import { Spinner } from '../ui.tsx';

export interface LiveGiftTrayProps {
  selectedGiftId: string;
  selectedGift: GiftItem | undefined;
  balanceCents: number;
  recharging: boolean;
  sendingGift: boolean;
  onSelectGift: (giftId: string) => void;
  onRecharge: () => void;
  onSendGift: () => void;
}

export function LiveGiftTray({
  selectedGiftId,
  selectedGift,
  balanceCents,
  recharging,
  sendingGift,
  onSelectGift,
  onRecharge,
  onSendGift,
}: LiveGiftTrayProps) {
  return (
    <div className="gift-bar" aria-label="礼物栏">
      <div className="gift-list">
        {GIFT_CATALOG.map((gift) => {
          const Icon = giftIconForKey(gift.icon);
          const active = gift.id === selectedGiftId;
          return (
            <button
              key={gift.id}
              type="button"
              className={`gift-item ${active ? 'is-active' : ''}`.trim()}
              aria-label={`选择礼物 ${gift.name}，${formatGiftPrice(gift.priceCents)} 币`}
              aria-pressed={active}
              onClick={() => onSelectGift(gift.id)}
            >
              <span
                className="gift-item-icon"
                style={{ color: gift.color, background: `${gift.color}1f` }}
              >
                <Icon size={20} aria-hidden="true" />
              </span>
              <span className="gift-item-name">{gift.name}</span>
              <span className="gift-item-price tabular-nums">
                <span className="coin-dot" aria-hidden="true" />
                {formatGiftPrice(gift.priceCents)}
              </span>
            </button>
          );
        })}
      </div>
      <div className="gift-actions">
        <span className="balance-chip tabular-nums">余额 {formatCurrency(balanceCents)}</span>
        <button
          type="button"
          className="btn btn-secondary btn-sm"
          onClick={onRecharge}
          disabled={recharging}
        >
          充值
        </button>
        <button
          type="button"
          className="btn btn-primary btn-sm"
          onClick={onSendGift}
          disabled={sendingGift}
        >
          {sendingGift ? <Spinner size={14} /> : <Gift size={15} aria-hidden="true" />}
          <span>送礼{selectedGift ? ` · ${selectedGift.name}` : ''}</span>
        </button>
      </div>
    </div>
  );
}
