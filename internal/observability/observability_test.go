package observability

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

func newTestLogger(t *testing.T, opts Options) (*slog.Logger, *bytes.Buffer) {
	t.Helper()
	buf := new(bytes.Buffer)
	opts.Out = buf
	if opts.RedactionEnabled == nil {
		yes := true
		opts.RedactionEnabled = &yes
	}
	return NewLogger(opts), buf
}

func mustJSON(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		t.Fatalf("log line is not JSON: %v (%q)", err, buf.String())
	}
	return m
}

func TestParseLevel(t *testing.T) {
	cases := []struct {
		in   string
		want slog.Level
		ok   bool
	}{
		{"debug", slog.LevelDebug, true},
		{"info", slog.LevelInfo, true},
		{"", slog.LevelInfo, true},
		{"WARN", slog.LevelWarn, true},
		{"error", slog.LevelError, true},
		{"loud", 0, false},
	}
	for _, tc := range cases {
		got, err := ParseLevel(tc.in)
		if tc.ok && (err != nil || got != tc.want) {
			t.Errorf("ParseLevel(%q)=%v,%v want %v", tc.in, got, err, tc.want)
		}
		if !tc.ok && err == nil {
			t.Errorf("ParseLevel(%q) expected error", tc.in)
		}
	}
}

func TestLoggerLevelsAndBuildMeta(t *testing.T) {
	lg, buf := newTestLogger(t, Options{Level: "warn"})
	lg.Info("dropped") // below warn: must not appear
	lg.Warn("visible")
	m := mustJSON(t, buf)
	if m["msg"] != "visible" {
		t.Fatalf("wrong msg: %v", m["msg"])
	}
	if m["version"] == nil || m["commit"] == nil || m["go"] == nil {
		t.Fatalf("missing build metadata attrs: %v", m)
	}
}

func TestLoggerDynamicLevel(t *testing.T) {
	var lv slog.LevelVar
	lg2, buf2 := newTestLogger(t, Options{LevelVar: &lv, Level: "error"})
	lv.Set(slog.LevelDebug)
	lg2.Debug("now visible")
	if !strings.Contains(buf2.String(), "now visible") {
		t.Fatalf("dynamic level change did not take effect: %q", buf2.String())
	}
}

func TestRedactString(t *testing.T) {
	cases := []struct{ in, want string }{
		{"6281234567890@s.whatsapp.net", "628***890@s.whatsapp.net"},
		{"from 6281234567890@s.whatsapp.net ok", "from 628***890@s.whatsapp.net ok"},
		{"120343631789012@g.us", "120***012@g.us"},
		{"call +6281234567890 now", "call +628***890 now"},
		{"call 6281234567890 now", "call 628***890 now"},
		{"key sk-abcdefgh12345678", "key [REDACTED]"},
		{"token ghp_0123456789abcdefghijklmnop", "token [REDACTED]"},
		{"jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dBjftJeZ4CVPmB92K27uhbUJU2p0", "jwt [REDACTED]"},
		{"Authorization: Bearer abc.def.ghi-j_1", "Authorization: Bearer ***"},
		{"no secrets here, 42 items", "no secrets here, 42 items"},
	}
	for _, tc := range cases {
		if got := RedactString(tc.in); got != tc.want {
			t.Errorf("RedactString(%q)=%q want %q", tc.in, got, tc.want)
		}
	}
}

func TestRedactAttrSensitiveKeys(t *testing.T) {
	lg, buf := newTestLogger(t, Options{})
	lg.Info("login",
		"api_key", "supersecret123",
		"refresh_token", "tok",
		"password", "hunter2",
		"cookie", "session=value",
		"note", "clean value",
	)
	m := mustJSON(t, buf)
	for _, k := range []string{"api_key", "refresh_token", "password", "cookie"} {
		if m[k] != Redacted {
			t.Errorf("attr %q = %v, want %q", k, m[k], Redacted)
		}
	}
	if m["note"] != "clean value" {
		t.Errorf("clean attr mangled: %v", m["note"])
	}
}

func TestRedactionDisabled(t *testing.T) {
	off := false
	lg, buf := newTestLogger(t, Options{RedactionEnabled: &off})
	lg.Info("x", "jid", "6281234567890@s.whatsapp.net", "token", "tok123")
	m := mustJSON(t, buf)
	if m["jid"] != "6281234567890@s.whatsapp.net" {
		t.Errorf("jid should be untouched with redaction off: %v", m["jid"])
	}
	if m["token"] != "tok123" {
		t.Errorf("token should be untouched with redaction off: %v", m["token"])
	}
}

