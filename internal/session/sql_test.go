package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/magicwubiao/magic-bot/internal/store"
)

func TestSQLStoreRoundTrip(t *testing.T) {
	sdb, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer sdb.Close()
	st := NewSQL(sdb.SQL())
	if err := st.Save(&Conversation{ID: "bot|conv1", UpdatedAt: time.Now(), Messages: []Message{
		{Role: "user", Content: "hi", Time: time.Now()},
		{Role: "assistant", Content: "hello", Time: time.Now()},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(&Conversation{ID: "bot|conv2", UpdatedAt: time.Now(), Messages: []Message{{Role: "user", Content: "x", Time: time.Now()}}}); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(&Conversation{ID: "other|c", Messages: []Message{{Role: "user", Content: "y"}}}); err != nil {
		t.Fatal(err)
	}
	conv, err := st.Load("bot|conv1")
	if err != nil || len(conv.Messages) != 2 || conv.Messages[0].Content != "hi" {
		t.Fatalf("load = %+v err=%v", conv, err)
	}
	// Saving replaces messages.
	if err := st.Save(&Conversation{ID: "bot|conv1", UpdatedAt: time.Now(), Messages: []Message{{Role: "user", Content: "again"}}}); err != nil {
		t.Fatal(err)
	}
	conv, _ = st.Load("bot|conv1")
	if len(conv.Messages) != 1 || conv.Messages[0].Content != "again" {
		t.Fatalf("after replace = %+v", conv)
	}
	empty, err := st.Load("missing")
	if err != nil || len(empty.Messages) != 0 || empty.ID != "missing" {
		t.Fatalf("missing = %+v err=%v", empty, err)
	}
	list, err := st.List("bot|")
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %d err=%v", len(list), err)
	}
	if err := st.Reset("bot|conv2"); err != nil {
		t.Fatal(err)
	}
	list, _ = st.List("bot|")
	if len(list) != 1 || list[0].ID != "bot|conv1" {
		t.Fatalf("after reset = %+v", list)
	}
}

func TestSQLStoreImportLegacyDir(t *testing.T) {
	dir := t.TempDir()
	legacy, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := legacy.Save(&Conversation{ID: "bot|a", Messages: []Message{{Role: "user", Content: "old"}}, UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	sdb, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer sdb.Close()
	st := NewSQL(sdb.SQL())
	n, err := st.ImportLegacyDir(dir)
	if err != nil || n != 1 {
		t.Fatalf("imported = %d err=%v", n, err)
	}
	conv, _ := st.Load("bot|a")
	if len(conv.Messages) != 1 || conv.Messages[0].Content != "old" {
		t.Fatalf("imported conv = %+v", conv)
	}
	if n, _ := st.ImportLegacyDir(dir); n != 0 {
		t.Fatalf("second import = %d, want 0", n)
	}
	// Corrupt legacy file is skipped.
	if err := os.WriteFile(filepath.Join(dir, "bad.json"), []byte("{oops"), 0o644); err != nil {
		t.Fatal(err)
	}
}
