package data

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	commonv1 "github.com/media-project/media-project/api/common/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
	"github.com/redis/go-redis/v9"
)

const liveActiveClientKeyPrefix = "live:active_client:"

// PostgresLiveRepo persists live.rooms, live.link_mic_sessions and
// live.dvr_records in PostgreSQL while optionally storing active SRS client IDs in Redis.
type PostgresLiveRepo struct {
	pool     *pgxpool.Pool
	rdb      *redis.Client
	ownsPool bool
	ownsRDB  bool

	mu        sync.RWMutex
	clientIDs map[string]string
}

var _ biz.LiveRepo = (*PostgresLiveRepo)(nil)

// NewPostgresLiveRepo wraps an existing pgxpool.Pool and optional Redis client.
func NewPostgresLiveRepo(pool *pgxpool.Pool, rdb *redis.Client) *PostgresLiveRepo {
	return &PostgresLiveRepo{
		pool:      pool,
		rdb:       rdb,
		clientIDs: make(map[string]string),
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
		pool:      pool,
		ownsPool:  true,
		clientIDs: make(map[string]string),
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
	livekit_room_name, egress_id, dvr_video_id, max_mic_slots, started_at, ended_at, created_at, updated_at`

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
	_, err = tx.Exec(ctx, `
		INSERT INTO live.rooms (
			room_id, anchor_uid, title, stream_key, status, srs_app, srs_stream,
			livekit_room_name, egress_id, dvr_video_id, max_mic_slots, started_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,NOW())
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

func (r *PostgresLiveRepo) loadActiveMicUIDs(ctx context.Context, room *livev1.LiveRoom) error {
	if room == nil {
		return nil
	}
	rows, err := r.pool.Query(ctx, `
		SELECT guest_uid
		FROM live.link_mic_sessions
		WHERE room_id = $1 AND active = TRUE
		ORDER BY id ASC`, room.GetRoomId())
	if err != nil {
		return fmt.Errorf("live: query active mic uids: %w", err)
	}
	defer rows.Close()
	var uids []string
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err != nil {
			return fmt.Errorf("live: scan active mic uid: %w", err)
		}
		uids = append(uids, uid)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("live: iterate active mic uids: %w", err)
	}
	room.ActiveMicUids = uids
	return nil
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

func (r *PostgresLiveRepo) SetActiveClientID(ctx context.Context, roomID, clientID string) error {
	if r == nil {
		return errors.New("live: repo is not configured")
	}
	if r.rdb != nil {
		if err := r.rdb.Set(ctx, liveActiveClientKeyPrefix+roomID, clientID, 0).Err(); err != nil {
			return fmt.Errorf("live: set active client id in redis: %w", err)
		}
		return nil
	}
	r.mu.Lock()
	if r.clientIDs == nil {
		r.clientIDs = make(map[string]string)
	}
	r.clientIDs[roomID] = clientID
	r.mu.Unlock()
	return nil
}

func (r *PostgresLiveRepo) GetActiveClientID(ctx context.Context, roomID string) (string, error) {
	if r == nil {
		return "", nil
	}
	if r.rdb != nil {
		val, err := r.rdb.Get(ctx, liveActiveClientKeyPrefix+roomID).Result()
		if errors.Is(err, redis.Nil) {
			return "", nil
		}
		if err != nil {
			return "", fmt.Errorf("live: get active client id from redis: %w", err)
		}
		return val, nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.clientIDs[roomID], nil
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
