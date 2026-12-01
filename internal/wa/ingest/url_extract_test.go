package ingest

import (
	"strings"
	"testing"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

func TestAIParityBareURLScan(t *testing.T) {
	cases := []struct {
		name string
		text string
		want []string
	}{
		{"v1 tld", "lihat example.com/path?Token=Foo", []string{"https://example.com/path?Token=Foo"}},
		{"youtu.be", "youtu.be/dQw4w9WgXcQ", []string{"https://youtu.be/dQw4w9WgXcQ"}},
		{"twitch", "twitch.tv/someone", []string{"https://twitch.tv/someone"}},
		{"dailymotion", "dai.ly/x1", []string{"https://dai.ly/x1"}},
		{"mixed order", "example.com/a https://explicit.example/b twitch.tv/c", []string{
			"https://example.com/a", "https://explicit.example/b", "https://twitch.tv/c",
		}},
		{"duplicate", "example.com/a example.com/a", []string{"https://example.com/a"}},
		{"punctuation", "(example.com/a),", []string{"https://example.com/a"}},
		{"unknown be host", "foo.be/a", nil},
		{"email", "mail me at user@example.com", nil},
		{"ip", "192.168.1.1/admin", nil},
		{"localhost", "localhost/admin", nil},
		{"private pseudo", "server.local/admin", nil},
		{"credentials", "user:pass@example.com/a", nil},
		{"ftp", "ftp://example.com/a", nil},
		{"bare query case", "example.com/a?token=Foo", []string{"https://example.com/a?token=Foo"}},
		{"www kept", "www.example.com/a", []string{"https://www.example.com/a"}},
		{"overlong token", strings.Repeat("a", maxURLTokenLength+1) + ".com/x", nil},
	}
	for _, tc := range cases {
		got := ExtractURLs(tc.text)
		if len(got) != len(tc.want) {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("%s[%d] = %q, want %q", tc.name, i, got[i], tc.want[i])
			}
		}
	}
}

func TestNormalizeBareURLsCurrentAndQuote(t *testing.T) {
	sender := userJID("628123456789")
	msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: ptrStr("cek youtu.be/current"),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID: ptrStr("q1"),
			QuotedMessage: &waE2E.Message{
				Conversation: ptrStr("lihat twitch.tv/quoted"),
			},
		},
	}}
	env, decision, reason := Normalize(msgEvent(groupJID(), sender, false, msg), defaultOpts)
	if decision != DecisionNext {
		t.Fatalf("decision = %d (%s)", decision, reason)
	}
	if len(env.URLs) != 1 || env.URLs[0] != "https://youtu.be/current" {
		t.Fatalf("current URLs = %v", env.URLs)
	}
	if env.Quoted == nil || len(env.Quoted.URLs) != 1 || env.Quoted.URLs[0] != "https://twitch.tv/quoted" {
		t.Fatalf("quoted URLs = %+v", env.Quoted)
	}
}
