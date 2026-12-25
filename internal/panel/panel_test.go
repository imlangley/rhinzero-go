package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
)

const (
	testHost     = "bot.example.test"
	testUser     = "owner@example.test"
	testPassword = "correct horse battery"
	testJID      = "6281200000001@s.whatsapp.net"
)

func testEnv() config.Env {
	return config.Env{PanelEnabled: true, PanelHost: testHost, PanelPassword: testPassword, PanelAllowedUsers: []string{testUser},
		APIKey: "sk-secret-value-1234567890", RhinAPIAPIKey: "rhinapi-secret-value"}
}

type client struct {
	t      *testing.T
	s      *Server
	cookie *http.Cookie
	keys   int
}

func newPanel(t *testing.T, change func(*Options)) *client {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(dir, "app.sqlite"), WhatsmeowPath: filepath.Join(dir, "wa.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	opts := Options{Env: testEnv(), DB: db, Root: dir}
	if change != nil {
		change(&opts)
	}
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	return &client{t: t, s: s}
}

// answer is a finished response, so tests have no body to close.
type answer struct {
	StatusCode int
	Header     http.Header
	Body       *bytes.Buffer
}

func (a answer) Cookies() []*http.Cookie {
	return (&http.Response{Header: a.Header}).Cookies()
}

func (c *client) request(method, path, body string, edit func(*http.Request)) answer {
	c.t.Helper()
	r := httptest.NewRequest(method, "https://"+testHost+path, strings.NewReader(body))
	r.Header.Set(userHeader, testUser)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	c.keys++
	r.Header.Set(idemHeader, fmt.Sprintf("test-key-%d", c.keys))
	if c.cookie != nil {
		r.AddCookie(c.cookie)
	}
	if edit != nil {
		edit(r)
	}
	w := httptest.NewRecorder()
	c.s.Handler().ServeHTTP(w, r)
	return answer{StatusCode: w.Code, Header: w.Header(), Body: w.Body}
}

func (c *client) signIn() *client {
	c.t.Helper()
	res := c.request("POST", "/api/v1/session", `{"password":"`+testPassword+`"}`, nil)
	if res.StatusCode != 200 || len(res.Cookies()) != 1 {
		c.t.Fatalf("sign in = %d", res.StatusCode)
	}
	c.cookie = res.Cookies()[0]
	return c
}

// call runs one request and decodes data into out; it returns the error code.
func (c *client) call(method, path, body string, out any, edit func(*http.Request)) (int, string) {
	c.t.Helper()
	res := c.request(method, path, body, edit)
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		c.t.Fatal(err)
	}
	var env struct {
		Data  json.RawMessage
		Error struct{ Code string }
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		c.t.Fatalf("%s %s: %v: %s", method, path, err, raw)
	}
	if out != nil && res.StatusCode == 200 {
		if err := json.Unmarshal(env.Data, out); err != nil {
			c.t.Fatalf("%s %s: %v: %s", method, path, err, raw)
		}
	}
	return res.StatusCode, env.Error.Code
}

