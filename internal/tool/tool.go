// Package tool defines the tool abstraction the agent can call and ships the
// built-in tools (web, memory, time, reminders).
package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/magicwubiao/magic-bot/internal/llm"
	"github.com/magicwubiao/magic-bot/internal/metrics"
)

var (
	toolCalls    = metrics.Default.Counter("magicbot_tool_calls_total", "Tool executions by outcome", "tool", "outcome")
	toolDuration = metrics.Default.Histogram("magicbot_tool_duration_seconds", "Tool execution latency in seconds", nil, "tool")
)

// defaultToolTimeout bounds a single tool execution unless overridden.
const defaultToolTimeout = 30 * time.Second

// Tool is a capability exposed to the model.
type Tool interface {
	Name() string
	Description() string
	// Parameters is a JSON schema object describing the arguments.
	Parameters() json.RawMessage
	// Execute runs the tool with raw JSON arguments and returns text for the model.
	Execute(ctx context.Context, args json.RawMessage) (string, error)
}

// Turn carries the delivery context of the current message so tools (e.g.
// remind, memory) know where the conversation lives and which account owns it.
type Turn struct {
	BotName   string
	Platform  string
	ChannelID string
	UserID    string
	ConvID    string
	// AccountUserID is the local account id for web/API principals (0 for
	// external chat platforms, where UserID is the platform's own id).
	AccountUserID int64
	// APIKeyID is the API key used for the turn (0 for browser sessions and
	// external chat platforms).
	APIKeyID int64
	// RequestID correlates usage records with request logs.
	RequestID string
}

type turnKey struct{}

// WithTurn attaches turn metadata to ctx.
func WithTurn(ctx context.Context, t Turn) context.Context {
	return context.WithValue(ctx, turnKey{}, t)
}

// TurnFrom extracts turn metadata from ctx.
func TurnFrom(ctx context.Context) (Turn, bool) {
	t, ok := ctx.Value(turnKey{}).(Turn)
	return t, ok
}

// Registry holds the tools available to one bot.
type Registry struct {
	mu      sync.RWMutex
	tools   map[string]Tool
	log     *slog.Logger
	timeout time.Duration
}

// NewRegistry creates an empty registry with the default per-tool timeout.
func NewRegistry(logger *slog.Logger) *Registry {
	if logger == nil {
		logger = slog.Default()
	}
	return &Registry{tools: make(map[string]Tool), log: logger, timeout: defaultToolTimeout}
}

// SetTimeout overrides how long a single tool execution may run before its
// context is cancelled. A non-positive value restores the default.
func (r *Registry) SetTimeout(d time.Duration) {
	if d <= 0 {
		d = defaultToolTimeout
	}
	r.mu.Lock()
	r.timeout = d
	r.mu.Unlock()
}

// Register adds a tool, replacing one with the same name.
func (r *Registry) Register(t Tool) {
	if t == nil || t.Name() == "" {
		return
	}
	r.mu.Lock()
	r.tools[t.Name()] = t
	r.mu.Unlock()
}

// Names returns registered tool names, sorted.
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.tools))
	for n := range r.tools {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Defs returns the tool definitions in a stable order.
func (r *Registry) Defs() []llm.ToolDef {
	r.mu.RLock()
	names := make([]string, 0, len(r.tools))
	for n := range r.tools {
		names = append(names, n)
	}
	sort.Strings(names)
	defs := make([]llm.ToolDef, 0, len(names))
	for _, n := range names {
		t := r.tools[n]
		defs = append(defs, llm.ToolDef{Name: t.Name(), Description: t.Description(), Parameters: t.Parameters()})
	}
	r.mu.RUnlock()
	return defs
}

// Lookup returns a tool by name.
func (r *Registry) Lookup(name string) (Tool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.tools[name]
	return t, ok
}

// Execute runs a tool with a bounded timeout and always returns a string
// suitable for a tool message: failures come back as "error: ..." so the model
// can recover.
func (r *Registry) Execute(ctx context.Context, name string, args json.RawMessage) string {
	t, ok := r.Lookup(name)
	if !ok {
		return fmt.Sprintf("error: unknown tool %q", name)
	}
	r.mu.RLock()
	timeout := r.timeout
	r.mu.RUnlock()
	if timeout <= 0 {
		timeout = defaultToolTimeout
	}
	if ctx == nil {
		ctx = context.Background()
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	result, err := t.Execute(tctx, args)
	elapsed := time.Since(start)
	toolDuration.Observe(elapsed.Seconds(), name)
	if err == nil && tctx.Err() != nil {
		// The tool returned something after its budget expired; treat the
		// result as unreliable and report the timeout instead.
		err = tctx.Err()
	}
	if err != nil {
		outcome := "error"
		msg := err.Error()
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(tctx.Err(), context.DeadlineExceeded) {
			outcome = "timeout"
			msg = fmt.Sprintf("tool timed out after %s", timeout)
		}
		toolCalls.Inc(name, outcome)
		r.log.Warn("tool failed", "tool", name, "outcome", outcome, "elapsed_ms", elapsed.Milliseconds(), "err", err)
		return "error: " + msg
	}
	toolCalls.Inc(name, "ok")
	r.log.Info("tool executed", "tool", name, "elapsed_ms", elapsed.Milliseconds(), "result_chars", len(result))
	if strings.TrimSpace(result) == "" {
		return "(empty result)"
	}
	return result
}

// FuncTool adapts a function to the Tool interface.
type FuncTool struct {
	name, description string
	params            json.RawMessage
	fn                func(ctx context.Context, args json.RawMessage) (string, error)
}

// NewFuncTool builds a Tool from a function.
func NewFuncTool(name, description string, params json.RawMessage, fn func(ctx context.Context, args json.RawMessage) (string, error)) *FuncTool {
	return &FuncTool{name: name, description: description, params: params, fn: fn}
}

func (t *FuncTool) Name() string                { return t.name }
func (t *FuncTool) Description() string         { return t.description }
func (t *FuncTool) Parameters() json.RawMessage { return t.params }
func (t *FuncTool) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	return t.fn(ctx, args)
}

func decodeArgs(args json.RawMessage, v any) error {
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage(`{}`)
	}
	if err := json.Unmarshal(args, v); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}
