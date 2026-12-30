package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/magicwubiao/magic-bot/internal/auth"
	"github.com/magicwubiao/magic-bot/internal/store"
)

const scimUserSchema = "urn:ietf:params:scim:schemas:core:2.0:User"

// scimAuthorized validates the SCIM bearer token. It writes an error response
// and returns false when unauthorized.
func (s *HTTPServer) scimAuthorized(w http.ResponseWriter, r *http.Request) bool {
	if !s.opts.SCIM.Enabled || strings.TrimSpace(s.opts.SCIM.Token) == "" {
		s.scimError(w, http.StatusNotImplemented, "SCIM provisioning is not enabled")
		return false
	}
	raw := strings.TrimSpace(r.Header.Get("Authorization"))
	token := ""
	if strings.HasPrefix(strings.ToLower(raw), "bearer ") {
		token = strings.TrimSpace(raw[7:])
	}
	if token == "" {
		token = strings.TrimSpace(r.Header.Get("X-API-Key"))
	}
	if token == "" || !subtleEqual(token, s.opts.SCIM.Token) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="scim"`)
		s.scimError(w, http.StatusUnauthorized, "invalid SCIM credentials")
		return false
	}
	return true
}

func (s *HTTPServer) scimError(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("Content-Type", "application/scim+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"schemas": []string{"urn:ietf:params:scim:api:messages:2.0:Error"},
		"status":  strconv.Itoa(status),
		"detail":  detail,
	})
}

func (s *HTTPServer) scimJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/scim+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func scimBaseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if p := r.Header.Get("X-Forwarded-Proto"); p != "" {
		scheme = strings.Split(p, ",")[0]
	}
	return scheme + "://" + r.Host
}

func scimUserResource(u *store.User, base string) map[string]any {
	name := strings.TrimSpace(u.Name)
	given, family := name, ""
	if parts := strings.Fields(name); len(parts) > 1 {
		given = parts[0]
		family = strings.Join(parts[1:], " ")
	}
	return map[string]any{
		"schemas":    []string{scimUserSchema},
		"id":         strconv.FormatInt(u.ID, 10),
		"externalId": strconv.FormatInt(u.ID, 10),
		"userName":   u.Email,
		"name": map[string]any{
			"formatted":  name,
			"givenName":  given,
			"familyName": family,
		},
		"displayName": name,
		"emails": []map[string]any{
			{"value": u.Email, "primary": true, "type": "work"},
		},
		"active": u.Status == "active",
		"meta": map[string]any{
			"resourceType": "User",
			"created":      u.CreatedAt.UTC().Format(time.RFC3339),
			"lastModified": u.UpdatedAt.UTC().Format(time.RFC3339),
			"location":     base + "/scim/v2/Users/" + strconv.FormatInt(u.ID, 10),
		},
	}
}

type scimUserPayload struct {
	Schemas     []string `json:"schemas"`
	ID          string   `json:"id"`
	UserName    string   `json:"userName"`
	Password    string   `json:"password"`
	Active      *bool    `json:"active"`
	DisplayName string   `json:"displayName"`
	Name        *struct {
		Formatted  string `json:"formatted"`
		GivenName  string `json:"givenName"`
		FamilyName string `json:"familyName"`
	} `json:"name"`
	Emails []struct {
		Value   string `json:"value"`
		Primary bool   `json:"primary"`
		Type    string `json:"type"`
	} `json:"emails"`
}

func (p *scimUserPayload) email() string {
	for _, e := range p.Emails {
		if strings.TrimSpace(e.Value) != "" {
			return strings.ToLower(strings.TrimSpace(e.Value))
		}
	}
	return strings.ToLower(strings.TrimSpace(p.UserName))
}

func (p *scimUserPayload) name() string {
	if p.Name != nil {
		if f := strings.TrimSpace(p.Name.Formatted); f != "" {
			return f
		}
		if g, f := strings.TrimSpace(p.Name.GivenName), strings.TrimSpace(p.Name.FamilyName); g != "" || f != "" {
			return strings.TrimSpace(g + " " + f)
		}
	}
	if strings.TrimSpace(p.DisplayName) != "" {
		return strings.TrimSpace(p.DisplayName)
	}
	if e := p.email(); e != "" {
		if i := strings.Index(e, "@"); i > 0 {
			return e[:i]
		}
		return e
	}
	return ""
}

// handleSCIMServiceProviderConfig serves GET /scim/v2/ServiceProviderConfig.
func (s *HTTPServer) handleSCIMServiceProviderConfig(w http.ResponseWriter, r *http.Request) {
	if !s.scimAuthorized(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		s.scimError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	s.scimJSON(w, http.StatusOK, map[string]any{
		"schemas":        []string{"urn:ietf:params:scim:schemas:core:2.0:ServiceProviderConfig"},
		"patch":          map[string]any{"supported": true},
		"bulk":           map[string]any{"supported": false, "maxOperations": 0, "maxPayloadSize": 0},
		"filter":         map[string]any{"supported": true, "maxResults": 200},
		"changePassword": map[string]any{"supported": false},
		"sort":           map[string]any{"supported": false},
		"etag":           map[string]any{"supported": false},
		"authenticationSchemes": []map[string]any{
			{"type": "oauthbearertoken", "name": "Bearer Token", "description": "Static SCIM bearer token"},
		},
		"meta": map[string]any{
			"resourceType": "ServiceProviderConfig",
			"location":     scimBaseURL(r) + "/scim/v2/ServiceProviderConfig",
		},
	})
}

// handleSCIMUsers serves /scim/v2/Users (list / create).
func (s *HTTPServer) handleSCIMUsers(w http.ResponseWriter, r *http.Request) {
	if !s.scimAuthorized(w, r) {
		return
	}
	if s.db == nil {
		s.scimError(w, http.StatusNotImplemented, "store is not enabled")
		return
	}
	switch r.Method {
	case http.MethodGet:
		users, err := s.db.ListUsers(r.Context())
		if err != nil {
			s.scimError(w, http.StatusInternalServerError, "failed to list users")
			return
		}
		filter := strings.TrimSpace(r.URL.Query().Get("filter"))
		if filter != "" {
			users = filterSCIMUsers(users, filter)
		}
		total := len(users)
		start := 1
		if v := r.URL.Query().Get("startIndex"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				start = n
			}
		}
		count := 100
		if v := r.URL.Query().Get("count"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				count = n
			}
		}
		if count > 200 {
			count = 200
		}
		from := start - 1
		if from > len(users) {
			from = len(users)
		}
		to := from + count
		if to > len(users) {
			to = len(users)
		}
		base := scimBaseURL(r)
		resources := make([]map[string]any, 0, to-from)
		for _, u := range users[from:to] {
			uu := u
			resources = append(resources, scimUserResource(&uu, base))
		}
		s.scimJSON(w, http.StatusOK, map[string]any{
			"schemas":      []string{"urn:ietf:params:scim:api:messages:2.0:ListResponse"},
			"totalResults": total,
			"startIndex":   start,
			"itemsPerPage": len(resources),
			"Resources":    resources,
		})
	case http.MethodPost:
		var p scimUserPayload
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&p); err != nil {
			s.scimError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		email := p.email()
		if email == "" || !auth.ValidEmail(email) {
			s.scimError(w, http.StatusBadRequest, "a valid userName or email is required")
			return
		}
		password := p.Password
		if password == "" {
			// Unusable random password: SCIM-provisioned users authenticate via
			// SSO or a password-reset flow.
			randTok, _ := auth.NewToken(24)
			password = "scim-" + randTok
		} else if err := auth.ValidatePassword(password); err != nil {
			s.scimError(w, http.StatusBadRequest, err.Error())
			return
		}
		hash, err := auth.HashPassword(password)
		if err != nil {
			s.scimError(w, http.StatusInternalServerError, "failed to hash password")
			return
		}
		role := "user"
		u, err := s.db.CreateUser(r.Context(), email, p.name(), hash, role)
		if err != nil {
			if err == store.ErrConflict {
				s.scimError(w, http.StatusConflict, "userName already exists")
				return
			}
			s.scimError(w, http.StatusInternalServerError, "failed to create user")
			return
		}
		if p.Active != nil && !*p.Active {
			u.Status = "disabled"
			_ = s.db.UpdateUser(r.Context(), u)
		}
		s.audit(r, &Principal{UserID: u.ID, Email: u.Email}, "scim.user.create", "user:"+strconv.FormatInt(u.ID, 10), u.Email)
		s.scimJSON(w, http.StatusCreated, scimUserResource(u, scimBaseURL(r)))
	default:
		s.scimError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleSCIMUserByID serves /scim/v2/Users/{id}.
func (s *HTTPServer) handleSCIMUserByID(w http.ResponseWriter, r *http.Request) {
	if !s.scimAuthorized(w, r) {
		return
	}
	if s.db == nil {
		s.scimError(w, http.StatusNotImplemented, "store is not enabled")
		return
	}
	idStr := strings.Trim(strings.TrimPrefix(r.URL.Path, "/scim/v2/Users/"), "/")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || id <= 0 {
		s.scimError(w, http.StatusNotFound, "user not found")
		return
	}
	u, err := s.db.UserByID(r.Context(), id)
	if err != nil {
		s.scimError(w, http.StatusNotFound, "user not found")
		return
	}
	base := scimBaseURL(r)
	switch r.Method {
	case http.MethodGet:
		s.scimJSON(w, http.StatusOK, scimUserResource(u, base))
	case http.MethodPut, http.MethodPatch:
		if err := s.scimUpdateUser(r, u); err != nil {
			if err == store.ErrConflict {
				s.scimError(w, http.StatusConflict, "userName already exists")
				return
			}
			s.scimError(w, http.StatusBadRequest, err.Error())
			return
		}
		updated, _ := s.db.UserByID(r.Context(), id)
		s.scimJSON(w, http.StatusOK, scimUserResource(updated, base))
	case http.MethodDelete:
		u.Status = "disabled"
		if err := s.db.UpdateUser(r.Context(), u); err != nil {
			s.scimError(w, http.StatusInternalServerError, "failed to disable user")
			return
		}
		s.audit(r, &Principal{UserID: u.ID, Email: u.Email}, "scim.user.disable", "user:"+strconv.FormatInt(u.ID, 10), "")
		w.WriteHeader(http.StatusNoContent)
	default:
		s.scimError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) scimUpdateUser(r *http.Request, u *store.User) error {
	if r.Method == http.MethodPatch {
		var patch struct {
			Schemas    []string `json:"schemas"`
			Operations []struct {
				Op    string `json:"op"`
				Path  string `json:"path"`
				Value any    `json:"value"`
			} `json:"Operations"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&patch); err != nil {
			return fmt.Errorf("invalid PATCH body")
		}
		for _, op := range patch.Operations {
			path := strings.ToLower(strings.TrimSpace(op.Path))
			switch {
			case path == "active":
				if b, ok := op.Value.(bool); ok {
					if b {
						u.Status = "active"
					} else {
						u.Status = "disabled"
					}
				}
			case path == "name.formatted" || path == "displayname":
				if str, ok := op.Value.(string); ok && strings.TrimSpace(str) != "" {
					u.Name = strings.TrimSpace(str)
				}
			case path == "name.givenname":
				if str, ok := op.Value.(string); ok {
					u.Name = strings.TrimSpace(str + " " + lastWord(u.Name))
				}
			case path == "username" || path == "emails":
				email := ""
				if path == "username" {
					if str, ok := op.Value.(string); ok {
						email = strings.ToLower(strings.TrimSpace(str))
					}
				} else if arr, ok := op.Value.([]any); ok {
					for _, it := range arr {
						if m, ok := it.(map[string]any); ok {
							if v, ok := m["value"].(string); ok {
								email = strings.ToLower(strings.TrimSpace(v))
								break
							}
						}
					}
				}
				if email != "" {
					if !auth.ValidEmail(email) {
						return fmt.Errorf("invalid email")
					}
					if err := s.db.SetUserEmail(r.Context(), u.ID, email); err != nil {
						return err
					}
					u.Email = email
				}
			case strings.HasPrefix(path, "emails["):
				if m, ok := op.Value.(map[string]any); ok {
					if v, ok := m["value"].(string); ok {
						email := strings.ToLower(strings.TrimSpace(v))
						if !auth.ValidEmail(email) {
							return fmt.Errorf("invalid email")
						}
						if err := s.db.SetUserEmail(r.Context(), u.ID, email); err != nil {
							return err
						}
						u.Email = email
					}
				}
			case path == "":
				if m, ok := op.Value.(map[string]any); ok {
					if b, ok := m["active"].(bool); ok {
						if b {
							u.Status = "active"
						} else {
							u.Status = "disabled"
						}
					}
				}
			}
		}
		return s.db.UpdateUser(r.Context(), u)
	}
	var p scimUserPayload
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&p); err != nil {
		return fmt.Errorf("invalid JSON body")
	}
	if email := p.email(); email != "" && email != u.Email {
		if !auth.ValidEmail(email) {
			return fmt.Errorf("invalid email")
		}
		if err := s.db.SetUserEmail(r.Context(), u.ID, email); err != nil {
			return err
		}
		u.Email = email
	}
	if n := p.name(); n != "" {
		u.Name = n
	}
	if p.Active != nil {
		if *p.Active {
			u.Status = "active"
		} else {
			u.Status = "disabled"
		}
	}
	return s.db.UpdateUser(r.Context(), u)
}

