package sso

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/magicwubiao/magic-bot/internal/config"
)

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func signRS256(t *testing.T, key *rsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	header := b64([]byte(`{"alg":"RS256","typ":"JWT","kid":"` + kid + `"}`))
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	input := header + "." + b64(payload)
	sum := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return input + "." + b64(sig)
}

func TestOIDCFlowAndVerification(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	var (
		srv        *httptest.Server
		idToken    string
		lastForm   url.Values
		userinfoOK bool
	)
	claims := func() map[string]any {
		return map[string]any{
			"iss":   "ISSUER", // replaced once the server URL is known
			"sub":   "sub-42",
			"email": "Alice@Example.com",
			"name":  "Alice",
			"aud":   "client-1",
			"nonce": "nonce-xyz",
			"exp":   time.Now().Add(time.Hour).Unix(),
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 srv.URL,
			"authorization_endpoint": srv.URL + "/authorize",
			"token_endpoint":         srv.URL + "/token",
			"userinfo_endpoint":      srv.URL + "/userinfo",
			"jwks_uri":               srv.URL + "/jwks",
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
			"kty": "RSA", "use": "sig", "kid": "k1", "alg": "RS256",
			"n": b64(key.PublicKey.N.Bytes()),
			"e": b64(big.NewInt(int64(key.PublicKey.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		lastForm = r.PostForm
		_ = json.NewEncoder(w).Encode(map[string]any{"id_token": idToken, "access_token": "at-1"})
	})
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, r *http.Request) {
		userinfoOK = r.Header.Get("Authorization") == "Bearer at-1"
		_ = json.NewEncoder(w).Encode(map[string]any{"sub": "sub-42", "email": "alice@example.com", "name": "Alice"})
	})
	srv = httptest.NewServer(mux)
	defer srv.Close()

	p := New(config.SSOConfig{
		Enabled: true, Issuer: srv.URL, ClientID: "client-1", ClientSecret: "secret-1",
		Scopes: []string{"openid", "email"}, AllowedDomains: []string{"@example.com"},
	})
	ctx := context.Background()

	authURL, err := p.AuthURL(ctx, "st-1", "nonce-xyz", "https://bot.example/cb")
	if err != nil {
		t.Fatalf("AuthURL: %v", err)
	}
	u, _ := url.Parse(authURL)
	q := u.Query()
	if u.Path != "/authorize" || q.Get("client_id") != "client-1" || q.Get("state") != "st-1" ||
		q.Get("nonce") != "nonce-xyz" || q.Get("redirect_uri") != "https://bot.example/cb" ||
		q.Get("scope") != "openid email" || q.Get("response_type") != "code" {
		t.Errorf("auth url = %s", authURL)
	}

	// Valid token.
	c := claims()
	c["iss"] = srv.URL
	idToken = signRS256(t, key, "k1", c)
	ident, err := p.Exchange(ctx, "code-1", "https://bot.example/cb", "nonce-xyz")
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if ident.Subject != "sub-42" || ident.Email != "alice@example.com" || ident.Name != "Alice" {
		t.Errorf("identity = %+v", ident)
	}
	if lastForm.Get("grant_type") != "authorization_code" || lastForm.Get("code") != "code-1" ||
		lastForm.Get("client_id") != "client-1" || lastForm.Get("client_secret") != "secret-1" ||
		lastForm.Get("redirect_uri") != "https://bot.example/cb" {
		t.Errorf("token form = %v", lastForm)
	}
	if userinfoOK {
		t.Error("userinfo must not be called when the id_token has sub and email")
	}

	reject := func(name string, mutate func(map[string]any)) {
		t.Helper()
		cl := claims()
		cl["iss"] = srv.URL
		mutate(cl)
		idToken = signRS256(t, key, "k1", cl)
		if _, err := p.Exchange(ctx, "code", "", "nonce-xyz"); err == nil {
			t.Errorf("%s: Exchange should fail", name)
		}
	}
	reject("expired", func(m map[string]any) { m["exp"] = time.Now().Add(-time.Minute).Unix() })
	reject("wrong audience", func(m map[string]any) { m["aud"] = "other-client" })
	reject("wrong nonce", func(m map[string]any) { m["nonce"] = "other" })
	reject("wrong issuer", func(m map[string]any) { m["iss"] = "https://evil.example" })
	reject("missing exp", func(m map[string]any) { delete(m, "exp") })

	// alg=none must be rejected.
	header := b64([]byte(`{"alg":"none","typ":"JWT"}`))
	payload := b64(mustJSON(t, claims()))
	idToken = header + "." + payload + "."
	if _, err := p.Exchange(ctx, "code", "", "nonce-xyz"); err == nil || !strings.Contains(err.Error(), "unsigned") {
		t.Errorf("alg=none err = %v", err)
	}

	// Tampered signature must be rejected.
	c = claims()
	c["iss"] = srv.URL
	good := signRS256(t, key, "k1", c)
	parts := strings.Split(good, ".")
	// Flip a character in the middle: the final base64url character of a
	// 256-byte signature carries unused bits, so flipping it can decode to the
	// same bytes.
	sig := []byte(parts[2])
	mid := len(sig) / 2
	if sig[mid] == 'A' {
		sig[mid] = 'B'
	} else {
		sig[mid] = 'A'
	}
	idToken = parts[0] + "." + parts[1] + "." + string(sig)
	if _, err := p.Exchange(ctx, "code", "", "nonce-xyz"); err == nil {
		t.Error("tampered token should be rejected")
	}

	// Unknown signing key id.
	idToken = signRS256(t, key, "other-kid", c)
	if _, err := p.Exchange(ctx, "code", "", "nonce-xyz"); err == nil {
		t.Error("unknown kid should be rejected")
	}

	// No id_token: fall back to userinfo.
	idToken = ""
	ident, err = p.Exchange(ctx, "code", "", "nonce-xyz")
	if err != nil {
		t.Fatalf("userinfo fallback: %v", err)
	}
	if !userinfoOK || ident.Subject != "sub-42" || ident.Email != "alice@example.com" {
		t.Errorf("userinfo identity = %+v (called=%v)", ident, userinfoOK)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestAllowedDomainAndHelpers(t *testing.T) {
	p := New(config.SSOConfig{Enabled: true, AllowedDomains: []string{"Example.com", "@corp.cn"}})
	if !p.AllowedDomain("alice@example.com") || !p.AllowedDomain("bob@corp.cn") {
		t.Error("allowed domains should match case-insensitively")
	}
	if p.AllowedDomain("eve@evil.com") || p.AllowedDomain("no-at-sign") {
		t.Error("disallowed domains must be rejected")
	}
	open := New(config.SSOConfig{Enabled: true})
	if !open.AllowedDomain("anyone@anywhere.test") {
		t.Error("empty allow list should permit all domains")
	}
	if !p.Enabled() || p.Label() != "SSO" {
		t.Errorf("Enabled=%v Label=%q", p.Enabled(), p.Label())
	}
	cfg := New(config.SSOConfig{Enabled: true, Label: "Company SSO"})
	if cfg.Label() != "Company SSO" {
		t.Errorf("Label = %q", cfg.Label())
	}
	var nilProv *Provider
	if nilProv.Enabled() || !nilProv.AllowedDomain("x@y.z") || nilProv.AutoProvisionEnabled() {
		t.Error("nil provider helpers misbehave")
	}
}
