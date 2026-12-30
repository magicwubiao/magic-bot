package gateway

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/magicwubiao/magic-bot/internal/auth"
	"github.com/magicwubiao/magic-bot/internal/store"
)

// Account security endpoints: password changes, login sessions, TOTP two-factor
// authentication, email verification and password reset.

const (
	verifyTokenTTL = 24 * time.Hour
	resetTokenTTL  = 30 * time.Minute
)

func (s *HTTPServer) currentSessionHash(r *http.Request) string {
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return ""
	}
	return auth.HashToken(c.Value)
}

// issueUserToken creates a one-time token for kind and returns the raw value.
func (s *HTTPServer) issueUserToken(ctx context.Context, userID int64, kind string, ttl time.Duration) (string, error) {
	raw, err := auth.NewToken(32)
	if err != nil {
		return "", err
	}
	if err := s.db.CreateUserToken(ctx, userID, kind, auth.HashToken(raw), time.Now().UTC().Add(ttl)); err != nil {
		return "", err
	}
	return raw, nil
}

func (s *HTTPServer) sendAccountMail(ctx context.Context, to, subject, body string) error {
	if s.opts.Mailer == nil {
		return errors.New("email delivery is not configured")
	}
	return s.opts.Mailer.Send(ctx, to, subject, body)
}

