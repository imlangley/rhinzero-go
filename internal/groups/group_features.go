// group_features.go — pure (no network, no DB) logic for the group feature
// controls ported from v1 helpers/Events/group.js `.on/.off` and `.schedule`,
// and helpers/utils.js warnGc. Keeping the decisions pure lets the dispatcher
// call ShouldModerate/ApplyGroupFeatures with a normalized env + known admin
// flags and never guess identities from the wire.
package groups

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
)

// supportedTimeZones is v1's schedule zone allow-list (group.js:861 prints
// "Asia/Jakarta, Asia/Makassar, Asia/Jayapura"). Validation accepts exactly
// these — a user-supplied IANA string is never trusted blindly.
var supportedTimeZones = map[string]int{ // name -> UTC offset seconds
	"Asia/Jakarta":  7 * 3600,
	"Asia/Makassar": 8 * 3600,
	"Asia/Jayapura": 9 * 3600,
}

// ValidTimeZone reports whether z is one of v1's offered schedule zones.
func ValidTimeZone(z string) bool {
	_, ok := supportedTimeZones[strings.TrimSpace(z)]
	return ok
}

// LocationForTimeZone resolves a supported zone to a *time.Location. It prefers
// the real IANA database and falls back to a fixed offset so scheduling math
// stays correct even on a host without tzdata (Windows CI). An unknown zone
// falls back to Jakarta (v1 default).
func LocationForTimeZone(z string) *time.Location {
	z = strings.TrimSpace(z)
	if !ValidTimeZone(z) {
		z = store.DefaultGroupTimeZone
	}
	if loc, err := time.LoadLocation(z); err == nil {
		return loc
	}
	offset := supportedTimeZones[z]
	if offset == 0 {
		offset = supportedTimeZones[store.DefaultGroupTimeZone]
	}
	return time.FixedZone(z, offset)
}

// FeatureAction is one toggleable feature from v1 group.js:495-515.
type FeatureAction struct {
	Name  string // canonical token used in `.on <name>`
	Label string // human label (v1 labels map)
	// Pair, when set, is the "turn on also enables" companion token
	// (v1: `.on welcome` sets welcome AND leave).
	Pair string
	// Group marks features enforced per-message by ShouldModerate.
	Group bool
	// Wired marks a feature this build actually consumes. A feature v1 knew
	// but v2 has no consumer for yet is NOT Wired: the command refuses it
	// instead of reporting a success that does nothing (no ghost toggles).
	Wired bool
}

// FeatureActions is the v1 `.on/.off` action table in source order. welcome
// carries Pair "leave" (v1 `.on welcome` also enables leave, group.js:575-581).
// Wired is false for the four v1 toggles whose consumers are not ported yet
// (their runtime hooks live outside this lane); the command states that plainly
// rather than storing a switch nothing reads.
var FeatureActions = []FeatureAction{
	{Name: "welcome", Label: "Pesan welcome", Pair: "leave", Wired: true},
	{Name: "leave", Label: "Pesan leave", Wired: true},
	{Name: "antilink", Label: "Anti link", Group: true, Wired: true},
	{Name: "antitagall", Label: "Anti tag all", Group: true, Wired: true},
	{Name: "mute", Label: "Mute group", Group: true, Wired: true},
	{Name: "antibot", Label: "Anti bot", Group: true, Wired: true},
	{Name: "antiimg", Label: "Blokir gambar", Group: true, Wired: true},
	{Name: "antivid", Label: "Blokir video", Group: true, Wired: true},
	{Name: "antivoice", Label: "Blokir voice note", Group: true, Wired: true},
	{Name: "antidoct", Label: "Blokir dokumen", Group: true, Wired: true},
	{Name: "antistk", Label: "Blokir sticker", Group: true, Wired: true},
	{Name: "antistkpck", Label: "Blokir sticker pack", Group: true, Wired: true},
	{Name: "antiaud", Label: "Blokir audio", Group: true, Wired: true},
	{Name: "onlyadmin", Label: "Khusus admin", Group: true, Wired: true},
	{Name: "antidelete", Label: "Anti delete", Wired: true},
	{Name: "antitoxic", Label: "Anti toxic", Group: true, Wired: true},
	{Name: "autosticker", Label: "Auto sticker", Wired: true},
	{Name: "autodownload", Label: "Auto download", Wired: true},
	{Name: "antitagsw", Label: "Anti tag status", Group: true, Wired: true},
	// ai is the per-group/per-user auto-AI gate the runtime reads through
	// GroupFeatures.AIInteractiveEnabled (runtime.go resolveGroupAutoAI) and,
	// in a DM, the sender's own extra_json override. ai_interactive stays a
	// backward-compatible alias.
	{Name: "ai", Label: "AI interaktif", Group: true, Wired: true},
}

