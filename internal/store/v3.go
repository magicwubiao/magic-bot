package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// migrationsV3 adds account-security, team-invite, billing-order and pricing
// tables on top of the v2 schema.
var migrationsV3 = []string{
	// Skills move from a globally unique name to per-owner unique names so two
	// accounts can keep skills with the same name without overwriting each
	// other. SQLite cannot drop a column constraint in place, so rebuild.
	`CREATE TABLE skills_v3 (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		owner_id INTEGER NOT NULL DEFAULT 0,
		name TEXT NOT NULL,
		description TEXT NOT NULL DEFAULT '',
		content TEXT NOT NULL DEFAULT '',
		enabled INTEGER NOT NULL DEFAULT 1,
		builtin INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		UNIQUE(owner_id, name)
	)`,
	`INSERT INTO skills_v3 (id, owner_id, name, description, content, enabled, builtin, created_at, updated_at)
	 SELECT id, owner_id, name, description, content, enabled, builtin, created_at, updated_at FROM skills`,
	`DROP TABLE skills`,
	`ALTER TABLE skills_v3 RENAME TO skills`,
	`ALTER TABLE users ADD COLUMN email_verified INTEGER NOT NULL DEFAULT 1`,
	`CREATE TABLE user_totp (
		user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
		secret TEXT NOT NULL,
		enabled INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`,
	`CREATE TABLE user_tokens (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		kind TEXT NOT NULL,
		token_hash TEXT NOT NULL UNIQUE,
		expires_at TEXT NOT NULL,
		used_at TEXT,
		created_at TEXT NOT NULL
	)`,
	`CREATE INDEX idx_user_tokens_user ON user_tokens(user_id, kind)`,
	`CREATE TABLE team_invites (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		team_id INTEGER NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
		email TEXT NOT NULL,
		role TEXT NOT NULL DEFAULT 'member',
		token_hash TEXT NOT NULL UNIQUE,
		expires_at TEXT NOT NULL,
		created_at TEXT NOT NULL,
		accepted_at TEXT
	)`,
	`CREATE INDEX idx_team_invites_team ON team_invites(team_id, id DESC)`,
	`CREATE TABLE billing_orders (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER NOT NULL,
		plan TEXT NOT NULL,
		amount_cents INTEGER NOT NULL DEFAULT 0,
		status TEXT NOT NULL DEFAULT 'pending',
		created_at TEXT NOT NULL,
		paid_at TEXT
	)`,
	`CREATE INDEX idx_billing_orders_user ON billing_orders(user_id, id DESC)`,
	`CREATE TABLE model_pricing (
		model TEXT PRIMARY KEY,
		prompt_per_million REAL NOT NULL DEFAULT 0,
		completion_per_million REAL NOT NULL DEFAULT 0,
		updated_at TEXT NOT NULL
	)`,
}

// --- TOTP -------------------------------------------------------------------

// TOTP holds a user's two-factor secret.
type TOTP struct {
	UserID  int64
	Secret  string
	Enabled bool
}

