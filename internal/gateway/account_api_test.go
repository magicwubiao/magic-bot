package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/magicwubiao/magic-bot/internal/auth"
	"github.com/magicwubiao/magic-bot/internal/config"
	"github.com/magicwubiao/magic-bot/internal/store"
)

type fakeMailer struct {
	mu   sync.Mutex
	msgs []struct{ To, Subject, Body string }
}

func (f *fakeMailer) Send(_ context.Context, to, subject, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.msgs = append(f.msgs, struct{ To, Subject, Body string }{to, subject, body})
	return nil
}

func (f *fakeMailer) last(t *testing.T) (to, body string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.msgs) == 0 {
		t.Fatal("no mail sent")
	}
	m := f.msgs[len(f.msgs)-1]
	return m.To, m.Body
}

func (f *fakeMailer) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.msgs)
}

var tokenRe = regexp.MustCompile(`token=([A-Za-z0-9_-]+)`)

func extractToken(t *testing.T, body string) string {
	t.Helper()
	m := tokenRe.FindStringSubmatch(body)
	if len(m) != 2 {
		t.Fatalf("no token in mail body: %q", body)
	}
	return m[1]
}

func registerUser(t *testing.T, srv *HTTPServer, email, password string) *httptest.ResponseRecorder {
	t.Helper()
	return doRequest(t, srv, http.MethodPost, "/api/auth/register",
		`{"email":"`+email+`","password":"`+password+`","name":"`+email+`"}`, nil)
}

func loginUser(t *testing.T, srv *HTTPServer, email, password, totp string) *httptest.ResponseRecorder {
	t.Helper()
	body := `{"email":"` + email + `","password":"` + password + `"`
	if totp != "" {
		body += `,"totp":"` + totp + `"`
	}
	body += "}"
	return doRequest(t, srv, http.MethodPost, "/api/auth/login", body, nil)
}

func TestPasswordChangeAndSessions(t *testing.T) {
	p := newTestPlatform(t, nil)
	c1 := registerFirstAdmin(t, p)
	h1 := cookieHeader(c1)

	rec := loginUser(t, p.srv, "admin@example.com", "password123", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("login = %d %s", rec.Code, rec.Body.String())
	}
	c2 := sessionCookie(t, rec)
	h2 := cookieHeader(c2)

	rec = doRequest(t, p.srv, http.MethodGet, "/api/auth/sessions", "", h1)
	if rec.Code != http.StatusOK {
		t.Fatalf("sessions = %d %s", rec.Code, rec.Body.String())
	}
	var sr struct {
		Sessions []struct {
			ID      string `json:"id"`
			Current bool   `json:"current"`
		} `json:"sessions"`
	}
	decodeJSONBody(t, rec, &sr)
	if len(sr.Sessions) != 2 {
		t.Fatalf("sessions = %+v", sr.Sessions)
	}
	current := 0
	for _, s := range sr.Sessions {
		if s.Current {
			current++
		}
	}
	if current != 1 {
		t.Fatalf("current session count = %d", current)
	}

	// Wrong current password is rejected.
	rec = doRequest(t, p.srv, http.MethodPost, "/api/auth/change-password",
		`{"current_password":"nope","new_password":"newpassword456"}`, h1)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong current password = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, p.srv, http.MethodPost, "/api/auth/change-password",
		`{"current_password":"password123","new_password":"newpassword456"}`, h1)
	if rec.Code != http.StatusOK {
		t.Fatalf("change password = %d %s", rec.Code, rec.Body.String())
	}

	// Current session stays valid; the other session was revoked.
	me := doRequest(t, p.srv, http.MethodGet, "/api/auth/me", "", h1)
	var meResp map[string]any
	decodeJSONBody(t, me, &meResp)
	if meResp["authenticated"] != true {
		t.Fatalf("current session should stay valid: %s", me.Body.String())
	}
	other := doRequest(t, p.srv, http.MethodGet, "/api/auth/me", "", h2)
	decodeJSONBody(t, other, &meResp)
	if meResp["authenticated"] == true {
		t.Fatalf("other session should be revoked: %s", other.Body.String())
	}

	if rec := loginUser(t, p.srv, "admin@example.com", "password123", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("old password login = %d", rec.Code)
	}
	rec = loginUser(t, p.srv, "admin@example.com", "newpassword456", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("new password login = %d %s", rec.Code, rec.Body.String())
	}
	c3 := sessionCookie(t, rec)
	h3 := cookieHeader(c3)

	// logout-all invalidates every session.
	if rec := doRequest(t, p.srv, http.MethodPost, "/api/auth/logout-all", "", h3); rec.Code != http.StatusOK {
		t.Fatalf("logout-all = %d %s", rec.Code, rec.Body.String())
	}
	for name, h := range map[string]map[string]string{"c1": h1, "c3": h3} {
		rec := doRequest(t, p.srv, http.MethodGet, "/api/auth/me", "", h)
		var r map[string]any
		decodeJSONBody(t, rec, &r)
		if r["authenticated"] == true {
			t.Errorf("%s still authenticated after logout-all", name)
		}
	}
}

