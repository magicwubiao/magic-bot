package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/magicwubiao/magic-bot/internal/auth"
	"github.com/magicwubiao/magic-bot/internal/errs"
	"github.com/magicwubiao/magic-bot/internal/ratelimit"
	"github.com/magicwubiao/magic-bot/internal/store"
)

// Principal is the authenticated caller of an HTTP request.
type Principal struct {
	UserID            int64
	Email             string
	Name              string
	Role              string // "admin" or "user"
	KeyID             int64
	KeyRPMLimit       int
	KeyMonthlyLimit   int64
	Source            string // "static", "api_key", "cookie", "anonymous"
	MonthlyTokenQuota int64
}

// IsAdmin reports whether the principal has admin privileges.
func (p *Principal) IsAdmin() bool { return p != nil && p.Role == "admin" }

type principalCtxKey struct{}

func withPrincipal(r *http.Request, p *Principal) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), principalCtxKey{}, p))
}

func principalFrom(r *http.Request) *Principal {
	p, _ := r.Context().Value(principalCtxKey{}).(*Principal)
	return p
}

// resolvePrincipal authenticates a request using (in order) an API key header
// (static server key or a user key) or the mb_session cookie.
func (s *HTTPServer) resolvePrincipal(r *http.Request) *Principal {
	key := requestAPIKey(r)
	if key != "" {
		if s.opts.APIKey != "" && subtleEqual(key, s.opts.APIKey) {
			return &Principal{Role: "admin", Source: "static"}
		}
		if s.db != nil && auth.IsUserAPIKey(key) {
			k, u, err := s.db.APIKeyByHash(r.Context(), auth.HashToken(key))
			if err != nil {
				return nil
			}
			s.db.TouchAPIKey(r.Context(), k.ID)
			return &Principal{
				UserID: u.ID, Email: u.Email, Name: u.Name, Role: u.Role,
				KeyID: k.ID, KeyRPMLimit: k.RPMLimit, KeyMonthlyLimit: k.MonthlyTokenLimit,
				MonthlyTokenQuota: u.MonthlyTokenQuota, Source: "api_key",
			}
		}
		return nil
	}
	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
		if s.db != nil {
			if u, err := s.db.UserByAuthSession(r.Context(), auth.HashToken(c.Value), time.Now().UTC()); err == nil {
				return &Principal{
					UserID: u.ID, Email: u.Email, Name: u.Name, Role: u.Role,
					MonthlyTokenQuota: u.MonthlyTokenQuota, Source: "cookie",
				}
			}
		}
		// Stale cookie: fall through to anonymous bootstrap rules below.
	}
	if s.opts.APIKey == "" {
		if s.db == nil {
			return &Principal{Role: "admin", Source: "anonymous"}
		}
		// Open only during first-run bootstrap (no accounts yet).
		if n, err := s.db.CountUsers(r.Context()); err == nil && n == 0 {
			return &Principal{Role: "admin", Source: "anonymous"}
		}
	}
	return nil
}

func subtleEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	var v byte
	for i := 0; i < len(a); i++ {
		v |= a[i] ^ b[i]
	}
	return v == 0
}

const sessionCookieName = "mb_session"

func (s *HTTPServer) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if principalFrom(r) == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next(w, r)
	}
}

func (s *HTTPServer) admin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := principalFrom(r)
		if p == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if !p.IsAdmin() {
			writeError(w, http.StatusForbidden, "admin privileges required")
			return
		}
		next(w, r)
	}
}

func (s *HTTPServer) audit(r *http.Request, p *Principal, action, target, detail string) {
	if s.db == nil {
		return
	}
	e := &store.AuditEntry{Action: action, Target: target, Detail: detail, IP: clientIP(r)}
	if p != nil {
		e.UserID = p.UserID
		e.Actor = p.Email
		if e.Actor == "" {
			e.Actor = p.Source
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.db.AddAudit(ctx, e); err != nil {
		s.log.Warn("audit write failed", "err", err)
	}
}

func (s *HTTPServer) sessionTTL() time.Duration {
	if s.opts.SessionTTL > 0 {
		return s.opts.SessionTTL
	}
	return 168 * time.Hour
}

func requestIsHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

func (s *HTTPServer) setSessionCookie(w http.ResponseWriter, r *http.Request, token string, expires time.Time) {
	maxAge := int(time.Until(expires).Seconds())
	if maxAge < 0 {
		maxAge = 0
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookieName, Value: token, Path: "/", Expires: expires, MaxAge: maxAge,
		HttpOnly: true, Secure: requestIsHTTPS(r), SameSite: http.SameSiteLaxMode,
	})
}

func (s *HTTPServer) clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookieName, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: requestIsHTTPS(r), SameSite: http.SameSiteLaxMode,
	})
}

