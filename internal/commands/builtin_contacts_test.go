package commands

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
)

// TestBuildOwnerContactsFromStrings verifies the string-phone fallback path
// (v1 normalizeOwnerContactNumber + global.owner fallback — others.js:37-57).
func TestBuildOwnerContactsFromStrings(t *testing.T) {
	raw := []json.RawMessage{
		json.RawMessage(`"628123456789"`),
		json.RawMessage(`"+628999000111"`),
	}
	contacts := buildOwnerContacts(raw, nil, nil, "Boss Owner")
	if got := len(contacts); got != 2 {
		t.Fatalf("len(contacts) = %d, want 2", got)
	}
	if strings.Contains(contacts[0].Vcard, "628123456789") && strings.Contains(contacts[0].Vcard, "waid=") {
		// pass
	} else {
		t.Fatalf("vcard[0] = %q, want waid-digits", contacts[0].Vcard)
	}
	if contacts[0].Name != "Boss Owner" {
		t.Fatalf("name[0] = %q, want configured OwnerName", contacts[0].Name)
	}
}

// TestBuildOwnerContactsFallback verifies the FileConfig.Owner phone fallback
// when menu.ownerContacts is empty (v1 others.js:50-51: "const fallbackNumbers =
// Array.isArray(global.owner) ? global.owner : []").
func TestBuildOwnerContactsFallback(t *testing.T) {
	contacts := buildOwnerContacts(nil, nil, []string{"081211111111", "089999999999"}, "")
	if got := len(contacts); got != 2 {
		t.Fatalf("fallback len = %d, want 2", got)
	}
	for _, c := range contacts {
		if strings.Count(c.Vcard, "\n") < 3 {
			t.Fatalf("vcard too short: %q", c.Vcard)
		}
	}
}

// TestBuildOwnerContactsFromObjects verifies the full-object path
// (v1 buildOwnerContacts: number/displayName/email/url — others.js:48-55).
func TestBuildOwnerContactsFromObjects(t *testing.T) {
	raw := []json.RawMessage{
		json.RawMessage(`{"number":"628123000000","displayName":"Rhin","email":"rhin@example.com","url":"https://wa.me/628123000000"}`),
	}
	contacts := buildOwnerContacts(raw, nil, nil, "")
	if got := len(contacts); got != 1 {
		t.Fatalf("len = %d, want 1", got)
	}
	if contacts[0].Name != "Rhin" {
		t.Fatalf("name = %q, want Rhin", contacts[0].Name)
	}
	if !strings.Contains(contacts[0].Vcard, "EMAIL") {
		t.Fatalf("vcard missing email: %q", contacts[0].Vcard)
	}
}

// TestBuildOwnerContactsEmpty returns the "kontak owner belum dikonfigurasi"
// text when no contacts and no fallback — handled by the handler itself in
// smoke_test via .owner smoke test.
func TestBuildOwnerContactsEmpty(t *testing.T) {
	if len(buildOwnerContacts(nil, nil, nil, "")) != 0 {
		t.Fatal("empty should produce zero contacts")
	}
}

// TestBuildOwnerContactsJSONNumber accepts a bare JSON number element: v1
// coerces every element with String(contact?.number || contact), so a numeric
// phone is valid and must not be silently skipped (menu-review F6).
func TestBuildOwnerContactsJSONNumber(t *testing.T) {
	raw := []json.RawMessage{
		json.RawMessage(`628123456789`),
		json.RawMessage(`628999000111`),
	}
	contacts := buildOwnerContacts(raw, nil, nil, "")
	if got := len(contacts); got != 2 {
		t.Fatalf("len(contacts) = %d, want 2 (JSON numbers must not be dropped)", got)
	}
	if !strings.Contains(contacts[0].Vcard, "waid=628123456789:+628123456789") {
		t.Fatalf("vcard[0] = %q, want waid digits", contacts[0].Vcard)
	}
	if contacts[0].Name != "Owner" {
		t.Fatalf("name[0] = %q, want default Owner", contacts[0].Name)
	}
}

