package tools

// Regression for the per-instance lookup seam (Deps.ProviderLookup): an
// injected resolver only answers fixed provider hosts; every initial URL and
// every redirect hop is still resolved through it and every returned address is
// still checked by BlockedIP, so a private answer is refused before any request.

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
)

func okBody(req *http.Request, body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Status:     http.StatusText(http.StatusOK),
		Header:     http.Header{"Content-Type": []string{"text/plain"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

// TestSafeFetchWithLookupResolvesWithSeam proves the injected lookup drives the
// initial URL check (public answer fetches, private answer blocks) while the
// block decision itself is unchanged.
func TestSafeFetchWithLookupResolvesWithSeam(t *testing.T) {
	calls := 0
	rt := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return okBody(req, "ok"), nil
	})

	body, _, err := SafeFetchWithLookup(context.Background(), &http.Client{Transport: rt},
		"https://prov.example/x", 1024, fixedLookup("93.184.216.34"))
	if err != nil || string(body) != "ok" || calls != 1 {
		t.Fatalf("public lookup: body=%q err=%v calls=%d", body, err, calls)
	}

	calls = 0
	_, _, err = SafeFetchWithLookup(context.Background(), &http.Client{Transport: rt},
		"https://prov.example/x", 1024, fixedLookup("10.0.0.5"))
	if !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("private lookup err = %v, want ErrPrivateAddress", err)
	}
	if calls != 0 {
		t.Fatalf("requests after a private answer = %d, want 0", calls)
	}
}

// TestPublicHTTPClientWithLookupRejectsPrivateRedirect proves a redirect hop is
// re-validated through the injected lookup and a private hop is refused before
// the second request is sent.
func TestPublicHTTPClientWithLookupRejectsPrivateRedirect(t *testing.T) {
	calls := 0
	rt := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{
			StatusCode: http.StatusFound,
			Status:     http.StatusText(http.StatusFound),
			Header:     http.Header{"Location": []string{"http://internal.example/admin"}},
			Body:       io.NopCloser(strings.NewReader("")),
			Request:    req,
		}, nil
	})
	lookup := func(_ context.Context, host string) ([]net.IP, error) {
		switch host {
		case "prov.example":
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		case "internal.example":
			return []net.IP{net.ParseIP("10.0.0.7")}, nil
		}
		return nil, errors.New("ssrf_lookup_test: unexpected host")
	}
	client := NewPublicHTTPClientWithLookup(&http.Client{Transport: rt}, lookup)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://prov.example/start", nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	resp, err := client.Do(req)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("redirect err = %v, want ErrPrivateAddress", err)
	}
	if calls != 1 {
		t.Fatalf("requests = %d, want the blocked hop never sent", calls)
	}
}

// TestPublicHTTPClientWithLookupKeepsNilTransport proves the existing
// constructor is exactly the nil-lookup variant for a trusted fake transport.
func TestPublicHTTPClientWithLookupKeepsNilTransport(t *testing.T) {
	fake := roundTripperFunc(func(*http.Request) (*http.Response, error) { return nil, nil })
	base := &http.Client{Transport: fake}
	if _, ok := NewPublicHTTPClientWithLookup(base, nil).Transport.(roundTripperFunc); !ok {
		t.Fatalf("nil lookup transport = %T, want the injected fake", NewPublicHTTPClientWithLookup(base, nil).Transport)
	}
	if _, ok := NewPublicHTTPClient(base).Transport.(roundTripperFunc); !ok {
		t.Fatalf("NewPublicHTTPClient transport = %T, want the injected fake", NewPublicHTTPClient(base).Transport)
	}
}
