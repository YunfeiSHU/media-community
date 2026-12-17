package data

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/media-project/media-project/app/interact/internal/biz"
)

// PostgresModerationEventSink records moderation audit events into
// interact.moderation_events.
type PostgresModerationEventSink struct {
	pool *pgxpool.Pool
}

var _ biz.ModerationEventSink = (*PostgresModerationEventSink)(nil)

// NewPostgresModerationEventSink constructs a PostgreSQL-backed sink.
func NewPostgresModerationEventSink(pool *pgxpool.Pool) *PostgresModerationEventSink {
	return &PostgresModerationEventSink{pool: pool}
}

// RecordModerationEvent inserts one moderation event row.
func (s *PostgresModerationEventSink) RecordModerationEvent(ctx context.Context, event biz.ModerationEvent) error {
	if s == nil || s.pool == nil {
		return errors.New("interact: postgres pool is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	createdAt := time.Now()
	if event.CreatedAtUnixMs > 0 {
		createdAt = time.UnixMilli(event.CreatedAtUnixMs)
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO interact.moderation_events (
			target_type, target_id, user_uid, action, reason, created_at
		) VALUES ($1,$2,$3,$4,$5,$6)`,
		event.TargetType,
		event.TargetID,
		event.UserUID,
		event.Action,
		event.Reason,
		createdAt,
	)
	if err != nil {
		return fmt.Errorf("interact: insert moderation event: %w", err)
	}
	return nil
}
