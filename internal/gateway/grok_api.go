package gateway

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/magicwubiao/magic-bot/internal/auth"
	"github.com/magicwubiao/magic-bot/internal/config"
	"github.com/magicwubiao/magic-bot/internal/docgen"
	"github.com/magicwubiao/magic-bot/internal/llm"
	"github.com/magicwubiao/magic-bot/internal/media"
	"github.com/magicwubiao/magic-bot/internal/skill"
	"github.com/magicwubiao/magic-bot/internal/store"
	"github.com/magicwubiao/magic-bot/internal/tool"
)

// BotSpec is the provisionable definition of a runtime-created bot.
type BotSpec struct {
	Name           string   `json:"name"`
	OwnerID        int64    `json:"-"`
	DisplayName    string   `json:"display_name,omitempty"`
	Prompt         string   `json:"prompt"`
	Model          string   `json:"model,omitempty"`
	Tools          []string `json:"tools,omitempty"`
	Skills         []string `json:"skills,omitempty"`
	MCPServers     []string `json:"mcp_servers,omitempty"`
	KnowledgeBases []string `json:"knowledge_bases,omitempty"`
	Connectors     []string `json:"connectors,omitempty"`
}

// BotProvisioner is implemented by the assembly layer (main) to create bots
// at runtime from templates.
type BotProvisioner interface {
	ProvisionBot(ctx context.Context, spec BotSpec) (string, error)
}

// GroupChatter is implemented by the bot manager for multi-bot group chats.
type GroupChatter interface {
	GroupReply(ctx context.Context, groupID string, bots []string, text string) (string, error)
}

// GroupChatSession is optionally implemented by handlers that support scoped
// group transcripts (per-account isolation), streaming and history.
type GroupChatSession interface {
	GroupReplyStream(ctx context.Context, scope, groupID string, bots []string, text string, onDelta func(string)) (string, error)
	GroupHistory(scope, groupID string) ([]SessionMessage, error)
	ResetGroup(ctx context.Context, scope, groupID string) error
}

type oauthState struct {
	Provider string
	UserID   int64
	Kind     string
	Nonce    string
	Expires  time.Time
}

func (s *HTTPServer) registerGrokRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/approvals", s.auth(s.handleApprovals))
	mux.HandleFunc("/api/approvals/", s.auth(s.handleApprovalByID))
	mux.HandleFunc("/api/skills", s.auth(s.handleSkills))
	mux.HandleFunc("/api/skills/", s.auth(s.handleSkillByID))
	mux.HandleFunc("/api/routines", s.auth(s.handleRoutines))
	mux.HandleFunc("/api/routines/", s.auth(s.handleRoutineByID))
	mux.HandleFunc("/api/events/", s.auth(s.handleEvent))
	mux.HandleFunc("/api/oauth/providers", s.auth(s.handleOAuthProviders))
	mux.HandleFunc("/api/oauth/accounts", s.auth(s.handleOAuthAccounts))
	mux.HandleFunc("/api/oauth/accounts/", s.auth(s.handleOAuthAccountByID))
	mux.HandleFunc("/api/oauth/", s.auth(s.handleOAuthFlow))
	mux.HandleFunc("/api/group/chat", s.auth(s.handleGroupChat))
	mux.HandleFunc("/api/group/chat/stream", s.auth(s.handleGroupChatStream))
	mux.HandleFunc("/api/group/", s.auth(s.handleGroupHistory))
	mux.HandleFunc("/api/media/", s.auth(s.handleMedia))
	mux.HandleFunc("/api/billing/plans", s.auth(s.handleBillingPlans))
	mux.HandleFunc("/api/billing/subscription", s.auth(s.handleSubscription))
	mux.HandleFunc("/api/billing/orders", s.auth(s.handleBillingOrders))
	mux.HandleFunc("/api/billing/orders/", s.auth(s.handleBillingOrderByID))
	mux.HandleFunc("/api/billing/invoices", s.auth(s.handleInvoices))
	mux.HandleFunc("/api/billing/invoices/", s.auth(s.handleInvoiceByID))
	mux.HandleFunc("/api/billing/payment/webhook", s.handlePaymentWebhook)
	mux.HandleFunc("/api/team", s.auth(s.handleTeam))
	mux.HandleFunc("/api/team/members", s.auth(s.handleTeamMembers))
	mux.HandleFunc("/api/team/members/", s.auth(s.handleTeamMemberByID))
	mux.HandleFunc("/api/team/invites", s.auth(s.handleTeamInvites))
	mux.HandleFunc("/api/team/invites/", s.auth(s.handleTeamInviteByID))
	mux.HandleFunc("/api/templates", s.auth(s.handleTemplates))
	mux.HandleFunc("/api/templates/", s.auth(s.handleTemplateByID))
	mux.HandleFunc("/api/auth/providers", s.handleAuthProviders)
	mux.HandleFunc("/api/auth/oidc/start", s.handleOIDCStart)
	mux.HandleFunc("/api/auth/oidc/callback", s.handleOIDCCallback)
	mux.HandleFunc("/api/auth/saml/metadata", s.handleSAMLMetadata)
	mux.HandleFunc("/api/auth/saml/start", s.handleSAMLStart)
	mux.HandleFunc("/api/auth/saml/acs", s.handleSAMLACS)
}

