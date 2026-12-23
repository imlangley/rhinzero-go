package interactive

import "testing"

func TestBodyWithoutHeadingDropsOnlyTheRepeatedTitle(t *testing.T) {
	for _, tc := range []struct{ header, body, want string }{
		{"Info Bot", "*Info Bot*\n- *Versi*: 1", "- *Versi*: 1"},
		{"info bot", "*Info Bot*\n\nisi", "isi"},
		{"Menu", "*Info Bot*\nisi", "*Info Bot*\nisi"},
		{"Menu", "Menu\nisi", "Menu\nisi"},
		{"Menu", "*Menu*", "*Menu*"},
		{"", "*Menu*\nisi", "*Menu*\nisi"},
	} {
		if got := bodyWithoutHeading(tc.header, tc.body); got != tc.want {
			t.Errorf("bodyWithoutHeading(%q, %q) = %q, want %q", tc.header, tc.body, got, tc.want)
		}
	}
}
