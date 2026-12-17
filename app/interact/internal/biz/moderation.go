package biz

import (
	"context"
	"strings"
	"sync"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	"github.com/media-project/media-project/pkg/moderation"
)

const (
	// DefaultViolationMuteThreshold is the number of consecutive violating
	// danmaku messages that automatically mutes a user.
	DefaultViolationMuteThreshold = 3
	// DefaultMuteDuration is the automatic mute duration after hitting the
	// violation threshold.
	DefaultMuteDuration = 10 * time.Minute

	// ModerationTargetDanmaku identifies a blocked danmaku audit event.
	ModerationTargetDanmaku = "danmaku"
	// ModerationTargetUser identifies a user-level audit event such as mute.
	ModerationTargetUser = "user"
	// ModerationActionBlocked records a blocked message.
	ModerationActionBlocked = "blocked"
	// ModerationActionMuted records an automatic mute.
	ModerationActionMuted = "muted"
)

// TextModerator checks user-generated text for violations. The default
// implementation is *moderation.TrieFilter.
type TextModerator interface {
	Check(text string) moderation.MatchResult
}

// MuteState is a snapshot of a user's moderation violation and mute state.
type MuteState struct {
	UserUID         string
	ViolationCount  int
	MutedUntil      time.Time
	Reason          string
	LastViolationAt time.Time
}

// MuteStore persists per-user violation counts and mute expiry times.
type MuteStore interface {
	MuteStatus(ctx context.Context, userUID string, now time.Time) (muted bool, mutedUntil time.Time, err error)
	AddViolation(ctx context.Context, userUID string, at time.Time, reason string) (count int, err error)
	SetMute(ctx context.Context, userUID string, until time.Time, reason string) error
	ResetViolations(ctx context.Context, userUID string) error
}

// ModerationEvent is an audit event recorded for compliance (matching the
// interact.moderation_events schema columns).
type ModerationEvent struct {
	TargetType       string   `json:"target_type"`
	TargetID         string   `json:"target_id"`
	UserUID          string   `json:"user_uid"`
	RoomID           string   `json:"room_id"`
	Action           string   `json:"action"`
	Reason           string   `json:"reason"`
	MatchedWords     []string `json:"matched_words,omitempty"`
	MutedUntilUnixMs int64    `json:"muted_until_unix_ms,omitempty"`
	CreatedAtUnixMs  int64    `json:"created_at_unix_ms"`
}

// ModerationEventSink records moderation audit events. Production
// implementations persist to interact.moderation_events or a Kafka topic.
type ModerationEventSink interface {
	RecordModerationEvent(ctx context.Context, event ModerationEvent) error
}

type memoryMuteState struct {
	violationCount  int
	mutedUntil      time.Time
	reason          string
	lastViolationAt time.Time
}

// MemoryMuteStore is a concurrency-safe in-memory MuteStore for local dev and
// tests. Production deployments should back MuteStore with Redis or Postgres.
type MemoryMuteStore struct {
	mu     sync.Mutex
	states map[string]*memoryMuteState
}

var _ MuteStore = (*MemoryMuteStore)(nil)

// NewMemoryMuteStore constructs an empty MemoryMuteStore.
func NewMemoryMuteStore() *MemoryMuteStore {
	return &MemoryMuteStore{states: make(map[string]*memoryMuteState)}
}

func (s *MemoryMuteStore) stateLocked(userUID string, now time.Time) *memoryMuteState {
	if s.states == nil {
		s.states = make(map[string]*memoryMuteState)
	}
	state, ok := s.states[userUID]
	if !ok {
		state = &memoryMuteState{}
		s.states[userUID] = state
	}
	if !state.mutedUntil.IsZero() && !state.mutedUntil.After(now) {
		state.mutedUntil = time.Time{}
		state.violationCount = 0
		state.reason = ""
	}
	return state
}

