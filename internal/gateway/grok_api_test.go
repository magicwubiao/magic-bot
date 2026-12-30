package gateway

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/magicwubiao/magic-bot/internal/approval"
	"github.com/magicwubiao/magic-bot/internal/config"
	"github.com/magicwubiao/magic-bot/internal/connector"
	"github.com/magicwubiao/magic-bot/internal/routine"
	"github.com/magicwubiao/magic-bot/internal/skill"
	"github.com/magicwubiao/magic-bot/internal/store"
)

// grokHandler extends the stream stub with runtime provisioning and group chat.
type grokHandler struct {
	*streamHandlerStub
	mu          sync.Mutex
	provisioned []BotSpec
}

func (h *grokHandler) ProvisionBot(_ context.Context, spec BotSpec) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.provisioned = append(h.provisioned, spec)
	return "bot-" + spec.Name, nil
}

func (h *grokHandler) GroupReply(_ context.Context, groupID string, bots []string, text string) (string, error) {
	return "group " + groupID + " [" + strings.Join(bots, ",") + "]: " + text, nil
}

type grokEnv struct {
	srv        *HTTPServer
	db         *store.DB
	h          *grokHandler
	approvals  *approval.Manager
	skills     *skill.Service
	routines   *routine.Service
	connectors *connector.Service
}

func testLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func newGrokEnv(t *testing.T, mutate func(*HTTPServerOptions)) *grokEnv {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "grok.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	logger := testLogger()
	h := &grokHandler{streamHandlerStub: &streamHandlerStub{reply: "ok"}}
	en := &grokEnv{
		db:         db,
		h:          h,
		approvals:  approval.New(db, 3*time.Second, logger),
		skills:     skill.New(db, logger),
		routines:   routine.New(db, logger),
		connectors: connector.New(map[string]config.ConnectorConfig{"acme": {Kind: "generic", ClientID: "cid", ClientSecret: "csec", AuthURL: "https://auth.example/authorize", TokenURL: "https://auth.example/token", APIBase: "https://api.example"}}, db, "test-secret", logger),
	}
	en.routines.SetRunner(func(_ context.Context, _ string, _ string, text string) (string, error) {
		return "result:" + text, nil
	})
	opts := HTTPServerOptions{
		Version:           "test",
		Logger:            logger,
		DB:                db,
		Approvals:         en.approvals,
		Skills:            en.skills,
		Routines:          en.routines,
		Connectors:        en.connectors,
		DefaultPlan:       "free",
		AllowRegistration: true,
		Plans: []config.PlanConfig{
			{ID: "free", Name: "Free", MonthlyTokens: 1000},
			{ID: "pro", Name: "Pro", MonthlyTokens: 50000, MaxSeats: 2},
		},
		Pricing: map[string]store.Price{"gpt-fake": {PromptPerMillion: 1, CompletionPerMillion: 2}},
	}
	if mutate != nil {
		mutate(&opts)
	}
	en.srv = NewHTTPServer(h, opts)
	return en
}

func (en *grokEnv) admin(t *testing.T) map[string]string {
	t.Helper()
	c := registerFirstAdmin(t, &testPlatform{srv: en.srv, db: en.db})
	return cookieHeader(c)
}

func TestGrokPWAAndProviders(t *testing.T) {
	en := newGrokEnv(t, nil)
	rec := doRequest(t, en.srv, http.MethodGet, "/manifest.webmanifest", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"magic-bot"`) || !strings.Contains(rec.Body.String(), "start_url") {
		t.Fatalf("manifest = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, en.srv, http.MethodGet, "/sw.js", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "addEventListener") {
		t.Fatalf("sw.js = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, en.srv, http.MethodGet, "/api/auth/providers", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"password":true`) || !strings.Contains(rec.Body.String(), `"enabled":false`) {
		t.Fatalf("auth providers = %d %s", rec.Code, rec.Body.String())
	}
}

