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
	Messages  []Message `json:"messages"`
	UpdatedAt time.Time `json:"updated_at"`
}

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
	var updated string
	err := s.db.QueryRow(`SELECT updated_at FROM chat_sessions WHERE id = ?`, id).Scan(&updated)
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
	conv := &Conversation{ID: id, UpdatedAt: parseSQLTime(updated)}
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
	if _, err := tx.Exec(`DELETE FROM chat_messages WHERE session_id = ?`, conv.ID); err != nil {
		return fmt.Errorf("session: clear messages %q: %w", conv.ID, err)
	}
	for _, m := range conv.Messages {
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
	rows, err := s.db.Query(`SELECT id FROM chat_sessions WHERE substr(id, 1, length(?)) = ? ORDER BY updated_at DESC`, prefix, prefix)
	if err != nil {
		return nil, fmt.Errorf("session: list: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	out := make([]*Conversation, 0, len(ids))
	for _, id := range ids {
		conv, err := s.loadSQL(id)
		if err != nil {
			return nil, err
		}
		out = append(out, conv)
	}
	return out, nil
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
