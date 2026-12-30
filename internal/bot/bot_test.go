package bot

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/magicwubiao/magic-bot/internal/config"
	"github.com/magicwubiao/magic-bot/internal/llm"
	"github.com/magicwubiao/magic-bot/internal/session"
	"github.com/magicwubiao/magic-bot/internal/tool"
)

type stubClient struct {
	mu     sync.Mutex
	reqs   []llm.Request
	reply  string
	err    error
	script []*llm.Response
}

func (s *stubClient) next() (*llm.Response, error) {
	if s.err != nil {
		return nil, s.err
	}
	if len(s.script) > 0 {
		r := s.script[0]
		s.script = s.script[1:]
		return r, nil
	}
	return &llm.Response{Content: s.reply, Usage: llm.Usage{TotalTokens: 1}}, nil
}

func (s *stubClient) Chat(_ context.Context, req llm.Request) (*llm.Response, error) {
	s.mu.Lock()
	s.reqs = append(s.reqs, req)
	resp, err := s.next()
	s.mu.Unlock()
	return resp, err
}

func (s *stubClient) ChatStream(_ context.Context, req llm.Request, onDelta func(string)) (*llm.Response, error) {
	s.mu.Lock()
	s.reqs = append(s.reqs, req)
	resp, err := s.next()
	s.mu.Unlock()
	if err == nil && onDelta != nil && resp.Content != "" {
		onDelta(resp.Content)
	}
	return resp, err
}

func (s *stubClient) requests() []llm.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]llm.Request(nil), s.reqs...)
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func newTestBot(t *testing.T, cfg config.BotConfig, tools *tool.Registry) (*Bot, *stubClient, string, *session.Store) {
	t.Helper()
	dataDir := t.TempDir()
	store, err := session.New(filepath.Join(dataDir, "sessions"))
	if err != nil {
		t.Fatalf("session.New: %v", err)
	}
	if cfg.MaxHistory == 0 {
		cfg.MaxHistory = 40
	}
	client := &stubClient{reply: "pong"}
	b := New("tester", cfg, "test-model", client, store, tools, dataDir, discardLogger())
	return b, client, dataDir, store
}

func TestReplyBuildsPromptWithPersonaAndMemory(t *testing.T) {
	b, client, dataDir, _ := newTestBot(t, config.BotConfig{SystemPrompt: "你是小助手", MaxHistory: 10}, nil)

	memDir := filepath.Join(dataDir, "memories")
	if err := os.MkdirAll(memDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(memDir, "tester.md"), []byte("用户喜欢 Go"), 0o644); err != nil {
		t.Fatal(err)
	}

	reply, err := b.Reply(context.Background(), "telegram:1", "  你好  ")
	if err != nil {
		t.Fatalf("Reply: %v", err)
	}
	if reply != "pong" {
		t.Errorf("reply = %q", reply)
	}

	reqs := client.requests()
	if len(reqs) != 1 {
		t.Fatalf("got %d requests, want 1", len(reqs))
	}
	req := reqs[0]
	if req.Model != "test-model" {
		t.Errorf("model = %q", req.Model)
	}
	if len(req.Messages) != 2 {
		t.Fatalf("messages = %+v", req.Messages)
	}
	sys := req.Messages[0]
	if sys.Role != "system" || !strings.Contains(sys.Content, "你是小助手") || !strings.Contains(sys.Content, "用户喜欢 Go") {
		t.Errorf("system prompt = %+v", sys)
	}
	if last := req.Messages[1]; last.Role != "user" || last.Content != "你好" {
		t.Errorf("user message = %+v (text should be trimmed)", last)
	}
}

