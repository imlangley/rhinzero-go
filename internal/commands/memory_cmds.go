// memory_cmds.go — self-service user-facts controls.
//
// `.memory` lists the CURRENT user's own saved facts in their own DM,
// `.memory forget <key>` removes one exact key,
// `.memory forget-all confirm` clears the same scope, and
// `.memory forget-results` forgets the caller's own bounded result references.
//
// No model, quote, group, or foreign JID can read or delete another owner's
// facts. Reads/writes use the existing (chat,owner) store scope; the separate
// result-reference table is only touched by its own forget subcommand. Parent
// wires RegisterMemoryCommands into RegisterAll and adds the zero-cost entry.

package commands

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
)

// RegisterMemoryCommands registers the personal-memory control route. Facts
// themselves stay DM-only (the handler enforces it); in a group the only
// allowed action is `.memory forget-results` for the caller's own result
// references in that chat. Kept as a separate exported function so the parent
// owns RegisterAll/cost wiring.
func RegisterMemoryCommands(reg *dispatch.Registry, deps *Deps) error {
	return reg.Register(dispatch.RouteSpec{
		Name:        "memory",
		Category:    "personal",
		Description: "Fakta pribadi cuma di DM; di grup cuma `forget-results` (lupakan referensi hasil sendiri)",
		Handler:     deps.memoryCmd(),
	})
}

func (d *Deps) memoryCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if cc == nil || cc.Reply == nil {
			return &dispatch.UsageError{Message: "balasannya belum siap nih, coba lagi bentar ya."}
		}
		env := cc.Envelope
		chat := strings.TrimSpace(env.ChatJID)
		owner := strings.TrimSpace(env.SenderJID)
		prefix := env.Prefix
		if prefix == "" {
			prefix = "."
		}
		args := strings.TrimSpace(env.RawArgs)
		fields := strings.Fields(args)
		// In a group the ONLY allowed memory action is the caller's own
		// explicit result-reference forget for THIS chat. Every fact operation
		// below stays DM-only, so a group room can never read or delete facts.
		if env.IsGroup {
			if len(fields) == 1 && strings.EqualFold(fields[0], "forget-results") && chat != "" && owner != "" {
				if d == nil || d.DB == nil {
					return &dispatch.UsageError{Message: "memory-nya belum siap nih, coba lagi bentar ya."}
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				return d.memoryForgetResults(ctx, cc, chat, owner)
			}
			return &dispatch.UsageError{Message: fmt.Sprintf(
				"di grup lu cuma bisa pakai `%smemory forget-results` buat hapus referensi hasil sendiri di chat ini. fakta pribadi cuma bisa diakses dari DM ya.",
				prefix)}
		}
		// Group and foreign-scope access is denied even for an owner: facts are
		// the current user's own private memory only.
		if chat == "" || owner == "" || chat != owner || strings.HasSuffix(owner, "@g.us") {
			return &dispatch.UsageError{Message: "memory pribadi cuma bisa dibuka dari DM lu sendiri ya."}
		}
		if d == nil || d.DB == nil {
			return &dispatch.UsageError{Message: "memory-nya belum siap nih, coba lagi bentar ya."}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		switch {
		case args == "":
			return d.memoryList(ctx, cc, chat, owner, prefix)
		case strings.EqualFold(fields[0], "forget"):
			key := strings.TrimSpace(args[len(fields[0]):])
			if key == "" {
				return &dispatch.UsageError{Message: fmt.Sprintf("pakai `%smemory forget <key>` ya.", prefix)}
			}
			return d.memoryForget(ctx, cc, chat, owner, key)
		case strings.EqualFold(fields[0], "forget-results"):
			if len(fields) != 1 {
				return &dispatch.UsageError{Message: fmt.Sprintf("pakai `%smemory forget-results` ya.", prefix)}
			}
			return d.memoryForgetResults(ctx, cc, chat, owner)
		case strings.EqualFold(fields[0], "forget-all"):
			if len(fields) != 2 || !strings.EqualFold(fields[1], "confirm") {
				return &dispatch.UsageError{Message: fmt.Sprintf(
					"buat hapus semua fakta, ketik `%smemory forget-all confirm` ya. tanpa `confirm`, ga ada yang dihapus.", prefix)}
			}
			return d.memoryForgetAll(ctx, cc, chat, owner)
		default:
			return &dispatch.UsageError{Message: fmt.Sprintf(
				"ketik `%smemory`, `%smemory forget <key>`, `%smemory forget-all confirm`, atau `%smemory forget-results` ya.",
				prefix, prefix, prefix, prefix)}
		}
	}
}

