package session

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestSaveLoadReset(t *testing.T) {
	dir := t.TempDir()
	store, err := New(dir)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Missing file yields an empty conversation bound to the id.
	conv, err := store.Load("telegram:123")
	if err != nil {
		t.Fatalf("Load empty: %v", err)
	}
	if conv.ID != "telegram:123" || len(conv.Messages) != 0 {
		t.Fatalf("initial conv = %+v", conv)
	}

	now := time.Now().Truncate(time.Second)
	conv.Messages = append(conv.Messages,
		Message{Role: "user", Content: "你好", Time: now},
		Message{Role: "assistant", Content: "你好！", Time: now},
	)
	conv.UpdatedAt = now
	if err := store.Save(conv); err != nil {
		t.Fatalf("Save: %v", err)
	}

	loaded, err := store.Load("telegram:123")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(loaded.Messages) != 2 || loaded.Messages[0].Content != "你好" || loaded.Messages[1].Role != "assistant" {
		t.Fatalf("loaded = %+v", loaded)
	}
	if !loaded.UpdatedAt.Equal(now) {
		t.Errorf("UpdatedAt = %v, want %v", loaded.UpdatedAt, now)
	}

	if err := store.Reset("telegram:123"); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if got, _ := store.Load("telegram:123"); len(got.Messages) != 0 {
		t.Fatalf("after reset: %+v", got)
	}
	// Resetting an absent conversation is not an error.
	if err := store.Reset("telegram:never"); err != nil {
		t.Fatalf("Reset absent: %v", err)
	}
}

func TestHostileIDStaysInsideDir(t *testing.T) {
	dir := t.TempDir()
	store, err := New(dir)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ids := []string{"../../etc/passwd", `telegram:-100/room?42`, "http:default", "http_default"}
	for _, id := range ids {
		conv := &Conversation{ID: id, Messages: []Message{{Role: "user", Content: id}}}
		if err := store.Save(conv); err != nil {
			t.Fatalf("Save(%q): %v", id, err)
		}
		got, err := store.Load(id)
		if err != nil {
			t.Fatalf("Load(%q): %v", id, err)
		}
		if got.ID != id || len(got.Messages) != 1 || got.Messages[0].Content != id {
			t.Fatalf("round trip %q -> %+v", id, got)
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != len(ids) {
		t.Fatalf("got %d files, want %d (ids must not collide or escape dir)", len(entries), len(ids))
	}
	for _, e := range entries {
		if strings.ContainsAny(e.Name(), `/\`) {
			t.Errorf("file name %q contains a path separator", e.Name())
		}
	}
}

func TestValidation(t *testing.T) {
	if _, err := New(""); err == nil {
		t.Fatal("New with empty dir should fail")
	}
	store, _ := New(t.TempDir())
	if _, err := store.Load(""); err == nil {
		t.Fatal("Load with empty id should fail")
	}
	if err := store.Save(&Conversation{}); err == nil {
		t.Fatal("Save without id should fail")
	}
	if err := store.Reset(""); err == nil {
		t.Fatal("Reset with empty id should fail")
	}
}
