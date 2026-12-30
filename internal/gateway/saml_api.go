package gateway

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/magicwubiao/magic-bot/internal/auth"
	"github.com/magicwubiao/magic-bot/internal/sso"
	"github.com/magicwubiao/magic-bot/internal/store"
)

func (s *HTTPServer) samlProviderEnabled() bool { return sso.SAMLEnabled(s.opts.SAML) }

func (s *HTTPServer) samlActive() bool {
	return sso.SAMLEnabled(s.opts.SAML) && s.db != nil
}

func samlAutoProvision(cfgAuto *bool) bool { return cfgAuto == nil || *cfgAuto }

func (s *HTTPServer) samlAllowedDomain(email string) bool {
	m := s.opts.SAML
	if len(m.AllowedDomains) == 0 {
		return true
	}
	at := strings.LastIndex(email, "@")
	if at < 0 {
		return false
	}
	domain := strings.ToLower(strings.TrimSpace(email[at+1:]))
	for _, d := range m.AllowedDomains {
		d = strings.ToLower(strings.TrimSpace(d))
		if d == domain {
			return true
		}
	}
	return false
}

// handleSAMLMetadata serves the SP metadata XML for IdP configuration.
func (s *HTTPServer) handleSAMLMetadata(w http.ResponseWriter, r *http.Request) {
	if !sso.SAMLEnabled(s.opts.SAML) {
		writeError(w, http.StatusNotFound, "SAML is not enabled")
		return
	}
	base := s.publicBase(r)
	entity := sso.SAMLEntityID(s.opts.SAML, base)
	acs := sso.SAMLACSURL(s.opts.SAML, base)
	w.Header().Set("Content-Type", "application/samlmetadata+xml; charset=utf-8")
	_, _ = w.Write([]byte(sso.SAMLMetadata(s.opts.SAML, entity, acs)))
}

// handleSAMLStart initiates SP-initiated SAML login (HTTP-Redirect binding).
func (s *HTTPServer) handleSAMLStart(w http.ResponseWriter, r *http.Request) {
	if !s.samlActive() {
		writeError(w, http.StatusNotFound, "SAML is not enabled")
		return
	}
	if ok, retry := s.loginLimiter().Allow("saml:" + clientIP(r)); !ok {
		w.Header().Set("Retry-After", retryString(retry))
		writeError(w, http.StatusTooManyRequests, "too many attempts, try again later")
		return
	}
	state := randToken(16)
	s.oauthMu.Lock()
	s.oauthStates[state] = oauthState{Kind: "saml", Expires: time.Now().Add(10 * time.Minute)}
	s.oauthMu.Unlock()
	base := s.publicBase(r)
	entity := sso.SAMLEntityID(s.opts.SAML, base)
	acs := sso.SAMLACSURL(s.opts.SAML, base)
	authURL, err := sso.BuildSAMLRequest(s.opts.SAML, entity, acs, "", time.Now())
	if err != nil {
		s.log.Error("build saml request failed", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to build SAML request")
		return
	}
	sep := "?"
	if strings.Contains(authURL, "?") {
		sep = "&"
	}
	authURL += sep + "RelayState=" + url.QueryEscape(state)
	http.SetCookie(w, &http.Cookie{Name: "mb_saml_state", Value: state, Path: "/", MaxAge: 600, HttpOnly: true, Secure: requestIsHTTPS(r), SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, authURL, http.StatusFound)
}

// handleSAMLACS consumes the IdP's POST of SAMLResponse and logs the user in.
func (s *HTTPServer) handleSAMLACS(w http.ResponseWriter, r *http.Request) {
	if !s.samlActive() {
		writeError(w, http.StatusNotFound, "SAML is not enabled")
		return
	}
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if err := r.ParseForm(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid form body")
		return
	}
	relay := strings.TrimSpace(r.FormValue("RelayState"))
	cookie, _ := r.Cookie("mb_saml_state")
	if relay == "" || cookie == nil || cookie.Value != relay {
		writeError(w, http.StatusBadRequest, "invalid SAML state")
		return
	}
	s.oauthMu.Lock()
	st, ok := s.oauthStates[relay]
	if ok {
		delete(s.oauthStates, relay)
	}
	s.oauthMu.Unlock()
	if !ok || st.Kind != "saml" || time.Now().After(st.Expires) {
		writeError(w, http.StatusBadRequest, "expired SAML state")
		return
	}
	respB64 := strings.TrimSpace(r.FormValue("SAMLResponse"))
	if respB64 == "" {
		writeError(w, http.StatusBadRequest, "missing SAMLResponse")
		return
	}
	rawXML, err := base64.StdEncoding.DecodeString(respB64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid SAMLResponse encoding")
		return
	}
	base := s.publicBase(r)
	entity := sso.SAMLEntityID(s.opts.SAML, base)
	acs := sso.SAMLACSURL(s.opts.SAML, base)
	ident, err := sso.ParseSAMLResponse(s.opts.SAML, entity, acs, rawXML, time.Now())
	if err != nil {
		s.log.Warn("saml response rejected", "err", err)
		writeError(w, http.StatusBadRequest, "SAML authentication failed")
		return
	}
	ident.Email = auth.NormalizeEmail(ident.Email)
	if !s.samlAllowedDomain(ident.Email) {
		writeError(w, http.StatusForbidden, "email domain is not allowed")
		return
	}
	sub := "saml:" + ident.Subject
	u, err := s.db.UserByOIDCSub(r.Context(), sub)
	if errors.Is(err, store.ErrNotFound) {
		if existing, e2 := s.db.UserByEmail(r.Context(), ident.Email); e2 == nil {
			if existing.PasswordHash != "" {
				_ = s.db.LinkOIDC(r.Context(), existing.ID, sub)
			}
			u = existing
		} else if samlAutoProvision(s.opts.SAML.AutoProvision) {
			count, _ := s.db.CountUsers(r.Context())
			role := "user"
			if count == 0 {
				role = "admin"
			} else if r := strings.ToLower(strings.TrimSpace(s.opts.SAML.DefaultRole)); r == "admin" || r == "user" {
				role = r
			}
			plan := s.opts.DefaultPlan
			if plan == "" {
				plan = "free"
			}
			name := ident.Name
			if name == "" {
				name = strings.SplitN(ident.Email, "@", 2)[0]
			}
			created, cerr := s.db.CreateOIDCUser(r.Context(), ident.Email, name, sub, role, plan)
			if cerr != nil {
				s.log.Error("saml provision failed", "err", cerr)
				writeError(w, http.StatusInternalServerError, "failed to provision account")
				return
			}
			u = created
		} else {
			writeError(w, http.StatusForbidden, "no account is linked to this identity")
			return
		}
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	if u.Status != "active" {
		writeError(w, http.StatusForbidden, "account is disabled")
		return
	}
	token, err := auth.NewToken(32)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	expires := time.Now().UTC().Add(s.sessionTTL())
	if err := s.db.CreateAuthSession(r.Context(), auth.HashToken(token), u.ID, expires); err != nil {
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	s.setSessionCookie(w, r, token, expires)
	http.SetCookie(w, &http.Cookie{Name: "mb_saml_state", Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	s.audit(r, &Principal{UserID: u.ID, Email: u.Email}, "auth.saml.login", "user:"+u.Email, ident.Subject)
	http.Redirect(w, r, "/", http.StatusFound)
}
