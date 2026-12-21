/**
 * Pure live-room interaction state helpers (mic seats, applicants, chat and
 * contribution ranking). Kept framework-free for Node unit tests.
 */

export const MAX_MIC_SEATS = 9;

export interface MicSeat {
  uid: string;
  name: string;
  role: 'host' | 'cohost' | 'guest';
  micEnabled: boolean;
  joinedAt: number;
}

export interface MicApplicant {
  uid: string;
  name: string;
  level: number;
  status: 'pending' | 'approved' | 'ignored';
  appliedAt: number;
  note?: string;
}

export interface LiveRoomUiState {
  seats: MicSeat[];
  applicants: MicApplicant[];
}

export interface BackendLiveRoomMicState {
  anchorUid: string;
  anchorName?: string;
  activeMicUids: readonly string[];
  maxMicSlots?: number;
}

export interface HydrateRoomUiStateOptions {
  selfUid?: string;
  selfName?: string;
  now?: number;
}

/**
 * Hydrates the live-room UI seats from the real backend `room` payload:
 * the host (`anchorUid`) plus every deduplicated `activeMicUids` guest.
 * Demo applicants are intentionally empty because `JoinLinkMic` seats guests
 * immediately in `activeMicUids` when a slot is free.
 */
export function hydrateRoomUiStateFromBackend(
  room: BackendLiveRoomMicState,
  options: HydrateRoomUiStateOptions = {},
): LiveRoomUiState {
  const now =
    typeof options.now === 'number' && Number.isFinite(options.now)
      ? options.now
      : Date.now();
  const anchorUid = (room?.anchorUid ?? '').trim() || 'anchor';
  const anchorNameRaw =
    typeof room?.anchorName === 'string' ? room.anchorName.trim() : '';
  const selfUid = (options.selfUid ?? '').trim();
  const selfName = (options.selfName ?? '').trim();
  const hostName =
    anchorNameRaw !== ''
      ? anchorNameRaw
      : selfUid !== '' && selfUid === anchorUid && selfName !== ''
        ? selfName
        : anchorUid;
  const seats: MicSeat[] = [
    {
      uid: anchorUid,
      name: hostName,
      role: 'host',
      micEnabled: true,
      joinedAt: now - 600_000,
    },
  ];
  const seen = new Set<string>([anchorUid]);
  const activeMicUids = Array.isArray(room?.activeMicUids) ? room.activeMicUids : [];
  let guestIndex = 0;
  for (const rawUid of activeMicUids) {
    const uid = typeof rawUid === 'string' ? rawUid.trim() : '';
    if (uid === '' || seen.has(uid)) {
      continue;
    }
    seen.add(uid);
    const name =
      selfUid !== '' && uid === selfUid && selfName !== ''
        ? selfName
        : uid;
    seats.push({
      uid,
      name,
      role: 'guest',
      micEnabled: true,
      joinedAt: now + guestIndex,
    });
    guestIndex += 1;
  }
  return { seats, applicants: [] };
}

export function seatCount(state: LiveRoomUiState): number {
  return state.seats.length;
}

export function canApproveMoreSeats(state: LiveRoomUiState, count = 1): boolean {
  return (
    Number.isInteger(count) &&
    count >= 1 &&
    state.seats.length + count <= MAX_MIC_SEATS
  );
}

export interface ApproveResult {
  state: LiveRoomUiState;
  approved: boolean;
  reason: string;
}

export function approveApplicant(
  state: LiveRoomUiState,
  uid: string,
  now = Date.now(),
): ApproveResult {
  const applicant = state.applicants.find((item) => item.uid === uid);
  if (!applicant) {
    return { state, approved: false, reason: '未找到该连麦申请' };
  }
  if (applicant.status === 'approved' || state.seats.some((seat) => seat.uid === uid)) {
    return { state, approved: false, reason: '该用户已在连麦席位上' };
  }
  if (!canApproveMoreSeats(state)) {
    return {
      state,
      approved: false,
      reason: `连麦席位已满（最多 ${MAX_MIC_SEATS} 席）`,
    };
  }
  const nextSeats: MicSeat[] = [
    ...state.seats,
    { uid, name: applicant.name, role: 'guest', micEnabled: true, joinedAt: now },
  ];
  const nextApplicants = state.applicants.map((item) =>
    item.uid === uid ? { ...item, status: 'approved' as const } : item,
  );
  return {
    state: { seats: nextSeats, applicants: nextApplicants },
    approved: true,
    reason: '',
  };
}

