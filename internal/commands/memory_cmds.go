// memory_cmds.go — self-service user-facts controls.
//
// `.memory` lists the CURRENT user's own saved facts in their own DM,
// `.memory forget <key>` removes one exact key and
// `.memory forget-all confirm` clears the same scope.
//
// No model, quote, group, or foreign JID can read or delete another owner's
// facts. Reads/writes use the existing (chat,owner) store scope; no migration,
// import, TTL or retention change. Parent wires RegisterMemoryCommands into
// RegisterAll and adds the zero-cost entry.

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

// RegisterMemoryCommands registers the DM-only memory control route. Kept as a
// separate exported function so the parent owns RegisterAll/cost wiring.
func RegisterMemoryCommands(reg *dispatch.Registry, deps *Deps) error {
	return reg.Register(dispatch.RouteSpec{
		Name:        "memory",
		Category:    "personal",
		PrivateOnly: true,
		Description: "Lihat/lupakan fakta pribadi yang lu simpan (DM saja)",
		Handler:     deps.memoryCmd(),
	})
}

func (d *Deps) memoryCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if cc == nil || cc.Reply == nil {
			return &dispatch.UsageError{Message: "Balasan belum siap, coba lagi nanti."}
		}
		env := cc.Envelope
		chat := strings.TrimSpace(env.ChatJID)
		owner := strings.TrimSpace(env.SenderJID)
		// Group and foreign-scope access is denied even for an owner: facts are
		// the current user's own private memory only.
		if env.IsGroup || chat == "" || owner == "" || chat != owner || strings.HasSuffix(owner, "@g.us") {
			return &dispatch.UsageError{Message: "Memory pribadi cuma bisa diakses dari DM lu sendiri."}
		}
		if d == nil || d.DB == nil {
			return &dispatch.UsageError{Message: "Memory belum tersedia."}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		prefix := env.Prefix
		if prefix == "" {
			prefix = "."
		}
		args := strings.TrimSpace(env.RawArgs)
		fields := strings.Fields(args)
		switch {
		case args == "":
			return d.memoryList(ctx, cc, chat, owner, prefix)
		case strings.EqualFold(fields[0], "forget"):
			key := strings.TrimSpace(args[len(fields[0]):])
			if key == "" {
				return &dispatch.UsageError{Message: fmt.Sprintf("Pakai `%smemory forget <key>`.", prefix)}
			}
			return d.memoryForget(ctx, cc, chat, owner, key)
		case strings.EqualFold(fields[0], "forget-all"):
			if len(fields) != 2 || !strings.EqualFold(fields[1], "confirm") {
				return &dispatch.UsageError{Message: fmt.Sprintf(
					"Hapus semua fakta: `%smemory forget-all confirm` (tanpa kata confirm tidak ada yang dihapus).", prefix)}
			}
			return d.memoryForgetAll(ctx, cc, chat, owner)
		default:
			return &dispatch.UsageError{Message: fmt.Sprintf(
				"Pakai `%smemory`, `%smemory forget <key>`, atau `%smemory forget-all confirm`.", prefix, prefix, prefix)}
		}
	}
}

func (d *Deps) memoryList(ctx context.Context, cc *dispatch.CommandContext, chat, owner, prefix string) error {
	facts, err := d.DB.ListUserFacts(ctx, chat, owner)
	if err != nil {
		return fmt.Errorf("memory list: %w", err)
	}
	if len(facts) == 0 {
		return memoryReply(ctx, cc, "Belum ada fakta pribadi yang tersimpan.")
	}
	sort.Slice(facts, func(i, j int) bool { return facts[i].Key < facts[j].Key })
	var b strings.Builder
	b.WriteString("Fakta pribadi yang lu simpan (hanya untuk chat ini):\n")
	for _, fact := range facts {
		key := memorySafeField(fact.Key, store.MaxUserFactKeyRunes)
		value := memorySafeField(fact.Value, store.MaxUserFactValueRunes)
		if memoryFactSensitive(key, fact.Value) {
			value = "(disembunyikan)"
		}
		fmt.Fprintf(&b, "- %s: %s\n", key, value)
	}
	fmt.Fprintf(&b, "\nKetik `%smemory forget <key>` untuk hapus satu, atau `%smemory forget-all confirm` untuk hapus semua.", prefix, prefix)
	return memoryReply(ctx, cc, b.String())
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
		return &dispatch.UsageError{Message: "Tidak ada fakta dengan key itu."}
	}
	update, err := d.DB.UpsertUserFacts(ctx, chat, owner, []store.UserFact{{Key: match, Value: ""}})
	if err != nil {
		return fmt.Errorf("memory forget: %w", err)
	}
	if update.Removed == 0 {
		return &dispatch.UsageError{Message: "Tidak ada fakta dengan key itu."}
	}
	// Mutation confirmed before the reply: a later send failure must not replay
	// the delete.
	cc.MarkEffect()
	return memoryReply(ctx, cc, fmt.Sprintf("Fakta `%s` dihapus.", memorySafeField(match, store.MaxUserFactKeyRunes)))
}

func (d *Deps) memoryForgetAll(ctx context.Context, cc *dispatch.CommandContext, chat, owner string) error {
	removed, err := d.DB.ClearUserFacts(ctx, chat, owner)
	if err != nil {
		return fmt.Errorf("memory forget-all: %w", err)
	}
	if removed == 0 {
		return &dispatch.UsageError{Message: "Tidak ada fakta yang tersimpan."}
	}
	cc.MarkEffect()
	return memoryReply(ctx, cc, fmt.Sprintf("%d fakta dihapus.", removed))
}

func memoryReply(ctx context.Context, cc *dispatch.CommandContext, text string) error {
	return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, text)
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
