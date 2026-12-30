// Package sso implements OpenID Connect authorization-code login (discovery,
// token exchange, ID token verification against JWKS, and userinfo fallback).
package sso

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/magicwubiao/magic-bot/internal/config"
)

// Identity is the authenticated OIDC user.
type Identity struct {
	Subject string
	Email   string
	Name    string
}

// Provider talks to one OIDC issuer.
type Provider struct {
	cfg    config.SSOConfig
	client *http.Client

	mu      sync.Mutex
	disc    *discovery
	discExp time.Time
	jwks    map[string]json.RawMessage
	jwksExp time.Time
}

type discovery struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	UserinfoEndpoint      string `json:"userinfo_endpoint"`
	JwksURI               string `json:"jwks_uri"`
}

// New creates an OIDC provider for cfg.
func New(cfg config.SSOConfig) *Provider {
	return &Provider{cfg: cfg, client: &http.Client{Timeout: 20 * time.Second}}
}

// Enabled reports whether SSO is configured.
func (p *Provider) Enabled() bool { return p != nil && p.cfg.Enabled }

// Label returns the display label of the SSO button.
func (p *Provider) Label() string {
	if p != nil && p.cfg.Label != "" {
		return p.cfg.Label
	}
	return "SSO"
}

// AutoProvisionEnabled reports whether unknown SSO users are created on first login.
func (p *Provider) AutoProvisionEnabled() bool {
	return p != nil && p.cfg.AutoProvisionEnabled()
}

// ConfigRedirectURL returns the statically configured redirect URL.
func (p *Provider) ConfigRedirectURL() string {
	if p == nil {
		return ""
	}
	return p.cfg.RedirectURL
}

// AllowedDomain reports whether email's domain is allowed.
func (p *Provider) AllowedDomain(email string) bool {
	if p == nil {
		return true
	}
	if len(p.cfg.AllowedDomains) == 0 {
		return true
	}
	i := strings.LastIndex(email, "@")
	if i < 0 {
		return false
	}
	dom := strings.ToLower(email[i+1:])
	for _, d := range p.cfg.AllowedDomains {
		if strings.EqualFold(strings.TrimSpace(strings.TrimPrefix(d, "@")), dom) {
			return true
		}
	}
	return false
}

func (p *Provider) discover(ctx context.Context) (*discovery, error) {
	p.mu.Lock()
	if p.disc != nil && time.Now().Before(p.discExp) {
		d := p.disc
		p.mu.Unlock()
		return d, nil
	}
	p.mu.Unlock()
	u := strings.TrimRight(p.cfg.Issuer, "/") + "/.well-known/openid-configuration"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("oidc discovery: HTTP %d", resp.StatusCode)
	}
	var d discovery
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&d); err != nil {
		return nil, fmt.Errorf("oidc discovery decode: %w", err)
	}
	if d.AuthorizationEndpoint == "" || d.TokenEndpoint == "" || d.JwksURI == "" {
		return nil, fmt.Errorf("oidc discovery: missing required endpoints")
	}
	p.mu.Lock()
	p.disc, p.discExp = &d, time.Now().Add(time.Hour)
	p.mu.Unlock()
	return &d, nil
}

