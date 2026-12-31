// Package schedule persists one-off reminders and fires them when due.
package schedule

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Job is one pending reminder.
type Job struct {
	ID        string    `json:"id"`
	Bot       string    `json:"bot,omitempty"`
	Platform  string    `json:"platform"`
	ChannelID string    `json:"channel_id"`
	Text      string    `json:"text"`
	DueAt     time.Time `json:"due_at"`
	CreatedAt time.Time `json:"created_at"`
}

// DeliverFunc sends a reminder message to a channel.
type DeliverFunc func(ctx context.Context, platform, channelID, text string) error

// Scheduler owns the reminder list and the background firing loop.
type Scheduler struct {
	path     string
	log      *slog.Logger
	deliver  DeliverFunc
	now      func() time.Time
	interval time.Duration

	mu      sync.Mutex
	jobs    []Job
	started bool

	stopOnce sync.Once
	stopCh   chan struct{}
	doneCh   chan struct{}
}

// New loads pending jobs from path (a missing file means no jobs).
func New(path string, logger *slog.Logger) (*Scheduler, error) {
	if path == "" {
		return nil, errors.New("schedule: path is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	s := &Scheduler{
		path:     path,
		log:      logger,
		now:      time.Now,
		interval: time.Second,
		stopCh:   make(chan struct{}),
		doneCh:   make(chan struct{}),
	}
	if err := loadJobs(path, &s.jobs); err != nil {
		return nil, err
	}
	return s, nil
}

// SetDeliver wires the delivery function. Must be called before jobs fire.
func (s *Scheduler) SetDeliver(f DeliverFunc) {
	s.mu.Lock()
	s.deliver = f
	s.mu.Unlock()
}

// Start runs the firing loop until ctx is cancelled or Stop is called.
func (s *Scheduler) Start(ctx context.Context) {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.mu.Unlock()
	go s.loop(ctx)
}

// Stop stops the firing loop and waits for it to exit. Safe to call twice.
func (s *Scheduler) Stop() {
	s.stopOnce.Do(func() { close(s.stopCh) })
	s.mu.Lock()
	started := s.started
	s.mu.Unlock()
	if started {
		<-s.doneCh
	}
}

func (s *Scheduler) loop(ctx context.Context) {
	defer close(s.doneCh)
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.fireDue(ctx)
		}
	}
}

func (s *Scheduler) fireDue(ctx context.Context) {
	now := s.now()
	s.mu.Lock()
	var due, keep []Job
	for _, j := range s.jobs {
		if !j.DueAt.After(now) {
			due = append(due, j)
		} else {
			keep = append(keep, j)
		}
	}
	if len(due) == 0 {
		s.mu.Unlock()
		return
	}
	s.jobs = keep
	deliver := s.deliver
	s.mu.Unlock()

	if err := s.save(); err != nil {
		s.log.Error("save schedules failed", "err", err)
	}
	for _, j := range due {
		j := j
		go s.deliverJob(ctx, deliver, j)
	}
}

func (s *Scheduler) deliverJob(ctx context.Context, deliver DeliverFunc, j Job) {
	if deliver == nil {
		s.log.Warn("reminder dropped: no delivery function", "id", j.ID)
		return
	}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := deliver(dctx, j.Platform, j.ChannelID, "⏰ 提醒："+j.Text); err != nil {
		s.log.Error("reminder delivery failed", "id", j.ID, "platform", j.Platform, "channel", j.ChannelID, "err", err)
		return
	}
	s.log.Info("reminder delivered", "id", j.ID, "platform", j.Platform, "channel", j.ChannelID)
}

// Add schedules a new reminder.
func (s *Scheduler) Add(bot, platform, channelID, text string, dueAt time.Time) (Job, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Job{}, errors.New("reminder text is required")
	}
	if platform == "" || channelID == "" {
		return Job{}, errors.New("reminder target channel is required")
	}
	job := Job{
		ID:        newID(),
		Bot:       bot,
		Platform:  platform,
		ChannelID: channelID,
		Text:      text,
		DueAt:     dueAt,
		CreatedAt: s.now(),
	}
	s.mu.Lock()
	s.jobs = append(s.jobs, job)
	err := s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		return Job{}, err
	}
	s.log.Info("reminder scheduled", "id", job.ID, "due", job.DueAt.Format(time.RFC3339))
	return job, nil
}

