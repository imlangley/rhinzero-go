// owner_cmds.go — owner credit/profile command family (v1
// helpers/Events/affinity.js setplan/addcredit/setaffinity/affinitylist/
// resetcredit + owner.js listuser/banned).
//
// Every route here is OwnerOnly and every one that reports per-user state is
// PrivateOnly: a group room never sees another user's balance, plan or ban.
// Mutations go through internal/store/owner_repo.go, which writes only its own
// columns inside one transaction — the caller is told a write failed instead
// of being shown a fake success.
//
// Deliberately NOT ported here (irreversible or guessing at unknown storage):
// .getdata/.deldata/.setdata non-audio surfaces, .clearsesi/.csesi session
// wipes, .update self-exec, .backup, .offline/.online and .addowner/.delowner
// (shared config, owned elsewhere). The owner audio subset lives in
// audio_data_cmds.go.
package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/mention"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// OwnerVerifier reports whether a sender JID is a configured owner. The type
// is dispatch.OwnerCheck's, so the boot shell passes
// credits.OwnerMatcher.IsOwner directly — no adapter closure, no second owner
// source of truth.
type OwnerVerifier = dispatch.OwnerCheck

// MaxTopupAmount bounds one manual credit adjustment. Anything larger is a
// typo (or an attempt to overflow), never a real top-up.
const MaxTopupAmount int64 = 1_000_000_000

// listPageSize is the fixed page size for .listuser.
const listPageSize = 20

// maxListOffset caps paging so a single command can never walk the whole DB.
const maxListOffset = 10_000

// listUserTextMaxRunes bounds one complete .listuser text reply. Above it the
// command reports the full list is too large instead of sending a cropped list.
const listUserTextMaxRunes = 30_000

// affinityTiers is the owner-facing tier ladder in rank order (v1
// AFFINITY_TIERS keys). soulbound is listed last: it is grantable only to a
// verified owner.
var affinityTiers = []struct {
	Key   string
	Label string
}{
	{string(credits.TierStranger), "Stranger"},
	{string(credits.TierAcquaintance), "Acquaintance"},
	{string(credits.TierHomie), "Homie"},
	{string(credits.TierConfidant), "Confidant"},
	{string(credits.TierInseparable), "Inseparable"},
	{string(credits.TierSoulbound), "Soulbound"},
}

func tierLabel(key string) string {
	for _, t := range affinityTiers {
		if t.Key == key {
			return t.Label
		}
	}
	return key
}

// ── target resolution ──────────────────────────────────────────────────────

// errTargetMissing means the command carried no resolvable target. Owner
// mutations never fall back to the sender: v1 shows a tutorial instead, so a
// typo can never silently rewrite the owner's own plan or balance.
var errTargetMissing = errors.New("owner: target missing")

// errTargetOpaqueLID means the only candidate target is an @lid identity. A
// LID carries no phone number, and deriving one from its digits is an invalid
// assumption — the command refuses rather than writing to a guessed key.
var errTargetOpaqueLID = errors.New("owner: target is an opaque LID")

// ownerTarget is one resolved command target.
type ownerTarget struct {
	JID    string
	Source string // "mention" | "quoted" | "phone"
}

// resolveOwnerTarget picks the command target in v1 priority order: an
// explicit mentioned JID, then the quoted participant's phone form, then a
// phone number typed in the args. Nothing else — no self fallback, no
// amount-as-phone, no LID digit derivation.
func resolveOwnerTarget(env ingest.Envelope) (ownerTarget, error) {
	if jid := firstPhoneMention(env.MentionedJIDs); jid != "" {
		return ownerTarget{JID: jid, Source: "mention"}, nil
	}
	if jid := quotedPhoneTarget(env); jid != "" {
		return ownerTarget{JID: jid, Source: "quoted"}, nil
	}
	if jid := phoneArgTarget(env.Args); jid != "" {
		return ownerTarget{JID: jid, Source: "phone"}, nil
	}
	// A quote or mention that resolved to nothing phone-shaped is still an
	// attempt to address someone: report the LID rather than "missing".
	if looksOpaqueLID(env) {
		return ownerTarget{}, errTargetOpaqueLID
	}
	return ownerTarget{}, errTargetMissing
}

// firstPhoneMention returns the first mentioned JID that is a real phone
// address. Mentioned @lid entries are skipped (opaque, no PN derivation).
func firstPhoneMention(mentions []string) string {
	for _, m := range mentions {
		if jid := phoneJID(m); jid != "" {
			return jid
		}
	}
	return ""
}

// quotedPhoneTarget resolves the quoted participant. QuotedParticipantAlt is
// only trusted when it is a phone JID: ingest sets it from the same stanza's
// sender forms, so it is a legitimate source pair rather than a guess.
func quotedPhoneTarget(env ingest.Envelope) string {
	if env.QuotedParticipantAlt != "" {
		if jid := phoneJID(env.QuotedParticipantAlt); jid != "" {
			return jid
		}
	}
	if env.Quoted != nil {
		return phoneJID(env.Quoted.Participant)
	}
	return ""
}

