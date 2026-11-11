package commands

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestBuildOwnerContactsFromStrings verifies the string-phone fallback path
// (v1 normalizeOwnerContactNumber + global.owner fallback — others.js:37-57).
func TestBuildOwnerContactsFromStrings(t *testing.T) {
	raw := []json.RawMessage{
		json.RawMessage(`"628123456789"`),
		json.RawMessage(`"+628999000111"`),
	}
	contacts := buildOwnerContacts(raw, nil, nil)
	if got := len(contacts); got != 2 {
		t.Fatalf("len(contacts) = %d, want 2", got)
	}
	if strings.Contains(contacts[0].Vcard, "628123456789") && strings.Contains(contacts[0].Vcard, "waid=") {
		// pass
	} else {
		t.Fatalf("vcard[0] = %q, want waid-digits", contacts[0].Vcard)
	}
	if contacts[0].Name != "+628123456789" {
		t.Fatalf("name[0] = %q, want +628123456789", contacts[0].Name)
	}
}

// TestBuildOwnerContactsFallback verifies the FileConfig.Owner phone fallback
// when menu.ownerContacts is empty (v1 others.js:50-51: "const fallbackNumbers =
// Array.isArray(global.owner) ? global.owner : []").
func TestBuildOwnerContactsFallback(t *testing.T) {
	contacts := buildOwnerContacts(nil, nil, []string{"081211111111", "089999999999"})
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
	contacts := buildOwnerContacts(raw, nil, nil)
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
	if len(buildOwnerContacts(nil, nil, nil)) != 0 {
		t.Fatal("empty should produce zero contacts")
	}
}
