// Package notify provides an in-process notification hub used by the web
// console (SSE push) for reminders, approvals and routine results.
package notify

import (
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
)

// Notification is one message delivered to a user's console inbox.
type Notification struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Title     string    `json:"title"`
	Body      string    `json:"body,omitempty"`
	Link      string    `json:"link,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// Hub fans notifications out to live SSE subscribers and keeps a bounded
// recent list per user.
type Hub struct {
	log       *slog.Logger
	mu        sync.Mutex
	subs      map[string]map[chan Notification]struct{}
	recent    map[string][]Notification
	readAt    map[string]time.Time
	readIDs   map[string]map[string]bool
	maxRecent int
}

// NewHub creates a notification hub.
func NewHub(logger *slog.Logger) *Hub {
	if logger == nil {
		logger = slog.Default()
	}
	return &Hub{
		log:       logger,
		subs:      make(map[string]map[chan Notification]struct{}),
		recent:    make(map[string][]Notification),
		readAt:    make(map[string]time.Time),
		readIDs:   make(map[string]map[string]bool),
		maxRecent: 100,
	}
}

// Publish records a notification for user and pushes it to live subscribers.
// Delivery never blocks the caller.
func (h *Hub) Publish(user string, n Notification) Notification {
	if h == nil {
		return n
	}
	user = strings.TrimSpace(user)
	if user == "" {
		user = "operator"
	}
	if n.Kind == "" {
		n.Kind = "info"
	}
	if n.Title == "" {
		n.Title = "通知"
	}
	if n.ID == "" {
		n.ID = newID()
	}
	if n.CreatedAt.IsZero() {
		n.CreatedAt = time.Now()
	}
	h.mu.Lock()
	list := append(h.recent[user], n)
	if len(list) > h.maxRecent {
		list = list[len(list)-h.maxRecent:]
	}
	h.recent[user] = list
	subs := make([]chan Notification, 0, len(h.subs[user]))
	for ch := range h.subs[user] {
		subs = append(subs, ch)
	}
	h.mu.Unlock()
	for _, ch := range subs {
		select {
		case ch <- n:
		default:
			// Slow subscriber: drop this event rather than block publishers.
		}
	}
	return n
}

// Subscribe returns a buffered channel of live notifications and an
// unsubscribe function. The channel is closed on unsubscribe.
func (h *Hub) Subscribe(user string) (chan Notification, func()) {
	ch := make(chan Notification, 16)
	if h == nil {
		return ch, func() { close(ch) }
	}
	user = strings.TrimSpace(user)
	if user == "" {
		user = "operator"
	}
	h.mu.Lock()
	if h.subs[user] == nil {
		h.subs[user] = make(map[chan Notification]struct{})
	}
	h.subs[user][ch] = struct{}{}
	h.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			h.mu.Lock()
			if set, ok := h.subs[user]; ok {
				delete(set, ch)
				if len(set) == 0 {
					delete(h.subs, user)
				}
			}
			h.mu.Unlock()
			close(ch)
		})
	}
}

// List returns recent notifications for user (newest last) and the unread
// count (notifications created after the last MarkRead).
func (h *Hub) List(user string) ([]Notification, int) {
	if h == nil {
		return []Notification{}, 0
	}
	user = strings.TrimSpace(user)
	if user == "" {
		user = "operator"
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	src := h.recent[user]
	out := make([]Notification, len(src))
	copy(out, src)
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	readAt := h.readAt[user]
	readSet := h.readIDs[user]
	unread := 0
	for _, n := range out {
		if n.CreatedAt.After(readAt) && !readSet[n.ID] {
			unread++
		}
	}
	return out, unread
}

// MarkRead marks every currently stored notification as read for user.
func (h *Hub) MarkRead(user string) {
	if h == nil {
		return
	}
	user = strings.TrimSpace(user)
	if user == "" {
		user = "operator"
	}
	h.mu.Lock()
	h.readAt[user] = time.Now()
	h.mu.Unlock()
}

// MarkReadID marks one notification as read for user. It reports whether the
// notification exists in the user's inbox.
func (h *Hub) MarkReadID(user, id string) bool {
	if h == nil {
		return false
	}
	user = strings.TrimSpace(user)
	if user == "" {
		user = "operator"
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	found := false
	for _, n := range h.recent[user] {
		if n.ID == id {
			found = true
			break
		}
	}
	if !found {
		return false
	}
	if h.readIDs[user] == nil {
		h.readIDs[user] = make(map[string]bool)
	}
	h.readIDs[user][id] = true
	return true
}

// Delete removes one notification from the user's inbox.
func (h *Hub) Delete(user, id string) bool {
	if h == nil {
		return false
	}
	user = strings.TrimSpace(user)
	if user == "" {
		user = "operator"
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	list := h.recent[user]
	for i, n := range list {
		if n.ID == id {
			h.recent[user] = append(list[:i:i], list[i+1:]...)
			if h.readIDs[user] != nil {
				delete(h.readIDs[user], id)
			}
			return true
		}
	}
	return false
}

// TargetForHTTP extracts the hub target key from an http platform channel id
// (conversation ids look like "http:u<id>:<session>" or "http:<session>").
func TargetForHTTP(channelID string) string {
	s := strings.TrimPrefix(channelID, "http:")
	if strings.HasPrefix(s, "u") {
		if i := strings.IndexByte(s, ':'); i > 1 {
			return s[:i]
		}
	}
	return "operator"
}

// TargetForChannel maps a reminder target (platform + channel id) to a hub
// target, returning "" when the channel is an external platform.
func TargetForChannel(platform, channelID string) string {
	switch platform {
	case "web":
		if strings.TrimSpace(channelID) == "" {
			return "operator"
		}
		return strings.TrimSpace(channelID)
	case "http":
		return TargetForHTTP(channelID)
	default:
		return ""
	}
}

func newID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "n-" + time.Now().Format("20060102150405")
	}
	return "n-" + hex.EncodeToString(b[:])
}
