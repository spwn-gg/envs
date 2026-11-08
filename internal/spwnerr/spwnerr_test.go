package spwnerr

import (
	"errors"
	"strings"
	"testing"
)

func TestNotImplemented(t *testing.T) {
	err := NotImplemented("up")
	if !errors.Is(err, ErrNotImplemented) {
		t.Fatalf("errors.Is(err, ErrNotImplemented) = false for %v", err)
	}
	if !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("errors.Is(err, errors.ErrUnsupported) = false for %v", err)
	}
	if got := err.Error(); !strings.HasPrefix(got, "spwn: up: not implemented") {
		t.Fatalf("message = %q, want prefix %q", got, "spwn: up: not implemented")
	}
}
