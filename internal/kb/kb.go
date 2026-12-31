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
	"strconv"
	"strings"
	"sync"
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

	mu    sync.Mutex
	cache map[string]*searchCacheEntry
}

// searchCacheEntry caches the chunks and ANN index of a set of knowledge
// bases to avoid reloading every embedding from SQLite on each query.
type searchCacheEntry struct {
	builtAt time.Time
	chunks  []store.KBChunk
	index   *vectorIndex
}

// New creates a knowledge base service. embedder may be nil; in that case
// search falls back to keyword matching.
func New(db *store.DB, embedder Embedder, embeddingModel string, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{db: db, embedder: embedder, embedName: strings.TrimSpace(embeddingModel), log: logger, cache: map[string]*searchCacheEntry{}}
}

// Invalidate drops cached search indexes; call after documents or knowledge
// bases are deleted so the next query rebuilds from SQLite.
func (s *Service) Invalidate() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.cache = map[string]*searchCacheEntry{}
	s.mu.Unlock()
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
	s.Invalidate()
	return doc, nil
}

// UpdateDocument re-chunks (and re-embeds) an existing document, keeping its
// id and creation time.
func (s *Service) UpdateDocument(ctx context.Context, kbID, docID int64, title, mime, content string) (*store.Document, error) {
	content = strings.TrimSpace(strings.ReplaceAll(content, "\r\n", "\n"))
	if content == "" {
		return nil, fmt.Errorf("%w: document content is required", ErrInvalid)
	}
	doc, err := s.db.DocumentByID(ctx, kbID, docID)
	if err != nil {
		return nil, err
	}
	chunks := ChunkText(content, DefaultChunkRunes, DefaultChunkOverlap)
	if len(chunks) == 0 {
		return nil, fmt.Errorf("%w: document has no indexable text", ErrInvalid)
	}
	if len(chunks) > maxChunksPerDocument {
		return nil, fmt.Errorf("%w: document is too large (%d chunks, limit %d)", ErrInvalid, len(chunks), maxChunksPerDocument)
	}
	if strings.TrimSpace(title) != "" {
		doc.Title = strings.TrimSpace(title)
	}
	if strings.TrimSpace(mime) != "" {
		doc.Mime = strings.TrimSpace(mime)
	}
	doc.Content = content
	doc.Size = int64(len(content))
	doc.Status = "ready"
	doc.Error = ""
	var vectors [][]float32
	if s.HasEmbeddings() {
		start := time.Now()
		v, err := s.embedChunks(ctx, chunks)
		if err != nil {
			s.log.Warn("embedding failed, storing chunks without vectors", "kb_id", kbID, "title", doc.Title, "err", err)
			doc.Error = "embedding failed: " + err.Error()
		} else {
			vectors = v
			s.log.Info("embedded document", "kb_id", kbID, "chunks", len(chunks), "elapsed_ms", time.Since(start).Milliseconds())
		}
	}
	if err := s.db.ReplaceDocument(ctx, doc, chunks, vectors); err != nil {
		return nil, err
	}
	s.Invalidate()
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
	cacheKey := buildCacheKey(ids)
	s.mu.Lock()
	ce := s.cache[cacheKey]
	s.mu.Unlock()
	if ce == nil || time.Since(ce.builtAt) > 2*time.Minute {
		chunks, err := s.db.KBChunks(ctx, ids)
		if err != nil {
			return nil, err
		}
		if len(chunks) == 0 {
			return nil, nil
		}
		ce = &searchCacheEntry{builtAt: time.Now(), chunks: chunks, index: buildVectorIndex(chunks)}
		s.mu.Lock()
		if s.cache == nil {
			s.cache = map[string]*searchCacheEntry{}
		}
		s.cache[cacheKey] = ce
		s.mu.Unlock()
	}
	chunks := ce.chunks
	var qvec []float32
	if s.HasEmbeddings() {
		if vecs, err := s.embedder.Embed(ctx, []string{query}); err == nil && len(vecs) == 1 {
			qvec = vecs[0]
		} else if err != nil {
			s.log.Warn("query embedding failed, using keyword search", "err", err)
		}
	}
	qterms := terms(query)
	lexScores := make([]float64, len(chunks))
	if len(qterms) > 0 {
		for i := range chunks {
			lexScores[i] = lexicalScore(qterms, chunks[i].Content, chunks[i].DocTitle)
		}
	}

	// ANN candidates from the vector index (when a compatible query vector is
	// available). Lexical leaders are always added so hybrid ranking still
	// rescues exact keyword matches that ANN missed.
	vecScores := map[int]float64{}
	if ce.index != nil && len(qvec) == ce.index.dims {
		if qn, ok := normalizeVec(qvec); ok {
			annTop := topK * 8
			if annTop < 64 {
				annTop = 64
			}
			for _, e := range ce.index.search(qn, annTop) {
				if e.score < 0 {
					e.score = 0
				}
				vecScores[e.chunkIdx] = e.score
			}
		}
	}
	candidates := make(map[int]struct{}, len(vecScores)+topK*4)
	for i := range vecScores {
		candidates[i] = struct{}{}
	}
	if len(lexScores) > 0 {
		type lexItem struct {
			idx   int
			score float64
		}
		lead := make([]lexItem, 0)
		for i, lx := range lexScores {
			if lx > 0 {
				lead = append(lead, lexItem{idx: i, score: lx})
			}
		}
		lexTop := topK * 4
		if lexTop < 20 {
			lexTop = 20
		}
		if len(lead) > lexTop {
			sort.SliceStable(lead, func(i, j int) bool { return lead[i].score > lead[j].score })
			lead = lead[:lexTop]
		}
		for _, l := range lead {
			candidates[l.idx] = struct{}{}
		}
	}

	hits := make([]Hit, 0, len(candidates))
	for idx := range candidates {
		c := chunks[idx]
		lex := lexScores[idx]
		vec, hasVec := vecScores[idx]
		var score float64
		mode := ""
		if hasVec {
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

func buildCacheKey(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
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
