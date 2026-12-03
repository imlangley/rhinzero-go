package ingest

import (
	"strings"
	"testing"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func pollMessage(name string, options ...string) *waE2E.PollCreationMessage {
	opts := make([]*waE2E.PollCreationMessage_Option, 0, len(options))
	for _, o := range options {
		opts = append(opts, &waE2E.PollCreationMessage_Option{OptionName: proto.String(o)})
	}
	return &waE2E.PollCreationMessage{Name: proto.String(name), Options: opts}
}

func TestDescribeQuotedSpecialPoll(t *testing.T) {
	opts := make([]string, 0, 15)
	for i := 0; i < 15; i++ {
		opts = append(opts, "opsi"+string(rune('a'+i)))
	}
	got := DescribeQuotedSpecialContent(&waE2E.Message{PollCreationMessage: pollMessage("Makan apa?", opts...)})
	if !strings.HasPrefix(got, "[poll: Makan apa? - opsi") {
		t.Fatalf("poll summary = %q", got)
	}
	if strings.Count(got, " / ") != quotedSpecialPollOpts-1 {
		t.Fatalf("poll options not capped at %d: %q", quotedSpecialPollOpts, got)
	}

	// V4 arrives wrapped in a FutureProofMessage; it must still resolve.
	v4 := &waE2E.Message{PollCreationMessageV4: &waE2E.FutureProofMessage{
		Message: &waE2E.Message{PollCreationMessage: pollMessage("V4", "satu", "dua")},
	}}
	if got := DescribeQuotedSpecialContent(v4); got != "[poll: V4 - satu / dua]" {
		t.Fatalf("V4 poll = %q", got)
	}

	// Bounded name.
	long := DescribeQuotedSpecialContent(&waE2E.Message{PollCreationMessage: pollMessage(strings.Repeat("x", 300))})
	if !strings.HasPrefix(long, "[poll: ") || strings.Count(long, "x") != quotedSpecialNameMax {
		t.Fatalf("poll name not bounded: %q", long)
	}
}

func TestDescribeQuotedSpecialContactNeverVcard(t *testing.T) {
	msg := &waE2E.Message{ContactMessage: &waE2E.ContactMessage{
		DisplayName: proto.String("Budi"),
		Vcard:       proto.String("BEGIN:VCARD\nTEL;waid=628123456789:+62 812-3456-789\nEND:VCARD"),
	}}
	got := DescribeQuotedSpecialContent(msg)
	if got != "[kontak: Budi]" {
		t.Fatalf("contact = %q", got)
	}
	if strings.Contains(got, "628") {
		t.Fatal("vcard phone leaked into contact summary")
	}

	array := &waE2E.Message{ContactsArrayMessage: &waE2E.ContactsArrayMessage{
		Contacts: []*waE2E.ContactMessage{{DisplayName: proto.String("A")}, {DisplayName: proto.String("B")}},
	}}
	if got := DescribeQuotedSpecialContent(array); got != "[kontak: 2 orang]" {
		t.Fatalf("contacts array = %q", got)
	}
	named := &waE2E.Message{ContactsArrayMessage: &waE2E.ContactsArrayMessage{
		DisplayName: proto.String("Grup Kontak"),
		Contacts:    []*waE2E.ContactMessage{{}},
	}}
	if got := DescribeQuotedSpecialContent(named); got != "[kontak: Grup Kontak]" {
		t.Fatalf("named contacts array = %q", got)
	}
}

func TestDescribeQuotedSpecialLocation(t *testing.T) {
	loc := &waE2E.Message{LocationMessage: &waE2E.LocationMessage{
		DegreesLatitude:  proto.Float64(-6.2001234),
		DegreesLongitude: proto.Float64(106.8166666),
		Name:             proto.String("Monas"),
	}}
	if got := DescribeQuotedSpecialContent(loc); got != "[lokasi: Monas (-6.2001,106.8167)]" {
		t.Fatalf("location = %q", got)
	}

	missing := &waE2E.Message{LocationMessage: &waE2E.LocationMessage{
		DegreesLatitude: proto.Float64(-6.2),
		Address:         proto.String("Jakarta"),
	}}
	if got := DescribeQuotedSpecialContent(missing); got != "[lokasi: Jakarta]" {
		t.Fatalf("one-sided coords must not guess zero: %q", got)
	}

	outOfRange := &waE2E.Message{LocationMessage: &waE2E.LocationMessage{
		DegreesLatitude:  proto.Float64(999),
		DegreesLongitude: proto.Float64(106),
	}}
	if got := DescribeQuotedSpecialContent(outOfRange); strings.Contains(got, "(") {
		t.Fatalf("out-of-range coords rendered: %q", got)
	}

	live := &waE2E.Message{LiveLocationMessage: &waE2E.LiveLocationMessage{
		DegreesLatitude:  proto.Float64(-6.2),
		DegreesLongitude: proto.Float64(106.8),
		Caption:          proto.String("otw"),
	}}
	if got := DescribeQuotedSpecialContent(live); got != "[lokasi-live: otw (-6.2000,106.8000)]" {
		t.Fatalf("live location = %q", got)
	}
}

func TestDescribeQuotedSpecialEmptyAndWrapper(t *testing.T) {
	if got := DescribeQuotedSpecialContent(nil); got != "" {
		t.Fatalf("nil = %q", got)
	}
	if got := DescribeQuotedSpecialContent(&waE2E.Message{Conversation: proto.String("halo")}); got != "" {
		t.Fatalf("plain text = %q", got)
	}
	wrapped := &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{
		Message: &waE2E.Message{PollCreationMessage: pollMessage("P", "A")},
	}}
	if got := DescribeQuotedSpecialContent(wrapped); got != "[poll: P - A]" {
		t.Fatalf("wrapped poll = %q", got)
	}
}
