package gateway

import (
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/magicwubiao/magic-bot/internal/workspace"
)

const (
	workspaceAPIMaxRead  = 2 << 20 // 2 MiB read limit for API downloads
	workspaceAPIMaxWrite = 2 << 20 // 2 MiB write limit for API uploads
	workspaceAPIMaxList  = 500
)

// botVisibleTo reports whether p may see metadata for b. Private dynamic bots
// are only visible to their owner and to admins/operators.
func (s *HTTPServer) botVisibleTo(p *Principal, b BotInfo) bool {
	if b.OwnerID == 0 {
		return true
	}
	if p == nil || p.IsAdmin() || p.Source == "static" || p.Source == "anonymous" {
		return true
	}
	return p.UserID > 0 && p.UserID == b.OwnerID
}

func (s *HTTPServer) findBot(name string) (BotInfo, bool) {
	if bl, ok := s.handler.(BotLister); ok {
		for _, b := range bl.ListBots() {
			if b.Name == name {
				return b, true
			}
		}
		return BotInfo{}, false
	}
	return BotInfo{Name: name}, true
}

// reservedWorkspacePath hides internal workspace state (browser cookie jar).
func reservedWorkspacePath(rel string) bool {
	clean := strings.TrimLeft(strings.ReplaceAll(strings.TrimSpace(rel), "\\", "/"), "/")
	return clean == ".browser" || strings.HasPrefix(clean, ".browser/")
}

func validWorkspaceRel(rel string) bool {
	rel = strings.TrimSpace(rel)
	return rel != "" && rel != "." && rel != "/"
}

// handleWorkspaces lists bots that expose a managed workspace.
func (s *HTTPServer) handleWorkspaces(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.opts.WorkspaceResolver == nil {
		writeError(w, http.StatusNotImplemented, "workspaces are not available")
		return
	}
	p := principalFrom(r)
	type workspaceInfo struct {
		Bot     string `json:"bot"`
		Model   string `json:"model,omitempty"`
		Default bool   `json:"default"`
	}
	out := []workspaceInfo{}
	if bl, ok := s.handler.(BotLister); ok {
		for _, b := range bl.ListBots() {
			if !s.botVisibleTo(p, b) || !s.canUseBot(r, b.Name) {
				continue
			}
			if s.opts.WorkspaceResolver(b.Name) == nil {
				continue
			}
			out = append(out, workspaceInfo{Bot: b.Name, Model: b.Model, Default: b.Default})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"workspaces": out})
}

// handleWorkspace serves the per-bot workspace file API:
//
//	GET    /api/workspaces/{bot}/files?path=[dir]        list a directory
//	GET    /api/workspaces/{bot}/files/{path}            download a file
//	POST   /api/workspaces/{bot}/files                   write JSON {path, content}
//	PUT    /api/workspaces/{bot}/files/{path}            write file content
//	DELETE /api/workspaces/{bot}/files/{path}[?recursive=1] delete
func (s *HTTPServer) handleWorkspace(w http.ResponseWriter, r *http.Request) {
	if s.opts.WorkspaceResolver == nil {
		writeError(w, http.StatusNotImplemented, "workspaces are not available")
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/workspaces/")
	if rest == "" {
		writeError(w, http.StatusNotFound, "workspace not found")
		return
	}
	bot := rest
	tail := ""
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		bot, tail = rest[:i], strings.TrimPrefix(rest[i+1:], "/")
	}
	if bot == "" {
		writeError(w, http.StatusNotFound, "workspace not found")
		return
	}
	p := principalFrom(r)
	if _, ok := s.findBot(bot); !ok {
		writeError(w, http.StatusNotFound, "bot not found")
		return
	}
	if p != nil {
		if b, ok := s.findBot(bot); ok && !s.botVisibleTo(p, b) {
			writeError(w, http.StatusForbidden, "not allowed to access this workspace")
			return
		}
	}
	if !s.canUseBot(r, bot) {
		writeError(w, http.StatusForbidden, "not allowed to access this workspace")
		return
	}
	ws := s.opts.WorkspaceResolver(bot)
	if ws == nil {
		writeError(w, http.StatusNotFound, "workspace not found for bot")
		return
	}

	switch {
	case tail == "" || tail == "files":
		s.handleWorkspaceRoot(w, r, ws)
	case tail == "dirs":
		s.handleWorkspaceMkdir(w, r, ws)
	case tail == "rename":
		s.handleWorkspaceRename(w, r, ws)
	case strings.HasPrefix(tail, "files/"):
		rel := strings.TrimPrefix(tail, "files/")
		s.handleWorkspacePath(w, r, ws, rel)
	default:
		writeError(w, http.StatusNotFound, "not found")
	}
}

