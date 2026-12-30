package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/magicwubiao/magic-bot/internal/kb"
	"github.com/magicwubiao/magic-bot/internal/store"
)

type testPlatform struct {
	srv *HTTPServer
	db  *store.DB
	h   *streamHandlerStub
}

// newTestPlatform builds an HTTPServer backed by a fresh SQLite database.
func newTestPlatform(t *testing.T, mutate func(*HTTPServerOptions)) *testPlatform {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	h := &streamHandlerStub{reply: "ok"}
	opts := HTTPServerOptions{
		Version: "test",
		Logger:  discardLogger(),
		DB:      db,
		Pricing: map[string]store.Price{
			"gpt-fake": {PromptPerMillion: 1, CompletionPerMillion: 2},
		},
	}
	if mutate != nil {
		mutate(&opts)
	}
	return &testPlatform{srv: NewHTTPServer(h, opts), db: db, h: h}
}

func sessionCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			return c
		}
	}
	t.Fatalf("no %s cookie in response (status %d): %s", sessionCookieName, rec.Code, rec.Body.String())
	return nil
}

func cookieHeader(c *http.Cookie) map[string]string {
	return map[string]string{"Cookie": c.Name + "=" + c.Value}
}

func bearerHeader(key string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + key}
}

func decodeJSONBody(t *testing.T, rec *httptest.ResponseRecorder, dst any) {
	t.Helper()
	if err := json.Unmarshal(rec.Body.Bytes(), dst); err != nil {
		t.Fatalf("decode body %q: %v", rec.Body.String(), err)
	}
}

func registerFirstAdmin(t *testing.T, p *testPlatform) *http.Cookie {
	t.Helper()
	rec := doRequest(t, p.srv, http.MethodPost, "/api/auth/register",
		`{"email":"Admin@Example.com","password":"password123","name":"Ada"}`, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("register = %d %s", rec.Code, rec.Body.String())
	}
	return sessionCookie(t, rec)
}

