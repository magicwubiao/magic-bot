package gateway

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/magicwubiao/magic-bot/internal/auth"
	"github.com/magicwubiao/magic-bot/internal/config"
	"github.com/magicwubiao/magic-bot/internal/notify"
	"github.com/magicwubiao/magic-bot/internal/schedule"
)

// newSecurityPlatform builds a platform with notifications and a scheduler so
// the console-facing endpoints behave like production.
func newSecurityPlatform(t *testing.T, mutate func(*HTTPServerOptions)) *testPlatform {
	t.Helper()
	hub := notify.NewHub(discardLogger())
	sched, err := schedule.New(filepath.Join(t.TempDir(), "reminders.json"), discardLogger())
	if err != nil {
		t.Fatalf("scheduler: %v", err)
	}
	return newTestPlatform(t, func(o *HTTPServerOptions) {
		o.Notifications = hub
		o.Scheduler = sched
		if mutate != nil {
			mutate(o)
		}
	})
}

// registerSecondUser inserts a normal user and returns its session cookie.
func registerSecondUser(t *testing.T, p *testPlatform, email string) (*http.Cookie, int64) {
	t.Helper()
	hash, err := auth.HashPassword("password123")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	u, err := p.db.CreateUser(t.Context(), email, "Bob", hash, "user")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	rec := doRequest(t, p.srv, http.MethodPost, "/api/auth/login",
		`{"email":"`+email+`","password":"password123"}`, map[string]string{"Content-Type": "application/json"})
	if rec.Code != http.StatusOK {
		t.Fatalf("login = %d %s", rec.Code, rec.Body.String())
	}
	return sessionCookie(t, rec), u.ID
}

