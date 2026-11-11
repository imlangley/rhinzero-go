// plans.go — v1 CREDIT_PLANS / TOPUP_PACKAGES / getWibCreditWindow parity.
package credits

import (
	"fmt"
	"time"
)

// Plan is one v1 CREDIT_PLANS entry. Owner is unlimited (creditLimit ∞ in v1).
type Plan struct {
	Key         string
	Name        string
	CreditLimit int // base daily allowance; Owner uses math.MaxInt via Unlimited
	Price       int // IDR
	Unlimited   bool
}

// Plans is the v1 plan table (keys and values copied verbatim from creditCore.js).
var Plans = map[string]Plan{
	"free":  {Key: "free", Name: "Free", CreditLimit: 40, Price: 0},
	"lite":  {Key: "lite", Name: "Lite", CreditLimit: 250, Price: 10000},
	"plus":  {Key: "plus", Name: "Plus", CreditLimit: 700, Price: 20000},
	"pro":   {Key: "pro", Name: "Pro", CreditLimit: 1800, Price: 35000},
	"vip":   {Key: "vip", Name: "VIP", CreditLimit: 5000, Price: 75000},
	"owner": {Key: "owner", Name: "Owner", Unlimited: true},
}

// TopupPackage is one v1 TOPUP_PACKAGES entry (permanent credit bundles).
type TopupPackage struct {
	Key    string
	Name   string
	Price  int
	Credit int
}

// TopupPackages — v1 TOPUP_PACKAGES verbatim.
var TopupPackages = map[string]TopupPackage{
	"mini":   {Key: "mini", Name: "Mini", Price: 5000, Credit: 250},
	"basic":  {Key: "basic", Name: "Basic", Price: 10000, Credit: 600},
	"value":  {Key: "value", Name: "Value", Price: 20000, Credit: 1400},
	"jumbo":  {Key: "jumbo", Name: "Jumbo", Price: 50000, Credit: 4000},
	"sultan": {Key: "sultan", Name: "Sultan", Price: 100000, Credit: 9000},
}

// NormalizePlan maps any plan string onto a valid key (v1 normalizePlan):
// unknown values fall back to "free"; "owner" only survives when allowOwner.
func NormalizePlan(plan string, allowOwner bool) string {
	key := lowerTrim(plan)
	if key == "" {
		key = "free"
	}
	if key == "owner" && !allowOwner {
		return "free"
	}
	if _, ok := Plans[key]; ok {
		return key
	}
	return "free"
}

// WindowInfo describes the current 12h WIB credit window (v1
// getWibCreditWindow). Key matches store's daily_window_key format exactly.
type WindowInfo struct {
	Key            string        // "2026-11-11:00" / "2026-11-11:12"
	ResetAt        time.Time     // when this window rolls over
	Remaining      time.Duration // time until ResetAt
	NextResetLabel string        // "00:00 WIB" / "12:00 WIB"
}

// wibZone is fixed UTC+7 — WIB has no DST, so a fixed zone is exact.
var wibZone = time.FixedZone("WIB", 7*60*60)

// WIBWindow resolves the 12-hour WIB window covering now (UTC+7 math, v1
// parity: window hour is 0 or 12 local).
func WIBWindow(now time.Time) WindowInfo {
	wib := now.In(wibZone)
	windowHour := 0
	if wib.Hour() >= 12 {
		windowHour = 12
	}
	nextHour := 12
	if windowHour == 12 {
		nextHour = 0
	}
	start := time.Date(wib.Year(), wib.Month(), wib.Day(), windowHour, 0, 0, 0, wibZone)
	resetAt := start.Add(12 * time.Hour)
	return WindowInfo{
		Key:            fmt.Sprintf("%04d-%02d-%02d:%02d", wib.Year(), int(wib.Month()), wib.Day(), windowHour),
		ResetAt:        resetAt,
		Remaining:      resetAt.Sub(now),
		NextResetLabel: fmt.Sprintf("%02d:00 WIB", nextHour),
	}
}

// EffectiveDailyAllowance returns plan base + affinity bonus for the window.
// Owners are unlimited (allowance is nominal); unlimited plans take no
// affinity bonus (v1 calculateCreditStatus parity).
func EffectiveDailyAllowance(plan string, tier AffinityTier, isOwner bool) int {
	if isOwner {
		return unlimitedAllowance
	}
	p := Plans[NormalizePlan(plan, false)]
	if p.Unlimited {
		return unlimitedAllowance
	}
	return p.CreditLimit + affinityCreditBonus[string(tier)]
}

// unlimitedAllowance stands in for v1's Infinity in int form; callers treat
// any plan whose Unlimited flag is set (or isOwner) as uncapped rather than
// comparing against this number.
const unlimitedAllowance = 1<<31 - 1

func lowerTrim(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}
