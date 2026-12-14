package media

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

// panicReader fails a test if Read is ever called (proves pre-read rejection).
type panicReader struct{ t *testing.T }

func (p panicReader) Read([]byte) (int, error) {
	p.t.Error("reader used despite a pre-read rejection")
	return 0, errors.New("unreachable")
}

// cancelErrReader cancels ctx during a blocking read and then fails, mimicking
// a network read interrupted by its request context.
type cancelErrReader struct{ cancel context.CancelFunc }

func (c cancelErrReader) Read([]byte) (int, error) {
	c.cancel()
	return 0, errors.New("reader boom")
}

func TestReadPayloadKnownExact(t *testing.T) {
	got, err := ReadPayload(context.Background(), strings.NewReader("hello"), 5, 100)
	if err != nil || string(got) != "hello" {
		t.Fatalf("known exact: got=%q err=%v", got, err)
	}
	if cap(got) != 6 { // declared length + spare byte, one allocation
		t.Fatalf("cap = %d, want exactly contentLength+1 = 6", cap(got))
	}
}

func TestReadPayloadKnownOverCapRejectedBeforeRead(t *testing.T) {
	_, err := ReadPayload(context.Background(), panicReader{t}, 11, 10)
	var size *SizeError
	if !errors.As(err, &size) || size.Minimum || size.Size != 11 || size.Cap != 10 {
		t.Fatalf("declared overflow lost size: %v", err)
	}
	if !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("known over cap err = %v, want ErrPayloadTooLarge", err)
	}
}

func TestReadPayloadEmptyKnown(t *testing.T) {
	got, err := ReadPayload(context.Background(), strings.NewReader(""), 0, 10)
	if err != nil || len(got) != 0 {
		t.Fatalf("empty known: got=%q err=%v", got, err)
	}
	if cap(got) != 1 {
		t.Fatalf("cap = %d, want 1", cap(got))
	}
}

func TestReadPayloadUnknownShort(t *testing.T) {
	got, err := ReadPayload(context.Background(), strings.NewReader("abc"), -1, 10)
	if err != nil || string(got) != "abc" {
		t.Fatalf("unknown short: got=%q err=%v", got, err)
	}
	if cap(got) != 11 { // one buffer, maxBytes+1
		t.Fatalf("cap = %d, want exactly maxBytes+1 = 11", cap(got))
	}
}

func TestReadPayloadUnknownCapExact(t *testing.T) {
	got, err := ReadPayload(context.Background(), strings.NewReader(strings.Repeat("a", 10)), -1, 10)
	if err != nil || len(got) != 10 {
		t.Fatalf("unknown at cap: len=%d err=%v", len(got), err)
	}
}

func TestReadPayloadUnknownOverCap(t *testing.T) {
	_, err := ReadPayload(context.Background(), strings.NewReader(strings.Repeat("a", 11)), -1, 10)
	var size *SizeError
	if !errors.As(err, &size) || !size.Minimum || size.Size != 11 || size.Cap != 10 {
		t.Fatalf("stream overflow lost lower bound: %v", err)
	}
	if !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("unknown over cap err = %v, want ErrPayloadTooLarge", err)
	}
}

func TestReadPayloadUnknownLargeLimitDoesNotReserveCap(t *testing.T) {
	got, err := ReadPayload(context.Background(), strings.NewReader("abc"), -1, MaxDownloadBytes)
	if err != nil || string(got) != "abc" || cap(got) > StreamThresholdBytes {
		t.Fatalf("unknown large limit: len=%d cap=%d err=%v", len(got), cap(got), err)
	}
}

func TestReadPayloadTruncated(t *testing.T) {
	_, err := ReadPayload(context.Background(), strings.NewReader("abc"), 5, 100)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated err = %v, want io.ErrUnexpectedEOF", err)
	}
}

func TestReadPayloadGrewPastDeclared(t *testing.T) {
	_, err := ReadPayload(context.Background(), strings.NewReader("abcd"), 3, 10)
	if err == nil || !strings.Contains(err.Error(), "grew past declared") {
		t.Fatalf("growth err = %v, want a growth error", err)
	}
}

func TestReadPayloadContextCanceledAtEntry(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ReadPayload(ctx, panicReader{t}, -1, 10); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled entry err = %v, want context.Canceled", err)
	}
}

func TestReadPayloadContextCanceledDuringRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := ReadPayload(ctx, cancelErrReader{cancel}, -1, 10)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled during read err = %v, want context.Canceled", err)
	}
}

func TestReadPayloadPreservesReaderCause(t *testing.T) {
	boom := errors.New("reader boom")
	_, err := ReadPayload(context.Background(), errorReader{boom}, -1, 10)
	if !errors.Is(err, boom) {
		t.Fatalf("reader cause err = %v, want %v", err, boom)
	}
}

func TestReadPayloadRejectsNonPositiveMax(t *testing.T) {
	if _, err := ReadPayload(context.Background(), panicReader{t}, -1, 0); err == nil {
		t.Fatal("maxBytes=0 not rejected")
	}
}

type errorReader struct{ err error }

func (e errorReader) Read([]byte) (int, error) { return 0, e.err }