func TestAuthRegisterLoginRBACAndAudit(t *testing.T) {
	p := newTestPlatform(t, nil)

	// First account becomes admin and receives a hardened session cookie.
	rec := doRequest(t, p.srv, http.MethodPost, "/api/auth/register",
		`{"email":"Admin@Example.com","password":"password123","name":"Ada"}`, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("register = %d %s", rec.Code, rec.Body.String())
	}
	var reg struct {
		User struct {
			ID    int64  `json:"id"`
			Email string `json:"email"`
			Role  string `json:"role"`
		} `json:"user"`
	}
	decodeJSONBody(t, rec, &reg)
	if reg.User.Role != "admin" || reg.User.Email != "admin@example.com" || reg.User.ID == 0 {
		t.Fatalf("unexpected registered user: %+v", reg.User)
	}
	adminCookie := sessionCookie(t, rec)
	if !adminCookie.HttpOnly || adminCookie.SameSite != http.SameSiteLaxMode || adminCookie.Path != "/" {
		t.Errorf("cookie attributes: %+v", adminCookie)
	}
	if adminCookie.Value == "" || len(adminCookie.Value) < 32 {
		t.Errorf("session token too short: %q", adminCookie.Value)
	}

	// /api/auth/me reflects the cookie principal.
	rec = doRequest(t, p.srv, http.MethodGet, "/api/auth/me", "", cookieHeader(adminCookie))
	if rec.Code != http.StatusOK {
		t.Fatalf("me = %d %s", rec.Code, rec.Body.String())
	}
	var me struct {
		Authenticated bool   `json:"authenticated"`
		Source        string `json:"source"`
		Version       string `json:"version"`
		HasUsers      bool   `json:"has_users"`
		User          *struct {
			ID    int64  `json:"id"`
			Email string `json:"email"`
			Role  string `json:"role"`
		} `json:"user"`
	}
	decodeJSONBody(t, rec, &me)
	if !me.Authenticated || me.Source != "cookie" || !me.HasUsers || me.User == nil || me.User.Role != "admin" || me.Version != "test" {
		t.Fatalf("unexpected me: %+v", me)
	}

	// Registration is closed after the first account unless enabled.
	rec = doRequest(t, p.srv, http.MethodPost, "/api/auth/register",
		`{"email":"second@example.com","password":"password123"}`, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("closed registration = %d %s", rec.Code, rec.Body.String())
	}

	// Wrong password rejected; right password issues a session.
	rec = doRequest(t, p.srv, http.MethodPost, "/api/auth/login",
		`{"email":"admin@example.com","password":"wrongpass1"}`, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad login = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, p.srv, http.MethodPost, "/api/auth/login",
		`{"email":"ADMIN@example.com","password":"password123"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("login = %d %s", rec.Code, rec.Body.String())
	}
	loginCookie := sessionCookie(t, rec)
	if loginCookie.Value == adminCookie.Value {
		t.Error("login did not rotate the session token")
	}

	// Admin creates a regular user.
	rec = doRequest(t, p.srv, http.MethodPost, "/api/admin/users",
		`{"email":"user@example.com","password":"password123","name":"Uma","monthly_token_quota":500}`,
		cookieHeader(adminCookie))
	if rec.Code != http.StatusCreated {
		t.Fatalf("admin create user = %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		User struct {
			ID                int64  `json:"id"`
			Role              string `json:"role"`
			MonthlyTokenQuota int64  `json:"monthly_token_quota"`
		} `json:"user"`
	}
	decodeJSONBody(t, rec, &created)
	if created.User.ID == 0 || created.User.Role != "user" || created.User.MonthlyTokenQuota != 500 {
		t.Fatalf("unexpected created user: %+v", created.User)
	}

	rec = doRequest(t, p.srv, http.MethodPost, "/api/auth/login",
		`{"email":"user@example.com","password":"password123"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("user login = %d %s", rec.Code, rec.Body.String())
	}
	userCookie := sessionCookie(t, rec)

	// RBAC: regular users cannot touch admin endpoints but can chat.
	for _, path := range []string{"/api/admin/users", "/api/admin/audit", "/api/stats", "/api/usage", "/metrics"} {
		rec = doRequest(t, p.srv, http.MethodGet, path, "", cookieHeader(userCookie))
		if rec.Code != http.StatusForbidden {
			t.Errorf("user GET %s = %d, want 403 (%s)", path, rec.Code, rec.Body.String())
		}
	}
	rec = doRequest(t, p.srv, http.MethodPost, "/api/chat", `{"text":"hello"}`, cookieHeader(userCookie))
	if rec.Code != http.StatusOK {
		t.Fatalf("user chat = %d %s", rec.Code, rec.Body.String())
	}
	// Anonymous callers are rejected once accounts exist.
	rec = doRequest(t, p.srv, http.MethodPost, "/api/chat", `{"text":"hello"}`, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous chat = %d, want 401", rec.Code)
	}

	// Admin can list users.
	rec = doRequest(t, p.srv, http.MethodGet, "/api/admin/users", "", cookieHeader(adminCookie))
	if rec.Code != http.StatusOK {
		t.Fatalf("admin list users = %d", rec.Code)
	}
	var list struct {
		Users []struct {
			ID    int64  `json:"id"`
			Email string `json:"email"`
			Role  string `json:"role"`
		} `json:"users"`
	}
	decodeJSONBody(t, rec, &list)
	if len(list.Users) != 2 {
		t.Fatalf("users = %+v", list.Users)
	}

	// CSRF: cross-origin cookie POSTs are rejected, same-origin allowed.
	cross := cookieHeader(userCookie)
	cross["Origin"] = "http://evil.example"
	if rec = doRequest(t, p.srv, http.MethodPost, "/api/chat", `{"text":"x"}`, cross); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin cookie POST = %d, want 403", rec.Code)
	}
	same := cookieHeader(userCookie)
	same["Origin"] = "http://example.com"
	if rec = doRequest(t, p.srv, http.MethodPost, "/api/chat", `{"text":"x"}`, same); rec.Code != http.StatusOK {
		t.Fatalf("same-origin cookie POST = %d, want 200", rec.Code)
	}

	// The last active admin cannot be demoted or disabled.
	if rec = doRequest(t, p.srv, http.MethodPatch, "/api/admin/users/"+itoa(reg.User.ID), `{"role":"user"}`, cookieHeader(adminCookie)); rec.Code != http.StatusBadRequest {
		t.Fatalf("demote last admin = %d, want 400", rec.Code)
	}
	if rec = doRequest(t, p.srv, http.MethodDelete, "/api/admin/users/"+itoa(reg.User.ID), "", cookieHeader(adminCookie)); rec.Code != http.StatusBadRequest {
		t.Fatalf("disable last admin = %d, want 400", rec.Code)
	}

	// Disabling a user blocks new logins.
	if rec = doRequest(t, p.srv, http.MethodDelete, "/api/admin/users/"+itoa(created.User.ID), "", cookieHeader(adminCookie)); rec.Code != http.StatusOK {
		t.Fatalf("disable user = %d %s", rec.Code, rec.Body.String())
	}
	if rec = doRequest(t, p.srv, http.MethodPost, "/api/auth/login", `{"email":"user@example.com","password":"password123"}`, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("disabled login = %d, want 403", rec.Code)
	}

	// Audit trail captured the security-relevant actions.
	rec = doRequest(t, p.srv, http.MethodGet, "/api/admin/audit?limit=100", "", cookieHeader(adminCookie))
	if rec.Code != http.StatusOK {
		t.Fatalf("audit = %d %s", rec.Code, rec.Body.String())
	}
	var audit struct {
		Entries []struct {
			Action string `json:"action"`
		} `json:"entries"`
		Total int `json:"total"`
	}
	decodeJSONBody(t, rec, &audit)
	actions := map[string]bool{}
	for _, e := range audit.Entries {
		actions[e.Action] = true
	}
	for _, want := range []string{"auth.register", "auth.login", "auth.login.failed", "admin.user.create", "admin.user.update"} {
		if !actions[want] {
			t.Errorf("audit missing action %q (have %v)", want, actions)
		}
	}
	if audit.Total < 5 {
		t.Errorf("audit total = %d", audit.Total)
	}

	// Logout invalidates the server-side session.
	if rec = doRequest(t, p.srv, http.MethodPost, "/api/auth/logout", "", cookieHeader(loginCookie)); rec.Code != http.StatusOK {
		t.Fatalf("logout = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, p.srv, http.MethodGet, "/api/auth/me", "", cookieHeader(loginCookie))
	decodeJSONBody(t, rec, &me)
	if me.Authenticated {
		t.Errorf("session still valid after logout: %+v", me)
	}
	// The other admin cookie is still valid.
	rec = doRequest(t, p.srv, http.MethodGet, "/api/auth/me", "", cookieHeader(adminCookie))
	decodeJSONBody(t, rec, &me)
	if !me.Authenticated {
		t.Errorf("other session was revoked by logout")
	}
}

func TestAuthOpenRegistrationAndValidation(t *testing.T) {
	p := newTestPlatform(t, func(o *HTTPServerOptions) { o.AllowRegistration = true })
	adminCookie := registerFirstAdmin(t, p)
	_ = adminCookie

	// Weak password / bad email rejected.
	if rec := doRequest(t, p.srv, http.MethodPost, "/api/auth/register", `{"email":"a@b.com","password":"short"}`, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("weak password = %d, want 400", rec.Code)
	}
	if rec := doRequest(t, p.srv, http.MethodPost, "/api/auth/register", `{"email":"not-an-email","password":"password123"}`, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad email = %d, want 400", rec.Code)
	}
	// Duplicate email conflict.
	if rec := doRequest(t, p.srv, http.MethodPost, "/api/auth/register", `{"email":"admin@example.com","password":"password123"}`, nil); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate register = %d, want 409", rec.Code)
	}
	// Open registration creates a regular user.
	rec := doRequest(t, p.srv, http.MethodPost, "/api/auth/register", `{"email":"second@example.com","password":"password123"}`, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("open register = %d %s", rec.Code, rec.Body.String())
	}
	var reg struct {
		User struct {
			Role string `json:"role"`
		} `json:"user"`
	}
	decodeJSONBody(t, rec, &reg)
	if reg.User.Role != "user" {
		t.Errorf("second registrant role = %q, want user", reg.User.Role)
	}
	if c := sessionCookie(t, rec); c.Value == "" {
		t.Error("missing cookie for second registrant")
	}
}

func TestAdminRegistrationSettingToggle(t *testing.T) {
	p := newTestPlatform(t, nil)
	adminCookie := registerFirstAdmin(t, p)

	me := struct {
		OpenRegistration bool `json:"open_registration"`
	}{}
	decodeJSONBody(t, doRequest(t, p.srv, http.MethodGet, "/api/auth/me", "", nil), &me)
	if me.OpenRegistration {
		t.Fatal("registration should be closed by default")
	}
	if rec := doRequest(t, p.srv, http.MethodPost, "/api/auth/register", `{"email":"bob@example.com","password":"password123"}`, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("closed register = %d, want 403", rec.Code)
	}

	// Only administrators may change the setting.
	if rec := doRequest(t, p.srv, http.MethodPatch, "/api/admin/settings", `{"allow_registration":true}`, nil); rec.Code == http.StatusOK {
		t.Fatal("anonymous settings update should be rejected")
	}
	if rec := doRequest(t, p.srv, http.MethodPatch, "/api/admin/settings", `{}`, cookieHeader(adminCookie)); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty settings update = %d, want 400", rec.Code)
	}

	rec := doRequest(t, p.srv, http.MethodPatch, "/api/admin/settings", `{"allow_registration":true}`, cookieHeader(adminCookie))
	if rec.Code != http.StatusOK {
		t.Fatalf("enable registration = %d %s", rec.Code, rec.Body.String())
	}
	var setting struct {
		AllowRegistration bool `json:"allow_registration"`
	}
	decodeJSONBody(t, rec, &setting)
	if !setting.AllowRegistration {
		t.Fatal("enable response should report true")
	}
	decodeJSONBody(t, doRequest(t, p.srv, http.MethodGet, "/api/auth/me", "", nil), &me)
	if !me.OpenRegistration {
		t.Fatal("/api/auth/me should report open registration")
	}

	userReg := doRequest(t, p.srv, http.MethodPost, "/api/auth/register",
		`{"email":"bob@example.com","password":"password123"}`, nil)
	if userReg.Code != http.StatusCreated {
		t.Fatalf("normal user registration = %d %s", userReg.Code, userReg.Body.String())
	}
	userCookie := cookieHeader(sessionCookie(t, userReg))
	if rec := doRequest(t, p.srv, http.MethodPatch, "/api/admin/settings", `{"allow_registration":false}`, userCookie); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin settings update = %d, want 403", rec.Code)
	}
	if rec := doRequest(t, p.srv, http.MethodPatch, "/api/admin/settings", `{"allow_registration":false}`, cookieHeader(adminCookie)); rec.Code != http.StatusOK {
		t.Fatalf("disable registration = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, p.srv, http.MethodPost, "/api/auth/register", `{"email":"carol@example.com","password":"password123"}`, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("register after disable = %d, want 403", rec.Code)
	}
}