func (s *HTTPServer) publicBase(r *http.Request) string {
	if s.opts.PublicURL != "" {
		return strings.TrimRight(s.opts.PublicURL, "/")
	}
	scheme := "http"
	if requestIsHTTPS(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func randToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *HTTPServer) canManage(p *Principal, ownerID int64) bool {
	if p == nil {
		return false
	}
	if p.IsAdmin() || p.Source == "static" || p.Source == "anonymous" {
		return true
	}
	return p.UserID > 0 && p.UserID == ownerID
}

func ownerIDOf(p *Principal) int64 {
	if p == nil {
		return 0
	}
	return p.UserID
}

// --- Approvals --------------------------------------------------------------

func approvalRequesterFor(p *Principal) string {
	if p == nil || p.UserID <= 0 {
		return ""
	}
	return "user:" + strconv.FormatInt(p.UserID, 10)
}

// canAccessApproval reports whether p may read or resolve a. Operators
// (admins and static/anonymous keys) may access every request; regular users
// only see requests made by their own local account.
func canAccessApproval(p *Principal, a *store.Approval) bool {
	if a == nil {
		return false
	}
	if p == nil {
		return false
	}
	if p.IsAdmin() || p.Source == "static" || p.Source == "anonymous" {
		return true
	}
	if p.UserID <= 0 {
		return false
	}
	if a.Requester != "" {
		return a.Requester == approvalRequesterFor(p)
	}
	// Legacy rows created before Requester existed.
	return a.UserID > 0 && a.UserID == p.UserID
}

func (s *HTTPServer) handleApprovals(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.opts.Approvals == nil {
		writeJSON(w, http.StatusOK, map[string]any{"approvals": []store.Approval{}})
		return
	}
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	if offset < 0 {
		offset = 0
	}
	fetchLimit := limit + offset
	if fetchLimit > 200 {
		fetchLimit = 200
	}
	p := principalFrom(r)
	var (
		list []store.Approval
		err  error
	)
	if p != nil && (p.IsAdmin() || p.Source == "static" || p.Source == "anonymous") {
		list, err = s.opts.Approvals.List(r.Context(), status, fetchLimit)
	} else if req := approvalRequesterFor(p); req != "" {
		list, err = s.opts.Approvals.ListFor(r.Context(), req, status, fetchLimit)
	} else {
		list, err = []store.Approval{}, nil
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list approvals")
		return
	}
	if offset > 0 {
		if offset >= len(list) {
			list = []store.Approval{}
		} else {
			list = list[offset:]
		}
	}
	if len(list) > limit {
		list = list[:limit]
	}
	writeJSON(w, http.StatusOK, map[string]any{"approvals": list, "limit": limit, "offset": offset})
}

func (s *HTTPServer) handleApprovalByID(w http.ResponseWriter, r *http.Request) {
	if s.opts.Approvals == nil {
		writeError(w, http.StatusNotFound, "approvals are not enabled")
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/approvals/"), "/")
	parts := strings.Split(rest, "/")
	id := parts[0]
	if id == "" {
		writeError(w, http.StatusNotFound, "approval not found")
		return
	}
	if len(parts) == 2 && parts[1] == "resolve" {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Approve bool   `json:"approve"`
			Reason  string `json:"reason"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		p := principalFrom(r)
		cur, err := s.opts.Approvals.Get(r.Context(), id)
		if err != nil {
			writeError(w, http.StatusNotFound, "approval not found")
			return
		}
		if !canAccessApproval(p, cur) {
			writeError(w, http.StatusForbidden, "approval belongs to another user")
			return
		}
		actor := "api"
		if p != nil {
			actor = p.Email
			if actor == "" {
				actor = p.Source
			}
		}
		rec, err := s.opts.Approvals.Resolve(r.Context(), id, req.Approve, actor, req.Reason)
		if err != nil {
			writeError(w, http.StatusConflict, "approval is no longer pending")
			return
		}
		action := "approval.reject"
		if req.Approve {
			action = "approval.approve"
		}
		s.audit(r, p, action, "approval:"+id, "tool="+cur.Tool)
		writeJSON(w, http.StatusOK, map[string]any{"approval": rec})
		return
	}
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	rec, err := s.opts.Approvals.Get(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "approval not found")
		return
	}
	if !canAccessApproval(principalFrom(r), rec) {
		writeError(w, http.StatusForbidden, "approval belongs to another user")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"approval": rec})
}

// --- Skills -----------------------------------------------------------------

func (s *HTTPServer) handleSkills(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "store is not enabled")
		return
	}
	p := principalFrom(r)
	switch r.Method {
	case http.MethodGet:
		all := p.IsAdmin() && r.URL.Query().Get("all") == "1"
		list, err := s.db.ListSkills(r.Context(), ownerIDOf(p), all)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to list skills")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"skills": list})
	case http.MethodPost:
		var req struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Content     string `json:"content"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		sk, err := skill.Save(r.Context(), s.db, ownerIDOf(p), req.Name, req.Description, req.Content)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		s.audit(r, p, "skill.save", "skill:"+sk.Name, "")
		writeJSON(w, http.StatusCreated, map[string]any{"skill": sk})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handleSkillByID(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "store is not enabled")
		return
	}
	p := principalFrom(r)
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/skills/"), "/")
	if rest == "record" {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.handleSkillRecord(w, r)
		return
	}
	id, ok := parseID(rest)
	if !ok {
		writeError(w, http.StatusNotFound, "skill not found")
		return
	}
	list, _ := s.db.ListSkills(r.Context(), ownerIDOf(p), true)
	var target *store.Skill
	for i := range list {
		if list[i].ID == id {
			target = &list[i]
			break
		}
	}
	if target == nil {
		writeError(w, http.StatusNotFound, "skill not found")
		return
	}
	switch r.Method {
	case http.MethodGet:
		if target.OwnerID != 0 && !s.canManage(p, target.OwnerID) {
			writeError(w, http.StatusForbidden, "not allowed to read this skill")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"skill": target})
	case http.MethodPut, http.MethodPatch:
		if !s.canManage(p, target.OwnerID) {
			writeError(w, http.StatusForbidden, "not allowed to modify this skill")
			return
		}
		var req struct {
			Name        *string `json:"name"`
			Description *string `json:"description"`
			Content     *string `json:"content"`
			Enabled     *bool   `json:"enabled"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		if req.Name != nil {
			name := strings.TrimSpace(*req.Name)
			if name == "" || len([]rune(name)) > 80 {
				writeError(w, http.StatusBadRequest, "name must be 1-80 characters")
				return
			}
			target.Name = name
		}
		if req.Description != nil {
			target.Description = strings.TrimSpace(*req.Description)
		}
		if req.Content != nil {
			target.Content = *req.Content
		}
		if req.Enabled != nil {
			target.Enabled = *req.Enabled
		}
		if err := s.db.UpdateSkill(r.Context(), target); err != nil {
			if errors.Is(err, store.ErrConflict) {
				writeError(w, http.StatusConflict, "a skill with this name already exists")
				return
			}
			writeError(w, http.StatusInternalServerError, "failed to update skill")
			return
		}
		s.audit(r, p, "skill.update", "skill:"+target.Name, "")
		writeJSON(w, http.StatusOK, map[string]any{"skill": target})
	case http.MethodDelete:
		if !s.canManage(p, target.OwnerID) {
			writeError(w, http.StatusForbidden, "not allowed to delete this skill")
			return
		}
		if err := s.db.DeleteSkill(r.Context(), id); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to delete skill")
			return
		}
		s.audit(r, p, "skill.delete", "skill:"+target.Name, "")
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleSkillRecord distills a stored conversation into a reusable skill with
// the configured model.
func (s *HTTPServer) handleSkillRecord(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SessionID string `json:"session_id"`
		Bot       string `json:"bot"`
		Name      string `json:"name,omitempty"`
	}
	if !s.decodeJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.SessionID) == "" {
		writeError(w, http.StatusBadRequest, "session_id is required")
		return
	}
	sr, ok := s.handler.(SessionReader)
	if !ok {
		writeError(w, http.StatusNotImplemented, "sessions are not readable")
		return
	}
	botName := s.resolveBotName(req.Bot)
	p := principalFrom(r)
	if !s.botAllowed(r, botName) {
		writeError(w, http.StatusForbidden, "not allowed to use this bot")
		return
	}
	if err := s.checkQuota(r.Context(), p); err != nil {
		msg, status := userFacingError(err)
		writeError(w, status, msg)
		return
	}
	convID := s.convIDFor(p, req.SessionID)
	detail, err := sr.GetSession(botName, convID)
	if (err != nil || detail == nil || len(detail.Messages) == 0) && (p == nil || p.UserID <= 0) {
		// Legacy/anonymous callers keep the historical un-namespaced lookup.
		detail, err = sr.GetSession(botName, req.SessionID)
	}
	if err != nil || detail == nil || len(detail.Messages) == 0 {
		writeError(w, http.StatusNotFound, "session not found or empty")
		return
	}
	var b strings.Builder
	for i, m := range detail.Messages {
		if i >= 60 {
			break
		}
		b.WriteString(m.Role + ": " + m.Content + "\n")
	}
	type chatModeler interface {
		ChatModel(name string) (llm.Client, string, bool)
	}
	cm, ok := s.handler.(chatModeler)
	if !ok {
		writeError(w, http.StatusNotImplemented, "model resolution is not available")
		return
	}
	client, model, ok := cm.ChatModel(botName)
	if !ok {
		writeError(w, http.StatusBadRequest, "unknown model for bot")
		return
	}
	name, desc, content, err := skill.Summarize(r.Context(), client, model, b.String())
	if err != nil {
		s.log.Warn("skill summarize failed", "bot", botName, "err", err)
		writeError(w, http.StatusBadGateway, "failed to summarize conversation")
		return
	}
	if strings.TrimSpace(req.Name) != "" {
		name = skill.NormalizeName(req.Name)
	}
	if name == "" || content == "" {
		writeError(w, http.StatusUnprocessableEntity, "对话中没有提炼出可复用的流程")
		return
	}
	sk, err := skill.Save(r.Context(), s.db, ownerIDOf(p), name, desc, content)
	if err != nil {
		s.log.Error("skill record save failed", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to save skill")
		return
	}
	s.audit(r, p, "skill.record", "skill:"+sk.Name, "session="+req.SessionID)
	writeJSON(w, http.StatusCreated, map[string]any{"skill": sk})
}

// --- Routines ---------------------------------------------------------------

func (s *HTTPServer) routineAccess(r *http.Request, rt *store.Routine) bool {
	p := principalFrom(r)
	if s.canManage(p, rt.OwnerID) {
		return true
	}
	return false
}

func (s *HTTPServer) handleRoutines(w http.ResponseWriter, r *http.Request) {
	if s.db == nil || s.opts.Routines == nil {
		writeError(w, http.StatusNotImplemented, "routines are not enabled")
		return
	}
	p := principalFrom(r)
	switch r.Method {
	case http.MethodGet:
		all := p.IsAdmin() && r.URL.Query().Get("all") == "1"
		list, err := s.db.ListRoutines(r.Context(), ownerIDOf(p), all || ownerIDOf(p) == 0)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to list routines")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"routines": list})
	case http.MethodPost:
		var req struct {
			Bot       string `json:"bot"`
			Name      string `json:"name"`
			Prompt    string `json:"prompt"`
			Cron      string `json:"cron"`
			Event     string `json:"event"`
			Platform  string `json:"platform"`
			ChannelID string `json:"channel_id"`
			DryRun    bool   `json:"dry_run"`
			Enabled   *bool  `json:"enabled"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		rt := &store.Routine{
			OwnerID: ownerIDOf(p), Bot: strings.TrimSpace(req.Bot), Name: req.Name, Prompt: req.Prompt,
			Cron: req.Cron, Event: req.Event, Platform: strings.TrimSpace(req.Platform),
			ChannelID: strings.TrimSpace(req.ChannelID), DryRun: req.DryRun, Enabled: true,
		}
		if rt.Bot == "" {
			rt.Bot = s.handler.DefaultBot()
		}
		if req.Enabled != nil {
			rt.Enabled = *req.Enabled
		}
		if rt.Platform == "http" {
			rt.Platform, rt.ChannelID = "", ""
		}
		if !s.botAllowed(r, rt.Bot) {
			writeError(w, http.StatusForbidden, "not allowed to use this bot")
			return
		}
		if !routineDeliveryAllowed(p, rt.Platform) {
			writeError(w, http.StatusForbidden, "only administrators can deliver routine output to chat channels")
			return
		}
		if err := s.opts.Routines.Create(r.Context(), rt); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		s.audit(r, p, "routine.create", "routine:"+rt.ID, rt.Name)
		writeJSON(w, http.StatusCreated, map[string]any{"routine": rt})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handleRoutineByID(w http.ResponseWriter, r *http.Request) {
	if s.db == nil || s.opts.Routines == nil {
		writeError(w, http.StatusNotImplemented, "routines are not enabled")
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/routines/"), "/")
	parts := strings.Split(rest, "/")
	id := parts[0]
	if id == "" {
		writeError(w, http.StatusNotFound, "routine not found")
		return
	}
	rt, err := s.db.RoutineByID(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "routine not found")
		return
	}
	if !s.routineAccess(r, rt) {
		writeError(w, http.StatusForbidden, "not allowed to access this routine")
		return
	}
	p := principalFrom(r)
	if len(parts) == 2 {
		switch parts[1] {
		case "run":
			if r.Method != http.MethodPost {
				writeError(w, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			if !s.botAllowed(r, rt.Bot) {
				writeError(w, http.StatusForbidden, "not allowed to use this bot")
				return
			}
			if err := s.checkQuota(r.Context(), p); err != nil {
				msg, status := userFacingError(err)
				writeError(w, status, msg)
				return
			}
			var req struct {
				DryRun bool `json:"dry_run"`
			}
			_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)
			cp := *rt
			if req.DryRun {
				cp.DryRun = true
			}
			run, err := s.opts.Routines.Trigger(r.Context(), &cp, "manual", "", "")
			if err != nil {
				s.log.Error("routine trigger failed", "routine", id, "err", err)
				writeError(w, http.StatusInternalServerError, "failed to run routine")
				return
			}
			s.audit(r, p, "routine.run", "routine:"+id, run.Status)
			writeJSON(w, http.StatusOK, map[string]any{"run": run})
			return
		case "runs":
			if r.Method != http.MethodGet {
				writeError(w, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			runs, err := s.db.ListRoutineRuns(r.Context(), id, limit)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "failed to list runs")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
			return
		case "pause":
			if r.Method != http.MethodPost {
				writeError(w, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			rt.Enabled = false
			if err := s.db.UpdateRoutine(r.Context(), rt); err != nil {
				writeError(w, http.StatusInternalServerError, "failed to pause routine")
				return
			}
			s.audit(r, p, "routine.pause", "routine:"+id, "")
			writeJSON(w, http.StatusOK, map[string]any{"routine": rt})
			return
		case "resume":
			if r.Method != http.MethodPost {
				writeError(w, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			rt.Enabled = true
			if err := s.opts.Routines.Update(r.Context(), rt); err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			s.audit(r, p, "routine.resume", "routine:"+id, "")
			writeJSON(w, http.StatusOK, map[string]any{"routine": rt})
			return
		}
	}
	switch r.Method {
	case http.MethodGet:
		runs, _ := s.db.ListRoutineRuns(r.Context(), id, 20)
		writeJSON(w, http.StatusOK, map[string]any{"routine": rt, "runs": runs})
	case http.MethodPatch, http.MethodPut:
		var req struct {
			Name      *string `json:"name"`
			Prompt    *string `json:"prompt"`
			Cron      *string `json:"cron"`
			Event     *string `json:"event"`
			DryRun    *bool   `json:"dry_run"`
			Enabled   *bool   `json:"enabled"`
			Platform  *string `json:"platform"`
			ChannelID *string `json:"channel_id"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		if req.Name != nil {
			rt.Name = *req.Name
		}
		if req.Prompt != nil {
			rt.Prompt = *req.Prompt
		}
		if req.Cron != nil {
			rt.Cron = *req.Cron
		}
		if req.Event != nil {
			rt.Event = *req.Event
		}
		if req.DryRun != nil {
			rt.DryRun = *req.DryRun
		}
		if req.Enabled != nil {
			rt.Enabled = *req.Enabled
		}
		if req.Platform != nil {
			rt.Platform = *req.Platform
		}
		if req.ChannelID != nil {
			rt.ChannelID = *req.ChannelID
		}
		if rt.Platform == "http" {
			rt.Platform, rt.ChannelID = "", ""
		}
		if rt.Platform != "" && !routineDeliveryAllowed(p, rt.Platform) {
			writeError(w, http.StatusForbidden, "only administrators can deliver routine output to chat channels")
			return
		}
		if err := s.opts.Routines.Update(r.Context(), rt); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		s.audit(r, p, "routine.update", "routine:"+id, "")
		writeJSON(w, http.StatusOK, map[string]any{"routine": rt})
	case http.MethodDelete:
		if err := s.db.DeleteRoutine(r.Context(), id); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to delete routine")
			return
		}
		s.audit(r, p, "routine.delete", "routine:"+id, "")
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// routineDeliveryAllowed reports whether p may deliver routine output to an
// external chat platform/channel. Regular accounts are limited to HTTP-side
// routines (empty platform) so they cannot push messages into arbitrary
// operator-configured channels.
func routineDeliveryAllowed(p *Principal, platform string) bool {
	platform = strings.ToLower(strings.TrimSpace(platform))
	if platform == "" || platform == "http" {
		return true
	}
	return isOperator(p)
}

func (s *HTTPServer) handleEvent(w http.ResponseWriter, r *http.Request) {
	if s.opts.Routines == nil {
		writeError(w, http.StatusNotImplemented, "routines are not enabled")
		return
	}
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	event := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/events/"), "/")
	if event == "" {
		writeError(w, http.StatusBadRequest, "event name is required")
		return
	}
	p := principalFrom(r)
	ownerID := int64(0)
	if !isOperator(p) {
		if p == nil || p.UserID <= 0 {
			writeError(w, http.StatusForbidden, "not allowed to emit events")
			return
		}
		ownerID = p.UserID
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 256<<10))
	n, err := s.opts.Routines.EmitScoped(r.Context(), ownerID, isOperator(p), event, string(body), strings.TrimSpace(r.URL.Query().Get("idem")))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to emit event")
		return
	}
	s.audit(r, p, "event.emit", "event:"+event, "matched="+strconv.Itoa(n))
	writeJSON(w, http.StatusOK, map[string]any{"event": event, "matched": n})
}

// --- OAuth connectors -------------------------------------------------------

func (s *HTTPServer) handleOAuthProviders(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	out := []map[string]any{}
	if s.opts.Connectors != nil {
		p := principalFrom(r)
		accounts, _ := s.opts.Connectors.Accounts(r.Context(), s.connectorUser(p))
		byProvider := map[string][]string{}
		for _, a := range accounts {
			byProvider[a.Provider] = append(byProvider[a.Provider], a.Account)
		}
		for _, name := range s.opts.Connectors.Names() {
			accts := byProvider[name]
			if accts == nil {
				accts = []string{}
			}
			out = append(out, map[string]any{"name": name, "accounts": accts, "start_url": "/api/oauth/" + name + "/start"})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"providers": out})
}

func (s *HTTPServer) connectorUser(p *Principal) int64 {
	if p == nil || p.Source == "static" || p.Source == "anonymous" {
		return 0
	}
	return p.UserID
}

func (s *HTTPServer) handleOAuthAccounts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	accounts := []map[string]any{}
	if s.opts.Connectors != nil {
		list, err := s.opts.Connectors.Accounts(r.Context(), s.connectorUser(principalFrom(r)))
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to list accounts")
			return
		}
		for _, a := range list {
			accounts = append(accounts, map[string]any{"id": a.ID, "provider": a.Provider, "account": a.Account, "scopes": a.Scopes, "expires_at": a.ExpiresAt, "created_at": a.CreatedAt})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": accounts})
}

func (s *HTTPServer) handleOAuthAccountByID(w http.ResponseWriter, r *http.Request) {
	if s.opts.Connectors == nil {
		writeError(w, http.StatusNotImplemented, "connectors are not enabled")
		return
	}
	if r.Method != http.MethodDelete {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	id, ok := parseID(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/oauth/accounts/"), "/"))
	if !ok {
		writeError(w, http.StatusNotFound, "account not found")
		return
	}
	if err := s.opts.Connectors.Disconnect(r.Context(), s.connectorUser(principalFrom(r)), id); err != nil {
		writeError(w, http.StatusNotFound, "account not found")
		return
	}
	s.audit(r, principalFrom(r), "oauth.disconnect", "account:"+strconv.FormatInt(id, 10), "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *HTTPServer) handleOAuthFlow(w http.ResponseWriter, r *http.Request) {
	if s.opts.Connectors == nil {
		writeError(w, http.StatusNotImplemented, "connectors are not enabled")
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/oauth/"), "/")
	parts := strings.Split(rest, "/")
	if len(parts) != 2 {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	provider, action := parts[0], parts[1]
	if !s.opts.Connectors.Configured(provider) {
		writeError(w, http.StatusNotFound, "unknown connector")
		return
	}
	switch action {
	case "start":
		state := randToken(16)
		p := principalFrom(r)
		s.oauthMu.Lock()
		s.oauthStates[state] = oauthState{Provider: provider, UserID: s.connectorUser(p), Expires: time.Now().Add(10 * time.Minute)}
		s.oauthMu.Unlock()
		redirect := s.publicBase(r) + "/api/oauth/" + provider + "/callback"
		authURL, err := s.opts.Connectors.AuthorizeURL(provider, state, redirect)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		http.Redirect(w, r, authURL, http.StatusFound)
	case "callback":
		q := r.URL.Query()
		if e := q.Get("error"); e != "" {
			writeError(w, http.StatusBadRequest, "authorization denied: "+e)
			return
		}
		state, code := q.Get("state"), q.Get("code")
		if state == "" || code == "" {
			writeError(w, http.StatusBadRequest, "missing state or code")
			return
		}
		s.oauthMu.Lock()
		st, ok := s.oauthStates[state]
		if ok {
			delete(s.oauthStates, state)
		}
		s.oauthMu.Unlock()
		if !ok || time.Now().After(st.Expires) || st.Provider != provider {
			writeError(w, http.StatusBadRequest, "invalid or expired state")
			return
		}
		p := principalFrom(r)
		uid := st.UserID
		// Prefer the currently logged-in account when present.
		if p != nil && p.Source != "static" && p.Source != "anonymous" && p.UserID > 0 {
			uid = p.UserID
		}
		redirect := s.publicBase(r) + "/api/oauth/" + provider + "/callback"
		account, err := s.opts.Connectors.Exchange(r.Context(), uid, provider, code, redirect)
		if err != nil {
			s.log.Error("oauth exchange failed", "provider", provider, "err", err)
			writeError(w, http.StatusBadGateway, "authorization exchange failed")
			return
		}
		s.audit(r, p, "oauth.connect", "connector:"+provider, "account="+account)
		http.Redirect(w, r, "/#connectors", http.StatusFound)
	default:
		writeError(w, http.StatusNotFound, "not found")
	}
}

// --- Group chat -------------------------------------------------------------

// groupScope derives a conversation namespace from the caller so two accounts
// reusing the same group id never share context or history.
func groupScope(p *Principal) string {
	if p != nil {
		if p.UserID > 0 {
			return "u" + strconv.FormatInt(p.UserID, 10)
		}
		if p.KeyID > 0 {
			return "k" + strconv.FormatInt(p.KeyID, 10)
		}
	}
	return "anon"
}

type groupChatRequest struct {
	GroupID string   `json:"group_id"`
	Bots    []string `json:"bots"`
	Message string   `json:"message"`
}

// validateGroupChat performs the shared validation, quota check and turn
// context setup for group chat requests.
func (s *HTTPServer) validateGroupChat(w http.ResponseWriter, r *http.Request, req *groupChatRequest) (context.Context, bool) {
	if strings.TrimSpace(req.Message) == "" {
		writeError(w, http.StatusBadRequest, "message is required")
		return nil, false
	}
	if len(req.Bots) > 8 {
		writeError(w, http.StatusBadRequest, "too many bots (max 8)")
		return nil, false
	}
	checkBots := req.Bots
	if len(checkBots) == 0 {
		checkBots = []string{s.handler.DefaultBot()}
	}
	for _, name := range checkBots {
		name = strings.TrimSpace(name)
		if name == "" {
			name = s.resolveBotName("")
		}
		if !s.botAllowed(r, name) {
			writeError(w, http.StatusForbidden, "not allowed to use this bot")
			return nil, false
		}
	}
	p := principalFrom(r)
	if err := s.checkQuota(r.Context(), p); err != nil {
		msg, status := userFacingError(err)
		writeError(w, status, msg)
		return nil, false
	}
	if req.GroupID == "" {
		req.GroupID = "default"
	}
	turn := tool.Turn{
		BotName: s.resolveBotName(""), Platform: "http",
		ChannelID: req.GroupID, ConvID: "group:" + groupScope(p) + ":" + req.GroupID,
		AccountUserID: p.UserID, APIKeyID: p.KeyID, RequestID: r.Header.Get("X-Request-Id"),
	}
	if p != nil && p.UserID > 0 {
		turn.UserID = strconv.FormatInt(p.UserID, 10)
	}
	return tool.WithTurn(r.Context(), turn), true
}

func (s *HTTPServer) handleGroupChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	gc, ok := s.handler.(GroupChatter)
	if !ok {
		writeError(w, http.StatusNotImplemented, "group chat is not supported by this handler")
		return
	}
	var req groupChatRequest
	if !s.decodeJSON(w, r, &req) {
		return
	}
	ctx, ok := s.validateGroupChat(w, r, &req)
	if !ok {
		return
	}
	p := principalFrom(r)
	var (
		reply string
		err   error
	)
	if gs, ok := s.handler.(GroupChatSession); ok {
		reply, err = gs.GroupReplyStream(ctx, groupScope(p), req.GroupID, req.Bots, strings.TrimSpace(req.Message), nil)
	} else {
		reply, err = gc.GroupReply(ctx, req.GroupID, req.Bots, strings.TrimSpace(req.Message))
	}
	if err != nil {
		msg, status := userFacingError(err)
		writeError(w, status, msg)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"reply": reply})
}

func (s *HTTPServer) handleGroupChatStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	gs, ok := s.handler.(GroupChatSession)
	if !ok {
		writeError(w, http.StatusNotImplemented, "group chat streaming is not supported by this handler")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported by server")
		return
	}
	var req groupChatRequest
	if !s.decodeJSON(w, r, &req) {
		return
	}
	ctx, ok := s.validateGroupChat(w, r, &req)
	if !ok {
		return
	}
	p := principalFrom(r)
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	writeSSE := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		fmt.Fprintf(w, "data: %s\n\n", b)
		flusher.Flush()
	}
	reply, err := gs.GroupReplyStream(ctx, groupScope(p), req.GroupID, req.Bots, strings.TrimSpace(req.Message), func(delta string) {
		writeSSE(map[string]string{"delta": delta})
	})
	if err != nil {
		msg, _ := userFacingError(err)
		s.log.Error("group chat stream failed", "group", req.GroupID, "err", err)
		writeSSE(map[string]string{"error": msg})
		return
	}
	writeSSE(map[string]any{"done": true, "reply": reply})
}

// handleGroupHistory serves GET (transcript) and DELETE (clear) for
// /api/group/{groupID}.
func (s *HTTPServer) handleGroupHistory(w http.ResponseWriter, r *http.Request) {
	gs, ok := s.handler.(GroupChatSession)
	if !ok {
		writeError(w, http.StatusNotImplemented, "group history is not supported by this handler")
		return
	}
	groupID := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/group/"), "/")
	if groupID == "" || strings.Contains(groupID, "/") {
		writeError(w, http.StatusNotFound, "group not found")
		return
	}
	p := principalFrom(r)
	scope := groupScope(p)
	switch r.Method {
	case http.MethodGet:
		msgs, err := gs.GroupHistory(scope, groupID)
		if err != nil {
			msg, status := userFacingError(err)
			writeError(w, status, msg)
			return
		}
		if msgs == nil {
			msgs = []SessionMessage{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"group_id": groupID, "messages": msgs})
	case http.MethodDelete:
		if err := gs.ResetGroup(r.Context(), scope, groupID); err != nil {
			msg, status := userFacingError(err)
			writeError(w, status, msg)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// --- Media ------------------------------------------------------------------

func (s *HTTPServer) mediaFor(bot string) *media.Service {
	bot = strings.TrimSpace(bot)
	if bot == "" {
		bot = s.resolveBotName("")
	}
	if s.opts.MediaResolver != nil {
		if svc := s.opts.MediaResolver(bot); svc != nil {
			return svc
		}
		if bot != s.resolveBotName("") {
			return nil
		}
	}
	return s.opts.Media
}

func (s *HTTPServer) mediaUnavailable(w http.ResponseWriter, bot string) {
	if strings.TrimSpace(bot) != "" {
		writeError(w, http.StatusNotImplemented, "media services are not configured for bot "+strings.TrimSpace(bot))
		return
	}
	writeError(w, http.StatusNotImplemented, "media services are not enabled")
}

// authorizeMedia resolves the target bot and enforces bot ownership and quota
// before any media model call.
func (s *HTTPServer) authorizeMedia(w http.ResponseWriter, r *http.Request, bot string) (string, bool) {
	name := strings.TrimSpace(bot)
	if name == "" {
		name = s.resolveBotName("")
	}
	if !s.botAllowed(r, name) {
		writeError(w, http.StatusForbidden, "not allowed to use this bot")
		return "", false
	}
	if err := s.checkQuota(r.Context(), principalFrom(r)); err != nil {
		msg, status := userFacingError(err)
		writeError(w, status, msg)
		return "", false
	}
	return name, true
}

func (s *HTTPServer) handleMedia(w http.ResponseWriter, r *http.Request) {
	if s.opts.Media == nil && s.opts.MediaResolver == nil {
		writeError(w, http.StatusNotImplemented, "media services are not enabled")
		return
	}
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	action := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/media/"), "/")
	switch action {
	case "transcribe":
		var (
			filename string
			audio    []byte
			bot      = r.URL.Query().Get("bot")
		)
		ct := r.Header.Get("Content-Type")
		if strings.HasPrefix(ct, "multipart/form-data") {
			if err := r.ParseMultipartForm(32 << 20); err != nil {
				writeError(w, http.StatusBadRequest, "invalid multipart form")
				return
			}
			if b := strings.TrimSpace(r.FormValue("bot")); b != "" {
				bot = b
			}
			f, hdr, err := r.FormFile("file")
			if err != nil {
				writeError(w, http.StatusBadRequest, "file field is required")
				return
			}
			defer f.Close()
			audio, _ = io.ReadAll(io.LimitReader(f, 16<<20))
			filename = hdr.Filename
		} else if strings.HasPrefix(ct, "application/json") {
			var req struct {
				Bot         string `json:"bot"`
				Filename    string `json:"filename"`
				Audio       string `json:"audio_base64"`
				DataBase64  string `json:"data_base64"`
				AudioBase64 string `json:"file_base64"`
			}
			if !s.decodeJSON(w, r, &req) {
				return
			}
			if strings.TrimSpace(req.Bot) != "" {
				bot = req.Bot
			}
			filename = req.Filename
			b64 := req.Audio
			if b64 == "" {
				b64 = req.DataBase64
			}
			if b64 == "" {
				b64 = req.AudioBase64
			}
			b, err := decodeFlexibleBase64(b64)
			if err != nil {
				writeError(w, http.StatusBadRequest, "invalid base64 audio")
				return
			}
			audio = b
		} else {
			audio, _ = io.ReadAll(io.LimitReader(r.Body, 16<<20))
			filename = r.URL.Query().Get("filename")
		}
		if len(audio) == 0 {
			writeError(w, http.StatusBadRequest, "audio is required")
			return
		}
		if len(audio) > 16<<20 {
			writeError(w, http.StatusRequestEntityTooLarge, "audio too large (max 16 MiB)")
			return
		}
		start := time.Now()
		bot, ok := s.authorizeMedia(w, r, bot)
		if !ok {
			return
		}
		svc := s.mediaFor(bot)
		if svc == nil {
			s.mediaUnavailable(w, bot)
			return
		}
		text, err := svc.Transcribe(r.Context(), filename, audio)
		if err != nil {
			s.log.Warn("media transcribe failed", "bot", bot, "err", err)
			s.recordUsage(r.Context(), principalFrom(r), bot, "media/transcribe", llm.Usage{}, "error", time.Since(start), r.Header.Get("X-Request-Id"))
			writeError(w, http.StatusBadGateway, "audio transcription failed")
			return
		}
		s.recordUsage(r.Context(), principalFrom(r), bot, "media/transcribe", llm.Usage{}, "ok", time.Since(start), r.Header.Get("X-Request-Id"))
		writeJSON(w, http.StatusOK, map[string]any{"text": text})
	case "speech":
		var req struct {
			Text   string `json:"text"`
			Voice  string `json:"voice"`
			Format string `json:"format"`
			Bot    string `json:"bot"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		if strings.TrimSpace(req.Text) == "" {
			writeError(w, http.StatusBadRequest, "text is required")
			return
		}
		bot := strings.TrimSpace(req.Bot)
		if bot == "" {
			bot = r.URL.Query().Get("bot")
		}
		start := time.Now()
		bot, ok := s.authorizeMedia(w, r, bot)
		if !ok {
			return
		}
		svc := s.mediaFor(bot)
		if svc == nil {
			s.mediaUnavailable(w, bot)
			return
		}
		audio, mimeType, err := svc.Speech(r.Context(), req.Text, req.Voice)
		if err != nil {
			s.log.Warn("media speech failed", "bot", bot, "err", err)
			s.recordUsage(r.Context(), principalFrom(r), bot, "media/speech", llm.Usage{}, "error", time.Since(start), r.Header.Get("X-Request-Id"))
			writeError(w, http.StatusBadGateway, "speech synthesis failed")
			return
		}
		s.recordUsage(r.Context(), principalFrom(r), bot, "media/speech", llm.Usage{}, "ok", time.Since(start), r.Header.Get("X-Request-Id"))
		format := strings.ToLower(strings.TrimSpace(req.Format))
		if format == "" {
			format = strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
		}
		if format == "json" {
			writeJSON(w, http.StatusOK, map[string]any{
				"mime":         mimeType,
				"audio_base64": base64.StdEncoding.EncodeToString(audio),
				"data_url":     "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(audio),
			})
			return
		}
		w.Header().Set("Content-Type", mimeType)
		w.Header().Set("Content-Length", strconv.Itoa(len(audio)))
		_, _ = w.Write(audio)
	case "image":
		var req struct {
			Prompt string `json:"prompt"`
			Size   string `json:"size"`
			Bot    string `json:"bot"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		if strings.TrimSpace(req.Prompt) == "" {
			writeError(w, http.StatusBadRequest, "prompt is required")
			return
		}
		bot := strings.TrimSpace(req.Bot)
		if bot == "" {
			bot = r.URL.Query().Get("bot")
		}
		start := time.Now()
		bot, ok := s.authorizeMedia(w, r, bot)
		if !ok {
			return
		}
		svc := s.mediaFor(bot)
		if svc == nil {
			s.mediaUnavailable(w, bot)
			return
		}
		data, err := svc.GenerateImage(r.Context(), req.Prompt, req.Size)
		if err != nil {
			s.log.Warn("media image failed", "bot", bot, "err", err)
			s.recordUsage(r.Context(), principalFrom(r), bot, "media/image", llm.Usage{}, "error", time.Since(start), r.Header.Get("X-Request-Id"))
			writeError(w, http.StatusBadGateway, "image generation failed")
			return
		}
		s.recordUsage(r.Context(), principalFrom(r), bot, "media/image", llm.Usage{}, "ok", time.Since(start), r.Header.Get("X-Request-Id"))
		mimeType := "image/png"
		if len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 {
			mimeType = "image/jpeg"
		}
		writeJSON(w, http.StatusOK, map[string]any{"mime": mimeType, "base64": base64.StdEncoding.EncodeToString(data), "data_url": "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(data)})
	case "parse":
		var (
			filename string
			content  []byte
			bot      = r.URL.Query().Get("bot")
		)
		ct := r.Header.Get("Content-Type")
		if strings.HasPrefix(ct, "multipart/form-data") {
			if err := r.ParseMultipartForm(32 << 20); err != nil {
				writeError(w, http.StatusBadRequest, "invalid multipart form")
				return
			}
			bot = r.FormValue("bot")
			f, hdr, err := r.FormFile("file")
			if err != nil {
				writeError(w, http.StatusBadRequest, "file field is required")
				return
			}
			defer f.Close()
			content, _ = io.ReadAll(io.LimitReader(f, 16<<20))
			filename = hdr.Filename
			if strings.TrimSpace(filename) == "" {
				filename = r.FormValue("filename")
			}
		} else {
			var req struct {
				Bot           string `json:"bot"`
				Filename      string `json:"filename"`
				ContentBase64 string `json:"content_base64"`
				DataBase64    string `json:"data_base64"`
				DataURL       string `json:"data_url"`
			}
			if !s.decodeJSONLimit(w, r, &req, 24<<20) {
				return
			}
			if strings.TrimSpace(req.Bot) != "" {
				bot = req.Bot
			}
			filename = req.Filename
			b64 := req.ContentBase64
			if b64 == "" {
				b64 = req.DataBase64
			}
			if b64 == "" {
				b64 = req.DataURL
			}
			if strings.TrimSpace(b64) == "" {
				writeError(w, http.StatusBadRequest, "content_base64 or data_base64 is required")
				return
			}
			data, err := decodeFlexibleBase64(b64)
			if err != nil {
				writeError(w, http.StatusBadRequest, "invalid base64 content")
				return
			}
			content = data
		}
		if len(content) == 0 {
			writeError(w, http.StatusBadRequest, "document content is required")
			return
		}
		if len(content) > 16<<20 {
			writeError(w, http.StatusRequestEntityTooLarge, "document too large")
			return
		}
		_ = bot
		text, err := docgen.Extract(filename, content)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"text": text})
	default:
		writeError(w, http.StatusNotFound, "unknown media endpoint")
	}
}

// --- Billing / teams --------------------------------------------------------

func (s *HTTPServer) planByID(id string) (int64, bool) {
	id = strings.ToLower(strings.TrimSpace(id))
	for _, p := range s.opts.Plans {
		if strings.EqualFold(p.ID, id) {
			return p.MonthlyTokens, true
		}
	}
	if id == "" || id == "free" {
		return 0, true
	}
	return 0, false
}

func (s *HTTPServer) handleBillingPlans(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	plans := s.opts.Plans
	if plans == nil {
		plans = []config.PlanConfig{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"plans": plans, "default_plan": s.opts.DefaultPlan})
}

func (s *HTTPServer) handleSubscription(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "store is not enabled")
		return
	}
	p := principalFrom(r)
	switch r.Method {
	case http.MethodGet:
		plan := s.opts.DefaultPlan
		quota := int64(0)
		if p.UserID > 0 {
			if meta, err := s.db.UserMetaByID(r.Context(), p.UserID); err == nil && meta.Plan != "" {
				plan = meta.Plan
			}
			if p.MonthlyTokenQuota > 0 {
				quota = p.MonthlyTokenQuota
			} else {
				quota, _ = s.planByID(plan)
			}
		}
		used := int64(0)
		if p.UserID > 0 {
			used, _ = s.db.MonthlyTokens(r.Context(), p.UserID, 0, store.MonthStart(time.Now().UTC()))
		}
		writeJSON(w, http.StatusOK, map[string]any{"plan": plan, "monthly_tokens": quota, "used_tokens": used})
	case http.MethodPost:
		// Plan assignment is an administrative action. Self-service upgrades go
		// through /api/billing/orders (paid plans await payment confirmation).
		if !isOperator(p) {
			writeError(w, http.StatusForbidden, "admin privileges required to change plans")
			return
		}
		if p.UserID == 0 && !p.IsAdmin() {
			writeError(w, http.StatusBadRequest, "requires a user account")
			return
		}
		var req struct {
			Plan string `json:"plan"`
			User int64  `json:"user_id,omitempty"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		uid := p.UserID
		if req.User != 0 && req.User != p.UserID {
			if !p.IsAdmin() {
				writeError(w, http.StatusForbidden, "admin privileges required")
				return
			}
			uid = req.User
		}
		if uid <= 0 {
			writeError(w, http.StatusBadRequest, "user_id is required")
			return
		}
		if _, ok := s.planByID(req.Plan); !ok {
			writeError(w, http.StatusBadRequest, "unknown plan")
			return
		}
		if err := s.db.SetUserPlan(r.Context(), uid, strings.ToLower(req.Plan)); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to update plan")
			return
		}
		s.audit(r, p, "billing.plan", "user:"+strconv.FormatInt(uid, 10), req.Plan)
		writeJSON(w, http.StatusOK, map[string]any{"user_id": uid, "plan": strings.ToLower(req.Plan)})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handleTeam(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "store is not enabled")
		return
	}
	p := principalFrom(r)
	switch r.Method {
	case http.MethodGet:
		if p.UserID == 0 {
			writeJSON(w, http.StatusOK, map[string]any{"team": nil, "members": []store.TeamMember{}, "used_tokens": int64(0)})
			return
		}
		team, err := s.db.TeamOfUser(r.Context(), p.UserID)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"team": nil, "members": []store.TeamMember{}, "used_tokens": int64(0)})
			return
		}
		members, _ := s.db.TeamMembers(r.Context(), team.ID)
		used, _ := s.db.TeamUsageTokens(r.Context(), team.ID, store.MonthStart(time.Now().UTC()))
		writeJSON(w, http.StatusOK, map[string]any{"team": team, "members": members, "used_tokens": used})
	case http.MethodPost:
		if p.UserID == 0 {
			writeError(w, http.StatusBadRequest, "requires a user account")
			return
		}
		var req struct {
			Name string `json:"name"`
			Plan string `json:"plan"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		name := strings.TrimSpace(req.Name)
		if name == "" {
			writeError(w, http.StatusBadRequest, "team name is required")
			return
		}
		if _, err := s.db.TeamOfUser(r.Context(), p.UserID); err == nil {
			writeError(w, http.StatusConflict, "user already belongs to a team")
			return
		}
		planID := strings.ToLower(strings.TrimSpace(req.Plan))
		if planID == "" {
			planID = strings.ToLower(strings.TrimSpace(s.opts.DefaultPlan))
		}
		planCfg, ok := s.planConfig(planID)
		if !ok {
			writeError(w, http.StatusBadRequest, "unknown plan")
			return
		}
		// Only administrators may create a team on a non-default (paid) plan;
		// regular users start on the default plan and must order an upgrade.
		defaultPlan := strings.ToLower(strings.TrimSpace(s.opts.DefaultPlan))
		if defaultPlan == "" {
			defaultPlan = "free"
		}
		if !strings.EqualFold(planCfg.ID, defaultPlan) && !isOperator(p) {
			writeError(w, http.StatusForbidden, "admin privileges required to choose this plan")
			return
		}
		t := &store.Team{Name: name, OwnerID: p.UserID, Plan: strings.ToLower(planCfg.ID), TokenQuota: planCfg.MonthlyTokens}
		created, err := s.db.CreateTeam(r.Context(), t)
		if err != nil {
			if errors.Is(err, store.ErrConflict) {
				writeError(w, http.StatusConflict, "user already belongs to a team")
				return
			}
			writeError(w, http.StatusInternalServerError, "failed to create team")
			return
		}
		s.audit(r, p, "team.create", "team:"+strconv.FormatInt(created.ID, 10), name)
		writeJSON(w, http.StatusCreated, map[string]any{"team": created})
	case http.MethodPatch, http.MethodPut:
		if p.UserID == 0 {
			writeError(w, http.StatusBadRequest, "requires a user account")
			return
		}
		team, err := s.db.TeamOfUser(r.Context(), p.UserID)
		if err != nil {
			writeError(w, http.StatusNotFound, "you are not in a team")
			return
		}
		if team.OwnerID != p.UserID && !p.IsAdmin() {
			writeError(w, http.StatusForbidden, "team owner required")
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
		team.Name = name
		if err := s.db.UpdateTeam(r.Context(), team); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to update team")
			return
		}
		s.audit(r, p, "team.update", "team:"+strconv.FormatInt(team.ID, 10), name)
		writeJSON(w, http.StatusOK, map[string]any{"team": team})
	case http.MethodDelete:
		if p.UserID == 0 {
			writeError(w, http.StatusBadRequest, "requires a user account")
			return
		}
		team, err := s.db.TeamOfUser(r.Context(), p.UserID)
		if err != nil {
			writeError(w, http.StatusNotFound, "you are not in a team")
			return
		}
		if team.OwnerID == p.UserID || p.IsAdmin() {
			if err := s.db.DeleteTeam(r.Context(), team.ID); err != nil {
				if errors.Is(err, store.ErrNotFound) {
					writeError(w, http.StatusNotFound, "team not found")
					return
				}
				writeError(w, http.StatusInternalServerError, "failed to disband team")
				return
			}
			s.audit(r, p, "team.disband", "team:"+strconv.FormatInt(team.ID, 10), team.Name)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "disbanded": true})
			return
		}
		if err := s.db.RemoveTeamMember(r.Context(), team.ID, p.UserID); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to leave team")
			return
		}
		s.audit(r, p, "team.leave", "team:"+strconv.FormatInt(team.ID, 10), "")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "disbanded": false})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handleTeamMembers(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "store is not enabled")
		return
	}
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	p := principalFrom(r)
	team, err := s.db.TeamOfUser(r.Context(), p.UserID)
	if err != nil {
		writeError(w, http.StatusNotFound, "you are not in a team")
		return
	}
	if team.OwnerID != p.UserID && !p.IsAdmin() {
		writeError(w, http.StatusForbidden, "team owner required")
		return
	}
	var req struct {
		Email string `json:"email"`
		Role  string `json:"role"`
	}
	if !s.decodeJSON(w, r, &req) {
		return
	}
	email := auth.NormalizeEmail(req.Email)
	u, err := s.db.UserByEmail(r.Context(), email)
	if err != nil {
		writeError(w, http.StatusNotFound, "user not found")
		return
	}
	members, _ := s.db.TeamMembers(r.Context(), team.ID)
	for _, p := range s.opts.Plans {
		if strings.EqualFold(p.ID, team.Plan) && p.MaxSeats > 0 && len(members) >= p.MaxSeats {
			writeError(w, http.StatusConflict, "team seat limit reached")
			return
		}
	}
	if err := s.db.AddTeamMember(r.Context(), team.ID, u.ID, req.Role); err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeError(w, http.StatusNotFound, "user not found")
		case errors.Is(err, store.ErrConflict):
			writeError(w, http.StatusConflict, "user already belongs to a team")
		default:
			writeError(w, http.StatusInternalServerError, "failed to add member")
		}
		return
	}
	s.audit(r, p, "team.member.add", "team:"+strconv.FormatInt(team.ID, 10), email)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *HTTPServer) handleTeamMemberByID(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "store is not enabled")
		return
	}
	if r.Method != http.MethodDelete && r.Method != http.MethodPatch && r.Method != http.MethodPut {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	p := principalFrom(r)
	team, err := s.db.TeamOfUser(r.Context(), p.UserID)
	if err != nil {
		writeError(w, http.StatusNotFound, "you are not in a team")
		return
	}
	if team.OwnerID != p.UserID && !p.IsAdmin() {
		writeError(w, http.StatusForbidden, "team owner required")
		return
	}
	uid, ok := parseID(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/team/members/"), "/"))
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid member id")
		return
	}
	if uid == team.OwnerID {
		writeError(w, http.StatusConflict, "the team owner cannot be removed or changed")
		return
	}
	if r.Method == http.MethodPatch || r.Method == http.MethodPut {
		var req struct {
			Role string `json:"role"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		role := strings.ToLower(strings.TrimSpace(req.Role))
		if role != "member" && role != "admin" {
			writeError(w, http.StatusBadRequest, "role must be member or admin")
			return
		}
		members, _ := s.db.TeamMembers(r.Context(), team.ID)
		found := false
		for _, m := range members {
			if m.UserID == uid {
				found = true
				break
			}
		}
		if !found {
			writeError(w, http.StatusNotFound, "team member not found")
			return
		}
		if err := s.db.SetTeamMemberRole(r.Context(), team.ID, uid, role); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to update member role")
			return
		}
		s.audit(r, p, "team.member.role", "team:"+strconv.FormatInt(team.ID, 10), "user="+strconv.FormatInt(uid, 10)+" role="+role)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user_id": uid, "role": role})
		return
	}
	if err := s.db.RemoveTeamMember(r.Context(), team.ID, uid); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to remove member")
		return
	}
	s.audit(r, p, "team.member.remove", "team:"+strconv.FormatInt(team.ID, 10), "user="+strconv.FormatInt(uid, 10))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- Templates --------------------------------------------------------------

// maxDynamicBotsPerUser caps how many runtime-provisioned bots one regular
// account may own so shared server provider capacity cannot be exhausted.
const maxDynamicBotsPerUser = 10

func templateMatches(q string, t store.BotTemplate) bool {
	if q == "" {
		return true
	}
	hay := strings.ToLower(t.Name + "\n" + t.Description + "\n" + t.Category + "\n" + t.Prompt + "\n" + t.Author)
	for _, tok := range strings.Fields(strings.ToLower(q)) {
		if !strings.Contains(hay, tok) {
			return false
		}
	}
	return true
}

func (s *HTTPServer) handleTemplates(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "store is not enabled")
		return
	}
	p := principalFrom(r)
	switch r.Method {
	case http.MethodGet:
		q := r.URL.Query()
		all := p.IsAdmin() && q.Get("all") == "1"
		mine := q.Get("mine") == "1" || q.Get("mine") == "true"
		if mine {
			all = true
		}
		list, err := s.db.ListTemplates(r.Context(), ownerIDOf(p), all)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to list templates")
			return
		}
		ownerID := ownerIDOf(p)
		// Categories are derived from the caller-visible corpus before filters.
		catSet := map[string]bool{}
		scoped := make([]store.BotTemplate, 0, len(list))
		for _, t := range list {
			if mine && t.OwnerID != ownerID {
				continue
			}
			scoped = append(scoped, t)
			if c := strings.TrimSpace(t.Category); c != "" {
				catSet[c] = true
			}
		}
		category := strings.TrimSpace(q.Get("category"))
		search := strings.TrimSpace(q.Get("q"))
		if search == "" {
			search = strings.TrimSpace(q.Get("search"))
		}
		out := make([]store.BotTemplate, 0, len(scoped))
		for _, t := range scoped {
			if category != "" && !strings.EqualFold(strings.TrimSpace(t.Category), category) {
				continue
			}
			if !templateMatches(search, t) {
				continue
			}
			out = append(out, t)
		}
		switch strings.ToLower(strings.TrimSpace(q.Get("sort"))) {
		case "newest", "recent":
			sort.SliceStable(out, func(i, j int) bool { return out[i].ID > out[j].ID })
		case "name":
			sort.SliceStable(out, func(i, j int) bool {
				return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
			})
		case "installs", "":
			sort.SliceStable(out, func(i, j int) bool {
				if out[i].Installs != out[j].Installs {
					return out[i].Installs > out[j].Installs
				}
				return out[i].ID > out[j].ID
			})
		}
		categories := make([]string, 0, len(catSet))
		for c := range catSet {
			categories = append(categories, c)
		}
		sort.Strings(categories)
		writeJSON(w, http.StatusOK, map[string]any{"templates": out, "total": len(out), "categories": categories})
	case http.MethodPost:
		var req struct {
			Name           string   `json:"name"`
			Description    string   `json:"description"`
			Category       string   `json:"category"`
			Prompt         string   `json:"prompt"`
			Tools          []string `json:"tools,omitempty"`
			Model          string   `json:"model,omitempty"`
			Skills         []string `json:"skills,omitempty"`
			MCPServers     []string `json:"mcp_servers,omitempty"`
			KnowledgeBases []string `json:"knowledge_bases,omitempty"`
			Connectors     []string `json:"connectors,omitempty"`
			Public         *bool    `json:"public,omitempty"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		name := strings.TrimSpace(req.Name)
		if name == "" || strings.TrimSpace(req.Prompt) == "" {
			writeError(w, http.StatusBadRequest, "name and prompt are required")
			return
		}
		spec := BotSpec{Tools: req.Tools, Model: req.Model, Skills: req.Skills, MCPServers: req.MCPServers, KnowledgeBases: req.KnowledgeBases, Connectors: req.Connectors}
		specJSON, _ := json.Marshal(spec)
		public := true
		if req.Public != nil {
			public = *req.Public
		}
		author := ""
		if p != nil {
			author = p.Email
		}
		t, err := s.db.CreateTemplate(r.Context(), &store.BotTemplate{
			OwnerID: ownerIDOf(p), Name: name, Description: strings.TrimSpace(req.Description), Category: strings.TrimSpace(req.Category),
			Prompt: req.Prompt, Spec: string(specJSON), Author: author, Public: public,
		})
		if err != nil {
			if errors.Is(err, store.ErrConflict) {
				writeError(w, http.StatusConflict, "a template with this name already exists")
				return
			}
			writeError(w, http.StatusInternalServerError, "failed to create template")
			return
		}
		s.audit(r, p, "template.create", "template:"+strconv.FormatInt(t.ID, 10), name)
		writeJSON(w, http.StatusCreated, map[string]any{"template": t})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handleTemplateByID(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "store is not enabled")
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/templates/"), "/")
	parts := strings.Split(rest, "/")
	id, ok := parseID(parts[0])
	if !ok {
		writeError(w, http.StatusNotFound, "template not found")
		return
	}
	t, err := s.db.TemplateByID(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "template not found")
		return
	}
	p := principalFrom(r)
	// Private templates are only accessible to their owner and admins.
	if t.OwnerID != 0 && !s.canManage(p, t.OwnerID) && !t.Public {
		writeError(w, http.StatusForbidden, "not allowed to access this template")
		return
	}
	if len(parts) == 2 && parts[1] == "install" {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		prov, ok := s.handler.(BotProvisioner)
		if !ok {
			writeError(w, http.StatusNotImplemented, "runtime bot provisioning is not available")
			return
		}
		if err := s.checkQuota(r.Context(), p); err != nil {
			msg, status := userFacingError(err)
			writeError(w, status, msg)
			return
		}
		if p != nil && p.UserID > 0 && !isOperator(p) {
			if list, err := s.db.ListDynamicBots(r.Context()); err == nil {
				owned := 0
				for _, d := range list {
					if d.OwnerID == p.UserID {
						owned++
					}
				}
				if owned >= maxDynamicBotsPerUser {
					writeError(w, http.StatusForbidden, "dynamic bot limit reached")
					return
				}
			}
		}
		var req struct {
			Name string `json:"name"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)
		var spec BotSpec
		if t.Spec != "" {
			_ = json.Unmarshal([]byte(t.Spec), &spec)
		}
		spec.Prompt = t.Prompt
		spec.OwnerID = ownerIDOf(p)
		if strings.TrimSpace(req.Name) != "" {
			spec.Name = req.Name
		} else if spec.Name == "" {
			spec.Name = t.Name
		}
		name, err := prov.ProvisionBot(r.Context(), spec)
		if err != nil {
			s.log.Warn("template install failed", "template", t.ID, "err", err)
			msg := err.Error()
			switch {
			case strings.Contains(msg, "already exists"):
				writeError(w, http.StatusConflict, "a bot with this name already exists")
			case strings.Contains(msg, "invalid bot name"):
				writeError(w, http.StatusBadRequest, "invalid bot name")
			default:
				writeError(w, http.StatusInternalServerError, "failed to provision bot")
			}
			return
		}
		s.db.IncrementTemplateInstalls(r.Context(), t.ID)
		s.audit(r, p, "template.install", "template:"+strconv.FormatInt(t.ID, 10), "bot="+name)
		writeJSON(w, http.StatusOK, map[string]any{"bot": name})
		return
	}
	if len(parts) > 1 {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"template": t})
	case http.MethodPut, http.MethodPatch:
		if !s.canManage(p, t.OwnerID) {
			writeError(w, http.StatusForbidden, "not allowed to edit this template")
			return
		}
		var req struct {
			Name           *string   `json:"name"`
			Description    *string   `json:"description"`
			Category       *string   `json:"category"`
			Prompt         *string   `json:"prompt"`
			Tools          *[]string `json:"tools"`
			Model          *string   `json:"model"`
			Skills         *[]string `json:"skills"`
			MCPServers     *[]string `json:"mcp_servers"`
			KnowledgeBases *[]string `json:"knowledge_bases"`
			Connectors     *[]string `json:"connectors"`
			Public         *bool     `json:"public"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		if req.Name != nil {
			t.Name = strings.TrimSpace(*req.Name)
		}
		if req.Description != nil {
			t.Description = strings.TrimSpace(*req.Description)
		}
		if req.Category != nil {
			t.Category = strings.TrimSpace(*req.Category)
		}
		if req.Prompt != nil {
			t.Prompt = *req.Prompt
		}
		if req.Public != nil {
			t.Public = *req.Public
		}
		if t.Name == "" || strings.TrimSpace(t.Prompt) == "" {
			writeError(w, http.StatusBadRequest, "name and prompt are required")
			return
		}
		if req.Tools != nil || req.Model != nil || req.Skills != nil || req.MCPServers != nil || req.KnowledgeBases != nil || req.Connectors != nil {
			specMap := map[string]any{}
			if strings.TrimSpace(t.Spec) != "" {
				_ = json.Unmarshal([]byte(t.Spec), &specMap)
			}
			if specMap == nil {
				specMap = map[string]any{}
			}
			if req.Model != nil {
				specMap["model"] = strings.TrimSpace(*req.Model)
			}
			if req.Tools != nil {
				specMap["tools"] = *req.Tools
			}
			if req.Skills != nil {
				specMap["skills"] = *req.Skills
			}
			if req.MCPServers != nil {
				specMap["mcp_servers"] = *req.MCPServers
			}
			if req.KnowledgeBases != nil {
				specMap["knowledge_bases"] = *req.KnowledgeBases
			}
			if req.Connectors != nil {
				specMap["connectors"] = *req.Connectors
			}
			raw, err := json.Marshal(specMap)
			if err != nil {
				writeError(w, http.StatusBadRequest, "invalid template spec")
				return
			}
			t.Spec = string(raw)
		}
		if err := s.db.UpdateTemplate(r.Context(), t); err != nil {
			if strings.Contains(strings.ToUpper(err.Error()), "UNIQUE") {
				writeError(w, http.StatusConflict, "a template with this name already exists")
				return
			}
			writeError(w, http.StatusInternalServerError, "failed to update template")
			return
		}
		s.audit(r, p, "template.update", "template:"+strconv.FormatInt(t.ID, 10), t.Name)
		writeJSON(w, http.StatusOK, map[string]any{"template": t})
	case http.MethodDelete:
		if !s.canManage(p, t.OwnerID) || (t.OwnerID == 0 && p != nil && !p.IsAdmin()) {
			writeError(w, http.StatusForbidden, "not allowed to delete this template")
			return
		}
		if err := s.db.DeleteTemplate(r.Context(), id); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to delete template")
			return
		}
		s.audit(r, p, "template.delete", "template:"+strconv.FormatInt(t.ID, 10), "")
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// --- OIDC SSO ---------------------------------------------------------------

func (s *HTTPServer) handleAuthProviders(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	resp := map[string]any{"password": true, "sso": map[string]any{"enabled": false}, "saml": map[string]any{"enabled": false}}
	if s.opts.OIDC != nil && s.opts.OIDC.Enabled() {
		resp["sso"] = map[string]any{"enabled": true, "label": s.opts.OIDC.Label(), "login_url": "/api/auth/oidc/start"}
	}
	if s.samlProviderEnabled() {
		label := strings.TrimSpace(s.opts.SAML.Label)
		if label == "" {
			label = "SAML 单点登录"
		}
		resp["saml"] = map[string]any{"enabled": true, "label": label, "login_url": "/api/auth/saml/start"}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *HTTPServer) handleOIDCStart(w http.ResponseWriter, r *http.Request) {
	if s.opts.OIDC == nil || !s.opts.OIDC.Enabled() || s.db == nil {
		writeError(w, http.StatusNotFound, "sso is not enabled")
		return
	}
	if ok, retry := s.loginLimiter().Allow("oidc:" + clientIP(r)); !ok {
		w.Header().Set("Retry-After", retryString(retry))
		writeError(w, http.StatusTooManyRequests, "too many attempts, try again later")
		return
	}
	state, nonce := randToken(16), randToken(16)
	s.oauthMu.Lock()
	s.oauthStates[state] = oauthState{Kind: "oidc", Nonce: nonce, Expires: time.Now().Add(10 * time.Minute)}
	s.oauthMu.Unlock()
	redirect := s.opts.OIDC.ConfigRedirectURL()
	if redirect == "" {
		redirect = s.publicBase(r) + "/api/auth/oidc/callback"
	}
	authURL, err := s.opts.OIDC.AuthURL(r.Context(), state, nonce, redirect)
	if err != nil {
		s.log.Error("oidc discovery failed", "err", err)
		writeError(w, http.StatusBadGateway, "identity provider is unavailable")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "mb_oidc_state", Value: state, Path: "/", MaxAge: 600, HttpOnly: true, Secure: requestIsHTTPS(r), SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, authURL, http.StatusFound)
}

func (s *HTTPServer) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	if s.opts.OIDC == nil || !s.opts.OIDC.Enabled() || s.db == nil {
		writeError(w, http.StatusNotFound, "sso is not enabled")
		return
	}
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		writeError(w, http.StatusBadRequest, "sso login denied: "+e)
		return
	}
	state, code := q.Get("state"), q.Get("code")
	cookie, _ := r.Cookie("mb_oidc_state")
	if state == "" || code == "" || cookie == nil || cookie.Value != state {
		writeError(w, http.StatusBadRequest, "invalid sso state")
		return
	}
	s.oauthMu.Lock()
	st, ok := s.oauthStates[state]
	if ok {
		delete(s.oauthStates, state)
	}
	s.oauthMu.Unlock()
	if !ok || st.Kind != "oidc" || time.Now().After(st.Expires) {
		writeError(w, http.StatusBadRequest, "expired sso state")
		return
	}
	redirect := s.opts.OIDC.ConfigRedirectURL()
	if redirect == "" {
		redirect = s.publicBase(r) + "/api/auth/oidc/callback"
	}
	ident, err := s.opts.OIDC.Exchange(r.Context(), code, redirect, st.Nonce)
	if err != nil {
		s.log.Error("oidc exchange failed", "err", err)
		writeError(w, http.StatusBadGateway, "sso authentication failed")
		return
	}
	if !s.opts.OIDC.AllowedDomain(ident.Email) {
		writeError(w, http.StatusForbidden, "email domain is not allowed")
		return
	}
	u, err := s.db.UserByOIDCSub(r.Context(), ident.Subject)
	if errors.Is(err, store.ErrNotFound) {
		if existing, e2 := s.db.UserByEmail(r.Context(), ident.Email); e2 == nil {
			if existing.PasswordHash != "" {
				// Link SSO to an existing password account with the same email.
				_ = s.db.LinkOIDC(r.Context(), existing.ID, ident.Subject)
			}
			u = existing
		} else if s.opts.OIDC.AutoProvisionEnabled() {
			count, _ := s.db.CountUsers(r.Context())
			role := "user"
			if count == 0 {
				role = "admin"
			}
			plan := s.opts.DefaultPlan
			if plan == "" {
				plan = "free"
			}
			name := ident.Name
			if name == "" {
				name = strings.SplitN(ident.Email, "@", 2)[0]
			}
			created, cerr := s.db.CreateOIDCUser(r.Context(), ident.Email, name, ident.Subject, role, plan)
			if cerr != nil {
				s.log.Error("oidc provision failed", "err", cerr)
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
	http.SetCookie(w, &http.Cookie{Name: "mb_oidc_state", Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	s.audit(r, &Principal{UserID: u.ID, Email: u.Email}, "auth.sso.login", "user:"+u.Email, ident.Subject)
	http.Redirect(w, r, "/", http.StatusFound)
}

// --- PWA --------------------------------------------------------------------

func (s *HTTPServer) handleManifest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/manifest+json")
	_, _ = w.Write([]byte(`{"name":"magic-bot","short_name":"magic-bot","description":"Magic Bot 控制台","start_url":"/","scope":"/","display":"standalone","background_color":"#0f1115","theme_color":"#0f1115","icons":[{"src":"/icon.svg","sizes":"any","type":"image/svg+xml","purpose":"any maskable"}]}`))
}

func (s *HTTPServer) handleServiceWorker(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/javascript")
	w.Header().Set("Service-Worker-Allowed", "/")
	_, _ = w.Write([]byte(`self.addEventListener('install',e=>self.skipWaiting());self.addEventListener('activate',e=>self.clients.claim());self.addEventListener('fetch',e=>{if(e.request.method!=='GET')return;const u=new URL(e.request.url);if(u.origin!==self.location.origin)return;e.respondWith(fetch(e.request).catch(()=>caches.match(e.request)));});`))
}

func (s *HTTPServer) handleIcon(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 512 512"><defs><linearGradient id="g" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="#3b6cf6"/><stop offset="1" stop-color="#7a5cff"/></linearGradient></defs><rect width="512" height="512" rx="112" fill="url(#g)"/><path d="M126 372V140h62l68 106 68-106h62v232h-56V232l-74 112-74-112v140z" fill="#fff"/></svg>`))
}
