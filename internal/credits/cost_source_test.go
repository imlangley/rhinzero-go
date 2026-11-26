package credits

import "testing"

func TestSourceVerifiedTriggerCosts(t *testing.T) {
	// v1 toolkit/credit/featureCosts.js:31,143,191-201. Voice catalog
	// aliases have a separate dispatcher branch; this checks static lookup.
	for _, tc := range []struct {
		trigger string
		cost    int
	}{
		{"", 0}, {"swm", 1}, {"aipreset", 20}, {"naruto", 1},
		{"brat", 1}, {"brathd", 2}, {"voice", 8}, {"tts", 8}, {"vn", 8},
		{"remini", 8}, {"hd", 8}, {"remind", 1}, {"checklist", 1},
	} {
		if got := CommandCost(tc.trigger).Cost; got != tc.cost {
			t.Errorf("CommandCost(%q) = %d, want %d", tc.trigger, got, tc.cost)
		}
	}
}
