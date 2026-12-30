package tool

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestMemoryTools(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memories", "bot.md")
	reg := NewRegistry(discardLogger())
	for _, tl := range MemoryTools(path) {
		reg.Register(tl)
	}
	ctx := context.Background()

	if out := reg.Execute(ctx, "recall_memory", nil); out != "（长期记忆为空）" {
		t.Errorf("empty recall = %q", out)
	}
	if out := reg.Execute(ctx, "remember", json.RawMessage(`{"content":"用户喜欢 Go\n语言"}`)); !strings.HasPrefix(out, "已写入长期记忆") {
		t.Errorf("remember = %q", out)
	}
	// Same entry again is a no-op.
	reg.Execute(ctx, "remember", json.RawMessage(`{"content":"用户喜欢 Go 语言"}`))

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read memory file: %v", err)
	}
	if n := strings.Count(string(data), "- 用户喜欢 Go 语言"); n != 1 {
		t.Errorf("memory lines = %d, want 1:\n%s", n, data)
	}
	if out := reg.Execute(ctx, "recall_memory", nil); !strings.Contains(out, "用户喜欢 Go 语言") {
		t.Errorf("recall = %q", out)
	}
	if out := reg.Execute(ctx, "remember", json.RawMessage(`{}`)); !strings.HasPrefix(out, "error:") {
		t.Errorf("empty remember = %q, want error", out)
	}
}

func TestTimeTool(t *testing.T) {
	out, err := TimeTool().Execute(context.Background(), json.RawMessage(`{"timezone":"Asia/Shanghai"}`))
	if err != nil || !strings.Contains(out, "CST") {
		t.Errorf("time tool = %q, err=%v", out, err)
	}
	if _, err := TimeTool().Execute(context.Background(), json.RawMessage(`{"timezone":"Not/AZone"}`)); err == nil {
		t.Error("bad timezone should fail")
	}
}

func TestFilterAndForBot(t *testing.T) {
	dir := t.TempDir()
	reg := ForBot(Options{MemoryFile: filepath.Join(dir, "m.md")})
	names := reg.Names()
	want := []string{"calculator", "current_time", "recall_memory", "remember", "web_fetch", "web_search"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("names = %v, want %v", names, want)
	}

	only := ForBot(Options{Allow: []string{"web_fetch", "current_time", "unknown"}})
	if got := strings.Join(only.Names(), ","); got != "current_time,web_fetch" {
		t.Errorf("filtered names = %q", got)
	}
	none := ForBot(Options{Allow: []string{"none"}})
	if len(none.Names()) != 0 {
		t.Errorf("none allowlist names = %v", none.Names())
	}

	regDefs := reg.Defs()
	if len(regDefs) != len(want) {
		t.Fatalf("defs = %d, want %d", len(regDefs), len(want))
	}
	for _, d := range regDefs {
		if d.Name == "" || d.Description == "" || len(d.Parameters) == 0 || !json.Valid(d.Parameters) {
			t.Errorf("bad tool def: %+v", d)
		}
	}
}

func TestMemoryToolsAreScopedPerTurn(t *testing.T) {
	base := filepath.Join(t.TempDir(), "memories", "bot.md")
	reg := NewRegistry(discardLogger())
	for _, tl := range MemoryTools(base) {
		reg.Register(tl)
	}
	ctxA := WithTurn(context.Background(), Turn{Platform: "http", AccountUserID: 11})
	ctxB := WithTurn(context.Background(), Turn{Platform: "http", AccountUserID: 22})
	ctxSlack := WithTurn(context.Background(), Turn{Platform: "slack", UserID: "U1"})

	if out := reg.Execute(ctxA, "remember", json.RawMessage(`{"content":"A 喜欢 Go"}`)); !strings.HasPrefix(out, "已写入") {
		t.Fatalf("remember A = %q", out)
	}
	if out := reg.Execute(ctxA, "recall_memory", nil); !strings.Contains(out, "A 喜欢 Go") {
		t.Errorf("recall A = %q", out)
	}
	if out := reg.Execute(ctxB, "recall_memory", nil); out != "（长期记忆为空）" {
		t.Errorf("recall B leaked A's memory: %q", out)
	}
	if out := reg.Execute(ctxSlack, "recall_memory", nil); out != "（长期记忆为空）" {
		t.Errorf("recall Slack leaked A's memory: %q", out)
	}
	if p := ResolveMemoryPath(base, Turn{AccountUserID: 11}); p == base || !strings.HasPrefix(p, filepath.Join(filepath.Dir(base), "bot")+string(filepath.Separator)) {
		t.Errorf("scoped path = %q", p)
	}
	if p := ResolveMemoryPath(base, Turn{}); p != base {
		t.Errorf("no-identity path = %q, want base", p)
	}
}
