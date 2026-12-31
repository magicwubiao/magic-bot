package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Approval is a pending human-in-the-loop tool approval request. Requester is
// a platform-prefixed identity (e.g. "user:12", "telegram:345") used for
// ownership checks; UserID is kept for account-linked requests and reporting.
type Approval struct {
	ID          string     `json:"id"`
	UserID      int64      `json:"user_id"`
	Requester   string     `json:"requester,omitempty"`
	Bot         string     `json:"bot"`
	Platform    string     `json:"platform"`
	ChannelID   string     `json:"channel_id"`
	ConvID      string     `json:"conv_id"`
	Tool        string     `json:"tool"`
	Args        string     `json:"args"`
	Status      string     `json:"status"` // pending, approved, rejected, expired
	Reason      string     `json:"reason,omitempty"`
	ResolvedBy  string     `json:"resolved_by,omitempty"`
	RequestedAt time.Time  `json:"requested_at"`
	ResolvedAt  *time.Time `json:"resolved_at,omitempty"`
}

func (d *DB) CreateApproval(ctx context.Context, a *Approval) error {
	_, err := d.ExecContext(ctx,
		`INSERT INTO approvals (id, user_id, requester, bot, platform, channel_id, conv_id, tool, args, status, requested_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?)`,
		a.ID, a.UserID, a.Requester, a.Bot, a.Platform, a.ChannelID, a.ConvID, a.Tool, a.Args, formatTime(a.RequestedAt))
	if err != nil {
		return fmt.Errorf("store: create approval: %w", err)
	}
	return nil
}

const approvalColumns = `id, user_id, requester, bot, platform, channel_id, conv_id, tool, args, status, reason, resolved_by, requested_at, resolved_at`

func scanApproval(row rowScanner) (*Approval, error) {
	var a Approval
	var req string
	var resolved sql.NullString
	if err := row.Scan(&a.ID, &a.UserID, &a.Requester, &a.Bot, &a.Platform, &a.ChannelID, &a.ConvID, &a.Tool, &a.Args, &a.Status, &a.Reason, &a.ResolvedBy, &req, &resolved); err != nil {
		return nil, err
	}
	a.RequestedAt = parseTime(req)
	if resolved.Valid && resolved.String != "" {
		t := parseTime(resolved.String)
		a.ResolvedAt = &t
	}
	return &a, nil
}

