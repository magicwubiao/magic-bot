// Package store is the persistent data layer of magic-bot. It uses SQLite
// (pure-Go driver, no cgo) so accounts, API keys, usage/billing records,
// knowledge bases and audit logs survive restarts and can be queried
// transactionally.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Sentinel errors returned by the store.
var (
	ErrNotFound = errors.New("store: not found")
	ErrConflict = errors.New("store: conflict")
)

// DB wraps the SQLite connection pool. File-backed databases run in WAL mode
// with per-connection PRAGMAs baked into the DSN so concurrent readers never
// block and writers wait up to busy_timeout instead of failing immediately.
type DB struct {
	*sql.DB
	path string
	now  func() time.Time
}

const schemaVersion = 7

var migrationsV1 = []string{
	`CREATE TABLE users (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		email TEXT NOT NULL UNIQUE,
		name TEXT NOT NULL DEFAULT '',
		password_hash TEXT NOT NULL,
		role TEXT NOT NULL DEFAULT 'user',
		status TEXT NOT NULL DEFAULT 'active',
		monthly_token_quota INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`,
	`CREATE TABLE auth_sessions (
		token_hash TEXT PRIMARY KEY,
		user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		expires_at TEXT NOT NULL,
		created_at TEXT NOT NULL
	)`,
	`CREATE TABLE api_keys (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		name TEXT NOT NULL DEFAULT '',
		prefix TEXT NOT NULL,
		key_hash TEXT NOT NULL UNIQUE,
		rpm_limit INTEGER NOT NULL DEFAULT 0,
		monthly_token_limit INTEGER NOT NULL DEFAULT 0,
		enabled INTEGER NOT NULL DEFAULT 1,
		last_used_at TEXT,
		created_at TEXT NOT NULL,
		revoked_at TEXT
	)`,
	`CREATE TABLE usage_events (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER NOT NULL DEFAULT 0,
		api_key_id INTEGER NOT NULL DEFAULT 0,
		bot TEXT NOT NULL DEFAULT '',
		model TEXT NOT NULL DEFAULT '',
		prompt_tokens INTEGER NOT NULL DEFAULT 0,
		completion_tokens INTEGER NOT NULL DEFAULT 0,
		total_tokens INTEGER NOT NULL DEFAULT 0,
		cost_micros INTEGER NOT NULL DEFAULT 0,
		outcome TEXT NOT NULL DEFAULT 'ok',
		latency_ms INTEGER NOT NULL DEFAULT 0,
		request_id TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL
	)`,
	`CREATE INDEX idx_usage_events_user_time ON usage_events(user_id, created_at)`,
	`CREATE INDEX idx_usage_events_time ON usage_events(created_at)`,
	`CREATE TABLE knowledge_bases (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		owner_id INTEGER NOT NULL DEFAULT 0,
		name TEXT NOT NULL UNIQUE,
		description TEXT NOT NULL DEFAULT '',
		embedding_model TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`,
	`CREATE TABLE kb_documents (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		kb_id INTEGER NOT NULL REFERENCES knowledge_bases(id) ON DELETE CASCADE,
		title TEXT NOT NULL DEFAULT '',
		mime TEXT NOT NULL DEFAULT '',
		size INTEGER NOT NULL DEFAULT 0,
		content TEXT NOT NULL DEFAULT '',
		chunks INTEGER NOT NULL DEFAULT 0,
		status TEXT NOT NULL DEFAULT 'ready',
		error TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL
	)`,
	`CREATE TABLE kb_chunks (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		kb_id INTEGER NOT NULL REFERENCES knowledge_bases(id) ON DELETE CASCADE,
		doc_id INTEGER NOT NULL REFERENCES kb_documents(id) ON DELETE CASCADE,
		seq INTEGER NOT NULL,
		content TEXT NOT NULL,
		embedding BLOB,
		created_at TEXT NOT NULL
	)`,
	`CREATE INDEX idx_kb_chunks_kb ON kb_chunks(kb_id)`,
	`CREATE TABLE audit_logs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER NOT NULL DEFAULT 0,
		actor TEXT NOT NULL DEFAULT '',
		action TEXT NOT NULL,
		target TEXT NOT NULL DEFAULT '',
		detail TEXT NOT NULL DEFAULT '',
		ip TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL
	)`,
	`CREATE INDEX idx_audit_time ON audit_logs(created_at)`,
	`CREATE TABLE chat_sessions (
		id TEXT PRIMARY KEY,
		bot TEXT NOT NULL DEFAULT '',
		conv_id TEXT NOT NULL DEFAULT '',
		updated_at TEXT NOT NULL
	)`,
	`CREATE TABLE chat_messages (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		session_id TEXT NOT NULL REFERENCES chat_sessions(id) ON DELETE CASCADE,
		role TEXT NOT NULL,
		content TEXT NOT NULL,
		created_at TEXT NOT NULL
	)`,
	`CREATE INDEX idx_chat_messages_session ON chat_messages(session_id, id)`,
}

