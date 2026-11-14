// theme.go — the shared Rhinzero presentation frame (v1
// toolkit/ui/messageText.js cyberBox: ╭─⬡〔 ✦ *TITLE* 〕─⬡ / │ ▸ line / ╰─⬡).
// Every bot-owned card (menu/about/profile/pricing/affinity/set) renders
// through cyberBox so replies look uniform; raw provider/AI/user text never
// passes through here. No emoji stripping: caller content is rendered as-is.
package commands

import (
	"strings"

	"github.com/imlangley/rhinzero-go/internal/config"
)

// botNameOf reads the runtime BotName, falling back to the v1 brand default.
func botNameOf(dp *Deps) string {
	if dp != nil && dp.Config != nil {
		if snap := dp.Config.Snapshot(); snap != nil && snap.BotName != "" {
			return snap.BotName
		}
	}
	return "Rhinzero"
}

// botNameFromCfg is botNameOf for call sites that already hold a snapshot.
func botNameFromCfg(cfg *config.FileConfig) string {
	if cfg != nil && cfg.BotName != "" {
		return cfg.BotName
	}
	return "Rhinzero"
}

// cyberBox renders the canonical frame: a bold ✦ title row, one `│ ▸` row per
// logical line, and the short ╰─⬡ foot. A logical line containing newlines
// wraps with aligned `│` continuation rows (no ▸). Empty lines are dropped;
// entries are trimmed. Empty title omits the bracket segment entirely.
func cyberBox(title string, lines ...string) string {
	var b strings.Builder
	if strings.TrimSpace(title) != "" {
		b.WriteString("╭─⬡〔 ✦ *" + strings.TrimSpace(title) + "* 〕─⬡\n")
	} else {
		b.WriteString("╭─⬡\n")
	}
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		rows := strings.Split(trimmed, "\n")
		b.WriteString("│ ▸ " + rows[0] + "\n")
		for _, extra := range rows[1:] {
			b.WriteString("│   " + strings.TrimSpace(extra) + "\n")
		}
	}
	b.WriteString("╰─⬡")
	return b.String()
}
