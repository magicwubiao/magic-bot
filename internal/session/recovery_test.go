package session

import (
	"os"
	"testing"
	"time"
)

func TestCorruptConversationRecoversAndBacksUp(t *testing.T) {
	dir := t.TempDir()
	store, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Seed a valid conversation, then corrupt its file on disk.
	if err := store.Save(&Conversation{ID: "c1", Messages: []Message{{Role: "user", Content: "hi", Time: time.Now()}}, UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	path := store.path("c1")
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	conv, err := store.Load("c1")
	if err != nil {
		t.Fatalf("Load corrupt: %v", err)
	}
	if conv.ID != "c1" || len(conv.Messages) != 0 {
		t.Errorf("recovered conv = %+v, want empty c1", conv)
	}
	if _, err := os.Stat(path + ".corrupt"); err != nil {
		t.Errorf("corrupt backup not kept: %v", err)
	}
	// The conversation can be used again.
	conv.Messages = append(conv.Messages, Message{Role: "user", Content: "again", Time: time.Now()})
	if err := store.Save(conv); err != nil {
		t.Fatalf("Save after recovery: %v", err)
	}
	reloaded, err := store.Load("c1")
	if err != nil || len(reloaded.Messages) != 1 || reloaded.Messages[0].Content != "again" {
		t.Fatalf("reloaded = %+v err=%v", reloaded, err)
	}
	// The backup must not be picked up by List.
	list, err := store.List("")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list {
		if c.ID != "c1" {
			t.Errorf("unexpected conversation listed: %q", c.ID)
		}
	}
}
