package tools

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

func TestSanitizeURLErrorPreservesCause(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded, ErrPrivateAddress} {
		err := fmt.Errorf("outer: %w", &url.Error{URL: "https://example.invalid/?key=synthetic-secret", Err: &url.Error{URL: "https://example.invalid/?token=synthetic-secret", Err: cause}})
		got := SanitizeURLError(err)
		if !errors.Is(got, cause) || strings.Contains(got.Error(), "synthetic-secret") || strings.Contains(got.Error(), "example.invalid") {
			t.Fatalf("cause/redaction mismatch: %v", got)
		}
	}
	plain := errors.New("plain")
	if SanitizeURLError(plain) != plain || SanitizeURLError(nil) != nil {
		t.Fatal("non-URL errors changed")
	}
}