func (d *DB) ApprovalByID(ctx context.Context, id string) (*Approval, error) {
	a, err := scanApproval(d.QueryRowContext(ctx, `SELECT `+approvalColumns+` FROM approvals WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: approval by id: %w", err)
	}
	return a, nil
}

func (d *DB) ListApprovals(ctx context.Context, status string, limit int) ([]Approval, error) {
	return d.ListApprovalsFor(ctx, "", status, limit)
}

// ListApprovalsFor lists approvals, optionally restricted to one requester
// identity (empty means all requesters).
func (d *DB) ListApprovalsFor(ctx context.Context, requester, status string, limit int) ([]Approval, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT ` + approvalColumns + ` FROM approvals`
	var conds []string
	var args []any
	if status != "" {
		conds = append(conds, `status = ?`)
		args = append(args, status)
	}
	if requester != "" {
		conds = append(conds, `requester = ?`)
		args = append(args, requester)
	}
	if len(conds) > 0 {
		q += ` WHERE ` + strings.Join(conds, ` AND `)
	}
	q += ` ORDER BY requested_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Approval{}
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

// ResolveApproval transitions a pending approval to approved/rejected. It
// returns ErrConflict when the request is no longer pending.
func (d *DB) ResolveApproval(ctx context.Context, id, status, by, reason string) (*Approval, error) {
	now := d.now().UTC()
	res, err := d.ExecContext(ctx,
		`UPDATE approvals SET status = ?, resolved_by = ?, reason = ?, resolved_at = ? WHERE id = ? AND status = 'pending'`,
		status, by, reason, formatTime(now), id)
	if err != nil {
		return nil, fmt.Errorf("store: resolve approval: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrConflict
	}
	return d.ApprovalByID(ctx, id)
}

// Skill is a reusable instruction package injected into a bot's prompt.
type Skill struct {
	ID          int64     `json:"id"`
	OwnerID     int64     `json:"owner_id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Content     string    `json:"content"`
	Enabled     bool      `json:"enabled"`
	Builtin     bool      `json:"builtin"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

const skillColumns = `id, owner_id, name, description, content, enabled, builtin, created_at, updated_at`

func scanSkill(row rowScanner) (*Skill, error) {
	var s Skill
	var enabled, builtin int
	var created, updated string
	if err := row.Scan(&s.ID, &s.OwnerID, &s.Name, &s.Description, &s.Content, &enabled, &builtin, &created, &updated); err != nil {
		return nil, err
	}
	s.Enabled = enabled != 0
	s.Builtin = builtin != 0
	s.CreatedAt = parseTime(created)
	s.UpdatedAt = parseTime(updated)
	return &s, nil
}

func (d *DB) CreateSkill(ctx context.Context, s *Skill) (*Skill, error) {
	now := d.now().UTC()
	enabled := 1
	if !s.Enabled {
		enabled = 0
	}
	res, err := d.ExecContext(ctx,
		`INSERT INTO skills (owner_id, name, description, content, enabled, builtin, created_at, updated_at) VALUES (?, ?, ?, ?, ?, 0, ?, ?)`,
		s.OwnerID, s.Name, s.Description, s.Content, enabled, formatTime(now), formatTime(now))
	if err != nil {
		if isUniqueErr(err) {
			return nil, ErrConflict
		}
		return nil, fmt.Errorf("store: create skill: %w", err)
	}
	id, _ := res.LastInsertId()
	s.ID, s.CreatedAt, s.UpdatedAt = id, now, now
	return s, nil
}

func (d *DB) UpdateSkill(ctx context.Context, s *Skill) error {
	s.UpdatedAt = d.now().UTC()
	enabled := 0
	if s.Enabled {
		enabled = 1
	}
	res, err := d.ExecContext(ctx,
		`UPDATE skills SET name = COALESCE(NULLIF(?, ''), name), description = ?, content = ?, enabled = ?, updated_at = ? WHERE id = ?`,
		s.Name, s.Description, s.Content, enabled, formatTime(s.UpdatedAt), s.ID)
	if err != nil {
		if isUniqueErr(err) {
			return ErrConflict
		}
		return fmt.Errorf("store: update skill: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (d *DB) SkillByName(ctx context.Context, name string) (*Skill, error) {
	// Names are unique per owner; shared/system skills (owner 0) win when both
	// a system and a personal skill share a name.
	s, err := scanSkill(d.QueryRowContext(ctx, `SELECT `+skillColumns+` FROM skills WHERE name = ? ORDER BY CASE WHEN owner_id = 0 THEN 0 ELSE 1 END, id LIMIT 1`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: skill by name: %w", err)
	}
	return s, nil
}

func (d *DB) ListSkills(ctx context.Context, ownerID int64, all bool) ([]Skill, error) {
	q := `SELECT ` + skillColumns + ` FROM skills`
	var args []any
	if !all {
		q += ` WHERE owner_id = 0 OR owner_id = ?`
		args = append(args, ownerID)
	}
	q += ` ORDER BY name`
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Skill{}
	for rows.Next() {
		s, err := scanSkill(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	return out, rows.Err()
}

func (d *DB) DeleteSkill(ctx context.Context, id int64) error {
	res, err := d.ExecContext(ctx, `DELETE FROM skills WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: delete skill: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Routine is a scheduled or event-triggered bot task.
type Routine struct {
	ID        string     `json:"id"`
	OwnerID   int64      `json:"owner_id"`
	Bot       string     `json:"bot"`
	Name      string     `json:"name"`
	Prompt    string     `json:"prompt"`
	Cron      string     `json:"cron,omitempty"`
	Event     string     `json:"event,omitempty"`
	Platform  string     `json:"platform,omitempty"`
	ChannelID string     `json:"channel_id,omitempty"`
	Enabled   bool       `json:"enabled"`
	DryRun    bool       `json:"dry_run"`
	LastRunAt *time.Time `json:"last_run_at,omitempty"`
	NextRunAt *time.Time `json:"next_run_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// RoutineRun is one execution record of a routine.
type RoutineRun struct {
	ID          int64     `json:"id"`
	RoutineID   string    `json:"routine_id"`
	TriggeredBy string    `json:"triggered_by"`
	IdemKey     string    `json:"idem_key,omitempty"`
	Status      string    `json:"status"`
	Output      string    `json:"output,omitempty"`
	Error       string    `json:"error,omitempty"`
	StartedAt   time.Time `json:"started_at"`
	FinishedAt  time.Time `json:"finished_at"`
	DurationMs  int64     `json:"duration_ms"`
}

const routineColumns = `id, owner_id, bot, name, prompt, cron, event, platform, channel_id, enabled, dry_run, last_run_at, next_run_at, created_at, updated_at`

func scanRoutine(row rowScanner) (*Routine, error) {
	var r Routine
	var enabled, dry int
	var last, next sql.NullString
	var created, updated string
	if err := row.Scan(&r.ID, &r.OwnerID, &r.Bot, &r.Name, &r.Prompt, &r.Cron, &r.Event, &r.Platform, &r.ChannelID, &enabled, &dry, &last, &next, &created, &updated); err != nil {
		return nil, err
	}
	r.Enabled = enabled != 0
	r.DryRun = dry != 0
	if last.Valid && last.String != "" {
		t := parseTime(last.String)
		r.LastRunAt = &t
	}
	if next.Valid && next.String != "" {
		t := parseTime(next.String)
		r.NextRunAt = &t
	}
	r.CreatedAt = parseTime(created)
	r.UpdatedAt = parseTime(updated)
	return &r, nil
}

func (d *DB) CreateRoutine(ctx context.Context, r *Routine) error {
	now := d.now().UTC()
	r.CreatedAt, r.UpdatedAt = now, now
	_, err := d.ExecContext(ctx,
		`INSERT INTO routines (id, owner_id, bot, name, prompt, cron, event, platform, channel_id, enabled, dry_run, next_run_at, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.OwnerID, r.Bot, r.Name, r.Prompt, r.Cron, r.Event, r.Platform, r.ChannelID, boolInt(r.Enabled), boolInt(r.DryRun), timePtr(r.NextRunAt), formatTime(now), formatTime(now))
	if err != nil {
		return fmt.Errorf("store: create routine: %w", err)
	}
	return nil
}

func (d *DB) UpdateRoutine(ctx context.Context, r *Routine) error {
	r.UpdatedAt = d.now().UTC()
	res, err := d.ExecContext(ctx,
		`UPDATE routines SET bot = ?, name = ?, prompt = ?, cron = ?, event = ?, platform = ?, channel_id = ?, enabled = ?, dry_run = ?, last_run_at = ?, next_run_at = ?, updated_at = ? WHERE id = ?`,
		r.Bot, r.Name, r.Prompt, r.Cron, r.Event, r.Platform, r.ChannelID, boolInt(r.Enabled), boolInt(r.DryRun), timePtr(r.LastRunAt), timePtr(r.NextRunAt), formatTime(r.UpdatedAt), r.ID)
	if err != nil {
		return fmt.Errorf("store: update routine: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (d *DB) RoutineByID(ctx context.Context, id string) (*Routine, error) {
	r, err := scanRoutine(d.QueryRowContext(ctx, `SELECT `+routineColumns+` FROM routines WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: routine by id: %w", err)
	}
	return r, nil
}

func (d *DB) ListRoutines(ctx context.Context, ownerID int64, all bool) ([]Routine, error) {
	q := `SELECT ` + routineColumns + ` FROM routines`
	var args []any
	if !all && ownerID > 0 {
		q += ` WHERE owner_id = ?`
		args = append(args, ownerID)
	}
	q += ` ORDER BY created_at`
	rows, err := d.QueryContext(ctx, q, args...)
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

func (d *DB) DeleteRoutine(ctx context.Context, id string) error {
	res, err := d.ExecContext(ctx, `DELETE FROM routines WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: delete routine: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// AddRoutineRun records one execution. A non-empty IdemKey is deduplicated per
// routine; duplicates return ErrConflict.
func (d *DB) AddRoutineRun(ctx context.Context, run *RoutineRun) error {
	res, err := d.ExecContext(ctx,
		`INSERT INTO routine_runs (routine_id, triggered_by, idem_key, status, output, error, started_at, finished_at, duration_ms)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		run.RoutineID, run.TriggeredBy, run.IdemKey, run.Status, run.Output, run.Error, formatTime(run.StartedAt), formatTime(run.FinishedAt), run.DurationMs)
	if err != nil {
		if isUniqueErr(err) {
			return ErrConflict
		}
		return fmt.Errorf("store: add routine run: %w", err)
	}
	if id, err := res.LastInsertId(); err == nil {
		run.ID = id
	}
	if run.TriggeredBy == "event" || run.TriggeredBy == "cron" {
		_, _ = d.ExecContext(ctx, `UPDATE routines SET last_run_at = ? WHERE id = ?`, formatTime(run.StartedAt), run.RoutineID)
	}
	return nil
}

func (d *DB) ListRoutineRuns(ctx context.Context, routineID string, limit int) ([]RoutineRun, error) {
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	rows, err := d.QueryContext(ctx,
		`SELECT id, routine_id, triggered_by, idem_key, status, output, error, started_at, finished_at, duration_ms
		 FROM routine_runs WHERE routine_id = ? ORDER BY id DESC LIMIT ?`, routineID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RoutineRun{}
	for rows.Next() {
		var r RoutineRun
		var started, finished string
		if err := rows.Scan(&r.ID, &r.RoutineID, &r.TriggeredBy, &r.IdemKey, &r.Status, &r.Output, &r.Error, &started, &finished, &r.DurationMs); err != nil {
			return nil, err
		}
		r.StartedAt, r.FinishedAt = parseTime(started), parseTime(finished)
		out = append(out, r)
	}
	return out, rows.Err()
}

// OAuthAccount is a stored connector authorization.
type OAuthAccount struct {
	ID        int64      `json:"id"`
	UserID    int64      `json:"user_id"`
	Provider  string     `json:"provider"`
	Account   string     `json:"account"`
	Token     string     `json:"-"` // AES-GCM encrypted JSON, never exposed
	Scopes    string     `json:"scopes,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

func (d *DB) UpsertOAuthAccount(ctx context.Context, a *OAuthAccount) error {
	now := d.now().UTC()
	_, err := d.ExecContext(ctx,
		`INSERT INTO oauth_accounts (user_id, provider, account, token, scopes, expires_at, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(user_id, provider, account) DO UPDATE SET token = excluded.token, scopes = excluded.scopes, expires_at = excluded.expires_at, updated_at = excluded.updated_at`,
		a.UserID, a.Provider, a.Account, a.Token, a.Scopes, timePtr(a.ExpiresAt), formatTime(now), formatTime(now))
	if err != nil {
		return fmt.Errorf("store: upsert oauth account: %w", err)
	}
	return nil
}

const oauthColumns = `id, user_id, provider, account, token, scopes, expires_at, created_at, updated_at`

func scanOAuth(row rowScanner) (*OAuthAccount, error) {
	var a OAuthAccount
	var exp sql.NullString
	var created, updated string
	if err := row.Scan(&a.ID, &a.UserID, &a.Provider, &a.Account, &a.Token, &a.Scopes, &exp, &created, &updated); err != nil {
		return nil, err
	}
	if exp.Valid && exp.String != "" {
		t := parseTime(exp.String)
		a.ExpiresAt = &t
	}
	a.CreatedAt, a.UpdatedAt = parseTime(created), parseTime(updated)
	return &a, nil
}

// FindOAuthAccount returns the connector token for provider. When account is
// empty the user's first connected account is used; userID 0 selects the first
// connected account across users (single-operator bots).
func (d *DB) FindOAuthAccount(ctx context.Context, userID int64, provider, account string) (*OAuthAccount, error) {
	var row *sql.Row
	switch {
	case account != "" && userID > 0:
		row = d.QueryRowContext(ctx, `SELECT `+oauthColumns+` FROM oauth_accounts WHERE user_id = ? AND provider = ? AND account = ?`, userID, provider, account)
	case account != "":
		row = d.QueryRowContext(ctx, `SELECT `+oauthColumns+` FROM oauth_accounts WHERE provider = ? AND account = ? ORDER BY id LIMIT 1`, provider, account)
	case userID > 0:
		row = d.QueryRowContext(ctx, `SELECT `+oauthColumns+` FROM oauth_accounts WHERE user_id = ? AND provider = ? ORDER BY id LIMIT 1`, userID, provider)
	default:
		row = d.QueryRowContext(ctx, `SELECT `+oauthColumns+` FROM oauth_accounts WHERE provider = ? ORDER BY id LIMIT 1`, provider)
	}
	a, err := scanOAuth(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: find oauth account: %w", err)
	}
	return a, nil
}

func (d *DB) ListOAuthAccounts(ctx context.Context, userID int64, provider string) ([]OAuthAccount, error) {
	q := `SELECT ` + oauthColumns + ` FROM oauth_accounts`
	var cond []string
	var args []any
	if userID > 0 {
		cond = append(cond, `user_id = ?`)
		args = append(args, userID)
	}
	if provider != "" {
		cond = append(cond, `provider = ?`)
		args = append(args, provider)
	}
	if len(cond) > 0 {
		q += ` WHERE ` + strings.Join(cond, ` AND `)
	}
	q += ` ORDER BY provider, account`
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OAuthAccount{}
	for rows.Next() {
		a, err := scanOAuth(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

func (d *DB) DeleteOAuthAccount(ctx context.Context, id int64) error {
	res, err := d.ExecContext(ctx, `DELETE FROM oauth_accounts WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: delete oauth account: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// BotTemplate is a shareable bot preset.
type BotTemplate struct {
	ID          int64     `json:"id"`
	OwnerID     int64     `json:"owner_id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Category    string    `json:"category"`
	Prompt      string    `json:"prompt"`
	Spec        string    `json:"spec"` // JSON config (tools, skills, model, mcp_servers...)
	Author      string    `json:"author"`
	Public      bool      `json:"public"`
	Installs    int64     `json:"installs"`
	CreatedAt   time.Time `json:"created_at"`
}

const templateColumns = `id, owner_id, name, description, category, prompt, spec, author, public, installs, created_at`

func scanTemplate(row rowScanner) (*BotTemplate, error) {
	var t BotTemplate
	var public int
	var created string
	if err := row.Scan(&t.ID, &t.OwnerID, &t.Name, &t.Description, &t.Category, &t.Prompt, &t.Spec, &t.Author, &public, &t.Installs, &created); err != nil {
		return nil, err
	}
	t.Public = public != 0
	t.CreatedAt = parseTime(created)
	return &t, nil
}

func (d *DB) CreateTemplate(ctx context.Context, t *BotTemplate) (*BotTemplate, error) {
	now := d.now().UTC()
	res, err := d.ExecContext(ctx,
		`INSERT INTO bot_templates (owner_id, name, description, category, prompt, spec, author, public, installs, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?)`,
		t.OwnerID, t.Name, t.Description, t.Category, t.Prompt, t.Spec, t.Author, boolInt(t.Public), formatTime(now))
	if err != nil {
		if isUniqueErr(err) {
			return nil, ErrConflict
		}
		return nil, fmt.Errorf("store: create template: %w", err)
	}
	t.ID, _ = res.LastInsertId()
	t.CreatedAt = now
	return t, nil
}

func (d *DB) TemplateByID(ctx context.Context, id int64) (*BotTemplate, error) {
	t, err := scanTemplate(d.QueryRowContext(ctx, `SELECT `+templateColumns+` FROM bot_templates WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: template by id: %w", err)
	}
	return t, nil
}

func (d *DB) ListTemplates(ctx context.Context, ownerID int64, all bool) ([]BotTemplate, error) {
	q := `SELECT ` + templateColumns + ` FROM bot_templates`
	var args []any
	if !all {
		q += ` WHERE public = 1 OR owner_id = ?`
		args = append(args, ownerID)
	}
	q += ` ORDER BY installs DESC, id DESC`
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BotTemplate{}
	for rows.Next() {
		t, err := scanTemplate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

func (d *DB) DeleteTemplate(ctx context.Context, id int64) error {
	res, err := d.ExecContext(ctx, `DELETE FROM bot_templates WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: delete template: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (d *DB) IncrementTemplateInstalls(ctx context.Context, id int64) {
	_, _ = d.ExecContext(ctx, `UPDATE bot_templates SET installs = installs + 1 WHERE id = ?`, id)
}

// Team groups users for shared seats and pooled quotas.
type Team struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	OwnerID    int64     `json:"owner_id"`
	Plan       string    `json:"plan"`
	TokenQuota int64     `json:"token_quota"`
	CreatedAt  time.Time `json:"created_at"`
}

const teamColumns = `id, name, owner_id, plan, token_quota, created_at`

func scanTeam(row rowScanner) (*Team, error) {
	var t Team
	var created string
	if err := row.Scan(&t.ID, &t.Name, &t.OwnerID, &t.Plan, &t.TokenQuota, &created); err != nil {
		return nil, err
	}
	t.CreatedAt = parseTime(created)
	return &t, nil
}

func (d *DB) CreateTeam(ctx context.Context, t *Team) (*Team, error) {
	now := d.now().UTC()
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store: create team: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `INSERT INTO teams (name, owner_id, plan, token_quota, created_at) VALUES (?, ?, ?, ?, ?)`,
		t.Name, t.OwnerID, t.Plan, t.TokenQuota, formatTime(now))
	if err != nil {
		return nil, fmt.Errorf("store: create team: %w", err)
	}
	id, _ := res.LastInsertId()
	res, err = tx.ExecContext(ctx, `UPDATE users SET team_id = ? WHERE id = ? AND team_id = 0`, id, t.OwnerID)
	if err != nil {
		return nil, fmt.Errorf("store: create team owner: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrConflict
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO team_members (team_id, user_id, role, created_at) VALUES (?, ?, 'owner', ?)`, id, t.OwnerID, formatTime(now)); err != nil {
		return nil, fmt.Errorf("store: create team member: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store: commit team: %w", err)
	}
	t.ID = id
	t.CreatedAt = now
	return t, nil
}

func (d *DB) TeamByID(ctx context.Context, id int64) (*Team, error) {
	t, err := scanTeam(d.QueryRowContext(ctx, `SELECT `+teamColumns+` FROM teams WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: team by id: %w", err)
	}
	return t, nil
}

func (d *DB) TeamOfUser(ctx context.Context, userID int64) (*Team, error) {
	t, err := scanTeam(d.QueryRowContext(ctx,
		`SELECT t.id, t.name, t.owner_id, t.plan, t.token_quota, t.created_at FROM teams t JOIN team_members m ON m.team_id = t.id WHERE m.user_id = ? LIMIT 1`, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return t, nil
}

type TeamMember struct {
	UserID int64  `json:"user_id"`
	Email  string `json:"email"`
	Name   string `json:"name"`
	Role   string `json:"role"`
}

func (d *DB) TeamMembers(ctx context.Context, teamID int64) ([]TeamMember, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT m.user_id, u.email, u.name, m.role FROM team_members m JOIN users u ON u.id = m.user_id WHERE m.team_id = ? ORDER BY m.user_id`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TeamMember{}
	for rows.Next() {
		var m TeamMember
		if err := rows.Scan(&m.UserID, &m.Email, &m.Name, &m.Role); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// AddTeamMember adds userID to a team and mirrors the membership into
// users.team_id in the same transaction. A user who already belongs to a
// different team yields ErrConflict.
func (d *DB) AddTeamMember(ctx context.Context, teamID, userID int64, role string) error {
	if role == "" {
		role = "member"
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: add team member: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `UPDATE users SET team_id = ? WHERE id = ? AND (team_id = 0 OR team_id = ?)`, teamID, userID, teamID)
	if err != nil {
		return fmt.Errorf("store: add team member: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// Either the user does not exist or already belongs to another team.
		var existing int64
		err := tx.QueryRowContext(ctx, `SELECT team_id FROM users WHERE id = ?`, userID).Scan(&existing)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		return ErrConflict
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO team_members (team_id, user_id, role, created_at) VALUES (?, ?, ?, ?)`,
		teamID, userID, role, formatTime(d.now())); err != nil {
		return fmt.Errorf("store: add team member: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM team_members WHERE user_id = ? AND team_id != ?`, userID, teamID); err != nil {
		return fmt.Errorf("store: add team member: %w", err)
	}
	return tx.Commit()
}

func (d *DB) RemoveTeamMember(ctx context.Context, teamID, userID int64) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM team_members WHERE team_id = ? AND user_id = ?`, teamID, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET team_id = 0 WHERE id = ? AND team_id = ?`, userID, teamID); err != nil {
		return err
	}
	return tx.Commit()
}

func (d *DB) UpdateTeam(ctx context.Context, t *Team) error {
	_, err := d.ExecContext(ctx, `UPDATE teams SET name = ?, plan = ?, token_quota = ? WHERE id = ?`, t.Name, t.Plan, t.TokenQuota, t.ID)
	return err
}

// DeleteTeam dissolves a team: pending invites and memberships are removed,
// members are detached from the team and the team row is deleted.
func (d *DB) DeleteTeam(ctx context.Context, teamID int64) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM team_invites WHERE team_id = ?`, teamID); err != nil {
		return fmt.Errorf("store: delete team invites: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM team_members WHERE team_id = ?`, teamID); err != nil {
		return fmt.Errorf("store: delete team members: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET team_id = 0 WHERE team_id = ?`, teamID); err != nil {
		return fmt.Errorf("store: detach team users: %w", err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM teams WHERE id = ?`, teamID)
	if err != nil {
		return fmt.Errorf("store: delete team: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

// TeamUsageTokens sums token usage of team members since the given time.
func (d *DB) TeamUsageTokens(ctx context.Context, teamID int64, since time.Time) (int64, error) {
	var n int64
	err := d.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(e.total_tokens), 0) FROM usage_events e JOIN team_members m ON m.user_id = e.user_id WHERE m.team_id = ? AND e.created_at >= ?`,
		teamID, formatTime(since)).Scan(&n)
	return n, err
}

// UserMeta holds the v2 user columns that are not part of User.
type UserMeta struct {
	TeamID  int64
	OIDCSub string
	Plan    string
}

func (d *DB) UserMetaByID(ctx context.Context, userID int64) (UserMeta, error) {
	var m UserMeta
	// team_members is the source of truth for membership.
	err := d.QueryRowContext(ctx,
		`SELECT COALESCE((SELECT m.team_id FROM team_members m WHERE m.user_id = users.id ORDER BY m.created_at LIMIT 1), 0), oidc_sub, plan FROM users WHERE id = ?`, userID).
		Scan(&m.TeamID, &m.OIDCSub, &m.Plan)
	if errors.Is(err, sql.ErrNoRows) {
		return m, ErrNotFound
	}
	if err != nil {
		return m, err
	}
	return m, nil
}

func (d *DB) SetUserPlan(ctx context.Context, userID int64, plan string) error {
	_, err := d.ExecContext(ctx, `UPDATE users SET plan = ? WHERE id = ?`, plan, userID)
	return err
}

func (d *DB) CreateOIDCUser(ctx context.Context, email, name, sub, role, plan string) (*User, error) {
	if role == "" {
		role = "user"
	}
	if plan == "" {
		plan = "free"
	}
	now := d.now().UTC()
	u, err := d.CreateUser(ctx, email, name, "", role)
	if err != nil {
		return nil, err
	}
	if _, err := d.ExecContext(ctx, `UPDATE users SET oidc_sub = ?, plan = ?, updated_at = ? WHERE id = ?`, sub, plan, formatTime(now), u.ID); err != nil {
		return nil, err
	}
	return u, nil
}

func (d *DB) UserByOIDCSub(ctx context.Context, sub string) (*User, error) {
	u, err := scanUser(d.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE oidc_sub = ?`, sub))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return u, nil
}

func (d *DB) LinkOIDC(ctx context.Context, userID int64, sub string) error {
	_, err := d.ExecContext(ctx, `UPDATE users SET oidc_sub = ? WHERE id = ? AND (oidc_sub = '' OR oidc_sub = ?)`, sub, userID, sub)
	return err
}

// DynamicBot is a runtime provisioned bot persisted across restarts.
type DynamicBot struct {
	Name    string `json:"name"`
	OwnerID int64  `json:"owner_id"`
	Spec    string `json:"spec"`
}

func (d *DB) UpsertDynamicBot(ctx context.Context, b *DynamicBot) error {
	_, err := d.ExecContext(ctx,
		`INSERT INTO dynamic_bots (name, owner_id, spec, created_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT(name) DO UPDATE SET owner_id = excluded.owner_id, spec = excluded.spec`,
		b.Name, b.OwnerID, b.Spec, formatTime(d.now()))
	return err
}

func (d *DB) ListDynamicBots(ctx context.Context) ([]DynamicBot, error) {
	rows, err := d.QueryContext(ctx, `SELECT name, owner_id, spec FROM dynamic_bots ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DynamicBot{}
	for rows.Next() {
		var b DynamicBot
		if err := rows.Scan(&b.Name, &b.OwnerID, &b.Spec); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (d *DB) DeleteDynamicBot(ctx context.Context, name string) error {
	_, err := d.ExecContext(ctx, `DELETE FROM dynamic_bots WHERE name = ?`, name)
	return err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func timePtr(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return formatTime(*t)
}

// UpdateRoutineRun finishes a previously reserved run record.
func (d *DB) UpdateRoutineRun(ctx context.Context, id int64, status, output, errText string, finished time.Time, durationMs int64) error {
	_, err := d.ExecContext(ctx,
		`UPDATE routine_runs SET status = ?, output = ?, error = ?, finished_at = ?, duration_ms = ? WHERE id = ?`,
		status, output, errText, formatTime(finished), durationMs, id)
	return err
}

func (d *DB) ListRoutinesByBot(ctx context.Context, bot string) ([]Routine, error) {
	rows, err := d.QueryContext(ctx, `SELECT `+routineColumns+` FROM routines WHERE bot = ? ORDER BY created_at`, bot)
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
