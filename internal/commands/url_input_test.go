package commands

import (
	"testing"

	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func TestResolveDownloadURLBareURL(t *testing.T) {
	cases := []struct {
		name   string
		args   []string
		quoted string
		want   string
	}{
		{"bare arg", []string{"youtu.be/abc"}, "", "https://youtu.be/abc"},
		{"bare quoted", nil, "cek youtu.be/x", "https://youtu.be/x"},
		{"removed bare host", nil, "cek twitch.tv/x", ""},
		{"mixed arg", []string{"example.com/a", "extra"}, "", "https://example.com/a"},
		{"explicit arg", []string{"https://example.com/a"}, "", "https://example.com/a"},
		{"pseudo quoted", nil, "user@example.com", ""},
	}
	for _, tc := range cases {
		if got := resolveDownloadURL(tc.args, tc.quoted); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestAIParityBareURLActionInput(t *testing.T) {
	env := ingest.Envelope{Quoted: &ingest.QuotedMessage{Text: "lihat example.com/a"}}
	if _, hasURL := aiActionInput(env); !hasURL {
		t.Fatal("bare quoted URL not detected")
	}
	env = ingest.Envelope{URLs: []string{"https://youtu.be/a"}}
	if _, hasURL := aiActionInput(env); !hasURL {
		t.Fatal("current URL not detected")
	}
	env = ingest.Envelope{Quoted: &ingest.QuotedMessage{Text: "user@example.com"}}
	if _, hasURL := aiActionInput(env); hasURL {
		t.Fatal("email treated as URL")
	}
}

func TestAIParityBareURLDownloadOutputSource(t *testing.T) {
	env := ingest.Envelope{Quoted: &ingest.QuotedMessage{Text: "lihat youtu.be/AbC?si=share"}}
	if got := sourceDownloadURL(env); got != "https://youtu.be/AbC?si=share" {
		t.Fatalf("quoted download source=%q", got)
	}
}
