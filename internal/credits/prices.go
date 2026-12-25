// prices.go — the owner's own prices on top of the built-in tables. The
// tables in costs.go and plans.go stay the defaults.
package credits

import (
	"errors"
	"maps"
	"strings"
	"sync/atomic"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/store"
)

// ErrPrice is a price outside what the bot accepts, or of something unknown.
var ErrPrice = errors.New("credits: invalid price")

const (
	MaxCommandCost = 1000
	maxPlanLimit   = 1_000_000
	maxTopup       = 10_000_000
	maxRupiah      = 100_000_000
)

type priceTable struct {
	commands map[string]int
	plans    map[string]Plan
	topups   map[string]TopupPackage
}

var ownPrices atomic.Pointer[priceTable]

// SetPrices puts the owner's prices to use at once. Entries that do not pass
// CheckPrice are left out, so a damaged file cannot make commands free.
func SetPrices(p *config.PriceCfg) {
	if p == nil {
		p = &config.PriceCfg{}
	}
	t := &priceTable{commands: map[string]int{}, plans: maps.Clone(Plans), topups: maps.Clone(TopupPackages)}
	limits := map[string]int64{}
	for name, cost := range p.Commands {
		if CheckCommandPrice(name, cost) == nil {
			t.commands[name] = cost
		}
	}
	for key, own := range p.Plans {
		if CheckPlanPrice(key, own) == nil {
			plan := t.plans[key]
			plan.CreditLimit, plan.Price = own.Limit, own.Price
			t.plans[key] = plan
			limits[key] = int64(own.Limit)
		}
	}
	for key, own := range p.Topups {
		if CheckTopupPrice(key, own) == nil {
			topup := t.topups[key]
			topup.Credit, topup.Price = own.Credit, own.Price
			t.topups[key] = topup
		}
	}
	store.SetPlanLimits(limits)
	ownPrices.Store(t)
}

// FixedPrice reports a command that stays free: it only shows something, or
// the action behind it is billed by itself.
func FixedPrice(name string) bool {
	spec, listed := commandCosts[name]
	_, free := zeroCostCommands[name]
	return free || (listed && spec.Cost == 0)
}

func CheckCommandPrice(name string, cost int) error {
	if name == "" || name != strings.ToLower(name) || FixedPrice(name) || cost < 0 || cost > MaxCommandCost {
		return ErrPrice
	}
	return nil
}

func CheckPlanPrice(key string, p config.PlanPrice) error {
	if plan, ok := Plans[key]; !ok || plan.Unlimited || p.Limit < 1 || p.Limit > maxPlanLimit || p.Price < 0 || p.Price > maxRupiah {
		return ErrPrice
	}
	return nil
}

func CheckTopupPrice(key string, p config.TopupPrice) error {
	if _, ok := TopupPackages[key]; !ok || p.Credit < 1 || p.Credit > maxTopup || p.Price < 0 || p.Price > maxRupiah {
		return ErrPrice
	}
	return nil
}

// CurrentPlans is the plan table in use. Callers must not change it.
func CurrentPlans() map[string]Plan {
	if t := ownPrices.Load(); t != nil {
		return t.plans
	}
	return Plans
}

// CurrentTopups is the top-up table in use. Callers must not change it.
func CurrentTopups() map[string]TopupPackage {
	if t := ownPrices.Load(); t != nil {
		return t.topups
	}
	return TopupPackages
}
