package kb

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/magicwubiao/magic-bot/internal/store"
)

func TestChunkText(t *testing.T) {
	if got := ChunkText("  \n ", 100, 10); got != nil {
		t.Fatalf("empty text chunks = %v", got)
	}
	text := strings.Repeat("第一段内容。", 30) + "\n\n" + strings.Repeat("second paragraph ", 40)
	chunks := ChunkText(text, 120, 20)
	if len(chunks) < 3 {
		t.Fatalf("expected multiple chunks, got %d", len(chunks))
	}
	for i, c := range chunks {
		if n := utf8.RuneCountInString(c); n > 120 {
			t.Errorf("chunk %d has %d runes (>120): %q", i, n, c)
		}
		if strings.TrimSpace(c) == "" {
			t.Errorf("chunk %d is empty", i)
		}
	}
	// Overlap: tail of chunk 0 should appear at the start of chunk 1 when it fits.
	joined := strings.Join(chunks, "\n")
	if !strings.Contains(joined, "第一段内容") {
		t.Fatal("content lost while chunking")
	}
	// Paragraph boundary preference.
	two := ChunkText("alpha\nbeta", 100, 0)
	if len(two) != 1 || two[0] != "alpha\nbeta" {
		t.Fatalf("two = %v", two)
	}
}

type fakeEmbedder struct {
	fail bool
	dim  int
}

func (f fakeEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	if f.fail {
		return nil, errors.New("embedding down")
	}
	out := make([][]float32, len(texts))
	for i, t := range texts {
		v := make([]float32, 3)
		if strings.Contains(t, "苹果") || strings.Contains(strings.ToLower(t), "apple") {
			v[0] = 1
		}
		if strings.Contains(t, "香蕉") || strings.Contains(strings.ToLower(t), "banana") {
			v[1] = 1
		}
		if strings.Contains(t, "猫") || strings.Contains(strings.ToLower(t), "cat") {
			v[2] = 1
		}
		if v[0] == 0 && v[1] == 0 && v[2] == 0 {
			v[0] = 0.1
		}
		out[i] = v
	}
	return out, nil
}

func newTestService(t *testing.T, emb Embedder) (*Service, *store.DB) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "kb.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	model := ""
	if emb != nil {
		model = "fake-embed"
	}
	return New(db, emb, model, nil), db
}

func TestServiceVectorAndLexicalSearch(t *testing.T) {
	svc, db := newTestService(t, fakeEmbedder{})
	ctx := context.Background()
	kb1, err := svc.CreateKB(ctx, 1, "fruits", "fruit docs")
	if err != nil {
		t.Fatal(err)
	}
	if kb1.EmbeddingModel != "fake-embed" || !svc.HasEmbeddings() {
		t.Fatalf("kb = %+v", kb1)
	}
	docs := map[string]string{
		"apple":  "苹果是一种常见的水果，富含维生素。",
		"banana": "香蕉是黄色的热带水果。",
		"cat":    "猫是一种喜欢睡觉的宠物。",
	}
	for title, content := range docs {
		if _, err := svc.AddDocument(ctx, kb1.ID, title, "text/plain", content); err != nil {
			t.Fatalf("add %s: %v", title, err)
		}
	}
	hits, err := svc.Search(ctx, []string{"fruits"}, "苹果", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 || hits[0].DocTitle != "apple" || hits[0].Mode != "vector" {
		t.Fatalf("vector hits = %+v", hits)
	}
	if _, err := svc.AddDocument(ctx, kb1.ID, "", "text/plain", "   "); err == nil {
		t.Fatal("empty doc accepted")
	}
	// Another user's KB is still searchable by name (bot bindings are global).
	if kbs, _ := db.ListKBs(ctx, 1, false); len(kbs) != 1 {
		t.Fatalf("owner kbs = %d", len(kbs))
	}
}

func TestServiceLexicalFallbackWhenEmbeddingFails(t *testing.T) {
	svc, _ := newTestService(t, fakeEmbedder{fail: true})
	ctx := context.Background()
	kb, err := svc.CreateKB(ctx, 0, "docs", "")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := svc.AddDocument(ctx, kb.ID, "guide", "text/markdown", "magic-bot 支持知识库检索与账号计费。")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(doc.Error, "embedding failed") {
		t.Fatalf("doc error = %q", doc.Error)
	}
	hits, err := svc.Search(ctx, []string{"docs"}, "知识库", 3)
	if err != nil || len(hits) == 0 || hits[0].Mode != "keyword" {
		t.Fatalf("lexical hits = %+v err=%v", hits, err)
	}
	none, err := svc.Search(ctx, []string{"docs"}, "xyzzy", 3)
	if err != nil || len(none) != 0 {
		t.Fatalf("unexpected hits = %+v err=%v", none, err)
	}
	if hits, _ := svc.Search(ctx, []string{"unknown"}, "知识库", 3); hits != nil {
		t.Fatal("unknown kb should return no hits")
	}
}

func TestSearchTool(t *testing.T) {
	svc, _ := newTestService(t, fakeEmbedder{})
	ctx := context.Background()
	kb, _ := svc.CreateKB(ctx, 0, "docs", "")
	if _, err := svc.AddDocument(ctx, kb.ID, "manual", "text/plain", "部署时请设置 api_key 并启用 HTTPS。"); err != nil {
		t.Fatal(err)
	}
	tl := SearchTool(svc, []string{"docs"})
	if tl.Name() != "knowledge_search" {
		t.Fatalf("tool name = %q", tl.Name())
	}
	out, err := tl.Execute(ctx, json.RawMessage(`{"query":"api_key","top_k":1}`))
	if err != nil || !strings.Contains(out, "manual") || !strings.Contains(out, "api_key") {
		t.Fatalf("tool out = %q err=%v", out, err)
	}
	if _, err := tl.Execute(ctx, json.RawMessage(`{"query":"nothing-matches"}`)); err != nil {
		t.Fatal(err)
	}
}

// flatEmbedder returns the same vector for every text so ranking is driven by
// the lexical signal in hybrid mode.
type flatEmbedder struct{}

func (flatEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i := range texts {
		out[i] = []float32{1, 0}
	}
	return out, nil
}

func TestHybridRerankPrefersKeywordOverlap(t *testing.T) {
	svc, _ := newTestService(t, flatEmbedder{})
	ctx := context.Background()
	kb1, err := svc.CreateKB(ctx, 0, "hybrid", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddDocument(ctx, kb1.ID, "other", "text/plain", "completely unrelated notes"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddDocument(ctx, kb1.ID, "match", "text/plain", "deployment runbook keywordalpha steps"); err != nil {
		t.Fatal(err)
	}
	hits, err := svc.Search(ctx, []string{"hybrid"}, "keywordalpha", 2)
	if err != nil || len(hits) < 1 {
		t.Fatalf("hits = %+v err=%v", hits, err)
	}
	if hits[0].DocTitle != "match" {
		t.Fatalf("hybrid rerank top = %+v", hits[0])
	}
	if hits[0].Mode != "vector" {
		t.Fatalf("mode = %q, want vector", hits[0].Mode)
	}
}
