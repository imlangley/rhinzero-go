package commands

import (
	"context"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

type rhinAPIRoundTripFunc func(*http.Request) (*http.Response, error)

func (f rhinAPIRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newRhinAPITestClient(t *testing.T, transport http.RoundTripper) *rhinapi.Client {
	t.Helper()
	c, err := rhinapi.New("http://rhinapi.test:8090", "synthetic-rhinapi-key", &http.Client{Transport: transport})
	if err != nil {
		t.Fatalf("rhinapi test client: %v", err)
	}
	return c
}

func rhinAPIJSONResponse(r *http.Request, status int, body string) *http.Response {
	h := make(http.Header)
	h.Set("Content-Type", "application/json")
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Request:    r,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

const rhinAPILyricsCanonical = `{"data":{"title":"Lagu","artist":"Artis","text":"la la","source_url":"https://example.invalid/song","fields":{"album_name":"Album X","first_release_date":"2020-01-02","track_length":125}},"meta":{"request_id":"req-lyrics","provider":"synthetic","attempts":1,"cached":false,"latency_ms":5}}`

func TestRhinAPILyricsManualCanonicalAndMetadata(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	u.deps.Env = &config.Env{XTermAPIKey: "xterm-must-not-be-used", XTermAPIURL: "http://xterm.invalid"}
	u.ud.fetchGet = func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
		t.Error("legacy xterm lyrics fetch must not be called")
		return nil, errors.New("xterm fallback")
	}
	var calls int
	u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		if r.URL.Path != "/v1/search/lyrics" {
			t.Errorf("path = %s, want /v1/search/lyrics", r.URL.Path)
		}
		if got := r.URL.Query().Get("q"); got != "Lagu Artis" {
			t.Errorf("q = %q, want full command query", got)
		}
		if strings.Contains(r.URL.RawQuery, "synthetic-rhinapi-key") || r.URL.Query().Has("key") {
			t.Errorf("key leaked into query: %q", r.URL.RawQuery)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer synthetic-rhinapi-key" {
			t.Errorf("Authorization = %q, want RhinAPI bearer", got)
		}
		return rhinAPIJSONResponse(r, http.StatusOK, rhinAPILyricsCanonical), nil
	}))
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "lyrics", RawArgs: "Lagu Artis"}, Reply: msgr}
	if err := u.lyricsCmd()(context.Background(), cc); err != nil {
		t.Fatalf("lyrics: %v", err)
	}
	if calls != 1 {
		t.Fatalf("service calls = %d, want 1", calls)
	}
	out := msgr.replies[len(msgr.replies)-1]
	for _, want := range []string{"Lagu", "Artis", "Album X", "2020-01-02", "2:05", "https://example.invalid/song", "la la"} {
		if !strings.Contains(out, want) {
			t.Fatalf("lyrics output missing %q: %q", want, out)
		}
	}
}

func TestRhinAPILyricsManualAliasesResolveAndCost(t *testing.T) {
	reg := dispatch.NewRegistry()
	if err := registerUtilCommands(reg, &Deps{}); err != nil {
		t.Fatalf("register: %v", err)
	}
	router := reg.Freeze()
	for _, alias := range []string{"lyrics", "lirik", "liriksearch"} {
		route, ok := router.Lookup(alias)
		if !ok || route.Name() != "lyrics" {
			t.Errorf("alias %q lookup = (%v, %v), want lyrics route", alias, route, ok)
		}
		spec := credits.CommandCost(alias)
		if spec.Cost != 1 || spec.Category != "utility" {
			t.Errorf("CommandCost(%q) = %+v, want cost 1 utility", alias, spec)
		}
	}
}

