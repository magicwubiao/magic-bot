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

func TestSQLStoreIncrementalSaveAndSummaries(t *testing.T) {
	sdb, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer sdb.Close()
	st := NewSQL(sdb.SQL())
	base := time.Now().UTC()
	msgs := []Message{
		{Role: "user", Content: "m1", Time: base},
		{Role: "assistant", Content: "m2", Time: base},
		{Role: "user", Content: "m3", Time: base},
		{Role: "assistant", Content: "m4", Time: base},
	}
	if err := st.Save(&Conversation{ID: "bot|long", UpdatedAt: base, Messages: msgs}); err != nil {
		t.Fatal(err)
	}
	// Append two messages after trimming the first two: incremental path must
	// delete the dropped prefix and insert only the new tail.
	trimmed := append(append([]Message{}, msgs[2:]...), Message{Role: "user", Content: "m5"}, Message{Role: "assistant", Content: "m6"})
	if err := st.Save(&Conversation{ID: "bot|long", UpdatedAt: base.Add(time.Minute), Messages: trimmed}); err != nil {
		t.Fatal(err)
	}
	conv, err := st.Load("bot|long")
	if err != nil || len(conv.Messages) != 4 {
		t.Fatalf("load = %+v err=%v", conv, err)
	}
	for i, want := range []string{"m3", "m4", "m5", "m6"} {
		if conv.Messages[i].Content != want {
			t.Fatalf("msg[%d] = %q, want %q", i, conv.Messages[i].Content, want)
		}
	}
	if err := st.Save(&Conversation{ID: "bot|other", UpdatedAt: base.Add(2 * time.Minute), Messages: []Message{{Role: "user", Content: "x"}}}); err != nil {
		t.Fatal(err)
	}
	page, total, err := st.ListSummaries("bot|", 1, 0)
	if err != nil || total != 2 || len(page) != 1 || page[0].ID != "bot|other" || page[0].Messages != 1 {
		t.Fatalf("page1 = %+v total=%d err=%v", page, total, err)
	}
	page, total, err = st.ListSummaries("bot|", 1, 1)
	if err != nil || total != 2 || len(page) != 1 || page[0].ID != "bot|long" || page[0].Messages != 4 {
		t.Fatalf("page2 = %+v total=%d err=%v", page, total, err)
	}
	// Replace with unrelated content still replaces correctly.
	if err := st.Save(&Conversation{ID: "bot|long", Messages: []Message{{Role: "user", Content: "new"}}}); err != nil {
		t.Fatal(err)
	}
	conv, _ = st.Load("bot|long")
	if len(conv.Messages) != 1 || conv.Messages[0].Content != "new" {
		t.Fatalf("after replace = %+v", conv)
	}
}

func TestListSummariesTitle(t *testing.T) {
	sdb, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer sdb.Close()
	st := NewSQL(sdb.SQL())
	base := time.Now()
	if err := st.Save(&Conversation{ID: "bot|t1", UpdatedAt: base, Messages: []Message{
		{Role: "user", Content: "  帮我  起草一份\n本周工作周报 ", Time: base},
		{Role: "assistant", Content: "好的", Time: base},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(&Conversation{ID: "bot|t2", UpdatedAt: base.Add(time.Minute), Messages: []Message{
		{Role: "assistant", Content: "系统开场", Time: base},
		{Role: "user", Content: "总结一下文档要点", Time: base},
	}}); err != nil {
		t.Fatal(err)
	}
	page, total, err := st.ListSummaries("bot|", 10, 0)
	if err != nil || total != 2 || len(page) != 2 {
		t.Fatalf("page = %+v total=%d err=%v", page, total, err)
	}
	byID := map[string]Summary{}
	for _, s := range page {
		byID[s.ID] = s
	}
	if got := byID["bot|t1"].Title; got != "帮我 起草一份 本周工作周报" {
		t.Errorf("t1 title = %q", got)
	}
	if got := byID["bot|t2"].Title; got != "总结一下文档要点" {
		t.Errorf("t2 title = %q (should skip assistant message)", got)
	}
}

func TestTitleFromContentCapsLength(t *testing.T) {
	long := ""
	for i := 0; i < 100; i++ {
		long += "甲"
	}
	got := titleFromContent(long)
	if r := []rune(got); len(r) != 61 {
		t.Fatalf("title runes = %d, want 61 (60 + ellipsis)", len(r))
	}
}