// phoneArgTarget finds a phone number typed in the args (space- or '|'-joined
// with the value). The 10-digit floor plus the 62/0 prefix rule is what keeps
// a credit amount ("100") from ever being read as a phone number.
func phoneArgTarget(args []string) string {
	for _, arg := range expandPipeArgs(args) {
		if jid := phoneJID(arg); jid != "" {
			return jid
		}
	}
	return ""
}

// phoneJID normalizes one raw value to a canonical phone JID, or "" when it is
// not a phone address. @lid, @g.us and other servers are rejected outright.
// Formatting (spaces, dashes, a single leading '+') is accepted, but the
// remaining characters must be digits or the recognized separators: a value
// with stray letters/symbols is rejected rather than having them stripped into
// a different number.
func phoneJID(raw string) string {
	value := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
	if value == "" {
		return ""
	}
	if at := strings.Index(value, "@"); at >= 0 {
		if value[at+1:] != "s.whatsapp.net" {
			return "" // @lid / @g.us / bridge: never a phone target
		}
		value = value[:at]
	}
	if colon := strings.Index(value, ":"); colon >= 0 {
		value = value[:colon] // strip the companion device suffix
	}
	digits := phoneDigits(value)
	if digits == "" {
		return ""
	}
	if strings.HasPrefix(digits, "0") {
		digits = "62" + digits[1:]
	}
	if !strings.HasPrefix(digits, "62") || len(digits) < 10 {
		return ""
	}
	return digits + "@s.whatsapp.net"
}

// phoneDigits extracts the phone digits of a raw token, allowing only a single
// leading '+', digits, and space/dash/dot separators. Any other character
// makes the token not-a-phone (returns ""), so nothing is silently reshaped.
func phoneDigits(value string) string {
	if value == "" {
		return ""
	}
	if value[0] == '+' {
		value = value[1:]
	}
	var b strings.Builder
	b.Grow(len(value))
	for _, r := range value {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == ' ' || r == '-' || r == '.' || r == '\t':
			// recognized formatting separator
		default:
			return ""
		}
	}
	return b.String()
}