// AuthURL builds the authorization redirect URL.
func (p *Provider) AuthURL(ctx context.Context, state, nonce, redirect string) (string, error) {
	d, err := p.discover(ctx)
	if err != nil {
		return "", err
	}
	if redirect == "" {
		redirect = p.cfg.RedirectURL
	}
	u, err := url.Parse(d.AuthorizationEndpoint)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", p.cfg.ClientID)
	q.Set("redirect_uri", redirect)
	q.Set("scope", strings.Join(p.cfg.Scopes, " "))
	q.Set("state", state)
	q.Set("nonce", nonce)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Exchange swaps the code for tokens and verifies the ID token.
func (p *Provider) Exchange(ctx context.Context, code, redirect, nonce string) (*Identity, error) {
	d, err := p.discover(ctx)
	if err != nil {
		return nil, err
	}
	if redirect == "" {
		redirect = p.cfg.RedirectURL
	}
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirect)
	form.Set("client_id", p.cfg.ClientID)
	if p.cfg.ClientSecret != "" {
		form.Set("client_secret", p.cfg.ClientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("oidc token exchange: HTTP %d: %s", resp.StatusCode, truncate(string(body), 200))
	}
	var tok struct {
		IDToken     string `json:"id_token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &tok); err != nil {
		return nil, fmt.Errorf("oidc token decode: %w", err)
	}
	ident := &Identity{}
	if tok.IDToken != "" {
		claims, err := p.verifyIDToken(ctx, d, tok.IDToken, nonce)
		if err != nil {
			return nil, err
		}
		ident.Subject, _ = claims["sub"].(string)
		ident.Email, _ = claims["email"].(string)
		ident.Name, _ = claims["name"].(string)
		if ident.Name == "" {
			ident.Name, _ = claims["preferred_username"].(string)
		}
		if emailVerified, ok := claims["email_verified"].(bool); ok && !emailVerified && ident.Email == "" {
			return nil, fmt.Errorf("oidc: no verified email in id_token")
		}
	}
	if (ident.Subject == "" || ident.Email == "") && tok.AccessToken != "" && d.UserinfoEndpoint != "" {
		if err := p.userinfo(ctx, d, tok.AccessToken, ident); err != nil {
			if ident.Subject == "" || ident.Email == "" {
				return nil, err
			}
		}
	}
	ident.Email = strings.ToLower(strings.TrimSpace(ident.Email))
	if ident.Subject == "" || ident.Email == "" {
		return nil, fmt.Errorf("oidc: identity has no subject or email")
	}
	return ident, nil
}

func (p *Provider) userinfo(ctx context.Context, d *discovery, token string, ident *Identity) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.UserinfoEndpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("oidc userinfo: HTTP %d", resp.StatusCode)
	}
	var claims map[string]any
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&claims); err != nil {
		return err
	}
	if ident.Subject == "" {
		ident.Subject, _ = claims["sub"].(string)
	}
	if ident.Email == "" {
		ident.Email, _ = claims["email"].(string)
	}
	if ident.Name == "" {
		ident.Name, _ = claims["name"].(string)
	}
	return nil
}

func (p *Provider) verifyIDToken(ctx context.Context, d *discovery, raw, nonce string) (map[string]any, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("oidc: malformed id_token")
	}
	headerRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, fmt.Errorf("oidc: decode header: %w", err)
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(headerRaw, &header); err != nil {
		return nil, err
	}
	if header.Alg == "" || header.Alg == "none" {
		return nil, fmt.Errorf("oidc: unsigned id_token rejected")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, fmt.Errorf("oidc: decode signature: %w", err)
	}
	signingInput := parts[0] + "." + parts[1]
	key, err := p.findKey(ctx, d, header.Kid, header.Alg)
	if err != nil {
		return nil, err
	}
	if err := verifySignature(header.Alg, key, []byte(signingInput), sig); err != nil {
		return nil, err
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("oidc: decode payload: %w", err)
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, err
	}
	iss, _ := claims["iss"].(string)
	if strings.TrimRight(iss, "/") != strings.TrimRight(d.Issuer, "/") && strings.TrimRight(iss, "/") != strings.TrimRight(p.cfg.Issuer, "/") {
		return nil, fmt.Errorf("oidc: issuer mismatch")
	}
	if exp, ok := claims["exp"].(float64); !ok || time.Now().Unix() >= int64(exp) {
		return nil, fmt.Errorf("oidc: id_token expired")
	}
	if !audienceContains(claims["aud"], p.cfg.ClientID) {
		return nil, fmt.Errorf("oidc: audience mismatch")
	}
	if nonce != "" {
		if n, _ := claims["nonce"].(string); n != nonce {
			return nil, fmt.Errorf("oidc: nonce mismatch")
		}
	}
	return claims, nil
}

func audienceContains(aud any, clientID string) bool {
	switch v := aud.(type) {
	case string:
		return v == clientID
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && s == clientID {
				return true
			}
		}
	}
	return false
}

func (p *Provider) keys(ctx context.Context, d *discovery) (map[string]json.RawMessage, error) {
	p.mu.Lock()
	if p.jwks != nil && time.Now().Before(p.jwksExp) {
		k := p.jwks
		p.mu.Unlock()
		return k, nil
	}
	p.mu.Unlock()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.JwksURI, nil)
	if err != nil {
		return nil, err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&set); err != nil {
		return nil, err
	}
	out := map[string]json.RawMessage{}
	for _, raw := range set.Keys {
		var meta struct {
			Kid string `json:"kid"`
			Use string `json:"use"`
		}
		if json.Unmarshal(raw, &meta) == nil && meta.Kid != "" && (meta.Use == "" || meta.Use == "sig") {
			out[meta.Kid] = raw
		}
	}
	p.mu.Lock()
	p.jwks, p.jwksExp = out, time.Now().Add(10*time.Minute)
	p.mu.Unlock()
	return out, nil
}

func (p *Provider) findKey(ctx context.Context, d *discovery, kid, alg string) (crypto.PublicKey, error) {
	ks, err := p.keys(ctx, d)
	if err != nil {
		return nil, err
	}
	var raw json.RawMessage
	if kid != "" {
		raw = ks[kid]
	} else {
		for _, v := range ks {
			raw = v
			break
		}
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("oidc: signing key not found")
	}
	var jwk struct {
		Kty string `json:"kty"`
		N   string `json:"n"`
		E   string `json:"e"`
		Crv string `json:"crv"`
		X   string `json:"x"`
		Y   string `json:"y"`
	}
	if err := json.Unmarshal(raw, &jwk); err != nil {
		return nil, err
	}
	switch jwk.Kty {
	case "RSA":
		nb, err := base64.RawURLEncoding.DecodeString(jwk.N)
		if err != nil {
			return nil, err
		}
		eb, err := base64.RawURLEncoding.DecodeString(jwk.E)
		if err != nil {
			return nil, err
		}
		e := 0
		for _, b := range eb {
			e = e<<8 | int(b)
		}
		if e == 0 {
			return nil, fmt.Errorf("oidc: invalid RSA exponent")
		}
		return &rsa.PublicKey{N: new(big.Int).SetBytes(nb), E: e}, nil
	case "EC":
		var curve elliptic.Curve
		switch jwk.Crv {
		case "P-256":
			curve = elliptic.P256()
		case "P-384":
			curve = elliptic.P384()
		default:
			return nil, fmt.Errorf("oidc: unsupported EC curve %q", jwk.Crv)
		}
		xb, err := base64.RawURLEncoding.DecodeString(jwk.X)
		if err != nil {
			return nil, err
		}
		yb, err := base64.RawURLEncoding.DecodeString(jwk.Y)
		if err != nil {
			return nil, err
		}
		return &ecdsa.PublicKey{Curve: curve, X: new(big.Int).SetBytes(xb), Y: new(big.Int).SetBytes(yb)}, nil
	default:
		return nil, fmt.Errorf("oidc: unsupported key type %q", jwk.Kty)
	}
}

func verifySignature(alg string, key crypto.PublicKey, input, sig []byte) error {
	switch alg {
	case "RS256":
		rk, ok := key.(*rsa.PublicKey)
		if !ok {
			return fmt.Errorf("oidc: key is not RSA")
		}
		h := sha256.Sum256(input)
		return rsa.VerifyPKCS1v15(rk, crypto.SHA256, h[:], sig)
	case "PS256":
		rk, ok := key.(*rsa.PublicKey)
		if !ok {
			return fmt.Errorf("oidc: key is not RSA")
		}
		h := sha256.Sum256(input)
		return rsa.VerifyPSS(rk, crypto.SHA256, h[:], sig, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash})
	case "ES256":
		ek, ok := key.(*ecdsa.PublicKey)
		if !ok {
			return fmt.Errorf("oidc: key is not EC")
		}
		if len(sig) != 64 {
			return fmt.Errorf("oidc: invalid ES256 signature length")
		}
		h := sha256.Sum256(input)
		if !ecdsa.Verify(ek, h[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
			return fmt.Errorf("oidc: invalid signature")
		}
		return nil
	default:
		return fmt.Errorf("oidc: unsupported alg %q", alg)
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
