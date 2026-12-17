package db_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	sqlcdb "github.com/media-project/media-project/pkg/db/sqlc"
)

func TestMigrations_PairedAndSchemaIsolated(t *testing.T) {
	migDir := filepath.Join("..", "..", "migrations", "postgres")
	entries, err := os.ReadDir(migDir)
	if err != nil {
		t.Fatalf("read migrations dir failed: %v", err)
	}

	ups := map[string]bool{}
	downs := map[string]bool{}
	createTableRe := regexp.MustCompile(`(?i)CREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?([a-z0-9_]+)\.([a-z0-9_]+)`)
	refRe := regexp.MustCompile(`(?i)REFERENCES\s+([a-z0-9_]+)\.([a-z0-9_]+)`)

	for _, e := range entries {
		name := e.Name()
		if strings.HasSuffix(name, ".up.sql") {
			prefix := strings.TrimSuffix(name, ".up.sql")
			ups[prefix] = true

			contentBytes, err := os.ReadFile(filepath.Join(migDir, name))
			if err != nil {
				t.Fatalf("read %s failed: %v", name, err)
			}
			content := string(contentBytes)

			// Ensure every created table belongs to one of the 4 isolated schemas,
			// and any REFERENCES within a table stays inside the same schema.
			tables := createTableRe.FindAllStringSubmatch(content, -1)
			var schemasInFile = map[string]bool{}
			for _, m := range tables {
				schemaName := m[1]
				schemasInFile[schemaName] = true
				switch schemaName {
				case "vod", "live", "billing", "interact":
				default:
					t.Fatalf("unexpected schema %q in %s", schemaName, name)
				}
			}

			refs := refRe.FindAllStringSubmatch(content, -1)
			for _, r := range refs {
				refSchema := r[1]
				if !schemasInFile[refSchema] {
					t.Fatalf("cross-schema foreign key reference to %s in %s", refSchema, name)
				}
			}

			if strings.Contains(name, "interact_billing") {
				if !strings.Contains(content, "balance_cents >= 0") {
					t.Fatalf("billing.wallets missing non-negative balance CHECK")
				}
				if !strings.Contains(content, "idempotency_key") || !strings.Contains(content, "UNIQUE") {
					t.Fatalf("billing.gift_ledgers missing idempotency_key UNIQUE constraint")
				}
			}
		} else if strings.HasSuffix(name, ".down.sql") {
			prefix := strings.TrimSuffix(name, ".down.sql")
			downs[prefix] = true
		}
	}

	if len(ups) < 4 {
		t.Fatalf("expected at least 4 migration pairs, got %d", len(ups))
	}
	for prefix := range ups {
		if !downs[prefix] {
			t.Fatalf("migration %s missing .down.sql", prefix)
		}
	}
}

func TestSqlcModels_CompileAndLink(t *testing.T) {
	var _ sqlcdb.Querier = (*sqlcdb.Queries)(nil)
	v := sqlcdb.VodVideo{
		VideoID: "vid-1",
		Title:   "Demo",
	}
	if v.VideoID != "vid-1" {
		t.Fatalf("unexpected VideoID")
	}
}