// digitsOnly strips every non-digit rune (device suffix included).
func digitsOnly(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// looksOpaqueLID reports whether the frame addressed someone we could not turn
// into a phone JID, i.e. a LID-only mention or quote.
func looksOpaqueLID(env ingest.Envelope) bool {
	for _, m := range env.MentionedJIDs {
		if strings.HasSuffix(m, "@lid") {
			return true
		}
	}
	if env.Quoted != nil && strings.HasSuffix(env.Quoted.Participant, "@lid") {
		return true
	}
	return false
}

// ── arg helpers ────────────────────────────────────────────────────────────

// expandPipeArgs splits each token on the v1 '|' delimiter (owner.js ban form
// "user|1d") and drops empties, so a pipe-joined target+value behaves exactly
// like two space-separated tokens. '|' is not a valid value character for any
// owner command, so this never reshapes a legitimate argument.
func expandPipeArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for _, arg := range args {
		for _, part := range strings.Split(arg, "|") {
			if p := strings.TrimSpace(part); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

// argsWithoutTarget drops the tokens that spell the resolved target (mention
// token, phone forms, bare user part) so the remaining args are the command's
// real values — the v1 parseArgsWithoutTarget contract.
func argsWithoutTarget(env ingest.Envelope, targetJID string) []string {
	user := strings.SplitN(targetJID, "@", 2)[0]
	zeroForm := ""
	if strings.HasPrefix(user, "62") {
		zeroForm = "0" + user[2:]
	}
	args := expandPipeArgs(env.Args)
	out := make([]string, 0, len(args))
	for _, arg := range args {
		if strings.HasPrefix(arg, "@") {
			continue // mention token
		}
		digits := digitsOnly(arg)
		if digits != "" && (digits == user || digits == zeroForm) {
			continue // the target, typed as a number
		}
		out = append(out, arg)
	}
	return out
}

// numericArg returns the first all-digit token, parsed as int64.
func numericArg(args []string) (int64, bool) {
	for _, arg := range args {
		if !ingest.AllDigits(arg) {
			continue
		}
		n, err := strconv.ParseInt(arg, 10, 64)
		if err != nil {
			return 0, false // overflow / malformed: never silently clamp
		}
		return n, true
	}
	return 0, false
}

// lastArg returns the last non-empty arg lowercased.
func lastArg(args []string) string {
	for i := len(args) - 1; i >= 0; i-- {
		if v := strings.TrimSpace(args[i]); v != "" {
			return strings.ToLower(v)
		}
	}
	return ""
}

// ── usage tutorials (v1 formatCreditTargetTutorial) ────────────────────────

// ownerTargetUsage is the truthful per-command usage text shown when the
// target (or a required value) is missing. Unknown commands get no borrowed
// example value (v1 formatCreditTargetTutorial).
func ownerTargetUsage(cmd string, prefixes ...string) string {
	prefix := "."
	if len(prefixes) > 0 {
		prefix = menuPrefix(prefixes[0])
	}
	var value, note string
	switch cmd {
	case "setplan":
		value, note = "pro", "Pilihan paket: "+planKeyList()
	case "addcredit":
		value, note = "100", "Jumlah kredit harus angka lebih dari 0."
	case "setaffinity":
		value, note = "homie", "Pilihan tingkat: "+tierKeyList()
	case "resetcredit":
		note = "Cukup pilih penggunanya."
	case "listuser":
		return usageText("Lihat daftar pengguna atau pilih filter.", []string{prefix + "listuser", prefix + "listuser afk", prefix + "listuser banned"}, nil)
	case "banned":
		value, note = "1d", "Durasi wajib diisi, misalnya 30m, 12h, atau 7d."
	case "unbanned":
		note = "Cukup pilih penggunanya."
	}
	suffix := ""
	if value != "" {
		suffix = " " + value
	}
	lines := []string{
		"tag, balas pesannya, atau isi nomornya dulu ya.",
		"",
		uiBold("Cara Pakai"),
		"- " + uiCommand(prefix+cmd+" @pengguna"+suffix),
		"- " + uiCommand(prefix+cmd+suffix) + " (balas pesannya)",
		"- " + uiCommand(prefix+cmd+" 628xxxxxxxxxx"+suffix),
		"- " + uiCommand(prefix+cmd+" 08xxxxxxxxxx"+suffix),
	}
	if note != "" {
		lines = append(lines, "", uiNote(note))
	}
	return strings.Join(lines, "\n")
}

// planKeyList lists assignable plans (owner is never assignable).
func planKeyList() string {
	keys := make([]string, 0, len(credits.Plans))
	for key := range credits.Plans {
		if key == "owner" {
			continue
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}

// tierKeyList lists the assignable affinity tiers.
func tierKeyList() string {
	keys := make([]string, 0, len(affinityTiers))
	for _, t := range affinityTiers {
		keys = append(keys, t.Key)
	}
	return strings.Join(keys, ", ")
}

// ── reply helpers ──────────────────────────────────────────────────────────

// replyText sends one plain-text reply (v1 cht.reply parity, no new UI).
func replyText(ctx context.Context, cc *dispatch.CommandContext, text string) error {
	return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, text)
}

// displayNumber is the bare user part of a JID (v1 displayNumber).
func displayNumber(jid string) string { return strings.SplitN(jid, "@", 2)[0] }

// targetFailureText maps a resolution failure onto the honest reply.
func targetFailureText(cmd string, err error, prefixes ...string) string {
	prefix := "."
	if len(prefixes) > 0 {
		prefix = menuPrefix(prefixes[0])
	}
	if errors.Is(err, errTargetOpaqueLID) {
		return "target-nya cuma kebaca sebagai LID (tanpa nomor HP), jadi ga bisa dipakai buat perintah ini.\n" +
			"tag/reply user dari nomor HP-nya, atau tulis nomornya langsung.\n\n" + ownerTargetUsage(cmd, prefix)
	}
	return ownerTargetUsage(cmd, prefix)
}

// ── registration ───────────────────────────────────────────────────────────

// RegisterOwnerCommands registers the owner credit/profile family. isOwnerJID
// guards the soulbound tier; pass nil and soulbound assignment is refused for
// every target (fail closed, never a guessed owner).
//
// Registration is a separate seam on purpose: the boot shell calls it from
// RegisterAll after the owner matcher exists.
func RegisterOwnerCommands(reg *dispatch.Registry, deps *Deps, isOwnerJID OwnerVerifier) error {
	if deps == nil || deps.DB == nil {
		return errors.New("commands: owner commands need a store")
	}
	specs := []dispatch.RouteSpec{
		{Name: "setplan", Aliases: []string{"userplan"}, Category: "owner", OwnerOnly: true,
			Description: "Atur paket pengguna", Handler: deps.setPlanCmd()},
		{Name: "addcredit", Aliases: []string{"topupcredit"}, Category: "owner", OwnerOnly: true,
			Description: "Tambah kredit pengguna", Handler: deps.addCreditCmd()},
		{Name: "setaffinity", Aliases: []string{"setaff"}, Category: "owner", OwnerOnly: true,
			Description: "Atur tingkat affinity pengguna", Handler: deps.setAffinityCmd(isOwnerJID)},
		{Name: "affinitylist", Aliases: []string{"afflist"}, Category: "owner", OwnerOnly: true,
			PrivateOnly: true, Description: "Daftar pengguna per tingkat affinity",
			Handler: deps.affinityListCmd()},
		{Name: "resetcredit", Aliases: []string{"resetlimit", "resetrate"}, Category: "owner", OwnerOnly: true,
			Description: "Pulihkan jatah harian pengguna", Handler: deps.resetCreditCmd()},
		{Name: "listuser", Category: "owner", OwnerOnly: true, PrivateOnly: true,
			Description: "Daftar pengguna bot", Handler: deps.listUserCmd()},
		{Name: "banned", Category: "owner", OwnerOnly: true,
			Description: "Blokir pengguna sementara", Handler: deps.banCmd(true)},
		{Name: "unbanned", Category: "owner", OwnerOnly: true,
			Description: "Buka blokir pengguna", Handler: deps.banCmd(false)},
	}
	for _, s := range specs {
		if err := reg.Register(s); err != nil {
			return err
		}
	}
	return nil
}

// ── .setplan / .userplan ───────────────────────────────────────────────────

func (d *Deps) setPlanCmd() dispatch.HandlerFunc {
	const cmd = "setplan"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		target, err := resolveOwnerTarget(cc.Envelope)
		if err != nil {
			return replyText(ctx, cc, targetFailureText(cmd, err, menuPrefix(cc.Envelope.Prefix)))
		}
		plan := lastArg(argsWithoutTarget(cc.Envelope, target.JID))
		if plan == "" {
			return replyText(ctx, cc, ownerTargetUsage(cmd, menuPrefix(cc.Envelope.Prefix)))
		}
		if plan == "owner" {
			// The owner plan is the unlimited sentinel, not a sellable tier:
			// assigning it would hand out unlimited credit for free.
			return replyText(ctx, cc, "paket owner ga bisa diatur lewat perintah ini. pilihan: "+planKeyList())
		}
		info, ok := credits.CurrentPlans()[plan]
		if !ok {
			return replyText(ctx, cc, "paket itu ga ada nih. pilihan: "+planKeyList())
		}
		if err := d.DB.SetPlan(ctx, target.JID, plan); err != nil {
			return fmt.Errorf("setplan: %w", err)
		}
		cc.MarkEffect()
		return replyText(ctx, cc, uiCard("Paket Diperbarui", uiFact("Pengguna", displayNumber(target.JID)), uiFact("Paket", info.Name), uiFact("Kredit per 12 jam", uiMetric(fmt.Sprint(info.CreditLimit))), uiFact("Harga", planPriceLabel(info))))
	}
}

// planPriceLabel renders the plan price or "gratis".
func planPriceLabel(p credits.Plan) string {
	if p.Price <= 0 {
		return "gratis"
	}
	return "Rp" + uiMetric(fmt.Sprint(p.Price)) + "/bulan"
}

// ── .addcredit / .topupcredit ──────────────────────────────────────────────

func (d *Deps) addCreditCmd() dispatch.HandlerFunc {
	const cmd = "addcredit"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		target, err := resolveOwnerTarget(cc.Envelope)
		if err != nil {
			return replyText(ctx, cc, targetFailureText(cmd, err, menuPrefix(cc.Envelope.Prefix)))
		}
		amount, ok := numericArg(argsWithoutTarget(cc.Envelope, target.JID))
		if !ok || amount <= 0 {
			return replyText(ctx, cc, ownerTargetUsage(cmd, menuPrefix(cc.Envelope.Prefix)))
		}
		if amount > MaxTopupAmount {
			return replyText(ctx, cc, fmt.Sprintf("jumlah kegedean, maksimal %d credit per sekali tambah.", MaxTopupAmount))
		}
		balance, err := d.DB.AddTopupCredit(ctx, target.JID, amount, "manual_topup")
		if err != nil {
			if errors.Is(err, store.ErrCreditOverflow) {
				return replyText(ctx, cc, "saldo user udah mentok batas maksimum, topup dibatalin (ga ada yang ditulis).")
			}
			return fmt.Errorf("addcredit: %w", err)
		}
		// The top-up is durable: a failed receipt below must not replay this
		// frame into a second credit write.
		cc.MarkEffect()
		return replyText(ctx, cc, uiCard("Isi Ulang Berhasil", uiFact("Pengguna", displayNumber(target.JID)), uiFact("Kredit permanen", "+"+uiMetric(fmt.Sprint(amount))), uiFact("Total isi ulang", uiMetric(fmt.Sprint(balance)))))
	}
}

// ── .setaffinity / .setaff ─────────────────────────────────────────────────

func (d *Deps) setAffinityCmd(isOwnerJID OwnerVerifier) dispatch.HandlerFunc {
	const cmd = "setaffinity"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		target, err := resolveOwnerTarget(cc.Envelope)
		if err != nil {
			return replyText(ctx, cc, targetFailureText(cmd, err, menuPrefix(cc.Envelope.Prefix)))
		}
		tier := lastArg(argsWithoutTarget(cc.Envelope, target.JID))
		if tier == "" || !isKnownTier(tier) {
			return replyText(ctx, cc, "tingkat itu ga ada nih. pilih salah satu: "+tierKeyList())
		}
		if tier == string(credits.TierSoulbound) {
			// Soulbound is the owner tier: it exists only for a verified owner
			// and can never be reached by XP or granted by override to anyone
			// else. The target is a phone JID here, so no LID is available to
			// match on.
			if isOwnerJID == nil || !isOwnerJID(target.JID, "") {
				return replyText(ctx, cc,
					"soulbound cuma buat owner yang terverifikasi, jadi ga bisa dikasih ke orang ini.")
			}
		}
		if err := d.DB.SetAffinityOverride(ctx, target.JID, tier); err != nil {
			return fmt.Errorf("setaffinity: %w", err)
		}
		cc.MarkEffect()
		return replyText(ctx, cc, uiCard("Kedekatan Diperbarui", uiFact("Pengguna", displayNumber(target.JID)), uiFact("Tingkat", tierLabel(tier))))
	}
}

// isKnownTier reports whether key is one of the ladder tiers.
func isKnownTier(key string) bool {
	for _, t := range affinityTiers {
		if t.Key == key {
			return true
		}
	}
	return false
}

// ── .affinitylist / .afflist ───────────────────────────────────────────────

func (d *Deps) affinityListCmd() dispatch.HandlerFunc {
	const perTierLimit = 25
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		var b strings.Builder
		b.WriteString(uiBold("Daftar Kedekatan") + "\n")
		total := 0
		for _, t := range affinityTiers {
			users, err := d.DB.ListProfilesByAffinity(ctx, t.Key, perTierLimit)
			if err != nil {
				return fmt.Errorf("affinitylist: %w", err)
			}
			if len(users) == 0 {
				continue
			}
			total += len(users)
			fmt.Fprintf(&b, "\n*%s* (%d)\n", t.Label, len(users))
			for _, u := range users {
				ident, err := d.listUserIdentity(ctx, u)
				if err != nil {
					return fmt.Errorf("affinitylist: %w", err)
				}
				fmt.Fprintf(&b, "- %s\n", ident)
			}
			if len(users) == perTierLimit {
				b.WriteString(uiNote(fmt.Sprintf("Hanya %d pengguna pertama yang ditampilkan.", perTierLimit)) + "\n")
			}
		}
		if total == 0 {
			return replyText(ctx, cc, "belum ada pengguna yang tingkat kedekatannya diatur manual.")
		}
		return replyText(ctx, cc, b.String())
	}
}

