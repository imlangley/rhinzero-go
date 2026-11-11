package main

import (
	"errors"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/wa"
)

// TestTerminalErrorIsNonZero proves every terminal reason maps to a non-nil
// error, so main exits nonzero and systemd Restart=on-failure owns recovery.
func TestTerminalErrorIsNonZero(t *testing.T) {
	cases := map[string]error{
		"logged_out":    wa.ErrTerminalLoggedOut,
		"replaced":      wa.ErrTerminalReplaced,
		"max_reconnect": wa.ErrTerminalMaxReconnect,
	}
	for reason, want := range cases {
		got := terminalError(reason)
		if got == nil {
			t.Fatalf("terminalError(%q) = nil, want a nonzero exit error", reason)
		}
		if !errors.Is(got, want) {
			t.Fatalf("terminalError(%q) = %v, want %v", reason, got, want)
		}
	}
	// An unknown reason must still be a nonzero exit, never nil.
	if terminalError("something_else") == nil {
		t.Fatal("terminalError(unknown) = nil, want a nonzero exit error")
	}
}
