// Package session persists per-conversation chat history. It supports a
// file-backed store (JSON files, used by tests and small setups) and a
// transactional SQLite-backed store used by the server.
package session

import (
	"crypto/sha1"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Message is one stored chat message.
type Message struct {
	Role    string    `json:"role"`
	Content string    `json:"content"`
	Time    time.Time `json:"time"`
}

// Conversation is the persisted state of one chat thread.
type Conversation struct {
	ID        string    `json:"id"`
	Title     string    `json:"title,omitempty"`
	Messages  []Message `json:"messages"`
	UpdatedAt time.Time `json:"updated_at"`
}

// DisplayTitle returns the user-assigned title when set, otherwise a short
// label derived from the first user message.
func (c *Conversation) DisplayTitle() string {
	if c == nil {
		return ""
	}
	if t := strings.TrimSpace(c.Title); t != "" {
		return t
	}
	return firstUserTitle(c.Messages)
}

// ErrNotFound is returned when a conversation does not exist.
var ErrNotFound = errors.New("session: not found")

// Store is a conversation store. Exactly one backend is active: JSON files
// (dir) or SQLite (db).
type Store struct {
	dir string
	db  *sql.DB
	mu  sync.Mutex
}

// New creates a JSON-file-backed store directory if needed.
func New(dir string) (*Store, error) {
	if dir == "" {
		return nil, errors.New("session: dir is required")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("session: create dir: %w", err)
	}
	return &Store{dir: dir}, nil
}

// NewSQL creates a SQLite-backed store. The database must already contain the
// chat_sessions / chat_messages tables (see internal/store migrations).
func NewSQL(db *sql.DB) *Store {
	return &Store{db: db}
}

// Load reads a conversation. A missing conversation yields an empty one bound
// to id, not an error.
func (s *Store) Load(id string) (*Conversation, error) {
	if id == "" {
		return nil, errors.New("session: id is required")
	}
	if s.db != nil {
		return s.loadSQL(id)
	}
	path := s.path(id)

	s.mu.Lock()
	data, err := os.ReadFile(path)
	s.mu.Unlock()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &Conversation{ID: id}, nil
		}
		return nil, fmt.Errorf("session: read %q: %w", id, err)
	}

	var conv Conversation
	if err := json.Unmarshal(data, &conv); err != nil {
		// Keep the damaged file for inspection and start fresh instead of
		// failing every future turn of this conversation.
		s.mu.Lock()
		_ = os.Rename(path, path+".corrupt")
		s.mu.Unlock()
		return &Conversation{ID: id}, nil
	}
	conv.ID = id
	return &conv, nil
}

