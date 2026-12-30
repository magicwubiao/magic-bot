package skill

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/magicwubiao/magic-bot/internal/llm"
	"github.com/magicwubiao/magic-bot/internal/store"
	"github.com/magicwubiao/magic-bot/internal/tool"
)

func testDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "skill.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestNormalizeName(t *testing.T) {
	cases := map[string]string{
		"  Release Notes ":  "release-notes",
		"deploy.Prod/Steps": "deploy-prod-steps",
		"a_b-c":             "a_b-c",
		"发布流程":              "发布流程",
		"!!!":               "",
	}
	for in, want := range cases {
		if got := NormalizeName(in); got != want {
			t.Errorf("NormalizeName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSaveAndPromptFor(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	sk, err := Save(ctx, db, 1, "Release Notes", "how to write release notes", "1. collect commits\n2. group by area")
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if sk.Name != "release-notes" || !sk.Enabled || sk.OwnerID != 1 {
		t.Fatalf("skill = %+v", sk)
	}
	// Saving again updates instead of duplicating.
	sk2, err := Save(ctx, db, 1, "release-notes", "updated desc", "new body")
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if sk2.ID != sk.ID || sk2.Content != "new body" {
		t.Fatalf("updated skill = %+v", sk2)
	}
	list, _ := db.ListSkills(ctx, 0, true)
	if len(list) != 1 {
		t.Fatalf("skill count = %d, want 1", len(list))
	}

	svc := New(db, quietLogger())
	prompt := svc.PromptFor(ctx, []string{"release-notes"})
	for _, want := range []string{"## Skills", "### Skill: release-notes", "updated desc", "new body"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt missing %q:\n%s", want, prompt)
		}
	}
	if got := svc.PromptFor(ctx, []string{"missing"}); got != "" {
		t.Errorf("missing skill prompt = %q, want empty", got)
	}
	if got := svc.PromptFor(ctx, nil); got != "" {
		t.Errorf("nil names prompt = %q, want empty", got)
	}
	all := svc.PromptFor(ctx, []string{"*"})
	if !strings.Contains(all, "release-notes") {
		t.Errorf("wildcard prompt = %q", all)
	}
	// Disabled skills are skipped.
	sk2.Enabled = false
	if err := db.UpdateSkill(ctx, sk2); err != nil {
		t.Fatal(err)
	}
	if got := svc.PromptFor(ctx, []string{"release-notes"}); got != "" {
		t.Errorf("disabled skill still injected: %q", got)
	}
}

func TestSaveValidation(t *testing.T) {
	db := testDB(t)
	if _, err := Save(context.Background(), db, 0, "", "", "x"); err == nil {
		t.Error("empty name should fail")
	}
	if _, err := Save(context.Background(), db, 0, "a", "", "  "); err == nil {
		t.Error("empty content should fail")
	}
}

func TestTools(t *testing.T) {
	db := testDB(t)
	svc := New(db, quietLogger())
	ctx := context.Background()
	var names []string
	for _, tl := range svc.Tools(5) {
		names = append(names, tl.Name())
	}
	if strings.Join(names, ",") != "skill_list,skill_read,skill_save" {
		t.Fatalf("tools = %v", names)
	}
	save := svc.Tools(5)[2]
	if _, err := save.Execute(ctx, json.RawMessage(`{"name":"triage","description":"bug triage","content":"steps"}`)); err != nil {
		t.Fatalf("save tool: %v", err)
	}
	list := svc.Tools(5)[0]
	out, err := list.Execute(ctx, json.RawMessage(`{}`))
	if err != nil || !strings.Contains(out, "triage") {
		t.Errorf("list tool = (%q, %v)", out, err)
	}
	read := svc.Tools(5)[1]
	out, err = read.Execute(ctx, json.RawMessage(`{"name":"triage"}`))
	if err != nil || !strings.Contains(out, "steps") {
		t.Errorf("read tool = (%q, %v)", out, err)
	}
	if _, err := read.Execute(ctx, json.RawMessage(`{"name":"nope"}`)); err == nil {
		t.Error("reading missing skill should fail")
	}
}

type stubClient struct {
	reply string
	err   error
	req   llm.Request
}

func (c *stubClient) Chat(_ context.Context, req llm.Request) (*llm.Response, error) {
	c.req = req
	if c.err != nil {
		return nil, c.err
	}
	return &llm.Response{Content: c.reply}, nil
}

func (c *stubClient) ChatStream(_ context.Context, req llm.Request, onDelta func(string)) (*llm.Response, error) {
	resp, err := c.Chat(context.Background(), req)
	if err == nil && onDelta != nil {
		onDelta(resp.Content)
	}
	return resp, err
}

func TestSummarize(t *testing.T) {
	client := &stubClient{reply: "```json\n{\"name\":\"Bug Triage\",\"description\":\"triage incoming bugs\",\"content\":\"1. repro\\n2. prioritize\"}\n```"}
	name, desc, content, err := Summarize(context.Background(), client, "gpt-fake", "user: how do you triage?\nassistant: ...")
	if err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	if name != "bug-triage" || desc != "triage incoming bugs" || !strings.Contains(content, "prioritize") {
		t.Errorf("Summarize = (%q, %q, %q)", name, desc, content)
	}
	if client.req.Model != "gpt-fake" || len(client.req.Messages) != 2 {
		t.Errorf("request = %+v", client.req)
	}

	// Empty name signals no reusable skill.
	client.reply = `{"name":"","description":"","content":""}`
	if name, _, _, err := Summarize(context.Background(), client, "m", "chat"); err != nil || name != "" {
		t.Errorf("no-skill result = (%q, %v)", name, err)
	}

	client.reply = "not json"
	if _, _, _, err := Summarize(context.Background(), client, "m", "chat"); err == nil {
		t.Error("invalid JSON should fail")
	}
	if _, _, _, err := Summarize(context.Background(), nil, "m", "chat"); err == nil {
		t.Error("nil client should fail")
	}
	client.err = errors.New("boom")
	client.reply = ""
	if _, _, _, err := Summarize(context.Background(), client, "m", "chat"); err == nil {
		t.Error("client error should propagate")
	}
}

func TestToolsOwnerIsolation(t *testing.T) {
	db := testDB(t)
	svc := New(db, quietLogger())
	ctxFor := func(uid string) context.Context {
		return tool.WithTurn(context.Background(), tool.Turn{Platform: "http", UserID: uid})
	}
	save := func(uid, name, content string) {
		t.Helper()
		if _, err := svc.Tools(0)[2].Execute(ctxFor(uid), json.RawMessage(`{"name":"`+name+`","content":"`+content+`"}`)); err != nil {
			t.Fatalf("save as %s: %v", uid, err)
		}
	}
	save("7", "deploy", "user seven steps")
	save("8", "deploy", "user eight steps")

	list7, err := svc.Tools(0)[0].Execute(ctxFor("7"), json.RawMessage(`{}`))
	if err != nil || !strings.Contains(list7, "deploy") {
		t.Fatalf("list for 7 = (%q, %v)", list7, err)
	}
	// Reading resolves the caller's own skill, not another account's.
	out7, err := svc.Tools(0)[1].Execute(ctxFor("7"), json.RawMessage(`{"name":"deploy"}`))
	if err != nil || !strings.Contains(out7, "user seven steps") {
		t.Errorf("read for 7 = (%q, %v)", out7, err)
	}
	// Saving with the same name under user 8 must not overwrite user 7's skill.
	out7, _ = svc.Tools(0)[1].Execute(ctxFor("7"), json.RawMessage(`{"name":"deploy"}`))
	if !strings.Contains(out7, "user seven steps") {
		t.Errorf("user 7 skill was overwritten: %q", out7)
	}
	// A user with no own skill cannot read another account's private skill.
	if _, err := svc.Tools(0)[1].Execute(ctxFor("9"), json.RawMessage(`{"name":"deploy"}`)); err == nil {
		t.Error("user 9 should not read other accounts' skills")
	}
	// A shared system skill (owner 0) remains readable by all and is not
	// overwritten by a personal save with the same name.
	if _, err := Save(context.Background(), db, 0, "shared", "", "system steps"); err != nil {
		t.Fatal(err)
	}
	save("7", "shared", "seven override")
	shared, err := db.SkillByNameOwned(context.Background(), "shared", 0)
	if err != nil || shared.Content != "system steps" {
		t.Fatalf("system skill changed: %+v, err=%v", shared, err)
	}
	own, err := svc.Tools(0)[1].Execute(ctxFor("7"), json.RawMessage(`{"name":"shared"}`))
	if err != nil || !strings.Contains(own, "seven override") {
		t.Errorf("owner-specific skill read = (%q, %v)", own, err)
	}
}
