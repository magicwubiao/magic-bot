package bot

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/magicwubiao/magic-bot/internal/config"
	"github.com/magicwubiao/magic-bot/internal/tool"
)

func TestUsageSinkAndScopedMemoryPerTurn(t *testing.T) {
	b, client, dataDir, _ := newTestBot(t, config.BotConfig{MaxHistory: 10}, nil)
	base := filepath.Join(dataDir, "memories", "tester.md")
	pathA := tool.ResolveMemoryPath(base, tool.Turn{AccountUserID: 7})
	pathB := tool.ResolveMemoryPath(base, tool.Turn{AccountUserID: 8})
	if pathA == base || pathA == pathB {
		t.Fatalf("memory paths not scoped: %q %q", pathA, pathB)
	}
	if err := os.MkdirAll(filepath.Dir(pathA), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pathA, []byte("A 的偏好"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pathB, []byte("B 的偏好"), 0o644); err != nil {
		t.Fatal(err)
	}

	var got []UsageRecord
	b.SetUsageSink(func(_ context.Context, rec UsageRecord) { got = append(got, rec) })

	ctxA := tool.WithTurn(context.Background(), tool.Turn{
		Platform: "http", AccountUserID: 7, UserID: "7", APIKeyID: 3,
		ConvID: "http:u7:s", RequestID: "rid-1",
	})
	if _, err := b.ReplyStreamImages(ctxA, "http:u7:s", "hi", nil, nil); err != nil {
		t.Fatalf("reply A: %v", err)
	}
	ctxB := tool.WithTurn(context.Background(), tool.Turn{Platform: "http", AccountUserID: 8, UserID: "8", ConvID: "http:u8:s"})
	if _, err := b.ReplyStreamImages(ctxB, "http:u8:s", "hi", nil, nil); err != nil {
		t.Fatalf("reply B: %v", err)
	}

	reqs := client.requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	sysA := reqs[0].Messages[0].Content
	if !strings.Contains(sysA, "A 的偏好") || strings.Contains(sysA, "B 的偏好") {
		t.Errorf("A system prompt leaked B memory: %q", sysA)
	}
	sysB := reqs[1].Messages[0].Content
	if !strings.Contains(sysB, "B 的偏好") || strings.Contains(sysB, "A 的偏好") {
		t.Errorf("B system prompt leaked A memory: %q", sysB)
	}

	if len(got) != 2 {
		t.Fatalf("usage records = %d, want 2", len(got))
	}
	rec := got[0]
	if rec.Bot != "tester" || rec.Model != "test-model" || rec.UserID != 7 || rec.APIKeyID != 3 ||
		rec.Platform != "http" || rec.RequestID != "rid-1" || rec.Outcome != "ok" || rec.TotalTokens == 0 {
		t.Errorf("usage record = %+v", rec)
	}
}
