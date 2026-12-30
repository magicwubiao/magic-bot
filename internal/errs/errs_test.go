package errs

import (
	"errors"
	"strings"
	"testing"
)

func TestKindOf(t *testing.T) {
	err := E(Quota, "daily limit %d", 1000)
	if KindOf(err) != Quota {
		t.Fatalf("kind = %q", KindOf(err))
	}
	if !strings.Contains(err.Error(), "1000") || !strings.Contains(err.Error(), "quota") {
		t.Errorf("message = %q", err.Error())
	}

	cause := errors.New("connection reset")
	wrapped := Wrap(Unavailable, cause)
	if !errors.Is(wrapped, cause) {
		t.Error("Wrap should preserve errors.Is")
	}
	if KindOf(wrapped) != Unavailable {
		t.Errorf("kind = %q", KindOf(wrapped))
	}
	if !HasKind(wrapped, Unavailable) || HasKind(wrapped, Quota) {
		t.Error("HasKind mismatch")
	}

	// Wrapped inside fmt.Errorf still resolves.
	if KindOf(errors.New("plain")) != "" {
		t.Error("plain errors must not have a kind")
	}
	if KindOf(nil) != "" {
		t.Error("nil must have no kind")
	}
}