// ── .resetcredit / .resetlimit / .resetrate ────────────────────────────────

func (d *Deps) resetCreditCmd() dispatch.HandlerFunc {
	const cmd = "resetcredit"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		target, err := resolveOwnerTarget(cc.Envelope)
		if err != nil {
			return replyText(ctx, cc, targetFailureText(cmd, err, menuPrefix(cc.Envelope.Prefix)))
		}
		if err := d.DB.ResetDailyWindow(ctx, target.JID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return replyText(ctx, cc, "orang ini belum tercatat, jadi ga ada jatah yang bisa direset.")
			}
			return fmt.Errorf("resetcredit: %w", err)
		}
		if _, err := d.DB.DeleteRateLimits(ctx, credits.CanonicalUserJID(target.JID)); err != nil {
			return fmt.Errorf("resetcredit rate limits: %w", err)
		}
		return replyText(ctx, cc, fmt.Sprintf(
			"jatah harian dan batas pemakaian %s udah gua reset. saldo isi ulangnya ga berubah.",
			displayNumber(target.JID)))
	}
}

// ── .listuser ──────────────────────────────────────────────────────────────

// listUserMode reads the v1 substring mode (owner.js:2190-2197). "all" is the
// complete Go listing. Premium is recognized only to report that no Go state
// proves v1's time-boxed premium grant; it is never synthesized from a plan.
func listUserMode(args []string) (string, bool) {
	if len(args) == 0 {
		return "all", true
	}
	raw := strings.ToLower(strings.Join(args, " "))
	for _, mode := range []string{"afk", "premium", "banned"} {
		if strings.Contains(raw, mode) {
			return mode, true
		}
	}
	for _, arg := range args {
		if strings.EqualFold(strings.TrimSpace(arg), "all") {
			return "all", true
		}
	}
	return "", false
}

