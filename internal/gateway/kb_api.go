package gateway

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/magicwubiao/magic-bot/internal/docgen"
	kbpkg "github.com/magicwubiao/magic-bot/internal/kb"
	"github.com/magicwubiao/magic-bot/internal/store"
)

const maxKBDocumentBytes = 4 << 20

var kbNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

func (s *HTTPServer) canAccessKB(p *Principal, kb *store.KnowledgeBase) bool {
	if p == nil {
		return false
	}
	if p.IsAdmin() {
		return true
	}
	return kb.OwnerID == p.UserID || kb.OwnerID == 0
}

// handleKB serves GET (list) and POST (create) on /api/kb.
func (s *HTTPServer) handleKB(w http.ResponseWriter, r *http.Request) {
	if s.db == nil || s.kb == nil {
		writeError(w, http.StatusNotImplemented, "knowledge base is not enabled")
		return
	}
	p := principalFrom(r)
	switch r.Method {
	case http.MethodGet:
		all := p.IsAdmin()
		list, err := s.db.ListKBs(r.Context(), p.UserID, all)
		if err != nil {
			s.log.Error("list kb failed", "err", err)
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"knowledge_bases": list, "embedding_model": s.kb.EmbeddingModel()})
	case http.MethodPost:
		var req struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		name := strings.TrimSpace(req.Name)
		if !kbNamePattern.MatchString(name) {
			writeError(w, http.StatusBadRequest, "name must be 1-64 characters of letters, digits, '_', '-', '.', starting with a letter or digit")
			return
		}
		if len([]rune(req.Description)) > 500 {
			writeError(w, http.StatusBadRequest, "description is too long")
			return
		}
		owner := p.UserID
		if !p.IsAdmin() && p.UserID == 0 {
			owner = 0
		}
		kb, err := s.kb.CreateKB(r.Context(), owner, name, req.Description)
		if err != nil {
			if errors.Is(err, store.ErrConflict) {
				writeError(w, http.StatusConflict, "a knowledge base with this name already exists")
				return
			}
			s.log.Error("create kb failed", "err", err)
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		s.audit(r, p, "kb.create", "kb:"+kb.Name, "")
		writeJSON(w, http.StatusCreated, map[string]any{"knowledge_base": kb})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleKBByID routes /api/kb/{id}, /api/kb/{id}/documents[/{docID}] and
// /api/kb/{id}/search.
func (s *HTTPServer) handleKBByID(w http.ResponseWriter, r *http.Request) {
	if s.db == nil || s.kb == nil {
		writeError(w, http.StatusNotImplemented, "knowledge base is not enabled")
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/kb/"), "/")
	parts := strings.Split(rest, "/")
	id, ok := parseID(parts[0])
	if !ok {
		writeError(w, http.StatusNotFound, "knowledge base not found")
		return
	}
	kb, err := s.db.KBByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "knowledge base not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	p := principalFrom(r)
	if !s.canAccessKB(p, kb) {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	switch {
	case len(parts) == 1:
		s.handleKBOne(w, r, p, kb)
	case len(parts) == 2 && parts[1] == "documents":
		s.handleKBDocuments(w, r, p, kb)
	case len(parts) == 3 && parts[1] == "documents":
		s.handleKBDocumentItem(w, r, p, kb, parts[2])
	case len(parts) == 2 && parts[1] == "search":
		s.handleKBSearch(w, r, kb)
	default:
		writeError(w, http.StatusNotFound, "not found")
	}
}

func (s *HTTPServer) handleKBOne(w http.ResponseWriter, r *http.Request, p *Principal, kb *store.KnowledgeBase) {
	switch r.Method {
	case http.MethodGet:
		docs, err := s.db.ListDocuments(r.Context(), kb.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"knowledge_base": kb, "documents": docs})
	case http.MethodPatch, http.MethodPut:
		var req struct {
			Name        *string `json:"name"`
			Description *string `json:"description"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		name := kb.Name
		desc := kb.Description
		if req.Name != nil {
			name = strings.TrimSpace(*req.Name)
			if name == "" || len([]rune(name)) > 64 {
				writeError(w, http.StatusBadRequest, "name must be 1-64 characters")
				return
			}
		}
		if req.Description != nil {
			desc = strings.TrimSpace(*req.Description)
			if len([]rune(desc)) > 500 {
				writeError(w, http.StatusBadRequest, "description is too long")
				return
			}
		}
		updated, err := s.db.UpdateKB(r.Context(), kb.ID, name, desc)
		if err != nil {
			if errors.Is(err, store.ErrConflict) {
				writeError(w, http.StatusConflict, "a knowledge base with this name already exists")
				return
			}
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusNotFound, "knowledge base not found")
				return
			}
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		s.audit(r, p, "kb.update", "kb:"+updated.Name, "")
		writeJSON(w, http.StatusOK, map[string]any{"knowledge_base": updated})
	case http.MethodDelete:
		if err := s.db.DeleteKB(r.Context(), kb.ID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusNotFound, "knowledge base not found")
				return
			}
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		s.kb.Invalidate()
		s.audit(r, p, "kb.delete", "kb:"+kb.Name, "")
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handleKBDocuments(w http.ResponseWriter, r *http.Request, p *Principal, kb *store.KnowledgeBase) {
	switch r.Method {
	case http.MethodGet:
		docs, err := s.db.ListDocuments(r.Context(), kb.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"documents": docs})
	case http.MethodPost:
		title, mime, content, ok := s.readKBDocument(w, r)
		if !ok {
			return
		}
		doc, err := s.kb.AddDocument(r.Context(), kb.ID, title, mime, content)
		if err != nil {
			switch {
			case errors.Is(err, kbpkg.ErrInvalid):
				msg := strings.TrimPrefix(errors.Unwrap(err).Error(), "invalid input: ")
				if msg == "" {
					msg = err.Error()
				}
				writeError(w, http.StatusBadRequest, msg)
			case errors.Is(err, store.ErrNotFound):
				writeError(w, http.StatusNotFound, "knowledge base not found")
			default:
				s.log.Error("add kb document failed", "err", err)
				writeError(w, http.StatusInternalServerError, "internal server error")
			}
			return
		}
		s.audit(r, p, "kb.document.add", "kb:"+kb.Name, "title="+doc.Title+" chunks="+strconv.Itoa(doc.Chunks))
		writeJSON(w, http.StatusCreated, map[string]any{"document": doc})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// readKBDocument accepts either a JSON body {title, content, mime} or a
// multipart upload (field "file", optional "title").
func (s *HTTPServer) readKBDocument(w http.ResponseWriter, r *http.Request) (title, mime, content string, ok bool) {
	ct := r.Header.Get("Content-Type")
	if strings.HasPrefix(strings.ToLower(ct), "multipart/form-data") {
		r.Body = http.MaxBytesReader(w, r.Body, maxKBDocumentBytes+64*1024)
		if err := r.ParseMultipartForm(maxKBDocumentBytes); err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				writeError(w, http.StatusRequestEntityTooLarge, "document too large")
				return "", "", "", false
			}
			writeError(w, http.StatusBadRequest, "invalid multipart form")
			return "", "", "", false
		}
		file, hdr, err := r.FormFile("file")
		if err != nil {
			writeError(w, http.StatusBadRequest, "file field is required")
			return "", "", "", false
		}
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, maxKBDocumentBytes+1))
		if err != nil {
			writeError(w, http.StatusBadRequest, "cannot read uploaded file")
			return "", "", "", false
		}
		if len(data) > maxKBDocumentBytes {
			writeError(w, http.StatusRequestEntityTooLarge, "document too large (max 4 MiB)")
			return "", "", "", false
		}
		title = strings.TrimSpace(r.FormValue("title"))
		if title == "" {
			title = hdr.Filename
		}
		mime = strings.TrimSpace(hdr.Header.Get("Content-Type"))
		ext := strings.ToLower(filepath.Ext(hdr.Filename))
		binary := looksBinary(data) || ext == ".pdf" || ext == ".docx" || ext == ".xlsx" || ext == ".pptx"
		if binary {
			switch ext {
			case ".pdf", ".docx", ".xlsx", ".pptx":
			default:
				writeError(w, http.StatusUnsupportedMediaType, "unsupported binary document (supported: .pdf, .docx, .xlsx, .pptx)")
				return "", "", "", false
			}
			text, err := docgen.Extract(hdr.Filename, data)
			if err != nil {
				writeError(w, http.StatusBadRequest, "failed to extract document text: "+err.Error())
				return "", "", "", false
			}
			if strings.TrimSpace(text) == "" {
				writeError(w, http.StatusBadRequest, "document contains no extractable text")
				return "", "", "", false
			}
			if mime == "" {
				mime = "application/octet-stream"
			}
			return title, mime, text, true
		}
		if mime == "" {
			mime = "text/plain"
		}
		return title, mime, string(data), true
	}
	var req struct {
		Title   string `json:"title"`
		Content string `json:"content"`
		Mime    string `json:"mime"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxKBDocumentBytes)).Decode(&req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "document too large")
			return "", "", "", false
		}
		writeError(w, http.StatusBadRequest, "invalid json body")
		return "", "", "", false
	}
	if strings.TrimSpace(req.Content) == "" {
		writeError(w, http.StatusBadRequest, "content is required")
		return "", "", "", false
	}
	if req.Mime == "" {
		req.Mime = "text/plain"
	}
	return req.Title, req.Mime, req.Content, true
}

func looksBinary(data []byte) bool {
	n := len(data)
	if n > 512 {
		n = 512
	}
	for _, b := range data[:n] {
		if b == 0 {
			return true
		}
	}
	return false
}

// handleKBDocumentItem serves one document: GET returns its content, PUT/PATCH
// updates title/content (re-chunking and re-embedding), DELETE removes it.
func (s *HTTPServer) handleKBDocumentItem(w http.ResponseWriter, r *http.Request, p *Principal, kb *store.KnowledgeBase, docRaw string) {
	docID, ok := parseID(docRaw)
	if !ok {
		writeError(w, http.StatusNotFound, "document not found")
		return
	}
	switch r.Method {
	case http.MethodGet:
		doc, err := s.db.DocumentByID(r.Context(), kb.ID, docID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusNotFound, "document not found")
				return
			}
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"document": doc})
	case http.MethodPut, http.MethodPatch:
		var req struct {
			Title   *string `json:"title"`
			Content *string `json:"content"`
			Mime    *string `json:"mime"`
		}
		if !s.decodeJSON(w, r, &req) {
			return
		}
		cur, err := s.db.DocumentByID(r.Context(), kb.ID, docID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusNotFound, "document not found")
				return
			}
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		title := cur.Title
		content := cur.Content
		mime := cur.Mime
		if req.Title != nil {
			title = strings.TrimSpace(*req.Title)
			if len([]rune(title)) > 200 {
				writeError(w, http.StatusBadRequest, "title is too long")
				return
			}
		}
		if req.Content != nil {
			content = *req.Content
		}
		if req.Mime != nil {
			mime = strings.TrimSpace(*req.Mime)
		}
		doc, err := s.kb.UpdateDocument(r.Context(), kb.ID, docID, title, mime, content)
		if err != nil {
			switch {
			case errors.Is(err, kbpkg.ErrInvalid):
				msg := strings.TrimPrefix(errors.Unwrap(err).Error(), "invalid input: ")
				if msg == "" {
					msg = err.Error()
				}
				writeError(w, http.StatusBadRequest, msg)
			case errors.Is(err, store.ErrNotFound):
				writeError(w, http.StatusNotFound, "document not found")
			default:
				s.log.Error("update kb document failed", "err", err)
				writeError(w, http.StatusInternalServerError, "internal server error")
			}
			return
		}
		s.audit(r, p, "kb.document.update", "kb:"+kb.Name, "doc="+strconv.FormatInt(docID, 10))
		writeJSON(w, http.StatusOK, map[string]any{"document": doc})
	case http.MethodDelete:
		if err := s.db.DeleteDocument(r.Context(), kb.ID, docID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusNotFound, "document not found")
				return
			}
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		s.kb.Invalidate()
		s.audit(r, p, "kb.document.delete", "kb:"+kb.Name, "doc="+strconv.FormatInt(docID, 10))
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handleKBSearch(w http.ResponseWriter, r *http.Request, kb *store.KnowledgeBase) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Query string `json:"query"`
		TopK  int    `json:"top_k"`
	}
	if !s.decodeJSON(w, r, &req) {
		return
	}
	req.Query = strings.TrimSpace(req.Query)
	if req.Query == "" {
		writeError(w, http.StatusBadRequest, "query is required")
		return
	}
	hits, err := s.kb.Search(r.Context(), []string{kb.Name}, req.Query, req.TopK)
	if err != nil {
		s.log.Error("kb search failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	if hits == nil {
		hits = []kbpkg.Hit{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"hits": hits})
}