func TestAPIKeysQuotaUsageAndRevoke(t *testing.T) {
	p := newTestPlatform(t, nil)
	adminCookie := registerFirstAdmin(t, p)

	// Anonymous/static principals cannot create keys: use a fresh server
	// without accounts to exercise the "no user account" branch.
	anon := newTestPlatform(t, nil)
	if rec := doRequest(t, anon.srv, http.MethodPost, "/api/keys", `{"name":"x"}`, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("anonymous key create = %d, want 400", rec.Code)
	}

	// Create a key as the admin.
	rec := doRequest(t, p.srv, http.MethodPost, "/api/keys",
		`{"name":"ci","rpm_limit":0,"monthly_token_limit":0}`, cookieHeader(adminCookie))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create key = %d %s", rec.Code, rec.Body.String())
	}
	var keyResp struct {
		Key    store.APIKey `json:"key"`
		APIKey string       `json:"api_key"`
	}
	decodeJSONBody(t, rec, &keyResp)
	if !strings.HasPrefix(keyResp.APIKey, "mb_") || len(keyResp.APIKey) != len("mb_")+48 {
		t.Fatalf("api_key = %q", keyResp.APIKey)
	}
	if keyResp.Key.ID == 0 || keyResp.Key.Prefix == "" || !keyResp.Key.Enabled {
		t.Fatalf("unexpected key metadata: %+v", keyResp.Key)
	}
	if strings.Contains(rec.Body.String(), keyResp.Key.KeyHash) && keyResp.Key.KeyHash != "" {
		t.Error("key hash leaked in response")
	}

	// Listing never returns the clear-text key.
	rec = doRequest(t, p.srv, http.MethodGet, "/api/keys", "", cookieHeader(adminCookie))
	if rec.Code != http.StatusOK {
		t.Fatalf("list keys = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), keyResp.APIKey) {
		t.Error("clear-text API key returned by list endpoint")
	}
	var list struct {
		Keys []store.APIKey `json:"keys"`
	}
	decodeJSONBody(t, rec, &list)
	if len(list.Keys) != 1 || list.Keys[0].ID != keyResp.Key.ID {
		t.Fatalf("keys = %+v", list.Keys)
	}

	// The key authenticates requests as its owner and namespaces conversations.
	rec = doRequest(t, p.srv, http.MethodGet, "/api/auth/me", "", bearerHeader(keyResp.APIKey))
	if rec.Code != http.StatusOK {
		t.Fatalf("me with key = %d %s", rec.Code, rec.Body.String())
	}
	var me struct {
		Authenticated bool   `json:"authenticated"`
		Source        string `json:"source"`
	}
	decodeJSONBody(t, rec, &me)
	if !me.Authenticated || me.Source != "api_key" {
		t.Fatalf("me with key: %+v", me)
	}
	rec = doRequest(t, p.srv, http.MethodPost, "/api/chat", `{"text":"hi"}`, bearerHeader(keyResp.APIKey))
	if rec.Code != http.StatusOK {
		t.Fatalf("chat with key = %d %s", rec.Code, rec.Body.String())
	}
	p.h.mu.Lock()
	lastConv := p.h.calls[len(p.h.calls)-1].conv
	p.h.mu.Unlock()
	if lastConv != "http:u1:default" {
		t.Errorf("conv = %q, want http:u1:default", lastConv)
	}

	// Quota: user monthly limit blocks chat with 429.
	if rec = doRequest(t, p.srv, http.MethodPatch, "/api/admin/users/1", `{"monthly_token_quota":50}`, cookieHeader(adminCookie)); rec.Code != http.StatusOK {
		t.Fatalf("set quota = %d %s", rec.Code, rec.Body.String())
	}
	ctx := context.Background()
	if err := p.db.RecordUsage(ctx, &store.UsageEvent{UserID: 1, APIKeyID: keyResp.Key.ID, Bot: "openai-gateway", Model: "gpt-fake", PromptTokens: 40, CompletionTokens: 20, TotalTokens: 60, CostMicros: 100, Outcome: "ok"}); err != nil {
		t.Fatalf("record usage: %v", err)
	}
	rec = doRequest(t, p.srv, http.MethodPost, "/api/chat", `{"text":"hi"}`, bearerHeader(keyResp.APIKey))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("over-quota chat = %d %s, want 429", rec.Code, rec.Body.String())
	}
	// Lift the user quota, then test the per-key monthly token limit.
	if rec = doRequest(t, p.srv, http.MethodPatch, "/api/admin/users/1", `{"monthly_token_quota":0}`, cookieHeader(adminCookie)); rec.Code != http.StatusOK {
		t.Fatalf("clear quota = %d", rec.Code)
	}
	rec = doRequest(t, p.srv, http.MethodPost, "/api/keys", `{"name":"limited","monthly_token_limit":10}`, cookieHeader(adminCookie))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create limited key = %d %s", rec.Code, rec.Body.String())
	}
	var limited struct {
		Key    store.APIKey `json:"key"`
		APIKey string       `json:"api_key"`
	}
	decodeJSONBody(t, rec, &limited)
	if err := p.db.RecordUsage(ctx, &store.UsageEvent{UserID: 1, APIKeyID: limited.Key.ID, Bot: "openai-gateway", Model: "gpt-fake", TotalTokens: 15, Outcome: "ok"}); err != nil {
		t.Fatalf("record usage: %v", err)
	}
	rec = doRequest(t, p.srv, http.MethodPost, "/api/chat", `{"text":"hi"}`, bearerHeader(limited.APIKey))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("key over-limit chat = %d %s, want 429", rec.Code, rec.Body.String())
	}

	// Usage summary reports the recorded events and monthly counters.
	rec = doRequest(t, p.srv, http.MethodGet, "/api/usage/summary?days=7", "", cookieHeader(adminCookie))
	if rec.Code != http.StatusOK {
		t.Fatalf("usage summary = %d %s", rec.Code, rec.Body.String())
	}
	var summary struct {
		Totals struct {
			Requests    int64 `json:"requests"`
			TotalTokens int64 `json:"total_tokens"`
			CostMicros  int64 `json:"cost_micros"`
		} `json:"totals"`
		MonthlyTokens     int64 `json:"monthly_tokens"`
		MonthlyTokenQuota int64 `json:"monthly_token_quota"`
		ByModel           []struct {
			Key string `json:"key"`
		} `json:"by_model"`
	}
	decodeJSONBody(t, rec, &summary)
	if summary.Totals.Requests != 2 || summary.Totals.TotalTokens != 75 || summary.MonthlyTokens != 75 {
		t.Fatalf("usage summary = %+v", summary)
	}
	if len(summary.ByModel) != 1 || summary.ByModel[0].Key != "gpt-fake" {
		t.Fatalf("by_model = %+v", summary.ByModel)
	}

	rec = doRequest(t, p.srv, http.MethodGet, "/api/usage/events?limit=10", "", cookieHeader(adminCookie))
	if rec.Code != http.StatusOK {
		t.Fatalf("usage events = %d", rec.Code)
	}
	var events struct {
		Events []store.UsageEvent `json:"events"`
	}
	decodeJSONBody(t, rec, &events)
	if len(events.Events) != 2 {
		t.Fatalf("events = %+v", events.Events)
	}

	// Unknown key rejected.
	if rec = doRequest(t, p.srv, http.MethodGet, "/api/bots", "", bearerHeader("mb_deadbeef")); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unknown key = %d, want 401", rec.Code)
	}

	// Revoke the first key; it stops working immediately.
	if rec = doRequest(t, p.srv, http.MethodDelete, "/api/keys/"+itoa(keyResp.Key.ID), "", cookieHeader(adminCookie)); rec.Code != http.StatusOK {
		t.Fatalf("revoke key = %d %s", rec.Code, rec.Body.String())
	}
	if rec = doRequest(t, p.srv, http.MethodGet, "/api/bots", "", bearerHeader(keyResp.APIKey)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked key = %d, want 401", rec.Code)
	}
	// Revoking again reports not found.
	if rec = doRequest(t, p.srv, http.MethodDelete, "/api/keys/"+itoa(keyResp.Key.ID), "", cookieHeader(adminCookie)); rec.Code != http.StatusNotFound {
		t.Fatalf("revoke again = %d, want 404", rec.Code)
	}
}

