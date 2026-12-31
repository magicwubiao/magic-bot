package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/magicwubiao/magic-bot/internal/config"
	"github.com/magicwubiao/magic-bot/internal/kb"
	"github.com/magicwubiao/magic-bot/internal/schedule"
	"github.com/magicwubiao/magic-bot/internal/store"
)

// crudHandler extends the market handler with runtime bot updates.
type crudHandler struct {
	*marketHandler
	db      *store.DB
	updated []BotSpec
}

func (h *crudHandler) UpdateBot(ctx context.Context, spec BotSpec) (string, error) {
	h.updated = append(h.updated, spec)
	raw, _ := json.Marshal(spec)
	if h.db != nil {
		if err := h.db.UpsertDynamicBot(ctx, &store.DynamicBot{Name: spec.Name, OwnerID: spec.OwnerID, Spec: string(raw)}); err != nil {
			return "", err
		}
	}
	return spec.Name, nil
}

func newCRUDEnv(t *testing.T) (*HTTPServer, *store.DB, *crudHandler, *schedule.Scheduler) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "crud.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	sched, err := schedule.New(filepath.Join(t.TempDir(), "sched.json"), testLogger())
	if err != nil {
		t.Fatalf("scheduler: %v", err)
	}
	h := &crudHandler{marketHandler: &marketHandler{
		streamHandlerStub: &streamHandlerStub{reply: "ok"},
		bots:              []BotInfo{{Name: "shared"}},
	}, db: db}
	kbSvc := kb.New(db, nil, "", testLogger())
	srv := NewHTTPServer(h, HTTPServerOptions{
		Version:           "test",
		Logger:            testLogger(),
		DB:                db,
		Knowledge:         kbSvc,
		Scheduler:         sched,
		AllowRegistration: true,
		DefaultPlan:       "free",
		Plans:             []config.PlanConfig{{ID: "free", Name: "Free", MonthlyTokens: 100000}},
	})
	return srv, db, h, sched
}

func adminHeaders(t *testing.T, srv *HTTPServer, db *store.DB) map[string]string {
	t.Helper()
	p := &testPlatform{srv: srv, db: db, h: &streamHandlerStub{reply: "ok"}}
	return cookieHeader(registerFirstAdmin(t, p))
}

func TestBotsCreateUpdateDelete(t *testing.T) {
	srv, db, h, _ := newCRUDEnv(t)
	hdr := adminHeaders(t, srv, db)
	hdr["Content-Type"] = "application/json"

	// Create.
	rec := doRequest(t, srv, http.MethodPost, "/api/bots", `{"name":"helper","display_name":"Helper","prompt":"be helpful","tools":["current_time"]}`, hdr)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create bot = %d %s", rec.Code, rec.Body.String())
	}
	if len(h.provisioned) != 1 || h.provisioned[0].Name != "helper" || h.provisioned[0].Prompt != "be helpful" {
		t.Fatalf("provisioned = %+v", h.provisioned)
	}
	// Persist a dynamic record as the real provisioner does, then verify listing flags it.
	if err := db.UpsertDynamicBot(context.Background(), &store.DynamicBot{
		Name: "helper", OwnerID: 0, Spec: `{"name":"helper","prompt":"be helpful","tools":["current_time"]}`,
	}); err != nil {
		t.Fatalf("upsert dynamic: %v", err)
	}
	h.bots = append(h.bots, BotInfo{Name: "helper", Model: "m"})
	rec = doRequest(t, srv, http.MethodGet, "/api/bots", "", hdr)
	var list struct {
		Bots []BotInfo `json:"bots"`
	}
	decodeJSONBody(t, rec, &list)
	foundDynamic := false
	for _, b := range list.Bots {
		if b.Name == "helper" && b.Dynamic {
			foundDynamic = true
		}
	}
	if !foundDynamic {
		t.Fatalf("dynamic flag missing: %+v", list.Bots)
	}

	// GET one returns the spec.
	rec = doRequest(t, srv, http.MethodGet, "/api/bots/helper", "", hdr)
	var one struct {
		Spec BotSpec `json:"spec"`
	}
	decodeJSONBody(t, rec, &one)
	if one.Spec.Prompt != "be helpful" {
		t.Fatalf("spec prompt = %q", one.Spec.Prompt)
	}

	// PATCH merges fields.
	rec = doRequest(t, srv, http.MethodPatch, "/api/bots/helper", `{"display_name":"Helper 2","model":"m2","skills":["s1"]}`, hdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch bot = %d %s", rec.Code, rec.Body.String())
	}
	if len(h.updated) != 1 {
		t.Fatalf("updated = %+v", h.updated)
	}
	up := h.updated[0]
	if up.DisplayName != "Helper 2" || up.Model != "m2" || len(up.Skills) != 1 || up.Prompt != "be helpful" || len(up.Tools) != 1 {
		t.Fatalf("merged spec = %+v", up)
	}
	stored, err := db.DynamicBotByName(context.Background(), "helper")
	if err != nil {
		t.Fatalf("dynamic bot missing: %v", err)
	}
	var storedSpec BotSpec
	_ = json.Unmarshal([]byte(stored.Spec), &storedSpec)
	if storedSpec.DisplayName != "Helper 2" {
		t.Fatalf("stored spec not updated: %+v", storedSpec)
	}

	// Static bots cannot be edited.
	rec = doRequest(t, srv, http.MethodPatch, "/api/bots/shared", `{"prompt":"x"}`, hdr)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("patch static bot = %d %s", rec.Code, rec.Body.String())
	}

	// Delete dynamic bot.
	rec = doRequest(t, srv, http.MethodDelete, "/api/bots/helper", "", hdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete bot = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := db.DynamicBotByName(context.Background(), "helper"); err == nil {
		t.Fatalf("dynamic bot still in db")
	}
}

