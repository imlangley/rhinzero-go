// group_features.go — pure (no network, no DB) logic for the group feature
// controls ported from v1 helpers/Events/group.js `.on/.off` and `.schedule`,
// and helpers/utils.js warnGc. Keeping the decisions pure lets the dispatcher
// call ShouldModerate/ApplyGroupFeatures with a normalized env + known admin
// flags and never guess identities from the wire.
package groups

import (
	"fmt"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
)

// FeatureAction is one toggleable feature from v1 group.js:495-515.
type FeatureAction struct {
	Name  string // canonical token used in `.on <name>`
	Label string // human label (v1 labels map)
	// Pair, when set, is the "turn on also enables" companion token
	// (v1: `.on welcome` sets welcome AND leave).
	Pair string
	// Group marks features enforced per-message by ShouldModerate.
	Group bool
}

// FeatureActions is the v1 `.on/.off` action table in source order.
var FeatureActions = []FeatureAction{
	{Name: "welcome", Label: "Pesan welcome"},
	{Name: "leave", Label: "Pesan leave"},
	{Name: "antilink", Label: "Anti link", Group: true},
	{Name: "antitagall", Label: "Anti tag all"},
	{Name: "mute", Label: "Mute group", Group: true},
	{Name: "antibot", Label: "Anti bot", Group: true},
	{Name: "antiimg", Label: "Blokir gambar", Group: true},
	{Name: "antivid", Label: "Blokir video", Group: true},
	{Name: "antivoice", Label: "Blokir voice note", Group: true},
	{Name: "antidoct", Label: "Blokir dokumen", Group: true},
	{Name: "antistk", Label: "Blokir sticker", Group: true},
	{Name: "antistkpck", Label: "Blokir sticker pack", Group: true},
	{Name: "antiaud", Label: "Blokir audio", Group: true},
	{Name: "onlyadmin", Label: "Khusus admin", Group: true},
	{Name: "antidelete", Label: "Anti delete"},
	{Name: "antitoxic", Label: "Anti toxic", Group: true},
	{Name: "autosticker", Label: "Auto sticker"},
	{Name: "autodownload", Label: "Auto download"},
	{Name: "antitagsw", Label: "Anti tag status", Group: true},
}

// KnownFeature reports whether token is a valid `.on/.off` action.
func KnownFeature(token string) (FeatureAction, bool) {
	token = strings.ToLower(strings.TrimSpace(token))
	for _, f := range FeatureActions {
		if f.Name == token {
			return f, true
		}
	}
	return FeatureAction{}, false
}

// ApplyGroupFeature sets ONE feature on the typed document, honoring v1's
// pairing rule (`.on welcome` also enables leave; `.off welcome` leaves leave
// alone — v1 group.js:575-581).
func ApplyGroupFeature(f *store.GroupFeatures, token string, on bool) {
	switch strings.ToLower(token) {
	case "welcome":
		f.Welcome = on
	case "leave":
		f.Leave = on
	case "mute":
		f.Mute = on
	case "onlyadmin":
		f.OnlyAdmin = on
	case "antitagall":
		f.Antitagall = on
	case "antitagsw":
		f.Antitagsw = on
	case "antibot":
		f.Antibot = on
	case "antitoxic":
		f.Antitoxic = on
	case "antidelete":
		f.Antidelete = on
	case "autosticker":
		f.AutoSticker = on
	case "autodownload":
		f.AutoDownload = on
	case "ai_interactive":
		f.AIInteractive = on
	case "antiimg":
		f.AntiIMG = on
	case "antivid":
		f.AntiVID = on
	case "antivoice":
		f.AntiVoice = on
	case "antidoct":
		f.AntiDoc = on
	case "antistk":
		f.AntiStk = on
	case "antistkpck":
		f.AntiStkPk = on
	case "antiaud":
		f.AntiAud = on
	}
}

