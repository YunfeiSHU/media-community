package data

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	commonv1 "github.com/media-project/media-project/api/common/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
)

func linkMicAppStatusFromDB(raw string) livev1.LinkMicApplicationStatus {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "PENDING":
		return livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_PENDING
	case "APPROVED":
		return livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_APPROVED
	case "REJECTED":
		return livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_REJECTED
	case "CANCELLED":
		return livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_CANCELLED
	case "EXPIRED":
		return livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_EXPIRED
	default:
		return livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_UNSPECIFIED
	}
}

func pkStatusToDB(status livev1.PkSessionStatus) string {
	switch status {
	case livev1.PkSessionStatus_PK_SESSION_STATUS_INVITED:
		return "INVITED"
	case livev1.PkSessionStatus_PK_SESSION_STATUS_ACTIVE:
		return "ACTIVE"
	case livev1.PkSessionStatus_PK_SESSION_STATUS_SETTLED:
		return "SETTLED"
	case livev1.PkSessionStatus_PK_SESSION_STATUS_CANCELLED:
		return "CANCELLED"
	default:
		return "INVITED"
	}
}

func pkStatusFromDB(raw string) livev1.PkSessionStatus {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "INVITED":
		return livev1.PkSessionStatus_PK_SESSION_STATUS_INVITED
	case "ACTIVE":
		return livev1.PkSessionStatus_PK_SESSION_STATUS_ACTIVE
	case "SETTLED":
		return livev1.PkSessionStatus_PK_SESSION_STATUS_SETTLED
	case "CANCELLED":
		return livev1.PkSessionStatus_PK_SESSION_STATUS_CANCELLED
	default:
		return livev1.PkSessionStatus_PK_SESSION_STATUS_UNSPECIFIED
	}
}

func scanLinkMicApplication(row liveRowScanner) (*livev1.LinkMicApplication, error) {
	var (
		app       livev1.LinkMicApplication
		statusStr string
		createdAt pgtype.Timestamptz
		decidedAt pgtype.Timestamptz
	)
	if err := row.Scan(
		&app.ApplicationId,
		&app.RoomId,
		&app.ApplicantUid,
		&statusStr,
		&createdAt,
		&decidedAt,
	); err != nil {
		return nil, err
	}
	app.Status = linkMicAppStatusFromDB(statusStr)
	if createdAt.Valid {
		app.CreatedAtUnix = createdAt.Time.Unix()
	}
	if decidedAt.Valid {
		app.DecidedAtUnix = decidedAt.Time.Unix()
	}
	return &app, nil
}

const pkSessionColumns = `pk_id, home_room_id, away_room_id, home_anchor_uid, away_anchor_uid,
	status, duration_sec, started_at, ends_at, home_score_cents, away_score_cents`

func scanPkSession(row liveRowScanner) (*livev1.PkSession, error) {
	var (
		s         livev1.PkSession
		statusStr string
		startedAt pgtype.Timestamptz
		endsAt    pgtype.Timestamptz
	)
	if err := row.Scan(
		&s.PkId,
		&s.HomeRoomId,
		&s.AwayRoomId,
		&s.HomeAnchorUid,
		&s.AwayAnchorUid,
		&statusStr,
		&s.DurationSec,
		&startedAt,
		&endsAt,
		&s.HomeScoreCents,
		&s.AwayScoreCents,
	); err != nil {
		return nil, err
	}
	s.Status = pkStatusFromDB(statusStr)
	if startedAt.Valid {
		s.StartedAtUnix = startedAt.Time.Unix()
	}
	if endsAt.Valid {
		s.EndsAtUnix = endsAt.Time.Unix()
	}
	return &s, nil
}

