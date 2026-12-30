package bot

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Usage holds cumulative usage counters for one bot. Counters other than the
// daily ones are lifetime totals; DayTokens resets at the local date change.
type Usage struct {
	Bot              string    `json:"bot"`
	Requests         int64     `json:"requests"`
	Errors           int64     `json:"errors"`
	PromptTokens     int64     `json:"prompt_tokens"`
	CompletionTokens int64     `json:"completion_tokens"`
	TotalTokens      int64     `json:"total_tokens"`
	ToolCalls        int64     `json:"tool_calls"`
	Day              string    `json:"day"`
	DayTokens        int64     `json:"day_tokens"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// usageTracker persists one bot's usage counters to a small JSON file so
// quotas and cost reporting survive restarts. A nil tracker tracks nothing.
type usageTracker struct {
	mu   sync.Mutex
	path string
	bot  string
	now  func() time.Time
	data Usage
}

// loadUsage loads counters from path (missing or corrupt files start fresh).
func loadUsage(path, botName string) *usageTracker {
	t := &usageTracker{path: path, bot: botName, now: time.Now}
	t.data.Bot = botName
	if path != "" {
		if data, err := os.ReadFile(path); err == nil {
			var u Usage
			if json.Unmarshal(data, &u) == nil {
				u.Bot = botName
				t.data = u
			}
		}
	}
	t.mu.Lock()
	t.rollDayLocked()
	t.mu.Unlock()
	return t
}

func (t *usageTracker) rollDayLocked() {
	today := t.now().Format("2006-01-02")
	if t.data.Day != today {
		t.data.Day = today
		t.data.DayTokens = 0
	}
}

// recordTurn adds one completed (or failed) model turn.
func (t *usageTracker) recordTurn(promptTokens, completionTokens, toolCalls int64, failed bool) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.rollDayLocked()
	t.data.Requests++
	if failed {
		t.data.Errors++
	}
	if promptTokens > 0 {
		t.data.PromptTokens += promptTokens
	}
	if completionTokens > 0 {
		t.data.CompletionTokens += completionTokens
	}
	total := promptTokens + completionTokens
	t.data.TotalTokens += total
	t.data.DayTokens += total
	if toolCalls > 0 {
		t.data.ToolCalls += toolCalls
	}
	t.data.UpdatedAt = t.now()
	t.saveLocked()
	t.mu.Unlock()
}

// recordError counts a failure that happened before any model call.
func (t *usageTracker) recordError() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.rollDayLocked()
	t.data.Requests++
	t.data.Errors++
	t.data.UpdatedAt = t.now()
	t.saveLocked()
	t.mu.Unlock()
}

// todayTokens returns the tokens consumed since the start of the local day.
func (t *usageTracker) todayTokens() int64 {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.rollDayLocked()
	return t.data.DayTokens
}

// snapshot returns a copy of the counters.
func (t *usageTracker) snapshot() Usage {
	if t == nil {
		return Usage{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.rollDayLocked()
	return t.data
}

func (t *usageTracker) saveLocked() {
	if t.path == "" {
		return
	}
	data, err := json.MarshalIndent(t.data, "", "  ")
	if err != nil {
		return
	}
	dir := filepath.Dir(t.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, "usage-*.tmp")
	if err != nil {
		return
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	_ = os.Rename(name, t.path)
}

// safeBotFile maps a bot name to a filesystem-safe file stem.
func safeBotFile(name string) string {
	var b strings.Builder
	for _, r := range name {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" {
		out = "bot"
	}
	if r := []rune(out); len(r) > 60 {
		out = string(r[:40]) + fmt.Sprintf("_%d", len(r))
	}
	return out
}
