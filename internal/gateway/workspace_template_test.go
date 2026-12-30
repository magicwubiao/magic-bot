package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/magicwubiao/magic-bot/internal/config"
	"github.com/magicwubiao/magic-bot/internal/store"
	"github.com/magicwubiao/magic-bot/internal/workspace"
)

type marketHandler struct {
	*streamHandlerStub
	bots        []BotInfo
	provisioned []BotSpec
	removed     []string
}

func (h *marketHandler) ListBots() []BotInfo { return h.bots }

func (h *marketHandler) ProvisionBot(_ context.Context, spec BotSpec) (string, error) {
	h.provisioned = append(h.provisioned, spec)
	return "bot-" + spec.Name, nil
}

func (h *marketHandler) Remove(name string) bool {
	h.removed = append(h.removed, name)
	found := false
	kept := h.bots[:0]
	for _, b := range h.bots {
		if b.Name == name {
			found = true
			continue
		}
		kept = append(kept, b)
	}
	h.bots = kept
	return found
}

type marketEnv struct {
	h   *marketHandler
	srv *HTTPServer
	db  *store.DB
	wss map[string]*workspace.Workspace
}

func newMarketEnv(t *testing.T) *marketEnv {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "market.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	h := &marketHandler{streamHandlerStub: &streamHandlerStub{reply: "ok"}}
	wss := map[string]*workspace.Workspace{}
	srv := NewHTTPServer(h, HTTPServerOptions{
		Version:           "test",
		Logger:            testLogger(),
		DB:                db,
		AllowRegistration: true,
		DefaultPlan:       "free",
		Plans: []config.PlanConfig{
			{ID: "free", Name: "Free", MonthlyTokens: 100000},
			{ID: "pro", Name: "Pro", MonthlyTokens: 500000},
		},
		WorkspaceResolver: func(bot string) *workspace.Workspace { return wss[bot] },
	})
	return &marketEnv{h: h, srv: srv, db: db, wss: wss}
}

func (e *marketEnv) registerAdmin(t *testing.T) (map[string]string, int64) {
	t.Helper()
	p := &testPlatform{srv: e.srv, db: e.db, h: e.h.streamHandlerStub}
	c := registerFirstAdmin(t, p)
	hdr := cookieHeader(c)
	return hdr, e.userID(t, hdr)
}

func (e *marketEnv) registerUser(t *testing.T, email string) (map[string]string, int64) {
	t.Helper()
	rec := registerUser(t, e.srv, email, "password123")
	if rec.Code != http.StatusCreated {
		t.Fatalf("register %s = %d %s", email, rec.Code, rec.Body.String())
	}
	hdr := cookieHeader(sessionCookie(t, rec))
	return hdr, e.userID(t, hdr)
}

func (e *marketEnv) userID(t *testing.T, hdr map[string]string) int64 {
	t.Helper()
	rec := doRequest(t, e.srv, http.MethodGet, "/api/auth/me", "", hdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("me = %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		User struct {
			ID int64 `json:"id"`
		} `json:"user"`
	}
	decodeJSONBody(t, rec, &out)
	return out.User.ID
}

func jsonHeaders(h *map[string]string) map[string]string {
	out := map[string]string{"Content-Type": "application/json"}
	if h != nil {
		for k, v := range *h {
			out[k] = v
		}
	}
	return out
}

