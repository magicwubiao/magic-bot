package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func testDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestOpenIdempotentAndPragmas(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "test.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var fk int
	if err := db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign_keys = %d err=%v", fk, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	if _, err := db2.CountUsers(context.Background()); err != nil {
		t.Fatalf("reopen failed: %v", err)
	}
}

func TestUsersAndAuthSessions(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	u, err := db.CreateUser(ctx, "alice@example.com", "Alice", "hash1", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if u.ID == 0 || u.Role != "admin" || u.Status != "active" {
		t.Fatalf("user = %+v", u)
	}
	if _, err := db.CreateUser(ctx, "alice@example.com", "Dup", "x", "user"); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate user err = %v, want ErrConflict", err)
	}
	got, err := db.UserByEmail(ctx, "alice@example.com")
	if err != nil || got.Name != "Alice" || got.PasswordHash != "hash1" {
		t.Fatalf("by email = %+v, %v", got, err)
	}
	now := time.Now().UTC()
	if err := db.CreateAuthSession(ctx, "tok1", u.ID, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UserByAuthSession(ctx, "tok1", now); err != nil {
		t.Fatalf("valid session: %v", err)
	}
	if _, err := db.UserByAuthSession(ctx, "tok1", now.Add(2*time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired session err = %v", err)
	}
	got.MonthlyTokenQuota = 1000
	got.Name = "Alice2"
	if err := db.UpdateUser(ctx, got); err != nil {
		t.Fatal(err)
	}
	got2, _ := db.UserByID(ctx, u.ID)
	if got2.Name != "Alice2" || got2.MonthlyTokenQuota != 1000 {
		t.Fatalf("updated = %+v", got2)
	}
	got2.Status = "disabled"
	if err := db.UpdateUser(ctx, got2); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UserByAuthSession(ctx, "tok1", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disabled user session err = %v, want not found", err)
	}
	if err := db.DeleteAuthSession(ctx, "tok1"); err != nil {
		t.Fatal(err)
	}
	list, err := db.ListUsers(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %v err=%v", list, err)
	}
}

func TestAPIKeys(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	u, _ := db.CreateUser(ctx, "bob@example.com", "Bob", "h", "user")
	k, err := db.CreateAPIKey(ctx, &APIKey{UserID: u.ID, Name: "laptop", Prefix: "mb_abc", KeyHash: "hashA", RPMLimit: 30, MonthlyTokenLimit: 5000})
	if err != nil {
		t.Fatal(err)
	}
	if k.ID == 0 || !k.Enabled {
		t.Fatalf("key = %+v", k)
	}
	byHash, owner, err := db.APIKeyByHash(ctx, "hashA")
	if err != nil || byHash.ID != k.ID || owner.ID != u.ID || byHash.RPMLimit != 30 || byHash.MonthlyTokenLimit != 5000 {
		t.Fatalf("lookup = %+v %+v %v", byHash, owner, err)
	}
	db.TouchAPIKey(ctx, k.ID)
	if err := db.RevokeAPIKey(ctx, k.ID, u.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.APIKeyByHash(ctx, "hashA"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked lookup err = %v", err)
	}
	if err := db.RevokeAPIKey(ctx, k.ID, u.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("double revoke err = %v", err)
	}
	keys, _ := db.ListAPIKeys(ctx, u.ID)
	if len(keys) != 1 || keys[0].Enabled || keys[0].RevokedAt == nil {
		t.Fatalf("keys = %+v", keys)
	}
}

func TestUsageRecordAndReport(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for i := 0; i < 3; i++ {
		ev := &UsageEvent{UserID: 7, APIKeyID: 2, Bot: "assistant", Model: "m1", PromptTokens: 100, CompletionTokens: 50, CostMicros: CostMicros(100, 50, Price{PromptPerMillion: 0.5, CompletionPerMillion: 1.5}), Outcome: "ok", CreatedAt: now}
		if i == 2 {
			ev.Outcome = "error"
		}
		if err := db.RecordUsage(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := db.UsageReport(ctx, 7, 7)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Totals.Requests != 3 || rep.Totals.Errors != 1 || rep.Totals.PromptTokens != 300 || rep.Totals.CompletionTokens != 150 || rep.Totals.TotalTokens != 450 {
		t.Fatalf("totals = %+v", rep.Totals)
	}
	wantCost := int64(3 * 125)
	if rep.Totals.CostMicros != wantCost {
		t.Fatalf("cost = %d, want %d", rep.Totals.CostMicros, wantCost)
	}
	if len(rep.ByModel) != 1 || rep.ByModel[0].Key != "m1" || len(rep.ByBot) != 1 || len(rep.Daily) != 1 {
		t.Fatalf("report = %+v", rep)
	}
	if all, _ := db.UsageReport(ctx, 0, 7); all.Totals.Requests != 3 {
		t.Fatalf("all-users report = %+v", all.Totals)
	}
	if other, _ := db.UsageReport(ctx, 99, 7); other.Totals.Requests != 0 {
		t.Fatalf("other user report = %+v", other.Totals)
	}
	n, err := db.MonthlyTokens(ctx, 7, 2, time.Now().UTC().Add(-time.Hour))
	if err != nil || n != 450 {
		t.Fatalf("monthly tokens = %d err=%v", n, err)
	}
	events, err := db.RecentUsage(ctx, 7, 10)
	if err != nil || len(events) != 3 {
		t.Fatalf("recent = %d err=%v", len(events), err)
	}
}

func TestKnowledgeBaseCRUDAndChunks(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	kb, err := db.CreateKB(ctx, 1, "docs", "product docs", "embed-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateKB(ctx, 2, "docs", "", ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("dup kb err = %v", err)
	}
	doc := &Document{KBID: kb.ID, Title: "guide", Mime: "text/markdown", Size: 10, Content: "hello world"}
	id, err := db.AddDocument(ctx, doc, []string{"chunk one", "chunk two"}, [][]float32{{1, 0}, {0, 1}})
	if err != nil || id == 0 || doc.Chunks != 2 {
		t.Fatalf("add doc = %d %+v %v", id, doc, err)
	}
	docs, err := db.ListDocuments(ctx, kb.ID)
	if err != nil || len(docs) != 1 || docs[0].Chunks != 2 || docs[0].Title != "guide" {
		t.Fatalf("docs = %+v err=%v", docs, err)
	}
	chunks, err := db.KBChunks(ctx, []int64{kb.ID})
	if err != nil || len(chunks) != 2 || len(chunks[0].Embedding) != 2 || chunks[0].DocTitle != "guide" {
		t.Fatalf("chunks = %+v err=%v", chunks, err)
	}
	if Cosine([]float32{1, 0}, []float32{1, 0}) < 0.999 || Cosine(nil, []float32{1}) != 0 {
		t.Fatal("cosine broken")
	}
	kbs, err := db.ListKBs(ctx, 1, false)
	if err != nil || len(kbs) != 1 || kbs[0].Documents != 1 || kbs[0].Chunks != 2 {
		t.Fatalf("kbs = %+v err=%v", kbs, err)
	}
	if list, _ := db.ListKBs(ctx, 2, false); len(list) != 0 {
		t.Fatalf("other owner sees %d kbs", len(list))
	}
	if got, err := db.KBByName(ctx, "docs"); err != nil || got.ID != kb.ID {
		t.Fatalf("by name = %+v err=%v", got, err)
	}
	if err := db.DeleteDocument(ctx, kb.ID, id); err != nil {
		t.Fatal(err)
	}
	if chunks, _ := db.KBChunks(ctx, []int64{kb.ID}); len(chunks) != 0 {
		t.Fatalf("chunks after doc delete = %d", len(chunks))
	}
	if err := db.DeleteKB(ctx, kb.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.KBByID(ctx, kb.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted kb err = %v", err)
	}
}

func TestAppSettings(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	if _, ok, err := db.GetSetting(ctx, "allow_registration"); err != nil || ok {
		t.Fatalf("missing setting = (%v, %v)", ok, err)
	}
	if err := db.SetSetting(ctx, "allow_registration", "1"); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := db.GetSetting(ctx, "allow_registration"); err != nil || !ok || v != "1" {
		t.Fatalf("setting = (%q, %v, %v)", v, ok, err)
	}
	if err := db.SetSetting(ctx, "allow_registration", "0"); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := db.GetSetting(ctx, "allow_registration"); err != nil || !ok || v != "0" {
		t.Fatalf("updated setting = (%q, %v, %v)", v, ok, err)
	}
}

func TestAuditLogs(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if err := db.AddAudit(ctx, &AuditEntry{UserID: 1, Actor: "a@example.com", Action: "login", Target: "session", IP: "127.0.0.1"}); err != nil {
			t.Fatal(err)
		}
	}
	rows, total, err := db.ListAudit(ctx, 2, 0)
	if err != nil || total != 3 || len(rows) != 2 || rows[0].ID <= rows[1].ID {
		t.Fatalf("audit rows=%d total=%d err=%v", len(rows), total, err)
	}
}
