// Package errs defines classified application errors so the core can tell the
// gateway what kind of failure happened and the gateway can map each kind to
// an appropriate user-facing message and HTTP status.
package errs

import (
	"errors"
	"fmt"
)

// Kind classifies an application error.
type Kind string

const (
	// Quota means a usage limit (e.g. daily tokens) was exceeded.
	Quota Kind = "quota"
	// InputTooLong means the user message exceeds the configured limit.
	InputTooLong Kind = "input_too_long"
	// RateLimited means the caller sent requests too quickly.
	RateLimited Kind = "rate_limited"
	// Unavailable means an upstream dependency failed or timed out.
	Unavailable Kind = "unavailable"
	// BadRequest means the request was invalid.
	BadRequest Kind = "bad_request"
	// Blocked means content moderation rejected the input or output.
	Blocked Kind = "blocked"
)

// Error carries a kind, an internal message and an optional wrapped cause.
// Its message is meant for logs, not for end users.
type Error struct {
	Kind    Kind
	Message string
	Err     error
}

// Error implements error.
func (e *Error) Error() string {
	if e.Err != nil && e.Message != "" {
		return fmt.Sprintf("%s: %s: %v", e.Kind, e.Message, e.Err)
	}
	if e.Err != nil {
		return fmt.Sprintf("%s: %v", e.Kind, e.Err)
	}
	return fmt.Sprintf("%s: %s", e.Kind, e.Message)
}

// Unwrap exposes the wrapped cause to errors.Is / errors.As.
func (e *Error) Unwrap() error { return e.Err }

// E builds a classified error.
func E(kind Kind, format string, args ...any) *Error {
	return &Error{Kind: kind, Message: fmt.Sprintf(format, args...)}
}

// Wrap attaches a kind to an existing error.
func Wrap(kind Kind, err error) *Error {
	return &Error{Kind: kind, Err: err}
}

// KindOf returns the kind of err, or "" when err is not classified.
func KindOf(err error) Kind {
	if err == nil {
		return ""
	}
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return ""
}

// HasKind reports whether err is classified as kind.
func HasKind(err error, kind Kind) bool { return KindOf(err) == kind }
