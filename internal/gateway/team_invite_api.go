package gateway

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/magicwubiao/magic-bot/internal/auth"
	"github.com/magicwubiao/magic-bot/internal/store"
)

const teamInviteTTL = 7 * 24 * time.Hour

// teamAdminAccess resolves the caller's team and requires owner or admin
// privileges. It writes the error response and returns nil on failure.
func (s *HTTPServer) teamAdminAccess(w http.ResponseWriter, r *http.Request) (*store.Team, *Principal) {
	p := principalFrom(r)
	if p == nil || p.UserID == 0 {
		writeError(w, http.StatusBadRequest, "requires a user account")
		return nil, nil
	}
	team, err := s.db.TeamOfUser(r.Context(), p.UserID)
	if err != nil {
		writeError(w, http.StatusNotFound, "you are not in a team")
		return nil, nil
	}
	if team.OwnerID != p.UserID && !p.IsAdmin() {
		writeError(w, http.StatusForbidden, "team owner required")
		return nil, nil
	}
	return team, p
}

func (s *HTTPServer) handleTeamInvites(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "store is not enabled")
		return
	}
	team, p := s.teamAdminAccess(w, r)
	if team == nil {
		return
	}
	switch r.Method {
	case http.MethodGet:
		invites, err := s.db.ListTeamInvites(r.Context(), team.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to list invites")
			return
		}
		pending := 0
		for _, inv := range invites {
			if inv.AcceptedAt == nil && inv.ExpiresAt.After(time.Now().UTC()) {
				pending++
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"invites": invites, "pending": pending})
	case http.MethodPost:
		var req struct {
			Email string `json:"email"`
			Role  string `json:"role"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		email := auth.NormalizeEmail(req.Email)
		if !auth.ValidEmail(email) {
			writeError(w, http.StatusBadRequest, "a valid email is required")
			return
		}
		role := strings.ToLower(strings.TrimSpace(req.Role))
		if role == "" {
			role = "member"
		}
		if role != "member" && role != "admin" {
			writeError(w, http.StatusBadRequest, "role must be member or admin")
			return
		}
		// Already a member?
		if u, err := s.db.UserByEmail(r.Context(), email); err == nil {
			if members, _ := s.db.TeamMembers(r.Context(), team.ID); members != nil {
				for _, m := range members {
					if m.UserID == u.ID {
						writeError(w, http.StatusConflict, "user is already a team member")
						return
					}
				}
			}
		}
		members, _ := s.db.TeamMembers(r.Context(), team.ID)
		allInvites, _ := s.db.ListTeamInvites(r.Context(), team.ID)
		pending := 0
		for _, inv := range allInvites {
			if inv.AcceptedAt == nil && inv.ExpiresAt.After(time.Now().UTC()) {
				pending++
			}
		}
		if maxSeats := s.planMaxSeats(team.Plan); maxSeats > 0 && len(members)+pending >= maxSeats {
			writeError(w, http.StatusConflict, "team seat limit reached")
			return
		}
		raw, err := auth.NewToken(32)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to create invite token")
			return
		}
		inv := &store.TeamInvite{
			TeamID: team.ID, Email: email, Role: role,
			TokenHash: auth.HashToken(raw), ExpiresAt: time.Now().UTC().Add(teamInviteTTL),
		}
		if err := s.db.CreateTeamInvite(r.Context(), inv); err != nil {
			if errors.Is(err, store.ErrConflict) {
				writeError(w, http.StatusConflict, "an active invite for this email already exists")
				return
			}
			writeError(w, http.StatusInternalServerError, "failed to create invite")
			return
		}
		link := s.publicBase(r) + "/#/accept-invite?token=" + raw
		sent := false
		if s.opts.Mailer != nil {
			subject := "邀请你加入团队 " + team.Name
			body := "你被邀请加入 magic-bot 团队「" + team.Name + "」（角色：" + role + "）。\n\n请在 7 天内打开以下链接接受邀请：\n" + link + "\n"
			if err := s.sendAccountMail(r.Context(), email, subject, body); err != nil {
				s.log.Warn("send team invite email failed", "email", email, "err", err)
			} else {
				sent = true
			}
		}
		s.audit(r, p, "team.invite.create", "team:"+strconv.FormatInt(team.ID, 10), email+" role="+role)
		writeJSON(w, http.StatusCreated, map[string]any{"invite": inv, "invite_url": link, "email_sent": sent})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) planMaxSeats(plan string) int {
	maxSeats := 0
	for _, pl := range s.opts.Plans {
		if strings.EqualFold(pl.ID, plan) {
			maxSeats = pl.MaxSeats
			break
		}
	}
	if maxSeats < 0 {
		return 0
	}
	return maxSeats
}

func (s *HTTPServer) handleTeamInviteByID(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusNotImplemented, "store is not enabled")
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/team/invites/"), "/")
	parts := strings.Split(rest, "/")
	if len(parts) == 1 && parts[0] == "accept" {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.acceptTeamInvite(w, r)
		return
	}
	// Deleting a pending invite (team owner/admin only).
	if r.Method != http.MethodDelete {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	team, p := s.teamAdminAccess(w, r)
	if team == nil {
		return
	}
	id, ok := parseID(parts[0])
	if !ok {
		writeError(w, http.StatusNotFound, "invite not found")
		return
	}
	if err := s.db.DeleteTeamInvite(r.Context(), team.ID, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "invite not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to delete invite")
		return
	}
	s.audit(r, p, "team.invite.delete", "team:"+strconv.FormatInt(team.ID, 10), "invite="+strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *HTTPServer) acceptTeamInvite(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	if p == nil || p.UserID == 0 {
		writeError(w, http.StatusBadRequest, "requires a user account")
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
	inv, err := s.db.TeamInviteByToken(r.Context(), auth.HashToken(token))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid or expired invite")
		return
	}
	u, err := s.db.UserByID(r.Context(), p.UserID)
	if err != nil {
		writeError(w, http.StatusNotFound, "user not found")
		return
	}
	if !strings.EqualFold(u.Email, inv.Email) {
		writeError(w, http.StatusForbidden, "this invite was issued for a different email address")
		return
	}
	if existing, err := s.db.TeamOfUser(r.Context(), p.UserID); err == nil {
		if existing.ID == inv.TeamID {
			writeError(w, http.StatusConflict, "you are already a member of this team")
		} else {
			writeError(w, http.StatusConflict, "you already belong to another team")
		}
		return
	}
	team, err := s.db.TeamByID(r.Context(), inv.TeamID)
	if err != nil {
		writeError(w, http.StatusNotFound, "team not found")
		return
	}
	members, _ := s.db.TeamMembers(r.Context(), team.ID)
	if maxSeats := s.planMaxSeats(team.Plan); maxSeats > 0 && len(members) >= maxSeats {
		writeError(w, http.StatusConflict, "team seat limit reached")
		return
	}
	if _, err := s.db.AcceptTeamInvite(r.Context(), auth.HashToken(token)); err != nil {
		writeError(w, http.StatusBadRequest, "invalid or expired invite")
		return
	}
	if err := s.db.AddTeamMember(r.Context(), team.ID, u.ID, inv.Role); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to join team")
		return
	}
	_ = s.db.SetUserPlan(r.Context(), u.ID, team.Plan)
	s.audit(r, &Principal{UserID: u.ID, Email: u.Email}, "team.invite.accept", "team:"+strconv.FormatInt(team.ID, 10), "role="+inv.Role)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "team_id": team.ID, "role": inv.Role})
}