// handleWorkspaceRoot handles directory listing and path-in-body writes.
func (s *HTTPServer) handleWorkspaceRoot(w http.ResponseWriter, r *http.Request, ws *workspace.Workspace) {
	switch r.Method {
	case http.MethodGet:
		rel := strings.TrimSpace(r.URL.Query().Get("path"))
		s.writeWorkspaceListing(w, r, ws, rel)
	case http.MethodPost:
		if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
			var req workspaceWriteRequest
			if !s.decodeJSONLimit(w, r, &req, workspaceAPIMaxWrite+64<<10) {
				return
			}
			path := strings.TrimSpace(req.Path)
			if !validWorkspaceRel(path) {
				writeError(w, http.StatusBadRequest, "path is required")
				return
			}
			data, ok := s.decodeWorkspaceContent(w, req)
			if !ok {
				return
			}
			s.saveWorkspaceFile(w, r, ws, path, data, req.Append)
			return
		}
		rel := strings.TrimSpace(r.URL.Query().Get("path"))
		if !validWorkspaceRel(rel) {
			writeError(w, http.StatusBadRequest, "path is required")
			return
		}
		data, ok := s.readWorkspaceRawBody(w, r)
		if !ok {
			return
		}
		s.saveWorkspaceFile(w, r, ws, rel, data, false)
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

type workspaceWriteRequest struct {
	Path          string  `json:"path"`
	Content       *string `json:"content"`
	ContentBase64 *string `json:"content_base64"`
	Append        bool    `json:"append"`
}

func (s *HTTPServer) decodeWorkspaceContent(w http.ResponseWriter, req workspaceWriteRequest) ([]byte, bool) {
	switch {
	case req.ContentBase64 != nil:
		data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(*req.ContentBase64))
		if err != nil {
			data, err = base64.RawStdEncoding.DecodeString(strings.TrimSpace(*req.ContentBase64))
		}
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid base64 content")
			return nil, false
		}
		return data, true
	case req.Content != nil:
		return []byte(*req.Content), true
	default:
		writeError(w, http.StatusBadRequest, "content is required")
		return nil, false
	}
}

func (s *HTTPServer) readWorkspaceRawBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, workspaceAPIMaxWrite+1))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "content too large")
			return nil, false
		}
		writeError(w, http.StatusBadRequest, "failed to read request body")
		return nil, false
	}
	if len(data) > workspaceAPIMaxWrite {
		writeError(w, http.StatusRequestEntityTooLarge, "content too large")
		return nil, false
	}
	return data, true
}

func (s *HTTPServer) writeWorkspaceListing(w http.ResponseWriter, r *http.Request, ws *workspace.Workspace, rel string) {
	if rel != "" && reservedWorkspacePath(rel) {
		writeError(w, http.StatusForbidden, "reserved workspace path")
		return
	}
	entries, err := ws.List(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, http.StatusNotFound, "path not found")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if rel == "" || rel == "." {
		filtered := entries[:0]
		for _, e := range entries {
			if e.Name == ".browser" {
				continue
			}
			filtered = append(filtered, e)
		}
		entries = filtered
	}
	if len(entries) > workspaceAPIMaxList {
		entries = entries[:workspaceAPIMaxList]
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": strings.Trim(rel, "/"), "entries": entries})
}

func (s *HTTPServer) handleWorkspacePath(w http.ResponseWriter, r *http.Request, ws *workspace.Workspace, rel string) {
	trailingSlash := strings.HasSuffix(r.URL.Path, "/")
	rel = strings.TrimRight(rel, "/")
	if !validWorkspaceRel(rel) || reservedWorkspacePath(rel) || (trailingSlash && r.Method != http.MethodGet) {
		writeError(w, http.StatusBadRequest, "invalid path")
		return
	}
	switch r.Method {
	case http.MethodGet:
		full, err := ws.Resolve(rel)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		info, err := os.Stat(full)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				writeError(w, http.StatusNotFound, "file not found")
				return
			}
			writeError(w, http.StatusInternalServerError, "failed to stat file")
			return
		}
		if info.IsDir() {
			s.writeWorkspaceListing(w, r, ws, rel)
			return
		}
		data, err := ws.ReadBytes(rel, workspaceAPIMaxRead)
		if err != nil {
			if strings.Contains(err.Error(), "exceeds") {
				writeError(w, http.StatusRequestEntityTooLarge, "file too large to read")
				return
			}
			if errors.Is(err, os.ErrNotExist) {
				writeError(w, http.StatusNotFound, "file not found")
				return
			}
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		ct := "application/octet-stream"
		if isLikelyText(data) {
			ct = "text/plain; charset=utf-8"
		}
		if r.URL.Query().Get("download") == "1" || r.URL.Query().Get("download") == "true" {
			ct = "application/octet-stream"
			w.Header().Set("Content-Disposition", `attachment; filename="`+safeFilename(rel)+`"`)
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	case http.MethodPut, http.MethodPost:
		var data []byte
		if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
			var req workspaceWriteRequest
			if !s.decodeJSONLimit(w, r, &req, workspaceAPIMaxWrite+64<<10) {
				return
			}
			if req.Path != "" && strings.Trim(req.Path, "/") != rel {
				writeError(w, http.StatusBadRequest, "path in body does not match URL")
				return
			}
			var ok bool
			data, ok = s.decodeWorkspaceContent(w, req)
			if !ok {
				return
			}
			s.saveWorkspaceFile(w, r, ws, rel, data, req.Append)
			return
		}
		var ok bool
		data, ok = s.readWorkspaceRawBody(w, r)
		if !ok {
			return
		}
		s.saveWorkspaceFile(w, r, ws, rel, data, false)
	case http.MethodDelete:
		recursive := false
		switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("recursive"))) {
		case "1", "true", "yes":
			recursive = true
		}
		if err := ws.Delete(rel, recursive); err != nil {
			switch {
			case errors.Is(err, os.ErrNotExist):
				writeError(w, http.StatusNotFound, "path not found")
			case strings.Contains(err.Error(), "escapes workspace"):
				writeError(w, http.StatusBadRequest, err.Error())
			default:
				writeError(w, http.StatusBadRequest, err.Error())
			}
			return
		}
		s.audit(r, principalFrom(r), "workspace.delete", "workspace:"+rel, "")
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleWorkspaceMkdir creates a directory: POST /api/workspaces/{bot}/dirs.
func (s *HTTPServer) handleWorkspaceMkdir(w http.ResponseWriter, r *http.Request, ws *workspace.Workspace) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Path string `json:"path"`
	}
	if !s.decodeJSON(w, r, &req) {
		return
	}
	rel := strings.Trim(strings.TrimSpace(req.Path), "/")
	if !validWorkspaceRel(rel) || reservedWorkspacePath(rel) {
		writeError(w, http.StatusBadRequest, "invalid path")
		return
	}
	if _, err := ws.Mkdir(rel); err != nil {
		if strings.Contains(err.Error(), "escapes workspace") {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to create directory")
		return
	}
	s.audit(r, principalFrom(r), "workspace.mkdir", "workspace:"+rel, "")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": rel})
}