// Update changes the text and/or due time of a pending reminder.
func (s *Scheduler) Update(id, text string, dueAt time.Time) (Job, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.jobs {
		if s.jobs[i].ID != id {
			continue
		}
		if strings.TrimSpace(text) != "" {
			s.jobs[i].Text = strings.TrimSpace(text)
		}
		if !dueAt.IsZero() {
			s.jobs[i].DueAt = dueAt
		}
		if err := s.saveLocked(); err != nil {
			s.log.Error("save schedules failed", "err", err)
		}
		return s.jobs[i], true
	}
	return Job{}, false
}

// List returns the pending reminders of one conversation, ordered by due time.
func (s *Scheduler) List(bot, platform, channelID string) []Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Job
	for _, j := range s.jobs {
		if j.Bot == bot && j.Platform == platform && j.ChannelID == channelID {
			out = append(out, j)
		}
	}
	sort.Slice(out, func(i, k int) bool { return out[i].DueAt.Before(out[k].DueAt) })
	return out
}

// Cancel removes a reminder belonging to the given conversation.
func (s *Scheduler) Cancel(id, bot, platform, channelID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, j := range s.jobs {
		if j.ID == id && j.Bot == bot && j.Platform == platform && j.ChannelID == channelID {
			s.jobs = append(s.jobs[:i], s.jobs[i+1:]...)
			if err := s.saveLocked(); err != nil {
				s.log.Error("save schedules failed", "err", err)
			}
			return true
		}
	}
	return false
}

// ListAll returns every pending reminder ordered by due time.
func (s *Scheduler) ListAll() []Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Job, len(s.jobs))
	copy(out, s.jobs)
	sort.Slice(out, func(i, k int) bool { return out[i].DueAt.Before(out[k].DueAt) })
	return out
}

// CancelAny removes a reminder by id regardless of conversation and returns
// the removed job.
func (s *Scheduler) CancelAny(id string) (Job, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, j := range s.jobs {
		if j.ID == id {
			s.jobs = append(s.jobs[:i], s.jobs[i+1:]...)
			if err := s.saveLocked(); err != nil {
				s.log.Error("save schedules failed", "err", err)
			}
			return j, true
		}
	}
	return Job{}, false
}

// ParseWhen accepts a Go duration ("10m", "2h"), RFC3339, common local date
// formats, or "HH:MM" (today, or tomorrow if already past), relative to now.
func ParseWhen(when string, now time.Time) (time.Time, error) {
	w := strings.TrimSpace(when)
	if w == "" {
		return time.Time{}, errors.New("time is required")
	}
	if d, err := time.ParseDuration(w); err == nil {
		if d <= 0 {
			return time.Time{}, errors.New("time must be in the future")
		}
		return now.Add(d), nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02T15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, w, now.Location()); err == nil {
			return t, nil
		}
	}
	if t, err := time.ParseInLocation("15:04", w, now.Location()); err == nil {
		due := time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), 0, 0, now.Location())
		if !due.After(now) {
			due = due.AddDate(0, 0, 1)
		}
		return due, nil
	}
	return time.Time{}, fmt.Errorf("cannot parse time %q: use e.g. 10m, 2h, 15:30, 2026-12-31 09:00 or RFC3339", when)
}

func (s *Scheduler) save() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveLocked()
}

func (s *Scheduler) saveLocked() error {
	jobs := s.jobs
	if jobs == nil {
		jobs = []Job{}
	}
	data, err := json.MarshalIndent(jobs, "", "  ")
	if err != nil {
		return fmt.Errorf("schedule: encode: %w", err)
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("schedule: create dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, "sched-*.tmp")
	if err != nil {
		return fmt.Errorf("schedule: temp file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("schedule: write: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("schedule: close: %w", err)
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return fmt.Errorf("schedule: commit: %w", err)
	}
	return nil
}

func loadJobs(path string, out *[]Job) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("schedule: read %s: %w", path, err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil
	}
	var jobs []Job
	if err := json.Unmarshal(data, &jobs); err != nil {
		return fmt.Errorf("schedule: decode %s: %w", path, err)
	}
	*out = jobs
	return nil
}

func newID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("r-%d", time.Now().UnixNano())
	}
	return "r-" + hex.EncodeToString(b[:])
}
