// Package connector implements OAuth2 API connectors (GitHub, Google, Slack,
// Notion and generic providers) with encrypted token storage and a
// connector_request tool exposing authenticated REST calls to bots.
package connector

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/magicwubiao/magic-bot/internal/config"
	"github.com/magicwubiao/magic-bot/internal/store"
	"github.com/magicwubiao/magic-bot/internal/tool"
)

// Service manages connector configs, OAuth tokens and tools.
type Service struct {
	cfg    map[string]config.ConnectorConfig
	db     *store.DB
	key    []byte
	log    *slog.Logger
	client *http.Client
}

// New creates a connector service. secret derives the token encryption key.
func New(cfgs map[string]config.ConnectorConfig, db *store.DB, secret string, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	if secret == "" {
		secret = "magic-bot-connectors"
	}
	sum := sha256.Sum256([]byte(secret))
	return &Service{cfg: cfgs, db: db, key: sum[:], log: logger, client: &http.Client{Timeout: 45 * time.Second}}
}

// Names lists configured connector names.
func (s *Service) Names() []string {
	out := make([]string, 0, len(s.cfg))
	for n := range s.cfg {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Configured reports whether a connector is configured.
func (s *Service) Configured(name string) bool {
	_, ok := s.cfg[name]
	return ok
}

func (s *Service) endpoints(c config.ConnectorConfig) (authURL, tokenURL, apiBase string, scopeSep string) {
	authURL, tokenURL, apiBase, scopeSep = c.AuthURL, c.TokenURL, c.APIBase, " "
	switch c.Kind {
	case "github":
		if authURL == "" {
			authURL = "https://github.com/login/oauth/authorize"
		}
		if tokenURL == "" {
			tokenURL = "https://github.com/login/oauth/access_token"
		}
		if apiBase == "" {
			apiBase = "https://api.github.com"
		}
		scopeSep = ","
	case "google":
		if authURL == "" {
			authURL = "https://accounts.google.com/o/oauth2/v2/auth"
		}
		if tokenURL == "" {
			tokenURL = "https://oauth2.googleapis.com/token"
		}
		if apiBase == "" {
			apiBase = "https://www.googleapis.com"
		}
	case "slack":
		if authURL == "" {
			authURL = "https://slack.com/oauth/v2/authorize"
		}
		if tokenURL == "" {
			tokenURL = "https://slack.com/api/oauth.v2.access"
		}
		if apiBase == "" {
			apiBase = "https://slack.com/api"
		}
		scopeSep = ","
	case "notion":
		if authURL == "" {
			authURL = "https://api.notion.com/v1/oauth/authorize"
		}
		if tokenURL == "" {
			tokenURL = "https://api.notion.com/v1/oauth/token"
		}
		if apiBase == "" {
			apiBase = "https://api.notion.com/v1"
		}
	}
	return
}

// AuthorizeURL builds the provider authorization URL for state.
func (s *Service) AuthorizeURL(name, state, redirect string) (string, error) {
	c, ok := s.cfg[name]
	if !ok {
		return "", fmt.Errorf("unknown connector %q", name)
	}
	authURL, _, _, sep := s.endpoints(c)
	if authURL == "" {
		return "", fmt.Errorf("connector %q has no auth_url", name)
	}
	if redirect == "" {
		redirect = c.RedirectURL
	}
	q := url.Values{}
	q.Set("client_id", c.ClientID)
	q.Set("response_type", "code")
	q.Set("state", state)
	if redirect != "" {
		q.Set("redirect_uri", redirect)
	}
	if len(c.Scopes) > 0 {
		q.Set("scope", strings.Join(c.Scopes, sep))
	}
	if c.Kind == "google" {
		q.Set("access_type", "offline")
		q.Set("prompt", "consent")
	}
	if c.Kind == "notion" {
		q.Set("owner", "user")
	}
	u, err := url.Parse(authURL)
	if err != nil {
		return "", err
	}
	existing := u.Query()
	for k, vals := range q {
		for _, v := range vals {
			existing.Set(k, v)
		}
	}
	u.RawQuery = existing.Encode()
	return u.String(), nil
}

// Token is the decrypted OAuth token bundle.
type Token struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	TokenType    string    `json:"token_type,omitempty"`
	Expiry       time.Time `json:"expiry,omitempty"`
	Account      string    `json:"account,omitempty"`
}

// Exchange trades an authorization code for tokens and stores them.
func (s *Service) Exchange(ctx context.Context, userID int64, name, code, redirect string) (string, error) {
	c, ok := s.cfg[name]
	if !ok {
		return "", fmt.Errorf("unknown connector %q", name)
	}
	_, tokenURL, _, _ := s.endpoints(c)
	if redirect == "" {
		redirect = c.RedirectURL
	}
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	if redirect != "" {
		form.Set("redirect_uri", redirect)
	}
	if c.Kind != "notion" {
		form.Set("client_id", c.ClientID)
		form.Set("client_secret", c.ClientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if c.Kind == "notion" {
		req.SetBasicAuth(c.ClientID, c.ClientSecret)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("token exchange failed: HTTP %d: %s", resp.StatusCode, truncate(string(body), 300))
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return "", fmt.Errorf("decode token response: %w", err)
	}
	if msg, _ := raw["error"].(string); msg != "" {
		desc, _ := raw["error_description"].(string)
		return "", fmt.Errorf("token exchange error: %s %s", msg, desc)
	}
	tok := &Token{}
	tok.AccessToken, _ = raw["access_token"].(string)
	tok.RefreshToken, _ = raw["refresh_token"].(string)
	tok.TokenType, _ = raw["token_type"].(string)
	if exp, ok := raw["expires_in"].(float64); ok && exp > 0 {
		tok.Expiry = time.Now().Add(time.Duration(exp) * time.Second).UTC()
	}
	account := "default"
	switch c.Kind {
	case "github":
		// GitHub returns form encoded by default unless Accept json; handle both.
		if tok.AccessToken == "" {
			if vals, err := url.ParseQuery(string(body)); err == nil {
				tok.AccessToken = vals.Get("access_token")
				tok.RefreshToken = vals.Get("refresh_token")
				tok.TokenType = vals.Get("token_type")
				if exp, err := strconv.Atoi(vals.Get("expires_in")); err == nil && exp > 0 {
					tok.Expiry = time.Now().Add(time.Duration(exp) * time.Second).UTC()
				}
			}
		}
		if tok.AccessToken == "" {
			return "", fmt.Errorf("no access_token in GitHub response")
		}
		if login, ok := s.githubLogin(ctx, tok.AccessToken); ok {
			account = login
		}
	case "slack":
		if team, ok := raw["team"].(map[string]any); ok {
			if n, _ := team["name"].(string); n != "" {
				account = sanitizeAccount(n)
			}
			if id, _ := team["id"].(string); id != "" && account == "default" {
				account = id
			}
		}
		if tok.AccessToken == "" {
			if au, ok := raw["authed_user"].(map[string]any); ok {
				tok.AccessToken, _ = au["access_token"].(string)
			}
		}
	case "notion":
		if ws, ok := raw["workspace_name"].(string); ok && ws != "" {
			account = sanitizeAccount(ws)
		} else if id, ok := raw["workspace_id"].(string); ok && id != "" {
			account = id
		}
	case "google":
		if em, ok := s.googleEmail(ctx, tok.AccessToken); ok {
			account = sanitizeAccount(em)
		}
	}
	tok.Account = account
	if err := s.saveToken(ctx, userID, name, account, tok); err != nil {
		return "", err
	}
	return account, nil
}

func (s *Service) githubLogin(ctx context.Context, token string) (string, bool) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/user", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := s.client.Do(req)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	var u struct {
		Login string `json:"login"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&u) == nil && u.Login != "" {
		return u.Login, true
	}
	return "", false
}

func (s *Service) googleEmail(ctx context.Context, token string) (string, bool) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://www.googleapis.com/oauth2/v3/userinfo", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := s.client.Do(req)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	var u struct {
		Email string `json:"email"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&u) == nil && u.Email != "" {
		return u.Email, true
	}
	return "", false
}

func sanitizeAccount(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '@', r == '.', r == '_', r == '-':
			return r
		}
		return '-'
	}, s)
	if len(s) > 100 {
		s = s[:100]
	}
	if s == "" {
		return "default"
	}
	return s
}