func TestGrokApprovalsAPI(t *testing.T) {
	en := newGrokEnv(t, nil)
	admin := en.admin(t)

	// Unauthenticated access is rejected.
	if rec := doRequest(t, en.srv, http.MethodGet, "/api/approvals", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated approvals = %d", rec.Code)
	}

	reqCh := make(chan approval.Request, 1)
	en.approvals.SetNotify(func(_ context.Context, r approval.Request) { reqCh <- r })
	type askResult struct {
		ok     bool
		reason string
	}
	resCh := make(chan askResult, 1)
	go func() {
		ok, reason := en.approvals.Ask(context.Background(), approval.Request{Bot: "assistant", Tool: "shell_exec", Args: `{"command":"rm -rf /tmp/x"}`})
		resCh <- askResult{ok, reason}
	}()
	req := <-reqCh

	rec := doRequest(t, en.srv, http.MethodGet, "/api/approvals?status=pending", "", admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), req.ID) {
		t.Fatalf("list approvals = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, en.srv, http.MethodGet, "/api/approvals/"+req.ID, "", admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "shell_exec") {
		t.Fatalf("get approval = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, en.srv, http.MethodPost, "/api/approvals/"+req.ID+"/resolve", `{"approve":true,"reason":"ok"}`, admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"approved"`) {
		t.Fatalf("resolve approval = %d %s", rec.Code, rec.Body.String())
	}
	select {
	case res := <-resCh:
		if !res.ok || res.reason != "approved" {
			t.Errorf("Ask = (%v, %q)", res.ok, res.reason)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiting Ask did not wake up")
	}
	// Resolving an already resolved request conflicts.
	if rec := doRequest(t, en.srv, http.MethodPost, "/api/approvals/"+req.ID+"/resolve", `{"approve":false}`, admin); rec.Code != http.StatusConflict {
		t.Errorf("second resolve = %d, want 409", rec.Code)
	}
	if rec := doRequest(t, en.srv, http.MethodGet, "/api/approvals/ap-missing", "", admin); rec.Code != http.StatusNotFound {
		t.Errorf("missing approval = %d, want 404", rec.Code)
	}
}

func TestGrokSkillsAPI(t *testing.T) {
	en := newGrokEnv(t, nil)
	admin := en.admin(t)

	rec := doRequest(t, en.srv, http.MethodPost, "/api/skills", `{"name":"Release Notes","description":"write notes","content":"1. collect\n2. summarize"}`, admin)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create skill = %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Skill store.Skill `json:"skill"`
	}
	decodeJSONBody(t, rec, &created)
	if created.Skill.ID == 0 || created.Skill.Name != "release-notes" {
		t.Fatalf("created skill = %+v", created.Skill)
	}
	rec = doRequest(t, en.srv, http.MethodGet, "/api/skills", "", admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "release-notes") {
		t.Fatalf("list skills = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, en.srv, http.MethodPatch, "/api/skills/1", `{"enabled":false}`, admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enabled":false`) {
		t.Fatalf("update skill = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, en.srv, http.MethodGet, "/api/skills/1", "", admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "summarize") {
		t.Fatalf("get skill = %d %s", rec.Code, rec.Body.String())
	}
	// Invalid payload is rejected.
	if rec := doRequest(t, en.srv, http.MethodPost, "/api/skills", `{"name":"x","content":""}`, admin); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid skill = %d, want 400", rec.Code)
	}
	if rec := doRequest(t, en.srv, http.MethodDelete, "/api/skills/1", "", admin); rec.Code != http.StatusOK {
		t.Errorf("delete skill = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, en.srv, http.MethodGet, "/api/skills/1", "", admin); rec.Code != http.StatusNotFound {
		t.Errorf("deleted skill still readable: %d", rec.Code)
	}
}

func TestGrokRoutinesAndEventsAPI(t *testing.T) {
	en := newGrokEnv(t, nil)
	admin := en.admin(t)

	rec := doRequest(t, en.srv, http.MethodPost, "/api/routines", `{"name":"Morning","prompt":"summarize news","cron":"0 9 * * *"}`, admin)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create routine = %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Routine store.Routine `json:"routine"`
	}
	decodeJSONBody(t, rec, &created)
	rt := created.Routine
	if rt.ID == "" || rt.NextRunAt == nil {
		t.Fatalf("routine = %+v", rt)
	}
	if rec := doRequest(t, en.srv, http.MethodPost, "/api/routines", `{"name":"bad","prompt":"x","cron":"nope"}`, admin); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid cron = %d, want 400", rec.Code)
	}

	rec = doRequest(t, en.srv, http.MethodPost, "/api/routines/"+rt.ID+"/run", `{}`, admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"ok"`) || !strings.Contains(rec.Body.String(), "result:summarize news") {
		t.Fatalf("run routine = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, en.srv, http.MethodGet, "/api/routines/"+rt.ID+"/runs", "", admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"ok"`) {
		t.Fatalf("list runs = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, en.srv, http.MethodPost, "/api/routines/"+rt.ID+"/pause", `{}`, admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enabled":false`) {
		t.Fatalf("pause = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, en.srv, http.MethodPost, "/api/routines/"+rt.ID+"/resume", `{}`, admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enabled":true`) {
		t.Fatalf("resume = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, en.srv, http.MethodPatch, "/api/routines/"+rt.ID, `{"name":"Renamed"}`, admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Renamed") {
		t.Fatalf("patch = %d %s", rec.Code, rec.Body.String())
	}

	// Event-triggered routines.
	rec = doRequest(t, en.srv, http.MethodPost, "/api/routines", `{"name":"OnPush","prompt":"handled {{event}} {{payload}}","event":"github.*"}`, admin)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create event routine = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, en.srv, http.MethodPost, "/api/events/github.push?idem=d1", `{"ref":"main"}`, admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"matched":1`) {
		t.Fatalf("emit event = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, en.srv, http.MethodPost, "/api/events/unmatched.event", `{}`, admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"matched":0`) {
		t.Fatalf("emit unmatched = %d %s", rec.Code, rec.Body.String())
	}

	if rec := doRequest(t, en.srv, http.MethodDelete, "/api/routines/"+rt.ID, "", admin); rec.Code != http.StatusOK {
		t.Errorf("delete routine = %d", rec.Code)
	}
	if rec := doRequest(t, en.srv, http.MethodGet, "/api/routines/"+rt.ID, "", admin); rec.Code != http.StatusNotFound {
		t.Errorf("deleted routine = %d, want 404", rec.Code)
	}
}

func TestGrokOAuthFlowAPI(t *testing.T) {
	en := newGrokEnv(t, nil)
	admin := en.admin(t)
	rec := doRequest(t, en.srv, http.MethodGet, "/api/oauth/providers", "", admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"acme"`) {
		t.Fatalf("providers = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, en.srv, http.MethodGet, "/api/oauth/accounts", "", admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"accounts":[]`) {
		t.Fatalf("accounts = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, en.srv, http.MethodGet, "/api/oauth/acme/start", "", admin)
	if rec.Code != http.StatusFound {
		t.Fatalf("start = %d %s", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, "https://auth.example/authorize?") || !strings.Contains(loc, "client_id=cid") || !strings.Contains(loc, "state=") {
		t.Errorf("redirect location = %q", loc)
	}
	if rec := doRequest(t, en.srv, http.MethodGet, "/api/oauth/acme/callback?state=bogus&code=x", "", admin); rec.Code != http.StatusBadRequest {
		t.Errorf("bad state = %d, want 400", rec.Code)
	}
	if rec := doRequest(t, en.srv, http.MethodGet, "/api/oauth/nope/start", "", admin); rec.Code != http.StatusNotFound {
		t.Errorf("unknown connector = %d, want 404", rec.Code)
	}
}

func TestGrokGroupChatAndMediaAPI(t *testing.T) {
	en := newGrokEnv(t, nil)
	admin := en.admin(t)
	rec := doRequest(t, en.srv, http.MethodPost, "/api/group/chat", `{"group_id":"g1","bots":["alpha","beta"],"message":"hello team"}`, admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "group g1 [alpha,beta]: hello team") {
		t.Fatalf("group chat = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, en.srv, http.MethodPost, "/api/group/chat", `{"bots":["a"],"message":""}`, admin); rec.Code != http.StatusBadRequest {
		t.Errorf("empty group message = %d, want 400", rec.Code)
	}
	if rec := doRequest(t, en.srv, http.MethodPost, "/api/group/chat", `{"bots":["a","b","c","d","e","f","g","h","i"],"message":"x"}`, admin); rec.Code != http.StatusBadRequest {
		t.Errorf("too many bots = %d, want 400", rec.Code)
	}
	if rec := doRequest(t, en.srv, http.MethodPost, "/api/media/transcribe", `{}`, admin); rec.Code != http.StatusNotImplemented {
		t.Errorf("media disabled = %d, want 501", rec.Code)
	}
}

func TestGrokBillingAndTeamAPI(t *testing.T) {
	en := newGrokEnv(t, nil)
	admin := en.admin(t)
	rec := doRequest(t, en.srv, http.MethodGet, "/api/billing/plans", "", admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"default_plan":"free"`) || !strings.Contains(rec.Body.String(), `"id":"pro"`) {
		t.Fatalf("plans = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, en.srv, http.MethodPost, "/api/billing/subscription", `{"plan":"pro"}`, admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"plan":"pro"`) {
		t.Fatalf("subscribe = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, en.srv, http.MethodGet, "/api/billing/subscription", "", admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"plan":"pro"`) || !strings.Contains(rec.Body.String(), `"monthly_tokens":50000`) {
		t.Fatalf("subscription = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, en.srv, http.MethodPost, "/api/billing/subscription", `{"plan":"gold"}`, admin); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown plan = %d, want 400", rec.Code)
	}

	// Second user registers (AllowRegistration is on).
	rec = doRequest(t, en.srv, http.MethodPost, "/api/auth/register", `{"email":"bob@example.com","password":"password123","name":"Bob"}`, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("register bob = %d %s", rec.Code, rec.Body.String())
	}
	// Bob cannot switch to an unknown plan or touch admin's subscription (only self).
	// Bob cannot create a team on a paid plan himself; he must order an upgrade.
	bobCookie := cookieHeader(sessionCookie(t, rec))
	if rec := doRequest(t, en.srv, http.MethodPost, "/api/team", `{"name":"Acme","plan":"pro"}`, bobCookie); rec.Code != http.StatusForbidden {
		t.Fatalf("bob creates pro team = %d %s, want 403", rec.Code, rec.Body.String())
	}
	// Bob creates a team on the default (free) plan and becomes its owner.
	rec = doRequest(t, en.srv, http.MethodPost, "/api/team", `{"name":"Acme"}`, bobCookie)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create team = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, en.srv, http.MethodPost, "/api/team", `{"name":"Again"}`, bobCookie); rec.Code != http.StatusConflict {
		t.Errorf("second team = %d, want 409", rec.Code)
	}
	rec = doRequest(t, en.srv, http.MethodGet, "/api/team", "", bobCookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"Acme"`) {
		t.Fatalf("get team = %d %s", rec.Code, rec.Body.String())
	}
	// Bob (owner) adds admin as a member; seat limit is 2.
	rec = doRequest(t, en.srv, http.MethodPost, "/api/team/members", `{"email":"admin@example.com","role":"member"}`, bobCookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("add member = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, en.srv, http.MethodPost, "/api/team/members", `{"email":"carol@example.com"}`, bobCookie)
	if rec.Code != http.StatusNotFound {
		t.Errorf("add unknown user = %d, want 404", rec.Code)
	}
	owner, err := en.db.UserByEmail(context.Background(), "bob@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if rec := doRequest(t, en.srv, http.MethodDelete, "/api/team/members/"+itoa(owner.ID), "", bobCookie); rec.Code != http.StatusConflict {
		t.Errorf("remove owner = %d, want 409", rec.Code)
	}
	adminUser, _ := en.db.UserByEmail(context.Background(), "admin@example.com")
	rec = doRequest(t, en.srv, http.MethodDelete, "/api/team/members/"+itoa(adminUser.ID), "", bobCookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("remove member = %d %s", rec.Code, rec.Body.String())
	}
	// Non-owner (admin) cannot add members to bob's team.
	if rec := doRequest(t, en.srv, http.MethodPost, "/api/team/members", `{"email":"admin@example.com"}`, admin); rec.Code != http.StatusNotFound {
		t.Errorf("admin not in team should 404, got %d", rec.Code)
	}
}

func TestGrokTemplatesAPI(t *testing.T) {
	en := newGrokEnv(t, nil)
	admin := en.admin(t)
	rec := doRequest(t, en.srv, http.MethodPost, "/api/templates", `{"name":"researcher","description":"deep research","category":"research","prompt":"you research","tools":["web_search"],"skills":["triage"]}`, admin)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create template = %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Template store.BotTemplate `json:"template"`
	}
	decodeJSONBody(t, rec, &created)
	tmpl := created.Template
	if tmpl.ID == 0 || tmpl.Name != "researcher" || tmpl.Installs != 0 {
		t.Fatalf("template = %+v", tmpl)
	}
	if rec := doRequest(t, en.srv, http.MethodPost, "/api/templates", `{"name":"researcher","prompt":"dup"}`, admin); rec.Code != http.StatusConflict {
		t.Errorf("duplicate template = %d, want 409", rec.Code)
	}
	rec = doRequest(t, en.srv, http.MethodGet, "/api/templates", "", admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "researcher") {
		t.Fatalf("list templates = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, en.srv, http.MethodPost, "/api/templates/"+itoa(tmpl.ID)+"/install", `{"name":"my-researcher"}`, admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"bot":"bot-my-researcher"`) {
		t.Fatalf("install template = %d %s", rec.Code, rec.Body.String())
	}
	en.h.mu.Lock()
	if len(en.h.provisioned) != 1 {
		t.Fatalf("provisioned = %+v", en.h.provisioned)
	}
	spec := en.h.provisioned[0]
	en.h.mu.Unlock()
	if spec.Name != "my-researcher" || spec.Prompt != "you research" || spec.OwnerID == 0 ||
		len(spec.Tools) != 1 || spec.Tools[0] != "web_search" || len(spec.Skills) != 1 {
		t.Errorf("provisioned spec = %+v", spec)
	}
	rec = doRequest(t, en.srv, http.MethodGet, "/api/templates/"+itoa(tmpl.ID), "", admin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"installs":1`) {
		t.Fatalf("template after install = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, en.srv, http.MethodDelete, "/api/templates/"+itoa(tmpl.ID), "", admin); rec.Code != http.StatusOK {
		t.Errorf("delete template = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, en.srv, http.MethodGet, "/api/templates/"+itoa(tmpl.ID), "", admin); rec.Code != http.StatusNotFound {
		t.Errorf("deleted template = %d, want 404", rec.Code)
	}
}