// KnownFeature reports whether token is a valid `.on/.off` action.
func KnownFeature(token string) (FeatureAction, bool) {
	token = strings.ToLower(strings.TrimSpace(token))
	if token == "ai_interactive" {
		token = "ai"
	}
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
		b := on
		f.Leave = &b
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
	case "ai", "ai_interactive":
		b := on
		f.AIInteractive = &b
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
		return f.Leave != nil && *f.Leave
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
	case "ai", "ai_interactive":
		return f.AIInteractive != nil && *f.AIInteractive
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
	IsFromMe      bool // the bot's own frame; every v1 gate excludes is.me
	SenderJID     string
	SenderIsAdmin bool
	SenderIsOwner bool
	// BotIsAdmin reports whether the bot itself holds group admin. v1 gates the
	// delete/kick family (antilink/antibot/antitoxic/media) on it
	// (utils.js:602-691); an unknown/false value fails closed.
	BotIsAdmin bool
	// AntilinkMode is the legacy scalar (off|delete|kick); when armed and the
	// text carries a link the antilink verdict fires.
	AntilinkMode string
	// URLs are the ingest-extracted URLs v1 antilink matches group fragments
	// against (utils.js:602-603). Empty is allowed for direct pure callers.
	URLs []string
	// IsGroupStatusMention marks a group status ("status mention") frame, the
	// antitagsw trigger (v1 utils.js:636-641).
	IsGroupStatusMention bool
	// MentionCount / HasURL feed v1's antitagall test
	// (utils.js:590-595: mention.length >= 5 && url.length < 1).
	MentionCount int
	HasURL       bool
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
// enforcement verdict. It mirrors v1 helpers/utils.js:588-691 / client.js:332:
//
//   - the owner, a group admin, and the bot's own frame (is.me) bypass every
//     feature;
//   - mute/onlyadmin DROP the frame silently (ActionIgnore), but only when none
//     of antitagall/antibot/antilink fire — those three take precedence
//     (client.js:332 `except`);
//   - antitagall fires on >=5 mentions with no URL (utils.js:590-595), NOT on a
//     single bot mention and NOT exempting commands;
//   - antibot/antilink/antitoxic/media require the bot to be a group admin
//     (utils.js:602-691 `is.botAdmin`); an unknown bot-admin flag fails closed.
//
// It is pure: no DB, no network, no identity guessing.
func ShouldModerate(features store.GroupFeatures, msg IncomingMessage) ModerationVerdict {
	if msg.SenderIsAdmin || msg.SenderIsOwner || msg.IsFromMe {
		return ModerationVerdict{Action: ActionNone}
	}

	// The delete/kick family needs the bot to be able to act; v1 requires
	// is.botAdmin for antilink/antibot/antitoxic/media (not for antitagall).
	canEnforce := msg.BotIsAdmin

	antitagall := features.Antitagall && msg.MentionCount >= 5 && !msg.HasURL
	antibot := canEnforce && features.Antibot && IsBotJID(msg.SenderJID)
	antitagsw := AntitagswVerdict(features, msg).Action != ActionNone
	// The antilink detector reads the message text directly (v1 `url` length),
	// so it does not depend on a caller-populated URL list.
	antilink := ModerationVerdict{}
	if canEnforce {
		antilink = antilinkVerdict(msg.AntilinkMode, msg.Text, features.Links, msg.URLs)
	}

	// mute/onlyadmin only silence the group when nothing higher-priority fires
	// (v1 client.js:332-334 `except = antiTagall || antibot || antilink`).
	contentFires := antitagall || antibot || antitagsw || antilink.Action != ActionNone
	if (features.Mute || features.OnlyAdmin) && !contentFires {
		reason := "mute"
		if features.OnlyAdmin {
			reason = "onlyadmin"
		}
		return ModerationVerdict{Action: ActionIgnore, Reason: reason}
	}

	if antitagsw {
		return ModerationVerdict{Action: ActionDelete, Reason: "antitagsw"}
	}
	if antilink.Action != ActionNone {
		return ModerationVerdict{Action: antilink.Action, Reason: "antilink", Matched: antilink.Matched}
	}
	if antibot {
		return ModerationVerdict{Action: ActionKick, Reason: "antibot", Matched: msg.SenderJID}
	}
	if canEnforce && features.Antitoxic && containsToxic(msg.Text, features.Badwords) {
		return ModerationVerdict{Action: ActionDelete, Reason: "antitoxic"}
	}
	if token := mediaBlockFeature(msg.Media); token != "" && canEnforce && FeatureEnabled(features, token) {
		return ModerationVerdict{Action: ActionDelete, Reason: token}
	}
	if antitagall {
		return ModerationVerdict{Action: ActionDelete, Reason: "antitagall"}
	}
	return ModerationVerdict{Action: ActionNone}
}

// antilinkModeFires reports whether a stored antilink mode polices URLs
// (delete|kick). The URL match itself is the caller's envelope flag.
func antilinkModeFires(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case AntilinkDelete, AntilinkKick:
		return true
	}
	return false
}