// TestVcardEscape pins RFC 6350 §3.4 escaping of the values that could
// otherwise forge card structure (newline) or break field splitting.
func TestVcardEscape(t *testing.T) {
	cases := map[string]string{
		`plain`:        `plain`,
		"a\nEND:VCARD": `a\nEND:VCARD`,
		"a;b,c":        `a\;b\,c`,
		`a\b`:          `a\\b`,
		"":             "",
	}
	for in, want := range cases {
		if got := vcardEscape(in); got != want {
			t.Errorf("vcardEscape(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestBuildOwnerContactsVcardInjection proves an injected newline in a
// displayName cannot terminate the vCard early.
func TestBuildOwnerContactsVcardInjection(t *testing.T) {
	raw := []json.RawMessage{
		json.RawMessage(`{"number":"628123000000","displayName":"evil\nEND:VCARD\nBEGIN:VCARD"}`),
	}
	contacts := buildOwnerContacts(raw, nil, nil, "")
	if len(contacts) != 1 {
		t.Fatalf("len = %d, want 1", len(contacts))
	}
	vc := contacts[0].Vcard
	// Count STRUCTURAL (unindented, unescaped) card delimiters: exactly one
	// BEGIN/END pair, and the injected text kept escaped on the FN line.
	var begins, ends int
	for _, line := range strings.Split(vc, "\n") {
		switch line {
		case "BEGIN:VCARD":
			begins++
		case "END:VCARD":
			ends++
		}
	}
	if begins != 1 || ends != 1 {
		t.Fatalf("vcard structure forged: begins=%d ends=%d in %q", begins, ends, vc)
	}
	if !strings.Contains(vc, `FN:evil\nEND:VCARD\nBEGIN:VCARD`) {
		t.Fatalf("newlines were not escaped: %q", vc)
	}
}

// TestOwnerContactsNoConfig asserts the handler replies "kontak owner belum
// dikonfigurasi" when neither menu.ownerContacts nor FileConfig.Owner is set.
func TestOwnerContactsNoConfig(t *testing.T) {
	h := newHarness(t)
	if got := h.reply(t, "own-no-cfg", userJID, "owner"); !strings.Contains(got, "kontak owner belum dikonfigurasi") {
		t.Fatalf("owner reply = %q, want no-config message", got)
	}
}

// TestOwnerContactsRegistered verifies the command and its aliases are all
// resolvable (v1 listmenu:["ownercontact"] — others.js:~105).
func TestOwnerContactsRegistered(t *testing.T) {
	h := newHarness(t)
	for _, name := range []string{"owner", "ownercontact", "kontakowner", "contactowner", "ownercontacts"} {
		if _, ok := h.router.Lookup(name); !ok {
			t.Errorf("command %q not registered", name)
		}
	}
}

// TestOwnerContactsSendsContactsArray asserts the happy path sends a
// ContactsArrayMessage with the configured display name and one ContactMessage
// per owner (v1 sendOwnerContacts — others.js:84-98).
func TestOwnerContactsSendsContactsArray(t *testing.T) {
	h := newHarness(t)
	if err := h.cfg.Update(func(fc *config.FileConfig) error {
		fc.Cfg.Menu.OwnerContacts = []json.RawMessage{
			json.RawMessage(`{"number":"628123000000","displayName":"Rhin"}`),
		}
		fc.Owner = []string{"628999000111"}
		return nil
	}); err != nil {
		t.Fatalf("seed owner contacts: %v", err)
	}
	h.run(t, "own-send", userJID, "owner")
	if len(h.msgr.sent) != 1 {
		t.Fatalf("sends = %d, want 1 ContactsArrayMessage", len(h.msgr.sent))
	}
	cam := h.msgr.sent[0].GetContactsArrayMessage()
	if cam == nil {
		t.Fatalf("sent message is not ContactsArrayMessage: %+v", h.msgr.sent[0])
	}
	if cam.GetDisplayName() != "1 Kontak" {
		t.Fatalf("displayName = %q, want 1 Kontak", cam.GetDisplayName())
	}
	if got := len(cam.GetContacts()); got != 1 {
		t.Fatalf("contacts = %d, want 1 (configured list wins over Owner fallback)", got)
	}
	vcard := cam.GetContacts()[0].GetVcard()
	if !strings.Contains(vcard, "628123000000") || !strings.Contains(vcard, "FN:Rhin") {
		t.Fatalf("vcard = %q, want digits+FN:Rhin", vcard)
	}
}