var migrationsV2 = []string{
	`ALTER TABLE users ADD COLUMN team_id INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE users ADD COLUMN oidc_sub TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE users ADD COLUMN plan TEXT NOT NULL DEFAULT 'free'`,
	`CREATE INDEX idx_users_oidc_sub ON users(oidc_sub)`,
	`CREATE TABLE approvals (
		id TEXT PRIMARY KEY,
		user_id INTEGER NOT NULL DEFAULT 0,
		bot TEXT NOT NULL DEFAULT '',
		platform TEXT NOT NULL DEFAULT '',
		channel_id TEXT NOT NULL DEFAULT '',
		conv_id TEXT NOT NULL DEFAULT '',
		tool TEXT NOT NULL DEFAULT '',
		args TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'pending',
		reason TEXT NOT NULL DEFAULT '',
		resolved_by TEXT NOT NULL DEFAULT '',
		requested_at TEXT NOT NULL,
		resolved_at TEXT
	)`,
	`CREATE INDEX idx_approvals_status ON approvals(status, requested_at)`,
	`CREATE TABLE skills (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		owner_id INTEGER NOT NULL DEFAULT 0,
		name TEXT NOT NULL UNIQUE,
		description TEXT NOT NULL DEFAULT '',
		content TEXT NOT NULL DEFAULT '',
		enabled INTEGER NOT NULL DEFAULT 1,
		builtin INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`,
	`CREATE TABLE routines (
		id TEXT PRIMARY KEY,
		owner_id INTEGER NOT NULL DEFAULT 0,
		bot TEXT NOT NULL DEFAULT '',
		name TEXT NOT NULL DEFAULT '',
		prompt TEXT NOT NULL DEFAULT '',
		cron TEXT NOT NULL DEFAULT '',
		event TEXT NOT NULL DEFAULT '',
		platform TEXT NOT NULL DEFAULT '',
		channel_id TEXT NOT NULL DEFAULT '',
		enabled INTEGER NOT NULL DEFAULT 1,
		dry_run INTEGER NOT NULL DEFAULT 0,
		last_run_at TEXT,
		next_run_at TEXT,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`,
	`CREATE TABLE routine_runs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		routine_id TEXT NOT NULL REFERENCES routines(id) ON DELETE CASCADE,
		triggered_by TEXT NOT NULL DEFAULT '',
		idem_key TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'ok',
		output TEXT NOT NULL DEFAULT '',
		error TEXT NOT NULL DEFAULT '',
		started_at TEXT NOT NULL,
		finished_at TEXT NOT NULL,
		duration_ms INTEGER NOT NULL DEFAULT 0
	)`,
	`CREATE INDEX idx_routine_runs_routine ON routine_runs(routine_id, id DESC)`,
	`CREATE UNIQUE INDEX idx_routine_runs_idem ON routine_runs(routine_id, idem_key) WHERE idem_key != ''`,
	`CREATE TABLE oauth_accounts (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER NOT NULL DEFAULT 0,
		provider TEXT NOT NULL,
		account TEXT NOT NULL DEFAULT 'default',
		token TEXT NOT NULL DEFAULT '',
		scopes TEXT NOT NULL DEFAULT '',
		expires_at TEXT,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`,
	`CREATE UNIQUE INDEX idx_oauth_accounts_unique ON oauth_accounts(user_id, provider, account)`,
	`CREATE TABLE bot_templates (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		owner_id INTEGER NOT NULL DEFAULT 0,
		name TEXT NOT NULL UNIQUE,
		description TEXT NOT NULL DEFAULT '',
		category TEXT NOT NULL DEFAULT '',
		prompt TEXT NOT NULL DEFAULT '',
		spec TEXT NOT NULL DEFAULT '{}',
		author TEXT NOT NULL DEFAULT '',
		public INTEGER NOT NULL DEFAULT 1,
		installs INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL
	)`,
	`CREATE TABLE teams (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL,
		owner_id INTEGER NOT NULL,
		plan TEXT NOT NULL DEFAULT 'free',
		token_quota INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL
	)`,
	`CREATE TABLE team_members (
		team_id INTEGER NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
		user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		role TEXT NOT NULL DEFAULT 'member',
		created_at TEXT NOT NULL,
		PRIMARY KEY (team_id, user_id)
	)`,
	`CREATE TABLE dynamic_bots (
		name TEXT PRIMARY KEY,
		owner_id INTEGER NOT NULL DEFAULT 0,
		spec TEXT NOT NULL DEFAULT '{}',
		created_at TEXT NOT NULL
	)`,
}

