package credits

import "testing"

func TestOwnerMatcherKeepsLIDAndPhoneNamespacesSeparate(t *testing.T) {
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