func (r *PostgresLiveRepo) ApplyLinkMic(ctx context.Context, roomID, applicantUID string) (*livev1.LinkMicApplication, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("live: postgres pool is not configured")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("live: begin apply link mic tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	room, err := lockLiveRoomByID(ctx, tx, roomID)
	if err != nil {
		return nil, err
	}
	if room.GetStatus() == livev1.RoomStatus_ROOM_STATUS_BANNED {
		return nil, commonv1.ErrorErrorReasonContentModerationBlocked("room is banned")
	}
	if room.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE && room.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		return nil, commonv1.ErrorErrorReasonRoomNotLive("room is not live")
	}
	if room.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC || !room.GetLinkmicEnabled() {
		return nil, commonv1.ErrorErrorReasonForbidden("link mic is not enabled for this room")
	}
	if applicantUID == room.GetAnchorUid() {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("anchor does not need to apply for link mic")
	}

	existing, err := scanLinkMicApplication(tx.QueryRow(ctx, `
		SELECT application_id, room_id, applicant_uid, status, created_at, decided_at
		FROM live.link_mic_applications
		WHERE room_id = $1 AND applicant_uid = $2 AND status IN ('PENDING', 'APPROVED')
		ORDER BY created_at DESC LIMIT 1`, roomID, applicantUID))
	if err == nil {
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("live: commit existing apply link mic: %w", err)
		}
		return existing, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("live: query existing link mic application: %w", err)
	}

	appID := "app_" + memRandHex(8)
	created, err := scanLinkMicApplication(tx.QueryRow(ctx, `
		INSERT INTO live.link_mic_applications (application_id, room_id, applicant_uid, status)
		VALUES ($1, $2, $3, 'PENDING')
		RETURNING application_id, room_id, applicant_uid, status, created_at, decided_at`,
		appID, roomID, applicantUID))
	if err != nil {
		return nil, fmt.Errorf("live: insert link mic application: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("live: commit apply link mic: %w", err)
	}
	return created, nil
}

func (r *PostgresLiveRepo) ListLinkMicApplications(ctx context.Context, roomID string) ([]*livev1.LinkMicApplication, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("live: postgres pool is not configured")
	}
	rows, err := r.pool.Query(ctx, `
		SELECT application_id, room_id, applicant_uid, status, created_at, decided_at
		FROM live.link_mic_applications
		WHERE room_id = $1
		ORDER BY created_at DESC`, roomID)
	if err != nil {
		return nil, fmt.Errorf("live: list link mic applications: %w", err)
	}
	defer rows.Close()
	out := make([]*livev1.LinkMicApplication, 0)
	for rows.Next() {
		app, err := scanLinkMicApplication(rows)
		if err != nil {
			return nil, fmt.Errorf("live: scan link mic application: %w", err)
		}
		out = append(out, app)
	}
	return out, rows.Err()
}