// AntilinkActive reports whether an antilink mode is armed (delete|kick); the
// runtime uses it to decide whether a group needs metadata for one frame.
func AntilinkActive(mode string) bool { return antilinkModeFires(mode) }

// FormatDuration renders an elapsed duration the v1 way (Indonesian unit words;
// locale id.js:507-508 afkBack).
func FormatDuration(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	total := ms / 1000
	h := total / 3600
	m := (total % 3600) / 60
	s := total % 60
	var b strings.Builder
	if h > 0 {
		fmt.Fprintf(&b, "%d jam ", h)
	}
	if m > 0 {
		fmt.Fprintf(&b, "%d mnt ", m)
	}
	if s > 0 || b.Len() == 0 {
		fmt.Fprintf(&b, "%d dtk", s)
	}
	return strings.TrimSpace(b.String())
}

// FormatJakartaTime renders a millisecond stamp in v1's schedule zone for AFK
// notices (v1 dateFormatter default Asia/Jakarta).
func FormatJakartaTime(ms int64) string {
	return time.UnixMilli(ms).In(LocationForTimeZone(store.DefaultGroupTimeZone)).Format("2006-01-02 15:04:05")
}

// containsToxic reports whether text hits the default toxic vocabulary plus a
// group's own badwords (v1 utils.js:617-626 joins Data.toxicwords and badwords).
// Only string patterns are modeled; v1's remote Regexp patterns are out of scope.
func containsToxic(text string, extras []string) bool {
	if text == "" {
		return false
	}
	lower := strings.ToLower(text)
	for _, w := range ToxicWords {
		if strings.Contains(lower, w) {
			return true
		}
	}
	for _, w := range extras {
		if w = strings.ToLower(strings.TrimSpace(w)); w != "" && strings.Contains(lower, w) {
			return true
		}
	}
	return false
}

// ── autodownload / autosticker (v1 utils.js:617-635) ───────────────────────