// handleForgotPassword emails a password-reset link. The response is always
// generic so the endpoint cannot be used to probe registered addresses.
func (s *HTTPServer) handleForgotPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "accounts are not enabled")
		return
	}
	if ok, retry := s.loginLimiter().Allow("forgot:" + clientIP(r)); !ok {
		w.Header().Set("Retry-After", retryString(retry))
		writeError(w, http.StatusTooManyRequests, "too many attempts, try again later")
		return
	}
	if s.opts.Mailer == nil {
		writeError(w, http.StatusNotImplemented, "password reset email is not configured")
		return
	}
	var req struct {
		Email string `json:"email"`
	}
	if !s.decodeJSON(w, r, &req) {
		return
	}
	email := auth.NormalizeEmail(req.Email)
	if !auth.ValidEmail(email) {
		writeError(w, http.StatusBadRequest, "a valid email is required")
		return
	}
	if u, err := s.db.UserByEmail(r.Context(), email); err == nil && u.Status == "active" {
		if token, err := s.issueUserToken(r.Context(), u.ID, store.TokenPasswordReset, resetTokenTTL); err != nil {
			s.log.Error("create reset token failed", "err", err)
		} else {
			link := s.publicBase(r) + "/#/reset-password?token=" + token
			body := "你正在重置 magic-bot 账号密码。\n\n请在 30 分钟内打开以下链接设置新密码：\n" + link +
				"\n\n如果这不是你本人的操作，请忽略这封邮件。"
			if err := s.sendAccountMail(r.Context(), email, "重置你的 magic-bot 密码", body); err != nil {
				s.log.Warn("send reset email failed", "email", email, "err", err)
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *HTTPServer) handleResetPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "accounts are not enabled")
		return
	}
	var req struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if !s.decodeJSON(w, r, &req) {
		return
	}
	token := strings.TrimSpace(req.Token)
	if token == "" {
		writeError(w, http.StatusBadRequest, "token is required")
		return
	}
	if err := auth.ValidatePassword(req.Password); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		s.log.Error("hash password failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	userID, err := s.db.ConsumeUserToken(r.Context(), store.TokenPasswordReset, auth.HashToken(token))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid or expired reset token")
		return
	}
	u, err := s.db.UserByID(r.Context(), userID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid or expired reset token")
		return
	}
	u.PasswordHash = hash
	if err := s.db.UpdateUser(r.Context(), u); err != nil {
		s.log.Error("update password failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	_ = s.db.DeleteUserAuthSessions(r.Context(), u.ID)
	_ = s.db.SetEmailVerified(r.Context(), u.ID)
	s.audit(r, &Principal{UserID: u.ID, Email: u.Email}, "auth.password.reset", "user:"+u.Email, "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *HTTPServer) handleVerifyEmail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "accounts are not enabled")
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	if !s.decodeJSON(w, r, &req) {
		return
	}
	token := strings.TrimSpace(req.Token)
	if token == "" {
		writeError(w, http.StatusBadRequest, "token is required")
		return
	}
	userID, err := s.db.ConsumeUserToken(r.Context(), store.TokenEmailVerify, auth.HashToken(token))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid or expired verification token")
		return
	}
	if err := s.db.SetEmailVerified(r.Context(), userID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	s.audit(r, &Principal{UserID: userID}, "auth.email.verify", "user", "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *HTTPServer) handleResendVerification(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "accounts are not enabled")
		return
	}
	if s.opts.Mailer == nil {
		writeError(w, http.StatusNotImplemented, "email delivery is not configured")
		return
	}
	p := principalFrom(r)
	u, err := s.db.UserByID(r.Context(), p.UserID)
	if err != nil {
		writeError(w, http.StatusNotFound, "user not found")
		return
	}
	verified, _ := s.db.EmailVerified(r.Context(), u.ID)
	if verified {
		writeError(w, http.StatusBadRequest, "email is already verified")
		return
	}
	token, err := s.issueUserToken(r.Context(), u.ID, store.TokenEmailVerify, verifyTokenTTL)
	if err != nil {
		s.log.Error("create verify token failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	link := s.publicBase(r) + "/#/verify-email?token=" + token
	body := "欢迎使用 magic-bot。\n\n请在 24 小时内打开以下链接验证你的邮箱：\n" + link + "\n"
	if err := s.sendAccountMail(r.Context(), u.Email, "验证你的 magic-bot 邮箱", body); err != nil {
		s.log.Warn("send verification email failed", "email", u.Email, "err", err)
		writeError(w, http.StatusBadGateway, "failed to send verification email")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- Password and session management ---------------------------------------

func (s *HTTPServer) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "accounts are not enabled")
		return
	}
	p := principalFrom(r)
	if p == nil || p.UserID == 0 {
		writeError(w, http.StatusBadRequest, "requires a user account")
		return
	}
	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if !s.decodeJSON(w, r, &req) {
		return
	}
	u, err := s.db.UserByID(r.Context(), p.UserID)
	if err != nil {
		writeError(w, http.StatusNotFound, "user not found")
		return
	}
	if !auth.VerifyPassword(req.CurrentPassword, u.PasswordHash) {
		s.audit(r, p, "auth.password.change.failed", "user:"+u.Email, "wrong current password")
		writeError(w, http.StatusUnauthorized, "current password is incorrect")
		return
	}
	if err := auth.ValidatePassword(req.NewPassword); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	hash, err := auth.HashPassword(req.NewPassword)
	if err != nil {
		s.log.Error("hash password failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	u.PasswordHash = hash
	if err := s.db.UpdateUser(r.Context(), u); err != nil {
		s.log.Error("update user failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	// Revoke other sessions; keep the current browser session when applicable.
	if hashCur := s.currentSessionHash(r); hashCur != "" {
		_ = s.db.DeleteOtherAuthSessions(r.Context(), u.ID, hashCur)
	} else {
		_ = s.db.DeleteUserAuthSessions(r.Context(), u.ID)
	}
	s.audit(r, p, "auth.password.change", "user:"+u.Email, "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *HTTPServer) handleAuthSessions(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "accounts are not enabled")
		return
	}
	p := principalFrom(r)
	if p == nil || p.UserID == 0 {
		writeError(w, http.StatusBadRequest, "requires a user account")
		return
	}
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	list, err := s.db.ListAuthSessions(r.Context(), p.UserID, s.currentSessionHash(r), time.Now().UTC())
	if err != nil {
		s.log.Error("list auth sessions failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": list})
}

func (s *HTTPServer) handleAuthSessionByID(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "accounts are not enabled")
		return
	}
	if r.Method != http.MethodDelete {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	p := principalFrom(r)
	if p == nil || p.UserID == 0 {
		writeError(w, http.StatusBadRequest, "requires a user account")
		return
	}
	target := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/auth/sessions/"), "/")
	if target == "" {
		writeError(w, http.StatusBadRequest, "session id is required")
		return
	}
	if target == "others" {
		hashCur := s.currentSessionHash(r)
		if hashCur == "" {
			_ = s.db.DeleteUserAuthSessions(r.Context(), p.UserID)
		} else if err := s.db.DeleteOtherAuthSessions(r.Context(), p.UserID, hashCur); err != nil {
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		s.audit(r, p, "auth.sessions.revoke_others", "user", "")
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	if len(target) < 6 || len(target) > 64 {
		writeError(w, http.StatusBadRequest, "invalid session id")
		return
	}
	if err := s.db.DeleteAuthSessionByPrefix(r.Context(), p.UserID, target); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "session not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	if cur := s.currentSessionHash(r); cur != "" && strings.HasPrefix(cur, target) {
		s.clearSessionCookie(w, r)
	}
	s.audit(r, p, "auth.session.revoke", "session:"+target, "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *HTTPServer) handleLogoutAll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "accounts are not enabled")
		return
	}
	p := principalFrom(r)
	if p == nil || p.UserID == 0 {
		writeError(w, http.StatusBadRequest, "requires a user account")
		return
	}
	if err := s.db.DeleteUserAuthSessions(r.Context(), p.UserID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	s.clearSessionCookie(w, r)
	s.audit(r, p, "auth.logout_all", "user", "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- Two-factor authentication (TOTP) ---------------------------------------

func (s *HTTPServer) handleTwoFactor(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "accounts are not enabled")
		return
	}
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	p := principalFrom(r)
	enabled := false
	pending := false
	if p != nil && p.UserID > 0 {
		if t, err := s.db.TOTPByUser(r.Context(), p.UserID); err == nil {
			enabled = t.Enabled
			pending = !t.Enabled
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": enabled, "pending": pending})
}

func (s *HTTPServer) handleTwoFactorAction(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "accounts are not enabled")
		return
	}
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	p := principalFrom(r)
	if p == nil || p.UserID == 0 {
		writeError(w, http.StatusBadRequest, "requires a user account")
		return
	}
	action := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/auth/2fa/"), "/")
	switch action {
	case "setup":
		if cur, err := s.db.TOTPByUser(r.Context(), p.UserID); err == nil && cur.Enabled {
			writeError(w, http.StatusConflict, "two-factor authentication is already enabled")
			return
		}
		secret, err := auth.NewTOTPSecret()
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to generate secret")
			return
		}
		if err := s.db.SaveTOTP(r.Context(), p.UserID, secret, false); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to store secret")
			return
		}
		issuer := "magic-bot"
		writeJSON(w, http.StatusOK, map[string]any{
			"secret":      secret,
			"otpauth_url": auth.TOTPURI(issuer, p.Email, secret),
			"issuer":      issuer,
			"account":     p.Email,
		})
	case "enable":
		var req struct {
			Code string `json:"code"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		t, err := s.db.TOTPByUser(r.Context(), p.UserID)
		if err != nil || t.Enabled {
			writeError(w, http.StatusBadRequest, "two-factor setup has not been started")
			return
		}
		if !auth.VerifyTOTP(t.Secret, req.Code, time.Now()) {
			writeError(w, http.StatusBadRequest, "invalid authentication code")
			return
		}
		if err := s.db.SaveTOTP(r.Context(), p.UserID, t.Secret, true); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to enable two-factor authentication")
			return
		}
		s.audit(r, p, "auth.2fa.enable", "user:"+p.Email, "")
		writeJSON(w, http.StatusOK, map[string]any{"enabled": true})
	case "disable":
		var req struct {
			Password string `json:"password"`
			Code     string `json:"code"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		u, err := s.db.UserByID(r.Context(), p.UserID)
		if err != nil {
			writeError(w, http.StatusNotFound, "user not found")
			return
		}
		if !auth.VerifyPassword(req.Password, u.PasswordHash) {
			writeError(w, http.StatusUnauthorized, "password is incorrect")
			return
		}
		if t, err := s.db.TOTPByUser(r.Context(), p.UserID); err == nil && t.Enabled && strings.TrimSpace(req.Code) != "" {
			if !auth.VerifyTOTP(t.Secret, req.Code, time.Now()) {
				writeError(w, http.StatusBadRequest, "invalid authentication code")
				return
			}
		}
		if err := s.db.DeleteTOTP(r.Context(), p.UserID); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to disable two-factor authentication")
			return
		}
		s.audit(r, p, "auth.2fa.disable", "user:"+p.Email, "")
		writeJSON(w, http.StatusOK, map[string]any{"enabled": false})
	default:
		writeError(w, http.StatusNotFound, "unknown two-factor action")
	}
}
