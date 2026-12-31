package session

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/magicwubiao/magic-bot/internal/store"
)

func saveTestConversations(t *testing.T, st *Store) {
	t.Helper()
	base := time.Now()
	convs := []*Conversation{
		{ID: "bot|s1", UpdatedAt: base, Messages: []Message{{Role: "user", Content: "帮我写一份周报", Time: base}}},
		{ID: "bot|s2", UpdatedAt: base.Add(time.Minute), Messages: []Message{{Role: "user", Content: "Travel Plan for Tokyo", Time: base}}},
		{ID: "bot|s3", UpdatedAt: base.Add(2 * time.Minute), Messages: []Message{{Role: "user", Content: "季度总结草稿", Time: base}}},
		{ID: "other|s4", UpdatedAt: base.Add(3 * time.Minute), Messages: []Message{{Role: "user", Content: "季度总结 other", Time: base}}},
	}
	for _, c := range convs {
		if err := st.Save(c); err != nil {
			t.Fatalf("save %s: %v", c.ID, err)
		}
	}
}

func exerciseTitleAndSearch(t *testing.T, st *Store) {
	t.Helper()
	saveTestConversations(t, st)

	// Search matches the derived first-message title, with case-insensitivity.
	page, total, err := st.SearchSummaries("bot|", "周报", 10, 0)
	if err != nil || total != 1 || len(page) != 1 || page[0].ID != "bot|s1" {
		t.Fatalf("search 周报 = %+v total=%d err=%v", page, total, err)
	}
	page, total, err = st.SearchSummaries("bot|", "TRAVEL", 10, 0)
	if err != nil || total != 1 || len(page) != 1 || page[0].ID != "bot|s2" {
		t.Fatalf("search TRAVEL = %+v total=%d err=%v", page, total, err)
	}
	// Prefix filters out other bots.
	page, total, err = st.SearchSummaries("bot|", "季度", 10, 0)
	if err != nil || total != 1 || page[0].ID != "bot|s3" {
		t.Fatalf("search prefix = %+v total=%d err=%v", page, total, err)
	}

	// Set a custom title and search by it.
	if err := st.SetTitle("bot|s1", "年度计划"); err != nil {
		t.Fatalf("SetTitle: %v", err)
	}
	page, total, err = st.SearchSummaries("bot|", "年度", 10, 0)
	if err != nil || total != 1 || page[0].ID != "bot|s1" || page[0].Title != "年度计划" {
		t.Fatalf("search custom title = %+v total=%d err=%v", page, total, err)
	}
	// Old derived title no longer matches.
	if page, total, err = st.SearchSummaries("bot|", "周报", 10, 0); err != nil || total != 0 || len(page) != 0 {
		t.Fatalf("old title still matches: %+v total=%d err=%v", page, total, err)
	}
	// Load exposes the custom title and DisplayTitle prefers it.
	conv, err := st.Load("bot|s1")
	if err != nil {
		t.Fatalf("Load after SetTitle: %v", err)
	}
	if conv.Title != "年度计划" || conv.DisplayTitle() != "年度计划" {
		t.Fatalf("conv title = %q display = %q", conv.Title, conv.DisplayTitle())
	}
	// ListSummaries reports the custom title too.
	page, _, err = st.ListSummaries("bot|", 10, 0)
	if err != nil {
		t.Fatalf("ListSummaries: %v", err)
	}
	for _, s := range page {
		if s.ID == "bot|s1" && s.Title != "年度计划" {
			t.Fatalf("list title = %q", s.Title)
		}
	}
	// Pagination keeps the total over all matches.
	page, total, err = st.SearchSummaries("bot|", "季度", 1, 0)
	if err != nil || total != 1 || len(page) != 1 {
		t.Fatalf("search page = %+v total=%d err=%v", page, total, err)
	}
	page, total, err = st.SearchSummaries("bot|", "", 2, 1)
	if err != nil || total != 3 || len(page) != 2 {
		t.Fatalf("search empty query page = %+v total=%d err=%v", page, total, err)
	}

	// Clearing the title reverts to the derived label.
	if err := st.SetTitle("bot|s1", ""); err != nil {
		t.Fatalf("clear title: %v", err)
	}
	if conv, _ = st.Load("bot|s1"); conv.DisplayTitle() != "帮我写一份周报" {
		t.Fatalf("display after clear = %q", conv.DisplayTitle())
	}

	// Unknown conversations report ErrNotFound.
	if err := st.SetTitle("bot|missing", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetTitle missing err = %v, want ErrNotFound", err)
	}
}

func TestTitleAndSearchSQL(t *testing.T) {
	sdb, err := store.Open(filepath.Join(t.TempDir(), "title.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer sdb.Close()
	exerciseTitleAndSearch(t, NewSQL(sdb.SQL()))
}

func TestTitleAndSearchFile(t *testing.T) {
	st, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exerciseTitleAndSearch(t, st)
}
