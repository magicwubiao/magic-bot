package store

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"time"
)

// KnowledgeBase is a searchable document collection.
type KnowledgeBase struct {
	ID             int64     `json:"id"`
	OwnerID        int64     `json:"owner_id"`
	Name           string    `json:"name"`
	Description    string    `json:"description"`
	EmbeddingModel string    `json:"embedding_model"`
	Documents      int       `json:"documents"`
	Chunks         int       `json:"chunks"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// Document is one file/text stored in a knowledge base.
type Document struct {
	ID        int64     `json:"id"`
	KBID      int64     `json:"kb_id"`
	Title     string    `json:"title"`
	Mime      string    `json:"mime"`
	Size      int64     `json:"size"`
	Content   string    `json:"content,omitempty"`
	Chunks    int       `json:"chunks"`
	Status    string    `json:"status"`
	Error     string    `json:"error,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// KBChunk is a slice of a document with its optional embedding vector.
type KBChunk struct {
	ID        int64
	KBID      int64
	DocID     int64
	Seq       int
	Content   string
	DocTitle  string
	Embedding []float32
}

// CreateKB inserts a knowledge base. Name must be unique.
func (d *DB) CreateKB(ctx context.Context, ownerID int64, name, description, embeddingModel string) (*KnowledgeBase, error) {
	now := d.now().UTC()
	res, err := d.ExecContext(ctx,
		`INSERT INTO knowledge_bases (owner_id, name, description, embedding_model, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
		ownerID, name, description, embeddingModel, formatTime(now), formatTime(now))
	if err != nil {
		if isUniqueErr(err) {
			return nil, ErrConflict
		}
		return nil, fmt.Errorf("store: create kb: %w", err)
	}
	id, _ := res.LastInsertId()
	return &KnowledgeBase{ID: id, OwnerID: ownerID, Name: name, Description: description, EmbeddingModel: embeddingModel, CreatedAt: now, UpdatedAt: now}, nil
}

const kbColumns = `k.id, k.owner_id, k.name, k.description, k.embedding_model, k.created_at, k.updated_at,
	(SELECT COUNT(*) FROM kb_documents d WHERE d.kb_id = k.id),
	(SELECT COALESCE(SUM(d.chunks), 0) FROM kb_documents d WHERE d.kb_id = k.id)`

func scanKB(row rowScanner) (*KnowledgeBase, error) {
	var kb KnowledgeBase
	var created, updated string
	if err := row.Scan(&kb.ID, &kb.OwnerID, &kb.Name, &kb.Description, &kb.EmbeddingModel, &created, &updated, &kb.Documents, &kb.Chunks); err != nil {
		return nil, err
	}
	kb.CreatedAt = parseTime(created)
	kb.UpdatedAt = parseTime(updated)
	return &kb, nil
}

// ListKBs lists knowledge bases. When ownerID > 0 only that owner's bases are
// returned; ownerID == 0 with all=true returns every base.
func (d *DB) ListKBs(ctx context.Context, ownerID int64, all bool) ([]KnowledgeBase, error) {
	q := `SELECT ` + kbColumns + ` FROM knowledge_bases k`
	var args []any
	if !all && ownerID > 0 {
		q += ` WHERE k.owner_id = ?`
		args = append(args, ownerID)
	} else if !all {
		q += ` WHERE k.owner_id = 0`
	}
	q += ` ORDER BY k.id`
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list kb: %w", err)
	}
	defer rows.Close()
	out := []KnowledgeBase{}
	for rows.Next() {
		kb, err := scanKB(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan kb: %w", err)
		}
		out = append(out, *kb)
	}
	return out, rows.Err()
}

// KBByID returns one knowledge base.
func (d *DB) KBByID(ctx context.Context, id int64) (*KnowledgeBase, error) {
	kb, err := scanKB(d.QueryRowContext(ctx, `SELECT `+kbColumns+` FROM knowledge_bases k WHERE k.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: kb by id: %w", err)
	}
	return kb, nil
}

// KBByName returns one knowledge base by unique name.
func (d *DB) KBByName(ctx context.Context, name string) (*KnowledgeBase, error) {
	kb, err := scanKB(d.QueryRowContext(ctx, `SELECT `+kbColumns+` FROM knowledge_bases k WHERE k.name = ?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: kb by name: %w", err)
	}
	return kb, nil
}

// UpdateKB renames a knowledge base and/or changes its description.
func (d *DB) UpdateKB(ctx context.Context, id int64, name, description string) (*KnowledgeBase, error) {
	now := d.now().UTC()
	res, err := d.ExecContext(ctx,
		`UPDATE knowledge_bases SET name = ?, description = ?, updated_at = ? WHERE id = ?`,
		name, description, formatTime(now), id)
	if err != nil {
		if isUniqueErr(err) {
			return nil, ErrConflict
		}
		return nil, fmt.Errorf("store: update kb: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return d.KBByID(ctx, id)
}

// DeleteKB removes a knowledge base and its documents/chunks.
func (d *DB) DeleteKB(ctx context.Context, id int64) error {
	res, err := d.ExecContext(ctx, `DELETE FROM knowledge_bases WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: delete kb: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// AddDocument inserts a document and its chunks in one transaction. chunks and
// embeddings are parallel slices; embeddings may be nil or contain nil entries.
func (d *DB) AddDocument(ctx context.Context, doc *Document, chunks []string, embeddings [][]float32) (int64, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: add document: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	now := d.now().UTC()
	if doc.Status == "" {
		doc.Status = "ready"
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO kb_documents (kb_id, title, mime, size, content, chunks, status, error, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		doc.KBID, doc.Title, doc.Mime, doc.Size, doc.Content, len(chunks), doc.Status, doc.Error, formatTime(now))
	if err != nil {
		return 0, fmt.Errorf("store: insert document: %w", err)
	}
	docID, _ := res.LastInsertId()
	for i, c := range chunks {
		var vec []byte
		if i < len(embeddings) && len(embeddings[i]) > 0 {
			vec = encodeVector(embeddings[i])
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO kb_chunks (kb_id, doc_id, seq, content, embedding, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
			doc.KBID, docID, i, c, vec, formatTime(now)); err != nil {
			return 0, fmt.Errorf("store: insert chunk: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE knowledge_bases SET updated_at = ? WHERE id = ?`, formatTime(now), doc.KBID); err != nil {
		return 0, fmt.Errorf("store: touch kb: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: commit document: %w", err)
	}
	doc.ID = docID
	doc.Chunks = len(chunks)
	doc.CreatedAt = now
	return docID, nil
}

// ListDocuments lists the documents of a knowledge base (without content).
func (d *DB) ListDocuments(ctx context.Context, kbID int64) ([]Document, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT id, kb_id, title, mime, size, chunks, status, error, created_at FROM kb_documents WHERE kb_id = ? ORDER BY id DESC`, kbID)
	if err != nil {
		return nil, fmt.Errorf("store: list documents: %w", err)
	}
	defer rows.Close()
	out := []Document{}
	for rows.Next() {
		var doc Document
		var created string
		if err := rows.Scan(&doc.ID, &doc.KBID, &doc.Title, &doc.Mime, &doc.Size, &doc.Chunks, &doc.Status, &doc.Error, &created); err != nil {
			return nil, fmt.Errorf("store: scan document: %w", err)
		}
		doc.CreatedAt = parseTime(created)
		out = append(out, doc)
	}
	return out, rows.Err()
}

// DocumentByID returns one document including its stored text content.
func (d *DB) DocumentByID(ctx context.Context, kbID, docID int64) (*Document, error) {
	var doc Document
	var created string
	err := d.QueryRowContext(ctx,
		`SELECT id, kb_id, title, mime, size, content, chunks, status, error, created_at FROM kb_documents WHERE id = ? AND kb_id = ?`,
		docID, kbID).Scan(&doc.ID, &doc.KBID, &doc.Title, &doc.Mime, &doc.Size, &doc.Content, &doc.Chunks, &doc.Status, &doc.Error, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get document: %w", err)
	}
	doc.CreatedAt = parseTime(created)
	return &doc, nil
}

// ReplaceDocument updates a document's metadata/content and swaps its chunks
// (and embeddings) in a single transaction. The document id is preserved.
func (d *DB) ReplaceDocument(ctx context.Context, doc *Document, chunks []string, embeddings [][]float32) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: replace document: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	now := d.now().UTC()
	if doc.Status == "" {
		doc.Status = "ready"
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE kb_documents SET title = ?, mime = ?, size = ?, content = ?, chunks = ?, status = ?, error = ? WHERE id = ? AND kb_id = ?`,
		doc.Title, doc.Mime, doc.Size, doc.Content, len(chunks), doc.Status, doc.Error, doc.ID, doc.KBID)
	if err != nil {
		return fmt.Errorf("store: update document: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM kb_chunks WHERE doc_id = ?`, doc.ID); err != nil {
		return fmt.Errorf("store: clear chunks: %w", err)
	}
	for i, c := range chunks {
		var vec []byte
		if i < len(embeddings) && len(embeddings[i]) > 0 {
			vec = encodeVector(embeddings[i])
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO kb_chunks (kb_id, doc_id, seq, content, embedding, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
			doc.KBID, doc.ID, i, c, vec, formatTime(now)); err != nil {
			return fmt.Errorf("store: insert chunk: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE knowledge_bases SET updated_at = ? WHERE id = ?`, formatTime(now), doc.KBID); err != nil {
		return fmt.Errorf("store: touch kb: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit document: %w", err)
	}
	doc.Chunks = len(chunks)
	return nil
}

// DeleteDocument removes one document and its chunks.
func (d *DB) DeleteDocument(ctx context.Context, kbID, docID int64) error {
	res, err := d.ExecContext(ctx, `DELETE FROM kb_documents WHERE id = ? AND kb_id = ?`, docID, kbID)
	if err != nil {
		return fmt.Errorf("store: delete document: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// KBChunks returns all chunks of the given knowledge bases, most recent
// documents first. kbIDs must be non-empty.
func (d *DB) KBChunks(ctx context.Context, kbIDs []int64) ([]KBChunk, error) {
	if len(kbIDs) == 0 {
		return nil, nil
	}
	ph := make([]byte, 0, len(kbIDs)*2)
	args := make([]any, 0, len(kbIDs))
	for i, id := range kbIDs {
		if i > 0 {
			ph = append(ph, ',')
		}
		ph = append(ph, '?')
		args = append(args, id)
	}
	q := `SELECT c.id, c.kb_id, c.doc_id, c.seq, c.content, d.title, c.embedding
	      FROM kb_chunks c JOIN kb_documents d ON d.id = c.doc_id
	      WHERE c.kb_id IN (` + string(ph) + `) ORDER BY c.doc_id DESC, c.seq`
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: kb chunks: %w", err)
	}
	defer rows.Close()
	var out []KBChunk
	for rows.Next() {
		var c KBChunk
		var vec []byte
		if err := rows.Scan(&c.ID, &c.KBID, &c.DocID, &c.Seq, &c.Content, &c.DocTitle, &vec); err != nil {
			return nil, fmt.Errorf("store: scan chunk: %w", err)
		}
		c.Embedding = decodeVector(vec)
		out = append(out, c)
	}
	return out, rows.Err()
}

func encodeVector(v []float32) []byte {
	b := make([]byte, len(v)*4)
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(f))
	}
	return b
}

func decodeVector(b []byte) []float32 {
	if len(b) == 0 || len(b)%4 != 0 {
		return nil
	}
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return v
}

// Cosines returns the cosine similarity of two equal-length vectors.
func Cosine(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot += x * y
		na += x * x
		nb += y * y
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}
