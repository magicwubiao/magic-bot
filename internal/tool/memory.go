package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// memoryStore is the per-bot markdown memory file. The bot's system prompt
// already injects this file on every turn; these tools let the model write to
// it (remember) and re-read it (recall).
type memoryStore struct {
	path string
	mu   sync.Mutex
}

func (m *memoryStore) read() (string, error) {
	data, err := os.ReadFile(m.path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

func (m *memoryStore) append(line string) error {
	line = strings.TrimSpace(strings.ReplaceAll(line, "\n", " "))
	if line == "" {
		return fmt.Errorf("content is required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := os.MkdirAll(filepath.Dir(m.path), 0o755); err != nil {
		return err
	}
	existing, err := os.ReadFile(m.path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	cur := strings.TrimSpace(string(existing))
	entry := "- " + line
	if cur == "" {
		return os.WriteFile(m.path, []byte(entry+"\n"), 0o644)
	}
	for _, l := range strings.Split(cur, "\n") {
		if strings.TrimSpace(l) == entry {
			return nil // already remembered
		}
	}
	return os.WriteFile(m.path, []byte(cur+"\n"+entry+"\n"), 0o644)
}

// MemoryTools returns the remember / recall_memory pair bound to one file.
func MemoryTools(path string) []Tool {
	store := &memoryStore{path: path}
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
		func(_ context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Content string `json:"content"`
			}
			if err := decodeArgs(args, &in); err != nil {
				return "", err
			}
			if err := store.append(in.Content); err != nil {
				return "", err
			}
			return "已写入长期记忆：" + strings.TrimSpace(in.Content), nil
		},
	)
	recall := NewFuncTool(
		"recall_memory",
		"读取当前长期记忆文件的内容。",
		json.RawMessage(`{"type": "object", "properties": {}}`),
		func(_ context.Context, _ json.RawMessage) (string, error) {
			content, err := store.read()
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