func TestMemoryOverridePathAndDefaultPrompt(t *testing.T) {
	b, client, dataDir, _ := newTestBot(t, config.BotConfig{MemoryFile: "notes/persona.md", MaxHistory: 10}, nil)
	if err := os.MkdirAll(filepath.Join(dataDir, "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "notes", "persona.md"), []byte("自称魔法助手"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Reply(context.Background(), "c1", "hi"); err != nil {
		t.Fatalf("Reply: %v", err)
	}
	sys := client.requests()[0].Messages[0].Content
	if !strings.Contains(sys, defaultSystemPrompt) || !strings.Contains(sys, "自称魔法助手") {
		t.Errorf("system prompt = %q", sys)
	}
}

func TestHistoryCarriedAndTrimmed(t *testing.T) {
	b, client, _, store := newTestBot(t, config.BotConfig{MaxHistory: 4}, nil)
	ctx := context.Background()

	for i, text := range []string{"m1", "m2", "m3"} {
		client.reply = text + "-reply"
		if _, err := b.Reply(ctx, "c1", text); err != nil {
			t.Fatalf("turn %d: %v", i, err)
		}
	}

	reqs := client.requests()
	// Third request: system + 4 history messages + current user message.
	third := reqs[2].Messages
	if len(third) != 6 {
		t.Fatalf("third request has %d messages, want 6: %+v", len(third), third)
	}
	want := []string{"m1", "m1-reply", "m2", "m2-reply", "m3"}
	for i, w := range want {
		if third[i+1].Content != w {
			t.Errorf("message[%d] = %q, want %q", i+1, third[i+1].Content, w)
		}
	}

	// Persisted history is trimmed to MaxHistory.
	saved, err := store.Load("c1")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(saved.Messages) != 4 {
		t.Fatalf("saved %d messages, want 4", len(saved.Messages))
	}
	if saved.Messages[0].Content != "m2" || saved.Messages[3].Content != "m3-reply" {
		t.Errorf("saved history = %+v", saved.Messages)
	}
}

func TestResetClearsHistory(t *testing.T) {
	b, client, _, _ := newTestBot(t, config.BotConfig{MaxHistory: 10}, nil)
	ctx := context.Background()

	if _, err := b.Reply(ctx, "c1", "hello"); err != nil {
		t.Fatal(err)
	}
	if err := b.Reset(ctx, "c1"); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if _, err := b.Reply(ctx, "c1", "again"); err != nil {
		t.Fatal(err)
	}
	reqs := client.requests()
	if len(reqs[1].Messages) != 2 {
		t.Fatalf("after reset messages = %+v, want system + user", reqs[1].Messages)
	}
}

func TestErrors(t *testing.T) {
	b, client, _, store := newTestBot(t, config.BotConfig{MaxHistory: 10}, nil)
	ctx := context.Background()

	if _, err := b.Reply(ctx, "c1", "   "); err == nil {
		t.Fatal("empty message should fail")
	}

	client.err = errors.New("upstream down")
	if _, err := b.Reply(ctx, "c1", "hello"); err == nil {
		t.Fatal("client error should propagate")
	}
	// A failed turn must not persist the unanswered user message.
	if saved, _ := store.Load("c1"); len(saved.Messages) != 0 {
		t.Fatalf("failed turn persisted messages: %+v", saved.Messages)
	}

	client.err = nil
	if _, err := b.Reply(ctx, "c1", "hello again"); err != nil {
		t.Fatalf("recovery turn: %v", err)
	}
}

func TestToolLoop(t *testing.T) {
	reg := tool.NewRegistry(discardLogger())
	var gotArgs string
	reg.Register(tool.NewFuncTool("echo", "echo text", json.RawMessage(`{"type":"object"}`), func(_ context.Context, args json.RawMessage) (string, error) {
		gotArgs = string(args)
		return "echo-result", nil
	}))

	b, client, _, store := newTestBot(t, config.BotConfig{MaxHistory: 10, MaxToolRounds: 4}, reg)
	client.script = []*llm.Response{
		{ToolCalls: []llm.ToolCall{{ID: "call_1", Type: "function", Function: llm.ToolFunction{Name: "echo", Arguments: `{"text":"hi"}`}}}},
		{Content: "final answer"},
	}

	reply, err := b.Reply(context.Background(), "c1", "do it")
	if err != nil {
		t.Fatalf("Reply: %v", err)
	}
	if reply != "final answer" {
		t.Errorf("reply = %q", reply)
	}
	if gotArgs != `{"text":"hi"}` {
		t.Errorf("tool args = %q", gotArgs)
	}

	reqs := client.requests()
	if len(reqs) != 2 {
		t.Fatalf("got %d model requests, want 2", len(reqs))
	}
	if len(reqs[0].Tools) != 1 || reqs[0].Tools[0].Name != "echo" {
		t.Errorf("tools sent to model = %+v", reqs[0].Tools)
	}
	// Second request must carry the assistant tool_calls message and the tool result.
	second := reqs[1].Messages
	if len(second) != 4 { // system, user, assistant(tool_calls), tool
		t.Fatalf("second request messages = %+v", second)
	}
	assistant := second[2]
	if assistant.Role != "assistant" || len(assistant.ToolCalls) != 1 || assistant.ToolCalls[0].ID != "call_1" {
		t.Errorf("assistant message = %+v", assistant)
	}
	toolMsg := second[3]
	if toolMsg.Role != "tool" || toolMsg.ToolCallID != "call_1" || toolMsg.Content != "echo-result" {
		t.Errorf("tool message = %+v", toolMsg)
	}

	// Only the final answer is persisted in history.
	saved, _ := store.Load("c1")
	if len(saved.Messages) != 2 || saved.Messages[1].Content != "final answer" {
		t.Errorf("saved = %+v", saved.Messages)
	}
}

func TestToolFailuresAreReturnedToModel(t *testing.T) {
	reg := tool.NewRegistry(discardLogger())
	reg.Register(tool.NewFuncTool("boom", "always fails", json.RawMessage(`{}`), func(_ context.Context, _ json.RawMessage) (string, error) {
		return "", errors.New("kaput")
	}))
	b, client, _, _ := newTestBot(t, config.BotConfig{MaxHistory: 10, MaxToolRounds: 4}, reg)
	client.script = []*llm.Response{
		{ToolCalls: []llm.ToolCall{
			{ID: "1", Type: "function", Function: llm.ToolFunction{Name: "boom"}},
			{ID: "2", Type: "function", Function: llm.ToolFunction{Name: "nope"}},
		}},
		{Content: "done"},
	}
	if _, err := b.Reply(context.Background(), "c1", "go"); err != nil {
		t.Fatalf("Reply: %v", err)
	}
	second := client.requests()[1].Messages
	// system, user, assistant, tool(boom), tool(nope)
	if len(second) != 5 {
		t.Fatalf("messages = %+v", second)
	}
	if !strings.HasPrefix(second[3].Content, "error:") || !strings.Contains(second[3].Content, "kaput") {
		t.Errorf("boom result = %q", second[3].Content)
	}
	if !strings.Contains(second[4].Content, "unknown tool") {
		t.Errorf("unknown tool result = %q", second[4].Content)
	}
}

func TestMaxToolRounds(t *testing.T) {
	reg := tool.NewRegistry(discardLogger())
	reg.Register(tool.NewFuncTool("loop", "loops", json.RawMessage(`{}`), func(_ context.Context, _ json.RawMessage) (string, error) {
		return "again", nil
	}))
	b, client, _, _ := newTestBot(t, config.BotConfig{MaxHistory: 10, MaxToolRounds: 1}, reg)
	call := &llm.Response{ToolCalls: []llm.ToolCall{{ID: "x", Type: "function", Function: llm.ToolFunction{Name: "loop"}}}}
	client.script = []*llm.Response{call, call}

	reply, err := b.Reply(context.Background(), "c1", "go")
	if err != nil {
		t.Fatalf("Reply: %v", err)
	}
	if !strings.Contains(reply, "步骤过多") {
		t.Errorf("reply = %q, want max-round notice", reply)
	}
	if got := len(client.requests()); got != 2 {
		t.Errorf("model requests = %d, want 2 (initial + 1 round)", got)
	}
}

func TestStreamingDeltasAcrossRounds(t *testing.T) {
	reg := tool.NewRegistry(discardLogger())
	reg.Register(tool.NewFuncTool("echo", "echo", json.RawMessage(`{}`), func(_ context.Context, _ json.RawMessage) (string, error) {
		return "r", nil
	}))
	b, client, _, _ := newTestBot(t, config.BotConfig{MaxHistory: 10, MaxToolRounds: 4}, reg)
	client.script = []*llm.Response{
		{Content: "让我查一下。", ToolCalls: []llm.ToolCall{{ID: "1", Type: "function", Function: llm.ToolFunction{Name: "echo"}}}},
		{Content: "答案是 42。"},
	}
	var deltas []string
	reply, err := b.ReplyStream(context.Background(), "c1", "q", func(d string) { deltas = append(deltas, d) })
	if err != nil {
		t.Fatalf("ReplyStream: %v", err)
	}
	if reply != "让我查一下。\n\n答案是 42。" {
		t.Errorf("reply = %q", reply)
	}
	if len(deltas) != 2 || deltas[0] != "让我查一下。" || deltas[1] != "答案是 42。" {
		t.Errorf("deltas = %q", deltas)
	}
}

func TestReplyStreamErrorFirstRound(t *testing.T) {
	b, client, _, _ := newTestBot(t, config.BotConfig{MaxHistory: 10}, nil)
	client.err = errors.New("down")
	if _, err := b.ReplyStream(context.Background(), "c1", "hi", func(string) {}); err == nil {
		t.Fatal("expected error when first model call fails")
	}
}

func TestManagerRouting(t *testing.T) {
	dataDir := t.TempDir()
	store, err := session.New(filepath.Join(dataDir, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	clientA := &stubClient{reply: "from-a"}
	clientB := &stubClient{reply: "from-b"}
	regA := tool.NewRegistry(discardLogger())
	regA.Register(tool.NewFuncTool("t1", "d", json.RawMessage(`{}`), func(_ context.Context, _ json.RawMessage) (string, error) { return "", nil }))
	m := NewManager("a")
	m.Add(New("a", config.BotConfig{MaxHistory: 10}, "ma", clientA, store, regA, dataDir, discardLogger()))
	m.Add(New("b", config.BotConfig{MaxHistory: 10}, "mb", clientB, store, nil, dataDir, discardLogger()))

	if m.DefaultBot() != "a" {
		t.Errorf("DefaultBot = %q", m.DefaultBot())
	}
	if names := m.Names(); len(names) != 2 || names[0] != "a" || names[1] != "b" {
		t.Errorf("Names = %v, want sorted [a b]", names)
	}

	ctx := context.Background()
	if got, err := m.Reply(ctx, "", "c", "hi"); err != nil || got != "from-a" {
		t.Errorf("default reply = %q, %v", got, err)
	}
	if got, err := m.Reply(ctx, "b", "c", "hi"); err != nil || got != "from-b" {
		t.Errorf("b reply = %q, %v", got, err)
	}

	// Same convID addressed to two bots must not share history.
	if got, err := m.Reply(ctx, "b", "c", "second"); err != nil || got != "from-b" {
		t.Errorf("b second reply = %q, %v", got, err)
	}
	if got := len(clientB.requests()[1].Messages); got != 4 {
		t.Errorf("bot b second request has %d messages, want 4 (system+2 history+user)", got)
	}
	if got := len(clientA.requests()[0].Messages); got != 2 {
		t.Errorf("bot a request has %d messages, want 2", got)
	}

	// ListBots / ListSessions support the management API.
	bots := m.ListBots()
	if len(bots) != 2 || !bots[0].Default || bots[0].Name != "a" || bots[1].Default {
		t.Errorf("ListBots = %+v", bots)
	}
	if len(bots[0].Tools) != 1 || bots[0].Tools[0] != "t1" {
		t.Errorf("bot a tools = %v", bots[0].Tools)
	}
	sessA, err := m.ListSessions("a")
	if err != nil || len(sessA) != 1 || sessA[0].ID != "c" || sessA[0].Messages != 2 {
		t.Errorf("sessions a = %+v, err=%v", sessA, err)
	}
	sessB, _ := m.ListSessions("b")
	if len(sessB) != 1 || sessB[0].Messages != 4 {
		t.Errorf("sessions b = %+v", sessB)
	}

	if _, err := m.Reply(ctx, "ghost", "c", "hi"); err == nil {
		t.Error("unknown bot should fail")
	}
	if err := m.Reset(ctx, "a", "c"); err != nil {
		t.Errorf("Reset: %v", err)
	}
	if s, _ := m.ListSessions("a"); len(s) != 0 {
		t.Errorf("sessions a after reset = %+v", s)
	}
	if err := m.Reset(ctx, "ghost", "c"); err == nil {
		t.Error("Reset with unknown bot should fail")
	}
}