func TestKBUpdateAndDocumentEdit(t *testing.T) {
	srv, db, _, _ := newCRUDEnv(t)
	hdr := adminHeaders(t, srv, db)
	hdr["Content-Type"] = "application/json"

	rec := doRequest(t, srv, http.MethodPost, "/api/kb", `{"name":"docs","description":"old"}`, hdr)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create kb = %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		KnowledgeBase store.KnowledgeBase `json:"knowledge_base"`
	}
	decodeJSONBody(t, rec, &created)
	kbID := created.KnowledgeBase.ID

	rec = doRequest(t, srv, http.MethodPost, "/api/kb/1/documents", `{"title":"first","content":"hello world"}`+"", hdr)
	if rec.Code != http.StatusCreated {
		t.Fatalf("add doc = %d %s", rec.Code, rec.Body.String())
	}
	var docResp struct {
		Document store.Document `json:"document"`
	}
	decodeJSONBody(t, rec, &docResp)
	docID := docResp.Document.ID

	// Rename KB.
	rec = doRequest(t, srv, http.MethodPatch, "/api/kb/1", `{"name":"docs2","description":"new"}`, hdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch kb = %d %s", rec.Code, rec.Body.String())
	}
	var kbResp struct {
		KnowledgeBase store.KnowledgeBase `json:"knowledge_base"`
	}
	decodeJSONBody(t, rec, &kbResp)
	if kbResp.KnowledgeBase.Name != "docs2" || kbResp.KnowledgeBase.Description != "new" {
		t.Fatalf("kb not updated: %+v", kbResp.KnowledgeBase)
	}

	// GET document returns content.
	rec = doRequest(t, srv, http.MethodGet, "/api/kb/1/documents/"+itoa(docID), "", hdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("get doc = %d %s", rec.Code, rec.Body.String())
	}
	var docGet struct {
		Document store.Document `json:"document"`
	}
	decodeJSONBody(t, rec, &docGet)
	if docGet.Document.Content != "hello world" {
		t.Fatalf("doc content = %q", docGet.Document.Content)
	}

	// PUT document updates title/content and keeps the id.
	rec = doRequest(t, srv, http.MethodPut, "/api/kb/1/documents/"+itoa(docID), `{"title":"second","content":"updated content here"}`, hdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("put doc = %d %s", rec.Code, rec.Body.String())
	}
	var docPut struct {
		Document store.Document `json:"document"`
	}
	decodeJSONBody(t, rec, &docPut)
	if docPut.Document.ID != docID || docPut.Document.Title != "second" || docPut.Document.Content != "updated content here" {
		t.Fatalf("doc not updated: %+v", docPut.Document)
	}
	_ = kbID
}