func TestKBRoutesOwnershipAndSearch(t *testing.T) {
	p := newTestPlatform(t, func(o *HTTPServerOptions) {
		o.Knowledge = kb.New(o.DB, nil, "", discardLogger())
	})
	adminCookie := registerFirstAdmin(t, p)

	// Create a knowledge base with invalid and duplicate names rejected.
	if rec := doRequest(t, p.srv, http.MethodPost, "/api/kb", `{"name":"bad name!"}`, cookieHeader(adminCookie)); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid kb name = %d, want 400", rec.Code)
	}
	rec := doRequest(t, p.srv, http.MethodPost, "/api/kb", `{"name":"docs","description":"handbook"}`, cookieHeader(adminCookie))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create kb = %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		KB store.KnowledgeBase `json:"knowledge_base"`
	}
	decodeJSONBody(t, rec, &created)
	if created.KB.ID == 0 || created.KB.Name != "docs" {
		t.Fatalf("kb = %+v", created.KB)
	}
	if rec = doRequest(t, p.srv, http.MethodPost, "/api/kb", `{"name":"docs"}`, cookieHeader(adminCookie)); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate kb = %d, want 409", rec.Code)
	}

	// Upload a document and list it.
	rec = doRequest(t, p.srv, http.MethodPost, "/api/kb/"+itoa(created.KB.ID)+"/documents",
		`{"title":"Fruit","content":"The quick brown fox jumps over the lazy dog. Apples and oranges are tasty."}`,
		cookieHeader(adminCookie))
	if rec.Code != http.StatusCreated {
		t.Fatalf("add doc = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, p.srv, http.MethodGet, "/api/kb/"+itoa(created.KB.ID)+"/documents", "", cookieHeader(adminCookie))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Fruit") {
		t.Fatalf("list docs = %d %s", rec.Code, rec.Body.String())
	}

	// Search falls back to keyword matching without an embedder.
	rec = doRequest(t, p.srv, http.MethodPost, "/api/kb/"+itoa(created.KB.ID)+"/search", `{"query":"apples oranges"}`, cookieHeader(adminCookie))
	if rec.Code != http.StatusOK {
		t.Fatalf("search = %d %s", rec.Code, rec.Body.String())
	}
	var search struct {
		Hits []kb.Hit `json:"hits"`
	}
	decodeJSONBody(t, rec, &search)
	if len(search.Hits) == 0 || search.Hits[0].DocTitle != "Fruit" || search.Hits[0].Mode != "keyword" {
		t.Fatalf("hits = %+v", search.Hits)
	}
	if rec = doRequest(t, p.srv, http.MethodPost, "/api/kb/"+itoa(created.KB.ID)+"/search", `{"query":"  "}`, cookieHeader(adminCookie)); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty query = %d, want 400", rec.Code)
	}

	// Another user cannot see or access the admin's private knowledge base.
	if rec := doRequest(t, p.srv, http.MethodPost, "/api/admin/users", `{"email":"other@example.com","password":"password123"}`, cookieHeader(adminCookie)); rec.Code != http.StatusCreated {
		t.Fatalf("create user = %d", rec.Code)
	}
	rec = doRequest(t, p.srv, http.MethodPost, "/api/auth/login", `{"email":"other@example.com","password":"password123"}`, nil)
	otherCookie := sessionCookie(t, rec)
	if rec = doRequest(t, p.srv, http.MethodGet, "/api/kb/"+itoa(created.KB.ID), "", cookieHeader(otherCookie)); rec.Code != http.StatusForbidden {
		t.Fatalf("other user kb access = %d, want 403", rec.Code)
	}
	rec = doRequest(t, p.srv, http.MethodGet, "/api/kb", "", cookieHeader(otherCookie))
	var list struct {
		KnowledgeBases []store.KnowledgeBase `json:"knowledge_bases"`
	}
	decodeJSONBody(t, rec, &list)
	if len(list.KnowledgeBases) != 0 {
		t.Fatalf("other user sees kbs: %+v", list.KnowledgeBases)
	}
	// Admin still sees all knowledge bases.
	rec = doRequest(t, p.srv, http.MethodGet, "/api/kb", "", cookieHeader(adminCookie))
	decodeJSONBody(t, rec, &list)
	if len(list.KnowledgeBases) != 1 {
		t.Fatalf("admin kb list = %+v", list.KnowledgeBases)
	}

	// Delete the knowledge base.
	if rec = doRequest(t, p.srv, http.MethodDelete, "/api/kb/"+itoa(created.KB.ID), "", cookieHeader(adminCookie)); rec.Code != http.StatusOK {
		t.Fatalf("delete kb = %d", rec.Code)
	}
	if rec = doRequest(t, p.srv, http.MethodGet, "/api/kb/"+itoa(created.KB.ID), "", cookieHeader(adminCookie)); rec.Code != http.StatusNotFound {
		t.Fatalf("deleted kb = %d, want 404", rec.Code)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

type sessionIsolationHandler struct {
	*streamHandlerStub
	sessions []SessionSummary
}

func (h *sessionIsolationHandler) ListSessions(string) ([]SessionSummary, error) {
	return h.sessions, nil
}

func (h *sessionIsolationHandler) GetSession(_, id string) (*SessionDetail, error) {
	for _, s := range h.sessions {
		if s.ID == id {
			return &SessionDetail{
				SessionSummary: s,
				Messages:       []SessionMessage{{Role: "user", Content: "secret-" + id, Time: time.Now()}},
			}, nil
		}
	}
	return &SessionDetail{SessionSummary: SessionSummary{ID: id}}, nil
}

func TestSessionIsolationPerUser(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	stub := &streamHandlerStub{reply: "ok"}
	h := &sessionIsolationHandler{
		streamHandlerStub: stub,
		sessions: []SessionSummary{
			{ID: "http:u1:default", Messages: 2},
			{ID: "http:u2:default", Messages: 4},
			{ID: "telegram:42", Messages: 1},
		},
	}
	p := &testPlatform{
		srv: NewHTTPServer(h, HTTPServerOptions{Version: "test", Logger: discardLogger(), DB: db}),
		db:  db,
		h:   stub,
	}
	adminCookie := registerFirstAdmin(t, p)

	if rec := doRequest(t, p.srv, http.MethodPost, "/api/admin/users",
		`{"email":"user2@example.com","password":"password123","name":"U2"}`, cookieHeader(adminCookie)); rec.Code != http.StatusCreated {
		t.Fatalf("create user2 = %d %s", rec.Code, rec.Body.String())
	}
	rec := doRequest(t, p.srv, http.MethodPost, "/api/auth/login",
		`{"email":"user2@example.com","password":"password123"}`, nil)
	userCookie := sessionCookie(t, rec)

	// A regular account lists only its own namespace, never other users' chats
	// or platform (telegram/slack/...) sessions.
	rec = doRequest(t, p.srv, http.MethodGet, "/api/sessions", "", cookieHeader(userCookie))
	if rec.Code != http.StatusOK {
		t.Fatalf("user2 list = %d %s", rec.Code, rec.Body.String())
	}
	var page struct {
		Sessions []SessionSummary `json:"sessions"`
		Total    int              `json:"total"`
	}
	decodeJSONBody(t, rec, &page)
	if page.Total != 1 || len(page.Sessions) != 1 || page.Sessions[0].ID != "http:u2:default" {
		t.Fatalf("user2 sessions = %+v (total %d)", page.Sessions, page.Total)
	}

	// Direct access to another user's or a platform conversation is refused.
	for _, id := range []string{"http:u1:default", "telegram:42"} {
		if rec := doRequest(t, p.srv, http.MethodGet, "/api/sessions/"+id, "", cookieHeader(userCookie)); rec.Code != http.StatusForbidden {
			t.Errorf("user2 GET %s = %d, want 403", id, rec.Code)
		}
		if rec := doRequest(t, p.srv, http.MethodDelete, "/api/sessions/"+id, "", cookieHeader(userCookie)); rec.Code != http.StatusForbidden {
			t.Errorf("user2 DELETE %s = %d, want 403", id, rec.Code)
		}
	}
	if len(stub.resets) != 0 {
		t.Fatalf("foreign reset calls reached handler: %v", stub.resets)
	}

	rec = doRequest(t, p.srv, http.MethodGet, "/api/sessions/http:u2:default", "", cookieHeader(userCookie))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "secret-http:u2:default") {
		t.Fatalf("user2 own session = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, p.srv, http.MethodDelete, "/api/sessions/http:u2:default", "", cookieHeader(userCookie)); rec.Code != http.StatusOK {
		t.Fatalf("user2 delete own = %d %s", rec.Code, rec.Body.String())
	}

	// An administrator account defaults to its own namespace and can inspect
	// every namespace explicitly with all=1.
	rec = doRequest(t, p.srv, http.MethodGet, "/api/sessions", "", cookieHeader(adminCookie))
	decodeJSONBody(t, rec, &page)
	if page.Total != 1 || page.Sessions[0].ID != "http:u1:default" {
		t.Fatalf("admin default sessions = %+v", page.Sessions)
	}
	rec = doRequest(t, p.srv, http.MethodGet, "/api/sessions?all=1", "", cookieHeader(adminCookie))
	decodeJSONBody(t, rec, &page)
	if page.Total != 3 {
		t.Fatalf("admin all sessions total = %d, want 3", page.Total)
	}
	if rec := doRequest(t, p.srv, http.MethodGet, "/api/sessions/http:u2:default", "", cookieHeader(adminCookie)); rec.Code != http.StatusOK {
		t.Fatalf("admin inspect user2 = %d %s", rec.Code, rec.Body.String())
	}

	// Chat turns are namespaced per account, so identical session ids never
	// share history between users.
	if rec := doRequest(t, p.srv, http.MethodPost, "/api/chat", `{"text":"hi","session_id":"topic"}`, cookieHeader(userCookie)); rec.Code != http.StatusOK {
		t.Fatalf("user2 chat = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, p.srv, http.MethodPost, "/api/chat", `{"text":"hi","session_id":"topic"}`, cookieHeader(adminCookie)); rec.Code != http.StatusOK {
		t.Fatalf("admin chat = %d %s", rec.Code, rec.Body.String())
	}
	stub.mu.Lock()
	calls := append([]replyCall(nil), stub.calls...)
	stub.mu.Unlock()
	if len(calls) != 2 || calls[0].conv != "http:u2:topic" || calls[1].conv != "http:u1:topic" {
		t.Fatalf("chat conv ids = %+v", calls)
	}
}