// MuteStatus reports whether the user is muted at now.
func (s *MemoryMuteStore) MuteStatus(ctx context.Context, userUID string, now time.Time) (bool, time.Time, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return false, time.Time{}, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	state, ok := s.states[userUID]
	if !ok {
		return false, time.Time{}, nil
	}
	if state.mutedUntil.After(now) {
		return true, state.mutedUntil, nil
	}
	if !state.mutedUntil.IsZero() {
		state.mutedUntil = time.Time{}
		state.violationCount = 0
		state.reason = ""
	}
	return false, time.Time{}, nil
}

// AddViolation increments the user's consecutive violation count and returns
// the updated count.
func (s *MemoryMuteStore) AddViolation(ctx context.Context, userUID string, at time.Time, reason string) (int, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.stateLocked(userUID, at)
	state.violationCount++
	state.lastViolationAt = at
	if reason != "" {
		state.reason = reason
	}
	return state.violationCount, nil
}

// SetMute records the mute expiry time for the user.
func (s *MemoryMuteStore) SetMute(ctx context.Context, userUID string, until time.Time, reason string) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.stateLocked(userUID, time.Now())
	state.mutedUntil = until
	if reason != "" {
		state.reason = reason
	}
	return nil
}

// ResetViolations clears the user's consecutive violation counter.
func (s *MemoryMuteStore) ResetViolations(ctx context.Context, userUID string) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if state, ok := s.states[userUID]; ok {
		state.violationCount = 0
		if !state.mutedUntil.After(time.Now()) {
			state.reason = ""
		}
	}
	return nil
}

// State returns a snapshot of a user's moderation state.
func (s *MemoryMuteStore) State(userUID string) MuteState {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, ok := s.states[userUID]
	if !ok {
		return MuteState{UserUID: userUID}
	}
	return MuteState{
		UserUID:         userUID,
		ViolationCount:  state.violationCount,
		MutedUntil:      state.mutedUntil,
		Reason:          state.reason,
		LastViolationAt: state.lastViolationAt,
	}
}

// MemoryModerationEventSink records moderation audit events in memory.
type MemoryModerationEventSink struct {
	mu     sync.RWMutex
	events []ModerationEvent
}

var _ ModerationEventSink = (*MemoryModerationEventSink)(nil)

// NewMemoryModerationEventSink constructs an empty MemoryModerationEventSink.
func NewMemoryModerationEventSink() *MemoryModerationEventSink {
	return &MemoryModerationEventSink{}
}

// RecordModerationEvent appends an audit event.
func (s *MemoryModerationEventSink) RecordModerationEvent(ctx context.Context, event ModerationEvent) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.events = append(s.events, event)
	s.mu.Unlock()
	return nil
}

// Events returns a snapshot of recorded audit events in order.
func (s *MemoryModerationEventSink) Events() []ModerationEvent {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]ModerationEvent(nil), s.events...)
}

// WithModeration configures the optional text moderator and mute store. Nil
// arguments keep the existing dependency (the constructor defaults to an empty
// TrieFilter, MemoryMuteStore and MemoryModerationEventSink).
func (uc *InteractUsecase) WithModeration(moderator TextModerator, muteStore MuteStore) *InteractUsecase {
	uc.moderationMu.Lock()
	defer uc.moderationMu.Unlock()
	if moderator != nil {
		uc.moderator = moderator
	}
	if muteStore != nil {
		uc.muteStore = muteStore
	}
	return uc
}

// WithModerationEventSink overrides the audit event sink used to record
// blocked-message and auto-mute events.
func (uc *InteractUsecase) WithModerationEventSink(sink ModerationEventSink) *InteractUsecase {
	uc.moderationMu.Lock()
	defer uc.moderationMu.Unlock()
	if sink != nil {
		uc.auditSink = sink
	}
	return uc
}

// ModerationEvents returns recorded audit events when the active sink is the
// in-memory default; otherwise it returns nil.
func (uc *InteractUsecase) ModerationEvents() []ModerationEvent {
	uc.moderationMu.RLock()
	sink := uc.auditSink
	uc.moderationMu.RUnlock()
	memorySink, ok := sink.(*MemoryModerationEventSink)
	if !ok {
		return nil
	}
	return memorySink.Events()
}