// autoDownloadHosts is v1's autodownload allow-list: only platforms whose
// ROUTING_STATUS is "supported" (toolkit/downloaders/platforms.js), mapped to
// the command v1 resolves them to (downloadFlow.js:48-87). custom-only
// platforms (spotify/mediafire/github) and unsupported ones are deliberately
// absent: this build has no resolver for them, so auto-routing one would be a
// promise it cannot keep. Vimeo/Dailymotion/Twitch support was removed
// (operator request 2026-12-04), so their hosts are absent too.
var autoDownloadHosts = []struct {
	host string
	cmd  string
}{
	{"youtube.com", "yt"},
	{"m.youtube.com", "yt"},
	{"youtu.be", "yt"},
	{"tiktok.com", "tt"},
	{"douyin.com", "tt"},
	{"facebook.com", "fb"},
	{"fb.watch", "fb"},
	{"fb.com", "fb"},
	{"m.facebook.com", "fb"},
	{"soundcloud.com", "sc"},
	{"on.soundcloud.com", "sc"},
	// v1's autodownload maps bandcamp to the `bandcamp` command name, NOT the
	// `bc` shorthand (which this build registers as the owner-only *broadcast*
	// alias — auto-routing a public link to it would be a privilege error).
	{"bandcamp.com", "bandcamp"},
	{"mixcloud.com", "mc"},
	{"instagram.com", "ig"},
	{"x.com", "x"},
	{"twitter.com", "x"},
	{"t.co", "x"},
	{"reddit.com", "rd"},
	{"redd.it", "rd"},
	{"pinterest.com", "pinterestdl"},
	{"pin.it", "pinterestdl"},
}

// AutoDownloadCommand resolves a URL to the v1 autodownload command, or "" when
// the platform is not supported by this build. Host matching is exact-or-
// subdomain on the normalized hostname (v1 hostMatches), so a lookalike domain
// like "notyoutube.com" never matches.
func AutoDownloadCommand(rawURL string) string {
	host := normalizedURLHost(rawURL)
	if host == "" {
		return ""
	}
	for _, e := range autoDownloadHosts {
		if host == e.host || strings.HasSuffix(host, "."+e.host) {
			return e.cmd
		}
	}
	return ""
}

// normalizedURLHost lowercases the URL's hostname and drops a leading "www."
// (v1 normalizeHostname). Invalid/relative input yields "".
func normalizedURLHost(rawURL string) string {
	raw := strings.TrimSpace(rawURL)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	return strings.TrimPrefix(host, "www.")
}

// AutoStickerEligible reports whether a frame is an image/video that v1's
// autosticker routes through `.s` (utils.js:617-618: `(is.video || is.image) &&
// !is.bot`). Stickers are excluded (already stickers), and the bot's own frame
// is excluded by the caller.
func AutoStickerEligible(media MediaClass) bool {
	return media == MediaImage || media == MediaVideo
}

// ── antitagsw (v1 utils.js:636-641) ────────────────────────────────────────

