package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/magicwubiao/magic-bot/internal/notify"
	"github.com/magicwubiao/magic-bot/internal/schedule"
)

// notificationTarget maps a principal to its notification inbox key.
func notificationTarget(p *Principal) string {
	if p != nil && p.UserID > 0 {
		return "u" + strconv.FormatInt(p.UserID, 10)
	}
	return "operator"
}

// reminderOwned reports whether p may view/cancel the reminder job.
func reminderOwned(p *Principal, j schedule.Job) bool {
	if isOperator(p) {
		return true
	}
	target := notify.TargetForChannel(j.Platform, j.ChannelID)
	return target != "" && target == notificationTarget(p)
}

func (s *HTTPServer) handleNotifications(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.opts.Notifications == nil {
		writeJSON(w, http.StatusOK, map[string]any{"notifications": []notify.Notification{}, "unread": 0})
		return
	}
	list, unread := s.opts.Notifications.List(notificationTarget(principalFrom(r)))
	writeJSON(w, http.StatusOK, map[string]any{"notifications": list, "unread": unread})
}

func (s *HTTPServer) handleNotificationsRead(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.opts.Notifications != nil {
		s.opts.Notifications.MarkRead(notificationTarget(principalFrom(r)))
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleNotificationItem serves DELETE /api/notifications/{id} (remove one)
// and POST /api/notifications/{id}/read (mark one read).
func (s *HTTPServer) handleNotificationItem(w http.ResponseWriter, r *http.Request) {
	if s.opts.Notifications == nil {
		writeError(w, http.StatusNotImplemented, "notifications are not enabled")
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/notifications/"), "/")
	parts := strings.Split(rest, "/")
	id := parts[0]
	if id == "" {
		writeError(w, http.StatusNotFound, "notification not found")
		return
	}
	target := notificationTarget(principalFrom(r))
	if len(parts) == 2 && parts[1] == "read" {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if !s.opts.Notifications.MarkReadID(target, id) {
			writeError(w, http.StatusNotFound, "notification not found")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
		return
	}
	if len(parts) != 1 {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	if r.Method != http.MethodDelete {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.opts.Notifications.Delete(target, id) {
		writeError(w, http.StatusNotFound, "notification not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func (s *HTTPServer) handleNotificationsStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.opts.Notifications == nil {
		writeError(w, http.StatusNotImplemented, "notifications are not enabled")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported by server")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")

	target := notificationTarget(principalFrom(r))
	ch, cancel := s.opts.Notifications.Subscribe(target)
	defer cancel()

	_, unread := s.opts.Notifications.List(target)
	fmt.Fprintf(w, "event: ready\ndata: {\"unread\":%d}\n\n", unread)
	flusher.Flush()

	keepalive := time.NewTicker(25 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		case n, ok := <-ch:
			if !ok {
				return
			}
			b, err := json.Marshal(n)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "event: notification\ndata: %s\n\n", b)
			flusher.Flush()
		}
	}
}

func (s *HTTPServer) handleReminders(w http.ResponseWriter, r *http.Request) {
	if s.opts.Scheduler == nil {
		writeError(w, http.StatusNotImplemented, "reminders are not enabled")
		return
	}
	p := principalFrom(r)
	switch r.Method {
	case http.MethodGet:
		all := s.opts.Scheduler.ListAll()
		out := make([]schedule.Job, 0, len(all))
		for _, j := range all {
			if reminderOwned(p, j) {
				out = append(out, j)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"reminders": out})
	case http.MethodPost:
		var req struct {
			Text string `json:"text"`
			When string `json:"when"`
			Bot  string `json:"bot"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		req.Text = strings.TrimSpace(req.Text)
		if req.Text == "" {
			writeError(w, http.StatusBadRequest, "text is required")
			return
		}
		botName := s.resolveBotName(req.Bot)
		if !s.canUseBot(r, botName) {
			writeError(w, http.StatusForbidden, "not allowed to use this bot")
			return
		}
		now := time.Now()
		due, err := schedule.ParseWhen(req.When, now)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if !due.After(now) {
			writeError(w, http.StatusBadRequest, "time must be in the future")
			return
		}
		channel := "http:" + notificationTarget(p) + ":console"
		job, err := s.opts.Scheduler.Add(botName, "http", channel, req.Text, due)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"reminder": job})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handleReminderByID(w http.ResponseWriter, r *http.Request) {
	if s.opts.Scheduler == nil {
		writeError(w, http.StatusNotImplemented, "reminders are not enabled")
		return
	}
	if r.Method != http.MethodDelete && r.Method != http.MethodPatch && r.Method != http.MethodPut {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/api/reminders/")
	id = strings.TrimSpace(id)
	if id == "" || strings.Contains(id, "/") {
		writeError(w, http.StatusBadRequest, "invalid reminder id")
		return
	}
	p := principalFrom(r)
	var target *schedule.Job
	for _, j := range s.opts.Scheduler.ListAll() {
		if j.ID == id {
			jj := j
			target = &jj
			break
		}
	}
	if target == nil {
		writeError(w, http.StatusNotFound, "reminder not found")
		return
	}
	if !reminderOwned(p, *target) {
		writeError(w, http.StatusForbidden, "not allowed to manage this reminder")
		return
	}
	if r.Method == http.MethodDelete {
		s.opts.Scheduler.CancelAny(id)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	var req struct {
		Text string `json:"text"`
		When string `json:"when"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	text := strings.TrimSpace(req.Text)
	if text == "" {
		text = target.Text
	}
	var due time.Time
	if strings.TrimSpace(req.When) != "" {
		now := time.Now()
		parsed, err := schedule.ParseWhen(req.When, now)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if !parsed.After(now) {
			writeError(w, http.StatusBadRequest, "time must be in the future")
			return
		}
		due = parsed
	}
	job, ok := s.opts.Scheduler.Update(id, text, due)
	if !ok {
		writeError(w, http.StatusNotFound, "reminder not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"reminder": job})
}
