package data

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	commonv1 "github.com/media-project/media-project/api/common/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
	"github.com/redis/go-redis/v9"
)

// PostgresLiveRepo persists live.rooms, live.link_mic_sessions and
// live.dvr_records in PostgreSQL with publisher identity persisted in the same transaction.
type PostgresLiveRepo struct {
	pool     *pgxpool.Pool
	rdb      *redis.Client
	ownsPool bool
	ownsRDB  bool
}

var _ biz.LiveRepo = (*PostgresLiveRepo)(nil)

// NewPostgresLiveRepo wraps an existing pgxpool.Pool and optional Redis client.
func NewPostgresLiveRepo(pool *pgxpool.Pool, rdb *redis.Client) *PostgresLiveRepo {
	return &PostgresLiveRepo{
		pool: pool,
		rdb:  rdb,
	}
}

// NewPostgresLiveRepoWithDSN connects to PostgreSQL and optionally Redis.
func NewPostgresLiveRepoWithDSN(ctx context.Context, dsn, redisAddr string) (*PostgresLiveRepo, error) {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return nil, errors.New("live: DATABASE_URL is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("live: create postgres pool: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("live: ping postgres: %w", err)
	}
	repo := &PostgresLiveRepo{
		pool:     pool,
		ownsPool: true,
	}
	if addr := strings.TrimSpace(redisAddr); addr != "" {
		opts, err := parseRedisOptions(addr)
		if err != nil {
			pool.Close()
			return nil, fmt.Errorf("live: parse REDIS_ADDR: %w", err)
		}
		rdb := redis.NewClient(opts)
		if err := rdb.Ping(pingCtx).Err(); err != nil {
			_ = rdb.Close()
			pool.Close()
			return nil, fmt.Errorf("live: ping redis: %w", err)
		}
		repo.rdb = rdb
		repo.ownsRDB = true
	}
	return repo, nil
}

func parseRedisOptions(raw string) (*redis.Options, error) {
	if strings.Contains(raw, "://") {
		return redis.ParseURL(raw)
	}
	return &redis.Options{Addr: raw}, nil
}

// Close releases resources owned by this repo.
func (r *PostgresLiveRepo) Close() {
	if r == nil {
		return
	}
	if r.ownsRDB && r.rdb != nil {
		_ = r.rdb.Close()
	}
	if r.ownsPool && r.pool != nil {
		r.pool.Close()
	}
}

const liveRoomColumns = `room_id, anchor_uid, title, stream_key, status, srs_app, srs_stream,
	livekit_room_name, egress_id, dvr_video_id, max_mic_slots, started_at, ended_at, created_at, updated_at, publish_id, stop_pending_until, linkmic_enabled, mix_srs_stream, linkmic_layout`

func (r *PostgresLiveRepo) CreateRoom(ctx context.Context, room *livev1.LiveRoom) error {
	return r.SaveRoom(ctx, room)
}

func (r *PostgresLiveRepo) GetRoom(ctx context.Context, roomID string) (*livev1.LiveRoom, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("live: postgres pool is not configured")
	}
	row := r.pool.QueryRow(ctx, `SELECT `+liveRoomColumns+` FROM live.rooms WHERE room_id = $1`, roomID)
	room, err := scanLiveRoom(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
		}
		return nil, fmt.Errorf("live: get room: %w", err)
	}
	if err := r.loadActiveMicUIDs(ctx, room); err != nil {
		return nil, err
	}
	return room, nil
}

func (r *PostgresLiveRepo) GetRoomByStream(ctx context.Context, app, stream string) (*livev1.LiveRoom, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("live: postgres pool is not configured")
	}
	row := r.pool.QueryRow(ctx,
		`SELECT `+liveRoomColumns+` FROM live.rooms WHERE srs_app = $1 AND srs_stream = $2 LIMIT 1`,
		app, stream,
	)
	room, err := scanLiveRoom(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, commonv1.ErrorErrorReasonRoomNotFound("stream %s/%s not found", app, stream)
		}
		return nil, fmt.Errorf("live: get room by stream: %w", err)
	}
	if err := r.loadActiveMicUIDs(ctx, room); err != nil {
		return nil, err
	}
	return room, nil
}

func (r *PostgresLiveRepo) GetRoomByLiveKitName(ctx context.Context, roomName string) (*livev1.LiveRoom, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("live: postgres pool is not configured")
	}
	if strings.TrimSpace(roomName) == "" {
		return nil, commonv1.ErrorErrorReasonRoomNotFound("livekit room not found")
	}
	row := r.pool.QueryRow(ctx,
		`SELECT `+liveRoomColumns+` FROM live.rooms WHERE livekit_room_name = $1 ORDER BY created_at DESC LIMIT 1`,
		roomName,
	)
	room, err := scanLiveRoom(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, commonv1.ErrorErrorReasonRoomNotFound("livekit room %s not found", roomName)
		}
		return nil, fmt.Errorf("live: get room by livekit name: %w", err)
	}
	if err := r.loadActiveMicUIDs(ctx, room); err != nil {
		return nil, err
	}
	return room, nil
}