func (d *Deps) listUserCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		args := cc.Envelope.Args
		// Old shortcuts still work, but never select a partial roster.
		if len(args) == 1 && ingest.AllDigits(args[0]) {
			n, err := strconv.Atoi(args[0])
			if err != nil || n < 1 || n > maxListOffset/listPageSize+1 {
				return replyText(ctx, cc, ownerTargetUsage("listuser", cc.Envelope.Prefix))
			}
			return d.listUserComplete(ctx, cc)
		}
		mode, known := listUserMode(args)
		if !known {
			return replyText(ctx, cc, ownerTargetUsage("listuser", cc.Envelope.Prefix))
		}
		if mode != "all" {
			return d.listUserByMode(ctx, cc, mode)
		}
		return d.listUserComplete(ctx, cc)
	}
}

// listUserIdentity renders one owner-only profile identity. A phone keeps its
// full verified number (the explicit .listuser exception; never masked). A LID
// stays opaque: use a stored PN mapping when available, else a trustworthy
// persisted name, and always the full raw LID JID so distinct unresolved LIDs
// remain traceable. No network lookup and no PN derived from LID digits.
func (d *Deps) listUserIdentity(ctx context.Context, u store.Profile) (string, error) {
	jid := mention.Canonical(u.JID)
	switch {
	case strings.HasSuffix(jid, "@s.whatsapp.net"):
		return strings.SplitN(jid, "@", 2)[0], nil
	case strings.HasSuffix(jid, "@lid"):
		phone := ""
		if pn := phoneJID(u.LID); pn != "" {
			phone = displayNumber(pn)
		}
		if phone == "" && d != nil && d.DB != nil {
			var mapped string
			// Stored v1 PN/LID mapping; missing or ambiguous rows never resolve.
			err := d.DB.QueryRowContext(ctx,
				`SELECT CASE WHEN COUNT(DISTINCT jid) = 1 THEN MIN(jid) ELSE '' END
				 FROM user_profiles WHERE lid = ?`, jid).Scan(&mapped)
			if err != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return "", ctxErr
				}
				return "", fmt.Errorf("listuser lid mapping: %w", err)
			}
			if pn := phoneJID(mapped); pn != "" {
				phone = displayNumber(pn)
			}
		}
		if phone != "" {
			return phone + " · ID WhatsApp (LID): " + uiCommand(jid), nil
		}
		if name := d.listUserPersistedName(ctx, jid, u.PushName); name != "" {
			return name + " · ID WhatsApp (LID): " + uiCommand(jid), nil
		}
		return "ID WhatsApp (LID): " + uiCommand(jid), nil
	default:
		raw := strings.TrimSpace(u.JID)
		if raw == "" {
			raw = strings.TrimSpace(u.LID)
		}
		if raw == "" {
			return "-", nil
		}
		return "ID WhatsApp: " + uiCommand(raw), nil
	}
}

