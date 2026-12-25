package credits

import (
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/store"
)

func TestOwnPricesReplaceOnlyValidEntries(t *testing.T) {
	t.Cleanup(func() { SetPrices(nil) })
	SetPrices(&config.PriceCfg{
		Commands: map[string]int{"txt2img": 50, "gtts": 0, "remini": -1, "menu": 9, "ai_confirm": 9, "play": 7},
		Plans:    map[string]config.PlanPrice{"lite": {Limit: 300, Price: 12000}, "pro": {Limit: 0, Price: 1}, "owner": {Limit: 5}},
		Topups:   map[string]config.TopupPrice{"mini": {Credit: 300, Price: 6000}, "lain": {Credit: 1}},
	})
	for name, want := range map[string]int{"txt2img": 50, "gtts": 0, "remini": 8, "menu": 0, "ai_confirm": 0, "play": 7, "baru": 1} {
		if got := CommandCost(name); got.Cost != want || got.ExemptReadOnly != (want == 0) {
			t.Errorf("%s = %+v, want %d", name, got, want)
		}
	}
	plans, topups := CurrentPlans(), CurrentTopups()
	if plans["lite"].CreditLimit != 300 || plans["pro"].CreditLimit != 1800 || !plans["owner"].Unlimited || topups["mini"].Credit != 300 || len(topups) != len(TopupPackages) {
		t.Fatalf("plans = %+v, topups = %+v", plans, topups)
	}
	// The ledger charges by the same limit the status shows.
	if store.PlanLimit("lite") != 300 || store.PlanLimit("pro") != 1800 {
		t.Fatalf("ledger limits = %d, %d", store.PlanLimit("lite"), store.PlanLimit("pro"))
	}
	SetPrices(nil)
	if CommandCost("txt2img").Cost != 35 || CurrentPlans()["lite"].CreditLimit != 250 || store.PlanLimit("lite") != 250 {
		t.Fatal("the defaults did not come back")
	}
}