// handleWorkspaceRename moves or renames a file/directory:
// POST /api/workspaces/{bot}/rename {from, to}.
func (s *HTTPServer) handleWorkspaceRename(w http.ResponseWriter, r *http.Request, ws *workspace.Workspace) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if !s.decodeJSON(w, r, &req) {
		return
	}
	from := strings.Trim(strings.TrimSpace(req.From), "/")
	to := strings.Trim(strings.TrimSpace(req.To), "/")
	if !validWorkspaceRel(from) || !validWorkspaceRel(to) || reservedWorkspacePath(from) || reservedWorkspacePath(to) {
		writeError(w, http.StatusBadRequest, "invalid path")
		return
	}
	if err := ws.Rename(from, to); err != nil {
		switch {
		case errors.Is(err, os.ErrNotExist):
			writeError(w, http.StatusNotFound, "source path not found")
		case strings.Contains(err.Error(), "escapes workspace"):
			writeError(w, http.StatusBadRequest, err.Error())
		default:
			writeError(w, http.StatusBadRequest, "failed to rename: "+err.Error())
		}
		return
	}
	s.audit(r, principalFrom(r), "workspace.rename", "workspace:"+from, "to="+to)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "from": from, "to": to})
}

func (s *HTTPServer) saveWorkspaceFile(w http.ResponseWriter, r *http.Request, ws *workspace.Workspace, rel string, data []byte, appendMode bool) {
	if !validWorkspaceRel(rel) || reservedWorkspacePath(rel) {
		writeError(w, http.StatusBadRequest, "invalid path")
		return
	}
	if len(data) > workspaceAPIMaxWrite {
		writeError(w, http.StatusRequestEntityTooLarge, "content too large")
		return
	}
	if appendMode {
		if existing, err := ws.ReadBytes(rel, workspaceAPIMaxWrite); err == nil {
			if len(existing)+len(data) > workspaceAPIMaxWrite {
				writeError(w, http.StatusRequestEntityTooLarge, "content too large")
				return
			}
			data = append(existing, data...)
		}
	}
	if _, err := ws.Save(rel, data); err != nil {
		if strings.Contains(err.Error(), "escapes workspace") || strings.Contains(err.Error(), "must be a file") {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to write file")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": strings.TrimLeft(rel, "/"), "size": len(data), "modified": time.Now().UTC()})
}

func isLikelyText(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	sample := data
	if len(sample) > 4096 {
		sample = sample[:4096]
	}
	if !utf8.Valid(sample) {
		return false
	}
	for _, b := range sample {
		if b == 0 {
			return false
		}
	}
	return true
}

func safeFilename(rel string) string {
	name := rel
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Map(func(r rune) rune {
		if r == '"' || r == '\n' || r == '\r' || r == 0 {
			return -1
		}
		return r
	}, name)
	if name == "" {
		return "download"
	}
	return name
}
