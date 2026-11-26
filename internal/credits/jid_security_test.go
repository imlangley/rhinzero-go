package credits

import "testing"

func TestOwnerMatcherKeepsLIDAndPhoneNamespacesSeparateParityFixtures(t *testing.T) {
	phoneOwner := NewOwnerMatcher([]string{"628123456789"}, nil)
	lidOwner := NewOwnerMatcher(nil, []string{"30168034869324@lid"})
	for _, tc := range []struct {
		name    string
		matcher *OwnerMatcher
		jid     string
		lid     string
		want    bool
	}{
		{"phone pair", phoneOwner, "628123456789@s.whatsapp.net", "30168034869324@lid", true},
		{"LID digits are not a phone", phoneOwner, "628123456789@lid", "628123456789@lid", false},
		{"LID alternative cannot impersonate phone", phoneOwner, "628000000000@s.whatsapp.net", "628123456789@lid", false},
		{"explicit LID", lidOwner, "30168034869324:2@lid", "", true},
		{"phone digits are not an explicit LID", lidOwner, "30168034869324@s.whatsapp.net", "", false},
		{"group digits are not a phone", phoneOwner, "628123456789@g.us", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.matcher.IsOwner(tc.jid, tc.lid); got != tc.want {
				t.Fatalf("IsOwner(%q, %q) = %v, want %v", tc.jid, tc.lid, got, tc.want)
			}
		})
	}
}

// TestOwnerMatcherKeepsLIDAndPhoneNamespacesSeparate guards the owner identity
// boundary: PN and LID are distinct namespaces, and only a namespaced identity
// (phone or explicitly configured LID) can grant owner privilege. All values
// here are synthetic fixtures, never real operator identities.
func TestOwnerMatcherKeepsLIDAndPhoneNamespacesSeparate(t *testing.T) {
	phoneOwner := NewOwnerMatcher([]string{"1000001"}, nil)
	lidDigitsOwner := NewOwnerMatcher(nil, []string{"1000001@lid"})
	opaqueLIDOwner := NewOwnerMatcher(nil, []string{"opaque-owner@lid"})

	cases := []struct {
		name    string
		matcher *OwnerMatcher
		jid     string
		lid     string
		want    bool
	}{
		// Configured phone formatting and device suffixes still match.
		{"configured phone", phoneOwner, "1000001@s.whatsapp.net", "", true},
		{"configured phone with device", phoneOwner, "1000001:14@s.whatsapp.net", "", true},
		// A LID sharing the owner phone's digits must not impersonate it.
		{"same-digit LID cannot be phone", phoneOwner, "1000001@lid", "", false},
		{"same-digit LID param cannot be phone", phoneOwner, "", "1000001@lid", false},
		// Group and unknown servers never grant owner.
		{"group jid is not owner", phoneOwner, "1000001@g.us", "", false},
		{"unknown server is not owner", phoneOwner, "1000001@broadcast", "", false},
		// Explicit LID owners match, including a device suffix; phone digits
		// still cannot cross into the LID namespace.
		{"explicit numeric LID", lidDigitsOwner, "1000001@lid", "", true},
		{"explicit numeric LID with device", lidDigitsOwner, "1000001:2@lid", "", true},
		{"phone digits cannot be explicit LID", lidDigitsOwner, "1000001@s.whatsapp.net", "", false},
		{"opaque LID", opaqueLIDOwner, "opaque-owner@lid", "", true},
		{"opaque LID with device", opaqueLIDOwner, "opaque-owner:3@lid", "", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.matcher.IsOwner(tc.jid, tc.lid); got != tc.want {
				t.Fatalf("IsOwner(%q, %q) = %v, want %v", tc.jid, tc.lid, got, tc.want)
			}
		})
	}

	// Reload atomically swaps namespaces: the old phone must stop matching and
	// the new explicit LID must start matching.
	reload := NewOwnerMatcher([]string{"1000001"}, nil)
	reload.Reload(nil, []string{"opaque-owner@lid"})
	if reload.IsOwner("1000001@s.whatsapp.net", "") {
		t.Fatal("old phone owner still matches after reload")
	}
	if !reload.IsOwner("opaque-owner@lid", "") {
		t.Fatal("new explicit LID owner does not match after reload")
	}
}