func TestCommandTimerStages(t *testing.T) {
	timer := StartTiming("ping", ChatDM)
	if first := timer.Mark(StageIngest); first < 0 {
		t.Fatalf("first mark failed: %d", first)
	}
	if dup := timer.Mark(StageIngest); dup != -1 {
		t.Errorf("second mark should be ignored, got %d", dup)
	}
	timer.Mark(StageHandler)
	rep := timer.Snapshot()
	for _, stage := range []string{StageIngest, StageHandler, StageTotal} {
		if _, ok := rep[stage]; !ok {
			t.Errorf("missing stage %q in %v", stage, rep)
		}
	}
	if rep[StageTotal] < rep[StageHandler] {
		t.Errorf("total %d < handler %d; monotonic ordering violated", rep[StageTotal], rep[StageHandler])
	}
	if rep[StageTotal] < rep[StageIngest] {
		t.Errorf("total %d < ingest %d", rep[StageTotal], rep[StageIngest])
	}
}

func TestCommandTimerConcurrentMarks(t *testing.T) {
	timer := StartTiming("load", ChatGroup)
	stages := []string{StageIngest, StageGuard, StageReserve, StageHandler, StageSend, StageTotal}
	var wg sync.WaitGroup
	for _, s := range stages {
		wg.Add(1)
		go func(stage string) {
			defer wg.Done()
			timer.Mark(stage)
		}(s)
	}
	wg.Wait()
	rep := timer.Snapshot()
	if len(rep) != len(stages) {
		t.Errorf("expected %d stages, got %d: %v", len(stages), len(rep), rep)
	}
}

func TestHashSenderAndChatKind(t *testing.T) {
	hash := HashSender("6281234567890@s.whatsapp.net")
	if len(hash) != 12 {
		t.Fatalf("sender hash length = %d, want 12", len(hash))
	}
	if strings.Contains(hash, "62812") {
		t.Fatal("sender hash must not contain raw phone digits")
	}
	if ChatKind(true) != ChatGroup || ChatKind(false) != ChatDM {
		t.Fatalf("ChatKind mapping wrong: group=%q dm=%q", ChatKind(true), ChatKind(false))
	}
}

func TestRedactStringURLs(t *testing.T) {
	cases := []struct{ in, want string }{
		{"invite https://chat.whatsapp.com/SyntheticCode123 now", "invite [REDACTED_URL] now"},
		{"see https://example.com/path?token=synthetic now", "see [REDACTED_URL] now"},
		{"bare chat.whatsapp.com/SyntheticCode123", "bare [REDACTED_URL]"},
		{"link wa.me/6281234567890", "link [REDACTED_URL]"},
		{"plain text stays, 42 items", "plain text stays, 42 items"},
	}
	for _, tc := range cases {
		if got := RedactString(tc.in); got != tc.want {
			t.Errorf("RedactString(%q)=%q want %q", tc.in, got, tc.want)
		}
	}
}

// TestRedactStringNodeIDs covers the defensive part of the WA slow-node leak:
// JIDs inside a raw protocol node are masked here. Arbitrary node attribute
// names are not distinguishable from ordinary text, so the WA adapter must
// still strip protocol nodes before logging them.
func TestRedactStringNodeIDs(t *testing.T) {
	node := `<message from="6281234567890@s.whatsapp.net" name="Synthetic Person"/>`
	if got := RedactString(node); strings.Contains(got, "6281234567890") {
		t.Fatalf("raw node JID survived redaction: %q", got)
	}
}

func TestRedactAttrError(t *testing.T) {
	lg, buf := newTestLogger(t, Options{})
	err := errors.New("send failed for 6281234567890@s.whatsapp.net token sk-syntheticSynthetic1234")
	lg.Error("dispatch_failed", "err", err)

	m := mustJSON(t, buf)
	got, ok := m["err"].(string)
	if !ok {
		t.Fatalf("error attr must be a scrubbed string, got %T: %v", m["err"], m["err"])
	}
	if !strings.Contains(got, "send failed for") {
		t.Errorf("error text lost: %q", got)
	}
	if strings.Contains(got, "6281234567890") || strings.Contains(got, "sk-syntheticSynthetic1234") {
		t.Errorf("error text bypassed redaction: %q", got)
	}
}

func TestRedactAttrErrorSensitiveKey(t *testing.T) {
	lg, buf := newTestLogger(t, Options{})
	lg.Info("login", "token", errors.New("secret sk-syntheticSynthetic1234"))

	m := mustJSON(t, buf)
	if m["token"] != Redacted {
		t.Errorf("sensitive key with error value = %v, want %q", m["token"], Redacted)
	}
}

func BenchmarkLoggerRedacted(b *testing.B) {
	var sink bytes.Buffer
	sink.Grow(1 << 20)
	yes := true
	lg := NewLogger(Options{Out: &sink, RedactionEnabled: &yes})
	timer := StartTiming("ping", ChatDM)
	timer.Mark(StageHandler)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		lg.Info("command_complete",
			"chatKind", ChatDM,
			"jid", "6281234567890@s.whatsapp.net",
			"timing", repToAny(timer.Snapshot()),
		)
	}
}

func repToAny(rep TimingReport) any { return rep }