func (d *DB) TOTPByUser(ctx context.Context, userID int64) (*TOTP, error) {
	var t TOTP
	var enabled int
	err := d.QueryRowContext(ctx, `SELECT user_id, secret, enabled FROM user_totp WHERE user_id = ?`, userID).Scan(&t.UserID, &t.Secret, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	t.Enabled = enabled != 0
	return &t, nil
}

func (d *DB) SaveTOTP(ctx context.Context, userID int64, secret string, enabled bool) error {
	now := formatTime(d.now().UTC())
	_, err := d.ExecContext(ctx,
		`INSERT INTO user_totp (user_id, secret, enabled, created_at, updated_at) VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(user_id) DO UPDATE SET secret = excluded.secret, enabled = excluded.enabled, updated_at = excluded.updated_at`,
		userID, secret, boolInt(enabled), now, now)
	return err
}

func (d *DB) DeleteTOTP(ctx context.Context, userID int64) error {
	_, err := d.ExecContext(ctx, `DELETE FROM user_totp WHERE user_id = ?`, userID)
	return err
}

// --- One-time user tokens (email verification / password reset) -------------

const (
	TokenEmailVerify   = "email_verify"
	TokenPasswordReset = "password_reset"
)

func (d *DB) CreateUserToken(ctx context.Context, userID int64, kind, tokenHash string, expiresAt time.Time) error {
	now := formatTime(d.now().UTC())
	_, err := d.ExecContext(ctx,
		`INSERT INTO user_tokens (user_id, kind, token_hash, expires_at, created_at) VALUES (?, ?, ?, ?, ?)`,
		userID, kind, tokenHash, formatTime(expiresAt), now)
	return err
}

// ConsumeUserToken marks a valid unexpired token as used and returns its user.
func (d *DB) ConsumeUserToken(ctx context.Context, kind, tokenHash string) (int64, error) {
	now := formatTime(d.now().UTC())
	var id, userID int64
	var expires string
	err := d.QueryRowContext(ctx, `SELECT id, user_id, expires_at FROM user_tokens WHERE token_hash = ? AND kind = ? AND used_at IS NULL`, tokenHash, kind).Scan(&id, &userID, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	if parseTime(expires).Before(d.now().UTC()) {
		return 0, ErrNotFound
	}
	res, err := d.ExecContext(ctx, `UPDATE user_tokens SET used_at = ? WHERE id = ? AND used_at IS NULL`, now, id)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, ErrNotFound
	}
	return userID, nil
}

func (d *DB) SetEmailVerified(ctx context.Context, userID int64) error {
	_, err := d.ExecContext(ctx, `UPDATE users SET email_verified = 1 WHERE id = ?`, userID)
	return err
}

func (d *DB) SetEmailUnverified(ctx context.Context, userID int64) error {
	_, err := d.ExecContext(ctx, `UPDATE users SET email_verified = 0 WHERE id = ?`, userID)
	return err
}

func (d *DB) EmailVerified(ctx context.Context, userID int64) (bool, error) {
	var v int
	err := d.QueryRowContext(ctx, `SELECT email_verified FROM users WHERE id = ?`, userID).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, err
	}
	return v != 0, nil
}

// --- Login sessions ---------------------------------------------------------

// AuthSessionInfo describes one browser login session without exposing the
// raw token hash beyond a short fingerprint.
type AuthSessionInfo struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
	Current   bool      `json:"current"`
}

func (d *DB) ListAuthSessions(ctx context.Context, userID int64, currentHash string, now time.Time) ([]AuthSessionInfo, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT token_hash, created_at, expires_at FROM auth_sessions WHERE user_id = ? AND expires_at > ? ORDER BY created_at DESC`,
		userID, formatTime(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuthSessionInfo{}
	for rows.Next() {
		var hash, created, expires string
		if err := rows.Scan(&hash, &created, &expires); err != nil {
			return nil, err
		}
		id := hash
		if len(id) > 12 {
			id = id[:12]
		}
		out = append(out, AuthSessionInfo{
			ID: id, CreatedAt: parseTime(created), ExpiresAt: parseTime(expires),
			Current: currentHash != "" && hash == currentHash,
		})
	}
	return out, rows.Err()
}

// DeleteAuthSessionByPrefix revokes a session identified by its short id.
func (d *DB) DeleteAuthSessionByPrefix(ctx context.Context, userID int64, prefix string) error {
	prefix = strings.TrimSpace(prefix)
	if len(prefix) < 6 {
		return ErrNotFound
	}
	res, err := d.ExecContext(ctx, `DELETE FROM auth_sessions WHERE user_id = ? AND token_hash LIKE ?`, userID, prefix+"%")
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteOtherAuthSessions keeps keepHash (current session) and removes the rest.
func (d *DB) DeleteOtherAuthSessions(ctx context.Context, userID int64, keepHash string) error {
	_, err := d.ExecContext(ctx, `DELETE FROM auth_sessions WHERE user_id = ? AND token_hash != ?`, userID, keepHash)
	return err
}

// DeleteUserAuthSessions removes every browser session of a user.
func (d *DB) DeleteUserAuthSessions(ctx context.Context, userID int64) error {
	_, err := d.ExecContext(ctx, `DELETE FROM auth_sessions WHERE user_id = ?`, userID)
	return err
}

// --- Team invites -----------------------------------------------------------

// TeamInvite is a pending invitation to join a team.
type TeamInvite struct {
	ID         int64      `json:"id"`
	TeamID     int64      `json:"team_id"`
	Email      string     `json:"email"`
	Role       string     `json:"role"`
	TokenHash  string     `json:"-"`
	ExpiresAt  time.Time  `json:"expires_at"`
	CreatedAt  time.Time  `json:"created_at"`
	AcceptedAt *time.Time `json:"accepted_at,omitempty"`
}

func (d *DB) CreateTeamInvite(ctx context.Context, inv *TeamInvite) error {
	now := d.now().UTC()
	res, err := d.ExecContext(ctx,
		`INSERT INTO team_invites (team_id, email, role, token_hash, expires_at, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		inv.TeamID, inv.Email, inv.Role, inv.TokenHash, formatTime(inv.ExpiresAt), formatTime(now))
	if err != nil {
		if isUniqueErr(err) {
			return ErrConflict
		}
		return err
	}
	inv.ID, _ = res.LastInsertId()
	inv.CreatedAt = now
	return nil
}

