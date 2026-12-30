package approval

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/magicwubiao/magic-bot/internal/store"
)

func testDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "approval.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestMatch(t *testing.T) {
	cases := []struct {
		pattern, tool string
		want          bool
	}{
		{"shell_exec", "shell_exec", true},
		{"SHELL_EXEC", "shell_exec", true},
		{"shell_exec", "shell_exec2", false},
		{"shell_*", "shell_exec", true},
		{"*", "anything", true},
		{"", "shell_exec", false},
		{"email_send", "workspace_delete", false},
		{"workspace_?elete", "workspace_delete", true},
	}
	for _, c := range cases {
		if got := Match(c.pattern, c.tool); got != c.want {
			t.Errorf("Match(%q,%q)=%v want %v", c.pattern, c.tool, got, c.want)
		}
	}
	if !MatchAny([]string{"a", "shell_*"}, "shell_exec") {
		t.Error("MatchAny should match shell_*")
	}
	if MatchAny(nil, "shell_exec") {
		t.Error("MatchAny(nil) should be false")
	}
}

func TestAskApproved(t *testing.T) {
	db := testDB(t)
	m := New(db, 3*time.Second, quietLogger())
	asked := make(chan Request, 1)
	m.SetNotify(func(_ context.Context, r Request) {
		asked <- r
	})
	resolved := make(chan Request, 1)
	go func() {
		req := <-asked
		if _, err := m.Resolve(context.Background(), req.ID, true, "operator", "looks fine"); err != nil {
			t.Errorf("resolve: %v", err)
		}
		resolved <- req
	}()
	ok, reason := m.Ask(context.Background(), Request{Bot: "assistant", Tool: "shell_exec", Args: `{"command":"ls"}`})
	if !ok || reason != "approved" {
		t.Fatalf("Ask = (%v, %q), want (true, approved)", ok, reason)
	}
	req := <-resolved
	rec, err := m.Get(context.Background(), req.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if rec.Status != "approved" || rec.ResolvedBy != "operator" {
		t.Errorf("record = %+v", rec)
	}
	// Resolving twice must fail.
	if _, err := m.Resolve(context.Background(), req.ID, false, "operator", ""); err == nil {
		t.Error("second Resolve should fail")
	}
}

func TestAskRejectedKeepsReason(t *testing.T) {
	db := testDB(t)
	m := New(db, 3*time.Second, quietLogger())
	asked := make(chan Request, 1)
	m.SetNotify(func(_ context.Context, r Request) { asked <- r })
	go func() {
		req := <-asked
		_, _ = m.Resolve(context.Background(), req.ID, false, "operator", "too risky")
	}()
	ok, reason := m.Ask(context.Background(), Request{Tool: "email_send"})
	if ok || reason != "too risky" {
		t.Fatalf("Ask = (%v, %q), want (false, too risky)", ok, reason)
	}
}

func TestAskTimeout(t *testing.T) {
	db := testDB(t)
	m := New(db, 40*time.Millisecond, quietLogger())
	ok, reason := m.Ask(context.Background(), Request{Tool: "workspace_delete"})
	if ok || reason != "timeout" {
		t.Fatalf("Ask = (%v, %q), want (false, timeout)", ok, reason)
	}
	list, err := m.List(context.Background(), "expired", 10)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("expired approvals = %d, want 1", len(list))
	}
}

func TestAskCancelled(t *testing.T) {
	db := testDB(t)
	m := New(db, 3*time.Second, quietLogger())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ok, reason := m.Ask(ctx, Request{Tool: "shell_exec"})
	if ok || reason != "cancelled" {
		t.Fatalf("Ask = (%v, %q), want (false, cancelled)", ok, reason)
	}
}

func TestResolveUnknown(t *testing.T) {
	m := New(testDB(t), time.Second, quietLogger())
	if _, err := m.Resolve(context.Background(), "ap-missing", true, "op", ""); err == nil {
		t.Fatal("resolving unknown approval should fail")
	}
}