export function ignoreApplicant(state: LiveRoomUiState, uid: string): LiveRoomUiState {
  return {
    seats: state.seats,
    applicants: state.applicants.map((item) =>
      item.uid === uid && item.status === 'pending'
        ? { ...item, status: 'ignored' as const }
        : item,
    ),
  };
}

export function toggleSeatMic(state: LiveRoomUiState, uid: string): LiveRoomUiState {
  return {
    seats: state.seats.map((seat) =>
      seat.uid === uid ? { ...seat, micEnabled: !seat.micEnabled } : seat,
    ),
    applicants: state.applicants,
  };
}

export function removeSeat(state: LiveRoomUiState, uid: string): LiveRoomUiState {
  const target = state.seats.find((seat) => seat.uid === uid);
  if (!target || target.role === 'host') {
    return state;
  }
  return {
    seats: state.seats.filter((seat) => seat.uid !== uid),
    applicants: state.applicants.map((item) =>
      item.uid === uid ? { ...item, status: 'ignored' as const } : item,
    ),
  };
}

export function applyForMic(
  state: LiveRoomUiState,
  applicant: { uid: string; name: string; level?: number; note?: string },
  now = Date.now(),
): LiveRoomUiState {
  const uid = applicant.uid.trim();
  if (uid === '') {
    return state;
  }
  if (state.seats.some((seat) => seat.uid === uid)) {
    return state;
  }
  const existing = state.applicants.find((item) => item.uid === uid);
  if (existing) {
    return {
      seats: state.seats,
      applicants: state.applicants.map((item) =>
        item.uid === uid
          ? { ...item, status: 'pending', appliedAt: now, note: applicant.note ?? item.note }
          : item,
      ),
    };
  }
  return {
    seats: state.seats,
    applicants: [
      ...state.applicants,
      {
        uid,
        name: applicant.name || '观众',
        level: applicant.level ?? 1,
        status: 'pending',
        appliedAt: now,
        note: applicant.note,
      },
    ],
  };
}

/* -------------------------------------------------------------------------- */
/* Chat / ranking                                                              */
/* -------------------------------------------------------------------------- */

export type ChatKind = 'chat' | 'gift' | 'system';

export interface ChatMessage {
  id: string;
  user: string;
  level: number;
  text: string;
  kind: ChatKind;
  color?: string;
  giftName?: string;
  giftCount?: number;
  timestamp: number;
  isSelf?: boolean;
}

export interface ContributionEntry {
  uid: string;
  name: string;
  scoreCents: number;
  hue: number;
}

export const DANMAKU_COLORS: readonly string[] = [
  '#F8FAFC',
  '#FDE047',
  '#F472B6',
  '#22D3EE',
  '#A78BFA',
  '#FB7185',
];

export function appendChatMessage(
  messages: readonly ChatMessage[],
  message: ChatMessage,
  limit = 80,
): ChatMessage[] {
  const next = [...messages, message];
  return next.length > limit ? next.slice(next.length - limit) : next;
}

export function addContribution(
  entries: readonly ContributionEntry[],
  addition: { uid: string; name: string; amountCents: number; hue?: number },
): ContributionEntry[] {
  const amount = Math.max(0, Math.round(addition.amountCents));
  if (amount <= 0) {
    return [...entries];
  }
  const found = entries.find((entry) => entry.uid === addition.uid);
  const next = found
    ? entries.map((entry) =>
        entry.uid === addition.uid
          ? { ...entry, scoreCents: entry.scoreCents + amount }
          : entry,
      )
    : [
        ...entries,
        {
          uid: addition.uid,
          name: addition.name,
          scoreCents: amount,
          hue: addition.hue ?? 300,
        },
      ];
  return next.sort((left, right) => right.scoreCents - left.scoreCents).slice(0, 12);
}

export function createGiftMessage(options: {
  id: string;
  user: string;
  level?: number;
  giftName: string;
  giftCount: number;
  now?: number;
}): ChatMessage {
  return {
    id: options.id,
    user: options.user,
    level: options.level ?? 1,
    text: `送出 ${options.giftName} x${options.giftCount}`,
    kind: 'gift',
    giftName: options.giftName,
    giftCount: options.giftCount,
    timestamp: options.now ?? Date.now(),
  };
}

export function formatLevelBadge(level: number): string {
  const safe = Math.max(1, Math.floor(level));
  return `Lv.${safe}`;
}

export function formatMicSlotSummary(
  state: LiveRoomUiState,
  maxSlots: number = MAX_MIC_SEATS,
): string {
  const safeSlots =
    typeof maxSlots === 'number' && Number.isFinite(maxSlots) && maxSlots > 0
      ? Math.floor(maxSlots)
      : MAX_MIC_SEATS;
  return `${state.seats.length}/${safeSlots}`;
}
