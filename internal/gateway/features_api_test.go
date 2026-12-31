package gateway

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/magicwubiao/magic-bot/internal/notify"
	"github.com/magicwubiao/magic-bot/internal/session"
	"github.com/magicwubiao/magic-bot/internal/store"
	"github.com/magicwubiao/magic-bot/internal/workspace"
)

// jsonHdr returns a copy of hdr with a JSON content type.
func jsonHdr(hdr map[string]string) map[string]string {
	out := make(map[string]string, len(hdr)+1)
	for k, v := range hdr {
		out[k] = v
	}
	out["Content-Type"] = "application/json"
	return out
}

func testUserID(t *testing.T, srv *HTTPServer, hdr map[string]string) int64 {
	t.Helper()
	rec := doRequest(t, srv, http.MethodGet, "/api/auth/me", "", hdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("me = %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		User struct {
			ID int64 `json:"id"`
		} `json:"user"`
	}
	decodeJSONBody(t, rec, &out)
	if out.User.ID == 0 {
		t.Fatalf("me returned no user id: %s", rec.Body.String())
	}
	return out.User.ID
}

// --- Group chat -------------------------------------------------------------

type groupTestHandler struct {
	*crudHandler
	mu      sync.Mutex
	history map[string][]SessionMessage
	scopes  []string
}

func (h *groupTestHandler) GroupReply(ctx context.Context, groupID string, bots []string, text string) (string, error) {
	return h.GroupReplyStream(ctx, "anon", groupID, bots, text, nil)
}

func (h *groupTestHandler) GroupReplyStream(_ context.Context, scope, groupID string, _ []string, text string, onDelta func(string)) (string, error) {
	h.mu.Lock()
	if h.history == nil {
		h.history = map[string][]SessionMessage{}
	}
	key := scope + "|" + groupID
	h.scopes = append(h.scopes, key)
	if onDelta != nil {
		onDelta("**shared**\n")
		onDelta("reply:")
	}
	reply := "**shared**\nreply: " + text
	h.history[key] = append(h.history[key],
		SessionMessage{Role: "user", Content: text, Time: time.Now()},
		SessionMessage{Role: "assistant", Content: reply, Time: time.Now()},
	)
	h.mu.Unlock()
	return reply, nil
}

func (h *groupTestHandler) GroupHistory(scope, groupID string) ([]SessionMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	msgs := h.history[scope+"|"+groupID]
	out := make([]SessionMessage, len(msgs))
	copy(out, msgs)
	return out, nil
}

func (h *groupTestHandler) ResetGroup(_ context.Context, scope, groupID string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.history, scope+"|"+groupID)
	return nil
}