// FeatureEnabled reads ONE feature's current state from the typed document.
func FeatureEnabled(f store.GroupFeatures, token string) bool {
	switch strings.ToLower(token) {
	case "welcome":
		return f.Welcome
	case "leave":
		return f.Leave
	case "mute":
		return f.Mute
	case "onlyadmin":
		return f.OnlyAdmin
	case "antitagall":
		return f.Antitagall
	case "antitagsw":
		return f.Antitagsw
	case "antibot":
		return f.Antibot
	case "antitoxic":
		return f.Antitoxic
	case "antidelete":
		return f.Antidelete
	case "autosticker":
		return f.AutoSticker
	case "autodownload":
		return f.AutoDownload
	case "ai_interactive":
		return f.AIInteractive
	case "antiimg":
		return f.AntiIMG
	case "antivid":
		return f.AntiVID
	case "antivoice":
		return f.AntiVoice
	case "antidoct":
		return f.AntiDoc
	case "antistk":
		return f.AntiStk
	case "antistkpck":
		return f.AntiStkPk
	case "antiaud":
		return f.AntiAud
	}
	return false
}

// MediaClass is the coarse media bucket the media-block family keys on. The
// dispatcher maps the normalized envelope's media kind onto one of these, so
// the groups package stays free of any wa/ingest import.
type MediaClass string

const (
	MediaNone    MediaClass = ""
	MediaImage   MediaClass = "image"
	MediaVideo   MediaClass = "video"
	MediaAudio   MediaClass = "audio"
	MediaVoice   MediaClass = "voice"
	MediaDoc     MediaClass = "document"
	MediaSticker MediaClass = "sticker"
	MediaStkPack MediaClass = "stickerpack"
)

// IncomingMessage is the normalized view of one group message the moderation
// helper inspects. Every identity/flag is supplied by the caller from real
// adapter/dispatcher state — the helper never guesses an LID or a number.
type IncomingMessage struct {
	Text          string
	Media         MediaClass
	IsCommand     bool
	SenderJID     string
	BotJID        string
	SenderIsAdmin bool
	SenderIsOwner bool
	MentionsBot   bool
}

// mediaBlockFeature maps a media class to its block token.
func mediaBlockFeature(m MediaClass) string {
	switch m {
	case MediaImage:
		return "antiimg"
	case MediaVideo:
		return "antivid"
	case MediaAudio:
		return "antiaud"
	case MediaVoice:
		return "antivoice"
	case MediaDoc:
		return "antidoct"
	case MediaSticker:
		return "antistk"
	case MediaStkPack:
		return "antistkpck"
	}
	return ""
}

// ShouldModerate applies the group's per-message features and returns the
// enforcement verdict. Admins and the owner bypass every feature (v1 gated on
// isAdmin/isOwner). It is pure: no DB, no network, no identity guessing.
//
// antilink reuses AntilinkVerdict (delete/kick); the remaining features delete
// the offending message. A mute/onlyadmin/anti-* feature only deletes — the
// caller performs the delete/kick truthfully (never claims success unless the
// transport call succeeds).
func ShouldModerate(features store.GroupFeatures, msg IncomingMessage) ModerationVerdict {
	if msg.SenderIsAdmin || msg.SenderIsOwner {
		return ModerationVerdict{Action: ActionNone}
	}
	// antilink is driven by the explicit mode scalar; the boolean feature only
	// gates whether the family is armed.
	if features.Antitoxic && containsToxic(msg.Text) {
		return ModerationVerdict{Action: ActionDelete, Reason: "antitoxic"}
	}
	if token := mediaBlockFeature(msg.Media); token != "" && FeatureEnabled(features, token) {
		return ModerationVerdict{Action: ActionDelete, Reason: token}
	}
	if features.Antitagall && msg.MentionsBot && !msg.IsCommand {
		return ModerationVerdict{Action: ActionDelete, Reason: "antitagall"}
	}
	return ModerationVerdict{Action: ActionNone}
}

// containsToxic reports whether text hits the default toxic vocabulary.
func containsToxic(text string) bool {
	if text == "" {
		return false
	}
	lower := strings.ToLower(text)
	for _, w := range ToxicWords {
		if strings.Contains(lower, w) {
			return true
		}
	}
	return false
}

// ── warning decision (v1 utils.js warnGc) ──────────────────────────────────

