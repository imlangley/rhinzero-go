package mention

import (
	"reflect"
	"strings"
	"testing"
)

func TestCanonicalPersonalJIDs(t *testing.T) {
	cases := []struct{ in, want string }{
		{"628123456789@s.whatsapp.net", "628123456789@s.whatsapp.net"},
		{"628123456789:14@s.whatsapp.net", "628123456789@s.whatsapp.net"},
		{" 628123456789@s.whatsapp.net ", "628123456789@s.whatsapp.net"},
		{"abc123@lid", "abc123@lid"},
		{"abc123:7@lid", "abc123@lid"},
		{"abc123:xyz@lid", ""},
		{"62811:1x@s.whatsapp.net", ""},
		{"62811:-1@s.whatsapp.net", ""},
		{"30168034869324@lid", "30168034869324@lid"},
		// Non-personal, non-explicit or invalid: never fabricate a PN.
		{"120363021212121212@g.us", ""},
		{"status@broadcast", ""},
		{"", ""},
		{"628123456789", ""},
		{"628123456789@c.us", ""},
		{"12@s.whatsapp.net", "12@s.whatsapp.net"},
		{"62812345678901234567890@s.whatsapp.net", ""},
		{"62abc@s.whatsapp.net", ""},
		{"ab c@lid", ""},
	}
	for _, tc := range cases {
		if got := Canonical(tc.in); got != tc.want {
			t.Errorf("Canonical(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestTokenNativeOnly(t *testing.T) {
	cases := []struct{ in, want string }{
		{"628123456789:3@s.whatsapp.net", "@628123456789"},
		{"abc123@lid", "@abc123"},
		{"120363021212121212@g.us", ""},
		{"bukan-jid", ""},
	}
	for _, tc := range cases {
		if got := Token(tc.in); got != tc.want {
			t.Errorf("Token(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestTargetsCanonicalUniqueOrdered(t *testing.T) {
	in := []string{
		"628123456789:3@s.whatsapp.net",
		"628123456789@s.whatsapp.net",
		"abc123@lid",
		"120363021212121212@g.us",
		"abc123@lid",
		"",
	}
	want := []string{"628123456789@s.whatsapp.net", "abc123@lid"}
	if got := Targets(in); !reflect.DeepEqual(got, want) {
		t.Fatalf("Targets = %v, want %v", got, want)
	}
}

func TestPassiveNeutralizesMentionTokens(t *testing.T) {
	cases := []struct {
		name string
		text string
		jids []string
		want string
	}{
		{"plain text", "halo semua", nil, "halo semua"},
		{"email", "kirim ke budi@example.com", nil, "kirim ke budi@example.com"},
		{"url", "lihat https://x.com/@62811", nil, "lihat https://x.com/@62811"},
		{"url query", "buka https://x.com/?q=@123456 ya", nil, "buka https://x.com/?q=@123456 ya"},
		{"query without scheme", "filter q=@123456 ya", nil, "filter q=@123456 ya"},
		{"code span", "`@62811@s.whatsapp.net`", nil, "`@62811@s.whatsapp.net`"},
		{"word fragment", "halo@62811@s.whatsapp.net", nil, "halo@62811@s.whatsapp.net"},
		{"full jid", "cek @62811@s.whatsapp.net ya", nil, "cek anggota ya"},
		{"trailing punct", "cek @62811@s.whatsapp.net, ya", nil, "cek anggota, ya"},
		{"device suffix", "cek @62811:14@s.whatsapp.net", nil, "cek anggota"},
		{"lid jid", "cek @30168034869324@lid", nil, "cek anggota"},
		{"raw long lid", "cek @30168034869324 ya", nil, "cek anggota ya"},
		{"bare lid literal", "id 123456@lid ya", nil, "id anggota ya"},
		{"bare pn literal", "wa 62811@s.whatsapp.net ya", nil, "wa anggota ya"},
		{"masked tail", "cek @6281****89 ya", nil, "cek anggota ya"},
		{"masked bullet", "cek @6281••••89 ya", nil, "cek anggota ya"},
		{"mask without at", "cek 6281****89 ya", nil, "cek 6281****89 ya"},
		{"bold mention", "halo *@62811* ya", nil, "halo *anggota* ya"},
		{"masked head", "cek ••••62811@lid ya", nil, "cek ••••62811@lid ya"},
		{"bare short digits", "cek @6281 ya", nil, "cek @6281 ya"},
		{"raw five digits", "cek @62811 ya", nil, "cek anggota ya"},
		{"too long digits", "cek @12345678901234567890123 ya", nil, "cek @12345678901234567890123 ya"},
		{"known short mention", "cek @6281 ya", []string{"6281@s.whatsapp.net"}, "cek anggota ya"},
		{"known lid mention", "cek @abc123 ya", []string{"abc123@lid"}, "cek anggota ya"},
		{"year", "tahun @2024", nil, "tahun @2024"},
		{"number", "harga 1000", nil, "harga 1000"},
		{"alone", "@62811@s.whatsapp.net", nil, "anggota"},
		{"parenthesized", "(@62811@s.whatsapp.net)", nil, "(anggota)"},
		{"no at sign", "tanpa mention", []string{"62811@s.whatsapp.net"}, "tanpa mention"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Passive(tc.text, tc.jids); got != tc.want {
				t.Fatalf("Passive(%q, %v) = %q, want %q", tc.text, tc.jids, got, tc.want)
			}
		})
	}
}

func TestVisibleExactStandaloneTokens(t *testing.T) {
	cases := []struct {
		name       string
		text       string
		candidates []string
		want       []string
	}{
		{"both tagged", "halo @628111 dan @628222",
			[]string{"628111@s.whatsapp.net", "628222@s.whatsapp.net"},
			[]string{"628111@s.whatsapp.net", "628222@s.whatsapp.net"}},
		{"candidate order", "halo @628222 dan @628111",
			[]string{"628111@s.whatsapp.net", "628222@s.whatsapp.net"},
			[]string{"628111@s.whatsapp.net", "628222@s.whatsapp.net"}},
		{"not a prefix", "halo @6281110", []string{"628111@s.whatsapp.net"}, nil},
		{"email", "kirim budi@628111.com", []string{"628111@s.whatsapp.net"}, nil},
		{"url", "lihat https://x.com/@628111", []string{"628111@s.whatsapp.net"}, nil},
		{"masked", "halo @628111****", []string{"628111@s.whatsapp.net"}, nil},
		{"masked middle", "halo @6281****89", []string{"6281@s.whatsapp.net"}, nil},
		{"mask without at", "halo 6281****89", []string{"6281@s.whatsapp.net"}, nil},
		{"bold mention", "halo *@628111*", []string{"628111@s.whatsapp.net"}, []string{"628111@s.whatsapp.net"}},
		{"code span", "`@628111`", []string{"628111@s.whatsapp.net"}, nil},
		{"no at sign", "halo 628111", []string{"628111@s.whatsapp.net"}, nil},
		{"lid bare", "halo @abc123", []string{"abc123@lid"}, []string{"abc123@lid"}},
		{"explicit lid", "halo @12345@lid", []string{"12345@s.whatsapp.net", "12345@lid"}, []string{"12345@lid"}},
		{"explicit pn", "halo @12345@s.whatsapp.net", []string{"12345@s.whatsapp.net", "12345@lid"}, []string{"12345@s.whatsapp.net"}},
		{"ambiguous bare", "halo @12345", []string{"12345@s.whatsapp.net", "12345@lid"}, nil},
		{"duplicate candidate", "halo @628111",
			[]string{"628111@s.whatsapp.net", "628111:4@s.whatsapp.net"},
			[]string{"628111@s.whatsapp.net"}},
		{"invalid candidate", "halo @120363021212121212",
			[]string{"120363021212121212@g.us"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Visible(tc.text, tc.candidates)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Visible(%q, %v) = %v, want %v", tc.text, tc.candidates, got, tc.want)
			}
		})
	}
}

func TestLabelSafeFallback(t *testing.T) {
	cases := []struct {
		name string
		jid  string
		arg  string
		want string
	}{
		{"readable", "62811@s.whatsapp.net", "Budi", "Budi"},
		{"lid readable", "abc123@lid", "Budi", "Budi"},
		{"no jid", "", "Budi", "Budi"},
		{"empty", "62811@s.whatsapp.net", "", "anggota"},
		{"jid as name", "62811@s.whatsapp.net", "62811@s.whatsapp.net", "anggota"},
		{"digits", "62811@s.whatsapp.net", "62811", "anggota"},
		{"phone formatted", "62811@s.whatsapp.net", "62 812-3456", "anggota"},
		{"masked", "62811@s.whatsapp.net", "6281****", "anggota"},
		{"mention", "62811@s.whatsapp.net", "@Budi", "anggota"},
		{"lid leak", "abc123@lid", "abc123@lid", "anggota"},
		{"lid localpart", "abc123@lid", "abc123", "anggota"},
		{"lid localpart case", "ABC123@lid", "abc123", "anggota"},
		{"too long", "62811@s.whatsapp.net", strings.Repeat("a", 65), "anggota"},
		{"control", "62811@s.whatsapp.net", "Budi\nAdmin", "anggota"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Label(tc.jid, tc.arg); got != tc.want {
				t.Fatalf("Label(%q, %q) = %q, want %q", tc.jid, tc.arg, got, tc.want)
			}
		})
	}
}

// TestSpansEnumerateCandidates pins the enumeration API the AI reply lane uses:
// one scanner pass, the whole token range (mask tail included), no guessed
// identity, and the same code/URL/email exclusions as Passive.
func TestSpansEnumerateCandidates(t *testing.T) {
	if got := Passive("cek @6281****89@lid dan @628111", nil); got != "cek anggota dan anggota" {
		t.Fatalf("overlapping masked JID: %q", got)
	}
	text := "halo @62811 dan @62811****89; `@62811` https://x.com/?q=@62811 budi@example.com"
	spans := Spans(text)
	if len(spans) != 2 {
		t.Fatalf("spans = %+v, want the two bare tokens", spans)
	}
	first, masked := spans[0], spans[1]
	if !first.At || first.User != "62811" || first.Server != "" || first.Masked || text[first.Start:first.End] != "@62811" {
		t.Fatalf("first span = %+v %q", first, text[first.Start:first.End])
	}
	if !masked.Masked || text[masked.Start:masked.End] != "@62811****89" {
		t.Fatalf("masked span = %+v %q", masked, text[masked.Start:masked.End])
	}
	// An explicit JID carries its canonical server and drops the device suffix.
	if sp := Spans("cek @62811:14@s.whatsapp.net"); len(sp) != 1 || !sp[0].At || sp[0].Server != "s.whatsapp.net" || sp[0].User != "62811" {
		t.Fatalf("explicit jid spans = %+v", sp)
	}
	// A literal JID without '@' is a candidate with At=false; the caller decides.
	if sp := Spans("id 123456@lid"); len(sp) != 1 || sp[0].At || sp[0].Server != "lid" {
		t.Fatalf("bare literal spans = %+v", sp)
	}
	if got := Spans("halo semua"); got != nil {
		t.Fatalf("plain text spans = %+v", got)
	}
}