func TestRhinAPILyricsLookupTextMetadata(t *testing.T) {
	u, _, _ := newTestUtilDeps(t)
	u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/v1/search/lyrics" || r.URL.Query().Get("q") != "Lagu Artis" {
			t.Errorf("lyrics request = %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		return rhinAPIJSONResponse(r, http.StatusOK, rhinAPILyricsCanonical), nil
	}))
	out, err := LyricsLookupText(context.Background(), u.deps, "Lagu Artis")
	if err != nil {
		t.Fatalf("LyricsLookupText: %v", err)
	}
	for _, want := range []string{
		"Judul: Lagu", "Penyanyi: Artis", "Album: Album X", "Rilis: 2020-01-02",
		"Durasi: 2:05", "URL: https://example.invalid/song", "Lirik:\nla la",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("AI lyrics text missing %q: %q", want, out)
		}
	}

	u2, _, _ := newTestUtilDeps(t)
	u2.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"title":"Lagu","artist":"Artis","text":"la la"},"meta":{"request_id":"req-min"}}`), nil
	}))
	out2, err := LyricsLookupText(context.Background(), u2.deps, "Lagu Artis")
	if err != nil {
		t.Fatalf("LyricsLookupText minimal: %v", err)
	}
	if !strings.Contains(out2, "Judul: Lagu") || !strings.Contains(out2, "Lirik:\nla la") {
		t.Fatalf("minimal AI lyrics text = %q", out2)
	}
	for _, absent := range []string{"Album:", "Rilis:", "Durasi:", "URL:"} {
		if strings.Contains(out2, absent) {
			t.Errorf("minimal AI lyrics invented %q: %q", absent, out2)
		}
	}
}

func TestRhinAPILyricsManualErrorsPreserved(t *testing.T) {
	cases := []struct {
		name          string
		status        int
		body          string
		wantStatus    int
		wantCode      string
		wantRetryable bool
		wantOutcome   bool
	}{
		{
			name:          "typed 429 rate limited",
			status:        http.StatusTooManyRequests,
			body:          `{"error":{"code":"rate_limited","message":"SECRET_UPSTREAM","retryable":true},"meta":{"request_id":"req-1"}}`,
			wantStatus:    http.StatusTooManyRequests,
			wantCode:      "rate_limited",
			wantRetryable: true,
		},
		{
			name:       "typed 401 unauthorized",
			status:     http.StatusUnauthorized,
			body:       `{"error":{"code":"unauthorized","message":"SECRET_UPSTREAM","retryable":false},"meta":{"request_id":"req-2"}}`,
			wantStatus: http.StatusUnauthorized,
			wantCode:   "unauthorized",
		},
		{
			name:        "typed 503 ambiguous",
			status:      http.StatusServiceUnavailable,
			body:        `{"error":{"code":"upstream_unavailable","message":"SECRET_UPSTREAM","retryable":false,"outcome_unknown":true},"meta":{"request_id":"req-3"}}`,
			wantStatus:  http.StatusServiceUnavailable,
			wantCode:    "upstream_unavailable",
			wantOutcome: true,
		},
		{
			name:       "malformed success",
			status:     http.StatusOK,
			body:       `{"data":{"title":"Lagu","text":`,
			wantStatus: http.StatusOK,
			wantCode:   "invalid_response",
		},
		{
			name:       "missing data envelope",
			status:     http.StatusOK,
			body:       `{"status":true,"track_name":"Lagu","lyrics":"la la"}`,
			wantStatus: http.StatusOK,
			wantCode:   "invalid_response",
		},
		{
			name:       "oversized success",
			status:     http.StatusOK,
			body:       `{"data":{"text":"` + strings.Repeat("x", 1<<20) + `"},"meta":{}}`,
			wantStatus: http.StatusOK,
			wantCode:   "response_too_large",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u, _, msgr := newTestUtilDeps(t)
			u.ud.fetchGet = func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
				t.Error("legacy xterm lyrics fallback must not be called on service error")
				return nil, errors.New("xterm fallback")
			}
			var calls int
			u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				return rhinAPIJSONResponse(r, tc.status, tc.body), nil
			}))
			cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "lyrics", RawArgs: "Lagu Artis"}, Reply: msgr}
			err := u.lyricsCmd()(context.Background(), cc)
			if err == nil {
				t.Fatal("lyrics succeeded, want preserved error")
			}
			var apiErr *rhinapi.Error
			if !errors.As(err, &apiErr) {
				t.Fatalf("err = %T %v, want *rhinapi.Error preserved", err, err)
			}
			if apiErr.Status != tc.wantStatus || apiErr.Code != tc.wantCode ||
				apiErr.Retryable != tc.wantRetryable || apiErr.OutcomeUnknown != tc.wantOutcome {
				t.Errorf("error = %+v, want status=%d code=%q retryable=%t outcome_unknown=%t",
					apiErr, tc.wantStatus, tc.wantCode, tc.wantRetryable, tc.wantOutcome)
			}
			var ue *dispatch.UsageError
			if errors.As(err, &ue) {
				t.Fatalf("service/envelope failure masked as UsageError: %v", err)
			}
			if strings.Contains(err.Error(), "SECRET_UPSTREAM") {
				t.Errorf("error leaked upstream message: %v", err)
			}
			if calls != 1 {
				t.Errorf("service calls = %d, want 1 (no retry/fallback)", calls)
			}
			if len(msgr.replies) != 0 {
				t.Errorf("failed lyrics rendered replies: %v", msgr.replies)
			}
		})
	}
}

func TestRhinAPILyricsTransportCausePreserved(t *testing.T) {
	boom := errors.New("synthetic transport down")
	u, _, msgr := newTestUtilDeps(t)
	u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, boom
	}))
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "lyrics", RawArgs: "Lagu Artis"}, Reply: msgr}
	err := u.lyricsCmd()(context.Background(), cc)
	if !errors.Is(err, boom) {
		t.Fatalf("lyrics err = %v, want errors.Is transport cause", err)
	}
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "transport_error" {
		t.Fatalf("lyrics err = %v, want *rhinapi.Error transport_error", err)
	}
	var ue *dispatch.UsageError
	if errors.As(err, &ue) {
		t.Fatalf("transport error masked as UsageError: %v", err)
	}
	if len(msgr.replies) != 0 {
		t.Fatalf("transport error rendered replies: %v", msgr.replies)
	}

	_, lookupErr := LyricsLookupText(context.Background(), u.deps, "Lagu Artis")
	if !errors.Is(lookupErr, boom) {
		t.Fatalf("LyricsLookupText err = %v, want errors.Is transport cause", lookupErr)
	}
	if !errors.As(lookupErr, &apiErr) || apiErr.Code != "transport_error" {
		t.Fatalf("LyricsLookupText err = %v, want *rhinapi.Error transport_error", lookupErr)
	}
}

func TestRhinAPILyricsNotFoundAndEmptyText(t *testing.T) {
	t.Run("typed not_found", func(t *testing.T) {
		u, _, msgr := newTestUtilDeps(t)
		u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			return rhinAPIJSONResponse(r, http.StatusNotFound, `{"error":{"code":"not_found","message":"SECRET_UPSTREAM","retryable":false},"meta":{"request_id":"req-404"}}`), nil
		}))
		cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "lyrics", RawArgs: "x"}, Reply: msgr}
		if hint := requireUsage(t, u.lyricsCmd()(context.Background(), cc)); !strings.Contains(hint.Message, "ga nemu liriknya") || len(msgr.replies) != 0 {
			t.Fatalf("typed not_found usage = %+v replies=%v", hint, msgr.replies)
		}
		out, err := LyricsLookupText(context.Background(), u.deps, "x")
		if err != nil || out != "" {
			t.Fatalf("LyricsLookupText not_found = (%q, %v), want empty nil", out, err)
		}
	})
	t.Run("empty text", func(t *testing.T) {
		u, _, msgr := newTestUtilDeps(t)
		u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"title":"Lagu","artist":"Artis","text":"   "},"meta":{"request_id":"req-empty"}}`), nil
		}))
		cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "lyrics", RawArgs: "x"}, Reply: msgr}
		if hint := requireUsage(t, u.lyricsCmd()(context.Background(), cc)); !strings.Contains(hint.Message, "ga nemu liriknya") || len(msgr.replies) != 0 {
			t.Fatalf("empty text usage = %+v replies=%v", hint, msgr.replies)
		}
		out, err := LyricsLookupText(context.Background(), u.deps, "x")
		if err != nil || out != "" {
			t.Fatalf("LyricsLookupText empty text = (%q, %v), want empty nil", out, err)
		}
	})
}