func TestSecurityRegressionAuthGatesConsoleEndpoints(t *testing.T) {
	p := newSecurityPlatform(t, nil)
	// Bootstrap an admin so the first-run anonymous operator principal is no
	// longer handed out to unauthenticated requests.
	registerFirstAdmin(t, p)
	cases := []struct{ method, path string }{
		{http.MethodGet, "/api/notifications"},
		{http.MethodGet, "/api/notifications/stream"},
		{http.MethodPost, "/api/notifications/read"},
		{http.MethodGet, "/api/reminders"},
		{http.MethodPost, "/api/reminders"},
		{http.MethodDelete, "/api/reminders/abc"},
		{http.MethodGet, "/api/billing/invoices"},
		{http.MethodGet, "/api/billing/invoices/1"},
	}
	for _, tc := range cases {
		rec := doRequest(t, p.srv, tc.method, tc.path, "", nil)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without credentials = %d, want 401 (%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestSecurityRegressionCSRFOnConsoleMutations(t *testing.T) {
	p := newSecurityPlatform(t, nil)
	cookie := registerFirstAdmin(t, p)

	// Cross-origin browser request with a valid session cookie must be rejected.
	rec := doRequest(t, p.srv, http.MethodPost, "/api/reminders", `{"text":"ping","when":"1h"}`,
		map[string]string{"Cookie": "mb_session=" + cookie.Value, "Origin": "https://evil.example"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin POST /api/reminders = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, p.srv, http.MethodPost, "/api/notifications/read", `{}`,
		map[string]string{"Cookie": "mb_session=" + cookie.Value, "Origin": "https://evil.example"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin POST /api/notifications/read = %d %s", rec.Code, rec.Body.String())
	}
	// Same-origin requests pass the CSRF gate.
	rec = doRequest(t, p.srv, http.MethodPost, "/api/reminders", `{"text":"ping","when":"1h"}`,
		map[string]string{"Cookie": "mb_session=" + cookie.Value, "Origin": "http://example.com"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("same-origin POST /api/reminders = %d %s", rec.Code, rec.Body.String())
	}
}

func TestSecurityRegressionNotificationIsolation(t *testing.T) {
	hub := notify.NewHub(discardLogger())
	p := newSecurityPlatform(t, func(o *HTTPServerOptions) { o.Notifications = hub })
	adminCookie := registerFirstAdmin(t, p)
	_ = adminCookie
	bobCookie, bobID := registerSecondUser(t, p, "bob@example.com")

	// A notification addressed to another user must not leak.
	hub.Publish("u1", notify.Notification{Kind: "reminder", Title: "admin only", Body: "secret"})
	rec := doRequest(t, p.srv, http.MethodGet, "/api/notifications", "", cookieHeader(bobCookie))
	if rec.Code != http.StatusOK {
		t.Fatalf("bob notifications = %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Notifications []notify.Notification `json:"notifications"`
		Unread        int                   `json:"unread"`
	}
	decodeJSONBody(t, rec, &resp)
	if len(resp.Notifications) != 0 || resp.Unread != 0 {
		t.Fatalf("bob saw foreign notifications: %+v", resp)
	}

	// A notification addressed to bob is visible only to bob.
	hub.Publish("u"+strconv.FormatInt(bobID, 10), notify.Notification{Kind: "reminder", Title: "for bob"})
	rec = doRequest(t, p.srv, http.MethodGet, "/api/notifications", "", cookieHeader(bobCookie))
	decodeJSONBody(t, rec, &resp)
	if len(resp.Notifications) != 1 || resp.Notifications[0].Title != "for bob" || resp.Unread != 1 {
		t.Fatalf("bob notifications = %+v", resp)
	}
	rec = doRequest(t, p.srv, http.MethodGet, "/api/notifications", "", cookieHeader(adminCookie))
	decodeJSONBody(t, rec, &resp)
	for _, n := range resp.Notifications {
		if n.Title == "for bob" {
			t.Fatalf("admin saw bob's notification: %+v", resp)
		}
	}
}

func TestSecurityRegressionReminderOwnership(t *testing.T) {
	p := newSecurityPlatform(t, nil)
	adminCookie := registerFirstAdmin(t, p)
	bobCookie, _ := registerSecondUser(t, p, "bob@example.com")

	rec := doRequest(t, p.srv, http.MethodPost, "/api/reminders", `{"text":"admin ping","when":"1h"}`,
		map[string]string{"Cookie": sessionCookieName + "=" + adminCookie.Value})
	if rec.Code != http.StatusCreated {
		t.Fatalf("admin create reminder = %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Reminder schedule.Job `json:"reminder"`
	}
	decodeJSONBody(t, rec, &created)
	if created.Reminder.ID == "" {
		t.Fatal("created reminder has no id")
	}

	// Bob cannot list or cancel the admin's reminder.
	rec = doRequest(t, p.srv, http.MethodGet, "/api/reminders", "", cookieHeader(bobCookie))
	var list struct {
		Reminders []schedule.Job `json:"reminders"`
	}
	decodeJSONBody(t, rec, &list)
	if len(list.Reminders) != 0 {
		t.Fatalf("bob listed foreign reminders: %+v", list.Reminders)
	}
	rec = doRequest(t, p.srv, http.MethodDelete, "/api/reminders/"+created.Reminder.ID, "", cookieHeader(bobCookie))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("bob cancel admin reminder = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, p.srv, http.MethodDelete, "/api/reminders/"+created.Reminder.ID, "", cookieHeader(adminCookie))
	if rec.Code != http.StatusOK {
		t.Fatalf("admin cancel own reminder = %d %s", rec.Code, rec.Body.String())
	}
}

func TestSecurityRegressionSCIMFilterInjection(t *testing.T) {
	p := newTestPlatform(t, func(o *HTTPServerOptions) {
		o.SCIM = config.SCIMConfig{Enabled: true, Token: "scim-secret"}
	})
	hdr := map[string]string{"Authorization": "Bearer scim-secret"}
	for _, email := range []string{"alice@example.com", "bob@example.com"} {
		rec := doRequest(t, p.srv, http.MethodPost, "/scim/v2/Users", `{"userName":"`+email+`"}`, hdr)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create %s = %d %s", email, rec.Code, rec.Body.String())
		}
	}
	// Injected filter tails must not widen the result set.
	for _, filter := range []string{
		`userName eq "alice@example.com" OR 1=1`,
		`userName eq "alice@example.com" or userName pr`,
		`userName eq "*"`,
	} {
		rec := doRequest(t, p.srv, http.MethodGet, "/scim/v2/Users?filter="+url.QueryEscape(filter), "", hdr)
		if rec.Code != http.StatusOK {
			t.Fatalf("filter %q = %d %s", filter, rec.Code, rec.Body.String())
		}
		var list struct {
			TotalResults int `json:"totalResults"`
		}
		decodeJSONBody(t, rec, &list)
		if list.TotalResults > 1 {
			t.Fatalf("filter %q leaked %d users", filter, list.TotalResults)
		}
	}
}

func TestSecurityRegressionSAMLUnsignedAndWrongIssuerRejected(t *testing.T) {
	f := newSAMLFixture(t)
	p := newTestPlatform(t, func(o *HTTPServerOptions) {
		o.SAML = samlOpts(f, nil).SAML
	})
	registerFirstAdmin(t, p)
	now := time.Now().UTC()

	unsigned := `<samlp:Response xmlns:samlp="urn:oasis:names:tc:SAML:2.0:protocol" xmlns:saml="urn:oasis:names:tc:SAML:2.0:assertion" ID="_r1" Version="2.0" IssueInstant="` + now.Format(time.RFC3339) + `">` +
		`<saml:Issuer>https://idp.example.com</saml:Issuer>` +
		`<samlp:Status><samlp:StatusCode Value="urn:oasis:names:tc:SAML:2.0:status:Success"/></samlp:Status>` +
		`<saml:Assertion ID="_a1" Version="2.0" IssueInstant="` + now.Format(time.RFC3339) + `">` +
		`<saml:Issuer>https://idp.example.com</saml:Issuer>` +
		`<saml:Subject><saml:NameID>mallory@example.com</saml:NameID></saml:Subject>` +
		`<saml:Conditions NotBefore="` + now.Add(-time.Minute).Format(time.RFC3339) + `" NotOnOrAfter="` + now.Add(time.Minute).Format(time.RFC3339) + `"><saml:AudienceRestriction><saml:Audience>http://example.com/api/auth/saml/metadata</saml:Audience></saml:AudienceRestriction></saml:Conditions>` +
		`</saml:Assertion></samlp:Response>`

	relay, cookie, _ := samlStart(t, p.srv)
	post := func(raw string) *httptestResponse {
		rec := doRequest(t, p.srv, http.MethodPost, "/api/auth/saml/acs",
			url.Values{"RelayState": {relay}, "SAMLResponse": {base64.StdEncoding.EncodeToString([]byte(raw))}}.Encode(),
			map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Cookie": "mb_saml_state=" + cookie})
		return &httptestResponse{code: rec.Code, body: rec.Body.String()}
	}
	// Unsigned assertion is rejected.
	if res := post(unsigned); res.code != http.StatusBadRequest {
		t.Fatalf("unsigned assertion = %d %s", res.code, res.body)
	}

	// Signed assertion from a different issuer is rejected.
	relay2, cookie2, _ := samlStart(t, p.srv)
	badIssuer := f.signedResponse(t, "eve-sub", "eve@example.com", "Eve", "https://evil-idp.example.com",
		"http://example.com/api/auth/saml/metadata", now.Add(-time.Minute), now.Add(time.Minute))
	rec := doRequest(t, p.srv, http.MethodPost, "/api/auth/saml/acs",
		url.Values{"RelayState": {relay2}, "SAMLResponse": {base64.StdEncoding.EncodeToString(badIssuer)}}.Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Cookie": "mb_saml_state=" + cookie2})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "SAML authentication failed") {
		t.Fatalf("wrong issuer = %d %s", rec.Code, rec.Body.String())
	}
}

type httptestResponse struct {
	code int
	body string
}