func TestGroupChatIsolationHistoryAndStream(t *testing.T) {
	srv, db, crud, _ := newCRUDEnv(t)
	gh := &groupTestHandler{crudHandler: crud}
	srv.handler = gh

	admin := jsonHdr(adminHeaders(t, srv, db))
	uid1 := testUserID(t, srv, admin)

	rec := registerUser(t, srv, "bob@example.com", "password123")
	if rec.Code != http.StatusCreated {
		t.Fatalf("register bob = %d %s", rec.Code, rec.Body.String())
	}
	bob := jsonHdr(cookieHeader(sessionCookie(t, rec)))
	uid2 := testUserID(t, srv, bob)

	// User 1 starts a group conversation.
	rec = doRequest(t, srv, http.MethodPost, "/api/group/chat", `{"group_id":"g1","bots":["shared"],"message":"secret one"}`, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("group chat = %d %s", rec.Code, rec.Body.String())
	}
	var chatResp struct {
		Reply string `json:"reply"`
	}
	decodeJSONBody(t, rec, &chatResp)
	if !strings.Contains(chatResp.Reply, "secret one") {
		t.Fatalf("reply = %q", chatResp.Reply)
	}

	// User 2 cannot see user 1's transcript for the same group id.
	rec = doRequest(t, srv, http.MethodGet, "/api/group/g1", "", bob)
	if rec.Code != http.StatusOK {
		t.Fatalf("bob history = %d %s", rec.Code, rec.Body.String())
	}
	var hist struct {
		GroupID  string           `json:"group_id"`
		Messages []SessionMessage `json:"messages"`
	}
	decodeJSONBody(t, rec, &hist)
	if len(hist.Messages) != 0 || hist.GroupID != "g1" {
		t.Fatalf("bob history leaked: %+v", hist)
	}

	// User 2 posts to the same group id; histories stay separate.
	rec = doRequest(t, srv, http.MethodPost, "/api/group/chat", `{"group_id":"g1","bots":["shared"],"message":"from two"}`, bob)
	if rec.Code != http.StatusOK {
		t.Fatalf("bob chat = %d %s", rec.Code, rec.Body.String())
	}

	rec = doRequest(t, srv, http.MethodGet, "/api/group/g1", "", admin)
	decodeJSONBody(t, rec, &hist)
	if len(hist.Messages) != 2 || hist.Messages[0].Content != "secret one" || !strings.Contains(hist.Messages[1].Content, "secret one") {
		t.Fatalf("admin history = %+v", hist.Messages)
	}
	for _, m := range hist.Messages {
		if strings.Contains(m.Content, "from two") {
			t.Fatalf("admin history contains bob's message: %+v", hist.Messages)
		}
	}

	rec = doRequest(t, srv, http.MethodGet, "/api/group/g1", "", bob)
	decodeJSONBody(t, rec, &hist)
	if len(hist.Messages) != 2 || hist.Messages[0].Content != "from two" {
		t.Fatalf("bob history = %+v", hist.Messages)
	}
	for _, m := range hist.Messages {
		if strings.Contains(m.Content, "secret one") {
			t.Fatalf("bob history contains admin's message: %+v", hist.Messages)
		}
	}

	// Scopes passed to the handler are per-account.
	wantScope1 := fmt.Sprintf("u%d|g1", uid1)
	wantScope2 := fmt.Sprintf("u%d|g1", uid2)
	gh.mu.Lock()
	scopes := append([]string(nil), gh.scopes...)
	gh.mu.Unlock()
	joined := strings.Join(scopes, ",")
	if !strings.Contains(joined, wantScope1) || !strings.Contains(joined, wantScope2) {
		t.Fatalf("scopes = %v, want %s and %s", scopes, wantScope1, wantScope2)
	}

	// Clearing user 1's group leaves user 2's transcript untouched.
	rec = doRequest(t, srv, http.MethodDelete, "/api/group/g1", "", admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("reset group = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, srv, http.MethodGet, "/api/group/g1", "", admin)
	decodeJSONBody(t, rec, &hist)
	if len(hist.Messages) != 0 {
		t.Fatalf("admin history after reset = %+v", hist.Messages)
	}
	rec = doRequest(t, srv, http.MethodGet, "/api/group/g1", "", bob)
	decodeJSONBody(t, rec, &hist)
	if len(hist.Messages) != 2 {
		t.Fatalf("bob history after admin reset = %+v", hist.Messages)
	}

	// Streaming endpoint emits deltas and a done event.
	rec = doRequest(t, srv, http.MethodPost, "/api/group/chat/stream", `{"group_id":"g2","bots":["shared"],"message":"streamed"}`, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("group stream = %d %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Errorf("stream content type = %q", ct)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"delta":"**shared**\n"`) || !strings.Contains(body, `"done":true`) || !strings.Contains(body, "streamed") {
		t.Fatalf("stream body = %s", body)
	}

	// Empty messages are rejected.
	rec = doRequest(t, srv, http.MethodPost, "/api/group/chat", `{"group_id":"g1","message":"  "}`, admin)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty group message = %d %s", rec.Code, rec.Body.String())
	}
}

// --- Sessions ---------------------------------------------------------------

type sessionAPIHandler struct {
	*streamHandlerStub
	mu       sync.Mutex
	sessions []SessionSummary
}

func (h *sessionAPIHandler) filterLocked(prefix, query string) []SessionSummary {
	out := make([]SessionSummary, 0, len(h.sessions))
	for _, sm := range h.sessions {
		if prefix != "" && !strings.HasPrefix(sm.ID, prefix) {
			continue
		}
		if query != "" &&
			!strings.Contains(strings.ToLower(sm.Title), query) &&
			!strings.Contains(strings.ToLower(sm.ID), query) {
			continue
		}
		out = append(out, sm)
	}
	return out
}

func pageSummaries(all []SessionSummary, limit, offset int) []SessionSummary {
	if offset < 0 {
		offset = 0
	}
	if offset > len(all) {
		offset = len(all)
	}
	end := len(all)
	if limit > 0 && offset+limit < end {
		end = offset + limit
	}
	out := make([]SessionSummary, end-offset)
	copy(out, all[offset:end])
	return out
}

func (h *sessionAPIHandler) ListSessionsPage(_, prefix string, limit, offset int) ([]SessionSummary, int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	all := h.filterLocked(prefix, "")
	return pageSummaries(all, limit, offset), len(all), nil
}

func (h *sessionAPIHandler) SearchSessionsPage(_, prefix, query string, limit, offset int) ([]SessionSummary, int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	all := h.filterLocked(prefix, strings.ToLower(strings.TrimSpace(query)))
	return pageSummaries(all, limit, offset), len(all), nil
}

func (h *sessionAPIHandler) SetSessionTitle(_, id, title string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.sessions {
		if h.sessions[i].ID == id {
			h.sessions[i].Title = title
			return nil
		}
	}
	return session.ErrNotFound
}

func TestSessionRenameSearchAndPaginationAPI(t *testing.T) {
	h := &sessionAPIHandler{
		streamHandlerStub: &streamHandlerStub{reply: "ok"},
		sessions: []SessionSummary{
			{ID: "http:1", Title: "周报草稿", Messages: 2},
			{ID: "http:2", Title: "Travel Plan", Messages: 4},
			{ID: "http:3", Title: "季度总结", Messages: 6},
		},
	}
	srv := NewHTTPServer(h, HTTPServerOptions{Logger: discardLogger()})
	jsonHeaders := map[string]string{"Content-Type": "application/json"}

	// Search matches non-ASCII and is case-insensitive for ASCII.
	for _, tc := range []struct {
		query string
		want  string
	}{
		{"周报", "http:1"},
		{"travel", "http:2"},
		{"季度", "http:3"},
	} {
		rec := doRequest(t, srv, http.MethodGet, "/api/sessions?q="+tc.query, "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("search %q = %d %s", tc.query, rec.Code, rec.Body.String())
		}
		var page struct {
			Sessions []SessionSummary `json:"sessions"`
			Total    int              `json:"total"`
		}
		decodeJSONBody(t, rec, &page)
		if page.Total != 1 || len(page.Sessions) != 1 || page.Sessions[0].ID != tc.want {
			t.Errorf("search %q = %+v", tc.query, page)
		}
	}

	// Pagination through ListSessionsPage.
	rec := doRequest(t, srv, http.MethodGet, "/api/sessions?limit=2&offset=1", "", nil)
	var page struct {
		Sessions []SessionSummary `json:"sessions"`
		Total    int              `json:"total"`
		Limit    int              `json:"limit"`
		Offset   int              `json:"offset"`
	}
	decodeJSONBody(t, rec, &page)
	if page.Total != 3 || page.Limit != 2 || page.Offset != 1 || len(page.Sessions) != 2 || page.Sessions[0].ID != "http:2" {
		t.Fatalf("page = %+v", page)
	}

	// Rename a session, then find it by the new title.
	rec = doRequest(t, srv, http.MethodPatch, "/api/sessions/http:1", `{"title":"年度计划"}`, jsonHeaders)
	if rec.Code != http.StatusOK {
		t.Fatalf("rename = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, srv, http.MethodGet, "/api/sessions?q=年度", "", nil)
	decodeJSONBody(t, rec, &page)
	if page.Total != 1 || page.Sessions[0].Title != "年度计划" {
		t.Fatalf("search after rename = %+v", page)
	}
	// The old derived title no longer matches.
	rec = doRequest(t, srv, http.MethodGet, "/api/sessions?q=周报", "", nil)
	decodeJSONBody(t, rec, &page)
	if page.Total != 0 {
		t.Fatalf("old title still matches: %+v", page)
	}

	// Unknown session -> 404; overly long title -> 400.
	if rec := doRequest(t, srv, http.MethodPatch, "/api/sessions/http:999", `{"title":"x"}`, jsonHeaders); rec.Code != http.StatusNotFound {
		t.Errorf("rename missing = %d %s", rec.Code, rec.Body.String())
	}
	longTitle := strings.Repeat("长", 121)
	if rec := doRequest(t, srv, http.MethodPatch, "/api/sessions/http:1", `{"title":"`+longTitle+`"}`, jsonHeaders); rec.Code != http.StatusBadRequest {
		t.Errorf("long title = %d %s", rec.Code, rec.Body.String())
	}

	// Delete still resets the conversation.
	if rec := doRequest(t, srv, http.MethodDelete, "/api/sessions/http:2", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	h.mu.Lock()
	resets := append([]string(nil), h.resets...)
	h.mu.Unlock()
	if len(resets) != 1 || resets[0] != "http:2" {
		t.Fatalf("resets = %v", resets)
	}
}

// --- Team -------------------------------------------------------------------

func TestTeamRenameRolesLeaveDisband(t *testing.T) {
	srv, db, _, _ := newCRUDEnv(t)
	admin := jsonHdr(adminHeaders(t, srv, db))
	uid1 := testUserID(t, srv, admin)

	rec := doRequest(t, srv, http.MethodPost, "/api/team", `{"name":"Alpha"}`, admin)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create team = %d %s", rec.Code, rec.Body.String())
	}
	var teamResp struct {
		Team store.Team `json:"team"`
	}
	decodeJSONBody(t, rec, &teamResp)
	if teamResp.Team.Name != "Alpha" || teamResp.Team.OwnerID != uid1 {
		t.Fatalf("team = %+v", teamResp.Team)
	}

	// Register a second account and add it to the team.
	rec = registerUser(t, srv, "bob@example.com", "password123")
	if rec.Code != http.StatusCreated {
		t.Fatalf("register bob = %d %s", rec.Code, rec.Body.String())
	}
	bob := jsonHdr(cookieHeader(sessionCookie(t, rec)))
	uid2 := testUserID(t, srv, bob)

	rec = doRequest(t, srv, http.MethodPost, "/api/team/members", `{"email":"bob@example.com","role":"member"}`, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("add member = %d %s", rec.Code, rec.Body.String())
	}

	// Rename the team.
	rec = doRequest(t, srv, http.MethodPatch, "/api/team", `{"name":"Beta"}`, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("rename team = %d %s", rec.Code, rec.Body.String())
	}
	decodeJSONBody(t, rec, &teamResp)
	if teamResp.Team.Name != "Beta" {
		t.Fatalf("renamed team = %+v", teamResp.Team)
	}

	// Change a member's role.
	rec = doRequest(t, srv, http.MethodPatch, "/api/team/members/"+itoa(uid2), `{"role":"admin"}`, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("change role = %d %s", rec.Code, rec.Body.String())
	}
	type teamView struct {
		Team    *store.Team        `json:"team"`
		Members []store.TeamMember `json:"members"`
	}
	var view teamView
	rec = doRequest(t, srv, http.MethodGet, "/api/team", "", admin)
	decodeJSONBody(t, rec, &view)
	if view.Team == nil || len(view.Members) != 2 {
		t.Fatalf("team view = %+v", view)
	}
	foundRole := ""
	for _, m := range view.Members {
		if m.UserID == uid2 {
			foundRole = m.Role
		}
	}
	if foundRole != "admin" {
		t.Fatalf("bob role = %q, members = %+v", foundRole, view.Members)
	}
	// Invalid role and owner modifications are rejected.
	if rec := doRequest(t, srv, http.MethodPatch, "/api/team/members/"+itoa(uid2), `{"role":"boss"}`, admin); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid role = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, srv, http.MethodPatch, "/api/team/members/"+itoa(uid1), `{"role":"admin"}`, admin); rec.Code != http.StatusConflict {
		t.Errorf("owner role change = %d %s", rec.Code, rec.Body.String())
	}

	// Non-owner leaves; the team survives.
	rec = doRequest(t, srv, http.MethodDelete, "/api/team", "", bob)
	if rec.Code != http.StatusOK {
		t.Fatalf("leave team = %d %s", rec.Code, rec.Body.String())
	}
	var leaveResp struct {
		OK        bool `json:"ok"`
		Disbanded bool `json:"disbanded"`
	}
	decodeJSONBody(t, rec, &leaveResp)
	if !leaveResp.OK || leaveResp.Disbanded {
		t.Fatalf("leave response = %+v", leaveResp)
	}
	rec = doRequest(t, srv, http.MethodGet, "/api/team", "", admin)
	decodeJSONBody(t, rec, &view)
	if view.Team == nil || len(view.Members) != 1 {
		t.Fatalf("team after leave = %+v", view)
	}

	// Owner disbands; the team and memberships are gone.
	rec = doRequest(t, srv, http.MethodDelete, "/api/team", "", admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("disband team = %d %s", rec.Code, rec.Body.String())
	}
	decodeJSONBody(t, rec, &leaveResp)
	if !leaveResp.OK || !leaveResp.Disbanded {
		t.Fatalf("disband response = %+v", leaveResp)
	}
	rec = doRequest(t, srv, http.MethodGet, "/api/team", "", admin)
	decodeJSONBody(t, rec, &view)
	if view.Team != nil || len(view.Members) != 0 {
		t.Fatalf("team after disband = %+v", view)
	}
	if rec := doRequest(t, srv, http.MethodDelete, "/api/team", "", admin); rec.Code != http.StatusNotFound {
		t.Errorf("disband without team = %d %s", rec.Code, rec.Body.String())
	}
}

// --- Workspace --------------------------------------------------------------

func TestWorkspaceMkdirRenameAPI(t *testing.T) {
	env := newMarketEnv(t)
	root := filepath.Join(t.TempDir(), "ws")
	ws, err := workspace.New(root, false, testLogger())
	if err != nil {
		t.Fatalf("workspace.New: %v", err)
	}
	env.h.bots = append(env.h.bots, BotInfo{Name: "helper"})
	env.wss["helper"] = ws
	hdr, _ := env.registerAdmin(t)
	hdr = jsonHdr(hdr)

	// Create a directory.
	rec := doRequest(t, env.srv, http.MethodPost, "/api/workspaces/helper/dirs", `{"path":"notes"}`, hdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("mkdir = %d %s", rec.Code, rec.Body.String())
	}
	if info, err := os.Stat(filepath.Join(root, "notes")); err != nil || !info.IsDir() {
		t.Fatalf("notes dir missing: %v", err)
	}
	for _, bad := range []string{`{"path":"../evil"}`, `{"path":".browser"}`, `{"path":""}`, `{"path":"/"}`} {
		if rec := doRequest(t, env.srv, http.MethodPost, "/api/workspaces/helper/dirs", bad, hdr); rec.Code != http.StatusBadRequest {
			t.Errorf("mkdir %s = %d %s", bad, rec.Code, rec.Body.String())
		}
	}

	// Write a file into it.
	rec = doRequest(t, env.srv, http.MethodPost, "/api/workspaces/helper/files", `{"path":"notes/a.txt","content":"hello"}`, hdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("write file = %d %s", rec.Code, rec.Body.String())
	}

	// Rename it.
	rec = doRequest(t, env.srv, http.MethodPost, "/api/workspaces/helper/rename", `{"from":"notes/a.txt","to":"notes/b.txt"}`, hdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("rename = %d %s", rec.Code, rec.Body.String())
	}
	if data, err := os.ReadFile(filepath.Join(root, "notes", "b.txt")); err != nil || string(data) != "hello" {
		t.Fatalf("renamed file = %q err=%v", data, err)
	}
	if _, err := os.Stat(filepath.Join(root, "notes", "a.txt")); !os.IsNotExist(err) {
		t.Fatalf("old path still exists: %v", err)
	}

	rec = doRequest(t, env.srv, http.MethodGet, "/api/workspaces/helper/files?path=notes", "", hdr)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "b.txt") {
		t.Fatalf("listing = %d %s", rec.Code, rec.Body.String())
	}

	// Missing source -> 404; traversal and reserved paths -> 400.
	if rec := doRequest(t, env.srv, http.MethodPost, "/api/workspaces/helper/rename", `{"from":"notes/missing.txt","to":"notes/x.txt"}`, hdr); rec.Code != http.StatusNotFound {
		t.Errorf("rename missing = %d %s", rec.Code, rec.Body.String())
	}
	for _, body := range []string{
		`{"from":"notes/b.txt","to":"../escape.txt"}`,
		`{"from":".browser/cookies","to":"x.txt"}`,
		`{"from":"notes/b.txt","to":".browser/x"}`,
		`{"from":"","to":"x.txt"}`,
	} {
		if rec := doRequest(t, env.srv, http.MethodPost, "/api/workspaces/helper/rename", body, hdr); rec.Code != http.StatusBadRequest {
			t.Errorf("rename %s = %d %s", body, rec.Code, rec.Body.String())
		}
	}
}

// --- Notifications ----------------------------------------------------------

func TestNotificationItemReadAndDelete(t *testing.T) {
	srv, db, _, _ := newCRUDEnv(t)
	hub := notify.NewHub(testLogger())
	srv.opts.Notifications = hub
	hdr := adminHeaders(t, srv, db)
	uid := testUserID(t, srv, hdr)
	target := fmt.Sprintf("u%d", uid)

	n1 := hub.Publish(target, notify.Notification{Kind: "info", Title: "first", Body: "one"})
	n2 := hub.Publish(target, notify.Notification{Kind: "info", Title: "second", Body: "two"})
	other := hub.Publish("someone-else", notify.Notification{Title: "other"})

	var list struct {
		Notifications []notify.Notification `json:"notifications"`
		Unread        int                   `json:"unread"`
	}
	rec := doRequest(t, srv, http.MethodGet, "/api/notifications", "", hdr)
	decodeJSONBody(t, rec, &list)
	if len(list.Notifications) != 2 || list.Unread != 2 {
		t.Fatalf("initial notifications = %+v", list)
	}

	// Mark one read.
	rec = doRequest(t, srv, http.MethodPost, "/api/notifications/"+n1.ID+"/read", "", hdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("mark read = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, srv, http.MethodGet, "/api/notifications", "", hdr)
	decodeJSONBody(t, rec, &list)
	if len(list.Notifications) != 2 || list.Unread != 1 {
		t.Fatalf("after mark one read = %+v", list)
	}
	// Marking an unknown or foreign notification read fails.
	if rec := doRequest(t, srv, http.MethodPost, "/api/notifications/missing/read", "", hdr); rec.Code != http.StatusNotFound {
		t.Errorf("mark missing = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, srv, http.MethodPost, "/api/notifications/"+other.ID+"/read", "", hdr); rec.Code != http.StatusNotFound {
		t.Errorf("mark foreign = %d %s", rec.Code, rec.Body.String())
	}

	// Delete one notification.
	rec = doRequest(t, srv, http.MethodDelete, "/api/notifications/"+n2.ID, "", hdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete notification = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, srv, http.MethodGet, "/api/notifications", "", hdr)
	decodeJSONBody(t, rec, &list)
	if len(list.Notifications) != 1 || list.Notifications[0].ID != n1.ID || list.Unread != 0 {
		t.Fatalf("after delete = %+v", list)
	}
	if rec := doRequest(t, srv, http.MethodDelete, "/api/notifications/"+n2.ID, "", hdr); rec.Code != http.StatusNotFound {
		t.Errorf("delete missing = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, srv, http.MethodDelete, "/api/notifications/"+other.ID, "", hdr); rec.Code != http.StatusNotFound {
		t.Errorf("delete foreign = %d %s", rec.Code, rec.Body.String())
	}
	// A user's inbox still holds its own notifications.
	rec = doRequest(t, srv, http.MethodGet, "/api/notifications", "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("anonymous notifications = %d, want 401", rec.Code)
	}
}

// --- Channels ---------------------------------------------------------------

func TestChannelsListAPI(t *testing.T) {
	srv, db, _, _ := newCRUDEnv(t)
	srv.opts.Channels = []ChannelInfo{
		{Name: "Telegram", Kind: "telegram", Enabled: true, Bot: "helper", Endpoint: "/webhook/telegram", Detail: "long polling"},
		{Name: "Slack", Kind: "slack", Enabled: false, Endpoint: "https://hooks.example/slack"},
	}
	hdr := adminHeaders(t, srv, db)
	rec := doRequest(t, srv, http.MethodGet, "/api/channels", "", hdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("channels = %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Channels []ChannelInfo `json:"channels"`
	}
	decodeJSONBody(t, rec, &out)
	if len(out.Channels) != 2 {
		t.Fatalf("channels = %+v", out.Channels)
	}
	tg := out.Channels[0]
	if !tg.Enabled || tg.Kind != "telegram" || !strings.HasPrefix(tg.Endpoint, "http") || !strings.HasSuffix(tg.Endpoint, "/webhook/telegram") {
		t.Errorf("telegram channel = %+v", tg)
	}
	sl := out.Channels[1]
	if sl.Enabled || sl.Endpoint != "https://hooks.example/slack" {
		t.Errorf("slack channel = %+v", sl)
	}
	if rec := doRequest(t, srv, http.MethodPost, "/api/channels", `{}`, jsonHdr(hdr)); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST channels = %d, want 405", rec.Code)
	}
}

// --- Profile ----------------------------------------------------------------

func TestProfileUpdateAPI(t *testing.T) {
	srv, db, _, _ := newCRUDEnv(t)
	hdr := jsonHdr(adminHeaders(t, srv, db))

	rec := doRequest(t, srv, http.MethodPatch, "/api/auth/me", `{"name":"  新名字  "}`, hdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch profile = %d %s", rec.Code, rec.Body.String())
	}
	var me struct {
		User struct {
			Name string `json:"name"`
		} `json:"user"`
	}
	rec = doRequest(t, srv, http.MethodGet, "/api/auth/me", "", hdr)
	decodeJSONBody(t, rec, &me)
	if me.User.Name != "新名字" {
		t.Fatalf("profile name = %q", me.User.Name)
	}

	for _, body := range []string{`{}`, `{"name":""}`, `{"name":"   "}`, `{"name":"` + strings.Repeat("a", 81) + `"}`} {
		if rec := doRequest(t, srv, http.MethodPatch, "/api/auth/me", body, hdr); rec.Code != http.StatusBadRequest {
			t.Errorf("invalid profile %s = %d %s", body, rec.Code, rec.Body.String())
		}
	}
}
