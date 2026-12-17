package domain

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestOpenIncrementalMigrationPreservesExistingData(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")

	// Simulate an existing pre-upgrade production database with only the 4 original tables.
	raw, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	if _, err := raw.Exec(schema); err != nil {
		t.Fatalf("apply legacy schema: %v", err)
	}
	if _, err := raw.Exec(`INSERT INTO airport (name, sub_url) VALUES ('TestAir', 'https://example.com/sub')`); err != nil {
		t.Fatalf("seed airport: %v", err)
	}
	if _, err := raw.Exec(`INSERT INTO profile (slug, target_format, cached_content) VALUES ('sky', 'clash', 'proxies: []')`); err != nil {
		t.Fatalf("seed profile: %v", err)
	}
	raw.Close()

	// Open with the upgraded binary (triggers migration v1).
	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open migrated db: %v", err)
	}

	// Verify existing data is untouched.
	var slug, cached string
	if err := db.QueryRow(`SELECT slug, cached_content FROM profile WHERE slug = 'sky'`).Scan(&slug, &cached); err != nil {
		t.Fatalf("read legacy profile after migration: %v", err)
	}
	if slug != "sky" || cached != "proxies: []" {
		t.Fatalf("unexpected legacy profile: %q / %q", slug, cached)
	}

	// Verify new tables work.
	auditRepo := NewAuditRepo(db)
	if err := auditRepo.InsertAccessLog(&AccessLog{
		Slug:       "sky",
		ClientIP:   "27.201.229.9",
		Country:    "CN",
		UserAgent:  "clash.meta",
		StatusCode: 200,
	}); err != nil {
		t.Fatalf("insert access log: %v", err)
	}
	logs, total, err := auditRepo.QueryAccessLogs(AccessLogFilter{Slug: "sky"})
	if err != nil || total != 1 || len(logs) != 1 {
		t.Fatalf("query access logs: total=%d len=%d err=%v", total, len(logs), err)
	}
	db.Close()

	// Re-open to verify migration idempotency.
	db2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("re-open migrated db: %v", err)
	}
	defer db2.Close()

	var migCount int
	if err := db2.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 1`).Scan(&migCount); err != nil {
		t.Fatalf("check schema_migrations: %v", err)
	}
	if migCount != 1 {
		t.Fatalf("expected migration v1 recorded once, got %d", migCount)
	}
}