func (r *PostgresLiveRepo) DecideLinkMicApplication(ctx context.Context, roomID, applicantUID string, approve bool) (*livev1.LinkMicApplication, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("live: postgres pool is not configured")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("live: begin decide link mic tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	room, err := lockLiveRoomByID(ctx, tx, roomID)
	if err != nil {
		return nil, err
	}
	if room.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC || !room.GetLinkmicEnabled() {
		return nil, commonv1.ErrorErrorReasonForbidden("link mic is not enabled for this room")
	}

	nextStatus := "REJECTED"
	if approve {
		nextStatus = "APPROVED"
	}
	decided, err := scanLinkMicApplication(tx.QueryRow(ctx, `
		UPDATE live.link_mic_applications
		SET status = $1, decided_at = NOW()
		WHERE application_id = (
			SELECT application_id FROM live.link_mic_applications
			WHERE room_id = $2 AND applicant_uid = $3 AND status = 'PENDING'
			ORDER BY created_at DESC LIMIT 1
		)
		RETURNING application_id, room_id, applicant_uid, status, created_at, decided_at`,
		nextStatus, roomID, applicantUID))
	if errors.Is(err, pgx.ErrNoRows) && approve {
		decided, err = scanLinkMicApplication(tx.QueryRow(ctx, `
			SELECT application_id, room_id, applicant_uid, status, created_at, decided_at
			FROM live.link_mic_applications
			WHERE room_id = $1 AND applicant_uid = $2 AND status = 'APPROVED'
			ORDER BY created_at DESC LIMIT 1`, roomID, applicantUID))
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, commonv1.ErrorErrorReasonInvalidArgument("no pending link mic application for user %s", applicantUID)
		}
		return nil, fmt.Errorf("live: decide link mic application: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("live: commit decide link mic: %w", err)
	}
	return decided, nil
}

func (r *PostgresLiveRepo) ApproveLinkMicGuests(ctx context.Context, roomID string, guestUIDs []string) error {
	if r == nil || r.pool == nil {
		return errors.New("live: postgres pool is not configured")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("live: begin approve guests tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	room, err := lockLiveRoomByID(ctx, tx, roomID)
	if err != nil {
		return err
	}
	for _, rawUID := range guestUIDs {
		uid := strings.TrimSpace(rawUID)
		if uid == "" || uid == room.GetAnchorUid() {
			continue
		}
		var exists bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS(
				SELECT 1 FROM live.link_mic_applications
				WHERE room_id = $1 AND applicant_uid = $2 AND status = 'APPROVED'
			)`, roomID, uid).Scan(&exists); err != nil {
			return fmt.Errorf("live: check approved guest: %w", err)
		}
		if exists {
			continue
		}
		tag, err := tx.Exec(ctx, `
			UPDATE live.link_mic_applications
			SET status = 'APPROVED', decided_at = NOW()
			WHERE room_id = $1 AND applicant_uid = $2 AND status = 'PENDING'`,
			roomID, uid)
		if err != nil {
			return fmt.Errorf("live: promote guest application: %w", err)
		}
		if tag.RowsAffected() == 0 {
			if _, err := tx.Exec(ctx, `
				INSERT INTO live.link_mic_applications (application_id, room_id, applicant_uid, status, decided_at)
				VALUES ($1, $2, $3, 'APPROVED', NOW())`,
				"app_"+memRandHex(8), roomID, uid); err != nil {
				return fmt.Errorf("live: insert approved guest: %w", err)
			}
		}
	}
	return tx.Commit(ctx)
}

func (r *PostgresLiveRepo) ExpireGuestApplication(ctx context.Context, roomID, applicantUID string) error {
	if r == nil || r.pool == nil {
		return errors.New("live: postgres pool is not configured")
	}
	_, err := r.pool.Exec(ctx, `
		UPDATE live.link_mic_applications
		SET status = 'EXPIRED', decided_at = NOW()
		WHERE room_id = $1 AND applicant_uid = $2 AND status = 'APPROVED'`,
		roomID, applicantUID)
	return err
}

func (r *PostgresLiveRepo) CreatePkSession(ctx context.Context, session *livev1.PkSession, nowUnix int64) (*livev1.PkSession, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("live: postgres pool is not configured")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("live: begin create pk tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Lock both rooms in deterministic order to avoid deadlocks.
	first, second := session.GetHomeRoomId(), session.GetAwayRoomId()
	if first > second {
		first, second = second, first
	}
	if _, err := lockLiveRoomByID(ctx, tx, first); err != nil {
		return nil, err
	}
	if _, err := lockLiveRoomByID(ctx, tx, second); err != nil {
		return nil, err
	}

	now := time.Unix(nowUnix, 0)
	if _, err := tx.Exec(ctx, `
		UPDATE live.pk_sessions
		SET status = 'SETTLED', updated_at = NOW()
		WHERE status = 'ACTIVE' AND ends_at IS NOT NULL AND ends_at <= $1
		  AND (home_room_id IN ($2, $3) OR away_room_id IN ($2, $3))`,
		now, session.GetHomeRoomId(), session.GetAwayRoomId()); err != nil {
		return nil, fmt.Errorf("live: settle expired pk sessions: %w", err)
	}

	var conflict bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM live.pk_sessions
			WHERE status IN ('INVITED', 'ACTIVE')
			  AND (home_room_id IN ($1, $2) OR away_room_id IN ($1, $2))
		)`, session.GetHomeRoomId(), session.GetAwayRoomId()).Scan(&conflict); err != nil {
		return nil, fmt.Errorf("live: check pk conflict: %w", err)
	}
	if conflict {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("one of the rooms already has an active or invited PK session")
	}

	created, err := scanPkSession(tx.QueryRow(ctx, `
		INSERT INTO live.pk_sessions (
			pk_id, home_room_id, away_room_id, home_anchor_uid, away_anchor_uid,
			status, duration_sec, home_score_cents, away_score_cents
		) VALUES ($1,$2,$3,$4,$5,$6,$7,0,0)
		RETURNING `+pkSessionColumns,
		session.GetPkId(), session.GetHomeRoomId(), session.GetAwayRoomId(),
		session.GetHomeAnchorUid(), session.GetAwayAnchorUid(),
		pkStatusToDB(session.GetStatus()), session.GetDurationSec()))
	if err != nil {
		return nil, fmt.Errorf("live: insert pk session: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("live: commit create pk: %w", err)
	}
	return created, nil
}

func (r *PostgresLiveRepo) GetPkSession(ctx context.Context, pkID string) (*livev1.PkSession, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("live: postgres pool is not configured")
	}
	s, err := scanPkSession(r.pool.QueryRow(ctx,
		`SELECT `+pkSessionColumns+` FROM live.pk_sessions WHERE pk_id = $1`, pkID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, commonv1.ErrorErrorReasonRoomNotFound("pk session %s not found", pkID)
		}
		return nil, fmt.Errorf("live: get pk session: %w", err)
	}
	return s, nil
}

func (r *PostgresLiveRepo) GetActivePkSession(ctx context.Context, roomID string, nowUnix int64) (*livev1.PkSession, bool, error) {
	if r == nil || r.pool == nil {
		return nil, false, errors.New("live: postgres pool is not configured")
	}
	// Lock-free hot read path so 100k+ concurrent viewers entering a room never
	// contend on row locks; only expired ACTIVE sessions trigger an atomic UPDATE.
	s, err := scanPkSession(r.pool.QueryRow(ctx, `
		SELECT `+pkSessionColumns+`
		FROM live.pk_sessions
		WHERE (home_room_id = $1 OR away_room_id = $1)
		  AND status IN ('ACTIVE', 'INVITED')
		ORDER BY created_at DESC LIMIT 1`, roomID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("live: query active pk session: %w", err)
	}
	if s.GetStatus() == livev1.PkSessionStatus_PK_SESSION_STATUS_ACTIVE &&
		s.GetEndsAtUnix() > 0 && nowUnix >= s.GetEndsAtUnix() {
		tag, err := r.pool.Exec(ctx, `
			UPDATE live.pk_sessions SET status = 'SETTLED', updated_at = NOW()
			WHERE pk_id = $1 AND status = 'ACTIVE'`,
			s.GetPkId())
		if err != nil {
			return nil, false, fmt.Errorf("live: auto settle pk session: %w", err)
		}
		s.Status = livev1.PkSessionStatus_PK_SESSION_STATUS_SETTLED
		return s, tag.RowsAffected() > 0, nil
	}
	return s, false, nil
}

func (r *PostgresLiveRepo) AcceptPkSession(ctx context.Context, pkID, operatorUID string, nowUnix int64) (*livev1.PkSession, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("live: postgres pool is not configured")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("live: begin accept pk tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	s, err := scanPkSession(tx.QueryRow(ctx,
		`SELECT `+pkSessionColumns+` FROM live.pk_sessions WHERE pk_id = $1 FOR UPDATE`, pkID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, commonv1.ErrorErrorReasonRoomNotFound("pk session %s not found", pkID)
		}
		return nil, fmt.Errorf("live: lock pk session: %w", err)
	}
	if s.GetAwayAnchorUid() != operatorUID {
		return nil, commonv1.ErrorErrorReasonForbidden("only away room anchor can accept PK battle")
	}
	if s.GetStatus() != livev1.PkSessionStatus_PK_SESSION_STATUS_INVITED {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("pk session %s is not in INVITED state", pkID)
	}
	startedAt := time.Unix(nowUnix, 0)
	endsAt := time.Unix(nowUnix+int64(s.GetDurationSec()), 0)
	updated, err := scanPkSession(tx.QueryRow(ctx, `
		UPDATE live.pk_sessions
		SET status = 'ACTIVE', started_at = $1, ends_at = $2, updated_at = NOW()
		WHERE pk_id = $3
		RETURNING `+pkSessionColumns, startedAt, endsAt, pkID))
	if err != nil {
		return nil, fmt.Errorf("live: accept pk session: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("live: commit accept pk: %w", err)
	}
	return updated, nil
}

func (r *PostgresLiveRepo) EndPkSession(ctx context.Context, pkID, operatorUID string) (*livev1.PkSession, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("live: postgres pool is not configured")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("live: begin end pk tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	s, err := scanPkSession(tx.QueryRow(ctx,
		`SELECT `+pkSessionColumns+` FROM live.pk_sessions WHERE pk_id = $1 FOR UPDATE`, pkID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, commonv1.ErrorErrorReasonRoomNotFound("pk session %s not found", pkID)
		}
		return nil, fmt.Errorf("live: lock pk session for end: %w", err)
	}
	if s.GetHomeAnchorUid() != operatorUID && s.GetAwayAnchorUid() != operatorUID {
		return nil, commonv1.ErrorErrorReasonForbidden("only participating anchors can end PK battle")
	}
	nextStatus := pkStatusToDB(s.GetStatus())
	switch s.GetStatus() {
	case livev1.PkSessionStatus_PK_SESSION_STATUS_INVITED:
		nextStatus = "CANCELLED"
	case livev1.PkSessionStatus_PK_SESSION_STATUS_ACTIVE:
		nextStatus = "SETTLED"
	}
	updated, err := scanPkSession(tx.QueryRow(ctx, `
		UPDATE live.pk_sessions
		SET status = $1, updated_at = NOW()
		WHERE pk_id = $2
		RETURNING `+pkSessionColumns, nextStatus, pkID))
	if err != nil {
		return nil, fmt.Errorf("live: update end pk session: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("live: commit end pk: %w", err)
	}
	return updated, nil
}

func (r *PostgresLiveRepo) AddPkScore(ctx context.Context, roomID string, deltaCents int64, nowUnix int64) (*livev1.PkSession, bool, bool, error) {
	if r == nil || r.pool == nil {
		return nil, false, false, errors.New("live: postgres pool is not configured")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, false, false, fmt.Errorf("live: begin add pk score tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	s, err := scanPkSession(tx.QueryRow(ctx, `
		SELECT `+pkSessionColumns+`
		FROM live.pk_sessions
		WHERE status = 'ACTIVE' AND (home_room_id = $1 OR away_room_id = $1)
		ORDER BY created_at DESC LIMIT 1 FOR UPDATE`, roomID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, false, false, nil
		}
		return nil, false, false, fmt.Errorf("live: lock active pk for score: %w", err)
	}
	if s.GetEndsAtUnix() > 0 && nowUnix >= s.GetEndsAtUnix() {
		if _, err := tx.Exec(ctx, `
			UPDATE live.pk_sessions SET status = 'SETTLED', updated_at = NOW() WHERE pk_id = $1`,
			s.GetPkId()); err != nil {
			return nil, false, false, fmt.Errorf("live: auto settle pk on score: %w", err)
		}
		s.Status = livev1.PkSessionStatus_PK_SESSION_STATUS_SETTLED
		if err := tx.Commit(ctx); err != nil {
			return nil, false, false, fmt.Errorf("live: commit auto settle on score: %w", err)
		}
		return s, false, true, nil
	}
	var updated *livev1.PkSession
	if s.GetHomeRoomId() == roomID {
		updated, err = scanPkSession(tx.QueryRow(ctx, `
			UPDATE live.pk_sessions
			SET home_score_cents = home_score_cents + $1, updated_at = NOW()
			WHERE pk_id = $2
			RETURNING `+pkSessionColumns, deltaCents, s.GetPkId()))
	} else {
		updated, err = scanPkSession(tx.QueryRow(ctx, `
			UPDATE live.pk_sessions
			SET away_score_cents = away_score_cents + $1, updated_at = NOW()
			WHERE pk_id = $2
			RETURNING `+pkSessionColumns, deltaCents, s.GetPkId()))
	}
	if err != nil {
		return nil, false, false, fmt.Errorf("live: add pk score: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, false, false, fmt.Errorf("live: commit add pk score: %w", err)
	}
	return updated, true, false, nil
}