func (d *Deps) memoryList(ctx context.Context, cc *dispatch.CommandContext, chat, owner, prefix string) error {
	facts, err := d.DB.ListUserFacts(ctx, chat, owner)
	if err != nil {
		return fmt.Errorf("memory list: %w", err)
	}
	if len(facts) == 0 {
		return replyText(ctx, cc, "belum ada fakta pribadi yang disimpan nih.")
	}
	sort.Slice(facts, func(i, j int) bool { return facts[i].Key < facts[j].Key })
	var b strings.Builder
	b.WriteString("fakta pribadi yang lu simpan buat chat ini:\n")
	for _, fact := range facts {
		key := memorySafeField(fact.Key, store.MaxUserFactKeyRunes)
		value := memorySafeField(fact.Value, store.MaxUserFactValueRunes)
		if memoryFactSensitive(key, fact.Value) {
			value = "(gua ga tampilin demi keamanan)"
		}
		fmt.Fprintf(&b, "- %s: %s\n", key, value)
	}
	fmt.Fprintf(&b, "\nbuat hapus satu, ketik `%smemory forget <key>`; hapus semua pakai `%smemory forget-all confirm`; atau hapus referensi hasil pakai `%smemory forget-results` ya.", prefix, prefix, prefix)
	return replyText(ctx, cc, b.String())
}

// memoryForgetResults forgets the caller's own bounded result references in the
// current chat (DM or group). It is the explicit scoped forget for W4; another
// requester's rows are never touched and no conversation history/facts or
// action memory are removed.
func (d *Deps) memoryForgetResults(ctx context.Context, cc *dispatch.CommandContext, chat, owner string) error {
	removed, err := d.DB.DeleteResultRefs(ctx, chat, owner)
	if err != nil {
		return fmt.Errorf("memory forget-results: %w", err)
	}
	if removed == 0 {
		return &dispatch.UsageError{Message: "belum ada referensi hasil yang disimpan buat dihapus nih."}
	}
	cc.MarkEffect()
	return replyText(ctx, cc, fmt.Sprintf("%d referensi hasil dihapus.", removed))
}

func (d *Deps) memoryForget(ctx context.Context, cc *dispatch.CommandContext, chat, owner, wanted string) error {
	facts, err := d.DB.ListUserFacts(ctx, chat, owner)
	if err != nil {
		return fmt.Errorf("memory forget: %w", err)
	}
	match := ""
	for _, fact := range facts {
		if strings.EqualFold(fact.Key, wanted) {
			match = fact.Key
			break
		}
	}
	if match == "" {
		return &dispatch.UsageError{Message: "gua ga nemu fakta dengan key itu."}
	}
	update, err := d.DB.UpsertUserFacts(ctx, chat, owner, []store.UserFact{{Key: match, Value: ""}})
	if err != nil {
		return fmt.Errorf("memory forget: %w", err)
	}
	if update.Removed == 0 {
		return &dispatch.UsageError{Message: "gua ga nemu fakta dengan key itu."}
	}
	// Mutation confirmed before the reply: a later send failure must not replay
	// the delete.
	cc.MarkEffect()
	return replyText(ctx, cc, fmt.Sprintf("fakta `%s` udah gua hapus.", memorySafeField(match, store.MaxUserFactKeyRunes)))
}

func (d *Deps) memoryForgetAll(ctx context.Context, cc *dispatch.CommandContext, chat, owner string) error {
	removed, err := d.DB.ClearUserFacts(ctx, chat, owner)
	if err != nil {
		return fmt.Errorf("memory forget-all: %w", err)
	}
	if removed == 0 {
		return &dispatch.UsageError{Message: "belum ada fakta yang disimpan nih."}
	}
	cc.MarkEffect()
	return replyText(ctx, cc, fmt.Sprintf("%d fakta dihapus.", removed))
}

// memorySafeField bounds and defuses legacy/untrusted rows before rendering:
// controls become spaces, prompt/markup markers are neutralized, whitespace is
// collapsed and the rune cap matches the store.
func memorySafeField(raw string, maxRunes int) string {
	s := strings.Map(func(r rune) rune {
		if r == 0 || unicode.IsControl(r) {
			return ' '
		}
		return r
	}, raw)
	s = strings.NewReplacer("[", "(", "]", ")", "<", "(", ">", ")", "`", "'", "|", "/").Replace(s)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > maxRunes {
		s = string([]rune(s)[:maxRunes])
	}
	return s
}

// memoryFactSensitive is a conservative legacy-row guard: the store already
// rejects these on write, but an older row must never be rendered verbatim.
func memoryFactSensitive(key, value string) bool {
	k := strings.ToLower(key)
	for _, token := range []string{
		"password", "passwd", "sandi", "otp", "pin", "token", "apikey",
		"secret", "rahasia", "cvv", "cvc", "ktp", "nik", "rekening", "norek",
	} {
		if strings.Contains(k, token) {
			return true
		}
	}
	digits := 0
	for _, r := range value {
		if unicode.IsDigit(r) {
			digits++
		}
	}
	if digits >= 10 {
		return true
	}
	low := strings.ToLower(value)
	if strings.Contains(value, "@") && strings.Contains(value, ".") {
		return true
	}
	for _, prefix := range []string{"sk-", "ghp_", "gho_", "ghs_", "xoxb-", "xoxp-", "bearer ", "akia"} {
		if strings.Contains(low, prefix) {
			return true
		}
	}
	return false
}
