// Package kb implements retrieval-augmented generation over uploaded
// documents: text chunking, embedding (optional) and hybrid vector/keyword
// search backed by the SQLite store.
package kb

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/magicwubiao/magic-bot/internal/store"
)

const (
	// DefaultChunkRunes is the target size of one chunk.
	DefaultChunkRunes = 800
	// DefaultChunkOverlap is the overlap between adjacent chunks.
	DefaultChunkOverlap = 120
	// maxChunksPerDocument bounds ingestion cost.
	maxChunksPerDocument = 600
	embedBatchSize       = 32
)

// ErrInvalid marks invalid ingestion input (empty name/content, oversized
// documents). The wrapped message is safe to show to callers.
var ErrInvalid = errors.New("invalid input")

// Embedder converts texts into vectors. Implementations call an
// OpenAI-compatible /embeddings endpoint.
type Embedder interface {
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

// Service manages knowledge bases on top of the store.
type Service struct {
	db        *store.DB
	embedder  Embedder
	embedName string
	log       *slog.Logger
}

// New creates a knowledge base service. embedder may be nil; in that case
// search falls back to keyword matching.
func New(db *store.DB, embedder Embedder, embeddingModel string, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{db: db, embedder: embedder, embedName: strings.TrimSpace(embeddingModel), log: logger}
}

// HasEmbeddings reports whether semantic vectors are produced on ingest.
func (s *Service) HasEmbeddings() bool {
	return s != nil && s.embedder != nil && s.embedName != ""
}

// EmbeddingModel returns the configured embedding model ("" if disabled).
func (s *Service) EmbeddingModel() string {
	if s == nil {
		return ""
	}
	return s.embedName
}

// CreateKB creates a knowledge base.
func (s *Service) CreateKB(ctx context.Context, ownerID int64, name, description string) (*store.KnowledgeBase, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("%w: name is required", ErrInvalid)
	}
	model := ""
	if s.HasEmbeddings() {
		model = s.embedName
	}
	return s.db.CreateKB(ctx, ownerID, name, strings.TrimSpace(description), model)
}

// AddDocument chunks and (when embeddings are configured) vectorizes content.
func (s *Service) AddDocument(ctx context.Context, kbID int64, title, mime, content string) (*store.Document, error) {
	content = strings.TrimSpace(strings.ReplaceAll(content, "\r\n", "\n"))
	if content == "" {
		return nil, fmt.Errorf("%w: document content is required", ErrInvalid)
	}
	if _, err := s.db.KBByID(ctx, kbID); err != nil {
		return nil, err
	}
	chunks := ChunkText(content, DefaultChunkRunes, DefaultChunkOverlap)
	if len(chunks) == 0 {
		return nil, fmt.Errorf("%w: document has no indexable text", ErrInvalid)
	}
	if len(chunks) > maxChunksPerDocument {
		return nil, fmt.Errorf("%w: document is too large (%d chunks, limit %d)", ErrInvalid, len(chunks), maxChunksPerDocument)
	}
	if strings.TrimSpace(title) == "" {
		title = "untitled"
	}
	doc := &store.Document{KBID: kbID, Title: strings.TrimSpace(title), Mime: mime, Size: int64(len(content)), Content: content}
	var vectors [][]float32
	if s.HasEmbeddings() {
		start := time.Now()
		v, err := s.embedChunks(ctx, chunks)
		if err != nil {
			// Keep the document searchable through keyword matching.
			s.log.Warn("embedding failed, storing chunks without vectors", "kb_id", kbID, "title", title, "err", err)
			doc.Error = "embedding failed: " + err.Error()
		} else {
			vectors = v
			s.log.Info("embedded document", "kb_id", kbID, "chunks", len(chunks), "elapsed_ms", time.Since(start).Milliseconds())
		}
	}
	if _, err := s.db.AddDocument(ctx, doc, chunks, vectors); err != nil {
		return nil, err
	}
	return doc, nil
}

func (s *Service) embedChunks(ctx context.Context, chunks []string) ([][]float32, error) {
	out := make([][]float32, len(chunks))
	for start := 0; start < len(chunks); start += embedBatchSize {
		end := start + embedBatchSize
		if end > len(chunks) {
			end = len(chunks)
		}
		vecs, err := s.embedder.Embed(ctx, chunks[start:end])
		if err != nil {
			return nil, err
		}
		if len(vecs) != end-start {
			return nil, fmt.Errorf("embedding count mismatch: got %d want %d", len(vecs), end-start)
		}
		copy(out[start:end], vecs)
	}
	return out, nil
}