func (d *DB) ListTeamInvites(ctx context.Context, teamID int64) ([]TeamInvite, error) {
	rows, err := d.QueryContext(ctx, `SELECT id, team_id, email, role, token_hash, expires_at, created_at, accepted_at FROM team_invites WHERE team_id = ? ORDER BY id DESC`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TeamInvite{}
	for rows.Next() {
		var inv TeamInvite
		var expires, created string
		var accepted sql.NullString
		if err := rows.Scan(&inv.ID, &inv.TeamID, &inv.Email, &inv.Role, &inv.TokenHash, &expires, &created, &accepted); err != nil {
			return nil, err
		}
		inv.ExpiresAt, inv.CreatedAt = parseTime(expires), parseTime(created)
		if accepted.Valid && accepted.String != "" {
			t := parseTime(accepted.String)
			inv.AcceptedAt = &t
		}
		out = append(out, inv)
	}
	return out, rows.Err()
}

func (d *DB) DeleteTeamInvite(ctx context.Context, teamID, id int64) error {
	res, err := d.ExecContext(ctx, `DELETE FROM team_invites WHERE id = ? AND team_id = ?`, id, teamID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// TeamInviteByToken returns a pending, unexpired invite without consuming it.
func (d *DB) TeamInviteByToken(ctx context.Context, tokenHash string) (*TeamInvite, error) {
	var inv TeamInvite
	var expires, created string
	err := d.QueryRowContext(ctx,
		`SELECT id, team_id, email, role, token_hash, expires_at, created_at FROM team_invites WHERE token_hash = ? AND accepted_at IS NULL`, tokenHash).
		Scan(&inv.ID, &inv.TeamID, &inv.Email, &inv.Role, &inv.TokenHash, &expires, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	inv.ExpiresAt, inv.CreatedAt = parseTime(expires), parseTime(created)
	if inv.ExpiresAt.Before(d.now().UTC()) {
		return nil, ErrNotFound
	}
	return &inv, nil
}

// AcceptTeamInvite consumes a valid invite token and returns the invite.
func (d *DB) AcceptTeamInvite(ctx context.Context, tokenHash string) (*TeamInvite, error) {
	var inv TeamInvite
	var expires, created string
	err := d.QueryRowContext(ctx,
		`SELECT id, team_id, email, role, token_hash, expires_at, created_at FROM team_invites WHERE token_hash = ? AND accepted_at IS NULL`, tokenHash).
		Scan(&inv.ID, &inv.TeamID, &inv.Email, &inv.Role, &inv.TokenHash, &expires, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	now := d.now().UTC()
	inv.ExpiresAt, inv.CreatedAt = parseTime(expires), parseTime(created)
	if inv.ExpiresAt.Before(now) {
		return nil, ErrNotFound
	}
	if _, err := d.ExecContext(ctx, `UPDATE team_invites SET accepted_at = ? WHERE id = ? AND accepted_at IS NULL`, formatTime(now), inv.ID); err != nil {
		return nil, err
	}
	inv.AcceptedAt = &now
	return &inv, nil
}

func (d *DB) SetTeamMemberRole(ctx context.Context, teamID, userID int64, role string) error {
	_, err := d.ExecContext(ctx, `UPDATE team_members SET role = ? WHERE team_id = ? AND user_id = ?`, role, teamID, userID)
	return err
}

// --- Billing orders ---------------------------------------------------------

// BillingOrder is a plan purchase awaiting payment confirmation.
type BillingOrder struct {
	ID          int64      `json:"id"`
	UserID      int64      `json:"user_id"`
	Plan        string     `json:"plan"`
	AmountCents int64      `json:"amount_cents"`
	Status      string     `json:"status"` // pending, paid, cancelled
	CreatedAt   time.Time  `json:"created_at"`
	PaidAt      *time.Time `json:"paid_at,omitempty"`
}

func (d *DB) CreateBillingOrder(ctx context.Context, o *BillingOrder) error {
	now := d.now().UTC()
	res, err := d.ExecContext(ctx,
		`INSERT INTO billing_orders (user_id, plan, amount_cents, status, created_at) VALUES (?, ?, ?, 'pending', ?)`,
		o.UserID, o.Plan, o.AmountCents, formatTime(now))
	if err != nil {
		return err
	}
	o.ID, _ = res.LastInsertId()
	o.Status, o.CreatedAt = "pending", now
	return nil
}

func (d *DB) BillingOrderByID(ctx context.Context, id int64) (*BillingOrder, error) {
	var o BillingOrder
	var created string
	var paid sql.NullString
	err := d.QueryRowContext(ctx, `SELECT id, user_id, plan, amount_cents, status, created_at, paid_at FROM billing_orders WHERE id = ?`, id).
		Scan(&o.ID, &o.UserID, &o.Plan, &o.AmountCents, &o.Status, &created, &paid)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	o.CreatedAt = parseTime(created)
	if paid.Valid && paid.String != "" {
		t := parseTime(paid.String)
		o.PaidAt = &t
	}
	return &o, nil
}

func (d *DB) ListBillingOrders(ctx context.Context, userID int64, limit int) ([]BillingOrder, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT id, user_id, plan, amount_cents, status, created_at, paid_at FROM billing_orders`
	var args []any
	if userID > 0 {
		q += ` WHERE user_id = ?`
		args = append(args, userID)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BillingOrder{}
	for rows.Next() {
		var o BillingOrder
		var created string
		var paid sql.NullString
		if err := rows.Scan(&o.ID, &o.UserID, &o.Plan, &o.AmountCents, &o.Status, &created, &paid); err != nil {
			return nil, err
		}
		o.CreatedAt = parseTime(created)
		if paid.Valid && paid.String != "" {
			t := parseTime(paid.String)
			o.PaidAt = &t
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// MarkBillingOrderPaid transitions a pending order to paid. It returns
// ErrConflict when the order is not pending.
func (d *DB) MarkBillingOrderPaid(ctx context.Context, id int64) error {
	now := formatTime(d.now().UTC())
	res, err := d.ExecContext(ctx, `UPDATE billing_orders SET status = 'paid', paid_at = ? WHERE id = ? AND status = 'pending'`, now, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrConflict
	}
	return nil
}

func (d *DB) CancelBillingOrder(ctx context.Context, id, userID int64) error {
	q := `UPDATE billing_orders SET status = 'cancelled' WHERE id = ? AND status = 'pending'`
	args := []any{id}
	if userID > 0 {
		q += ` AND user_id = ?`
		args = append(args, userID)
	}
	res, err := d.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrConflict
	}
	return nil
}

// --- Model pricing overrides ------------------------------------------------

// PricingEntry is a model price row stored in the database.
type PricingEntry struct {
	Model      string  `json:"model"`
	Prompt     float64 `json:"prompt_per_million"`
	Completion float64 `json:"completion_per_million"`
}

func (d *DB) ListPricing(ctx context.Context) ([]PricingEntry, error) {
	rows, err := d.QueryContext(ctx, `SELECT model, prompt_per_million, completion_per_million FROM model_pricing ORDER BY model`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PricingEntry{}
	for rows.Next() {
		var p PricingEntry
		if err := rows.Scan(&p.Model, &p.Prompt, &p.Completion); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// PricingByModel returns one stored price override.
func (d *DB) PricingByModel(ctx context.Context, model string) (*PricingEntry, error) {
	var p PricingEntry
	err := d.QueryRowContext(ctx, `SELECT model, prompt_per_million, completion_per_million FROM model_pricing WHERE model = ?`, model).
		Scan(&p.Model, &p.Prompt, &p.Completion)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (d *DB) UpsertPricing(ctx context.Context, p PricingEntry) error {
	_, err := d.ExecContext(ctx,
		`INSERT INTO model_pricing (model, prompt_per_million, completion_per_million, updated_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT(model) DO UPDATE SET prompt_per_million = excluded.prompt_per_million, completion_per_million = excluded.completion_per_million, updated_at = excluded.updated_at`,
		strings.TrimSpace(p.Model), p.Prompt, p.Completion, formatTime(d.now().UTC()))
	return err
}

func (d *DB) DeletePricing(ctx context.Context, model string) error {
	_, err := d.ExecContext(ctx, `DELETE FROM model_pricing WHERE model = ?`, model)
	return err
}

// --- Template updates -------------------------------------------------------

// UpdateTemplate persists editable template fields.
func (d *DB) UpdateTemplate(ctx context.Context, t *BotTemplate) error {
	_, err := d.ExecContext(ctx,
		`UPDATE bot_templates SET name = ?, description = ?, category = ?, prompt = ?, spec = ?, public = ? WHERE id = ?`,
		t.Name, t.Description, t.Category, t.Prompt, t.Spec, boolInt(t.Public), t.ID)
	return err
}

// DynamicBotByName returns one dynamically provisioned bot record.
func (d *DB) DynamicBotByName(ctx context.Context, name string) (*DynamicBot, error) {
	var b DynamicBot
	err := d.QueryRowContext(ctx, `SELECT name, owner_id, spec FROM dynamic_bots WHERE name = ?`, name).Scan(&b.Name, &b.OwnerID, &b.Spec)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: dynamic bot: %w", err)
	}
	return &b, nil
}

// --- Owner-aware skill / routine helpers ------------------------------------

// SkillByNameFor returns a skill readable by ownerID: system (owner 0) or own.
func (d *DB) SkillByNameFor(ctx context.Context, name string, ownerID int64) (*Skill, error) {
	s, err := scanSkill(d.QueryRowContext(ctx,
		`SELECT `+skillColumns+` FROM skills WHERE name = ? AND (owner_id = 0 OR owner_id = ?)
		 ORDER BY CASE WHEN owner_id = ? THEN 0 ELSE 1 END, id LIMIT 1`, name, ownerID, ownerID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: skill by name: %w", err)
	}
	return s, nil
}

// SkillByNameOwned returns the skill with name owned strictly by ownerID.
func (d *DB) SkillByNameOwned(ctx context.Context, name string, ownerID int64) (*Skill, error) {
	s, err := scanSkill(d.QueryRowContext(ctx,
		`SELECT `+skillColumns+` FROM skills WHERE name = ? AND owner_id = ?`, name, ownerID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: skill by name: %w", err)
	}
	return s, nil
}

// ListRoutinesByOwnerBot lists routines owned by ownerID for a bot.
func (d *DB) ListRoutinesByOwnerBot(ctx context.Context, ownerID int64, bot string) ([]Routine, error) {
	rows, err := d.QueryContext(ctx, `SELECT `+routineColumns+` FROM routines WHERE owner_id = ? AND bot = ? ORDER BY created_at`, ownerID, bot)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Routine{}
	for rows.Next() {
		r, err := scanRoutine(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}