func TestTOTPTwoFactor(t *testing.T) {
	p := newTestPlatform(t, nil)
	h := cookieHeader(registerFirstAdmin(t, p))
	rec := doRequest(t, p.srv, http.MethodPost, "/api/auth/2fa/setup", "", h)
	if rec.Code != http.StatusOK {
		t.Fatalf("2fa setup = %d %s", rec.Code, rec.Body.String())
	}
	var setup struct {
		Secret string `json:"secret"`
		URL    string `json:"otpauth_url"`
	}
	decodeJSONBody(t, rec, &setup)
	if setup.Secret == "" || setup.URL == "" {
		t.Fatalf("setup = %+v", setup)
	}
	code, err := auth.TOTPCode(setup.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if rec := doRequest(t, p.srv, http.MethodPost, "/api/auth/2fa/enable", `{"code":"000000"}`, h); rec.Code == http.StatusOK {
		t.Fatal("wrong code enabled 2fa")
	}
	rec = doRequest(t, p.srv, http.MethodPost, "/api/auth/2fa/enable", `{"code":"`+code+`"}`, h)
	if rec.Code != http.StatusOK {
		t.Fatalf("2fa enable = %d %s", rec.Code, rec.Body.String())
	}
	// Login now requires a valid code.
	rec = loginUser(t, p.srv, "admin@example.com", "password123", "")
	if rec.Code != http.StatusUnauthorized || !json.Valid(rec.Body.Bytes()) {
		t.Fatalf("login without code = %d %s", rec.Code, rec.Body.String())
	}
	var need map[string]any
	decodeJSONBody(t, rec, &need)
	if need["totp_required"] != true {
		t.Fatalf("login without code body = %s", rec.Body.String())
	}
	if rec := loginUser(t, p.srv, "admin@example.com", "password123", "000000"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("login with wrong code = %d", rec.Code)
	}
	rec = loginUser(t, p.srv, "admin@example.com", "password123", code)
	if rec.Code != http.StatusOK {
		t.Fatalf("login with code = %d %s", rec.Code, rec.Body.String())
	}
	// Disable requires the password.
	if rec := doRequest(t, p.srv, http.MethodPost, "/api/auth/2fa/disable", `{"password":"wrong"}`, h); rec.Code != http.StatusUnauthorized {
		t.Fatalf("disable wrong password = %d", rec.Code)
	}
	if rec := doRequest(t, p.srv, http.MethodPost, "/api/auth/2fa/disable", `{"password":"password123"}`, h); rec.Code != http.StatusOK {
		t.Fatalf("disable = %d %s", rec.Code, rec.Body.String())
	}
	if rec := loginUser(t, p.srv, "admin@example.com", "password123", ""); rec.Code != http.StatusOK {
		t.Fatalf("login after disable = %d %s", rec.Code, rec.Body.String())
	}
}

func TestEmailVerificationAndPasswordReset(t *testing.T) {
	m := &fakeMailer{}
	p := newTestPlatform(t, func(o *HTTPServerOptions) {
		o.Mailer = m
		o.AllowRegistration = true
	})
	rec := registerUser(t, p.srv, "alice@example.com", "password123")
	if rec.Code != http.StatusCreated {
		t.Fatalf("register = %d %s", rec.Code, rec.Body.String())
	}
	var reg map[string]any
	decodeJSONBody(t, rec, &reg)
	if reg["verification_required"] != true {
		t.Fatalf("register body = %s", rec.Body.String())
	}
	if rec := loginUser(t, p.srv, "alice@example.com", "password123", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("unverified login = %d %s", rec.Code, rec.Body.String())
	}
	to, body := m.last(t)
	if to != "alice@example.com" {
		t.Fatalf("mail to = %q", to)
	}
	verifyToken := extractToken(t, body)
	if rec := doRequest(t, p.srv, http.MethodPost, "/api/auth/verify-email", `{"token":"bad"}`, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad verify token = %d", rec.Code)
	}
	if rec := doRequest(t, p.srv, http.MethodPost, "/api/auth/verify-email", `{"token":"`+verifyToken+`"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("verify email = %d %s", rec.Code, rec.Body.String())
	}
	rec = loginUser(t, p.srv, "alice@example.com", "password123", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("login after verify = %d %s", rec.Code, rec.Body.String())
	}
	sess := cookieHeader(sessionCookie(t, rec))

	before := m.count()
	if rec := doRequest(t, p.srv, http.MethodPost, "/api/auth/forgot-password", `{"email":"alice@example.com"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("forgot = %d %s", rec.Code, rec.Body.String())
	}
	if m.count() != before+1 {
		t.Fatalf("forgot mail count = %d", m.count()-before)
	}
	_, body = m.last(t)
	resetToken := extractToken(t, body)
	if rec := doRequest(t, p.srv, http.MethodPost, "/api/auth/reset-password",
		`{"token":"`+resetToken+`","password":"short"}`, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("weak password reset = %d", rec.Code)
	}
	if rec := doRequest(t, p.srv, http.MethodPost, "/api/auth/reset-password",
		`{"token":"`+resetToken+`","password":"resetpassword789"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("reset password = %d %s", rec.Code, rec.Body.String())
	}
	// Reusing the token fails and existing sessions are revoked.
	if rec := doRequest(t, p.srv, http.MethodPost, "/api/auth/reset-password",
		`{"token":"`+resetToken+`","password":"anotherpass123"}`, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("reused token = %d", rec.Code)
	}
	me := doRequest(t, p.srv, http.MethodGet, "/api/auth/me", "", sess)
	var meResp map[string]any
	decodeJSONBody(t, me, &meResp)
	if meResp["authenticated"] == true {
		t.Fatal("session survived password reset")
	}
	if rec := loginUser(t, p.srv, "alice@example.com", "password123", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("old password login = %d", rec.Code)
	}
	if rec := loginUser(t, p.srv, "alice@example.com", "resetpassword789", ""); rec.Code != http.StatusOK {
		t.Fatalf("new password login = %d %s", rec.Code, rec.Body.String())
	}
}

func TestTeamInvitesOrdersAndPricing(t *testing.T) {
	m := &fakeMailer{}
	p := newTestPlatform(t, func(o *HTTPServerOptions) {
		o.AllowRegistration = true
		o.DefaultPlan = "free"
		o.Plans = []config.PlanConfig{
			{ID: "free", Name: "Free", MonthlyTokens: 1000, MaxSeats: 2},
			{ID: "pro", Name: "Pro", PriceCents: 9900, MonthlyTokens: 50000, MaxSeats: 5},
		}
		o.Pricing = map[string]store.Price{"gpt-fake": {PromptPerMillion: 1, CompletionPerMillion: 2}}
	})
	adminH := cookieHeader(registerFirstAdmin(t, p))
	// Enable the mailer after the admin account exists so the admin still
	// got an immediate session.
	p.srv.opts.Mailer = m

	// Admin creates a team on the free plan.
	if rec := doRequest(t, p.srv, http.MethodPost, "/api/team", `{"name":"Acme","plan":"free"}`, adminH); rec.Code != http.StatusCreated {
		t.Fatalf("create team = %d %s", rec.Code, rec.Body.String())
	}
	// Create bob (verified, via admin endpoint) and log him in.
	rec := doRequest(t, p.srv, http.MethodPost, "/api/admin/users",
		`{"email":"bob@example.com","password":"bobpassword1","name":"Bob"}`, adminH)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create bob = %d %s", rec.Code, rec.Body.String())
	}
	bobLogin := loginUser(t, p.srv, "bob@example.com", "bobpassword1", "")
	if bobLogin.Code != http.StatusOK {
		t.Fatalf("bob login = %d %s", bobLogin.Code, bobLogin.Body.String())
	}
	bobH := cookieHeader(sessionCookie(t, bobLogin))

	// Admin invites bob; token is emailed and returned inline.
	rec = doRequest(t, p.srv, http.MethodPost, "/api/team/invites", `{"email":"bob@example.com","role":"member"}`, adminH)
	if rec.Code != http.StatusCreated {
		t.Fatalf("invite = %d %s", rec.Code, rec.Body.String())
	}
	var inv struct {
		InviteURL string `json:"invite_url"`
		EmailSent bool   `json:"email_sent"`
	}
	decodeJSONBody(t, rec, &inv)
	if inv.InviteURL == "" || !inv.EmailSent {
		t.Fatalf("invite response = %s", rec.Body.String())
	}
	token := extractToken(t, inv.InviteURL)

	// Another user cannot accept bob's invite.
	rec = doRequest(t, p.srv, http.MethodPost, "/api/team/invites/accept", `{"token":"`+token+`"}`, adminH)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("wrong user accept = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, p.srv, http.MethodPost, "/api/team/invites/accept", `{"token":"`+token+`"}`, bobH)
	if rec.Code != http.StatusOK {
		t.Fatalf("accept = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, p.srv, http.MethodGet, "/api/team", "", bobH)
	var teamResp struct {
		Team    *store.Team        `json:"team"`
		Members []store.TeamMember `json:"members"`
	}
	decodeJSONBody(t, rec, &teamResp)
	if teamResp.Team == nil || len(teamResp.Members) != 2 {
		t.Fatalf("team after accept = %s", rec.Body.String())
	}
	// Seat limit (2 on free) blocks a further invite.
	if rec := doRequest(t, p.srv, http.MethodPost, "/api/team/invites", `{"email":"carol@example.com"}`, adminH); rec.Code != http.StatusConflict {
		t.Fatalf("seat limit invite = %d %s", rec.Code, rec.Body.String())
	}

	// Bob orders the Pro plan; only an admin can confirm payment.
	rec = doRequest(t, p.srv, http.MethodPost, "/api/billing/orders", `{"plan":"pro"}`, bobH)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create order = %d %s", rec.Code, rec.Body.String())
	}
	var orderResp struct {
		Order struct {
			ID     int64  `json:"id"`
			Status string `json:"status"`
		} `json:"order"`
	}
	decodeJSONBody(t, rec, &orderResp)
	if orderResp.Order.Status != "pending" {
		t.Fatalf("order = %s", rec.Body.String())
	}
	path := "/api/billing/orders/" + strconv.FormatInt(orderResp.Order.ID, 10) + "/confirm"
	if rec := doRequest(t, p.srv, http.MethodPost, path, "", bobH); rec.Code != http.StatusForbidden {
		t.Fatalf("self confirm = %d", rec.Code)
	}
	if rec := doRequest(t, p.srv, http.MethodPost, path, "", adminH); rec.Code != http.StatusOK {
		t.Fatalf("admin confirm = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, p.srv, http.MethodGet, "/api/billing/subscription", "", bobH)
	var sub struct {
		Plan string `json:"plan"`
	}
	decodeJSONBody(t, rec, &sub)
	if sub.Plan != "pro" {
		t.Fatalf("subscription = %s", rec.Body.String())
	}
	// Confirming twice conflicts.
	if rec := doRequest(t, p.srv, http.MethodPost, path, "", adminH); rec.Code != http.StatusConflict {
		t.Fatalf("double confirm = %d", rec.Code)
	}

	// Pricing overrides: admin only.
	rec = doRequest(t, p.srv, http.MethodPut, "/api/pricing/gpt-fake", `{"prompt_per_million":3,"completion_per_million":4}`, adminH)
	if rec.Code != http.StatusOK {
		t.Fatalf("pricing put = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, p.srv, http.MethodPut, "/api/pricing/gpt-fake", `{"prompt_per_million":9}`, bobH); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin pricing put = %d", rec.Code)
	}
	if price := p.srv.priceFor(context.Background(), "gpt-fake"); price.PromptPerMillion != 3 || price.CompletionPerMillion != 4 {
		t.Fatalf("effective price = %+v", price)
	}
	rec = doRequest(t, p.srv, http.MethodGet, "/api/pricing", "", bobH)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"overrides"`) || !strings.Contains(rec.Body.String(), `"gpt-fake"`) {
		t.Fatalf("pricing get = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, p.srv, http.MethodDelete, "/api/pricing/gpt-fake", "", adminH); rec.Code != http.StatusOK {
		t.Fatalf("pricing delete = %d %s", rec.Code, rec.Body.String())
	}
}