func TestWorkspaceFilesAPI(t *testing.T) {
	env := newMarketEnv(t)
	adminH, adminID := env.registerAdmin(t)
	bobH, bobID := env.registerUser(t, "bob@example.com")
	_ = bobID

	ws, err := workspace.New(t.TempDir(), false, testLogger())
	if err != nil {
		t.Fatalf("workspace: %v", err)
	}
	env.wss["alpha"] = ws
	ws2, err := workspace.New(t.TempDir(), false, testLogger())
	if err != nil {
		t.Fatalf("workspace 2: %v", err)
	}
	env.wss["adminonly"] = ws2
	env.h.bots = []BotInfo{
		{Name: "alpha", Model: "m1", Default: true},
		{Name: "adminonly", OwnerID: adminID},
	}
	if err := env.db.UpsertDynamicBot(context.Background(), &store.DynamicBot{Name: "adminonly", OwnerID: adminID, Spec: `{}`}); err != nil {
		t.Fatalf("upsert dynamic bot: %v", err)
	}

	// Listing shows only accessible workspaces.
	rec := doRequest(t, env.srv, http.MethodGet, "/api/workspaces", "", bobH)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"alpha"`) || strings.Contains(rec.Body.String(), "adminonly") {
		t.Fatalf("bob workspaces = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, env.srv, http.MethodGet, "/api/workspaces", "", adminH)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"alpha"`) || !strings.Contains(rec.Body.String(), `"adminonly"`) {
		t.Fatalf("admin workspaces = %d %s", rec.Code, rec.Body.String())
	}

	// Private dynamic bot is not accessible to another account.
	rec = doRequest(t, env.srv, http.MethodGet, "/api/workspaces/adminonly/files", "", bobH)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("bob adminonly workspace = %d %s", rec.Code, rec.Body.String())
	}

	// Write JSON file into a nested directory.
	rec = doRequest(t, env.srv, http.MethodPut, "/api/workspaces/alpha/files/notes/hello.txt",
		`{"content":"hello world"}`, jsonHeaders(&adminH))
	if rec.Code != http.StatusOK {
		t.Fatalf("put file = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(ws.Root, "notes", "hello.txt")); err != nil {
		t.Fatalf("file not written: %v", err)
	}

	// Read raw file.
	rec = doRequest(t, env.srv, http.MethodGet, "/api/workspaces/alpha/files/notes/hello.txt", "", adminH)
	if rec.Code != http.StatusOK || rec.Body.String() != "hello world" || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("get file = %d %q %q", rec.Code, rec.Body.String(), rec.Header().Get("Content-Type"))
	}
	// Download mode sets attachment.
	rec = doRequest(t, env.srv, http.MethodGet, "/api/workspaces/alpha/files/notes/hello.txt?download=1", "", adminH)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Disposition"), "hello.txt") {
		t.Fatalf("download = %d %q", rec.Code, rec.Header().Get("Content-Disposition"))
	}

	// List directory via query and via trailing slash.
	rec = doRequest(t, env.srv, http.MethodGet, "/api/workspaces/alpha/files?path=notes", "", adminH)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "hello.txt") {
		t.Fatalf("list notes = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, env.srv, http.MethodGet, "/api/workspaces/alpha/files/notes/", "", adminH)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "hello.txt") {
		t.Fatalf("list notes slash = %d %s", rec.Code, rec.Body.String())
	}

	// Append via JSON PUT with path in body, and create via POST path-in-body.
	rec = doRequest(t, env.srv, http.MethodPut, "/api/workspaces/alpha/files/notes/hello.txt",
		`{"content":"!","append":true}`, jsonHeaders(&adminH))
	if rec.Code != http.StatusOK {
		t.Fatalf("append = %d %s", rec.Code, rec.Body.String())
	}
	if data, _ := ws.ReadBytes("notes/hello.txt", 1024); string(data) != "hello world!" {
		t.Fatalf("appended content = %q", data)
	}
	rec = doRequest(t, env.srv, http.MethodPost, "/api/workspaces/alpha/files",
		`{"path":"sub/b.txt","content":"abc"}`, jsonHeaders(&adminH))
	if rec.Code != http.StatusOK {
		t.Fatalf("post body path = %d %s", rec.Code, rec.Body.String())
	}
	// Raw POST with query path.
	rec = doRequest(t, env.srv, http.MethodPost, "/api/workspaces/alpha/files?path=raw.bin", "raw-bytes", adminH)
	if rec.Code != http.StatusOK {
		t.Fatalf("post raw = %d %s", rec.Code, rec.Body.String())
	}
	if data, _ := ws.ReadBytes("raw.bin", 1024); string(data) != "raw-bytes" {
		t.Fatalf("raw content = %q", data)
	}
	// Base64 content.
	rec = doRequest(t, env.srv, http.MethodPost, "/api/workspaces/alpha/files",
		`{"path":"b64.txt","content_base64":"aGk="}`, jsonHeaders(&adminH))
	if rec.Code != http.StatusOK {
		t.Fatalf("post b64 = %d %s", rec.Code, rec.Body.String())
	}
	if data, _ := ws.ReadBytes("b64.txt", 1024); string(data) != "hi" {
		t.Fatalf("b64 content = %q", data)
	}

	// Path traversal and reserved paths are rejected.
	rec = doRequest(t, env.srv, http.MethodPost, "/api/workspaces/alpha/files",
		`{"path":"../escape.txt","content":"x"}`, jsonHeaders(&adminH))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("traversal write = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, env.srv, http.MethodPut, "/api/workspaces/alpha/files/.browser/cookies.json",
		`{"content":"x"}`, jsonHeaders(&adminH))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("reserved write = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, env.srv, http.MethodDelete, "/api/workspaces/alpha/files/.browser", "", adminH)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("reserved delete = %d %s", rec.Code, rec.Body.String())
	}

	// .browser is hidden from root listings.
	if err := os.MkdirAll(filepath.Join(ws.Root, ".browser"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.Root, ".browser", "cookies.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rec = doRequest(t, env.srv, http.MethodGet, "/api/workspaces/alpha/files", "", adminH)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), ".browser") {
		t.Fatalf("root listing leaks .browser = %d %s", rec.Code, rec.Body.String())
	}

	// Delete non-empty directory requires recursive=1.
	if _, err := ws.Save("dir/a.txt", []byte("a")); err != nil {
		t.Fatal(err)
	}
	rec = doRequest(t, env.srv, http.MethodDelete, "/api/workspaces/alpha/files/dir", "", adminH)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("delete non-empty dir = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, env.srv, http.MethodDelete, "/api/workspaces/alpha/files/dir?recursive=1", "", adminH)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete recursive = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(ws.Root, "dir")); !os.IsNotExist(err) {
		t.Fatalf("dir still exists: %v", err)
	}
	rec = doRequest(t, env.srv, http.MethodDelete, "/api/workspaces/alpha/files/missing.txt", "", adminH)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("delete missing = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, env.srv, http.MethodGet, "/api/workspaces/alpha/files/missing.txt", "", adminH)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("get missing = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, env.srv, http.MethodGet, "/api/workspaces/nope/files", "", adminH)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown bot = %d %s", rec.Code, rec.Body.String())
	}

	// Non-admin can use a shared (owner 0) bot workspace too.
	rec = doRequest(t, env.srv, http.MethodPost, "/api/workspaces/alpha/files",
		`{"path":"shared.txt","content":"from bob"}`, jsonHeaders(&bobH))
	if rec.Code != http.StatusOK {
		t.Fatalf("bob shared write = %d %s", rec.Code, rec.Body.String())
	}
}

