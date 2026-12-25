package panel

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/store"
)

type planPrice struct {
	credits.Plan
	Changed bool `json:"changed"`
}

type topupPrice struct {
	credits.TopupPackage
	Changed bool `json:"changed"`
}

type commandPrice struct {
	Name    string `json:"name"`
	Cost    int    `json:"cost"`
	Fixed   bool   `json:"fixed"`
	Changed bool   `json:"changed"`
}

type priceBody struct {
	Kind   string `json:"kind"` // command, plan or topup
	Key    string `json:"key"`
	Cost   int    `json:"cost"`
	Limit  int    `json:"limit"`
	Credit int    `json:"credit"`
	Price  int    `json:"price"`
	Reset  bool   `json:"reset"` // back to the built-in price
}

func (s *Server) ownPrices() config.PriceCfg {
	if s.opts.Config != nil {
		if p := s.opts.Config.Snapshot().Cfg.Prices; p != nil {
			return *p
		}
	}
	return config.PriceCfg{}
}

func (s *Server) pricing(*http.Request) (any, error) {
	rt := s.runtime.Load()
	if rt == nil {
		return nil, errStarting
	}
	own := s.ownPrices()
	plans := []planPrice{}
	for _, p := range credits.CurrentPlans() {
		_, changed := own.Plans[p.Key]
		plans = append(plans, planPrice{p, changed})
	}
	// The unlimited owner plan comes last; the others keep their built-in order.
	slices.SortFunc(plans, func(a, b planPrice) int {
		if a.Unlimited != b.Unlimited {
			if a.Unlimited {
				return 1
			}
			return -1
		}
		return credits.Plans[a.Key].CreditLimit - credits.Plans[b.Key].CreditLimit
	})
	topups := []topupPrice{}
	for _, t := range credits.CurrentTopups() {
		_, changed := own.Topups[t.Key]
		topups = append(topups, topupPrice{t, changed})
	}
	slices.SortFunc(topups, func(a, b topupPrice) int {
		return credits.TopupPackages[a.Key].Price - credits.TopupPackages[b.Key].Price
	})
	prices := []commandPrice{}
	for _, route := range rt.Deps.Router.Routes() {
		if name := route.Spec.Name; !route.Spec.Hidden && !route.Spec.OwnerOnly {
			_, changed := own.Commands[name]
			prices = append(prices, commandPrice{Name: name, Cost: credits.CommandCost(name).Cost, Fixed: credits.FixedPrice(name), Changed: changed})
		}
	}
	slices.SortFunc(prices, func(a, b commandPrice) int { return strings.Compare(a.Name, b.Name) })
	return map[string]any{"plans": plans, "topups": topups, "commands": prices}, nil
}

// setPrice changes one price, or takes the owner's own price away again.
func (s *Server) setPrice(r *http.Request) (any, error) {
	d, err := s.configured()
	if err != nil {
		return nil, err
	}
	var body priceBody
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	n := noteOf(r)
	n.before, n.target, err = priceNow(d, body)
	if err != nil {
		return nil, err
	}
	if err := checkPrice(body); err != nil {
		return nil, badRequest(fmt.Sprintf("Angkanya di luar batas. Harga perintah 0 sampai %d kredit, jatah dan isi kredit minimal 1.", credits.MaxCommandCost))
	}
	err = d.Config.UpdateFrom(store.OriginPanel, 0, func(c *config.FileConfig) error {
		if c.Cfg.Prices == nil {
			c.Cfg.Prices = &config.PriceCfg{}
		}
		p := c.Cfg.Prices
		switch body.Kind {
		case "command":
			p.Commands = withPrice(p.Commands, body.Key, body.Cost, body.Reset)
		case "plan":
			p.Plans = withPrice(p.Plans, body.Key, config.PlanPrice{Limit: body.Limit, Price: body.Price}, body.Reset)
		case "topup":
			p.Topups = withPrice(p.Topups, body.Key, config.TopupPrice{Credit: body.Credit, Price: body.Price}, body.Reset)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	n.after, _, err = priceNow(d, body)
	return true, err
}

func withPrice[T any](all map[string]T, key string, v T, reset bool) map[string]T {
	out := map[string]T{}
	for k, have := range all {
		out[k] = have
	}
	if out[key] = v; reset {
		delete(out, key)
	}
	return out
}

func checkPrice(b priceBody) error {
	if b.Reset {
		return nil
	}
	switch b.Kind {
	case "command":
		return credits.CheckCommandPrice(b.Key, b.Cost)
	case "plan":
		return credits.CheckPlanPrice(b.Key, config.PlanPrice{Limit: b.Limit, Price: b.Price})
	case "topup":
		return credits.CheckTopupPrice(b.Key, config.TopupPrice{Credit: b.Credit, Price: b.Price})
	}
	return errors.New("panel: unknown price")
}

// priceNow words the price in use for the log; an unknown key is not found.
func priceNow(d *commands.Deps, b priceBody) (price, target string, err error) {
	switch b.Kind {
	case "command":
		if route, ok := d.Router.Lookup(b.Key); ok && route.Spec.Name == b.Key {
			return fmt.Sprintf("%d kredit", credits.CommandCost(b.Key).Cost), "." + b.Key, nil
		}
	case "plan":
		if p, ok := credits.CurrentPlans()[b.Key]; ok && !p.Unlimited {
			return fmt.Sprintf("%d kredit, Rp%d", p.CreditLimit, p.Price), "Paket " + p.Name, nil
		}
	case "topup":
		if t, ok := credits.CurrentTopups()[b.Key]; ok {
			return fmt.Sprintf("%d kredit, Rp%d", t.Credit, t.Price), "Isi ulang " + t.Name, nil
		}
	}
	return "", "", notFound("Harga itu tidak ditemukan.")
}