func (d *Deps) listUserPersistedName(ctx context.Context, jid, raw string) string {
	if name := ownerSafeListName(jid, raw); name != "" {
		return name
	}
	if d != nil {
		if src, ok := d.Media.(localNameSource); ok {
			return ownerSafeListName(jid, src.LocalDisplayName(ctx, jid))
		}
	}
	return ""
}

func ownerSafeListName(jid, raw string) string {
	neutral := mention.Label(jid, "")
	name := mention.Label(jid, raw)
	if name == neutral {
		return ""
	}
	return name
}

func (d *Deps) listUserEntry(ctx context.Context, index int, u store.Profile) (string, error) {
	ident, err := d.listUserIdentity(ctx, u)
	if err != nil {
		return "", err
	}
	head := fmt.Sprintf("%d. %s", index, ident)
	if u.Banned {
		head += " · Diblokir"
	}
	plan := u.Plan
	if info, ok := credits.CurrentPlans()[plan]; ok {
		plan = info.Name
	}
	return head + "\n" + uiFact("Paket", plan) + " · " + uiFact("Isi ulang", uiMetric(fmt.Sprint(u.Credits))) + " · " + uiFact("XP", uiMetric(fmt.Sprint(u.XP))), nil
}

func listUserTooLargeText(total int64, prefix string) string {
	return fmt.Sprintf("daftar %s pengguna belum muat dalam satu pesan. coba saring dengan %s atau %s ya.", uiMetric(fmt.Sprint(total)), uiCommand(prefix+"listuser afk"), uiCommand(prefix+"listuser banned"))
}

// listUserComplete renders the full owner listing in one message when it fits
// the safe text bound, otherwise reports the list too large instead of
// silently cropping it.
func (d *Deps) listUserComplete(ctx context.Context, cc *dispatch.CommandContext) error {
	total, err := d.DB.CountProfiles(ctx)
	if err != nil {
		return fmt.Errorf("listuser count: %w", err)
	}
	if total == 0 {
		return replyText(ctx, cc, "belum ada pengguna yang tercatat.")
	}
	maxPage := maxListOffset/listPageSize + 1
	if total > int64(maxPage*listPageSize) || total > rhinapiPickMaxChoices {
		return replyText(ctx, cc, listUserTooLargeText(total, menuPrefix(cc.Envelope.Prefix)))
	}
	var records []RhinAPIChoice
	lines := []string{uiBold("Daftar Pengguna"), uiFact("Total", fmt.Sprintf("%d pengguna", total))}
	used := utf8.RuneCountInString(lines[0]) + 1 + utf8.RuneCountInString(lines[1])
	for page := 1; page <= maxPage; page++ {
		users, err := d.DB.ListProfilesPage(ctx, listPageSize, (page-1)*listPageSize)
		if err != nil {
			return fmt.Errorf("listuser: %w", err)
		}
		for i, u := range users {
			entry, err := d.listUserEntry(ctx, (page-1)*listPageSize+i+1, u)
			if err != nil {
				return err
			}
			need := utf8.RuneCountInString(entry) + 1
			if used+need > listUserTextMaxRunes {
				return replyText(ctx, cc, listUserTooLargeText(total, menuPrefix(cc.Envelope.Prefix)))
			}
			lines = append(lines, entry)
			head, facts, _ := strings.Cut(entry, "\n")
			_, ident, _ := strings.Cut(head, ". ")
			records = append(records, RhinAPIChoice{
				Title:       ident,
				Description: strings.ReplaceAll(facts, "*", ""),
				Detail:      &RhinAPIDetail{Body: uiCard(ident, strings.Split(facts, " · ")...)},
			})
			used += need
		}
		if len(users) < listPageSize {
			break
		}
	}
	return d.replyRecords(ctx, cc, "Daftar Pengguna", "Pengguna", records, strings.Join(lines, "\n"))
}

