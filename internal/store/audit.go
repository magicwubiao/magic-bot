package store

import (
	"context"
	"fmt"
	"time"
)

// AuditEntry records a security-relevant action (login, key creation, admin
// change, blocked content, ...).
type AuditEntry struct {
	ID        int64     `json:"id"`
	UserID    int64     `json:"user_id"`
	Actor     string    `json:"actor"`
	Action    string    `json:"action"`
	Target    string    `json:"target"`
	Detail    string    `json:"detail"`
	IP        string    `json:"ip"`
	CreatedAt time.Time `json:"created_at"`
}

// AddAudit appends an audit log entry.
func (d *DB) AddAudit(ctx context.Context, e *AuditEntry) error {
	if e.CreatedAt.IsZero() {
		e.CreatedAt = d.now().UTC()
	}
	if len(e.Detail) > 2000 {
		e.Detail = e.Detail[:2000]
	}
	res, err := d.ExecContext(ctx,
		`INSERT INTO audit_logs (user_id, actor, action, target, detail, ip, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		e.UserID, e.Actor, e.Action, e.Target, e.Detail, e.IP, formatTime(e.CreatedAt))
	if err != nil {
		return fmt.Errorf("store: add audit: %w", err)
	}
	e.ID, _ = res.LastInsertId()
	return nil
}

// ListAudit returns audit entries newest first and the total count.
func (d *DB) ListAudit(ctx context.Context, limit, offset int) ([]AuditEntry, int, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	var total int
	if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_logs`).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: count audit: %w", err)
	}
	rows, err := d.QueryContext(ctx,
		`SELECT id, user_id, actor, action, target, detail, ip, created_at FROM audit_logs ORDER BY id DESC LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list audit: %w", err)
	}
	defer rows.Close()
	out := []AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		var created string
		if err := rows.Scan(&e.ID, &e.UserID, &e.Actor, &e.Action, &e.Target, &e.Detail, &e.IP, &created); err != nil {
			return nil, 0, fmt.Errorf("store: scan audit: %w", err)
		}
		e.CreatedAt = parseTime(created)
		out = append(out, e)
	}
	return out, total, rows.Err()
}
