package schedule

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestAddListCancelAndPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "schedules.json")
	s, err := New(path, discardLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if _, err := s.Add("a", "telegram", "42", "  ", time.Now()); err == nil {
		t.Fatal("empty text should fail")
	}
	if _, err := s.Add("a", "", "42", "x", time.Now()); err == nil {
		t.Fatal("missing platform should fail")
	}

	due := time.Now().Add(time.Hour).Truncate(time.Second)
	job, err := s.Add("a", "telegram", "42", " 喝水 ", due)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if !strings.HasPrefix(job.ID, "r-") || job.Text != "喝水" {
		t.Errorf("job = %+v", job)
	}
	if _, err := s.Add("a", "telegram", "42", "吃饭", due.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add("b", "telegram", "42", "别人的", due); err != nil {
		t.Fatal(err)
	}

	if got := s.List("a", "telegram", "42"); len(got) != 2 || !got[0].DueAt.Before(got[1].DueAt) {
		t.Fatalf("List = %+v", got)
	}
	if got := s.List("a", "telegram", "99"); len(got) != 0 {
		t.Errorf("other conversation list = %+v", got)
	}

	// Reload from disk.
	s2, err := New(path, discardLogger())
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got := s2.List("a", "telegram", "42"); len(got) != 2 {
		t.Fatalf("reloaded list = %+v", got)
	}

	// Cancel is scoped to the owning conversation.
	if s2.Cancel(job.ID, "b", "telegram", "42") {
		t.Error("cancel from another bot should not match")
	}
	if !s2.Cancel(job.ID, "a", "telegram", "42") {
		t.Error("cancel should succeed")
	}
	if got := s2.List("a", "telegram", "42"); len(got) != 1 {
		t.Errorf("after cancel list = %+v", got)
	}
}

func TestDueJobIsDeliveredAndRemoved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "schedules.json")
	s, err := New(path, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	s.interval = 10 * time.Millisecond

	got := make(chan string, 1)
	s.SetDeliver(func(_ context.Context, platform, channelID, text string) error {
		got <- platform + "|" + channelID + "|" + text
		return nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Start(ctx)
	defer s.Stop()

	if _, err := s.Add("a", "telegram", "42", "喝水", time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}

	select {
	case msg := <-got:
		if msg != "telegram|42|⏰ 提醒：喝水" {
			t.Fatalf("delivered = %q", msg)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("job was not delivered in time")
	}

	deadline := time.Now().Add(2 * time.Second)
	for len(s.List("a", "telegram", "42")) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("fired job still in list")
		}
		time.Sleep(10 * time.Millisecond)
	}

	reloaded, err := New(path, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.List("a", "telegram", "42"); len(got) != 0 {
		t.Errorf("fired job persisted on disk: %+v", got)
	}
}

func TestNewValidation(t *testing.T) {
	if _, err := New("", discardLogger()); err == nil {
		t.Fatal("empty path should fail")
	}
	s, err := New(filepath.Join(t.TempDir(), "none.json"), nil)
	if err != nil {
		t.Fatalf("missing file should be fine: %v", err)
	}
	s.Stop() // never started: must not block
}