// profileBanDeadline reads one epoch-ms ban deadline from a profile's preserved
// extra_json (v2 "bannedUntil", legacy numeric "banned"). Corrupt or missing
// values are not treated as proof of an active ban.
func profileBanDeadline(raw string) (int64, bool) {
	var all map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &all); err != nil {
		return 0, false
	}
	for _, key := range []string{"bannedUntil", "banned"} {
		value, ok := all[key]
		if !ok {
			continue
		}
		var n int64
		if err := json.Unmarshal(value, &n); err == nil {
			return n, true
		}
		return 0, false
	}
	return 0, false
}

// listUserByMode applies the v1 mode filters over the same bounded profile
// pages the paged listing uses. AFK comes from group_afk and banned from the
// profile flag/deadline. Premium has no Go state or writer, so that branch is
// stopped with evidence instead of inventing a dataset.
func (d *Deps) listUserByMode(ctx context.Context, cc *dispatch.CommandContext, mode string) error {
	if mode == "premium" {
		prefix := menuPrefix(cc.Envelope.Prefix)
		return replyText(ctx, cc, "daftar pengguna premium belum bisa dipakai nih, datanya belum ada di bot ini. coba "+uiCommand(prefix+"listuser")+" buat daftar biasa ya.")
	}
	now := time.Now().UnixMilli()
	var b strings.Builder
	modeLabel := mode
	switch mode {
	case "afk":
		modeLabel = "AFK"
	case "banned":
		modeLabel = "Diblokir"
	}
	var records []RhinAPIChoice
	title := "Daftar Pengguna " + modeLabel
	total, err := d.DB.CountProfiles(ctx)
	if err != nil {
		return fmt.Errorf("listuser count: %w", err)
	}
	if total > int64(maxListOffset+listPageSize) {
		return replyText(ctx, cc, "penggunanya udah kebanyakan buat gua saring sekaligus. cek satu orang aja pakai "+uiCommand(menuPrefix(cc.Envelope.Prefix)+"profile <nomor>")+" ya.")
	}
	fmt.Fprintf(&b, "%s\n\n", uiBold(title))
	count := 0
	for page := 1; page <= maxListOffset/listPageSize+1; page++ {
		users, err := d.DB.ListProfilesPage(ctx, listPageSize, (page-1)*listPageSize)
		if err != nil {
			return fmt.Errorf("listuser %s: %w", mode, err)
		}
		for _, u := range users {
			var detail string
			switch mode {
			case "afk":
				entry, ok, err := d.DB.GetAFK(ctx, u.JID)
				if err != nil {
					return fmt.Errorf("listuser afk: %w", err)
				}
				if !ok {
					continue
				}
				elapsed := now - entry.SinceAt
				if elapsed < 0 {
					elapsed = 0
				}
				detail = fmt.Sprintf("*Lama AFK*: %s\n*Alasan*: %s\n\n",
					formatDuration(time.Duration(elapsed)*time.Millisecond), entry.Reason)
			case "banned":
				if !u.Banned {
					continue
				}
				until, ok := profileBanDeadline(u.ExtraJSON)
				if ok && until <= now {
					continue
				}
				if ok {
					detail = fmt.Sprintf("*Diblokir hingga*: %s\n*Sisa waktu*: %s\n\n",
						formatPersonalTime(until),
						formatDuration(time.Duration(until-now)*time.Millisecond))
				} else {
					detail = "*Batas blokir*: Belum diketahui\n\n"
				}
			}
			count++
			ident, err := d.listUserIdentity(ctx, u)
			if err != nil {
				return fmt.Errorf("listuser %s: %w", mode, err)
			}
			fmt.Fprintf(&b, "%d. %s\n%s", count, ident, detail)
			if count > rhinapiPickMaxChoices || b.Len() > listUserTextMaxRunes {
				return replyText(ctx, cc, "pengguna "+modeLabel+" lebih dari "+uiMetric(fmt.Sprint(count-1))+", jadi ga muat ditampilin sekaligus. cek satu orang aja pakai "+uiCommand(menuPrefix(cc.Envelope.Prefix)+"profile <nomor>")+" ya.")
			}
			records = append(records, RhinAPIChoice{
				Title:       ident,
				Description: strings.ReplaceAll(strings.TrimSpace(detail), "*", ""),
				Detail:      &RhinAPIDetail{Body: uiCard(ident, strings.TrimSpace(detail))},
			})
		}
		if len(users) < listPageSize {
			break
		}
	}
	if count == 0 {
		return replyText(ctx, cc, fmt.Sprintf("belum ada pengguna yang %s.", map[string]string{"afk": "lagi AFK", "banned": "diblokir"}[mode]))
	}
	fmt.Fprintf(&b, "%s", uiFact("Total", fmt.Sprintf("%d pengguna", count)))
	return d.replyRecords(ctx, cc, title, "Pengguna", records, b.String())
}

