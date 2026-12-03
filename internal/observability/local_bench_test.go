package observability

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
)

func BenchmarkLocalObservabilityRedactString(b *testing.B) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"jid", "chat 6281234567890@s.whatsapp.net now", "chat 628***890@s.whatsapp.net now"},
		{"group", "group 6281234567890-100000000001@g.us", "group 628***100***001@g.us"},
		{"phone", "call +62 812-3456-7890", "call +628***890"},
		{"openai", "key sk-syntheticSyntheticSynthetic", "key [REDACTED]"},
		{"bearer", "Authorization: Bearer synthetic-token-value", "Authorization: Bearer ***"},
		{"plain", "synthetic text with no secrets", "synthetic text with no secrets"},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				got := RedactString(tc.in)
				if got != tc.want {
					b.Fatalf("RedactString(%q) = %q, want %q", tc.in, got, tc.want)
				}
			}
		})
	}
}

func BenchmarkLocalObservabilityHashSender(b *testing.B) {
	const sender = "100000000001@s.whatsapp.net"
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		got := HashSender(sender)
		if len(got) != 12 || strings.Contains(got, "100000000001") {
			b.Fatalf("hash: %q", got)
		}
	}
}

func BenchmarkLocalObservabilityLogger(b *testing.B) {
	log := NewLogger(Options{Out: io.Discard, Level: "info"})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		log.Info("synthetic_event", "chat", "100000000001@s.whatsapp.net", "api_key", "synthetic-secret", "attempt", i)
	}
	if log == nil {
		b.Fatal("nil logger")
	}
}

func BenchmarkLocalObservabilityLoggerRedactedSink(b *testing.B) {
	var buf bytes.Buffer
	log := NewLogger(Options{Out: &buf, Level: "debug"})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buf.Reset()
		log.Debug("synthetic_event", "chat", "100000000001@s.whatsapp.net", "token", "synthetic-secret")
		out := buf.String()
		if !strings.Contains(out, Redacted) || strings.Contains(out, "synthetic-secret") || strings.Contains(out, "100000000001") || !strings.Contains(out, "synthetic_event") {
			b.Fatalf("logger redaction: %q", out)
		}
	}
}

func BenchmarkLocalObservabilityCommandTimer(b *testing.B) {
	cases := []string{ChatDM, ChatGroup}
	for _, kind := range cases {
		b.Run(kind, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				t := StartTiming("synthetic-cmd", kind)
				if d := t.Mark(StageIngest); d < 0 {
					b.Fatal("ingest mark")
				}
				if d := t.Mark(StageHandler); d < 0 {
					b.Fatal("handler mark")
				}
				if d := t.Mark(StageIngest); d != -1 {
					b.Fatalf("duplicate mark: %d", d)
				}
				snap := t.Snapshot()
				if snap[StageIngest] < 0 || snap[StageHandler] < 0 || snap[StageTotal] < 0 || len(snap) != 3 || ChatKind(kind == ChatGroup) != kind {
					b.Fatalf("timing snapshot: %+v", snap)
				}
			}
		})
	}
}

func BenchmarkLocalObservabilityParseLevel(b *testing.B) {
	cases := []string{"debug", "info", "warn", "error"}
	for _, in := range cases {
		b.Run(in, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				lvl, err := ParseLevel(in)
				if err != nil || !strings.EqualFold(lvl.String(), in) {
					b.Fatalf("level: %v, %v", lvl, err)
				}
			}
		})
	}
}

func TestLocalObservabilityFixture(t *testing.T) {
	if got := HashSender("100000000001@s.whatsapp.net"); len(got) != 12 {
		t.Fatalf("hash length: %q", got)
	}
	if got := ChatKind(true); got != ChatGroup {
		t.Fatalf("group kind: %q", got)
	}
	if got := RedactString("100000000001@s.whatsapp.net"); strings.Contains(got, "100000000001") {
		t.Fatalf("jid redaction: %q", got)
	}
	ctx := WithTrace(context.Background(), TraceMeta{MessageID: "synthetic", Command: "bench", ChatKind: ChatDM, SenderHash: HashSender("100000000001")})
	if ctx == nil {
		t.Fatal("trace context lost")
	}
}
