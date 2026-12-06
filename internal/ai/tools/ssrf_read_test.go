package tools

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/media"
)

// failBody fails if the body is ever read (proves a declared oversize is
// rejected before any buffering).
type failBody struct{ t *testing.T }

func (f failBody) Read([]byte) (int, error) {
	f.t.Error("body read despite a declared Content-Length over the cap")
	return 0, errors.New("unreachable")
}
func (f failBody) Close() error { return nil }

// A declared Content-Length over the cap is refused without touching the body.
func TestSafeFetchDeclaredLengthOverCapNoRead(t *testing.T) {
	client := &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, ContentLength: 100, Body: failBody{t}}, nil
	})}
	_, _, err := SafeFetch(context.Background(), client, "https://93.184.216.34/", 10)
	if !errors.Is(err, media.ErrPayloadTooLarge) {
		t.Fatalf("declared oversize err = %v, want media.ErrPayloadTooLarge", err)
	}
	if !strings.Contains(err.Error(), "tools: response exceeded 10 bytes") {
		t.Fatalf("error text = %q, want existing cap wording preserved", err.Error())
	}
}

// A body shorter than its declared length is a truncation error, not a silent
// partial success.
func TestSafeFetchDeclaredLengthTruncated(t *testing.T) {
	client := &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, ContentLength: 5, Body: respBody("abc")}, nil
	})}
	_, _, err := SafeFetch(context.Background(), client, "https://93.184.216.34/", 10)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated err = %v, want io.ErrUnexpectedEOF", err)
	}
}

// A matching declared length still returns the body unchanged.
func TestSafeFetchDeclaredLengthExact(t *testing.T) {
	client := &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, ContentLength: 5, Body: respBody("hello")}, nil
	})}
	body, _, err := SafeFetch(context.Background(), client, "https://93.184.216.34/", 10)
	if err != nil || string(body) != "hello" {
		t.Fatalf("declared exact: body=%q err=%v", body, err)
	}
}