func (r *PostgresLiveRepo) SaveRoom(ctx context.Context, room *livev1.LiveRoom) error {
	if r == nil || r.pool == nil {
		return errors.New("live: postgres pool is not configured")
	}
	if room == nil || strings.TrimSpace(room.GetRoomId()) == "" {
		return errors.New("live: room_id is required")
	}
	maxSlots := room.GetMaxMicSlots()
	if maxSlots <= 0 {
		maxSlots = 8
	}
	srsApp := room.GetSrsApp()
	if srsApp == "" {
		srsApp = "live"
	}
	srsStream := room.GetSrsStream()
	if srsStream == "" {
		srsStream = room.GetRoomId()
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("live: begin save room tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var startedAt any
	if room.GetStartedAtUnix() > 0 {
		startedAt = time.Unix(room.GetStartedAtUnix(), 0)
	}
	layout := strings.TrimSpace(room.GetLinkmicLayout())
	if layout == "" {
		layout = "grid"
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO live.rooms (
			room_id, anchor_uid, title, stream_key, status, srs_app, srs_stream,
			livekit_room_name, egress_id, dvr_video_id, max_mic_slots, started_at,
			linkmic_enabled, mix_srs_stream, linkmic_layout, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,NOW())
		ON CONFLICT (room_id) DO UPDATE SET
			anchor_uid = EXCLUDED.anchor_uid,
			title = EXCLUDED.title,
			stream_key = EXCLUDED.stream_key,
			status = EXCLUDED.status,
			srs_app = EXCLUDED.srs_app,
			srs_stream = EXCLUDED.srs_stream,
			livekit_room_name = EXCLUDED.livekit_room_name,
			egress_id = EXCLUDED.egress_id,
			dvr_video_id = EXCLUDED.dvr_video_id,
			max_mic_slots = EXCLUDED.max_mic_slots,
			started_at = COALESCE(EXCLUDED.started_at, live.rooms.started_at),
			linkmic_enabled = EXCLUDED.linkmic_enabled,
			mix_srs_stream = EXCLUDED.mix_srs_stream,
			linkmic_layout = EXCLUDED.linkmic_layout,
			updated_at = NOW()`,
		room.GetRoomId(),
		room.GetAnchorUid(),
		room.GetTitle(),
		room.GetStreamKey(),
		int16(room.GetStatus()),
		srsApp,
		srsStream,
		room.GetLivekitRoomName(),
		room.GetEgressId(),
		room.GetDvrVideoId(),
		maxSlots,
		startedAt,
		room.GetLinkmicEnabled(),
		room.GetMixSrsStream(),
		layout,
	)
	if err != nil {
		return fmt.Errorf("live: upsert room: %w", err)
	}
	if err := syncLinkMicSessions(ctx, tx, room); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("live: commit save room: %w", err)
	}
	return nil
}

func lockLiveRoomByID(ctx context.Context, tx pgx.Tx, roomID string) (*livev1.LiveRoom, error) {
	row := tx.QueryRow(ctx, `SELECT `+liveRoomColumns+` FROM live.rooms WHERE room_id = $1 FOR UPDATE`, roomID)
	room, err := scanLiveRoom(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
		}
		return nil, fmt.Errorf("live: lock room: %w", err)
	}
	return room, nil
}

// TransitionRoomLive atomically transitions a room to LIVE while preserving
// LINK_MIC status, egress and active mic slots.
func (r *PostgresLiveRepo) TransitionRoomLive(ctx context.Context, roomID string, startedAtUnix int64, clientID string) (*livev1.LiveRoom, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("live: postgres pool is not configured")
	}
	if strings.TrimSpace(roomID) == "" {
		return nil, errors.New("live: room_id is required")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("live: begin transition live tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	room, err := lockLiveRoomByID(ctx, tx, roomID)
	if err != nil {
		return nil, err
	}
	if room.GetStatus() == livev1.RoomStatus_ROOM_STATUS_BANNED {
		return nil, commonv1.ErrorErrorReasonForbidden("room banned")
	}
	var old string
	if err := tx.QueryRow(ctx, "SELECT active_client_id FROM live.rooms WHERE room_id=$1", roomID).Scan(&old); err != nil {
		return nil, err
	}
	if clientID != "" && old == clientID && room.PublishId != "" {
		return room, nil
	}
	room.PublishId = biz.NewPublishID(clientID)
	room.StopPendingUntil = 0
	newStatus := room.GetStatus()
	if newStatus != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		newStatus = livev1.RoomStatus_ROOM_STATUS_LIVE
	}
	if startedAtUnix <= 0 {
		startedAtUnix = time.Now().Unix()
	}
	if _, err := tx.Exec(ctx, `
		UPDATE live.rooms SET status = $1, started_at = $2, active_client_id=$4, publish_id=$5, stop_pending_until=0, ended_at=NULL, updated_at = NOW()
		WHERE room_id = $3`,
		int16(newStatus), time.Unix(startedAtUnix, 0), roomID, clientID, room.PublishId,
	); err != nil {
		return nil, fmt.Errorf("live: update room live transition: %w", err)
	}
	room.Status = newStatus
	room.StartedAtUnix = startedAtUnix
	if err := loadActiveMicUIDsFrom(ctx, tx, room); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("live: commit transition live: %w", err)
	}
	return room, nil
}

// TransitionRoomIdle atomically transitions a non-BANNED room to IDLE, clears
// its egress id and deactivates any lingering active mic sessions.
func (r *PostgresLiveRepo) TransitionRoomIdle(ctx context.Context, roomID, expected string) (bool, error) {
	if r == nil || r.pool == nil {
		return false, errors.New("live: postgres pool is not configured")
	}
	if strings.TrimSpace(roomID) == "" {
		return false, errors.New("live: room_id is required")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("live: begin transition idle tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	room, err := lockLiveRoomByID(ctx, tx, roomID)
	if err != nil {
		return false, err
	}
	if room.GetStatus() == livev1.RoomStatus_ROOM_STATUS_BANNED {
		return false, nil
	}
	active, err := activeMicUIDsFrom(ctx, tx, roomID)
	if err != nil {
		return false, err
	}
	if room.GetStatus() == livev1.RoomStatus_ROOM_STATUS_IDLE && room.GetEgressId() == "" && len(active) == 0 {
		return false, nil
	}
	if tag, err := tx.Exec(ctx, `
		UPDATE live.rooms SET status = $1, egress_id = '', linkmic_enabled = FALSE, mix_srs_stream = '', active_client_id='', publish_id='', stop_pending_until=0, ended_at = NOW(), updated_at = NOW()
		WHERE room_id = $2 AND active_client_id=$3`,
		int16(livev1.RoomStatus_ROOM_STATUS_IDLE), roomID, expected,
	); err != nil {
		return false, fmt.Errorf("live: update room idle transition: %w", err)
	} else if tag.RowsAffected() == 0 {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE live.link_mic_sessions
		SET active = FALSE, left_at = NOW()
		WHERE room_id = $1 AND active = TRUE`,
		roomID,
	); err != nil {
		return false, fmt.Errorf("live: deactivate link mic sessions on idle: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE live.link_mic_applications
		SET status = 'EXPIRED', decided_at = COALESCE(decided_at, NOW())
		WHERE room_id = $1 AND status IN ('PENDING', 'APPROVED')`,
		roomID,
	); err != nil {
		return false, fmt.Errorf("live: expire link mic applications on idle: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("live: commit transition idle: %w", err)
	}
	return true, nil
}

// SetRoomLinkMic atomically records link-mic room metadata without overwriting
// concurrent active mic slot updates.
func (r *PostgresLiveRepo) SetRoomLinkMic(ctx context.Context, roomID, livekitRoomName, egressID string) (*livev1.LiveRoom, error) {
	return r.SetRoomLinkMicState(ctx, roomID, livekitRoomName, egressID, "", "")
}

// SetRoomLinkMicState atomically records link-mic room metadata, layout, and
// mix stream name without overwriting concurrent active mic slot updates.
func (r *PostgresLiveRepo) SetRoomLinkMicState(ctx context.Context, roomID, livekitRoomName, egressID, layout, mixStream string) (*livev1.LiveRoom, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("live: postgres pool is not configured")
	}
	if strings.TrimSpace(roomID) == "" {
		return nil, errors.New("live: room_id is required")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("live: begin set room link mic tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	room, err := lockLiveRoomByID(ctx, tx, roomID)
	if err != nil {
		return nil, err
	}
	status := room.GetStatus()
	if status != livev1.RoomStatus_ROOM_STATUS_LIVE && status != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		return nil, commonv1.ErrorErrorReasonRoomNotLive("room is not live")
	}
	if status == livev1.RoomStatus_ROOM_STATUS_LINK_MIC && room.GetEgressId() != "" && room.GetEgressId() != egressID {
		return room, nil
	}
	effectiveLayout := strings.TrimSpace(layout)
	if effectiveLayout == "" {
		effectiveLayout = strings.TrimSpace(room.GetLinkmicLayout())
	}
	if effectiveLayout == "" {
		effectiveLayout = "grid"
	}
	effectiveMix := strings.TrimSpace(mixStream)
	if effectiveMix == "" {
		effectiveMix = room.GetMixSrsStream()
	}
	if _, err := tx.Exec(ctx, `
		UPDATE live.rooms
		SET livekit_room_name = $1, egress_id = $2, status = $3,
		    linkmic_enabled = TRUE, linkmic_layout = $4, mix_srs_stream = $5, updated_at = NOW()
		WHERE room_id = $6`,
		livekitRoomName, egressID, int16(livev1.RoomStatus_ROOM_STATUS_LINK_MIC),
		effectiveLayout, effectiveMix, roomID,
	); err != nil {
		return nil, fmt.Errorf("live: update room link mic metadata: %w", err)
	}
	room.LivekitRoomName = livekitRoomName
	room.EgressId = egressID
	room.Status = livev1.RoomStatus_ROOM_STATUS_LINK_MIC
	room.LinkmicEnabled = true
	room.LinkmicLayout = effectiveLayout
	room.MixSrsStream = effectiveMix
	if err := loadActiveMicUIDsFrom(ctx, tx, room); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("live: commit set room link mic: %w", err)
	}
	return room, nil
}

// ReserveLinkMicStart atomically claims an in-flight egress reservation in PG.
func (r *PostgresLiveRepo) ReserveLinkMicStart(ctx context.Context, roomID, livekitRoomName, pendingEgressID, layout, mixStream string) (*livev1.LiveRoom, bool, error) {
	if r == nil || r.pool == nil {
		return nil, false, errors.New("live: postgres pool is not configured")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("live: begin reserve link mic tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	room, err := lockLiveRoomByID(ctx, tx, roomID)
	if err != nil {
		return nil, false, err
	}
	status := room.GetStatus()
	if status != livev1.RoomStatus_ROOM_STATUS_LIVE && status != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		return nil, false, commonv1.ErrorErrorReasonRoomNotLive("room is not live")
	}
	if status == livev1.RoomStatus_ROOM_STATUS_LINK_MIC && room.GetEgressId() != "" {
		if err := loadActiveMicUIDsFrom(ctx, tx, room); err != nil {
			return nil, false, err
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, false, err
		}
		return room, false, nil
	}
	effectiveLayout := strings.TrimSpace(layout)
	if effectiveLayout == "" {
		effectiveLayout = "grid"
	}
	if _, err := tx.Exec(ctx, `
		UPDATE live.rooms
		SET livekit_room_name = $1, egress_id = $2, status = $3,
		    linkmic_enabled = TRUE, linkmic_layout = $4, mix_srs_stream = $5, updated_at = NOW()
		WHERE room_id = $6`,
		livekitRoomName, pendingEgressID, int16(livev1.RoomStatus_ROOM_STATUS_LINK_MIC),
		effectiveLayout, strings.TrimSpace(mixStream), roomID); err != nil {
		return nil, false, fmt.Errorf("live: reserve link mic start: %w", err)
	}
	room.LivekitRoomName = livekitRoomName
	room.EgressId = pendingEgressID
	room.Status = livev1.RoomStatus_ROOM_STATUS_LINK_MIC
	room.LinkmicEnabled = true
	room.LinkmicLayout = effectiveLayout
	room.MixSrsStream = strings.TrimSpace(mixStream)
	if err := loadActiveMicUIDsFrom(ctx, tx, room); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, false, fmt.Errorf("live: commit reserve link mic: %w", err)
	}
	return room, true, nil
}

// FinalizeLinkMicEgress commits the real egress ID only if pendingEgressID still holds.
func (r *PostgresLiveRepo) FinalizeLinkMicEgress(ctx context.Context, roomID, pendingEgressID, egressID string) (*livev1.LiveRoom, bool, error) {
	if r == nil || r.pool == nil {
		return nil, false, errors.New("live: postgres pool is not configured")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("live: begin finalize link mic tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	room, err := lockLiveRoomByID(ctx, tx, roomID)
	if err != nil {
		return nil, false, err
	}
	if room.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC || room.GetEgressId() != pendingEgressID {
		if err := loadActiveMicUIDsFrom(ctx, tx, room); err != nil {
			return nil, false, err
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, false, err
		}
		return room, false, nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE live.rooms SET egress_id = $1, updated_at = NOW() WHERE room_id = $2`,
		egressID, roomID); err != nil {
		return nil, false, fmt.Errorf("live: finalize link mic egress: %w", err)
	}
	room.EgressId = egressID
	if err := loadActiveMicUIDsFrom(ctx, tx, room); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, false, fmt.Errorf("live: commit finalize link mic: %w", err)
	}
	return room, true, nil
}

// CancelLinkMicReservation rolls back an abandoned pending egress reservation.
func (r *PostgresLiveRepo) CancelLinkMicReservation(ctx context.Context, roomID, pendingEgressID string) error {
	if r == nil || r.pool == nil {
		return errors.New("live: postgres pool is not configured")
	}
	_, err := r.pool.Exec(ctx, `
		UPDATE live.rooms
		SET status = $1, egress_id = '', linkmic_enabled = FALSE, mix_srs_stream = '', updated_at = NOW()
		WHERE room_id = $2 AND status = $3 AND egress_id = $4`,
		int16(livev1.RoomStatus_ROOM_STATUS_LIVE), roomID,
		int16(livev1.RoomStatus_ROOM_STATUS_LINK_MIC), pendingEgressID)
	return err
}

// SetRoomMixStream updates mix_srs_stream without touching anchor publish_id.
func (r *PostgresLiveRepo) SetRoomMixStream(ctx context.Context, roomID, mixStream string) error {
	if r == nil || r.pool == nil {
		return errors.New("live: postgres pool is not configured")
	}
	tag, err := r.pool.Exec(ctx, `
		UPDATE live.rooms SET mix_srs_stream = $1, updated_at = NOW() WHERE room_id = $2`,
		strings.TrimSpace(mixStream), roomID)
	if err != nil {
		return fmt.Errorf("live: set room mix stream: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
	}
	return nil
}

// StopRoomLinkMic atomically turns off link-mic, clears mic slots, and expires
// pending/approved guest applications.
func (r *PostgresLiveRepo) StopRoomLinkMic(ctx context.Context, roomID string) (*livev1.LiveRoom, string, error) {
	if r == nil || r.pool == nil {
		return nil, "", errors.New("live: postgres pool is not configured")
	}
	if strings.TrimSpace(roomID) == "" {
		return nil, "", errors.New("live: room_id is required")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("live: begin stop room link mic tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	room, err := lockLiveRoomByID(ctx, tx, roomID)
	if err != nil {
		return nil, "", err
	}
	status := room.GetStatus()
	if status != livev1.RoomStatus_ROOM_STATUS_LIVE && status != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		return nil, "", commonv1.ErrorErrorReasonRoomNotLive("room is not live")
	}
	stoppedEgress := room.GetEgressId()
	if _, err := tx.Exec(ctx, `
		UPDATE live.rooms
		SET status = $1, egress_id = '', linkmic_enabled = FALSE, mix_srs_stream = '', updated_at = NOW()
		WHERE room_id = $2`,
		int16(livev1.RoomStatus_ROOM_STATUS_LIVE), roomID,
	); err != nil {
		return nil, "", fmt.Errorf("live: stop room link mic: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE live.link_mic_sessions
		SET active = FALSE, left_at = NOW()
		WHERE room_id = $1 AND active = TRUE`,
		roomID,
	); err != nil {
		return nil, "", fmt.Errorf("live: deactivate link mic sessions on stop: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE live.link_mic_applications
		SET status = 'EXPIRED', decided_at = COALESCE(decided_at, NOW())
		WHERE room_id = $1 AND status IN ('PENDING', 'APPROVED')`,
		roomID,
	); err != nil {
		return nil, "", fmt.Errorf("live: expire link mic applications on stop: %w", err)
	}
	room.Status = livev1.RoomStatus_ROOM_STATUS_LIVE
	room.EgressId = ""
	room.LinkmicEnabled = false
	room.MixSrsStream = ""
	room.ActiveMicUids = nil
	if err := tx.Commit(ctx); err != nil {
		return nil, "", fmt.Errorf("live: commit stop room link mic: %w", err)
	}
	return room, stoppedEgress, nil
}

// BanRoom atomically marks a room BANNED and returns its latest active mic and
// egress state for concurrent cutoff operations.
func (r *PostgresLiveRepo) BanRoom(ctx context.Context, roomID string) (*livev1.LiveRoom, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("live: postgres pool is not configured")
	}
	if strings.TrimSpace(roomID) == "" {
		return nil, errors.New("live: room_id is required")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("live: begin ban room tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	room, err := lockLiveRoomByID(ctx, tx, roomID)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE live.rooms SET status = $1, updated_at = NOW() WHERE room_id = $2`,
		int16(livev1.RoomStatus_ROOM_STATUS_BANNED), roomID,
	); err != nil {
		return nil, fmt.Errorf("live: ban room: %w", err)
	}
	room.Status = livev1.RoomStatus_ROOM_STATUS_BANNED
	if err := loadActiveMicUIDsFrom(ctx, tx, room); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("live: commit ban room: %w", err)
	}
	return room, nil
}

// SetRoomDVRVideo atomically updates only the room's dvr_video_id.
func (r *PostgresLiveRepo) SetRoomDVRVideo(ctx context.Context, roomID, vodVideoID string) error {
	if r == nil || r.pool == nil {
		return errors.New("live: postgres pool is not configured")
	}
	if strings.TrimSpace(roomID) == "" {
		return errors.New("live: room_id is required")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("live: begin set dvr video tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var lockedID string
	if err := tx.QueryRow(ctx, `SELECT room_id FROM live.rooms WHERE room_id = $1 FOR UPDATE`, roomID).Scan(&lockedID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
		}
		return fmt.Errorf("live: lock room for dvr video: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE live.rooms SET dvr_video_id = $1, updated_at = NOW() WHERE room_id = $2`,
		vodVideoID, roomID,
	); err != nil {
		return fmt.Errorf("live: update room dvr video: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("live: commit set dvr video: %w", err)
	}
	return nil
}

// CompleteLinkMicStopIfEmpty atomically restores a LINK_MIC room to LIVE only
// when no active guest mic remains and the current egress matches egressID.
func (r *PostgresLiveRepo) CompleteLinkMicStopIfEmpty(ctx context.Context, roomID, egressID string) (bool, error) {
	if r == nil || r.pool == nil {
		return false, errors.New("live: postgres pool is not configured")
	}
	if strings.TrimSpace(roomID) == "" {
		return false, errors.New("live: room_id is required")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("live: begin complete link mic stop tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	room, err := lockLiveRoomByID(ctx, tx, roomID)
	if err != nil {
		return false, err
	}
	if room.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC || room.GetEgressId() != egressID {
		return false, nil
	}
	active, err := activeMicUIDsFrom(ctx, tx, roomID)
	if err != nil {
		return false, err
	}
	if len(active) != 0 {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE live.rooms SET status = $1, egress_id = '', linkmic_enabled = FALSE, mix_srs_stream = '', updated_at = NOW()
		WHERE room_id = $2`,
		int16(livev1.RoomStatus_ROOM_STATUS_LIVE), roomID,
	); err != nil {
		return false, fmt.Errorf("live: update room after link mic stop: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE live.link_mic_applications
		SET status = 'EXPIRED', decided_at = COALESCE(decided_at, NOW())
		WHERE room_id = $1 AND status IN ('PENDING', 'APPROVED')`,
		roomID,
	); err != nil {
		return false, fmt.Errorf("live: expire link mic applications after stop: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("live: commit complete link mic stop: %w", err)
	}
	return true, nil
}

func syncLinkMicSessions(ctx context.Context, tx pgx.Tx, room *livev1.LiveRoom) error {
	rows, err := tx.Query(ctx,
		`SELECT guest_uid FROM live.link_mic_sessions WHERE room_id = $1 AND active = TRUE`,
		room.GetRoomId(),
	)
	if err != nil {
		return fmt.Errorf("live: query active link mic sessions: %w", err)
	}
	existing := make(map[string]struct{})
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err != nil {
			rows.Close()
			return fmt.Errorf("live: scan active link mic session: %w", err)
		}
		existing[uid] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("live: iterate active link mic sessions: %w", err)
	}
	rows.Close()

	desired := make(map[string]struct{}, len(room.GetActiveMicUids()))
	for _, uid := range room.GetActiveMicUids() {
		uid = strings.TrimSpace(uid)
		if uid != "" {
			desired[uid] = struct{}{}
		}
	}
	for uid := range existing {
		if _, keep := desired[uid]; keep {
			continue
		}
		if _, err := tx.Exec(ctx, `
			UPDATE live.link_mic_sessions
			SET active = FALSE, left_at = NOW()
			WHERE room_id = $1 AND guest_uid = $2 AND active = TRUE`,
			room.GetRoomId(), uid,
		); err != nil {
			return fmt.Errorf("live: deactivate link mic session: %w", err)
		}
	}
	for uid := range desired {
		if _, ok := existing[uid]; ok {
			continue
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO live.link_mic_sessions (room_id, guest_uid, muted, active)
			VALUES ($1,$2,FALSE,TRUE)`,
			room.GetRoomId(), uid,
		); err != nil {
			return fmt.Errorf("live: insert link mic session: %w", err)
		}
	}
	return nil
}

type pgxQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func activeMicUIDsFrom(ctx context.Context, q pgxQuerier, roomID string) ([]string, error) {
	rows, err := q.Query(ctx, `
		SELECT guest_uid
		FROM live.link_mic_sessions
		WHERE room_id = $1 AND active = TRUE
		ORDER BY id ASC`, roomID)
	if err != nil {
		return nil, fmt.Errorf("live: query active mic uids: %w", err)
	}
	defer rows.Close()
	var uids []string
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err != nil {
			return nil, fmt.Errorf("live: scan active mic uid: %w", err)
		}
		uids = append(uids, uid)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("live: iterate active mic uids: %w", err)
	}
	return uids, nil
}

func loadActiveMicUIDsFrom(ctx context.Context, q pgxQuerier, room *livev1.LiveRoom) error {
	if room == nil {
		return nil
	}
	uids, err := activeMicUIDsFrom(ctx, q, room.GetRoomId())
	if err != nil {
		return err
	}
	room.ActiveMicUids = uids
	return nil
}

func (r *PostgresLiveRepo) loadActiveMicUIDs(ctx context.Context, room *livev1.LiveRoom) error {
	return loadActiveMicUIDsFrom(ctx, r.pool, room)
}

func (r *PostgresLiveRepo) RecordDVR(ctx context.Context, roomID, filePath, vodVideoID string) error {
	if r == nil || r.pool == nil {
		return errors.New("live: postgres pool is not configured")
	}
	_, err := r.pool.Exec(ctx, `
		INSERT INTO live.dvr_records (room_id, file_path, vod_video_id)
		VALUES ($1,$2,$3)`,
		roomID, filePath, vodVideoID,
	)
	if err != nil {
		return fmt.Errorf("live: record dvr: %w", err)
	}
	return nil
}

// RecordModerationEvent appends a live room moderation enforcement decision
// into interact.moderation_events for compliance auditing.
func (r *PostgresLiveRepo) RecordModerationEvent(ctx context.Context, targetType, targetID, userUID, action, reason string) error {
	if r == nil || r.pool == nil {
		return errors.New("live: postgres pool is not configured")
	}
	_, err := r.pool.Exec(ctx, `
		INSERT INTO interact.moderation_events (target_type, target_id, user_uid, action, reason)
		VALUES ($1, $2, $3, $4, $5)`,
		targetType, targetID, userUID, action, reason,
	)
	if err != nil {
		return fmt.Errorf("live: record moderation event: %w", err)
	}
	return nil
}

func (r *PostgresLiveRepo) SetActiveClientID(ctx context.Context, roomID, clientID string) error {
	_, err := r.pool.Exec(ctx, "UPDATE live.rooms SET active_client_id=$2 WHERE room_id=$1", roomID, clientID)
	return err
}
func (r *PostgresLiveRepo) GetActiveClientID(ctx context.Context, roomID string) (string, error) {
	var id string
	err := r.pool.QueryRow(ctx, "SELECT active_client_id FROM live.rooms WHERE room_id=$1", roomID).Scan(&id)
	return id, err
}

// TryOccupyMicSlot atomically validates room state/capacity and occupies a mic
// slot inside a single row-locked transaction.
func (r *PostgresLiveRepo) TryOccupyMicSlot(ctx context.Context, roomID, uid string, maxSlots int32) (string, bool, error) {
	if r == nil || r.pool == nil {
		return "", false, errors.New("live: postgres pool is not configured")
	}
	if strings.TrimSpace(roomID) == "" || strings.TrimSpace(uid) == "" {
		return "", false, errors.New("live: room_id and uid are required")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return "", false, fmt.Errorf("live: begin try occupy mic slot tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	row := tx.QueryRow(ctx, `SELECT `+liveRoomColumns+` FROM live.rooms WHERE room_id = $1 FOR UPDATE`, roomID)
	room, err := scanLiveRoom(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", false, commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
		}
		return "", false, fmt.Errorf("live: lock room for mic slot: %w", err)
	}
	status := room.GetStatus()
	if status != livev1.RoomStatus_ROOM_STATUS_LIVE && status != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		return "", false, commonv1.ErrorErrorReasonRoomNotLive("room is not live")
	}
	if status != livev1.RoomStatus_ROOM_STATUS_LINK_MIC || !room.GetLinkmicEnabled() {
		return "", false, commonv1.ErrorErrorReasonForbidden("link mic is not enabled for this room")
	}
	lkRoomName := room.GetLivekitRoomName()
	lkRoomNameChanged := false
	if lkRoomName == "" {
		lkRoomName = "lk_" + roomID
		lkRoomNameChanged = true
	}

	rows, err := tx.Query(ctx,
		`SELECT guest_uid FROM live.link_mic_sessions WHERE room_id = $1 AND active = TRUE ORDER BY id ASC`,
		roomID,
	)
	if err != nil {
		return "", false, fmt.Errorf("live: query active mic sessions for update: %w", err)
	}
	active := make([]string, 0)
	for rows.Next() {
		var existing string
		if err := rows.Scan(&existing); err != nil {
			rows.Close()
			return "", false, fmt.Errorf("live: scan active mic session for update: %w", err)
		}
		active = append(active, existing)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return "", false, fmt.Errorf("live: iterate active mic sessions for update: %w", err)
	}
	rows.Close()

	alreadyActive := false
	for _, existing := range active {
		if existing == uid {
			alreadyActive = true
			break
		}
	}
	if !alreadyActive {
		if uid != room.GetAnchorUid() {
			var approved bool
			if err := tx.QueryRow(ctx, `
				SELECT EXISTS(
					SELECT 1 FROM live.link_mic_applications
					WHERE room_id = $1 AND applicant_uid = $2 AND status = 'APPROVED'
				)`, roomID, uid,
			).Scan(&approved); err != nil {
				return "", false, fmt.Errorf("live: check link mic approval: %w", err)
			}
			if !approved {
				return "", false, commonv1.ErrorErrorReasonForbidden("user %s is not approved for link mic", uid)
			}
		}
		effectiveMax := effectiveMicSlotLimit(maxSlots, room.GetMaxMicSlots())
		if len(active) >= effectiveMax {
			return "", false, commonv1.ErrorErrorReasonMicSlotFull("mic slots are full")
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO live.link_mic_sessions (room_id, guest_uid, muted, active)
			VALUES ($1,$2,FALSE,TRUE)`,
			roomID, uid,
		); err != nil {
			return "", false, fmt.Errorf("live: insert link mic session: %w", err)
		}
	}
	if lkRoomNameChanged {
		if _, err := tx.Exec(ctx, `
			UPDATE live.rooms SET livekit_room_name = $1, updated_at = NOW() WHERE room_id = $2`,
			lkRoomName, roomID,
		); err != nil {
			return "", false, fmt.Errorf("live: update livekit room name: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return "", false, fmt.Errorf("live: commit try occupy mic slot: %w", err)
	}
	return lkRoomName, alreadyActive, nil
}

// ReleaseMicSlot atomically deactivates a guest mic slot and optionally
// transitions LINK_MIC rooms back to LIVE when the last guest leaves.
func (r *PostgresLiveRepo) ReleaseMicSlot(ctx context.Context, roomID, uid string, stopEgressOnEmpty bool) (*livev1.LiveRoom, string, error) {
	if r == nil || r.pool == nil {
		return nil, "", errors.New("live: postgres pool is not configured")
	}
	if strings.TrimSpace(roomID) == "" {
		return nil, "", errors.New("live: room_id is required")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("live: begin release mic slot tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	row := tx.QueryRow(ctx, `SELECT `+liveRoomColumns+` FROM live.rooms WHERE room_id = $1 FOR UPDATE`, roomID)
	room, err := scanLiveRoom(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, "", commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
		}
		return nil, "", fmt.Errorf("live: lock room for mic release: %w", err)
	}
	if strings.TrimSpace(uid) != "" {
		if _, err := tx.Exec(ctx, `
			UPDATE live.link_mic_sessions
			SET active = FALSE, left_at = NOW()
			WHERE room_id = $1 AND guest_uid = $2 AND active = TRUE`,
			roomID, uid,
		); err != nil {
			return nil, "", fmt.Errorf("live: deactivate link mic session: %w", err)
		}
	}
	rows, err := tx.Query(ctx,
		`SELECT guest_uid FROM live.link_mic_sessions WHERE room_id = $1 AND active = TRUE ORDER BY id ASC`,
		roomID,
	)
	if err != nil {
		return nil, "", fmt.Errorf("live: query remaining active mic sessions: %w", err)
	}
	remaining := make([]string, 0)
	for rows.Next() {
		var existing string
		if err := rows.Scan(&existing); err != nil {
			rows.Close()
			return nil, "", fmt.Errorf("live: scan remaining active mic session: %w", err)
		}
		remaining = append(remaining, existing)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, "", fmt.Errorf("live: iterate remaining active mic sessions: %w", err)
	}
	rows.Close()
	room.ActiveMicUids = remaining

	stoppedEgressID := ""
	if stopEgressOnEmpty && len(remaining) == 0 && room.GetStatus() == livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		stoppedEgressID = room.GetEgressId()
		room.EgressId = ""
		room.Status = livev1.RoomStatus_ROOM_STATUS_LIVE
		room.LinkmicEnabled = false
		room.MixSrsStream = ""
		if _, err := tx.Exec(ctx, `
			UPDATE live.rooms SET status = $1, egress_id = $2, linkmic_enabled = FALSE, mix_srs_stream = '', updated_at = NOW() WHERE room_id = $3`,
			int16(room.GetStatus()), room.GetEgressId(), roomID,
		); err != nil {
			return nil, "", fmt.Errorf("live: restore room status after mic release: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE live.link_mic_applications
			SET status = 'EXPIRED', decided_at = COALESCE(decided_at, NOW())
			WHERE room_id = $1 AND status IN ('PENDING', 'APPROVED')`,
			roomID,
		); err != nil {
			return nil, "", fmt.Errorf("live: expire applications after mic release: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, "", fmt.Errorf("live: commit release mic slot: %w", err)
	}
	return room, stoppedEgressID, nil
}

// SyncEgressEnded atomically applies egress_ended without clobbering concurrent
// mic slot updates.
func (r *PostgresLiveRepo) SyncEgressEnded(ctx context.Context, roomName, egressID string) (bool, error) {
	if r == nil || r.pool == nil {
		return false, errors.New("live: postgres pool is not configured")
	}
	if strings.TrimSpace(roomName) == "" {
		return false, nil
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("live: begin sync egress ended tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	row := tx.QueryRow(ctx,
		`SELECT `+liveRoomColumns+` FROM live.rooms WHERE livekit_room_name = $1 ORDER BY created_at DESC LIMIT 1 FOR UPDATE`,
		roomName,
	)
	room, err := scanLiveRoom(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("live: lock room for egress ended: %w", err)
	}
	if egressID == "" && room.GetEgressId() != "" {
		return false, nil
	}
	if egressID != "" && room.GetEgressId() != "" && egressID != room.GetEgressId() {
		return true, nil
	}
	room.EgressId = ""
	if room.GetStatus() == livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		room.Status = livev1.RoomStatus_ROOM_STATUS_LIVE
		room.LinkmicEnabled = false
		room.MixSrsStream = ""
		if _, err := tx.Exec(ctx, `
			UPDATE live.link_mic_sessions
			SET active = FALSE, left_at = NOW()
			WHERE room_id = $1 AND active = TRUE`,
			room.GetRoomId(),
		); err != nil {
			return false, fmt.Errorf("live: deactivate link mic sessions on egress end: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE live.link_mic_applications
			SET status = 'EXPIRED', decided_at = COALESCE(decided_at, NOW())
			WHERE room_id = $1 AND status IN ('PENDING', 'APPROVED')`,
			room.GetRoomId(),
		); err != nil {
			return false, fmt.Errorf("live: expire link mic applications on egress end: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE live.rooms SET egress_id = '', status = $1, linkmic_enabled = FALSE, mix_srs_stream = '', updated_at = NOW() WHERE room_id = $2`,
		int16(room.GetStatus()), room.GetRoomId(),
	); err != nil {
		return false, fmt.Errorf("live: clear egress on egress ended: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("live: commit sync egress ended: %w", err)
	}
	return true, nil
}

// ListLiveRooms returns all rooms currently in LIVE or LINK_MIC state.
func (r *PostgresLiveRepo) ListLiveRooms(ctx context.Context) ([]biz.LivePublisher, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("live: postgres pool is not configured")
	}
	rows, err := r.pool.Query(ctx, "SELECT room_id,status,srs_app,srs_stream,COALESCE(floor(extract(epoch from started_at))::bigint,0),active_client_id FROM live.rooms WHERE status IN ($1,$2) ORDER BY room_id", int16(livev1.RoomStatus_ROOM_STATUS_LIVE), int16(livev1.RoomStatus_ROOM_STATUS_LINK_MIC))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []biz.LivePublisher
	for rows.Next() {
		p := biz.LivePublisher{LiveRoom: &livev1.LiveRoom{}}
		var status int16
		if err := rows.Scan(&p.RoomId, &status, &p.SrsApp, &p.SrsStream, &p.StartedAtUnix, &p.ClientID); err != nil {
			return nil, err
		}
		p.Status = livev1.RoomStatus(status)
		out = append(out, p)
	}
	return out, rows.Err()
}

type liveRowScanner interface {
	Scan(dest ...any) error
}

func scanLiveRoom(row liveRowScanner) (*livev1.LiveRoom, error) {
	var (
		room                 livev1.LiveRoom
		status               int16
		startedAt, endedAt   pgtype.Timestamptz
		createdAt, updatedAt pgtype.Timestamptz
	)
	err := row.Scan(
		&room.RoomId,
		&room.AnchorUid,
		&room.Title,
		&room.StreamKey,
		&status,
		&room.SrsApp,
		&room.SrsStream,
		&room.LivekitRoomName,
		&room.EgressId,
		&room.DvrVideoId,
		&room.MaxMicSlots,
		&startedAt,
		&endedAt,
		&createdAt,
		&updatedAt,
		&room.PublishId, &room.StopPendingUntil,
		&room.LinkmicEnabled, &room.MixSrsStream, &room.LinkmicLayout,
	)
	if err != nil {
		return nil, err
	}
	room.Status = livev1.RoomStatus(status)
	if startedAt.Valid {
		room.StartedAtUnix = startedAt.Time.Unix()
	}
	_, _, _ = endedAt, createdAt, updatedAt
	return &room, nil
}

func (r *PostgresLiveRepo) ClaimStop(ctx context.Context, req *livev1.StopPublishRequest, now int64) (biz.StopTarget, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return biz.StopTarget{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	room, err := lockLiveRoomByID(ctx, tx, req.RoomId)
	if err != nil {
		return biz.StopTarget{}, err
	}
	var client string
	if err := tx.QueryRow(ctx, "SELECT active_client_id FROM live.rooms WHERE room_id=$1", req.RoomId).Scan(&client); err != nil {
		return biz.StopTarget{}, err
	}
	target, err := biz.PlanStop(room, client, req, now)
	if err != nil || target.ClientID == "" {
		return target, err
	}
	if _, err := tx.Exec(ctx, "UPDATE live.rooms SET stop_pending_until=$2,updated_at=NOW() WHERE room_id=$1", req.RoomId, target.Until); err != nil {
		return biz.StopTarget{}, err
	}
	return target, tx.Commit(ctx)
}