func TestRhinAPILyricsCanceledContextPreserved(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, r.Context().Err()
	}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "lyrics", RawArgs: "x"}, Reply: msgr}
	err := u.lyricsCmd()(ctx, cc)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("lyrics err = %v, want errors.Is context.Canceled", err)
	}
	var ue *dispatch.UsageError
	if errors.As(err, &ue) {
		t.Fatalf("canceled lyrics masked as UsageError: %v", err)
	}
	if len(msgr.replies) != 0 {
		t.Fatalf("canceled lyrics rendered replies: %v", msgr.replies)
	}
	if _, err := LyricsLookupText(ctx, u.deps, "x"); !errors.Is(err, context.Canceled) {
		t.Fatalf("LyricsLookupText err = %v, want errors.Is context.Canceled", err)
	}
}

func TestRhinAPILyricsUnconfiguredDoesNotUseXTerm(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	u.deps.Env = &config.Env{XTermAPIKey: "xterm-key", XTermAPIURL: "http://xterm.invalid"}
	var xtermHits int
	u.ud.fetchGet = func(context.Context, string, int64, *regexp.Regexp) ([]byte, error) {
		xtermHits++
		return nil, errors.New("xterm must not be called")
	}
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "lyrics", RawArgs: "Lagu Artis"}, Reply: msgr}
	if hint := requireUsage(t, u.lyricsCmd()(context.Background(), cc)); !strings.Contains(hint.Message, "fitur lirik belum aktif") || len(msgr.replies) != 0 {
		t.Fatalf("unconfigured lyrics usage = %+v replies=%v", hint, msgr.replies)
	}
	if xtermHits != 0 {
		t.Fatalf("xterm fetch called %d times, want 0", xtermHits)
	}
	if _, err := LyricsLookupText(context.Background(), u.deps, "Lagu Artis"); !errors.Is(err, errLyricsUnconfigured) {
		t.Fatalf("LyricsLookupText unconfigured err = %v, want errLyricsUnconfigured", err)
	}
	if _, err := LyricsLookupText(context.Background(), nil, "Lagu Artis"); !errors.Is(err, errLyricsUnconfigured) {
		t.Fatalf("LyricsLookupText nil deps err = %v, want errLyricsUnconfigured", err)
	}
}
