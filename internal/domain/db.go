package domain

import (
	"database/sql"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS airport (
    id                 INTEGER PRIMARY KEY AUTOINCREMENT,
    name               TEXT NOT NULL,
    sub_url            TEXT NOT NULL,
    source_type        TEXT NOT NULL DEFAULT 'URL',
    manual_content     TEXT,
    enabled            INTEGER NOT NULL DEFAULT 1,
    cached_raw_content TEXT,
    cached_userinfo    TEXT,
    last_fetched_at    TEXT,
    last_fetch_ok      INTEGER NOT NULL DEFAULT 0,
    last_fetch_error   TEXT
);

CREATE TABLE IF NOT EXISTS profile (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    slug                TEXT NOT NULL UNIQUE,
    target_format       TEXT NOT NULL,
    external_config     TEXT,
    enabled             INTEGER NOT NULL DEFAULT 1,
    cached_content      TEXT,
    cached_content_type TEXT,
    last_generated_at   TEXT
);

CREATE TABLE IF NOT EXISTS profile_airports (
    profile_id INTEGER NOT NULL,
    airport_id INTEGER NOT NULL,
    PRIMARY KEY (profile_id, airport_id)
);

CREATE TABLE IF NOT EXISTS app_settings (
    id                             INTEGER PRIMARY KEY,
    refresh_interval_seconds      INTEGER NOT NULL DEFAULT 3600,
    subconverter_timeout_seconds  INTEGER NOT NULL DEFAULT 30,
    airport_fetch_timeout_seconds INTEGER NOT NULL DEFAULT 20,
    subconverter_base_url         TEXT NOT NULL DEFAULT 'http://subconverter:25500',
    internal_base_url             TEXT NOT NULL DEFAULT 'http://app:8080',
    public_base_url               TEXT,
    internal_secret                TEXT
);
`

type migration struct {
	version int
	sql     string
}

var migrations = []migration{
	{
		version: 1,
		sql: `
CREATE TABLE IF NOT EXISTS access_log (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    slug         TEXT NOT NULL,
    client_ip    TEXT NOT NULL,
    country      TEXT NOT NULL DEFAULT '',
    user_agent   TEXT NOT NULL DEFAULT '',
    status_code  INTEGER NOT NULL,
    blocked      INTEGER NOT NULL DEFAULT 0,
    block_reason TEXT NOT NULL DEFAULT '',
    method       TEXT NOT NULL DEFAULT 'GET',
    created_at   TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_access_log_created_at ON access_log(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_access_log_slug_created ON access_log(slug, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_access_log_ip_created ON access_log(client_ip, created_at DESC);

CREATE TABLE IF NOT EXISTS ip_geo_cache (
    ip         TEXT PRIMARY KEY,
    country    TEXT NOT NULL DEFAULT '',
    region     TEXT NOT NULL DEFAULT '',
    city       TEXT NOT NULL DEFAULT '',
    isp        TEXT NOT NULL DEFAULT '',
    is_hosting INTEGER NOT NULL DEFAULT 0,
    source     TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS known_source (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    name             TEXT NOT NULL,
    match_type       TEXT NOT NULL,
    match_value      TEXT NOT NULL,
    country_filter   TEXT NOT NULL DEFAULT '',
    region_filter    TEXT NOT NULL DEFAULT '',
    resolved_ips     TEXT NOT NULL DEFAULT '',
    last_resolved_at TEXT,
    enabled          INTEGER NOT NULL DEFAULT 1,
    note             TEXT NOT NULL DEFAULT '',
    created_at       TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS ip_block (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    pattern    TEXT NOT NULL,
    slug       TEXT NOT NULL DEFAULT '',
    note       TEXT NOT NULL DEFAULT '',
    enabled    INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_ip_block_pattern_slug ON ip_block(pattern, slug);
`,
	},
	{
		// v2: network access type (cellular / broadband / hosting) and ASN per IP.
		// Existing rows keep net_type = '' and are re-looked-up in the background.
		version: 2,
		sql: `
ALTER TABLE ip_geo_cache ADD COLUMN net_type TEXT NOT NULL DEFAULT '';
ALTER TABLE ip_geo_cache ADD COLUMN asn TEXT NOT NULL DEFAULT '';
`,
	},
}

// Open opens (creating if needed) the SQLite file at path and applies the base
// schema plus any pending incremental migrations.
// A single connection is enforced: SQLite serializes writers anyway, and this
// avoids "database is locked" errors under modernc.org/sqlite without WAL tuning.
func Open(path string) (*sql.DB, error) {
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("apply base schema: %w", err)
	}
	if err := applyMigrations(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("apply migrations: %w", err)
	}
	return db, nil
}

func applyMigrations(db *sql.DB) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
		version    INTEGER PRIMARY KEY,
		applied_at TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	for _, m := range migrations {
		var exists int
		err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, m.version).Scan(&exists)
		if err != nil {
			return fmt.Errorf("check migration v%d: %w", m.version, err)
		}
		if exists > 0 {
			continue
		}
		tx, err := db.Begin()
		if err != nil {
			return fmt.Errorf("begin migration v%d: %w", m.version, err)
		}
		if _, err := tx.Exec(m.sql); err != nil {
			tx.Rollback()
			return fmt.Errorf("exec migration v%d: %w", m.version, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
			m.version, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			tx.Rollback()
			return fmt.Errorf("record migration v%d: %w", m.version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration v%d: %w", m.version, err)
		}
	}
	return nil
}
