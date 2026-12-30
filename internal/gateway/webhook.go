package gateway

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// webhookServer hosts the callback endpoints of webhook-driven platforms on a
// single listen address.
type webhookServer struct {
	listen   string
	handlers map[string]WebhookHandler
	log      *slog.Logger

	mu  sync.Mutex
	srv *http.Server
}

func newWebhookServer(listen string, handlers []WebhookHandler, logger *slog.Logger) *webhookServer {
	m := make(map[string]WebhookHandler, len(handlers))
	for _, h := range handlers {
		m[h.Path()] = h
	}
	return &webhookServer{listen: listen, handlers: m, log: logger}
}

// Start listens and serves until the server is shut down or ctx ends.
func (s *webhookServer) Start(ctx context.Context) error {
	mux := http.NewServeMux()
	for path, h := range s.handlers {
		h := h
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			status, ct, body := h.HandleRequest(r)
			if ct != "" {
				w.Header().Set("Content-Type", ct)
			}
			w.WriteHeader(status)
			if len(body) > 0 {
				_, _ = w.Write(body)
			}
		})
	}
	srv := &http.Server{
		Addr:              s.listen,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	s.mu.Lock()
	s.srv = srv
	s.mu.Unlock()

	s.log.Info("webhook server listening", "addr", s.listen)
	err := srv.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Shutdown gracefully stops the server.
func (s *webhookServer) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	srv := s.srv
	s.mu.Unlock()
	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
}

// dedupCache remembers recently seen event ids so platform retries are ignored.
// Entries expire after ttl so memory stays bounded even under high traffic.
type dedupCache struct {
	mu   sync.Mutex
	seen map[string]time.Time
	max  int
	ttl  time.Duration
	now  func() time.Time
}

func newDedup(max int) *dedupCache {
	if max <= 0 {
		max = 1024
	}
	return &dedupCache{seen: make(map[string]time.Time), max: max, ttl: 10 * time.Minute, now: time.Now}
}

// SeenBefore records key and reports whether it had been seen already within
// the cache TTL.
func (d *dedupCache) SeenBefore(key string) bool {
	if key == "" {
		return false
	}
	now := d.now()
	d.mu.Lock()
	defer d.mu.Unlock()
	if t, ok := d.seen[key]; ok && now.Sub(t) < d.ttl {
		return true
	}
	if len(d.seen) >= d.max {
		for k, t := range d.seen {
			if now.Sub(t) >= d.ttl {
				delete(d.seen, k)
			}
		}
		// Still full: evict arbitrary entries until there is room.
		for k := range d.seen {
			if len(d.seen) < d.max {
				break
			}
			delete(d.seen, k)
		}
	}
	d.seen[key] = now
	return false
}
