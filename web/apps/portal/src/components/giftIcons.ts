import { Car, Coins, Crown, Gem, Heart, Mic, Rocket } from 'lucide-react';
import type { LucideIcon } from 'lucide-react';
import type { GiftIconKey } from '../lib/catalog.ts';

export const GIFT_ICON_MAP: Record<GiftIconKey, LucideIcon> = {
  heart: Heart,
  mic: Mic,
  crown: Crown,
  rocket: Rocket,
  diamond: Gem,
  car: Car,
  coins: Coins,
};

export function giftIconForKey(key: string | undefined): LucideIcon {
  if (key && key in GIFT_ICON_MAP) {
    return GIFT_ICON_MAP[key as GiftIconKey];
  }
  return Heart;
}
