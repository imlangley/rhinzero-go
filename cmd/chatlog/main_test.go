package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/diagnostics"

	"github.com/imlangley/rhinzero-go/internal/observability"
)

func TestRunRequiresDir(t *testing.T) {
	var out, errb bytes.Buffer
	if err := run(nil, &out, &errb); err == nil {
		t.Fatal("missing -dir accepted")
	}
}

func TestRunBadTimes(t *testing.T) {
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if err := run([]string{"-dir", dir, "-since", "nope"}, &out, &errb); err == nil {
		t.Fatal("invalid -since accepted")
	}
	out.Reset()
	errb.Reset()
	if err := run([]string{"-dir", dir, "-since", "2026-01-02T00:00:00Z", "-until", "2026-01-01T00:00:00Z"}, &out, &errb); err == nil {
		t.Fatal("-since after -until accepted")
	}
}

func TestRunNegativeLimit(t *testing.T) {
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if err := run([]string{"-dir", dir, "-limit", "-1"}, &out, &errb); err == nil {
		t.Fatal("negative -limit accepted")
	}
}

func TestRunRejectsNonDir(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if err := run([]string{"-dir", file}, &out, &errb); err == nil {
		t.Fatal("regular file accepted as -dir")
	}
}

func TestRunPrintsEventsAndCoverage(t *testing.T) {
	dir := t.TempDir()
	rec, err := diagnostics.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	chat := observability.HashSender("c")
	if err := rec.Append(ctx, diagnostics.Event{Time: time.Now().UTC(), Type: "inbound", Chat: chat, Sender: observability.HashSender("u"), RequestID: "m1", Content: &diagnostics.Content{Text: "hi"}}); err != nil {
		t.Fatal(err)
	}
	if err := rec.Append(ctx, diagnostics.Event{Time: time.Now().UTC(), Type: "outbound", Chat: chat, RequestID: "m1", MessageID: "s1", Outcome: "sent"}); err != nil {
		t.Fatal(err)
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}

	var out, errb bytes.Buffer
	if err := run([]string{"-dir", dir, "-limit", "10"}, &out, &errb); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"type":"inbound"`) {
		t.Fatalf("missing inbound: %s", out.String())
	}
	if !strings.Contains(out.String(), `"type":"outbound"`) {
		t.Fatalf("missing outbound: %s", out.String())
	}
	if !strings.Contains(errb.String(), "coverage:") || !strings.Contains(errb.String(), "matching=") {
		t.Fatalf("missing coverage: %s", errb.String())
	}
}