// migrationsV4 adds a platform-prefixed requester identity to approvals so
// ownership checks no longer rely on parsing a numeric user id.
var migrationsV4 = []string{
	`ALTER TABLE approvals ADD COLUMN requester TEXT NOT NULL DEFAULT ''`,
	`CREATE INDEX idx_approvals_requester ON approvals(requester, requested_at)`,
	// Backfill users.team_id from team_members (the source of truth) for rows
	// written by older versions that only inserted the membership row.
	`UPDATE users SET team_id = (
		SELECT m.team_id FROM team_members m WHERE m.user_id = users.id ORDER BY m.created_at LIMIT 1
	) WHERE team_id = 0 AND EXISTS (SELECT 1 FROM team_members m WHERE m.user_id = users.id)`,
}

// migrationsV7 adds a user-editable title to chat sessions so conversations
// can be renamed in the console without changing their first message.
var migrationsV7 = []string{
	`ALTER TABLE chat_sessions ADD COLUMN title TEXT NOT NULL DEFAULT ''`,
}

// Open opens (creating if needed) the SQLite database at path and applies
// schema migrations.
func Open(path string) (*DB, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("store: path is required")
	}
	memory := path == ":memory:"
	if !memory && !strings.HasPrefix(path, "file:") {
		dir := filepath.Dir(path)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("store: create data dir: %w", err)
		}
	}
	dsn := path
	if !memory {
		// PRAGMAs are applied per connection by the driver; URL values are
		// percent-encoded so the SQLite driver parses "_pragma" as a query key.
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		if !strings.Contains(dsn, "_pragma=") {
			dsn += sep + "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)&_txlock=immediate"
		}
	}
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open: %w", err)
	}
	if memory {
		// In-memory databases are per-connection; keep a single shared one.
		sqlDB.SetMaxOpenConns(1)
		sqlDB.SetMaxIdleConns(1)
	} else {
		// WAL allows one writer alongside concurrent readers.
		sqlDB.SetMaxOpenConns(8)
		sqlDB.SetMaxIdleConns(4)
	}
	d := &DB{DB: sqlDB, path: path, now: time.Now}
	pragmas := []string{
		"PRAGMA journal_mode=WAL",
		"PRAGMA synchronous=NORMAL",
		"PRAGMA foreign_keys=ON",
		"PRAGMA busy_timeout=5000",
	}
	for _, p := range pragmas {
		if _, err := sqlDB.Exec(p); err != nil {
			_ = sqlDB.Close()
			return nil, fmt.Errorf("store: %s: %w", p, err)
		}
	}
	if err := d.migrate(context.Background()); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	return d, nil
}

// Path returns the database file path.
func (d *DB) Path() string { return d.path }

// SQL exposes the underlying *sql.DB (used by the session store).
func (d *DB) SQL() *sql.DB { return d.DB }

func (d *DB) migrate(ctx context.Context) error {
	if _, err := d.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY,
		applied_at TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("store: create schema_migrations: %w", err)
	}
	var current int
	if err := d.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&current); err != nil {
		return fmt.Errorf("store: read schema version: %w", err)
	}
	apply := func(version int, stmts []string) error {
		if current >= version {
			return nil
		}
		tx, err := d.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("store: begin migration: %w", err)
		}
		defer func() { _ = tx.Rollback() }()
		for _, stmt := range stmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("store: migration %d: %w", version, err)
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`, version, formatTime(d.now())); err != nil {
			return fmt.Errorf("store: record migration: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("store: commit migration: %w", err)
		}
		current = version
		return nil
	}
	if err := apply(1, migrationsV1); err != nil {
		return err
	}
	if err := apply(2, migrationsV2); err != nil {
		return err
	}
	if err := apply(3, migrationsV3); err != nil {
		return err
	}
	if err := apply(4, migrationsV4); err != nil {
		return err
	}
	if err := apply(5, migrationsV5); err != nil {
		return err
	}
	if err := apply(6, migrationsV6); err != nil {
		return err
	}
	return apply(7, migrationsV7)
}

// Close closes the database.
func (d *DB) Close() error {
	if d == nil || d.DB == nil {
		return nil
	}
	return d.DB.Close()
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func parseTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	return time.Time{}
}

func parseNullTime(ns sql.NullString) time.Time {
	if !ns.Valid {
		return time.Time{}
	}
	return parseTime(ns.String)
}

func isUniqueErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "unique constraint")
}