func TestReminderUpdate(t *testing.T) {
	srv, db, _, sched := newCRUDEnv(t)
	hdr := adminHeaders(t, srv, db)
	hdr["Content-Type"] = "application/json"

	rec := doRequest(t, srv, http.MethodPost, "/api/reminders", `{"text":"drink water","when":"10m"}`, hdr)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create reminder = %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Reminder schedule.Job `json:"reminder"`
	}
	decodeJSONBody(t, rec, &created)
	id := created.Reminder.ID

	due := time.Now().Add(2 * time.Hour).Format("2006-01-02T15:04")
	rec = doRequest(t, srv, http.MethodPatch, "/api/reminders/"+id, `{"text":"drink tea","when":"`+due+`"}`, hdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch reminder = %d %s", rec.Code, rec.Body.String())
	}
	var updated struct {
		Reminder schedule.Job `json:"reminder"`
	}
	decodeJSONBody(t, rec, &updated)
	if updated.Reminder.Text != "drink tea" {
		t.Fatalf("text = %q", updated.Reminder.Text)
	}
	if len(sched.ListAll()) != 1 || sched.ListAll()[0].Text != "drink tea" {
		t.Fatalf("scheduler jobs = %+v", sched.ListAll())
	}
	// Past time is rejected.
	rec = doRequest(t, srv, http.MethodPatch, "/api/reminders/"+id, `{"when":"2020-01-01 00:00"}`, hdr)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("past reminder = %d %s", rec.Code, rec.Body.String())
	}
}

func TestAPIKeyUpdateAndSkillRename(t *testing.T) {
	srv, db, _, _ := newCRUDEnv(t)
	hdr := adminHeaders(t, srv, db)
	hdr["Content-Type"] = "application/json"

	rec := doRequest(t, srv, http.MethodPost, "/api/keys", `{"name":"ci","rpm_limit":5,"monthly_token_limit":100}`, hdr)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create key = %d %s", rec.Code, rec.Body.String())
	}
	var keyResp struct {
		Key store.APIKey `json:"key"`
	}
	decodeJSONBody(t, rec, &keyResp)
	keyID := keyResp.Key.ID

	rec = doRequest(t, srv, http.MethodPatch, "/api/keys/"+itoa(keyID), `{"name":"ci2","rpm_limit":10,"monthly_token_limit":200}`, hdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch key = %d %s", rec.Code, rec.Body.String())
	}
	var updResp struct {
		Key store.APIKey `json:"key"`
	}
	decodeJSONBody(t, rec, &updResp)
	if updResp.Key.Name != "ci2" || updResp.Key.RPMLimit != 10 || updResp.Key.MonthlyTokenLimit != 200 {
		t.Fatalf("key not updated: %+v", updResp.Key)
	}

	rec = doRequest(t, srv, http.MethodPost, "/api/skills", `{"name":"s1","description":"d","content":"c"}`, hdr)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create skill = %d %s", rec.Code, rec.Body.String())
	}
	var skResp struct {
		Skill store.Skill `json:"skill"`
	}
	decodeJSONBody(t, rec, &skResp)
	rec = doRequest(t, srv, http.MethodPatch, "/api/skills/"+itoa(skResp.Skill.ID), `{"name":"s2","description":"d2","content":"c2"}`, hdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch skill = %d %s", rec.Code, rec.Body.String())
	}
	var skUpd struct {
		Skill store.Skill `json:"skill"`
	}
	decodeJSONBody(t, rec, &skUpd)
	if skUpd.Skill.Name != "s2" || skUpd.Skill.Description != "d2" || skUpd.Skill.Content != "c2" {
		t.Fatalf("skill not updated: %+v", skUpd.Skill)
	}
}