func (s *Service) cipher() (cipher.AEAD, error) {
	block, err := aes.NewCipher(s.key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (s *Service) saveToken(ctx context.Context, userID int64, name, account string, tok *Token) error {
	raw, err := json.Marshal(tok)
	if err != nil {
		return err
	}
	aead, err := s.cipher()
	if err != nil {
		return err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	sealed := aead.Seal(nonce, nonce, raw, []byte(name))
	rec := &store.OAuthAccount{
		UserID: userID, Provider: name, Account: account,
		Token: base64.StdEncoding.EncodeToString(sealed), Scopes: strings.Join(s.cfg[name].Scopes, " "),
	}
	if !tok.Expiry.IsZero() {
		exp := tok.Expiry
		rec.ExpiresAt = &exp
	}
	return s.db.UpsertOAuthAccount(ctx, rec)
}

func (s *Service) loadToken(ctx context.Context, acc *store.OAuthAccount) (*Token, error) {
	sealed, err := base64.StdEncoding.DecodeString(acc.Token)
	if err != nil {
		return nil, err
	}
	aead, err := s.cipher()
	if err != nil {
		return nil, err
	}
	if len(sealed) < aead.NonceSize() {
		return nil, fmt.Errorf("corrupt token")
	}
	raw, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], []byte(acc.Provider))
	if err != nil {
		return nil, fmt.Errorf("decrypt token: %w", err)
	}
	var tok Token
	if err := json.Unmarshal(raw, &tok); err != nil {
		return nil, err
	}
	return &tok, nil
}

// AccessToken returns a valid access token, refreshing it when expired.
func (s *Service) AccessToken(ctx context.Context, userID int64, name, account string) (string, string, error) {
	acc, err := s.db.FindOAuthAccount(ctx, userID, name, account)
	if err != nil {
		return "", "", fmt.Errorf("connector %q is not connected; ask the user to connect it in the console (/api/oauth/%s/start)", name, name)
	}
	tok, err := s.loadToken(ctx, acc)
	if err != nil {
		return "", "", err
	}
	if !tok.Expiry.IsZero() && time.Now().After(tok.Expiry.Add(-60*time.Second)) {
		if tok.RefreshToken == "" {
			return "", "", fmt.Errorf("connector %q token expired; reconnect at /api/oauth/%s/start", name, name)
		}
		refreshed, err := s.refresh(ctx, name, tok)
		if err != nil {
			return "", "", err
		}
		refreshed.Account = acc.Account
		if err := s.saveToken(ctx, acc.UserID, name, acc.Account, refreshed); err != nil {
			return "", "", err
		}
		tok = refreshed
	}
	return tok.AccessToken, acc.Account, nil
}

func (s *Service) refresh(ctx context.Context, name string, tok *Token) (*Token, error) {
	c := s.cfg[name]
	_, tokenURL, _, _ := s.endpoints(c)
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", tok.RefreshToken)
	if c.Kind != "notion" {
		form.Set("client_id", c.ClientID)
		form.Set("client_secret", c.ClientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if c.Kind == "notion" {
		req.SetBasicAuth(c.ClientID, c.ClientSecret)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("token refresh failed: HTTP %d", resp.StatusCode)
	}
	var raw struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	if raw.AccessToken == "" {
		return nil, fmt.Errorf("refresh response had no access_token")
	}
	nt := &Token{AccessToken: raw.AccessToken, RefreshToken: raw.RefreshToken, TokenType: raw.TokenType}
	if nt.RefreshToken == "" {
		nt.RefreshToken = tok.RefreshToken
	}
	if raw.ExpiresIn > 0 {
		nt.Expiry = time.Now().Add(time.Duration(raw.ExpiresIn) * time.Second).UTC()
	}
	return nt, nil
}

// AccountInfo is a redacted connected account view.
type AccountInfo struct {
	ID        int64      `json:"id"`
	Provider  string     `json:"provider"`
	Account   string     `json:"account"`
	Scopes    string     `json:"scopes,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

// Accounts lists connected accounts (without tokens).
func (s *Service) Accounts(ctx context.Context, userID int64) ([]AccountInfo, error) {
	recs, err := s.db.ListOAuthAccounts(ctx, userID, "")
	if err != nil {
		return nil, err
	}
	out := make([]AccountInfo, 0, len(recs))
	for _, r := range recs {
		out = append(out, AccountInfo{ID: r.ID, Provider: r.Provider, Account: r.Account, Scopes: r.Scopes, ExpiresAt: r.ExpiresAt, CreatedAt: r.CreatedAt})
	}
	return out, nil
}

// Disconnect removes a connected account.
func (s *Service) Disconnect(ctx context.Context, userID, id int64) error {
	recs, err := s.db.ListOAuthAccounts(ctx, userID, "")
	if err != nil {
		return err
	}
	for _, r := range recs {
		if r.ID == id {
			return s.db.DeleteOAuthAccount(ctx, id)
		}
	}
	return store.ErrNotFound
}

// Tools exposes connector_list and connector_request.
func (s *Service) Tools() []tool.Tool {
	list := tool.NewFuncTool("connector_list", "列出已配置的 API 连接器以及当前已连接的账号（用于调用 Gmail/Google Calendar/Drive、GitHub、Slack、Notion 等外部服务）。",
		json.RawMessage(`{"type":"object","properties":{}}`),
		func(ctx context.Context, _ json.RawMessage) (string, error) {
			var b strings.Builder
			b.WriteString("Configured connectors:\n")
			for _, n := range s.Names() {
				accounts, _ := s.db.ListOAuthAccounts(ctx, userIDFromTurn(ctx), n)
				names := make([]string, 0, len(accounts))
				for _, a := range accounts {
					names = append(names, a.Account)
				}
				status := "(not connected)"
				if len(names) > 0 {
					status = "connected: " + strings.Join(names, ", ")
				}
				fmt.Fprintf(&b, "- %s [%s] %s\n", n, s.cfg[n].Kind, status)
			}
			if len(s.cfg) == 0 {
				return "No connectors are configured on this server.", nil
			}
			return strings.TrimSpace(b.String()), nil
		})

	request := tool.NewFuncTool("connector_request", "调用已连接的外部服务 API（GitHub / Google / Slack / Notion 等），自动附带 OAuth 访问令牌。path 相对于该连接器的 API 根地址，例如 GitHub: /user/repos；Gmail: /gmail/v1/users/me/messages；Calendar: /calendar/v3/calendars/primary/events；Drive: /drive/v3/files；Slack: /conversations.list；Notion: /search。",
		json.RawMessage(`{"type":"object","properties":{"provider":{"type":"string","description":"连接器名称，如 github / google / slack / notion"},"method":{"type":"string","description":"GET/POST/PUT/PATCH/DELETE，默认 GET"},"path":{"type":"string","description":"API 路径，如 /user 或 /repos/owner/repo/issues"},"query":{"type":"object","description":"查询参数键值对"},"body":{"type":"object","description":"JSON 请求体"},"account":{"type":"string","description":"可选：指定已连接账号名，默认第一个"}},"required":["provider","path"]}`),
		func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Provider string         `json:"provider"`
				Method   string         `json:"method"`
				Path     string         `json:"path"`
				Query    map[string]any `json:"query"`
				Body     map[string]any `json:"body"`
				Account  string         `json:"account"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", err
			}
			return s.Call(ctx, userIDFromTurn(ctx), in.Provider, in.Method, in.Path, in.Query, in.Body, in.Account)
		})
	return []tool.Tool{list, request}
}