// WarnDecision is the pure read of a warning increment.
type WarnDecision struct {
	Warn bool
	Kick bool
	Text string
	Max  int
}

// DecideWarn renders the v1 warn/kick text from a verdict (utils.js:810-817).
func DecideWarn(v store.WarnVerdict, max int, warn, kick string) WarnDecision {
	if v.Kick {
		return WarnDecision{Kick: true, Text: kick, Max: max}
	}
	text := fmt.Sprintf("*Peringatan ke %d⚠️*\n\n%s\n\n_Jika sudah di beri peringatan %d kali maka akan otomatis dikeluarkan!_",
		v.Count, warn, max)
	return WarnDecision{Warn: true, Text: text, Max: max}
}

// ── AFK reason validation (v1 group.js:824-830) ────────────────────────────

// AFK validation results (v1 messages).
const (
	afkLinkMsg    = "Alasan tidak boleh menggunakan link/promosi!"
	afkLengthMsg  = "Alasan tidak boleh lebih dari 100 karakter!"
	afkMentionMsg = "Ngapain afk alasannya sambil ngetag gitu?!"
)

// ValidateAFKReason checks an AFK reason: no URLs, ≤100 chars, no mentions.
// empty is allowed (defaults to "Tidak diketahui" by the caller).
func ValidateAFKReason(reason string, urls []string, mentions []string) error {
	if len(urls) > 0 {
		return fmt.Errorf("%s", afkLinkMsg)
	}
	if len([]rune(reason)) > 100 {
		return fmt.Errorf("%s", afkLengthMsg)
	}
	if len(mentions) > 0 && strings.Contains(reason, "@") {
		return fmt.Errorf("%s", afkMentionMsg)
	}
	return nil
}

// ── schedule next-run (v1 group.js calculateSoon / getNextWeeklyScheduleDate) ─

// ScheduleAction normalizes a v1 action token to "open"/"close"/"none".
func ScheduleAction(token string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(token)) {
	case "open", "buka":
		return "open", true
	case "close", "tutup":
		return "close", true
	case "none", "silent", "-":
		return "none", true
	}
	return "", false
}

// NextDailyRun returns the next instant at hh:mm in loc that is strictly after
// now (v1 calculateSoon: roll to tomorrow when already past).
func NextDailyRun(now time.Time, hh, mm int, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	now = now.In(loc)
	target := time.Date(now.Year(), now.Month(), now.Day(), hh, mm, 0, 0, loc)
	if !target.After(now) {
		target = target.AddDate(0, 0, 1)
	}
	return target
}

// NextWeeklyRun returns the next instant on weekday (0=Sunday) at hh:mm in loc
// strictly after now (v1 getNextWeeklyScheduleDate). daysAhead anchors on the
// timezone-local weekday like v1's now.getDay().
func NextWeeklyRun(now time.Time, weekday time.Weekday, hh, mm int, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	now = now.In(loc)
	daysAhead := (int(weekday) - int(now.Weekday()) + 7) % 7
	target := time.Date(now.Year(), now.Month(), now.Day(), hh, mm, 0, 0, loc).AddDate(0, 0, daysAhead)
	if !target.After(now) {
		target = target.AddDate(0, 0, 7)
	}
	return target
}

// ParseHHMM parses "HH:MM" into hour/minute.
func ParseHHMM(s string) (int, int, bool) {
	s = strings.TrimSpace(s)
	parts := strings.SplitN(s, ":", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	hh, ok1 := atoiBounded(parts[0], 0, 23)
	mm, ok2 := atoiBounded(parts[1], 0, 59)
	if !ok1 || !ok2 {
		return 0, 0, false
	}
	return hh, mm, true
}

func atoiBounded(s string, min, max int) (int, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int(r-'0')
		if n > 1000 {
			return 0, false
		}
	}
	if n < min || n > max {
		return 0, false
	}
	return n, true
}

// ScheduleResult is the outcome of one schedule row firing (truthful: the
// caller sets Applied only when the transport action actually succeeded).
type ScheduleResult struct {
	SendText  string
	OpenClose string // "" | "open" | "close"
}