// sameOrigin verifies cookie-authenticated state-changing requests come from
// our own origin (CSRF defence in depth on top of SameSite=Lax).
func sameOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		ref := strings.TrimSpace(r.Header.Get("Referer"))
		if ref == "" {
			return true
		}
		// Compare host parts of URL.
		ref = strings.TrimPrefix(strings.TrimPrefix(ref, "https://"), "http://")
		host := ref
		if i := strings.IndexAny(ref, "/?#"); i >= 0 {
			host = ref[:i]
		}
		return strings.EqualFold(host, r.Host)
	}
	origin = strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://")
	if i := strings.IndexByte(origin, '/'); i >= 0 {
		origin = origin[:i]
	}
	return strings.EqualFold(origin, r.Host)
}

type authUser struct {
	ID                int64     `json:"id"`
	Email             string    `json:"email"`
	Name              string    `json:"name"`
	Role              string    `json:"role"`
	Status            string    `json:"status"`
	EmailVerified     bool      `json:"email_verified"`
	MonthlyTokenQuota int64     `json:"monthly_token_quota"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

func publicUser(u *store.User) authUser {
	return authUser{ID: u.ID, Email: u.Email, Name: u.Name, Role: u.Role, Status: u.Status,
		EmailVerified: u.EmailVerified, MonthlyTokenQuota: u.MonthlyTokenQuota, CreatedAt: u.CreatedAt, UpdatedAt: u.UpdatedAt}
}

type credentialsRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	Name     string `json:"name"`
	// TOTP is the six-digit authenticator code supplied on login when
	// two-factor authentication is enabled.
	TOTP string `json:"totp,omitempty"`
}

func (s *HTTPServer) loginLimiter() *ratelimit.Limiter {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loginLim == nil {
		s.loginLim = ratelimit.New(20, 5)
	}
	return s.loginLim
}

// registrationOpen reports whether self-service registration is currently
// enabled. An explicit administrator setting takes precedence over the
// allow_registration config default so the console can toggle it at runtime.
func (s *HTTPServer) registrationOpen(ctx context.Context) bool {
	if s.db == nil {
		return false
	}
	value, ok, err := s.db.GetSetting(ctx, "allow_registration")
	if err != nil {
		s.log.Warn("read registration setting failed", "err", err)
		return s.opts.AllowRegistration
	}
	if ok {
		return value == "1"
	}
	return s.opts.AllowRegistration
}

func (s *HTTPServer) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "accounts are not enabled")
		return
	}
	if ok, retry := s.loginLimiter().Allow("register:" + clientIP(r)); !ok {
		w.Header().Set("Retry-After", retryString(retry))
		writeError(w, http.StatusTooManyRequests, "too many attempts, try again later")
		return
	}
	var req credentialsRequest
	if !s.decodeJSON(w, r, &req) {
		return
	}
	email := auth.NormalizeEmail(req.Email)
	if !auth.ValidEmail(email) {
		writeError(w, http.StatusBadRequest, "a valid email is required")
		return
	}
	if err := auth.ValidatePassword(req.Password); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	count, err := s.db.CountUsers(r.Context())
	if err != nil {
		s.log.Error("count users failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	role := "user"
	if count == 0 {
		role = "admin"
	} else if !s.registrationOpen(r.Context()) {
		writeError(w, http.StatusForbidden, "registration is closed; ask an administrator for an account")
		return
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		s.log.Error("hash password failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = strings.SplitN(email, "@", 2)[0]
	}
	if len([]rune(name)) > 80 {
		writeError(w, http.StatusBadRequest, "name is too long")
		return
	}
	u, err := s.db.CreateUser(r.Context(), email, name, hash, role)
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeError(w, http.StatusConflict, "an account with this email already exists")
			return
		}
		s.log.Error("create user failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	s.audit(r, &Principal{UserID: u.ID, Email: u.Email}, "auth.register", "user:"+email, "role="+role)
	// When an SMTP mailer is configured, new accounts must verify their email
	// before a session is issued. Self-hosted installs without mail keep the
	// legacy immediate-login flow.
	if s.opts.Mailer != nil {
		_ = s.db.SetEmailUnverified(r.Context(), u.ID)
		u.EmailVerified = false
		if token, err := s.issueUserToken(r.Context(), u.ID, store.TokenEmailVerify, verifyTokenTTL); err != nil {
			s.log.Error("create verification token failed", "err", err)
		} else {
			link := s.publicBase(r) + "/#/verify-email?token=" + token
			body := "欢迎使用 magic-bot。\n\n请在 24 小时内打开以下链接验证你的邮箱：\n" + link + "\n"
			if err := s.sendAccountMail(r.Context(), email, "验证你的 magic-bot 邮箱", body); err != nil {
				s.log.Warn("send verification email failed", "email", email, "err", err)
			}
		}
		writeJSON(w, http.StatusCreated, map[string]any{"user": publicUser(u), "verification_required": true})
		return
	}
	s.issueSession(w, r, u, http.StatusCreated)
}

func (s *HTTPServer) issueSession(w http.ResponseWriter, r *http.Request, u *store.User, status int) {
	token, err := auth.NewToken(32)
	if err != nil {
		s.log.Error("session token failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	expires := time.Now().UTC().Add(s.sessionTTL())
	if err := s.db.CreateAuthSession(r.Context(), auth.HashToken(token), u.ID, expires); err != nil {
		s.log.Error("create session failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	// Opportunistic cleanup of expired sessions.
	_ = s.db.PurgeExpiredAuthSessions(r.Context(), time.Now().UTC())
	s.setSessionCookie(w, r, token, expires)
	writeJSON(w, status, map[string]any{"user": publicUser(u), "expires_at": expires})
}

func (s *HTTPServer) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "accounts are not enabled")
		return
	}
	if ok, retry := s.loginLimiter().Allow("login:" + clientIP(r)); !ok {
		w.Header().Set("Retry-After", retryString(retry))
		writeError(w, http.StatusTooManyRequests, "too many login attempts, try again later")
		return
	}
	var req credentialsRequest
	if !s.decodeJSON(w, r, &req) {
		return
	}
	email := auth.NormalizeEmail(req.Email)
	u, err := s.db.UserByEmail(r.Context(), email)
	if err != nil || !auth.VerifyPassword(req.Password, u.PasswordHash) {
		s.audit(r, &Principal{Email: email}, "auth.login.failed", "user:"+email, "")
		writeError(w, http.StatusUnauthorized, "invalid email or password")
		return
	}
	if u.Status != "active" {
		writeError(w, http.StatusForbidden, "account is disabled")
		return
	}
	if !u.EmailVerified {
		writeError(w, http.StatusForbidden, "email is not verified; check your inbox or request a new verification email")
		return
	}
	if totp, err := s.db.TOTPByUser(r.Context(), u.ID); err == nil && totp.Enabled {
		code := strings.TrimSpace(req.TOTP)
		if code == "" {
			s.audit(r, &Principal{UserID: u.ID, Email: u.Email}, "auth.login.2fa_required", "user:"+email, "")
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "totp code required", "totp_required": true})
			return
		}
		if !auth.VerifyTOTP(totp.Secret, code, time.Now()) {
			s.audit(r, &Principal{UserID: u.ID, Email: u.Email}, "auth.login.failed", "user:"+email, "invalid totp")
			writeError(w, http.StatusUnauthorized, "invalid totp code")
			return
		}
	}
	s.audit(r, &Principal{UserID: u.ID, Email: u.Email}, "auth.login", "user:"+email, "")
	s.issueSession(w, r, u, http.StatusOK)
}

func (s *HTTPServer) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" && s.db != nil {
		_ = s.db.DeleteAuthSession(r.Context(), auth.HashToken(c.Value))
	}
	s.clearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *HTTPServer) handleMe(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPatch || r.Method == http.MethodPut {
		s.handleProfileUpdate(w, r)
		return
	}
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	p := principalFrom(r)
	resp := map[string]any{
		"authenticated":     p != nil && p.Source != "anonymous",
		"open_registration": s.registrationOpen(r.Context()),
		"version":           s.opts.Version,
		"user":              nil,
	}
	if p != nil && p.Source != "anonymous" {
		userInfo := map[string]any{
			"id": p.UserID, "email": p.Email, "name": p.Name, "role": p.Role,
			"monthly_token_quota": p.MonthlyTokenQuota,
		}
		resp["source"] = p.Source
		if s.db != nil && p.UserID > 0 {
			if verified, err := s.db.EmailVerified(r.Context(), p.UserID); err == nil {
				userInfo["email_verified"] = verified
				resp["email_verified"] = verified
			}
			if t, err := s.db.TOTPByUser(r.Context(), p.UserID); err == nil && t.Enabled {
				userInfo["totp_enabled"] = true
				resp["totp_enabled"] = true
			}
		}
		resp["user"] = userInfo
	}
	if s.db != nil {
		if n, err := s.db.CountUsers(r.Context()); err == nil {
			resp["has_users"] = n > 0
		}
	}
	resp["email_verification_required"] = s.opts.Mailer != nil
	writeJSON(w, http.StatusOK, resp)
}

// handleProfileUpdate lets a signed-in user change their own display name.
func (s *HTTPServer) handleProfileUpdate(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	if s.db == nil || p == nil || p.UserID <= 0 {
		writeError(w, http.StatusBadRequest, "requires a user account")
		return
	}
	var req struct {
		Name *string `json:"name"`
	}
	if !s.decodeJSON(w, r, &req) {
		return
	}
	if req.Name == nil {
		writeError(w, http.StatusBadRequest, "name is required")
		return
	}
	name := strings.TrimSpace(*req.Name)
	if name == "" || len([]rune(name)) > 80 {
		writeError(w, http.StatusBadRequest, "name must be 1-80 characters")
		return
	}
	u, err := s.db.UserByID(r.Context(), p.UserID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "user not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	u.Name = name
	if err := s.db.UpdateUser(r.Context(), u); err != nil {
		s.log.Error("update profile failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	s.audit(r, p, "auth.profile.update", "user:"+u.Email, "name="+name)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user": publicUser(u)})
}

// --- API keys --------------------------------------------------------------

type createKeyRequest struct {
	Name              string `json:"name"`
	RPMLimit          int    `json:"rpm_limit"`
	MonthlyTokenLimit int64  `json:"monthly_token_limit"`
}

func (s *HTTPServer) handleKeys(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	switch r.Method {
	case http.MethodGet:
		keys := []store.APIKey{}
		if s.db != nil && p.UserID > 0 {
			list, err := s.db.ListAPIKeys(r.Context(), p.UserID)
			if err != nil {
				s.log.Error("list api keys failed", "err", err)
				writeError(w, http.StatusInternalServerError, "internal server error")
				return
			}
			keys = list
		}
		writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
	case http.MethodPost:
		if s.db == nil || p.UserID == 0 {
			writeError(w, http.StatusBadRequest, "API keys require a user account (create one or log in first)")
			return
		}
		var req createKeyRequest
		if !s.decodeJSON(w, r, &req) {
			return
		}
		if req.RPMLimit < 0 || req.MonthlyTokenLimit < 0 {
			writeError(w, http.StatusBadRequest, "limits must be non-negative")
			return
		}
		name := strings.TrimSpace(req.Name)
		if name == "" {
			name = "default"
		}
		if len([]rune(name)) > 80 {
			writeError(w, http.StatusBadRequest, "name is too long")
			return
		}
		key, prefix, hash, err := auth.GenerateAPIKey()
		if err != nil {
			s.log.Error("generate api key failed", "err", err)
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		saved, err := s.db.CreateAPIKey(r.Context(), &store.APIKey{
			UserID: p.UserID, Name: name, Prefix: prefix, KeyHash: hash,
			RPMLimit: req.RPMLimit, MonthlyTokenLimit: req.MonthlyTokenLimit,
		})
		if err != nil {
			s.log.Error("create api key failed", "err", err)
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		s.audit(r, p, "apikey.create", "key:"+prefix, "name="+name)
		writeJSON(w, http.StatusCreated, map[string]any{"key": saved, "api_key": key})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handleKeyByID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete && r.Method != http.MethodPatch && r.Method != http.MethodPut {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "accounts are not enabled")
		return
	}
	p := principalFrom(r)
	id, ok := parseID(strings.TrimPrefix(r.URL.Path, "/api/keys/"))
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid key id")
		return
	}
	owner := p.UserID
	if p.IsAdmin() {
		owner = 0
	}
	if r.Method == http.MethodPatch || r.Method == http.MethodPut {
		cur, err := s.db.APIKeyByID(r.Context(), id, owner)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusNotFound, "key not found")
				return
			}
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		var req struct {
			Name              *string `json:"name"`
			RPMLimit          *int    `json:"rpm_limit"`
			MonthlyTokenLimit *int64  `json:"monthly_token_limit"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		name := cur.Name
		rpm := cur.RPMLimit
		monthly := cur.MonthlyTokenLimit
		if req.Name != nil {
			name = strings.TrimSpace(*req.Name)
			if name == "" || len([]rune(name)) > 80 {
				writeError(w, http.StatusBadRequest, "name must be 1-80 characters")
				return
			}
		}
		if req.RPMLimit != nil {
			rpm = *req.RPMLimit
		}
		if req.MonthlyTokenLimit != nil {
			monthly = *req.MonthlyTokenLimit
		}
		if rpm < 0 || monthly < 0 {
			writeError(w, http.StatusBadRequest, "limits must be non-negative")
			return
		}
		updated, err := s.db.UpdateAPIKey(r.Context(), id, owner, name, rpm, monthly)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusNotFound, "key not found or already revoked")
				return
			}
			s.log.Error("update api key failed", "err", err)
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		s.audit(r, p, "apikey.update", "key:"+strconv.FormatInt(id, 10), "name="+name)
		writeJSON(w, http.StatusOK, map[string]any{"key": updated})
		return
	}
	if err := s.db.RevokeAPIKey(r.Context(), id, owner); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "key not found")
			return
		}
		s.log.Error("revoke api key failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	s.audit(r, p, "apikey.revoke", "key:"+strconv.FormatInt(id, 10), "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- Admin: settings, users and audit -------------------------------------

func (s *HTTPServer) handleAdminSettings(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "accounts are not enabled")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"allow_registration": s.registrationOpen(r.Context())})
	case http.MethodPatch:
		var req struct {
			AllowRegistration *bool `json:"allow_registration"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.AllowRegistration == nil {
			writeError(w, http.StatusBadRequest, "allow_registration boolean is required")
			return
		}
		value := "0"
		if *req.AllowRegistration {
			value = "1"
		}
		if err := s.db.SetSetting(r.Context(), "allow_registration", value); err != nil {
			s.log.Error("save registration setting failed", "err", err)
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		s.audit(r, principalFrom(r), "admin.settings.update", "setting:allow_registration", "allow_registration="+value)
		writeJSON(w, http.StatusOK, map[string]any{"allow_registration": *req.AllowRegistration})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handleAdminUsers(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "accounts are not enabled")
		return
	}
	switch r.Method {
	case http.MethodGet:
		users, err := s.db.ListUsers(r.Context())
		if err != nil {
			s.log.Error("list users failed", "err", err)
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		out := make([]authUser, 0, len(users))
		for i := range users {
			out = append(out, publicUser(&users[i]))
		}
		writeJSON(w, http.StatusOK, map[string]any{"users": out})
	case http.MethodPost:
		var req struct {
			Email             string `json:"email"`
			Password          string `json:"password"`
			Name              string `json:"name"`
			Role              string `json:"role"`
			MonthlyTokenQuota int64  `json:"monthly_token_quota"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		email := auth.NormalizeEmail(req.Email)
		if !auth.ValidEmail(email) {
			writeError(w, http.StatusBadRequest, "a valid email is required")
			return
		}
		if err := auth.ValidatePassword(req.Password); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if req.Role == "" {
			req.Role = "user"
		}
		if req.Role != "admin" && req.Role != "user" {
			writeError(w, http.StatusBadRequest, "role must be admin or user")
			return
		}
		if req.MonthlyTokenQuota < 0 {
			writeError(w, http.StatusBadRequest, "monthly_token_quota must be non-negative")
			return
		}
		hash, err := auth.HashPassword(req.Password)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		name := strings.TrimSpace(req.Name)
		if name == "" {
			name = strings.SplitN(email, "@", 2)[0]
		}
		u, err := s.db.CreateUser(r.Context(), email, name, hash, req.Role)
		if err != nil {
			if errors.Is(err, store.ErrConflict) {
				writeError(w, http.StatusConflict, "an account with this email already exists")
				return
			}
			s.log.Error("create user failed", "err", err)
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		if req.MonthlyTokenQuota > 0 {
			u.MonthlyTokenQuota = req.MonthlyTokenQuota
			if err := s.db.UpdateUser(r.Context(), u); err != nil {
				s.log.Error("update user quota failed", "err", err)
			}
		}
		s.audit(r, principalFrom(r), "admin.user.create", "user:"+email, "role="+req.Role)
		writeJSON(w, http.StatusCreated, map[string]any{"user": publicUser(u)})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handleAdminUserByID(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "accounts are not enabled")
		return
	}
	if r.Method != http.MethodPatch && r.Method != http.MethodDelete {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	id, ok := parseID(strings.TrimPrefix(r.URL.Path, "/api/admin/users/"))
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid user id")
		return
	}
	u, err := s.db.UserByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "user not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	if r.Method == http.MethodDelete {
		u.Status = "disabled"
	} else {
		var req struct {
			Name              *string `json:"name"`
			Role              *string `json:"role"`
			Status            *string `json:"status"`
			MonthlyTokenQuota *int64  `json:"monthly_token_quota"`
			Password          *string `json:"password"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		if req.Name != nil {
			u.Name = strings.TrimSpace(*req.Name)
			if u.Name == "" || len([]rune(u.Name)) > 80 {
				writeError(w, http.StatusBadRequest, "invalid name")
				return
			}
		}
		if req.Role != nil {
			if *req.Role != "admin" && *req.Role != "user" {
				writeError(w, http.StatusBadRequest, "role must be admin or user")
				return
			}
			u.Role = *req.Role
		}
		if req.Status != nil {
			if *req.Status != "active" && *req.Status != "disabled" {
				writeError(w, http.StatusBadRequest, "status must be active or disabled")
				return
			}
			u.Status = *req.Status
		}
		if req.MonthlyTokenQuota != nil {
			if *req.MonthlyTokenQuota < 0 {
				writeError(w, http.StatusBadRequest, "monthly_token_quota must be non-negative")
				return
			}
			u.MonthlyTokenQuota = *req.MonthlyTokenQuota
		}
		if req.Password != nil {
			if err := auth.ValidatePassword(*req.Password); err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			hash, err := auth.HashPassword(*req.Password)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "internal server error")
				return
			}
			u.PasswordHash = hash
		}
	}
	// Never allow removing the last active admin.
	if u.Role != "admin" || u.Status != "active" {
		users, err := s.db.ListUsers(r.Context())
		if err == nil {
			others := 0
			for i := range users {
				x := &users[i]
				if x.ID != u.ID && x.Role == "admin" && x.Status == "active" {
					others++
				}
			}
			if others == 0 {
				writeError(w, http.StatusBadRequest, "at least one active admin is required")
				return
			}
		}
	}
	if err := s.db.UpdateUser(r.Context(), u); err != nil {
		s.log.Error("update user failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	s.audit(r, principalFrom(r), "admin.user.update", "user:"+u.Email, "role="+u.Role+" status="+u.Status)
	writeJSON(w, http.StatusOK, map[string]any{"user": publicUser(u)})
}

func (s *HTTPServer) handleAdminAudit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.db == nil {
		writeJSON(w, http.StatusOK, map[string]any{"entries": []store.AuditEntry{}, "total": 0})
		return
	}
	q := r.URL.Query()
	limit, offset := 50, 0
	if v := strings.TrimSpace(q.Get("limit")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	if v := strings.TrimSpace(q.Get("offset")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			offset = n
		}
	}
	entries, total, err := s.db.ListAudit(r.Context(), limit, offset)
	if err != nil {
		s.log.Error("list audit failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries, "total": total})
}

// --- Usage / pricing -------------------------------------------------------

func (s *HTTPServer) handleUsageSummary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.db == nil {
		writeJSON(w, http.StatusOK, map[string]any{"totals": store.UsageTotals{}, "daily": []store.UsageDaily{}, "by_model": []store.UsageBreakdown{}, "by_bot": []store.UsageBreakdown{}})
		return
	}
	p := principalFrom(r)
	q := r.URL.Query()
	userID := p.UserID
	if p.IsAdmin() && q.Get("all") == "1" {
		userID = 0
	}
	days := 30
	if v := strings.TrimSpace(q.Get("days")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			days = n
		}
	}
	rep, err := s.db.UsageReport(r.Context(), userID, days)
	if err != nil {
		s.log.Error("usage report failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	monthly, _ := s.db.MonthlyTokens(r.Context(), userID, 0, store.MonthStart(time.Now().UTC()))
	quota := int64(0)
	if userID > 0 {
		if u, err := s.db.UserByID(r.Context(), userID); err == nil {
			quota = u.MonthlyTokenQuota
		}
	}
	writeJSON(w, http.StatusOK, struct {
		*store.UsageReport
		MonthlyTokens     int64 `json:"monthly_tokens"`
		MonthlyTokenQuota int64 `json:"monthly_token_quota"`
	}{UsageReport: rep, MonthlyTokens: monthly, MonthlyTokenQuota: quota})
}

func (s *HTTPServer) handleUsageEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	events := []store.UsageEvent{}
	if s.db != nil {
		p := principalFrom(r)
		userID := p.UserID
		if p.IsAdmin() && r.URL.Query().Get("all") == "1" {
			userID = 0
		}
		limit := 50
		if v := strings.TrimSpace(r.URL.Query().Get("limit")); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				limit = n
			}
		}
		list, err := s.db.RecentUsage(r.Context(), userID, limit)
		if err != nil {
			s.log.Error("recent usage failed", "err", err)
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		events = list
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

// checkQuota enforces monthly token quotas for the principal's user and key.
func (s *HTTPServer) checkQuota(ctx context.Context, p *Principal) error {
	if s.db == nil || p == nil || p.UserID == 0 {
		return nil
	}
	start := store.MonthStart(time.Now().UTC())
	quota := p.MonthlyTokenQuota
	meta, metaErr := s.db.UserMetaByID(ctx, p.UserID)
	if quota <= 0 && metaErr == nil {
		plan := meta.Plan
		if plan == "" {
			plan = s.opts.DefaultPlan
		}
		quota, _ = s.planByID(plan)
	}
	if quota > 0 {
		used, err := s.db.MonthlyTokens(ctx, p.UserID, 0, start)
		if err == nil && used >= quota {
			return errs.E(errs.Quota, "monthly token quota exceeded (%d/%d)", used, quota)
		}
	}
	if metaErr == nil && meta.TeamID > 0 {
		if team, err := s.db.TeamByID(ctx, meta.TeamID); err == nil && team.TokenQuota > 0 {
			if used, err := s.db.TeamUsageTokens(ctx, team.ID, start); err == nil && used >= team.TokenQuota {
				return errs.E(errs.Quota, "team token pool exhausted (%d/%d)", used, team.TokenQuota)
			}
		}
	}
	if p.KeyID > 0 && p.KeyMonthlyLimit > 0 {
		used, err := s.db.MonthlyTokens(ctx, 0, p.KeyID, start)
		if err == nil && used >= p.KeyMonthlyLimit {
			return errs.E(errs.Quota, "API key monthly token limit exceeded (%d/%d)", used, p.KeyMonthlyLimit)
		}
	}
	return nil
}
