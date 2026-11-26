package search

import "testing"

func TestParseArgs(t *testing.T) {
	cases := []struct {
		name       string
		raw        string
		defAmount  int
		wantText   string
		wantAmount int
		wantPage   int
		wantNSFW   bool
		wantConf   bool
	}{
		{"plain", "hatsune miku", 5, "hatsune miku", 5, 1, false, false},
		{"geser", "hatsune miku --geser 10", 5, "hatsune miku", 10, 1, false, false},
		{"geser clamp", "x --geser 99", 5, "x", 10, 1, false, false},
		{"geser bare", "x --geser", 5, "x", 5, 1, false, false},
		{"page", "x --page 3", 5, "x", 5, 3, false, false},
		{"nsfw confirm", "x --nsfw --confirm", 5, "x", 5, 1, true, true},
		{"utf8", "café senja --geser 3", 5, "café senja", 3, 1, false, false},
		{"collapse", "  a   b  --geser 2 --page 2 ", 5, "a b", 2, 2, false, false},
		{"default clamp", "x", 99, "x", 5, 1, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseArgs(tc.raw, tc.defAmount)
			if got.Text != tc.wantText {
				t.Errorf("text = %q want %q", got.Text, tc.wantText)
			}
			if got.Amount != tc.wantAmount {
				t.Errorf("amount = %d want %d", got.Amount, tc.wantAmount)
			}
			if got.Page != tc.wantPage {
				t.Errorf("page = %d want %d", got.Page, tc.wantPage)
			}
			if got.NSFW != tc.wantNSFW {
				t.Errorf("nsfw = %v want %v", got.NSFW, tc.wantNSFW)
			}
			if got.Confirm != tc.wantConf {
				t.Errorf("confirm = %v want %v", got.Confirm, tc.wantConf)
			}
		})
	}
}

func TestBooruCandidates(t *testing.T) {
	got := booruCandidates("Hatsune Miku")
	if len(got) < 2 || got[0] != "hatsune_miku" {
		t.Fatalf("candidates = %v", got)
	}
	// Reversed two-word form + first-word wildcard, per v1 utils.js:180-185.
	if !contains(got, "miku_hatsune") {
		t.Errorf("reversed form missing: %v", got)
	}
	if !contains(got, "hatsune*") {
		t.Errorf("wildcard form missing: %v", got)
	}
	// Colon queries skip the extra forms (v1 guard).
	colon := booruCandidates("rating:general hatsune")
	if contains(colon, "general_rating:*") {
		t.Errorf("colon query produced bogus candidate: %v", colon)
	}
}

func TestCompactText(t *testing.T) {
	if got := compactText("  a   b  ", 40); got != "a b" {
		t.Errorf("collapse = %q", got)
	}
	if got := compactText("abcdef", 4); got != "abc…" {
		t.Errorf("truncate = %q", got)
	}
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