func (s *Store) loadSQL(id string) (*Conversation, error) {
	var updated, title string
	err := s.db.QueryRow(`SELECT updated_at, title FROM chat_sessions WHERE id = ?`, id).Scan(&updated, &title)
	if errors.Is(err, sql.ErrNoRows) {
		return &Conversation{ID: id}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("session: load %q: %w", id, err)
	}
	rows, err := s.db.Query(`SELECT role, content, created_at FROM chat_messages WHERE session_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, fmt.Errorf("session: load messages %q: %w", id, err)
	}
	defer rows.Close()
	conv := &Conversation{ID: id, Title: title, UpdatedAt: parseSQLTime(updated)}
	for rows.Next() {
		var m Message
		var created string
		if err := rows.Scan(&m.Role, &m.Content, &created); err != nil {
			return nil, fmt.Errorf("session: scan message %q: %w", id, err)
		}
		m.Time = parseSQLTime(created)
		conv.Messages = append(conv.Messages, m)
	}
	return conv, rows.Err()
}

// Save writes the conversation. File backend writes atomically (temp file +
// rename); SQL backend replaces the conversation in one transaction.
func (s *Store) Save(conv *Conversation) error {
	if conv == nil || conv.ID == "" {
		return errors.New("session: conversation id is required")
	}
	if s.db != nil {
		return s.saveSQL(conv)
	}
	data, err := json.MarshalIndent(conv, "", "  ")
	if err != nil {
		return fmt.Errorf("session: encode %q: %w", conv.ID, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	tmp, err := os.CreateTemp(s.dir, "conv-*.tmp")
	if err != nil {
		return fmt.Errorf("session: create temp file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("session: write %q: %w", conv.ID, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("session: close temp file: %w", err)
	}
	if err := os.Rename(tmpName, s.path(conv.ID)); err != nil {
		return fmt.Errorf("session: commit %q: %w", conv.ID, err)
	}
	return nil
}

type sqlMessageKey struct {
	role    string
	content string
}

// saveSQL persists conv incrementally: it finds the overlap between the stored
// tail and the new message prefix (so normal append-only turns insert just the
// new tail and head-trimming deletes only the dropped prefix) and rewrites only
// the changed portion.
func (s *Store) saveSQL(conv *Conversation) error {
	bot, convID := splitKey(conv.ID)
	updated := conv.UpdatedAt
	if updated.IsZero() {
		updated = time.Now()
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("session: begin %q: %w", conv.ID, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(
		`INSERT INTO chat_sessions (id, bot, conv_id, updated_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET updated_at = excluded.updated_at`,
		conv.ID, bot, convID, formatSQLTime(updated)); err != nil {
		return fmt.Errorf("session: upsert %q: %w", conv.ID, err)
	}

	rows, err := tx.Query(`SELECT id, role, content FROM chat_messages WHERE session_id = ? ORDER BY id`, conv.ID)
	if err != nil {
		return fmt.Errorf("session: load messages %q: %w", conv.ID, err)
	}
	var oldIDs []int64
	var oldKeys []sqlMessageKey
	for rows.Next() {
		var id int64
		var k sqlMessageKey
		if err := rows.Scan(&id, &k.role, &k.content); err != nil {
			rows.Close()
			return fmt.Errorf("session: scan messages %q: %w", conv.ID, err)
		}
		oldIDs = append(oldIDs, id)
		oldKeys = append(oldKeys, k)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("session: messages %q: %w", conv.ID, err)
	}
	rows.Close()

	newKeys := make([]sqlMessageKey, len(conv.Messages))
	for i, m := range conv.Messages {
		newKeys[i] = sqlMessageKey{role: m.Role, content: m.Content}
	}
	k := messageOverlap(oldKeys, newKeys)
	keep := len(oldKeys) - k
	if keep > 0 {
		// Delete the oldest rows that are no longer part of the conversation.
		if k == 0 {
			if _, err := tx.Exec(`DELETE FROM chat_messages WHERE session_id = ?`, conv.ID); err != nil {
				return fmt.Errorf("session: clear messages %q: %w", conv.ID, err)
			}
		} else {
			if _, err := tx.Exec(`DELETE FROM chat_messages WHERE session_id = ? AND id < ?`, conv.ID, oldIDs[keep]); err != nil {
				return fmt.Errorf("session: trim messages %q: %w", conv.ID, err)
			}
		}
	}
	for _, m := range conv.Messages[k:] {
		t := m.Time
		if t.IsZero() {
			t = updated
		}
		if _, err := tx.Exec(
			`INSERT INTO chat_messages (session_id, role, content, created_at) VALUES (?, ?, ?, ?)`,
			conv.ID, m.Role, m.Content, formatSQLTime(t)); err != nil {
			return fmt.Errorf("session: insert message %q: %w", conv.ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("session: commit %q: %w", conv.ID, err)
	}
	return nil
}

// messageOverlap returns the length k of the longest suffix of old that equals
// the first k elements of next.
func messageOverlap(old, next []sqlMessageKey) int {
	maxK := len(old)
	if len(next) < maxK {
		maxK = len(next)
	}
	for k := maxK; k > 0; k-- {
		match := true
		base := len(old) - k
		for i := 0; i < k; i++ {
			if old[base+i] != next[i] {
				match = false
				break
			}
		}
		if match {
			return k
		}
	}
	return 0
}

// List loads all stored conversations whose id starts with prefix.
func (s *Store) List(prefix string) ([]*Conversation, error) {
	if s.db != nil {
		return s.listSQL(prefix)
	}
	s.mu.Lock()
	entries, err := os.ReadDir(s.dir)
	s.mu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("session: list: %w", err)
	}
	var out []*Conversation
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.dir, e.Name()))
		if err != nil {
			continue
		}
		var conv Conversation
		if err := json.Unmarshal(data, &conv); err != nil || conv.ID == "" {
			continue
		}
		if prefix == "" || strings.HasPrefix(conv.ID, prefix) {
			c := conv
			out = append(out, &c)
		}
	}
	return out, nil
}

func (s *Store) listSQL(prefix string) ([]*Conversation, error) {
	rows, err := s.db.Query(
		`SELECT s.id, s.updated_at, COALESCE(m.role, ''), COALESCE(m.content, ''), COALESCE(m.created_at, '')
		 FROM chat_sessions s LEFT JOIN chat_messages m ON m.session_id = s.id
		 WHERE substr(s.id, 1, length(?)) = ?
		 ORDER BY s.updated_at DESC, s.id, m.id`, prefix, prefix)
	if err != nil {
		return nil, fmt.Errorf("session: list: %w", err)
	}
	defer rows.Close()
	var out []*Conversation
	byID := map[string]*Conversation{}
	for rows.Next() {
		var id, updated, role, content, created string
		if err := rows.Scan(&id, &updated, &role, &content, &created); err != nil {
			return nil, err
		}
		conv := byID[id]
		if conv == nil {
			conv = &Conversation{ID: id, UpdatedAt: parseSQLTime(updated)}
			byID[id] = conv
			out = append(out, conv)
		}
		if role != "" || content != "" || created != "" {
			conv.Messages = append(conv.Messages, Message{Role: role, Content: content, Time: parseSQLTime(created)})
		}
	}
	return out, rows.Err()
}

// Summary is the lightweight metadata of one stored conversation.
type Summary struct {
	ID        string
	UpdatedAt time.Time
	Messages  int
	// Title is a short, human-readable label derived from the first user
	// message so the console can list conversations by what they are about
	// instead of exposing opaque session ids.
	Title string
}

// titleFromContent turns the first line(s) of a user message into a compact
// single-line label. It strips control whitespace and caps the rune length so
// the sessions API never returns large bodies just to render a list.
func titleFromContent(content string) string {
	s := strings.Join(strings.Fields(content), " ")
	if s == "" {
		return ""
	}
	r := []rune(s)
	if len(r) > 60 {
		return string(r[:60]) + "…"
	}
	return s
}

func firstUserTitle(msgs []Message) string {
	for _, m := range msgs {
		if m.Role != "user" {
			continue
		}
		if t := titleFromContent(m.Content); t != "" {
			return t
		}
	}
	return ""
}

// ListSummaries returns conversation metadata whose id starts with prefix,
// ordered by most recently updated first. limit <= 0 returns all rows after
// offset. The second return value is the total number of matching sessions
// (ignoring limit/offset).
func (s *Store) ListSummaries(prefix string, limit, offset int) ([]Summary, int, error) {
	if s.db == nil {
		convs, err := s.List(prefix)
		if err != nil {
			return nil, 0, err
		}
		sort.SliceStable(convs, func(i, j int) bool { return convs[i].UpdatedAt.After(convs[j].UpdatedAt) })
		total := len(convs)
		if offset < 0 {
			offset = 0
		}
		if offset > total {
			offset = total
		}
		end := total
		if limit > 0 && offset+limit < end {
			end = offset + limit
		}
		out := make([]Summary, 0, end-offset)
		for _, c := range convs[offset:end] {
			out = append(out, Summary{ID: c.ID, UpdatedAt: c.UpdatedAt, Messages: len(c.Messages), Title: c.DisplayTitle()})
		}
		return out, total, nil
	}
	var total int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM chat_sessions WHERE substr(id, 1, length(?)) = ?`, prefix, prefix).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("session: count: %w", err)
	}
	if limit <= 0 {
		rows, err := s.db.Query(
			`SELECT s.id, s.updated_at, (SELECT COUNT(*) FROM chat_messages m WHERE m.session_id = s.id),
			        COALESCE(NULLIF(s.title, ''), (SELECT substr(m.content, 1, 240) FROM chat_messages m WHERE m.session_id = s.id AND m.role = 'user' ORDER BY m.id LIMIT 1), '')
			 FROM chat_sessions s WHERE substr(s.id, 1, length(?)) = ?
			 ORDER BY s.updated_at DESC, s.id LIMIT -1 OFFSET ?`, prefix, prefix, offset)
		if err != nil {
			return nil, 0, fmt.Errorf("session: list summaries: %w", err)
		}
		return scanSummaries(rows, total)
	}
	rows, err := s.db.Query(
		`SELECT s.id, s.updated_at, (SELECT COUNT(*) FROM chat_messages m WHERE m.session_id = s.id),
		        COALESCE(NULLIF(s.title, ''), (SELECT substr(m.content, 1, 240) FROM chat_messages m WHERE m.session_id = s.id AND m.role = 'user' ORDER BY m.id LIMIT 1), '')
		 FROM chat_sessions s WHERE substr(s.id, 1, length(?)) = ?
		 ORDER BY s.updated_at DESC, s.id LIMIT ? OFFSET ?`, prefix, prefix, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("session: list summaries: %w", err)
	}
	return scanSummaries(rows, total)
}

