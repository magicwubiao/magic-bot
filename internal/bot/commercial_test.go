package bot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/magicwubiao/magic-bot/internal/config"
	"github.com/magicwubiao/magic-bot/internal/errs"
	"github.com/magicwubiao/magic-bot/internal/llm"
	"github.com/magicwubiao/magic-bot/internal/session"
)

func TestInputTooLongIsClassified(t *testing.T) {
	b, client, _, _ := newTestBot(t, config.BotConfig{MaxHistory: 10, MaxInputChars: 5}, nil)

	if _, err := b.Reply(context.Background(), "c1", "123456"); !errs.HasKind(err, errs.InputTooLong) {
		t.Fatalf("err = %v, want InputTooLong", err)
	}
	if len(client.requests()) != 0 {
		t.Fatal("model must not be called for over-long input")
	}
	if _, err := b.Reply(context.Background(), "c1", "12345"); err != nil {
		t.Fatalf("exact-limit message rejected: %v", err)
	}
}

func TestDailyTokenQuota(t *testing.T) {
	dataDir := t.TempDir()
	store, err := session.New(filepath.Join(dataDir, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	client := &stubClient{reply: "pong"}
	// Each call reports 6+4 tokens.
	client.script = []*llm.Response{
		{Content: "a", Usage: llm.Usage{PromptTokens: 6, CompletionTokens: 4, TotalTokens: 10}},
		{Content: "b", Usage: llm.Usage{PromptTokens: 6, CompletionTokens: 4, TotalTokens: 10}},
		{Content: "c", Usage: llm.Usage{PromptTokens: 6, CompletionTokens: 4, TotalTokens: 10}},
	}
	b := New("quota", config.BotConfig{MaxHistory: 10, DailyTokenLimit: 10}, "m", client, store, nil, dataDir, discardLogger())

	if _, err := b.Reply(context.Background(), "c1", "hi"); err != nil {
		t.Fatalf("first turn: %v", err)
	}
	u := b.Usage()
	if u.Requests != 1 || u.TotalTokens != 10 || u.DayTokens != 10 || u.PromptTokens != 6 || u.CompletionTokens != 4 {
		t.Fatalf("usage = %+v", u)
	}
	// Limit reached: next turn is rejected without a model call.
	if _, err := b.Reply(context.Background(), "c1", "again"); !errs.HasKind(err, errs.Quota) {
		t.Fatalf("err = %v, want Quota", err)
	}
	if len(client.requests()) != 1 {
		t.Errorf("model calls = %d, want 1", len(client.requests()))
	}
	if u := b.Usage(); u.Errors != 1 || u.Requests != 2 {
		t.Errorf("usage after quota rejection = %+v", u)
	}

	// Usage survives a restart.
	b2 := New("quota", config.BotConfig{MaxHistory: 10, DailyTokenLimit: 100}, "m", client, store, nil, dataDir, discardLogger())
	if u := b2.Usage(); u.TotalTokens != 10 || u.Requests != 2 || u.Errors != 1 {
		t.Errorf("reloaded usage = %+v", u)
	}
}

func TestUsageDayRollover(t *testing.T) {
	now := time.Date(2026, 12, 30, 23, 0, 0, 0, time.Local)
	tr := &usageTracker{bot: "b", now: func() time.Time { return now }}
	tr.recordTurn(10, 5, 0, false)
	if got := tr.todayTokens(); got != 15 {
		t.Fatalf("todayTokens = %d", got)
	}
	now = now.Add(2 * time.Hour) // next local day
	if got := tr.todayTokens(); got != 0 {
		t.Fatalf("todayTokens after midnight = %d, want 0", got)
	}
	if u := tr.snapshot(); u.TotalTokens != 15 || u.Requests != 1 {
		t.Errorf("lifetime counters must not reset: %+v", u)
	}
}

func TestContextCharBudgetTrimsOldest(t *testing.T) {
	b, client, _, _ := newTestBot(t, config.BotConfig{MaxHistory: 40, MaxContextChars: 8}, nil)
	ctx := context.Background()
	client.reply = "bbbbb"
	if _, err := b.Reply(ctx, "c1", "aaaaa"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Reply(ctx, "c1", "ccccc"); err != nil {
		t.Fatal(err)
	}
	reqs := client.requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d", len(reqs))
	}
	// Budget 8: [user aaaaa, assistant bbbbb] does not fit (10), so only the
	// newest message (bbbbb) is kept as history.
	msgs := reqs[1].Messages
	if len(msgs) != 3 {
		t.Fatalf("second request messages = %d: %+v", len(msgs), msgs)
	}
	if msgs[1].Role != "assistant" || msgs[1].Content != "bbbbb" {
		t.Errorf("history = %+v", msgs[1])
	}
	if msgs[2].Role != "user" || msgs[2].Content != "ccccc" {
		t.Errorf("current user message = %+v", msgs[2])
	}
}

func TestInjectTimeToggle(t *testing.T) {
	ctx := context.Background()
	b, client, _, _ := newTestBot(t, config.BotConfig{MaxHistory: 5}, nil)
	if _, err := b.Reply(ctx, "c1", "hi"); err != nil {
		t.Fatal(err)
	}
	if sys := client.requests()[0].Messages[0].Content; !strings.Contains(sys, "Current date and time:") {
		t.Errorf("system prompt should contain current time: %q", sys)
	}

	off := false
	b2, client2, _, _ := newTestBot(t, config.BotConfig{MaxHistory: 5, InjectTime: &off}, nil)
	if _, err := b2.Reply(ctx, "c1", "hi"); err != nil {
		t.Fatal(err)
	}
	if sys := client2.requests()[0].Messages[0].Content; strings.Contains(sys, "Current date and time:") {
		t.Errorf("time injection should be off: %q", sys)
	}
}

func TestNoToolsConfiguredStopsToolLoop(t *testing.T) {
	b, client, _, _ := newTestBot(t, config.BotConfig{MaxHistory: 5}, nil)
	// Registry with no tools must not loop when the model hallucinates a call.
	b.tools = nil
	client.script = []*llm.Response{{
		Content:   "answer",
		ToolCalls: []llm.ToolCall{{ID: "c1", Type: "function", Function: llm.ToolFunction{Name: "current_time", Arguments: "{}"}}},
	}}
	reply, err := b.Reply(context.Background(), "c1", "hi")
	if err != nil || reply != "answer" {
		t.Fatalf("reply=%q err=%v", reply, err)
	}
	if len(client.requests()) != 1 {
		t.Errorf("model calls = %d, want 1", len(client.requests()))
	}
}

func TestFailedTurnRecordedInUsage(t *testing.T) {
	b, client, _, _ := newTestBot(t, config.BotConfig{MaxHistory: 5}, nil)
	client.err = errors.New("upstream exploded")
	_, err := b.Reply(context.Background(), "c1", "hi")
	if !errs.HasKind(err, errs.Unavailable) {
		t.Fatalf("err = %v, want Unavailable", err)
	}
	u := b.Usage()
	if u.Requests != 1 || u.Errors != 1 {
		t.Errorf("usage = %+v", u)
	}
}

func TestMemoryFileIsTruncated(t *testing.T) {
	b, client, dataDir, _ := newTestBot(t, config.BotConfig{MaxHistory: 5}, nil)
	memDir := filepath.Join(dataDir, "memories")
	if err := os.MkdirAll(memDir, 0o755); err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("x", maxMemoryRunes+500)
	if err := os.WriteFile(filepath.Join(memDir, "tester.md"), []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Reply(context.Background(), "c1", "hi"); err != nil {
		t.Fatal(err)
	}
	sys := client.requests()[0].Messages[0].Content
	if !strings.Contains(sys, "memory truncated") {
		t.Error("oversized memory should be truncated with a marker")
	}
	if strings.Count(sys, "x") > maxMemoryRunes+100 {
		t.Errorf("memory not truncated: %d x", strings.Count(sys, "x"))
	}
}

func TestSafeBotFile(t *testing.T) {
	cases := map[string]string{
		"assistant":              "assistant",
		"../evil bot":            ".._evil_bot",
		"a/b\\c":                 "a_b_c",
		"":                       "bot",
		strings.Repeat("n", 100): "",
	}
	for in, want := range cases {
		got := safeBotFile(in)
		if want != "" && got != want {
			t.Errorf("safeBotFile(%q) = %q, want %q", in, got, want)
		}
		if strings.ContainsAny(got, `/\`) || len(got) > 60 {
			t.Errorf("safeBotFile(%q) = %q unsafe", in, got)
		}
	}
}
