package gateway

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/magicwubiao/magic-bot/internal/approval"
)

func registerTestUser(t *testing.T, en *grokEnv, email string) (map[string]string, int64) {
	t.Helper()
	rec := doRequest(t, en.srv, http.MethodPost, "/api/auth/register",
		`{"email":"`+email+`","password":"password123","name":"`+email+`"}`, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("register %s = %d %s", email, rec.Code, rec.Body.String())
	}
	u, err := en.db.UserByEmail(context.Background(), email)
	if err != nil {
		t.Fatal(err)
	}
	return cookieHeader(sessionCookie(t, rec)), u.ID
}

func askApprovalAsync(t *testing.T, en *grokEnv, req approval.Request) string {
	t.Helper()
	ch := make(chan approval.Request, 1)
	en.approvals.SetNotify(func(_ context.Context, r approval.Request) { ch <- r })
	go func() {
		_, _ = en.approvals.Ask(context.Background(), req)
	}()
	return (<-ch).ID
}

func TestApprovalOwnershipIsolation(t *testing.T) {
	en := newGrokEnv(t, nil)
	admin := en.admin(t)
	bob, bobID := registerTestUser(t, en, "bob@example.com")
	carol, _ := registerTestUser(t, en, "carol@example.com")

	// A non-account platform approval (e.g. Telegram) must not be visible to
	// or resolvable by regular web accounts.
	platformID := askApprovalAsync(t, en, approval.Request{
		Platform: "telegram", Requester: "telegram:999",
		Bot: "assistant", Tool: "shell_exec",
	})
	if rec := doRequest(t, en.srv, http.MethodGet, "/api/approvals", "", bob); strings.Contains(rec.Body.String(), platformID) {
		t.Fatalf("bob listed platform approval: %s", rec.Body.String())
	}
	if rec := doRequest(t, en.srv, http.MethodGet, "/api/approvals/"+platformID, "", bob); rec.Code != http.StatusForbidden {
		t.Fatalf("bob read platform approval = %d", rec.Code)
	}
	if rec := doRequest(t, en.srv, http.MethodPost, "/api/approvals/"+platformID+"/resolve", `{"approve":true}`, bob); rec.Code != http.StatusForbidden {
		t.Fatalf("bob resolved platform approval = %d", rec.Code)
	}
	if rec := doRequest(t, en.srv, http.MethodPost, "/api/approvals/"+platformID+"/resolve", `{"approve":true}`, admin); rec.Code != http.StatusOK {
		t.Fatalf("admin resolve = %d %s", rec.Code, rec.Body.String())
	}

	// A local account's approval is visible to and resolvable by its owner
	// only (not other accounts).
	ownID := askApprovalAsync(t, en, approval.Request{
		UserID: bobID, Requester: fmt.Sprintf("user:%d", bobID),
		Platform: "http", Bot: "assistant", Tool: "shell_exec",
	})
	if rec := doRequest(t, en.srv, http.MethodGet, "/api/approvals", "", carol); strings.Contains(rec.Body.String(), ownID) {
		t.Fatalf("carol listed bob's approval: %s", rec.Body.String())
	}
	if rec := doRequest(t, en.srv, http.MethodPost, "/api/approvals/"+ownID+"/resolve", `{"approve":true}`, carol); rec.Code != http.StatusForbidden {
		t.Fatalf("carol resolved bob's approval = %d", rec.Code)
	}
	if rec := doRequest(t, en.srv, http.MethodGet, "/api/approvals", "", bob); !strings.Contains(rec.Body.String(), ownID) {
		t.Fatalf("bob cannot list own approval: %s", rec.Body.String())
	}
	if rec := doRequest(t, en.srv, http.MethodPost, "/api/approvals/"+ownID+"/resolve", `{"approve":true}`, bob); rec.Code != http.StatusOK {
		t.Fatalf("bob resolve own = %d %s", rec.Code, rec.Body.String())
	}
}

func TestBillingTeamRoutineEventScopes(t *testing.T) {
	en := newGrokEnv(t, nil)
	_ = en.admin(t) // first account is the admin; subsequent ones are regular users
	bob, _ := registerTestUser(t, en, "bob2@example.com")
	carol, _ := registerTestUser(t, en, "carol2@example.com")

	// Regular users cannot assign themselves a paid plan directly.
	if rec := doRequest(t, en.srv, http.MethodPost, "/api/billing/subscription", `{"plan":"pro"}`, bob); rec.Code != http.StatusForbidden {
		t.Fatalf("bob self-upgrade = %d %s", rec.Code, rec.Body.String())
	}
	// Team creation defaults to the free plan and initializes the token pool.
	rec := doRequest(t, en.srv, http.MethodPost, "/api/team", `{"name":"Acme"}`, bob)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"token_quota":1000`) {
		t.Fatalf("create team = %d %s", rec.Code, rec.Body.String())
	}
	// Non-admins cannot push routine output into external chat channels.
	if rec := doRequest(t, en.srv, http.MethodPost, "/api/routines",
		`{"name":"push","prompt":"x","cron":"0 9 * * *","platform":"telegram","channel_id":"123"}`, bob); rec.Code != http.StatusForbidden {
		t.Fatalf("bob channel routine = %d %s", rec.Code, rec.Body.String())
	}
	// Events only trigger the caller's own routines.
	rec = doRequest(t, en.srv, http.MethodPost, "/api/routines",
		`{"name":"mine","prompt":"x","event":"bob.event"}`, bob)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create event routine = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, en.srv, http.MethodPost, "/api/events/bob.event", `{}`, carol); !strings.Contains(rec.Body.String(), `"matched":0`) {
		t.Fatalf("carol emitted bob.event = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, en.srv, http.MethodPost, "/api/events/bob.event", `{}`, bob); !strings.Contains(rec.Body.String(), `"matched":1`) {
		t.Fatalf("bob emitted bob.event = %d %s", rec.Code, rec.Body.String())
	}
}