func TestPanelRefusesToStartHalfConfigured(t *testing.T) {
	for name, change := range map[string]func(*config.Env){
		"no host":        func(e *config.Env) { e.PanelHost = "" },
		"short password": func(e *config.Env) { e.PanelPassword = "short" },
		"public IP":      func(e *config.Env) { e.PanelHost = "203.0.113.7" },
		"every address":  func(e *config.Env) { e.PanelHost = "0.0.0.0" },
		"port in name":   func(e *config.Env) { e.PanelHost = "100.64.0.9:x" },
		"two addresses":  func(e *config.Env) { e.PanelHost = "a.ts.net b.ts.net" },
		"nobody allowed": func(e *config.Env) { e.PanelAllowedUsers = nil },
	} {
		t.Run(name, func(t *testing.T) {
			env := testEnv()
			change(&env)
			if _, err := New(Options{Env: env, DB: &store.DB{}}); !errors.Is(err, ErrMisconfigured) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestPanelRefusesOutsiders(t *testing.T) {
	c := newPanel(t, nil).signIn()
	tests := []struct {
		name string
		edit func(*http.Request)
		want int
		code string
	}{
		{"signed in", nil, 200, ""},
		{"no tailscale user", func(r *http.Request) { r.Header.Del(userHeader) }, 403, "not_allowed"},
		{"other tailscale user", func(r *http.Request) { r.Header.Set(userHeader, "guest@example.test") }, 403, "not_allowed"},
		{"two user headers", func(r *http.Request) { r.Header.Add(userHeader, "guest@example.test") }, 403, "not_allowed"},
		{"other host", func(r *http.Request) { r.Host = "127.0.0.1:8081" }, 421, "wrong_host"},
		{"no cookie", func(r *http.Request) { r.Header.Del("Cookie") }, 401, "signed_out"},
		{"made-up cookie", func(r *http.Request) { r.Header.Set("Cookie", cookieName+"=abc") }, 401, "signed_out"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, code := c.call("GET", "/api/v1/overview", "", nil, tt.edit); got != tt.want || code != tt.code {
				t.Fatalf("= %d %q, want %d %q", got, code, tt.want, tt.code)
			}
		})
	}
	cross := func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }
	if got, code := c.call("DELETE", "/api/v1/sessions/all", "", nil, cross); got != 403 || code != "cross_site" {
		t.Fatalf("cross-site change = %d %q", got, code)
	}
	if got, code := c.call("DELETE", "/api/v1/sessions/all", "", nil, func(r *http.Request) { r.Header.Del(idemHeader) }); got != 400 || code != "bad_request" {
		t.Fatalf("change without a key = %d %q", got, code)
	}
}

func TestPanelLoginLimitAndRecords(t *testing.T) {
	c := newPanel(t, nil)
	for i := range maxLoginFailures {
		if got, code := c.call("POST", "/api/v1/session", `{"password":"wrong password here"}`, nil, nil); got != 401 || code != "wrong_password" {
			t.Fatalf("try %d = %d %q", i, got, code)
		}
	}
	if got, code := c.call("POST", "/api/v1/session", `{"password":"`+testPassword+`"}`, nil, nil); got != 429 || code != "too_many" {
		t.Fatalf("after the limit = %d %q", got, code)
	}
	c.s.auth.failures = nil
	c.signIn()
	list, err := c.s.opts.DB.ListAudit(t.Context(), store.AuditQuery{Action: "panel."})
	if err != nil || len(list) != maxLoginFailures+2 || list[0].Action != actionLogin {
		t.Fatalf("audit = %d entries, %v", len(list), err)
	}
	for _, e := range list {
		if strings.Contains(e.Before+e.After, "password") || strings.Contains(e.After, testPassword) {
			t.Fatalf("password text in the log: %+v", e)
		}
	}
}

func TestPanelSessionCookieAndExpiry(t *testing.T) {
	c := newPanel(t, nil).signIn()
	if k := c.cookie; !k.HttpOnly || !k.Secure || k.SameSite != http.SameSiteStrictMode || k.Path != "/" || !strings.HasPrefix(k.Name, "__Host-") {
		t.Fatalf("cookie = %+v", k)
	}
	db, hash := c.s.opts.DB, tokenHash(c.cookie.Value)
	now := time.Now()
	if _, err := db.GetPanelSession(t.Context(), hash, c.s.auth.tag, now.Add(store.PanelSessionIdle+time.Minute)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("idle session: %v", err)
	}
	if err := db.TouchPanelSession(t.Context(), hash, now.Add(store.PanelSessionMax), false); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetPanelSession(t.Context(), hash, c.s.auth.tag, now.Add(store.PanelSessionMax+time.Minute)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("week-old session: %v", err)
	}
	// A new password signs everyone out.
	env := testEnv()
	env.PanelPassword = "another long password"
	next, err := New(Options{Env: env, DB: db})
	if err != nil {
		t.Fatal(err)
	}
	c.s = next
	if got, code := c.call("GET", "/api/v1/session", "", nil, nil); got != 401 || code != "signed_out" {
		t.Fatalf("old session, new password = %d %q", got, code)
	}
}

func TestPanelAnswersCarryNoSecretsOrNumbers(t *testing.T) {
	logs := NewLogRing()
	c := newPanel(t, func(o *Options) {
		o.Logs = logs
		o.Logger = logs.Tee(slog.New(slog.DiscardHandler), "info")
	}).signIn()
	c.s.opts.Logger = logs.Tee(slog.New(slog.NewTextHandler(io.Discard, nil)), "info")
	c.s.opts.Logger.Info("sent", "chat", testJID, "token", "abc", "url", "https://example.test/?key=1")
	if err := c.s.opts.DB.SetPlan(t.Context(), testJID, "pro"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/overview", "/queues", "/about", "/metrics", "/logs", "/audit", "/sessions", "/session"} {
		res := c.request("GET", "/api/v1"+path, "", nil)
		raw, _ := io.ReadAll(res.Body)
		if res.StatusCode != 200 {
			t.Fatalf("%s = %d %s", path, res.StatusCode, raw)
		}
		for _, secret := range []string{testPassword, "sk-secret", "rhinapi-secret", "6281200000001", c.cookie.Value, tokenHash(c.cookie.Value), "key=1"} {
			if strings.Contains(string(raw), secret) {
				t.Fatalf("%s leaks %q: %s", path, secret, raw)
			}
		}
		if res.Header.Get("Cache-Control") != "no-store" || !strings.Contains(res.Header.Get("Content-Security-Policy"), "script-src 'self'") {
			t.Fatalf("%s headers = %v", path, res.Header)
		}
	}
	var lines []LogLine
	if c.call("GET", "/api/v1/logs?q=sent", "", &lines, nil); len(lines) != 1 {
		t.Fatalf("log lines = %+v", lines)
	}
	var audit []auditView
	c.call("GET", "/api/v1/audit?action=user.plan", "", &audit, nil)
	if len(audit) != 1 || !slices.Equal(audit[0].Changes, []string{"otomatis menjadi Pro"}) || audit[0].Origin != store.OriginWhatsApp {
		t.Fatalf("audit = %+v", audit)
	}
	if jid, ok := c.s.auth.open(audit[0].TargetID); !ok || jid != testJID {
		t.Fatalf("target id opens to %q, %v", jid, ok)
	}
	if _, ok := c.s.auth.open(audit[0].TargetID + "A"); ok {
		t.Fatal("a changed id must not open")
	}
}

func TestPanelChangeRunsOnceAndSurvivesPanic(t *testing.T) {
	c := newPanel(t, nil).signIn()
	runs := 0
	mux := http.NewServeMux()
	c.s.change(mux, "POST /once", "test.once", "", func(r *http.Request) (any, error) {
		runs++
		noteOf(r).after = "done"
		return runs, nil
	})
	c.s.change(mux, "POST /danger", "test.danger", "HAPUS", func(*http.Request) (any, error) { return true, nil })
	c.s.get(mux, "/panic", func(*http.Request) (any, error) { panic("boom") })
	c.s.handler = c.s.guard(c.s.signedIn(mux))

	same := func(r *http.Request) { r.Header.Set(idemHeader, "same-key-1") }
	for range 3 {
		var got int
		if code, _ := c.call("POST", "/api/v1/once", "", &got, same); code != 200 || got != 1 {
			t.Fatalf("repeat = %d, value %d", code, got)
		}
	}
	list, _ := c.s.opts.DB.ListAudit(t.Context(), store.AuditQuery{Action: "test.once"})
	if runs != 1 || len(list) != 1 || list[0].Origin != store.OriginPanel || list[0].RequestID != "same-key-1" {
		t.Fatalf("runs = %d, audit = %+v", runs, list)
	}
	if got, code := c.call("GET", "/api/v1/panic", "", nil, nil); got != 500 || code != "internal" {
		t.Fatalf("panic = %d %q", got, code)
	}

	if got, code := c.call("POST", "/api/v1/danger", "", nil, nil); got != 400 || code != "confirm_word" {
		t.Fatalf("no word = %d %q", got, code)
	}
	word := func(r *http.Request) { r.Header.Set(confirmHeader, "HAPUS") }
	if got, code := c.call("POST", "/api/v1/danger", "", nil, word); got != 200 {
		t.Fatalf("fresh password = %d %q", got, code)
	}
	old := time.Now().Add(-confirmWindow - time.Minute)
	if err := c.s.opts.DB.TouchPanelSession(t.Context(), tokenHash(c.cookie.Value), old, true); err != nil {
		t.Fatal(err)
	}
	if got, code := c.call("POST", "/api/v1/danger", "", nil, word); got != 403 || code != "confirm_password" {
		t.Fatalf("old password entry = %d %q", got, code)
	}
}

func TestOverviewNamesProblems(t *testing.T) {
	state := "disconnected"
	c := newPanel(t, func(o *Options) { o.WhatsAppState = func() string { return state } }).signIn()
	c.s.Attach(Runtime{})
	for i := range 10 {
		res := dispatch.ResultOK
		if i < 4 {
			res = dispatch.ResultFailed
		}
		c.s.stats.Command(dispatch.Observation{Command: "hd", Result: res, Elapsed: time.Second})
	}
	c.s.stats.Command(dispatch.Observation{Command: "brat", Result: dispatch.ResultOK, Usage: true})
	var o overview
	c.call("GET", "/api/v1/overview", "", &o, nil)
	if o.Level != "down" || len(o.Attention) != 2 || o.Attention[0].ID != "whatsapp" || o.Attention[1].ID != "command.hd" {
		t.Fatalf("overview = %+v", o)
	}
	if len(o.Recent) != 11 || o.Recent[0].Result != "help" || o.Today[1].Today != 10 || o.Today[2].Today != 4 {
		t.Fatalf("activity = %+v, today = %+v", o.Recent, o.Today)
	}
	if err := c.s.stats.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	state = "connected"
	c.s.stats.recent = ring[Activity]{size: activityKept}
	o = overview{}
	if c.call("GET", "/api/v1/overview", "", &o, nil); o.Level != "ok" || o.Today[1].Today != 10 {
		t.Fatalf("after recovery = %+v", o)
	}
}

func TestStartStopRecordsUncleanExit(t *testing.T) {
	c := newPanel(t, nil)
	if err := c.s.Start(t.Context()); err != nil || !strings.HasPrefix(c.s.Addr(), "127.0.0.1:") || c.s.unclean {
		t.Fatalf("start = %v at %s, unclean %v", err, c.s.Addr(), c.s.unclean)
	}
	restart := func() *Server {
		s, err := New(c.s.opts)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		return s
	}
	second := restart() // the first never stopped
	if !second.unclean {
		t.Fatal("a missing stop must count as an unclean exit")
	}
	if list, err := c.s.opts.DB.ListAudit(t.Context(), store.AuditQuery{Action: actionWAState}); err != nil || len(list) == 0 || list[len(list)-1].After != stateCrashed {
		t.Fatalf("WhatsApp history = %+v, %v", list, err)
	}
	if err := c.s.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := second.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	third := restart()
	defer func() { _ = third.Shutdown(context.Background()) }()
	if third.unclean {
		t.Fatal("a clean stop must not be reported")
	}
}
