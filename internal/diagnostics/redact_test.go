package diagnostics

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestSanitizeTextPreservesURLRedactsSecrets(t *testing.T) {
	in := "ordinary https://example.com/p?b=2&a=1 " +
		"secret https://user:pass@host/p?api_key=K " +
		"Bearer abcdefghijklmnop sk-abcdefgh12345 ghp_ABCDEFGHIJKLMNOPQRST " +
		"password=hunter2 {\"api_key\": \"zzz\"} " +
		"-----BEGIN RSA PRIVATE KEY-----\nMIIEsecret\n-----END RSA PRIVATE KEY-----"
	out := sanitizeText(in)

	if !strings.Contains(out, "https://example.com/p?b=2&a=1") {
		t.Fatalf("ordinary URL not preserved exactly: %q", out)
	}
	for _, secret := range []string{
		"api_key=K", "hunter2", "zzz", "user:pass",
		"abcdefghijklmnop", "abcdefgh12345", "ABCDEFGHIJKLMNOPQRST",
		"MIIEsecret", "BEGIN RSA PRIVATE KEY",
	} {
		if strings.Contains(out, secret) {
			t.Fatalf("secret %q not redacted: %q", secret, out)
		}
	}
}

func TestSanitizeTextCredentialForms(t *testing.T) {
	in := "ACCESS_TOKEN=abc123secret\n" +
		"REFRESH_TOKEN=def456secret\n" +
		"AI_API_KEY=ghi789secret\n" +
		"Cookie: a=b;c=d\n" +
		"https://b.s3.amazonaws.com/x?X-Amz-Credential=CREDVALUE&X-Amz-Signature=SIGVALUE&X-Amz-Security-Token=STOKVALUE\n" +
		"-----BEGIN PRIVATE KEY-----\nMIIEtruncatedsecret"
	out := sanitizeText(in)
	for _, secret := range []string{
		"abc123secret", "def456secret", "ghi789secret",
		"a=b", "c=d", "CREDVALUE", "SIGVALUE", "STOKVALUE", "MIIEtruncatedsecret",
	} {
		if strings.Contains(out, secret) {
			t.Fatalf("credential %q not redacted: %q", secret, out)
		}
	}
}

func TestSanitizeTextMalformedQuery(t *testing.T) {
	out := sanitizeText("https://h/p?good=1&token=abc%zz")
	if strings.Contains(out, "abc") {
		t.Fatalf("malformed-query secret leaked: %q", out)
	}
}

func TestSanitizeWarnConfirmation(t *testing.T) {
	id := "!warn_confirm Zq49TRtcVsjvtRgup1tUOg"
	ev := sanitizeEvent(Event{Content: &Content{Text: id, Buttons: []Button{{ID: id, Label: "Kick"}}}})
	if ev.Content.Text != "!warn_confirm "+redacted || ev.Content.Buttons[0].ID != ev.Content.Text || ev.Content.Buttons[0].Label != "Kick" {
		t.Fatal("warn tap should retain its command and label but not its one-use token")
	}
}

func TestSanitizeAllFields(t *testing.T) {
	ev := sanitizeEvent(Event{
		Chat:      "sk-aaaaaaaaaaaa",
		Sender:    "token=bbbbbbbb",
		RequestID: "password=cccccccc",
		MessageID: "bearer dddddddddd",
		Outcome:   "ghp_EEEEEEEEEEEEEEEEEEEE",
		Command:   "token=ffffffff",
		Error:     "password=gggggggg",
		Content: &Content{
			Text:    "sk-hhhhhhhhhhhh",
			Caption: "token=iiiiiiii",
			Quote:   &Quote{Sender: "password=jjjjjjjj", Text: "sk-kkkkkkkkkkkk"},
			Buttons: []Button{{ID: "token=llllllll", Label: "password=mmmmmmmm"}},
		},
		Meta: map[string]string{"session": "s", "token": "t", "access_token": "a", "refresh_token": "f", "raw": "r", "provider": "p", "body": "b", "ok": "v"},
	})
	blob, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	s := string(blob)
	for _, secret := range []string{
		"aaaaaaaaaaaa", "bbbbbbbb", "cccccccc", "dddddddd", "EEEEEEEEEEEEEEEEEEEE",
		"ffffffff", "gggggggg", "hhhhhhhhhhhh", "iiiiiiii", "jjjjjjjj",
		"kkkkkkkkkkkk", "llllllll", "mmmmmmmm",
	} {
		if strings.Contains(s, secret) {
			t.Fatalf("secret %q survived: %s", secret, s)
		}
	}
	if len(ev.Meta) != 1 || ev.Meta["ok"] != "v" {
		t.Fatalf("sensitive meta keys not omitted: %v", ev.Meta)
	}
}

func TestSensitiveDropsEverything(t *testing.T) {
	ev := sanitizeEvent(Event{
		Sensitive: true,
		Command:   "token=x",
		Content:   &Content{Text: "t"},
		Error:     "e",
		Meta:      map[string]string{"ok": "v"},
	})
	if ev.Content != nil || ev.Command != "" || ev.Error != "" || ev.Meta != nil {
		t.Fatalf("sensitive event kept data: %+v", ev)
	}
}

func TestSensitiveOmitsContent(t *testing.T) {
	dir := t.TempDir()
	rec, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := rec.Append(ctx, Event{
		Time:      time.Now().UTC(),
		Type:      "runtime",
		Sensitive: true,
		Command:   "cmd token=abc",
		Content:   &Content{Text: "password=topsecret"},
		Error:     "leaked",
		Meta:      map[string]string{"ok": "v"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	res, err := Read(ctx, dir, Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Events) != 1 {
		t.Fatalf("events = %d", len(res.Events))
	}
	got := res.Events[0]
	if got.Content != nil || got.Command != "" || got.Error != "" || got.Meta != nil {
		t.Fatalf("sensitive fields persisted: %+v", got)
	}
}
