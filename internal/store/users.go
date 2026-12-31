package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// User is a registered account. Role is "admin" or "user". Status is "active"
// or "disabled".
type User struct {
	ID                int64     `json:"id"`
	Email             string    `json:"email"`
	Name              string    `json:"name"`
	PasswordHash      string    `json:"-"`
	Role              string    `json:"role"`
	Status            string    `json:"status"`
	EmailVerified     bool      `json:"email_verified"`
	MonthlyTokenQuota int64     `json:"monthly_token_quota"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// APIKey is a personal access key. Only the SHA-256 hash is stored; the clear
// text value is shown once at creation time.
type APIKey struct {
	ID                int64      `json:"id"`
	UserID            int64      `json:"user_id"`
	Name              string     `json:"name"`
	Prefix            string     `json:"prefix"`
	KeyHash           string     `json:"-"`
	RPMLimit          int        `json:"rpm_limit"`
	MonthlyTokenLimit int64      `json:"monthly_token_limit"`
	Enabled           bool       `json:"enabled"`
	LastUsedAt        *time.Time `json:"last_used_at,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	RevokedAt         *time.Time `json:"revoked_at,omitempty"`
}

// CreateUser inserts a new account. Email must be normalized by the caller.
func (d *DB) CreateUser(ctx context.Context, email, name, passwordHash, role string) (*User, error) {
	if role == "" {
		role = "user"
	}
	now := d.now().UTC()
	res, err := d.ExecContext(ctx,
		`INSERT INTO users (email, name, password_hash, role, status, monthly_token_quota, created_at, updated_at)
		 VALUES (?, ?, ?, ?, 'active', 0, ?, ?)`,
		email, name, passwordHash, role, formatTime(now), formatTime(now))
	if err != nil {
		if isUniqueErr(err) {
			return nil, ErrConflict
		}
		return nil, fmt.Errorf("store: create user: %w", err)
	}
	id, _ := res.LastInsertId()
	return &User{ID: id, Email: email, Name: name, PasswordHash: passwordHash, Role: role, Status: "active", EmailVerified: true, CreatedAt: now, UpdatedAt: now}, nil
}

// CountUsers returns the number of registered accounts.
func (d *DB) CountUsers(ctx context.Context) (int64, error) {
	var n int64
	if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count users: %w", err)
	}
	return n, nil
}

const userColumns = `id, email, name, password_hash, role, status, email_verified, monthly_token_quota, created_at, updated_at`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanUser(row rowScanner) (*User, error) {
	var u User
	var verified int
	var created, updated string
	if err := row.Scan(&u.ID, &u.Email, &u.Name, &u.PasswordHash, &u.Role, &u.Status, &verified, &u.MonthlyTokenQuota, &created, &updated); err != nil {
		return nil, err
	}
	u.EmailVerified = verified != 0
	u.CreatedAt = parseTime(created)
	u.UpdatedAt = parseTime(updated)
	return &u, nil
}

