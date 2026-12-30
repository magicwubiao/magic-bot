package bot

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/magicwubiao/magic-bot/internal/config"
	"github.com/magicwubiao/magic-bot/internal/gateway"
	"github.com/magicwubiao/magic-bot/internal/session"
	"github.com/magicwubiao/magic-bot/internal/tool"
)

func namedBot(t *testing.T, name, reply string) (*Bot, *stubClient) {
	t.Helper()
	dataDir := t.TempDir()
	sessions, err := session.New(filepath.Join(dataDir, "sessions"))
	if err != nil {
		t.Fatalf("session.New: %v", err)
	}
	client := &stubClient{reply: reply}
	b := New(name, config.BotConfig{MaxHistory: 40}, "test-model", client, sessions, tool.NewRegistry(discardLogger()), dataDir, discardLogger())
	return b, client
}

func TestAskBot(t *testing.T) {
	m := NewManager("alpha")
	alpha, aClient := namedBot(t, "alpha", "alpha reply")
	beta, bClient := namedBot(t, "beta", "beta reply")
	m.Add(alpha)
	m.Add(beta)

	out, err := m.AskBot(context.Background(), "alpha", "beta", "conv-1", "what do you think?")
	if err != nil {
		t.Fatalf("AskBot: %v", err)
	}
	if out != "beta reply" {
		t.Errorf("reply = %q", out)
	}
	reqs := bClient.requests()
	if len(reqs) == 0 || !strings.Contains(reqs[0].Messages[len(reqs[0].Messages)-1].Content, "what do you think?") {
		t.Errorf("beta did not receive the question: %+v", reqs)
	}
	// alpha's own client was not called.
	if len(aClient.requests()) != 0 {
		t.Error("source bot should not be called by AskBot")
	}
	if _, err := m.AskBot(context.Background(), "alpha", "ghost", "c", "hi"); err == nil || !strings.Contains(err.Error(), "unknown bot") {
		t.Errorf("unknown bot err = %v", err)
	}
	if _, err := m.AskBot(context.Background(), "alpha", "  ", "c", "hi"); err == nil {
		t.Error("empty target should fail")
	}
}

func TestGroupReplySharesTranscript(t *testing.T) {
	m := NewManager("alpha")
	alpha, _ := namedBot(t, "alpha", "alpha says hi")
	beta, bClient := namedBot(t, "beta", "beta says hi")
	m.Add(alpha)
	m.Add(beta)

	out, err := m.GroupReply(context.Background(), "g1", []string{"alpha", "beta"}, "topic")
	if err != nil {
		t.Fatalf("GroupReply: %v", err)
	}
	if !strings.Contains(out, "**alpha**") || !strings.Contains(out, "**beta**") ||
		!strings.Contains(out, "alpha says hi") || !strings.Contains(out, "beta says hi") {
		t.Errorf("group output = %q", out)
	}
	reqs := bClient.requests()
	if len(reqs) == 0 {
		t.Fatal("beta was not called")
	}
	last := reqs[0].Messages[len(reqs[0].Messages)-1].Content
	if !strings.Contains(last, "[alpha]: alpha says hi") {
		t.Errorf("beta prompt missing alpha's reply:\n%s", last)
	}
	if !strings.Contains(last, "多机器人协作群聊") {
		t.Errorf("beta prompt missing group instructions:\n%s", last)
	}

	// Empty bot list falls back to the default bot.
	out, err = m.GroupReply(context.Background(), "g2", nil, "solo")
	if err != nil || !strings.Contains(out, "**alpha**") {
		t.Errorf("default group reply = (%q, %v)", out, err)
	}
	if _, err := m.GroupReply(context.Background(), "g3", []string{"ghost"}, "hi"); err == nil {
		t.Error("unknown bot in group should fail")
	}
}

func TestProvisioner(t *testing.T) {
	m := NewManager("alpha")
	if _, err := m.ProvisionBot(context.Background(), gateway.BotSpec{Name: "new"}); err == nil {
		t.Error("provisioning without provisioner should fail")
	}
	var got gateway.BotSpec
	m.SetProvisioner(func(_ context.Context, spec gateway.BotSpec) (string, error) {
		got = spec
		return "newbot", nil
	})
	if m.Has("newbot") {
		t.Error("Has should be false before provisioning")
	}
	name, err := m.ProvisionBot(context.Background(), gateway.BotSpec{Name: "new", Prompt: "p"})
	if err != nil || name != "newbot" || got.Name != "new" || got.Prompt != "p" {
		t.Errorf("ProvisionBot = (%q, %v), spec %+v", name, err, got)
	}
	// Manager satisfies the gateway contracts.
	var _ gateway.BotProvisioner = m
	var _ gateway.GroupChatter = m
}

func TestAskBotTool(t *testing.T) {
	m := NewManager("alpha")
	alpha, _ := namedBot(t, "alpha", "a")
	beta, _ := namedBot(t, "beta", "beta answer")
	m.Add(alpha)
	m.Add(beta)
	tl := tool.AskBotTool("alpha", m.AskBot)
	ctx := tool.WithTurn(context.Background(), tool.Turn{BotName: "alpha", ConvID: "c9"})
	out, err := tl.Execute(ctx, []byte(`{"bot":"beta","message":"question"}`))
	if err != nil {
		t.Fatalf("ask_bot: %v", err)
	}
	if out != "beta answer" {
		t.Errorf("ask_bot reply = %q", out)
	}
	if _, err := tl.Execute(ctx, []byte(`{"bot":"ghost","message":"q"}`)); err == nil {
		t.Error("ask_bot unknown bot should fail")
	}
}