func lastWord(s string) string {
	parts := strings.Fields(strings.TrimSpace(s))
	if len(parts) <= 1 {
		return ""
	}
	return parts[len(parts)-1]
}

// filterSCIMUsers supports simple "attr eq \"value\"" filters on userName and
// externalId.
func filterSCIMUsers(users []store.User, filter string) []store.User {
	parts := strings.SplitN(filter, " eq ", 2)
	if len(parts) != 2 {
		return users
	}
	attr := strings.ToLower(strings.TrimSpace(parts[0]))
	val := strings.Trim(strings.TrimSpace(parts[1]), `"`)
	val = strings.ToLower(val)
	out := make([]store.User, 0, len(users))
	for _, u := range users {
		switch attr {
		case "username":
			if strings.ToLower(u.Email) == val {
				out = append(out, u)
			}
		case "externalid":
			if strconv.FormatInt(u.ID, 10) == val {
				out = append(out, u)
			}
		case "id":
			if strconv.FormatInt(u.ID, 10) == val {
				out = append(out, u)
			}
		default:
			out = append(out, u)
		}
	}
	return out
}

// handleSCIMGroups serves a minimal read-only /scim/v2/Groups endpoint so IdPs
// that probe groups during provisioning receive a valid empty list.
func (s *HTTPServer) handleSCIMGroups(w http.ResponseWriter, r *http.Request) {
	if !s.scimAuthorized(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		s.scimError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	s.scimJSON(w, http.StatusOK, map[string]any{
		"schemas":      []string{"urn:ietf:params:scim:api:messages:2.0:ListResponse"},
		"totalResults": 0,
		"startIndex":   1,
		"itemsPerPage": 0,
		"Resources":    []any{},
	})
}