// UserByEmail looks up a user by normalized email.
func (d *DB) UserByEmail(ctx context.Context, email string) (*User, error) {
	u, err := scanUser(d.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE email = ?`, email))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: user by email: %w", err)
	}
	return u, nil
}

// UserByID looks up a user by id.
func (d *DB) UserByID(ctx context.Context, id int64) (*User, error) {
	u, err := scanUser(d.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: user by id: %w", err)
	}
	return u, nil
}

// ListUsers returns all users ordered by id.
func (d *DB) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := d.QueryContext(ctx, `SELECT `+userColumns+` FROM users ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("store: list users: %w", err)
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan user: %w", err)
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

// UpdateUser saves mutable fields of a user.
func (d *DB) UpdateUser(ctx context.Context, u *User) error {
	u.UpdatedAt = d.now().UTC()
	res, err := d.ExecContext(ctx,
		`UPDATE users SET name = ?, password_hash = ?, role = ?, status = ?, monthly_token_quota = ?, updated_at = ? WHERE id = ?`,
		u.Name, u.PasswordHash, u.Role, u.Status, u.MonthlyTokenQuota, formatTime(u.UpdatedAt), u.ID)
	if err != nil {
		return fmt.Errorf("store: update user: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// CreateAuthSession stores a browser login session (token hash).
func (d *DB) CreateAuthSession(ctx context.Context, tokenHash string, userID int64, expiresAt time.Time) error {
	now := d.now().UTC()
	_, err := d.ExecContext(ctx,
		`INSERT INTO auth_sessions (token_hash, user_id, expires_at, created_at) VALUES (?, ?, ?, ?)`,
		tokenHash, userID, formatTime(expiresAt), formatTime(now))
	if err != nil {
		return fmt.Errorf("store: create auth session: %w", err)
	}
	return nil
}

// UserByAuthSession resolves a valid, unexpired browser session token hash.
func (d *DB) UserByAuthSession(ctx context.Context, tokenHash string, now time.Time) (*User, error) {
	u, err := scanUser(d.QueryRowContext(ctx,
		`SELECT u.id, u.email, u.name, u.password_hash, u.role, u.status, u.email_verified, u.monthly_token_quota, u.created_at, u.updated_at
		 FROM auth_sessions s JOIN users u ON u.id = s.user_id
		 WHERE s.token_hash = ? AND s.expires_at > ?`, tokenHash, formatTime(now)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: auth session: %w", err)
	}
	if u.Status != "active" {
		return nil, ErrNotFound
	}
	return u, nil
}

// DeleteAuthSession removes a browser session.
func (d *DB) DeleteAuthSession(ctx context.Context, tokenHash string) error {
	if _, err := d.ExecContext(ctx, `DELETE FROM auth_sessions WHERE token_hash = ?`, tokenHash); err != nil {
		return fmt.Errorf("store: delete auth session: %w", err)
	}
	return nil
}

// PurgeExpiredAuthSessions removes expired browser sessions.
func (d *DB) PurgeExpiredAuthSessions(ctx context.Context, now time.Time) error {
	if _, err := d.ExecContext(ctx, `DELETE FROM auth_sessions WHERE expires_at <= ?`, formatTime(now)); err != nil {
		return fmt.Errorf("store: purge auth sessions: %w", err)
	}
	return nil
}

// CreateAPIKey inserts a hashed API key.
func (d *DB) CreateAPIKey(ctx context.Context, k *APIKey) (*APIKey, error) {
	now := d.now().UTC()
	res, err := d.ExecContext(ctx,
		`INSERT INTO api_keys (user_id, name, prefix, key_hash, rpm_limit, monthly_token_limit, enabled, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, 1, ?)`,
		k.UserID, k.Name, k.Prefix, k.KeyHash, k.RPMLimit, k.MonthlyTokenLimit, formatTime(now))
	if err != nil {
		if isUniqueErr(err) {
			return nil, ErrConflict
		}
		return nil, fmt.Errorf("store: create api key: %w", err)
	}
	id, _ := res.LastInsertId()
	k.ID = id
	k.Enabled = true
	k.CreatedAt = now
	return k, nil
}

// ListAPIKeys returns the keys owned by userID (including revoked ones).
func (d *DB) ListAPIKeys(ctx context.Context, userID int64) ([]APIKey, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT id, user_id, name, prefix, key_hash, rpm_limit, monthly_token_limit, enabled, last_used_at, created_at, revoked_at
		 FROM api_keys WHERE user_id = ? ORDER BY id DESC`, userID)
	if err != nil {
		return nil, fmt.Errorf("store: list api keys: %w", err)
	}
	defer rows.Close()
	out := []APIKey{}
	for rows.Next() {
		k, err := scanAPIKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *k)
	}
	return out, rows.Err()
}

func scanAPIKey(row rowScanner) (*APIKey, error) {
	var k APIKey
	var enabled int
	var lastUsed, created, revoked sql.NullString
	if err := row.Scan(&k.ID, &k.UserID, &k.Name, &k.Prefix, &k.KeyHash, &k.RPMLimit, &k.MonthlyTokenLimit, &enabled, &lastUsed, &created, &revoked); err != nil {
		return nil, err
	}
	k.Enabled = enabled != 0
	k.LastUsedAt = nullTimePtr(lastUsed)
	k.RevokedAt = nullTimePtr(revoked)
	k.CreatedAt = parseTime(created.String)
	return &k, nil
}

func nullTimePtr(ns sql.NullString) *time.Time {
	if !ns.Valid || ns.String == "" {
		return nil
	}
	t := parseTime(ns.String)
	return &t
}

// APIKeyByID returns one key owned by userID (userID 0 lets admins read any).
func (d *DB) APIKeyByID(ctx context.Context, id, userID int64) (*APIKey, error) {
	q := `SELECT id, user_id, name, prefix, key_hash, rpm_limit, monthly_token_limit, enabled, last_used_at, created_at, revoked_at FROM api_keys WHERE id = ?`
	args := []any{id}
	if userID > 0 {
		q += ` AND user_id = ?`
		args = append(args, userID)
	}
	k, err := scanAPIKey(d.QueryRowContext(ctx, q, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: api key by id: %w", err)
	}
	return k, nil
}

// UpdateAPIKey changes the name and limits of an unrevoked key. A zero userID
// lets admins update any key.
func (d *DB) UpdateAPIKey(ctx context.Context, id, userID int64, name string, rpmLimit int, monthlyTokenLimit int64) (*APIKey, error) {
	q := `UPDATE api_keys SET name = ?, rpm_limit = ?, monthly_token_limit = ? WHERE id = ? AND revoked_at IS NULL`
	args := []any{name, rpmLimit, monthlyTokenLimit, id}
	if userID > 0 {
		q += ` AND user_id = ?`
		args = append(args, userID)
	}
	res, err := d.ExecContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: update api key: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return d.APIKeyByID(ctx, id, userID)
}

// RevokeAPIKey marks a key revoked. A zero userID lets admins revoke any key.
func (d *DB) RevokeAPIKey(ctx context.Context, id, userID int64) error {
	now := d.now().UTC()
	q := `UPDATE api_keys SET enabled = 0, revoked_at = ? WHERE id = ? AND revoked_at IS NULL`
	args := []any{formatTime(now), id}
	if userID > 0 {
		q += ` AND user_id = ?`
		args = append(args, userID)
	}
	res, err := d.ExecContext(ctx, q, args...)
	if err != nil {
		return fmt.Errorf("store: revoke api key: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// APIKeyByHash resolves an active key and its active owner.
func (d *DB) APIKeyByHash(ctx context.Context, hash string) (*APIKey, *User, error) {
	row := d.QueryRowContext(ctx,
		`SELECT k.id, k.user_id, k.name, k.prefix, k.key_hash, k.rpm_limit, k.monthly_token_limit, k.enabled, k.last_used_at, k.created_at, k.revoked_at,
		        u.id, u.email, u.name, u.password_hash, u.role, u.status, u.monthly_token_quota, u.created_at, u.updated_at
		 FROM api_keys k JOIN users u ON u.id = k.user_id
		 WHERE k.key_hash = ? AND k.enabled = 1 AND k.revoked_at IS NULL`, hash)
	var k APIKey
	var u User
	var enabled int
	var lastUsed, kCreated, revoked sql.NullString
	var uCreated, uUpdated string
	err := row.Scan(&k.ID, &k.UserID, &k.Name, &k.Prefix, &k.KeyHash, &k.RPMLimit, &k.MonthlyTokenLimit, &enabled, &lastUsed, &kCreated, &revoked,
		&u.ID, &u.Email, &u.Name, &u.PasswordHash, &u.Role, &u.Status, &u.MonthlyTokenQuota, &uCreated, &uUpdated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("store: api key lookup: %w", err)
	}
	if u.Status != "active" {
		return nil, nil, ErrNotFound
	}
	k.Enabled = enabled != 0
	k.LastUsedAt = nullTimePtr(lastUsed)
	k.RevokedAt = nullTimePtr(revoked)
	k.CreatedAt = parseTime(kCreated.String)
	u.CreatedAt = parseTime(uCreated)
	u.UpdatedAt = parseTime(uUpdated)
	return &k, &u, nil
}

// TouchAPIKey updates the last-used timestamp of a key.
func (d *DB) TouchAPIKey(ctx context.Context, id int64) {
	_, _ = d.ExecContext(ctx, `UPDATE api_keys SET last_used_at = ? WHERE id = ?`, formatTime(d.now()), id)
}

// SetUserEmail updates a user's email address (caller normalizes it).
func (d *DB) SetUserEmail(ctx context.Context, id int64, email string) error {
	res, err := d.ExecContext(ctx, `UPDATE users SET email = ?, updated_at = ? WHERE id = ?`, email, formatTime(d.now().UTC()), id)
	if err != nil {
		if isUniqueErr(err) {
			return ErrConflict
		}
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
