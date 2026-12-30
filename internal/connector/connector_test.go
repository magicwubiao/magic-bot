package connector

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/magicwubiao/magic-bot/internal/config"
	"github.com/magicwubiao/magic-bot/internal/store"
)

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func testDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "connector.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestAuthorizeURL(t *testing.T) {
	s := New(map[string]config.ConnectorConfig{
		"github": {Kind: "github", ClientID: "gh-id", Scopes: []string{"repo", "user"}},
		"google": {Kind: "google", ClientID: "g-id", Scopes: []string{"openid", "email"}},
	}, testDB(t), "secret", quietLogger())
	raw, err := s.AuthorizeURL("github", "st-1", "https://bot.example.com/cb")
	if err != nil {
		t.Fatalf("AuthorizeURL: %v", err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != "github.com" || u.Path != "/login/oauth/authorize" {
		t.Errorf("auth url = %s", raw)
	}
	q := u.Query()
	if q.Get("client_id") != "gh-id" || q.Get("state") != "st-1" || q.Get("response_type") != "code" {
		t.Errorf("query = %v", q)
	}
	if q.Get("scope") != "repo,user" {
		t.Errorf("github scope = %q", q.Get("scope"))
	}
	if q.Get("redirect_uri") != "https://bot.example.com/cb" {
		t.Errorf("redirect_uri = %q", q.Get("redirect_uri"))
	}
	raw, err = s.AuthorizeURL("google", "st-2", "")
	if err != nil {
		t.Fatal(err)
	}
	gu, _ := url.Parse(raw)
	if gu.Query().Get("scope") != "openid email" || gu.Query().Get("access_type") != "offline" {
		t.Errorf("google query = %v", gu.Query())
	}
	if _, err := s.AuthorizeURL("missing", "x", ""); err == nil {
		t.Error("unknown connector should fail")
	}
}

func TestExchangeCallAndRefresh(t *testing.T) {
	var (
		tokenForms []url.Values
		lastAuth   string
		lastPath   string
		refresh    bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_ = r.ParseForm()
			tokenForms = append(tokenForms, r.PostForm)
			w.Header().Set("Content-Type", "application/json")
			if r.PostForm.Get("grant_type") == "refresh_token" {
				refresh = true
				_, _ = w.Write([]byte(`{"access_token":"tok-refreshed","refresh_token":"ref-2","expires_in":3600}`))
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"tok-1","refresh_token":"ref-1","token_type":"bearer","expires_in":3600}`))
		case "/api/items":
			lastAuth = r.Header.Get("Authorization")
			lastPath = r.URL.Path + "?" + r.URL.RawQuery
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"items":[1,2,3]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	db := testDB(t)
	s := New(map[string]config.ConnectorConfig{
		"acme": {
			Kind: "generic", ClientID: "cid", ClientSecret: "csecret", Scopes: []string{"read"},
			AuthURL: srv.URL + "/authorize", TokenURL: srv.URL + "/token", APIBase: srv.URL + "/api",
		},
	}, db, "secret", quietLogger())
	ctx := context.Background()
	account, err := s.Exchange(ctx, 11, "acme", "the-code", "https://bot.example.com/cb")
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if account != "default" {
		t.Errorf("account = %q, want default", account)
	}
	if len(tokenForms) != 1 {
		t.Fatalf("token requests = %d", len(tokenForms))
	}
	form := tokenForms[0]
	if form.Get("grant_type") != "authorization_code" || form.Get("code") != "the-code" ||
		form.Get("client_id") != "cid" || form.Get("client_secret") != "csecret" ||
		form.Get("redirect_uri") != "https://bot.example.com/cb" {
		t.Errorf("token form = %v", form)
	}

	// Tokens must be encrypted at rest.
	rec, err := db.FindOAuthAccount(ctx, 11, "acme", "default")
	if err != nil {
		t.Fatalf("find account: %v", err)
	}
	if strings.Contains(rec.Token, "tok-1") || rec.Token == "" {
		t.Errorf("stored token looks unencrypted: %q", rec.Token)
	}

	accts, _ := s.Accounts(ctx, 11)
	if len(accts) != 1 || accts[0].Provider != "acme" {
		t.Fatalf("accounts = %+v", accts)
	}

	out, err := s.Call(ctx, 11, "acme", "GET", "/items", map[string]any{"limit": 5}, nil, "")
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if !strings.Contains(out, "HTTP 200") || !strings.Contains(out, `"items"`) {
		t.Errorf("Call output = %q", out)
	}
	if lastAuth != "Bearer tok-1" {
		t.Errorf("Authorization header = %q", lastAuth)
	}
	if lastPath != "/api/items?limit=5" {
		t.Errorf("requested path = %q", lastPath)
	}

	for _, bad := range []string{"https://evil.example/x", "//evil.example/x", "/../admin", "/a/../../b"} {
		if _, err := s.Call(ctx, 11, "acme", "GET", bad, nil, nil, ""); err == nil {
			t.Errorf("Call with path %q should be rejected", bad)
		}
	}
	if _, err := s.Call(ctx, 11, "nope", "GET", "/x", nil, nil, ""); err == nil {
		t.Error("unknown provider should fail")
	}
	if _, err := s.Call(ctx, 11, "acme", "TRACE", "/items", nil, nil, ""); err == nil {
		t.Error("unsupported method should fail")
	}

	// Force an expired token to trigger refresh on next use.
	if err := s.saveToken(ctx, 11, "acme", "default", &Token{AccessToken: "tok-old", RefreshToken: "ref-1", Expiry: time.Now().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	tok, _, err := s.AccessToken(ctx, 11, "acme", "")
	if err != nil {
		t.Fatalf("AccessToken after expiry: %v", err)
	}
	if tok != "tok-refreshed" || !refresh {
		t.Errorf("token = %q refresh=%v", tok, refresh)
	}
	if tokenForms[len(tokenForms)-1].Get("refresh_token") != "ref-1" {
		t.Errorf("refresh form = %v", tokenForms[len(tokenForms)-1])
	}

	if err := s.Disconnect(ctx, 11, accts[0].ID); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	if _, err := s.Call(ctx, 11, "acme", "GET", "/items", nil, nil, ""); err == nil {
		t.Error("calling after disconnect should fail")
	}
	if err := s.Disconnect(ctx, 11, accts[0].ID); err == nil {
		t.Error("disconnecting unknown account should fail")
	}
}

func TestExchangeErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"code expired"}`))
	}))
	defer srv.Close()
	s := New(map[string]config.ConnectorConfig{
		"acme": {Kind: "generic", TokenURL: srv.URL + "/token", APIBase: srv.URL},
	}, testDB(t), "secret", quietLogger())
	if _, err := s.Exchange(context.Background(), 1, "acme", "bad", ""); err == nil {
		t.Error("failed token exchange should return error")
	}
	if _, err := s.Exchange(context.Background(), 1, "nope", "bad", ""); err == nil {
		t.Error("unknown connector exchange should fail")
	}
}

func TestToolsListState(t *testing.T) {
	s := New(map[string]config.ConnectorConfig{
		"acme": {Kind: "generic", APIBase: "https://api.example"},
	}, testDB(t), "secret", quietLogger())
	tools := s.Tools()
	if len(tools) != 2 {
		t.Fatalf("tools = %d, want 2", len(tools))
	}
	ctx := context.Background()
	out, err := tools[0].Execute(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("connector_list: %v", err)
	}
	if !strings.Contains(out, "acme") || !strings.Contains(out, "not connected") {
		t.Errorf("connector_list = %q", out)
	}
}