func TestTemplateMarketAndBotUninstall(t *testing.T) {
	env := newMarketEnv(t)
	adminH, adminID := env.registerAdmin(t)
	bobH, bobID := env.registerUser(t, "bob@example.com")

	// Create two templates as admin.
	rec := doRequest(t, env.srv, http.MethodPost, "/api/templates",
		`{"name":"Coder","description":"writes code","category":"Dev","prompt":"You code","tools":["web_search"],"public":true}`,
		jsonHeaders(&adminH))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create coder = %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Template store.BotTemplate `json:"template"`
	}
	decodeJSONBody(t, rec, &created)
	coderID := created.Template.ID

	rec = doRequest(t, env.srv, http.MethodPost, "/api/templates",
		`{"name":"Writer","description":"writes prose","category":"Writing","prompt":"You write","public":true}`,
		jsonHeaders(&adminH))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create writer = %d %s", rec.Code, rec.Body.String())
	}
	decodeJSONBody(t, rec, &created)
	writerID := created.Template.ID

	// Search, category filter and sorting.
	rec = doRequest(t, env.srv, http.MethodGet, "/api/templates?q=coder", "", adminH)
	var listResp struct {
		Templates  []store.BotTemplate `json:"templates"`
		Total      int                 `json:"total"`
		Categories []string            `json:"categories"`
	}
	decodeJSONBody(t, rec, &listResp)
	if rec.Code != http.StatusOK || listResp.Total != 1 || listResp.Templates[0].Name != "Coder" {
		t.Fatalf("search = %d %s", rec.Code, rec.Body.String())
	}
	if len(listResp.Categories) != 2 {
		t.Fatalf("categories = %v", listResp.Categories)
	}
	rec = doRequest(t, env.srv, http.MethodGet, "/api/templates?category=writing", "", adminH)
	decodeJSONBody(t, rec, &listResp)
	if listResp.Total != 1 || listResp.Templates[0].Name != "Writer" {
		t.Fatalf("category filter = %s", rec.Body.String())
	}
	rec = doRequest(t, env.srv, http.MethodGet, "/api/templates?sort=name", "", adminH)
	decodeJSONBody(t, rec, &listResp)
	if len(listResp.Templates) != 2 || listResp.Templates[0].Name != "Coder" || listResp.Templates[1].Name != "Writer" {
		t.Fatalf("sort name = %s", rec.Body.String())
	}
	rec = doRequest(t, env.srv, http.MethodGet, "/api/templates?q=nomatch", "", adminH)
	decodeJSONBody(t, rec, &listResp)
	if listResp.Total != 0 {
		t.Fatalf("no-match search = %s", rec.Body.String())
	}

	// Edit template (partial update merges spec fields).
	rec = doRequest(t, env.srv, http.MethodPatch, "/api/templates/"+itoa(coderID),
		`{"prompt":"New prompt","model":"m1","tools":["a","b"]}`, jsonHeaders(&adminH))
	if rec.Code != http.StatusOK {
		t.Fatalf("patch coder = %d %s", rec.Code, rec.Body.String())
	}
	decodeJSONBody(t, rec, &created)
	if created.Template.Prompt != "New prompt" || created.Template.Name != "Coder" {
		t.Fatalf("patched template = %+v", created.Template)
	}
	var spec map[string]any
	if err := json.Unmarshal([]byte(created.Template.Spec), &spec); err != nil {
		t.Fatalf("spec json: %v", err)
	}
	if spec["model"] != "m1" || len(spec["tools"].([]any)) != 2 {
		t.Fatalf("merged spec = %v", spec)
	}
	// Empty name rejected.
	rec = doRequest(t, env.srv, http.MethodPut, "/api/templates/"+itoa(coderID), `{"name":"  "}`, jsonHeaders(&adminH))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty name = %d %s", rec.Code, rec.Body.String())
	}

	// Make Writer private again; bob must not see or install it.
	rec = doRequest(t, env.srv, http.MethodPatch, "/api/templates/"+itoa(writerID), `{"public":false}`, jsonHeaders(&adminH))
	if rec.Code != http.StatusOK {
		t.Fatalf("make private = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, env.srv, http.MethodGet, "/api/templates?q=Writer", "", bobH)
	decodeJSONBody(t, rec, &listResp)
	if listResp.Total != 0 {
		t.Fatalf("bob sees private template = %s", rec.Body.String())
	}
	rec = doRequest(t, env.srv, http.MethodGet, "/api/templates/"+itoa(writerID), "", bobH)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("bob get private = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, env.srv, http.MethodPost, "/api/templates/"+itoa(writerID)+"/install", `{"name":"stolen"}`, jsonHeaders(&bobH))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("bob install private = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, env.srv, http.MethodPatch, "/api/templates/"+itoa(coderID), `{"name":"Hijack"}`, jsonHeaders(&bobH))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("bob edit = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, env.srv, http.MethodDelete, "/api/templates/"+itoa(coderID), "", bobH)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("bob delete = %d %s", rec.Code, rec.Body.String())
	}

	// Bob installs the public template; owner and patched spec are carried over.
	rec = doRequest(t, env.srv, http.MethodPost, "/api/templates/"+itoa(coderID)+"/install", `{"name":"bobcoder"}`, jsonHeaders(&bobH))
	if rec.Code != http.StatusOK {
		t.Fatalf("bob install = %d %s", rec.Code, rec.Body.String())
	}
	if len(env.h.provisioned) != 1 {
		t.Fatalf("provisioned = %+v", env.h.provisioned)
	}
	got := env.h.provisioned[0]
	if got.Name != "bobcoder" || got.OwnerID != bobID || got.Prompt != "New prompt" || got.Model != "m1" || len(got.Tools) != 2 {
		t.Fatalf("install spec = %+v", got)
	}

	// Bot visibility: private dynamic bots hidden from other accounts.
	env.h.bots = []BotInfo{
		{Name: "shared"},
		{Name: "adminbot", OwnerID: adminID},
		{Name: "bobbot", OwnerID: bobID},
	}
	for _, name := range []string{"adminbot", "bobbot"} {
		owner := adminID
		if name == "bobbot" {
			owner = bobID
		}
		if err := env.db.UpsertDynamicBot(context.Background(), &store.DynamicBot{Name: name, OwnerID: owner, Spec: `{}`}); err != nil {
			t.Fatalf("upsert %s: %v", name, err)
		}
	}
	rec = doRequest(t, env.srv, http.MethodGet, "/api/bots", "", bobH)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "adminbot") || !strings.Contains(rec.Body.String(), "bobbot") {
		t.Fatalf("bob bots = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, env.srv, http.MethodGet, "/api/bots/adminbot", "", bobH)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("bob get adminbot = %d %s", rec.Code, rec.Body.String())
	}

	// Owner uninstalls own dynamic bot.
	rec = doRequest(t, env.srv, http.MethodDelete, "/api/bots/bobbot", "", bobH)
	if rec.Code != http.StatusOK {
		t.Fatalf("bob uninstall = %d %s", rec.Code, rec.Body.String())
	}
	if len(env.h.removed) != 1 || env.h.removed[0] != "bobbot" {
		t.Fatalf("removed = %v", env.h.removed)
	}
	if _, err := env.db.DynamicBotByName(context.Background(), "bobbot"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("dynamic bot still in db: %v", err)
	}
	rec = doRequest(t, env.srv, http.MethodGet, "/api/bots/bobbot", "", bobH)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("deleted bot get = %d %s", rec.Code, rec.Body.String())
	}
	// Another user's bot and non-dynamic bots cannot be uninstalled.
	rec = doRequest(t, env.srv, http.MethodDelete, "/api/bots/adminbot", "", bobH)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("bob uninstall adminbot = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, env.srv, http.MethodDelete, "/api/bots/shared", "", adminH)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("uninstall configured bot = %d %s", rec.Code, rec.Body.String())
	}
	// Admin can uninstall any dynamic bot.
	rec = doRequest(t, env.srv, http.MethodDelete, "/api/bots/adminbot", "", adminH)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin uninstall = %d %s", rec.Code, rec.Body.String())
	}
}