// ── .banned / .unbanned ────────────────────────────────────────────────────

func (d *Deps) banCmd(ban bool) dispatch.HandlerFunc {
	cmd := "unbanned"
	if ban {
		cmd = "banned"
	}
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		target, err := resolveOwnerTarget(cc.Envelope)
		if err != nil {
			return replyText(ctx, cc, targetFailureText(cmd, err, menuPrefix(cc.Envelope.Prefix)))
		}
		if !ban {
			if err := d.DB.ClearBanned(ctx, target.JID); err != nil {
				if errors.Is(err, store.ErrNotFound) {
					return replyText(ctx, cc, "orang ini belum tercatat, jadi ga ada blokir yang bisa dicabut.")
				}
				return fmt.Errorf("unbanned: %w", err)
			}
			// The lift is durable: a replay after a failed receipt would report
			// "no ban" and contradict what already happened.
			cc.MarkEffect()
			return replyText(ctx, cc, fmt.Sprintf("blokir %s udah gua cabut ya.", displayNumber(target.JID)))
		}

		dur, ok := parseBanDuration(argsWithoutTarget(cc.Envelope, target.JID))
		if !ok || dur <= 0 {
			return replyText(ctx, cc, ownerTargetUsage(cmd, menuPrefix(cc.Envelope.Prefix)))
		}
		// v1 owner.js:1501 extends from an active ban's deadline
		// (max(activeUntil, now) + duration); the store does the read+write in
		// one transaction so a concurrent extension is never lost.
		untilMS, err := d.DB.ExtendBan(ctx, target.JID, dur, 0)
		if err != nil {
			return fmt.Errorf("banned: %w", err)
		}
		// The extension is durable: a failed receipt below must not replay this
		// frame into a second extension.
		cc.MarkEffect()
		return replyText(ctx, cc, fmt.Sprintf(
			"%s diblokir selama %s.\n*Hingga*: %s",
			displayNumber(target.JID), formatDuration(dur),
			formatPersonalTime(untilMS)))
	}
}

// parseBanDuration parses one or more "<n><unit>" segments left after the
// target is stripped, matching v1 parseTimeString's shape: segments may be
// space- or concatenation-separated ("1d 2h", "1d2h", "30m"). Any character
// outside digits/units fails the command, and both each segment's product and
// the running sum are overflow-checked, so a hostile duration can never wrap
// into a tiny or negative ban.
func parseBanDuration(args []string) (time.Duration, bool) {
	total := time.Duration(0)
	found := false
	joined := strings.ToLower(strings.Join(args, " "))
	i := 0
	for i < len(joined) {
		for i < len(joined) && (joined[i] == ' ' || joined[i] == '\t') {
			i++
		}
		if i >= len(joined) {
			break
		}
		start := i
		for i < len(joined) && joined[i] >= '0' && joined[i] <= '9' {
			i++
		}
		if i == start {
			return 0, false // a non-digit where a number is required
		}
		val, err := strconv.ParseInt(joined[start:i], 10, 64)
		if err != nil || val <= 0 {
			return 0, false
		}
		for i < len(joined) && (joined[i] == ' ' || joined[i] == '\t') {
			i++
		}
		if i >= len(joined) {
			return 0, false // number with no unit
		}
		unitDur, ok := durationUnit(joined[i])
		if !ok {
			return 0, false
		}
		i++
		if val > int64((1<<63-1)/unitDur) {
			return 0, false // segment product would overflow
		}
		seg := time.Duration(val) * unitDur
		if total > time.Duration(1<<63-1)-seg {
			return 0, false // running sum would overflow
		}
		total += seg
		found = true
	}
	if !found || total <= 0 {
		return 0, false
	}
	return total, true
}

// durationUnit maps one unit letter to its duration (v1 parseTimeString unit
// subset: s/m/h/d/w).
func durationUnit(u byte) (time.Duration, bool) {
	switch u {
	case 's':
		return time.Second, true
	case 'm':
		return time.Minute, true
	case 'h':
		return time.Hour, true
	case 'd':
		return 24 * time.Hour, true
	case 'w':
		return 7 * 24 * time.Hour, true
	}
	return 0, false
}
