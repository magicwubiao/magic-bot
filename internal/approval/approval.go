// Package approval implements human-in-the-loop approval for high-risk tool
// calls: a policy asks first, the turn waits for an operator decision, and
// every request/outcome is persisted for audit.
package approval

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/magicwubiao/magic-bot/internal/store"
)

// Request describes a tool call waiting for a human decision.
type Request struct {
	ID        string
	UserID    int64  // local account id when the requester is a local account
	Requester string // platform-prefixed identity, e.g. "user:12" or "telegram:345"
	Bot       string
	Platform  string
	ChannelID string
	ConvID    string
	Tool      string
	Args      string
	Reason    string
}

// Manager owns pending approvals and their waiters.
type Manager struct {
	db      *store.DB
	log     *slog.Logger
	timeout time.Duration
	notify  func(ctx context.Context, r Request)
	mu      sync.Mutex
	waiters map[string]chan bool
	now     func() time.Time
}

// New creates an approval manager. timeout bounds how long a turn waits for a
// decision (default 120s).
func New(db *store.DB, timeout time.Duration, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	return &Manager{db: db, log: logger, timeout: timeout, waiters: make(map[string]chan bool), now: time.Now}
}

// SetNotify registers the callback used to alert operators when approval is
// required (e.g. send a chat message).
func (m *Manager) SetNotify(fn func(ctx context.Context, r Request)) {
	m.mu.Lock()
	m.notify = fn
	m.mu.Unlock()
}

// Match reports whether tool matches a policy pattern (case-insensitive glob,
// e.g. "shell_*", "email_send").
func Match(pattern, tool string) bool {
	p := strings.ToLower(strings.TrimSpace(pattern))
	t := strings.ToLower(strings.TrimSpace(tool))
	if p == "" {
		return false
	}
	if p == "*" {
		return true
	}
	if strings.ContainsAny(p, "*?[") {
		ok, _ := path.Match(p, t)
		return ok
	}
	return p == t
}

// MatchAny reports whether any pattern matches tool.
func MatchAny(patterns []string, tool string) bool {
	for _, p := range patterns {
		if Match(p, tool) {
			return true
		}
	}
	return false
}

// Ask creates a pending approval request, notifies the operator and blocks
// until the request is approved, rejected, timed out or ctx is cancelled.
// It returns (approved, reason, error). A timeout returns (false, "timeout", nil).
func (m *Manager) Ask(ctx context.Context, req Request) (bool, string) {
	id := newID()
	req.ID = id
	ch := make(chan bool, 1)
	m.mu.Lock()
	m.waiters[id] = ch
	notify := m.notify
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.waiters, id)
		m.mu.Unlock()
	}()

	rec := &store.Approval{
		ID: id, UserID: req.UserID, Requester: req.Requester, Bot: req.Bot, Platform: req.Platform,
		ChannelID: req.ChannelID, ConvID: req.ConvID, Tool: req.Tool,
		Args: req.Args, Reason: req.Reason, RequestedAt: m.now().UTC(),
	}
	if m.db != nil {
		if err := m.db.CreateApproval(context.Background(), rec); err != nil {
			m.log.Error("create approval failed", "err", err)
		}
	}
	if notify != nil {
		go func() {
			nctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			notify(nctx, req)
		}()
	}
	m.log.Info("approval requested", "id", id, "bot", req.Bot, "tool", req.Tool)

	timer := time.NewTimer(m.timeout)
	defer timer.Stop()
	select {
	case ok := <-ch:
		if ok {
			return true, "approved"
		}
		return false, m.lastReason(id)
	case <-timer.C:
		if m.db != nil {
			_, _ = m.db.ResolveApproval(context.Background(), id, "expired", "system", "timeout")
		}
		m.log.Warn("approval timed out", "id", id, "tool", req.Tool)
		return false, "timeout"
	case <-ctx.Done():
		if m.db != nil {
			_, _ = m.db.ResolveApproval(context.Background(), id, "expired", "system", "turn cancelled")
		}
		return false, "cancelled"
	}
}

func (m *Manager) lastReason(id string) string {
	if m.db == nil {
		return "rejected"
	}
	if a, err := m.db.ApprovalByID(context.Background(), id); err == nil && a.Reason != "" {
		return a.Reason
	}
	return "rejected"
}

// Resolve records an operator decision and wakes the waiting turn.
func (m *Manager) Resolve(ctx context.Context, id string, approve bool, by, reason string) (*store.Approval, error) {
	status := "rejected"
	if approve {
		status = "approved"
	}
	var (
		rec *store.Approval
		err error
	)
	if m.db != nil {
		rec, err = m.db.ResolveApproval(ctx, id, status, by, reason)
		if err != nil {
			if errors.Is(err, store.ErrConflict) {
				return nil, fmt.Errorf("approval is no longer pending")
			}
			return nil, err
		}
	}
	m.mu.Lock()
	ch := m.waiters[id]
	m.mu.Unlock()
	if ch != nil {
		select {
		case ch <- approve:
		default:
		}
	}
	m.log.Info("approval resolved", "id", id, "approved", approve, "by", by)
	return rec, nil
}

// Get returns one stored request.
func (m *Manager) Get(ctx context.Context, id string) (*store.Approval, error) {
	if m.db == nil {
		return nil, store.ErrNotFound
	}
	return m.db.ApprovalByID(ctx, id)
}

// List returns recent approvals filtered by status.
func (m *Manager) List(ctx context.Context, status string, limit int) ([]store.Approval, error) {
	if m.db == nil {
		return []store.Approval{}, nil
	}
	return m.db.ListApprovals(ctx, status, limit)
}

// ListFor returns recent approvals filtered by status and (when requester is
// non-empty) requester identity.
func (m *Manager) ListFor(ctx context.Context, requester, status string, limit int) ([]store.Approval, error) {
	if m.db == nil {
		return []store.Approval{}, nil
	}
	return m.db.ListApprovalsFor(ctx, requester, status, limit)
}

func newID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("ap-%d", time.Now().UnixNano())
	}
	return "ap-" + hex.EncodeToString(b[:])
}
