package gateway

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"
)

const (
	// streamEditInterval is how often the in-progress reply is edited.
	streamEditInterval = 1200 * time.Millisecond
	// streamMaxRunes caps the text shown in a single live-edited message.
	streamMaxRunes = 3800
)

// streamEditor is the platform-specific part of an edit-based streaming sink.
type streamEditor interface {
	// createMessage posts text and returns the platform message id.
	createMessage(ctx context.Context, channelID, text string) (id string, err error)
	// editMessage replaces the text of an existing message.
	editMessage(ctx context.Context, channelID, id, text string) error
	// deliver sends text as one or more new messages (splitting as needed).
	deliver(ctx context.Context, channelID, text string) error
	streamLogger() *slog.Logger
}

// streamTyping is optionally implemented by editors that can show a typing
// indicator while generating.
type streamTyping interface {
	notifyTyping(ctx context.Context, channelID string)
}

// editSink streams partial replies by creating a message on the first flush
// and editing it periodically afterwards. Close finalizes the message, falling
// back to sending a fresh message when the edited one was deleted.
type editSink struct {
	ed         streamEditor
	channelID  string
	interval   time.Duration
	maxRunes   int
	chunkRunes int

	mu        sync.Mutex
	latest    string
	lastText  string
	messageID string
	started   bool

	stopOnce sync.Once
	stopCh   chan struct{}
	doneCh   chan struct{}
}

func newEditSink(ed streamEditor, channelID string, maxRunes, chunkRunes int) *editSink {
	if maxRunes <= 0 {
		maxRunes = streamMaxRunes
	}
	return &editSink{
		ed:         ed,
		channelID:  channelID,
		interval:   streamEditInterval,
		maxRunes:   maxRunes,
		chunkRunes: chunkRunes,
		stopCh:     make(chan struct{}),
		doneCh:     make(chan struct{}),
	}
}

// Update implements StreamSink.
func (s *editSink) Update(_ context.Context, fullText string) {
	s.mu.Lock()
	s.latest = fullText
	start := !s.started
	if start {
		s.started = true
	}
	s.mu.Unlock()

	if start {
		go s.loop()
		if tn, ok := s.ed.(streamTyping); ok {
			tctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			tn.notifyTyping(tctx, s.channelID)
			cancel()
		}
	}
}

func (s *editSink) loop() {
	defer close(s.doneCh)
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.flush()
		}
	}
}

func (s *editSink) flush() {
	s.mu.Lock()
	text := strings.TrimSpace(s.latest)
	if text == "" || text == s.lastText {
		s.mu.Unlock()
		return
	}
	msgID := s.messageID
	s.mu.Unlock()

	display := text
	if r := []rune(display); len(r) > s.maxRunes {
		display = string(r[:s.maxRunes]) + "…"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	if msgID == "" {
		id, err := s.ed.createMessage(ctx, s.channelID, display)
		if err != nil {
			s.ed.streamLogger().Debug("stream create failed", "channel", s.channelID, "err", err)
			return
		}
		s.mu.Lock()
		s.messageID = id
		s.lastText = text
		s.mu.Unlock()
		return
	}
	if err := s.ed.editMessage(ctx, s.channelID, msgID, display); err != nil && !isNotModifiedErr(err) {
		s.ed.streamLogger().Debug("stream edit failed", "channel", s.channelID, "err", err)
		return
	}
	s.mu.Lock()
	s.lastText = text
	s.mu.Unlock()
}

// Close implements StreamSink.
func (s *editSink) Close(ctx context.Context, finalText string) error {
	s.mu.Lock()
	started := s.started
	s.mu.Unlock()
	if started {
		s.stopOnce.Do(func() { close(s.stopCh) })
		<-s.doneCh
	}

	finalText = strings.TrimSpace(finalText)
	if finalText == "" {
		return nil
	}

	s.mu.Lock()
	msgID := s.messageID
	s.mu.Unlock()

	chunkLen := s.chunkRunes
	if chunkLen <= 0 {
		chunkLen = 4000
	}
	if msgID == "" {
		return s.ed.deliver(ctx, s.channelID, finalText)
	}
	chunks := splitText(finalText, chunkLen)
	if err := s.ed.editMessage(ctx, s.channelID, msgID, chunks[0]); err != nil && !isNotModifiedErr(err) {
		// The streamed message may have been deleted; send a fresh copy so
		// the reply still reaches the user.
		return s.ed.deliver(ctx, s.channelID, finalText)
	}
	if len(chunks) > 1 {
		return s.ed.deliver(ctx, s.channelID, strings.Join(chunks[1:], "\n"))
	}
	return nil
}

// isNotModifiedErr reports whether an edit failed only because the content is
// already identical.
func isNotModifiedErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "message is not modified") || strings.Contains(msg, "message_not_modified")
}