// moderateDanmaku runs pre-broadcast moderation before rate limiting and
// returns blocked=true when the message must not be broadcast.
func (uc *InteractUsecase) moderateDanmaku(ctx context.Context, roomID, userUID, content string) (bool, error) {
	uc.moderationMu.RLock()
	moderator := uc.moderator
	muteStore := uc.muteStore
	auditSink := uc.auditSink
	threshold := uc.violationThreshold
	muteDuration := uc.muteDuration
	uc.moderationMu.RUnlock()

	if threshold <= 0 {
		threshold = DefaultViolationMuteThreshold
	}
	if muteDuration <= 0 {
		muteDuration = DefaultMuteDuration
	}

	now := time.Now()
	if muteStore != nil {
		muted, _, err := muteStore.MuteStatus(ctx, userUID, now)
		if err != nil {
			return false, commonv1.ErrorErrorReasonUnspecified("check mute status: %v", err)
		}
		if muted {
			event := ModerationEvent{
				TargetType:      ModerationTargetDanmaku,
				TargetID:        roomID,
				UserUID:         userUID,
				RoomID:          roomID,
				Action:          ModerationActionBlocked,
				Reason:          "user is muted",
				CreatedAtUnixMs: now.UnixMilli(),
			}
			if err := recordModerationEvent(ctx, auditSink, event); err != nil {
				return false, err
			}
			return true, nil
		}
	}

	if moderator != nil {
		result := moderator.Check(content)
		if result.Hit || len(result.Words) > 0 {
			reason := "sensitive content detected"
			if len(result.Words) > 0 {
				reason = "sensitive words: " + strings.Join(result.Words, ",")
			}
			count := 0
			if muteStore != nil {
				var err error
				count, err = muteStore.AddViolation(ctx, userUID, now, reason)
				if err != nil {
					return false, commonv1.ErrorErrorReasonUnspecified("record violation: %v", err)
				}
			}
			blockedEvent := ModerationEvent{
				TargetType:      ModerationTargetDanmaku,
				TargetID:        roomID,
				UserUID:         userUID,
				RoomID:          roomID,
				Action:          ModerationActionBlocked,
				Reason:          reason,
				MatchedWords:    append([]string(nil), result.Words...),
				CreatedAtUnixMs: now.UnixMilli(),
			}
			if err := recordModerationEvent(ctx, auditSink, blockedEvent); err != nil {
				return false, err
			}
			if muteStore != nil && count >= threshold {
				until := now.Add(muteDuration)
				if err := muteStore.SetMute(ctx, userUID, until, reason); err != nil {
					return false, commonv1.ErrorErrorReasonUnspecified("set mute: %v", err)
				}
				muteEvent := ModerationEvent{
					TargetType:       ModerationTargetUser,
					TargetID:         userUID,
					UserUID:          userUID,
					RoomID:           roomID,
					Action:           ModerationActionMuted,
					Reason:           reason,
					MatchedWords:     append([]string(nil), result.Words...),
					MutedUntilUnixMs: until.UnixMilli(),
					CreatedAtUnixMs:  now.UnixMilli(),
				}
				if err := recordModerationEvent(ctx, auditSink, muteEvent); err != nil {
					return false, err
				}
			}
			return true, nil
		}
	}

	if muteStore != nil {
		if err := muteStore.ResetViolations(ctx, userUID); err != nil {
			return false, commonv1.ErrorErrorReasonUnspecified("reset violations: %v", err)
		}
	}
	return false, nil
}

func recordModerationEvent(ctx context.Context, sink ModerationEventSink, event ModerationEvent) error {
	if sink == nil {
		return nil
	}
	if err := sink.RecordModerationEvent(ctx, event); err != nil {
		return commonv1.ErrorErrorReasonUnspecified("record moderation event: %v", err)
	}
	return nil
}