func scanSummaries(rows *sql.Rows, total int) ([]Summary, int, error) {
	defer rows.Close()
	out := []Summary{}
	for rows.Next() {
		var sm Summary
		var updated, rawTitle string
		if err := rows.Scan(&sm.ID, &updated, &sm.Messages, &rawTitle); err != nil {
			return nil, 0, err
		}
		sm.UpdatedAt = parseSQLTime(updated)
		sm.Title = titleFromContent(rawTitle)
		out = append(out, sm)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

// SetTitle assigns a custom display title to an existing conversation. An
// empty title reverts to the derived first-message label.
func (s *Store) SetTitle(id, title string) error {
	if id == "" {
		return errors.New("session: id is required")
	}
	title = strings.TrimSpace(title)
	if s.db != nil {
		res, err := s.db.Exec(`UPDATE chat_sessions SET title = ? WHERE id = ?`, title, id)
		if err != nil {
			return fmt.Errorf("session: set title %q: %w", id, err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	path := s.path(id)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrNotFound
		}
		return fmt.Errorf("session: read %q: %w", id, err)
	}
	var conv Conversation
	if err := json.Unmarshal(data, &conv); err != nil {
		return fmt.Errorf("session: decode %q: %w", id, err)
	}
	conv.ID = id
	conv.Title = title
	raw, err := json.MarshalIndent(&conv, "", "  ")
	if err != nil {
		return fmt.Errorf("session: encode %q: %w", id, err)
	}
	return os.WriteFile(path, raw, 0o644)
}

// SearchSummaries is ListSummaries with a case-insensitive substring filter on
// the conversation title (custom title or first user message).
func (s *Store) SearchSummaries(prefix, query string, limit, offset int) ([]Summary, int, error) {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return s.ListSummaries(prefix, limit, offset)
	}
	if s.db == nil {
		all, _, err := s.ListSummaries(prefix, 0, 0)
		if err != nil {
			return nil, 0, err
		}
		matched := make([]Summary, 0, len(all))
		for _, sm := range all {
			if strings.Contains(strings.ToLower(sm.Title), query) || strings.Contains(strings.ToLower(sm.ID), query) {
				matched = append(matched, sm)
			}
		}
		total := len(matched)
		if offset < 0 {
			offset = 0
		}
		if offset > total {
			offset = total
		}
		end := total
		if limit > 0 && offset+limit < end {
			end = offset + limit
		}
		return matched[offset:end], total, nil
	}
	var total int
	if err := s.db.QueryRow(
		`SELECT COUNT(*) FROM chat_sessions s WHERE substr(s.id, 1, length(?)) = ?
		 AND (LOWER(s.id) LIKE ? OR LOWER(COALESCE(NULLIF(s.title, ''), (SELECT m.content FROM chat_messages m WHERE m.session_id = s.id AND m.role = 'user' ORDER BY m.id LIMIT 1), '')) LIKE ?)`,
		prefix, prefix, "%"+query+"%", "%"+query+"%").Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("session: search count: %w", err)
	}
	if limit <= 0 {
		limit = -1
	}
	rows, err := s.db.Query(
		`SELECT s.id, s.updated_at, (SELECT COUNT(*) FROM chat_messages m WHERE m.session_id = s.id),
		        COALESCE(NULLIF(s.title, ''), (SELECT substr(m.content, 1, 240) FROM chat_messages m WHERE m.session_id = s.id AND m.role = 'user' ORDER BY m.id LIMIT 1), '')
		 FROM chat_sessions s WHERE substr(s.id, 1, length(?)) = ?
		 AND (LOWER(s.id) LIKE ? OR LOWER(COALESCE(NULLIF(s.title, ''), (SELECT m.content FROM chat_messages m WHERE m.session_id = s.id AND m.role = 'user' ORDER BY m.id LIMIT 1), '')) LIKE ?)
		 ORDER BY s.updated_at DESC, s.id LIMIT ? OFFSET ?`,
		prefix, prefix, "%"+query+"%", "%"+query+"%", limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("session: search summaries: %w", err)
	}
	return scanSummaries(rows, total)
}

// Reset deletes the stored history for id. Deleting a missing conversation is
// not an error.
func (s *Store) Reset(id string) error {
	if id == "" {
		return errors.New("session: id is required")
	}
	if s.db != nil {
		tx, err := s.db.Begin()
		if err != nil {
			return fmt.Errorf("session: reset %q: %w", id, err)
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.Exec(`DELETE FROM chat_messages WHERE session_id = ?`, id); err != nil {
			return fmt.Errorf("session: reset %q: %w", id, err)
		}
		if _, err := tx.Exec(`DELETE FROM chat_sessions WHERE id = ?`, id); err != nil {
			return fmt.Errorf("session: reset %q: %w", id, err)
		}
		return tx.Commit()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.Remove(s.path(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("session: reset %q: %w", id, err)
	}
	return nil
}

// ImportLegacyDir migrates JSON conversation files from dir into the SQL
// backend. It is a no-op for file-backed stores or when the database already
// contains conversations. It returns the number of imported conversations.
func (s *Store) ImportLegacyDir(dir string) (int, error) {
	if s.db == nil || dir == "" {
		return 0, nil
	}
	var existing int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM chat_sessions`).Scan(&existing); err != nil {
		return 0, fmt.Errorf("session: count existing: %w", err)
	}
	if existing > 0 {
		return 0, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("session: read legacy dir: %w", err)
	}
	imported := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var conv Conversation
		if err := json.Unmarshal(data, &conv); err != nil || conv.ID == "" {
			continue
		}
		if err := s.saveSQL(&conv); err != nil {
			return imported, err
		}
		imported++
	}
	return imported, nil
}

// path maps an arbitrary conversation id to a safe, collision-resistant filename.
// The readable prefix helps debugging; the hash suffix prevents collisions
// between ids that sanitize to the same prefix.
func (s *Store) path(id string) string {
	const maxPrefix = 40
	prefix := make([]rune, 0, maxPrefix)
	for _, r := range id {
		if len(prefix) >= maxPrefix {
			break
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' || r == '.' {
			prefix = append(prefix, r)
		} else {
			prefix = append(prefix, '_')
		}
	}
	sum := sha1.Sum([]byte(id))
	name := string(prefix) + "_" + hex.EncodeToString(sum[:4])
	return filepath.Join(s.dir, name+".json")
}

func splitKey(key string) (bot, conv string) {
	if i := strings.IndexByte(key, '|'); i >= 0 {
		return key[:i], key[i+1:]
	}
	return "", key
}

func formatSQLTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func parseSQLTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	return time.Time{}
}