func userIDFromTurn(ctx context.Context) int64 {
	if t, ok := tool.TurnFrom(ctx); ok {
		if id, err := strconv.ParseInt(t.UserID, 10, 64); err == nil && id > 0 {
			return id
		}
	}
	return 0
}

// Call performs an authenticated REST call against a connected provider.
func (s *Service) Call(ctx context.Context, userID int64, provider, method, path string, query map[string]any, body map[string]any, account string) (string, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	c, ok := s.cfg[provider]
	if !ok {
		return "", fmt.Errorf("unknown connector %q (available: %s)", provider, strings.Join(s.Names(), ", "))
	}
	if path == "" {
		path = "/"
	}
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") || strings.HasPrefix(path, "//") {
		return "", fmt.Errorf("path must be relative to the connector API base")
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if strings.Contains(path, "..") {
		return "", fmt.Errorf("invalid path")
	}
	token, _, err := s.AccessToken(ctx, userID, provider, account)
	if err != nil {
		return "", err
	}
	_, _, apiBase, _ := s.endpoints(c)
	if apiBase == "" {
		return "", fmt.Errorf("connector %q has no api_base", provider)
	}
	u, err := url.Parse(apiBase + path)
	if err != nil {
		return "", err
	}
	q := u.Query()
	for k, v := range query {
		q.Set(k, fmt.Sprint(v))
	}
	u.RawQuery = q.Encode()
	method = strings.ToUpper(strings.TrimSpace(method))
	if method == "" {
		method = http.MethodGet
	}
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return "", fmt.Errorf("unsupported method %q", method)
	}
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return "", err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rdr)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Kind == "github" {
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	}
	if c.Kind == "notion" {
		req.Header.Set("Notion-Version", "2022-06-28")
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", err
	}
	text := string(data)
	if len(text) > 12000 {
		text = text[:12000] + "...(truncated)"
	}
	out := fmt.Sprintf("HTTP %d\n%s", resp.StatusCode, text)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("%s", out)
	}
	if strings.TrimSpace(text) == "" {
		return fmt.Sprintf("HTTP %d (empty body)", resp.StatusCode), nil
	}
	return out, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
