package db_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWatchHistoryMigrationPair(t *testing.T) {
	migDir := filepath.Join("..", "..", "migrations", "postgres")
	upBytes, err := os.ReadFile(filepath.Join(migDir, "000006_vod_watch_history.up.sql"))
	if err != nil {
		t.Fatalf("read up migration failed: %v", err)
	}
	downBytes, err := os.ReadFile(filepath.Join(migDir, "000006_vod_watch_history.down.sql"))
	if err != nil {
		t.Fatalf("read down migration failed: %v", err)
	}
	up := string(upBytes)
	down := string(downBytes)

	requiredUp := []string{
		"CREATE TABLE IF NOT EXISTS vod.watch_history",
		"user_uid",
		"video_id",
		"episode",
		"position_sec",
		"duration_sec",
		"progress_percent",
		"completed",
		"title",
		"cover_path",
		"watched_at",
		"updated_at",
		"PRIMARY KEY (user_uid, video_id)",
		"CHECK (episode >= 1)",
		"CHECK (position_sec >= 0)",
		"CHECK (duration_sec >= 0)",
		"CHECK (progress_percent BETWEEN 0 AND 100)",
		"idx_vod_watch_history_user_watched",
		"ON vod.watch_history (user_uid, watched_at DESC)",
	}
	for _, token := range requiredUp {
		if !strings.Contains(up, token) {
			t.Fatalf("watch_history up migration missing %q", token)
		}
	}
	if strings.Contains(strings.ToUpper(up), "REFERENCES") {
		t.Fatalf("watch_history must not add a foreign key to vod.videos")
	}
	for _, token := range []string{
		"DROP INDEX IF EXISTS vod.idx_vod_watch_history_user_watched",
		"DROP TABLE IF EXISTS vod.watch_history",
	} {
		if !strings.Contains(down, token) {
			t.Fatalf("watch_history down migration missing %q", token)
		}
	}
}
