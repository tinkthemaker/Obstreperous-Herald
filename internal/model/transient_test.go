package model

import (
	"errors"
	"fmt"
	"testing"
)

func TestIsTransientSeesThroughWrapping(t *testing.T) {
	cause := errors.New("HTTP 503")
	wrapped := fmt.Errorf("cluster article 7: %w", &TransientError{Err: cause})
	if !IsTransient(wrapped) {
		t.Error("wrapped TransientError is not reported as transient")
	}
	if !errors.Is(wrapped, cause) {
		t.Error("TransientError hides its cause from errors.Is")
	}
	if got, want := wrapped.Error(), "cluster article 7: HTTP 503"; got != want {
		t.Errorf("message = %q, want %q", got, want)
	}
	if IsTransient(cause) || IsTransient(nil) {
		t.Error("plain and nil errors must not be transient")
	}
}