// AntitagswVerdict fires the status-mention guard: v1 deletes and warns (max 1)
// when a group status mention arrives from a non-owner, non-admin member and the
// bot can act.
func AntitagswVerdict(features store.GroupFeatures, msg IncomingMessage) ModerationVerdict {
	if !features.Antitagsw || !msg.IsGroupStatusMention {
		return ModerationVerdict{Action: ActionNone}
	}
	if msg.IsFromMe || msg.SenderIsOwner || msg.SenderIsAdmin || !msg.BotIsAdmin {
		return ModerationVerdict{Action: ActionNone}
	}
	return ModerationVerdict{Action: ActionDelete, Reason: "antitagsw"}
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
	text := fmt.Sprintf("*Peringatan ke %d*\n\n%s\n\n_Jika sudah di beri peringatan %d kali maka akan otomatis dikeluarkan!_",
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

// AFKTagLimit is v1's ban-at-N tag ceiling (interactive.js:946 `maxTag = 10`).
const AFKTagLimit = 10

// WarnCeiling returns the v1 per-feature warning maximum (interactive.js warnGc
// call sites): antibot 5; antitagsw 1; every other family 3.
func WarnCeiling(warnType string) int {
	switch warnType {
	case "antibot":
		return 5
	case "antitagsw":
		return 1
	default:
		return 3
	}
}

// warnTexts renders the v1 warn/kick pair for one warn family (locale id.js:
// 509-523).
func warnTexts(warnType string) (warn, kick string) {
	switch warnType {
	case "antibot":
		return "bot lain kedeteksi cuy. mute grupnya ato jadiin mode self.",
			"ditendang gara-gara ga matiin bot, mampus"
	case "antilink":
		return "jangan ngirim link gaje di sini bro", "ditendang gara-gara nyebar link"
	case "antitoxic":
		return "mulut lu dijaga bro, jangan toxic", "ditendang gara-gara kelewat toxic"
	case "antitagall":
		return "jangan hidetag atau tagall sembarangan wooi", "ditendang gara-gara tagall gajelas"
	case "antitagsw":
		return "ga usah tag-tag status di grup ini bro", "ditendang gara-gara kepo ngetag status"
	default: // media family (antiimg/antivid/antistk/antiaud/antivoice/antidoct)
		return "dilarang kirim " + warnType + " di sini yak", "ditendang gara-gara ngirim " + warnType
	}
}

// WarnNoticeText renders the standard warn bubble (v1 utils.js:814-815).
func WarnNoticeText(warnType string, count int) string {
	warn, _ := warnTexts(warnType)
	return fmt.Sprintf("*Peringatan ke %d*\n\n%s\n\n_Jika sudah di beri peringatan %d kali maka akan otomatis dikeluarkan!_",
		count, warn, WarnCeiling(warnType))
}

// WarnKickText returns the v1 kick line for one warn family.
func WarnKickText(warnType string) string {
	_, kick := warnTexts(warnType)
	return kick
}

// AFKTaggedText renders v1 afkTagged (locale id.js:505-506).
func AFKTaggedText(reason, since string, count, max int) string {
	return fmt.Sprintf("ga usah tag dia, orangnya lagi afk: %s\ndari jam %s\n\nlu udah nge-tag %dx. maksimal %dx dapet ban.",
		reason, since, count, max)
}

// AFKBackText renders v1 afkBack (locale id.js:507-508).
func AFKBackText(user, duration string) string {
	return fmt.Sprintf("@%s balik lagi abis afk selama %s", user, duration)
}

// AFKBanText renders v1 bannedTagAfk (locale id.js:503).
func AFKBanText(max int) string {
	return fmt.Sprintf("lu kena ban 1 hari gara-gara nge-tag %dx", max)
}

// AFKBanPMText renders v1 bannedTagAfkPm (locale id.js:504); dur is v1's human
// duration string ("1 Hari").
func AFKBanPMText(dur string, max int) string {
	return fmt.Sprintf("lu kena ban %s gara-gara maksa nge-tag %dx", dur, max)
}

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

// ParseWeekday resolves a v1 day token (minggu..sabtu, english, or 0..6) to a
// time.Weekday. Used by the schedule pass to anchor weekly rows.
func ParseWeekday(token string) (time.Weekday, bool) {
	switch strings.ToLower(strings.TrimSpace(token)) {
	case "minggu", "sunday", "0":
		return time.Sunday, true
	case "senin", "monday", "1":
		return time.Monday, true
	case "selasa", "tuesday", "2":
		return time.Tuesday, true
	case "rabu", "wednesday", "3":
		return time.Wednesday, true
	case "kamis", "thursday", "4":
		return time.Thursday, true
	case "jumat", "friday", "5":
		return time.Friday, true
	case "sabtu", "saturday", "6":
		return time.Saturday, true
	}
	return 0, false
}

// WeekdayName returns the v1 Indonesian weekday token for a time.Weekday.
func WeekdayName(day time.Weekday) string {
	return [...]string{"minggu", "senin", "selasa", "rabu", "kamis", "jumat", "sabtu"}[day%7]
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
