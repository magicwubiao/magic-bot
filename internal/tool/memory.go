package tool

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"
)

// memoryStore is the per-bot markdown memory root. Each caller identity is
// isolated in its own file derived from the base path; the bot's system prompt
// injects the same scoped file on every turn.
type memoryStore struct {
	base string
	mu   sync.Mutex
}

// ResolveMemoryPath maps a base memory file path to the file scoped to t.
// With no identity in t it returns base itself (shared/system contexts).
func ResolveMemoryPath(base string, t Turn) string {
	base = strings.TrimSpace(base)
	if base == "" {
		return ""
	}
	scope := memoryScope(t)
	if scope == "" {
		return base
	}
	root := strings.TrimSuffix(base, ".md")
	return filepath.Join(root, scope+".md")
}

func memoryScope(t Turn) string {
	switch {
	case t.AccountUserID > 0:
		return fmt.Sprintf("u%d", t.AccountUserID)
	case strings.TrimSpace(t.UserID) != "":
		platform := strings.TrimSpace(t.Platform)
		if platform == "" {
			platform = "user"
		}
		return safeScope(platform + "-" + strings.TrimSpace(t.UserID))
	case strings.TrimSpace(t.ConvID) != "":
		return safeScope("conv-" + strings.TrimSpace(t.ConvID))
	default:
		return ""
	}
}

func safeScope(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if r := []rune(out); len(r) > 60 {
		out = string(r[:60])
	}
	sum := sha1.Sum([]byte(s))
	return out + "-" + hex.EncodeToString(sum[:4])
}

func (m *memoryStore) path(ctx context.Context) string {
	t, _ := TurnFrom(ctx)
	if p := ResolveMemoryPath(m.base, t); p != "" {
		return p
	}
	return m.base
}

func (m *memoryStore) read(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

func (m *memoryStore) append(path, line string) error {
	line = strings.TrimSpace(strings.ReplaceAll(line, "\n", " "))
	if line == "" {
		return fmt.Errorf("content is required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	existing, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	cur := strings.TrimSpace(string(existing))
	entry := "- " + line
	if cur == "" {
		return os.WriteFile(path, []byte(entry+"\n"), 0o644)
	}
	for _, l := range strings.Split(cur, "\n") {
		if strings.TrimSpace(l) == entry {
			return nil // already remembered
		}
	}
	return os.WriteFile(path, []byte(cur+"\n"+entry+"\n"), 0o644)
}

// MemoryTools returns the remember / recall_memory pair bound to a base memory
// path. The actual file is resolved per call from the turn identity in ctx so
// different accounts/users never share memories.
func MemoryTools(base string) []Tool {
	store := &memoryStore{base: base}
	remember := NewFuncTool(
		"remember",
		"把一条值得长期记住的信息（用户偏好、重要事实、约定等）写入长期记忆文件，之后每轮对话都会自动带上。只在信息确实有长期价值时调用，不要记录寒暄和一次性内容。",
		json.RawMessage(`{
			"type": "object",
			"properties": {
				"content": {"type": "string", "description": "要记住的一句话事实，简洁明确"}
			},
			"required": ["content"]
		}`),
		func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Content string `json:"content"`
			}
			if err := decodeArgs(args, &in); err != nil {
				return "", err
			}
			if err := store.append(store.path(ctx), in.Content); err != nil {
				return "", err
			}
			return "已写入长期记忆：" + strings.TrimSpace(in.Content), nil
		},
	)
	recall := NewFuncTool(
		"recall_memory",
		"读取当前长期记忆文件的内容。",
		json.RawMessage(`{"type": "object", "properties": {}}`),
		func(ctx context.Context, _ json.RawMessage) (string, error) {
			content, err := store.read(store.path(ctx))
			if err != nil {
				return "", err
			}
			if content == "" {
				return "（长期记忆为空）", nil
			}
			return content, nil
		},
	)
	return []Tool{remember, recall}
}