// Hit is one search result.
type Hit struct {
	KBName   string  `json:"kb"`
	DocID    int64   `json:"doc_id"`
	DocTitle string  `json:"title"`
	ChunkSeq int     `json:"chunk"`
	Content  string  `json:"content"`
	Score    float64 `json:"score"`
	Mode     string  `json:"mode"` // "vector" or "keyword"
}

// Search queries the named knowledge bases and returns the best chunks.
func (s *Service) Search(ctx context.Context, kbNames []string, query string, topK int) ([]Hit, error) {
	query = strings.TrimSpace(query)
	if query == "" || len(kbNames) == 0 {
		return nil, nil
	}
	if topK <= 0 {
		topK = 5
	}
	if topK > 20 {
		topK = 20
	}
	var kbs []*store.KnowledgeBase
	for _, name := range kbNames {
		kb, err := s.db.KBByName(ctx, strings.TrimSpace(name))
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			return nil, err
		}
		kbs = append(kbs, kb)
	}
	if len(kbs) == 0 {
		return nil, nil
	}
	ids := make([]int64, 0, len(kbs))
	names := make(map[int64]string, len(kbs))
	for _, k := range kbs {
		ids = append(ids, k.ID)
		names[k.ID] = k.Name
	}
	chunks, err := s.db.KBChunks(ctx, ids)
	if err != nil {
		return nil, err
	}
	if len(chunks) == 0 {
		return nil, nil
	}
	var qvec []float32
	if s.HasEmbeddings() {
		if vecs, err := s.embedder.Embed(ctx, []string{query}); err == nil && len(vecs) == 1 {
			qvec = vecs[0]
		} else if err != nil {
			s.log.Warn("query embedding failed, using keyword search", "err", err)
		}
	}
	qterms := terms(query)
	hits := make([]Hit, 0)
	for _, c := range chunks {
		lex := lexicalScore(qterms, c.Content, c.DocTitle)
		var score float64
		mode := ""
		if len(qvec) > 0 && len(c.Embedding) == len(qvec) {
			vec := store.Cosine(qvec, c.Embedding)
			if vec < 0 {
				vec = 0
			}
			// Hybrid re-rank: semantic similarity dominates while exact term
			// overlap boosts relevant chunks and rescues weak vectors.
			score = 0.7*vec + 0.3*lex
			mode = "vector"
		} else if lex > 0 {
			score = lex
			mode = "keyword"
		}
		if score <= 0 {
			continue
		}
		hits = append(hits, Hit{
			KBName: names[c.KBID], DocID: c.DocID, DocTitle: c.DocTitle,
			ChunkSeq: c.Seq, Content: c.Content, Score: score, Mode: mode,
		})
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
	if len(hits) > topK {
		hits = hits[:topK]
	}
	return hits, nil
}

// lexicalScore measures query-term coverage of a chunk (0..1).
func lexicalScore(qterms map[string]struct{}, content, title string) float64 {
	if len(qterms) == 0 {
		return 0
	}
	text := strings.ToLower(content)
	titleLower := strings.ToLower(title)
	matched := 0
	for term := range qterms {
		if strings.Contains(text, term) || strings.Contains(titleLower, term) {
			matched++
		}
	}
	if matched == 0 {
		return 0
	}
	return 0.5*float64(matched)/float64(len(qterms)) + 0.1
}

// terms extracts lowercase word tokens plus CJK bigrams from s.
func terms(s string) map[string]struct{} {
	out := make(map[string]struct{})
	s = strings.ToLower(strings.TrimSpace(s))
	var word []rune
	flushWord := func() {
		if len(word) >= 2 {
			out[string(word)] = struct{}{}
		}
		word = word[:0]
	}
	var cjk []rune
	flushCJK := func() {
		for i := 0; i+1 < len(cjk); i++ {
			out[string(cjk[i:i+2])] = struct{}{}
		}
		cjk = cjk[:0]
	}
	for _, r := range s {
		switch {
		case unicode.Is(unicode.Han, r):
			flushWord()
			cjk = append(cjk, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			flushCJK()
			word = append(word, r)
		default:
			flushWord()
			flushCJK()
		}
	}
	flushWord()
	flushCJK()
	return out
}
