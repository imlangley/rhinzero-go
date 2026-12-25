// operator_extra_cmds.go — bounded operator/utility parity for the v1
// commands that are either permanent stubs, pure conversions, local runtime
// status, or a single public channel lookup. Source: helpers/Events/owner.js
// (.cekapikey/.update/.reloadevents/.getcmd/.getevents), others.js
// (.reaction menu/.statistic), tools.js (.hextorgba family/.getchid/.rch).
//
// Deliberately NOT ported here (owned elsewhere / unsafe): backup, csesi,
// non-audio getdata/setdata/deldata, colong, setcmd/customresponses,
// upswownergc. The owner audio subset lives in audio_data_cmds.go.
//
// .offline/.online (owner.js:1639), .addlinkgc/.dellinkgc/.listlinkgc
// (owner.js:1968/1994/2013) and .masuk/.join (owner.js:2013) are implemented
// here against parent-owned typed config (RuntimeCfg.Offline *OfflineCfg,
// RuntimeCfg.GCURLs []string) and a command-local GroupJoiner seam. The
// cfg.public=="onlyjoingc" access mode that reads GCURLs stays parent scope:
// RuntimeCfg.Public is still a bool and cannot represent the tri-state.
//
// Deviations from v1, each documented at its handler:
//   - .getcmd/.getevents returns the Go RouteSpec registry instead of a v1
//     event-source dump (no filesystem read, no code exfiltration).
//   - .reloadevents and .update are honest UsageErrors: Go has no JS hot
//     reload and v1 disabled remote updates permanently.
//   - .cekapikey renders a whitelist of key-status usage/limit metrics from
//     RhinAPI auth.key-status only; the key and gateway provider names never
//     reach the reply.
//   - .statistic reports Go runtime memory/uptime/goroutines and deliberately
//     omits v1's PID, process title and exec path (no host layout leak).
//   - .rgbatohex parses numeric components (v1 fed strings through
//     Number#toString(16), which produced the literal component digits).
//   - .rch/.getchid propagate a transport failure instead of v1's swallowed
//     "gagal melakukan react", so the dispatcher refunds and the operator sees
//     the real cause.
//   - .reaction/.menureaction/.reactionmenu only render the v1 emoji-guide
//     menu (static text). The actual emoji->action routing is the shared
//     interactive/reaction pipeline's job, owned by the ingest/runtime lanes -
//     this file wires NO new action handlers.
package commands

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/mention"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// maxKeyCheckerResponse bounds the key-status body (a small usage report).
const maxKeyCheckerResponse = 256 << 10

// Key-status render bounds: a hostile/odd service response cannot inflate the
// reply or smuggle a giant string. Feature count and every rendered string are
// capped, and any owner-typed key is redacted from ALL rendered text.
const (
	maxKeyCheckerFeatures = 64
	maxKeyCheckerString   = 256
)

// reactionMenuText is v1 toolkit/set/locale/id.js Data.infos.reaction.menu
// with the same emoji and tidied labels (escapes keep the source ASCII-safe).
const reactionMenuText = "*Reaksi Cepat*\n" +
	"- *Stiker*: \U0001F5A8\uFE0F \U0001F5BC\uFE0F \U0001F933\n" +
	"- *Hapus pesan*: \u274C \U0001F5D1\n" +
	"- *Keluarkan anggota*: \U0001F9B5 \U0001F9B6\n" +
	"- *Putar audio*: \U0001F3B5 \U0001F3B6 \U0001F3A7 \u25B6\uFE0F\n" +
	"- *Unduh media*: \u2B07\uFE0F \U0001F4E5\n" +
	"- *Tangkapan layar*: \U0001F4F8 \U0001F4F7\n" +
	"- *Tanya AI*: \U0001F50D \U0001F50E\n" +
	"- *Baca jadi suara*: \U0001F508 \U0001F509 \U0001F50A \U0001F399\uFE0F \U0001F3A4\n" +
	"- *Terjemahkan*: \U0001F194 \U0001F310\n" +
	"- *Buat tautan*: \U0001F517 \U0001F4CE \U0001F3F7\uFE0F \u2B06\uFE0F \U0001F4E4\n" +
	"- *Turunkan kualitas atau buramkan*: \U0001F9F1 \U0001F32B\n\n" +
	"_Beri reaksi ke pesan dengan emoji di atas._"

// ── newsletter native seam ─────────────────────────────────────────────────
//
// NewsletterInfo is the subset of a channel's metadata v1 rendered. The live
// adapter maps it from the pinned whatsmeow API in a separately owned file:
//
//	func (cli *Client) GetNewsletterInfoWithInvite(ctx, key string) (*types.NewsletterMetadata, error)
//	func (cli *Client) NewsletterSendReaction(ctx, jid types.JID, serverID types.MessageServerID, reaction string, messageID types.MessageID) error
//
// Exact field mapping the adapter must use (pinned
// go.mau.fi/whatsmeow@v0.0.0-20261110152934-c88388f983b4):
//
//	JID           <- meta.ID.String()
//	Name          <- meta.ThreadMeta.Name.Text
//	Description   <- meta.ThreadMeta.Description.Text
//	Subscribers   <- meta.ThreadMeta.SubscriberCount
//	Verified      <- meta.ThreadMeta.VerificationState == types.NewsletterVerificationStateVerified
//	InviteCode    <- meta.ThreadMeta.InviteCode
//	ReactionCodes <- string(meta.ThreadMeta.Settings.ReactionCodes.Value)
//	CreatedAt     <- meta.ThreadMeta.CreationTime.Time  (jsontime.UnixString embeds time.Time)
//	Handle        <- NO SOURCE IN THIS PIN. types.NewsletterMetadata has no
//	                 handle field, so the adapter must pass "" and the reply
//	                 renders "-". Never synthesize one.
//
// The interface is asserted on cc.Reply (the production adapter), falling
// back to Deps.GroupLister; no transport ⇒ a truthful UsageError, never a
// fabricated success. Tests fake it 100% offline.
type NewsletterInfo struct {
	JID         string
	Name        string
	Description string
	Subscribers int
	Verified    bool
	InviteCode  string
	// Handle is v1's channel @handle. The pinned whatsmeow metadata exposes no
	// such field, so the adapter passes "" and the reply prints "-".
	Handle        string
	ReactionCodes string
	CreatedAt     time.Time
}

// NewsletterTransport is the command-local newsletter seam (see above).
type NewsletterTransport interface {
	NewsletterInfoByInvite(ctx context.Context, inviteCode string) (NewsletterInfo, error)
	NewsletterReact(ctx context.Context, newsletterJID string, serverMessageID int, emoji string) error
}

// newsletterTransport resolves the optional seam from the reply adapter or
// the group lister (one waAdapter satisfies both in production).
func newsletterTransport(deps *Deps, cc *dispatch.CommandContext) (NewsletterTransport, bool) {
	if cc != nil {
		if t, ok := cc.ReplyTransport().(NewsletterTransport); ok && t != nil {
			return t, true
		}
	}
	if deps != nil && deps.GroupLister != nil {
		if t, ok := deps.GroupLister.(NewsletterTransport); ok && t != nil {
			return t, true
		}
	}
	return nil, false
}

// ── registration ───────────────────────────────────────────────────────────

// operatorExtra holds the injectable seams for this family.
type operatorExtra struct {
	deps *Deps
}

func newOperatorExtra(deps *Deps) *operatorExtra {
	return &operatorExtra{deps: deps}
}

// RegisterOperatorExtraCommands registers the bounded owner/utility parity
// family. Alias/cost wiring stays with the caller.
func RegisterOperatorExtraCommands(reg *dispatch.Registry, deps *Deps) error {
	return registerOperatorExtra(reg, newOperatorExtra(deps))
}

// registerOperatorExtra registers against a supplied seam holder so tests can
// inject the keyed fetch (production passes a fresh one).
func registerOperatorExtra(reg *dispatch.Registry, oe *operatorExtra) error {
	specs := []dispatch.RouteSpec{
		{Name: "cekapikey", Category: "owner", OwnerOnly: true,
			Description: "Cek status kunci layanan",
			Handler:     oe.apiKeyCmd()},
		{Name: "update", Category: "owner", OwnerOnly: true,
			Description: "Status pembaruan bot",
			Handler:     oe.updateCmd()},
		{Name: "reloadevents", Category: "owner", OwnerOnly: true,
			Description: "Status muat ulang perintah",
			Handler:     oe.reloadEventsCmd()},
		{Name: "getcmd", Aliases: []string{"getevents"}, Category: "owner", OwnerOnly: true,
			Description: "Lihat detail sebuah perintah",
			Handler:     oe.getCmdCmd()},
		{Name: "aidiag", Category: "owner", OwnerOnly: true, PrivateOnly: true,
			Description: "Periksa kondisi AI",
			Handler:     oe.aiDiagCmd()},
		{Name: "setpp", Category: "owner", OwnerOnly: true,
			Description: "Ganti foto profil bot",
			Handler:     oe.setProfilePhotoCmd()},
		{Name: "setabout", Category: "owner", OwnerOnly: true,
			Description: "Atur teks About bot",
			Handler:     oe.setAboutCmd()},
		{Name: "tagbot", Category: "owner", OwnerOnly: true,
			Description: "Atur tag bot di grup",
			Handler:     oe.tagBotCmd()},
		{Name: "addowner", Category: "owner", OwnerOnly: true,
			Description: "Tambah pemilik bot",
			Handler:     oe.ownerListCmd(true)},
		{Name: "delowner", Category: "owner", OwnerOnly: true,
			Description: "Hapus pemilik bot",
			Handler:     oe.ownerListCmd(false)},
		{Name: "statistic", Aliases: []string{"stats"}, Category: "utility",
			Description: "Pemakaian memori dan waktu aktif bot",
			Handler:     oe.statsCmd()},
		{Name: "offline", Category: "owner", OwnerOnly: true,
			Description: "Tandai bot sedang tidak aktif",
			Handler:     oe.offlineCmd()},
		{Name: "online", Category: "owner", OwnerOnly: true,
			Description: "Aktifkan bot kembali",
			Handler:     oe.onlineCmd()},
		{Name: "addlinkgc", Aliases: []string{"dellinkgc"}, Category: "owner", OwnerOnly: true,
			Description: "Kelola undangan grup wajib",
			Handler:     oe.linkGCCmd()},
		{Name: "listlinkgc", Category: "owner", OwnerOnly: true,
			Description: "Daftar undangan grup wajib",
			Handler:     oe.listLinkGCCmd()},
		{Name: "masuk", Aliases: []string{"join"}, Category: "owner", OwnerOnly: true,
			Description: "Masuk grup lewat tautan undangan",
			Handler:     oe.joinCmd()},
		{Name: "reaction", Aliases: []string{"menureaction", "reactionmenu"}, Category: "utility",
			Description: "Panduan perintah lewat reaksi",
			Handler:     oe.reactionMenuCmd()},
		{Name: "hextorgba", Aliases: []string{"rgbatohex", "change"}, Category: "utility",
			Description: "Ubah kode warna HEX dan RGBA",
			Handler:     oe.hexColorCmd()},
		{Name: "getchid", Aliases: []string{"getchannelid", "getsaluranid", "getidsaluran"}, Category: "utility",
			Description: "Info saluran dari tautan",
			Handler:     oe.newsletterInfoCmd()},
		{Name: "rch", Category: "utility",
			Description: "Beri reaksi ke pesan saluran",
			Handler:     oe.newsletterReactCmd()},
	}
	for _, s := range specs {
		if err := reg.Register(s); err != nil {
			return err
		}
	}
	return nil
}

// requireOwner re-checks authorization inside sensitive handlers so a direct
// call that bypassed the dispatcher guard cannot reach the transport.
func requireOwner(cc *dispatch.CommandContext) error {
	if cc == nil || !cc.IsOwner {
		return &dispatch.UsageError{Message: "ini khusus owner bot ya."}
	}
	return nil
}

// ── .setpp — owner profile photo (v1 owner.js:1256-1270) ───────────────────

// OwnProfilePhotoSetter is the live WhatsApp self-icon capability. v1 calls
// Exp.setProfilePicture(Exp.number, media), which is the same
// w:profile:picture SET IQ exposed by the pinned whatsmeow SetGroupPhoto when
// targeted at the bot's own PN JID. waAdapter implements this narrow seam.
type OwnProfilePhotoSetter interface {
	SetOwnProfilePhoto(ctx context.Context, photo []byte) (string, error)
}

func ownProfilePhotoSetter(oe *operatorExtra, cc *dispatch.CommandContext) OwnProfilePhotoSetter {
	if cc != nil {
		if t, ok := cc.ReplyTransport().(OwnProfilePhotoSetter); ok && t != nil {
			return t
		}
	}
	if oe != nil && oe.deps != nil && oe.deps.GroupLister != nil {
		if t, ok := oe.deps.GroupLister.(OwnProfilePhotoSetter); ok && t != nil {
			return t
		}
	}
	return nil
}

func (oe *operatorExtra) setProfilePhotoCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		usage := uiJoin("Ganti foto profil bot.", mediaUsage("gambar", menuPrefix(cc.Envelope.Prefix)+"setpp"))
		if err := requireOwner(cc); err != nil {
			return err
		}
		if oe == nil || oe.deps == nil {
			return &dispatch.UsageError{Message: "fitur ini" + NotReady}
		}
		setter := ownProfilePhotoSetter(oe, cc)
		if setter == nil {
			return &dispatch.UsageError{Message: "belum bisa ganti foto profil nih, coba lagi bentar ya."}
		}
		if cc.Reply == nil {
			return &dispatch.UsageError{Message: "pengirim pesannya" + NotReady}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		photo, err := oe.deps.profilePhotoInput(ctx, cc, usage)
		if err != nil {
			return err
		}
		if _, err := setter.SetOwnProfilePhoto(ctx, photo); err != nil {
			return fmt.Errorf("setpp: %w", err)
		}
		// Effect is recorded only after the host accepted the setter request.
		cc.MarkEffect()
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
			"foto profilnya udah diganti ya.")
	}
}

// ── .cekapikey ─────────────────────────────────────────────────────────────

// keyStatusResponse is the canonical /v1/auth/key-status data payload. Only
// whitelisted metrics are rendered; provider names stay internal.
type keyStatusResponse struct {
	ID            string `json:"id"`
	Valid         bool   `json:"valid"`
	Enabled       bool   `json:"enabled"`
	CreatedAt     string `json:"created_at"`
	ExpiresAt     string `json:"expires_at"`
	LastUsedAt    string `json:"last_used_at"`
	RecordedSince string `json:"recorded_since"`
	Requests      struct {
		Total       int     `json:"total"`
		Success     int     `json:"success"`
		Failed      int     `json:"failed"`
		SuccessRate float64 `json:"success_rate"`
	} `json:"requests"`
	Capabilities []struct {
		Capability string `json:"capability"`
		Requests   int    `json:"requests"`
		Success    int    `json:"success"`
		Failed     int    `json:"failed"`
		LastUsedAt string `json:"last_used_at"`
	} `json:"capabilities"`
	Providers []struct {
		Attempts int `json:"attempts"`
		Success  int `json:"success"`
		Failed   int `json:"failed"`
	} `json:"providers"`
	RateLimit struct {
		ClientPerMinute  int    `json:"client_per_minute"`
		ProfilePerMinute int    `json:"profile_per_minute"`
		MaxConcurrent    int    `json:"max_concurrent"`
		WindowRequests   int    `json:"window_requests"`
		WindowResetsAt   string `json:"window_resets_at"`
	} `json:"rate_limit"`
}

func (oe *operatorExtra) apiKeyCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := requireOwner(cc); err != nil {
			return err
		}
		// Canceled admission or a missing reply surface is checked BEFORE the
		// service call: no request is issued that could not be answered.
		if err := ctx.Err(); err != nil {
			return err
		}
		if cc == nil || cc.Reply == nil {
			return &dispatch.UsageError{Message: "pengirim pesannya" + NotReady}
		}
		if oe == nil || oe.deps == nil || oe.deps.RhinAPI == nil {
			return &dispatch.UsageError{Message: "fitur cek key belum nyala nih."}
		}
		client := oe.deps.RhinAPI
		key := strings.TrimSpace(cc.Envelope.RawArgs)
		if key != "" {
			typed, err := client.WithKey(key)
			if err != nil {
				return &dispatch.UsageError{Message: "key-nya ga cocok nih."}
			}
			client = typed
		}
		var d keyStatusResponse
		if _, err := client.Get(ctx, "/v1/auth/key-status", nil, maxKeyCheckerResponse, &d); err != nil {
			var apiErr *rhinapi.Error
			if errors.As(err, &apiErr) && (apiErr.Status == http.StatusUnauthorized || apiErr.Code == "unauthorized") {
				return &dispatch.UsageError{Message: "key-nya ditolak nih, coba cek lagi ya."}
			}
			return providerFailureNote(err)
		}
		if strings.TrimSpace(d.ID) == "" && d.RecordedSince == "" &&
			d.Requests.Total == 0 && len(d.Capabilities) == 0 {
			return &dispatch.UsageError{Message: "info key-nya kosong nih, coba cek lagi ya."}
		}
		return replyText(ctx, cc, renderKeyStatus(d, key))
	}
}

// redactKey removes every occurrence of the API key (raw and URL-escaped) from
// a rendered string, so a hostile provider cannot echo it through a whitelisted
// field. An empty key is a no-op.
func redactKey(s, key string) string {
	if key == "" {
		return s
	}
	s = strings.ReplaceAll(s, key, "[redacted]")
	if esc := url.QueryEscape(key); esc != key {
		s = strings.ReplaceAll(s, esc, "[redacted]")
	}
	return s
}

// boundKeyString caps one rendered provider string, redacting the key first.
func boundKeyString(s, key string) string {
	return redactKey(boundRunes(strings.TrimSpace(s), maxKeyCheckerString), key)
}

// renderKeyStatus builds the owner report from whitelisted metrics only. The
// key is redacted from every rendered string; capability rows are capped and
// each string bounded. Provider attribution is never shown.
func renderKeyStatus(d keyStatusResponse, key string) string {
	status := "Aktif"
	if !d.Valid {
		status = "Tidak valid"
	} else if !d.Enabled {
		status = "Nonaktif"
	}
	rows := []string{uiFact("Status", status)}
	if since := boundKeyString(d.RecordedSince, key); since != "" {
		rows = append(rows, uiFact("Mulai dicatat", uiDate(since)))
	}
	if last := boundKeyString(d.LastUsedAt, key); last != "" {
		rows = append(rows, uiFact("Terakhir dipakai", uiDate(last)))
	}
	if exp := boundKeyString(d.ExpiresAt, key); exp != "" {
		rows = append(rows, uiFact("Berakhir", uiDate(exp)))
	}
	summary := uiCard("Akses Layanan", rows...)

	usage := uiCard("Pemakaian",
		uiFact("total panggilan", fmt.Sprintf("%d", d.Requests.Total)),
		uiFact("berhasil", fmt.Sprintf("%d", d.Requests.Success)),
		uiFact("belum berhasil", fmt.Sprintf("%d", d.Requests.Failed)),
	)
	if d.Requests.Total > 0 {
		rate := d.Requests.SuccessRate
		if rate == 0 && d.Requests.Success > 0 && d.Requests.Success+d.Requests.Failed > 0 {
			rate = float64(d.Requests.Success) / float64(d.Requests.Success+d.Requests.Failed)
		}
		usage = uiCard("Pemakaian",
			uiFact("total panggilan", fmt.Sprintf("%d", d.Requests.Total)),
			uiFact("berhasil", fmt.Sprintf("%d", d.Requests.Success)),
			uiFact("belum berhasil", fmt.Sprintf("%d", d.Requests.Failed)),
			uiFact("Tingkat keberhasilan", uiMetric(fmt.Sprintf("%.1f%%", rate*100))),
		)
	}
	limits := uiCard("Batas Pemakaian",
		uiFact("per menit", fmt.Sprintf("%d panggilan", d.RateLimit.ClientPerMinute)),
		uiFact("profil per menit", fmt.Sprintf("%d panggilan", d.RateLimit.ProfilePerMinute)),
		uiFact("Bersamaan", fmt.Sprintf("%d panggilan", d.RateLimit.MaxConcurrent)),
	)
	cards := []string{summary, usage, limits}
	if len(d.Capabilities) > 0 {
		caps := append([]struct {
			Capability string `json:"capability"`
			Requests   int    `json:"requests"`
			Success    int    `json:"success"`
			Failed     int    `json:"failed"`
			LastUsedAt string `json:"last_used_at"`
		}(nil), d.Capabilities...)
		sort.Slice(caps, func(i, j int) bool { return caps[i].Requests > caps[j].Requests })
		if len(caps) > maxKeyCheckerFeatures {
			caps = caps[:maxKeyCheckerFeatures]
		}
		rows := make([]string, 0, len(caps))
		for _, c := range caps {
			name := boundKeyString(strings.NewReplacer("-", " ", ".", " ").Replace(c.Capability), key)
			if name == "" {
				continue
			}
			rows = append(rows, uiItem(fmt.Sprintf("%s: %d panggilan, %d gagal", name, c.Requests, c.Failed)))
		}
		if len(rows) > 0 {
			cards = append(cards, uiCard("Fitur Teratas", rows...))
		}
	}
	return uiJoin(cards...)
}

// ── .update / .reloadevents ────────────────────────────────────────────────

func (oe *operatorExtra) updateCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := requireOwner(cc); err != nil {
			return err
		}
		// v1 disabled remote updates permanently; nothing is ever fetched or
		// executed here.
		return &dispatch.UsageError{Message: "update dari chat udah dimatiin permanen, perbarui langsung di servernya ya."}
	}
}

func (oe *operatorExtra) reloadEventsCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := requireOwner(cc); err != nil {
			return err
		}
		// Go registers command handlers once at boot; there is no JS event
		// module to reload. Never fake a reload.
		return &dispatch.UsageError{Message: "belum ada hot-reload nih, restart botnya dulu buat nerapin perubahan ya."}
	}
}

// ── .getcmd / .getevents ───────────────────────────────────────────────────
//
// DEVIATION: v1 dumps the v1 event source. This port returns only the public
// registry metadata for one command (name/aliases/category/flags) and never
// reads a file or emits handler source.

func (oe *operatorExtra) getCmdCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := requireOwner(cc); err != nil {
			return err
		}
		arg := strings.ToLower(strings.TrimSpace(cc.Envelope.RawArgs))
		if arg == "" {
			return &dispatch.UsageError{Message: commandUsage("Lihat detail sebuah perintah.", menuPrefix(cc.Envelope.Prefix)+"getcmd <perintah>", menuPrefix(cc.Envelope.Prefix)+"getcmd menu")}
		}
		if oe.deps == nil || oe.deps.Router == nil {
			return &dispatch.UsageError{Message: "daftar perintahnya" + NotReady}
		}
		route, ok := oe.deps.Router.Lookup(arg)
		if !ok {
			// A miss is a usage outcome, not a fake "found" count.
			return &dispatch.UsageError{Message: fmt.Sprintf("perintah %q ga ada nih. cek daftarnya lewat menu ya.", arg)}
		}
		s := route.Spec
		rows := []string{uiFact("Perintah", uiCommand(menuPrefix(cc.Envelope.Prefix)+s.Name))}
		if len(s.Aliases) > 0 {
			rows = append(rows, uiFact("Alias", strings.Join(s.Aliases, ", ")))
		}
		rows = append(rows,
			uiFact("Kategori", menuCategoryLabel(s.Category)),
			uiFact("Fungsi", orDash(s.Description)),
			uiFact("Pengguna", commandAudience(s)),
			uiFact("Tempat", commandPlace(s)),
			uiFact("Bot harus admin", yesNo(s.BotAdminRequired)))
		return replyText(ctx, cc, uiCard("Detail Perintah", rows...))
	}
}

func commandAudience(s dispatch.RouteSpec) string {
	switch {
	case s.OwnerOnly:
		return "Khusus owner"
	case s.AdminOnly:
		return "Khusus admin grup"
	}
	return "Semua orang"
}

func commandPlace(s dispatch.RouteSpec) string {
	switch {
	case s.GroupOnly:
		return "Grup"
	case s.PrivateOnly:
		return "Chat pribadi"
	}
	return "Grup dan chat pribadi"
}

// ── .addowner / .delowner ──────────────────────────────────────────────────
//
// v1 (owner.js:1669) rewrote the in-memory global owner array. This port edits
// FileConfig.Owner through config.Manager.Update, which persists atomically and
// preserves unknown operator fields. Two safety rules v1 lacked:
//   - the acting owner can never remove their own identity (no self-lockout);
//   - a removal that would leave zero effective owners (file list AND
//     BOT_OWNER_NUMBERS empty) is refused instead of silently locking the bot.
//
// Identities stay in their own namespace: a phone mention becomes
// "<digits>@s.whatsapp.net", an explicitly mentioned @lid stays "<user>@lid".
// An @lid is never converted into a phone number by its digits.

// ownerListEntry is one resolved trust-list target.
type ownerListEntry struct {
	Key     string // canonical identity key ("<digits>@s.whatsapp.net" | "<user>@lid")
	Display string // safe, non-mention label for the reply
}

// Bounds: the file owner list and one command's targets are capped so a single
// frame cannot inflate config or the reply.
const (
	maxOwnerListEntries = 64
	maxOwnerListTargets = 32
)

// ownerListKey canonicalizes one configured/mentioned identity, or "" when the
// value is not a personal identity (groups, broadcast lists, junk). Phone forms
// use the shared ingest phoneJID guard (leading 0 → 62, device suffix stripped,
// stray letters/symbols rejected - never digits-stripped into a different
// number); an @lid stays opaque and is rejected if it carries separator junk.
func ownerListKey(raw string) string {
	p := credits.SplitJIDParts(strings.TrimSpace(raw))
	switch p.Server {
	case "lid":
		if p.User == "" || strings.ContainsAny(p.User, "@:/\\ \t\r\n") {
			return ""
		}
		return p.User + "@lid"
	case "", "s.whatsapp.net":
		if jid := phoneJID(raw); jid != "" {
			return jid
		}
	}
	return ""
}

// ownerListDisplay renders one trust-list/profile identity for owner feedback
// without a raw mention: a phone keeps its bare number (v1 style, device suffix
// stripped), an explicit LID is never printed as digits and shows only the
// neutral label plus a "(LID)" marker.
func ownerListDisplay(jid string) string {
	c := mention.Canonical(jid)
	switch {
	case strings.HasSuffix(c, "@s.whatsapp.net"):
		return strings.SplitN(c, "@", 2)[0]
	case strings.HasSuffix(c, "@lid"):
		return mention.Label(c, "") + " (LID)"
	default:
		return mention.Label(jid, "")
	}
}

// ownerListTargets resolves the SINGLE preferred trust-list target with ingest
// provenance: explicit mentions first (v1 isMention), otherwise one quoted
// target - the stanza-paired phone alt when it really is a phone JID, else the
// raw quoted participant (LID left opaque) - otherwise a typed phone number.
// Never more than one source family, and no LID digit derivation.
func ownerListTargets(env ingest.Envelope) []ownerListEntry {
	var out []ownerListEntry
	seen := make(map[string]struct{}, maxOwnerListTargets)
	add := func(raw string) {
		if len(out) >= maxOwnerListTargets {
			return
		}
		key := ownerListKey(raw)
		if key == "" {
			return
		}
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, ownerListEntry{Key: key, Display: ownerListDisplay(key)})
	}
	for _, m := range env.MentionedJIDs {
		add(m)
	}
	if len(out) > 0 {
		return out
	}
	// One quoted target only: prefer the paired phone alt, else the raw
	// participant (which may be an opaque LID) - never both.
	if env.Quoted != nil || env.QuotedParticipantAlt != "" {
		if alt := strings.TrimSpace(env.QuotedParticipantAlt); alt != "" {
			if k := ownerListKey(alt); strings.HasSuffix(k, "@s.whatsapp.net") {
				add(alt)
			}
		}
		if len(out) == 0 && env.Quoted != nil {
			add(env.Quoted.Participant)
		}
	}
	if len(out) == 0 {
		add(phoneArgTarget(env.Args))
	}
	return out
}

// ownerListCmd builds .addowner (add=true) / .delowner (add=false).
func (oe *operatorExtra) ownerListCmd(add bool) dispatch.HandlerFunc {
	cmd := "delowner"
	if add {
		cmd = "addowner"
	}
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		prefix := menuPrefix(cc.Envelope.Prefix)
		usage := usageText("Atur daftar pemilik bot",
			[]string{prefix + cmd + " @pengguna"}, []string{prefix + cmd + " 628xxxxxxxxxx"})
		if err := requireOwner(cc); err != nil {
			return err
		}
		if oe.deps == nil || oe.deps.Config == nil {
			return &dispatch.UsageError{Message: "config-nya belum dimuat nih, daftar owner ga bisa diubah sekarang."}
		}
		// Canceled admission: never attempt a persistence write for a frame
		// that can no longer be answered.
		if err := ctx.Err(); err != nil {
			return err
		}
		targets := ownerListTargets(cc.Envelope)
		if len(targets) == 0 {
			return &dispatch.UsageError{Message: usage}
		}
		// Own-sender check: an owner may never strip their own identity, so a
		// single mistyped .delowner cannot lock the acting owner out.
		if !add {
			senderKeys := map[string]struct{}{}
			for _, raw := range []string{cc.Envelope.SenderJID, cc.Envelope.SenderLID} {
				if k := ownerListKey(raw); k != "" {
					senderKeys[k] = struct{}{}
				}
			}
			envKeys := map[string]struct{}{}
			if oe.deps.Env != nil {
				for _, raw := range oe.deps.Env.BotOwnerNumbers {
					if k := ownerListKey(raw); k != "" {
						envKeys[k] = struct{}{}
					}
				}
			}
			for _, t := range targets {
				if _, self := senderKeys[t.Key]; self {
					return &dispatch.UsageError{Message: "ga bisa ngehapus diri sendiri dari daftar owner. minta owner lain yang hapus."}
				}
				if _, envOwned := envKeys[t.Key]; envOwned {
					return &dispatch.UsageError{Message: t.Display + " diatur di server dan tidak bisa dihapus lewat chat. Minta pengelola server mengubah daftar pemilik bot."}
				}
			}
		}
		var applied []string
		err := oe.deps.Config.Update(func(fc *config.FileConfig) (err error) {
			applied, err = oe.deps.changeOwners(fc, targets, add)
			return err
		})
		if err != nil {
			switch {
			case errors.Is(err, errLastOwner):
				return &dispatch.UsageError{Message: "itu owner terakhir di config. hapusnya dibatalin biar bot ga kekunci."}
			case errors.Is(err, errOwnerListFull):
				return &dispatch.UsageError{Message: fmt.Sprintf("daftar owner udah mentok %d entri. rapikan dulu.", maxOwnerListEntries)}
			}
			return fmt.Errorf("%s: %w", cmd, err)
		}
		if len(applied) == 0 {
			// No change: honest usage outcome, never a fake success count.
			if add {
				return &dispatch.UsageError{Message: "udah ada semua di daftar owner, ga ada yang ditambah."}
			}
			return &dispatch.UsageError{Message: "ga ada yang cocok di daftar owner, ga ada yang dihapus."}
		}
		verb := "tambahin"
		if !add {
			verb = "hapus"
		}
		return replyText(ctx, cc, fmt.Sprintf("owner %s udah gua %s ya.", strings.Join(applied, ", "), verb))
	}
}

// changeOwners adds or removes owners in fc and returns who changed. It never
// leaves the bot without an owner.
func (d *Deps) changeOwners(fc *config.FileConfig, targets []ownerListEntry, add bool) (applied []string, err error) {
	existing := make(map[string]struct{}, len(fc.Owner))
	next := make([]string, 0, len(fc.Owner)+len(targets))
	for _, raw := range fc.Owner {
		key := ownerListKey(raw)
		if key == "" {
			// Preserve an entry the canonicalizer does not model
			// (a custom server) rather than dropping operator data.
			next = append(next, raw)
			continue
		}
		if _, dup := existing[key]; dup {
			continue
		}
		existing[key] = struct{}{}
		next = append(next, raw)
	}
	if add {
		for _, t := range targets {
			if _, dup := existing[t.Key]; dup {
				continue
			}
			if len(next) >= maxOwnerListEntries {
				return nil, errOwnerListFull
			}
			existing[t.Key] = struct{}{}
			next = append(next, t.Key)
			applied = append(applied, t.Display)
		}
	} else {
		drop := make(map[string]struct{}, len(targets))
		for _, t := range targets {
			drop[t.Key] = struct{}{}
		}
		kept := make([]string, 0, len(next))
		for _, raw := range next {
			key := ownerListKey(raw)
			if _, gone := drop[key]; gone && key != "" {
				continue
			}
			kept = append(kept, raw)
		}
		next = kept
		for _, t := range targets {
			if _, had := existing[t.Key]; had {
				applied = append(applied, t.Display)
			}
		}
		// Never persist an owner list that leaves ZERO *effective*
		// owners once BOT_OWNER_NUMBERS is also empty. Counting valid
		// canonical identities (not the raw slice length) is what makes
		// this correct when the file carries unmodeled junk entries.
		valid := 0
		for _, raw := range next {
			if ownerListKey(raw) != "" {
				valid++
			}
		}
		envValid := 0
		if d.Env != nil {
			for _, raw := range d.Env.BotOwnerNumbers {
				if ownerListKey(raw) != "" {
					envValid++
				}
			}
		}
		if valid == 0 && envValid == 0 {
			return nil, errLastOwner
		}
	}
	fc.Owner = next
	return applied, nil
}

// errLastOwner aborts an Update that would leave the bot with no owner.
var errLastOwner = errors.New("owner: refusing to remove the last owner")

// errOwnerListFull aborts an Update that would exceed the configured owner cap.
var errOwnerListFull = errors.New("owner: owner list would exceed the cap")

// ── .statistic / .stats ────────────────────────────────────────────────────
func (oe *operatorExtra) statsCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		uptime := "baru aja nyala"
		if oe.deps != nil && !oe.deps.StartedAt.IsZero() {
			uptime = formatDuration(time.Since(oe.deps.StartedAt))
		}
		var b strings.Builder
		cards := []string{uiCard("Statistik Bot",
			uiFact("Prosesor", fmt.Sprintf("%d inti", runtime.NumCPU())),
			uiFact("Tugas aktif", uiMetric(fmt.Sprint(runtime.NumGoroutine()))),
			uiFact("Lama aktif", uptime),
		), uiCard("Memori Proses",
			uiFact("Alokasi aktif", formatStatBytes(m.HeapAlloc)),
			uiFact("Ruang alokasi", formatStatBytes(m.HeapSys)),
			uiFact("Memori tumpukan", formatStatBytes(m.StackInuse)),
			uiFact("Total dari sistem", formatStatBytes(m.Sys)),
			uiFact("Pembersihan memori", fmt.Sprintf("%d kali", m.NumGC)),
		)}
		b.WriteString(uiJoin(cards...))
		return replyText(ctx, cc, b.String())
	}
}

// Show owner diagnostics as a single decimal unit, not raw sizes or file limits.
func formatStatBytes(v uint64) string {
	if v > 0 && v < 10000 {
		return "< 0,01 MB"
	}
	return uiMetric(fmt.Sprintf("%.2f", float64(v)/1e6)) + " MB"
}

// ── .offline / .online ─────────────────────────────────────────────────────
//
// v1 (owner.js:1639): .offline sets cfg.offline {reason, time, max:10} and
// resets the per-sender counter; .online removes it. This port persists exactly
// that shape through Manager.Update. The DM non-owner admission gate and the
// per-sender AI responder that READ this config are parent runtime scope - this
// command only writes the typed field, it does not fake the gate.

// offline reason length bound (bytes) so one frame cannot inflate config.
const (
	maxOfflineReasonBytes = 2000
	// offlineReplies is how often one person is told that the owner is away.
	offlineReplies = 10
)

func (oe *operatorExtra) offlineCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := requireOwner(cc); err != nil {
			return err
		}
		if oe.deps == nil || oe.deps.Config == nil {
			return &dispatch.UsageError{Message: "config-nya belum dimuat nih, mode offline ga bisa diubah sekarang."}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		reason := strings.TrimSpace(cc.Envelope.RawArgs)
		if reason == "" {
			reason = "ga diketahui"
		}
		if len(reason) > maxOfflineReasonBytes {
			return &dispatch.UsageError{Message: "alasannya kepanjangan. coba ringkas dulu ya."}
		}
		now := time.Now().UnixMilli()
		err := oe.deps.Config.Update(func(fc *config.FileConfig) error {
			fc.Cfg.Offline = &config.OfflineCfg{Reason: reason, Time: now, Max: offlineReplies}
			return nil
		})
		if err != nil {
			return fmt.Errorf("offline: %w", err)
		}
		return replyText(ctx, cc, uiCard("Offline", uiFact("alasan", reason)))
	}
}

func (oe *operatorExtra) onlineCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := requireOwner(cc); err != nil {
			return err
		}
		if oe.deps == nil || oe.deps.Config == nil {
			return &dispatch.UsageError{Message: "config-nya belum dimuat nih, mode offline ga bisa diubah sekarang."}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		err := oe.deps.Config.Update(func(fc *config.FileConfig) error {
			fc.Cfg.Offline = nil
			return nil
		})
		if err != nil {
			return fmt.Errorf("online: %w", err)
		}
		return replyText(ctx, cc, "botnya udah online lagi ya.")
	}
}

// ── .addlinkgc / .dellinkgc / .listlinkgc ──────────────────────────────────
//
// v1 (owner.js:1968/1994/2013): cfg.gcurl is the required-group invite list.
// This port edits RuntimeCfg.GCURLs through Manager.Update. Only
// https://chat.whatsapp.com/<code> links are accepted. The cfg.public
// "onlyjoingc" access mode that READS this list stays parent scope (Public is
// still a bool) - this command only maintains the list.

// maxGCURLs bounds the required-group list so one frame cannot inflate config.
const maxGCURLs = 32

// gcInviteLinkRe accepts a bare chat.whatsapp.com invite link, with or without
// a scheme, and requires a non-empty code. The query string is discarded.
var gcInviteLinkRe = regexp.MustCompile(`^(?:https?://)?chat\.whatsapp\.com/([A-Za-z0-9_-]+)(?:\?\S*)?$`)

// normalizeGCURL returns the canonical https form of one invite link, or "".
func normalizeGCURL(raw string) string {
	m := gcInviteLinkRe.FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return ""
	}
	return "https://chat.whatsapp.com/" + m[1]
}

// collectGCURLs gathers the distinct valid invite links from the envelope.
func collectGCURLs(env ingest.Envelope) []string {
	var out []string
	seen := make(map[string]struct{})
	add := func(raw string) {
		if link := normalizeGCURL(raw); link != "" {
			if _, dup := seen[link]; !dup {
				seen[link] = struct{}{}
				out = append(out, link)
			}
		}
	}
	for _, u := range env.URLs {
		add(u)
	}
	for _, arg := range env.Args {
		add(arg)
	}
	return out
}

// linkGCCmd handles both .addlinkgc and .dellinkgc; the envelope's typed
// command selects add vs delete.
func (oe *operatorExtra) linkGCCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		return oe.linkGCApply(ctx, cc)
	}
}

// linkGCApply handles both .addlinkgc and .dellinkgc (distinguished by command).
func (oe *operatorExtra) linkGCApply(ctx context.Context, cc *dispatch.CommandContext) error {
	if err := requireOwner(cc); err != nil {
		return err
	}
	if oe.deps == nil || oe.deps.Config == nil {
		return &dispatch.UsageError{Message: "config-nya belum dimuat nih, daftar tautan grup ga bisa diubah sekarang."}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	adding := strings.EqualFold(cc.Envelope.Command, "addlinkgc")
	prefix := menuPrefix(cc.Envelope.Prefix)
	usage := usageText("Tambah atau hapus undangan grup.",
		[]string{prefix + "addlinkgc https://chat.whatsapp.com/xxxx", prefix + "dellinkgc 1", prefix + "listlinkgc"}, nil)
	links := collectGCURLs(cc.Envelope)
	number := 0
	if !adding && len(links) == 0 {
		number, _ = strconv.Atoi(strings.Join(cc.Envelope.Args, ""))
	}
	if len(links) == 0 && number == 0 {
		return &dispatch.UsageError{Message: usage}
	}
	applied, err := oe.deps.changeGroupLinks("", adding, links, number)
	if err != nil {
		if errors.Is(err, errGCURLFull) {
			return &dispatch.UsageError{Message: fmt.Sprintf("daftar tautan grup udah mentok %d. hapus dulu.", maxGCURLs)}
		}
		return fmt.Errorf("linkgc: %w", err)
	}
	if len(applied) == 0 {
		if adding {
			return &dispatch.UsageError{Message: "tautannya udah ada semua di daftar, ga ada yang ditambah."}
		}
		return &dispatch.UsageError{Message: "undangannya ga ada di daftar. cek nomornya di " + uiCommand(prefix+"listlinkgc") + " ya."}
	}
	verb := "tambahin"
	if !adding {
		verb = "hapus"
	}
	cc.MarkEffect()
	return replyText(ctx, cc, fmt.Sprintf("%d tautan grup udah gua %s ya.", len(applied), verb))
}

// changeGroupLinks adds links, or removes links or the entry at number
// (1-based), and returns what changed.
func (dp *Deps) changeGroupLinks(origin string, adding bool, links []string, number int) ([]string, error) {
	var applied []string
	err := dp.Config.UpdateFrom(origin, 0, func(fc *config.FileConfig) error {
		cur := fc.Cfg.GCURLs
		if adding {
			existing := make(map[string]struct{}, len(cur))
			next := make([]string, 0, len(cur)+len(links))
			for _, l := range cur {
				if n := normalizeGCURL(l); n != "" {
					if _, dup := existing[n]; !dup {
						existing[n] = struct{}{}
						next = append(next, n)
					}
					continue
				}
				next = append(next, l) // preserve an unrecognized entry
			}
			for _, l := range links {
				if _, dup := existing[l]; dup {
					continue
				}
				if len(next) >= maxGCURLs {
					return errGCURLFull
				}
				existing[l] = struct{}{}
				next = append(next, l)
				applied = append(applied, l)
			}
			fc.Cfg.GCURLs = next
			return nil
		}
		if number != 0 {
			if number < 1 || number > len(cur) {
				return nil
			}
			applied = append(applied, cur[number-1])
			fc.Cfg.GCURLs = slices.Delete(slices.Clone(cur), number-1, number)
			return nil
		}
		drop := make(map[string]struct{}, len(links))
		for _, l := range links {
			drop[l] = struct{}{}
		}
		kept := make([]string, 0, len(cur))
		for _, l := range cur {
			n := normalizeGCURL(l)
			if _, gone := drop[n]; gone && n != "" {
				continue
			}
			kept = append(kept, l)
		}
		for _, l := range links {
			for _, had := range cur {
				if normalizeGCURL(had) == l {
					applied = append(applied, l)
					break
				}
			}
		}
		fc.Cfg.GCURLs = kept
		return nil
	})
	return applied, err
}

func (oe *operatorExtra) listLinkGCCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		empty := "belum ada tautan grup nih.\n\nkalau mau nambahin, ketik " + uiCommand(menuPrefix(cc.Envelope.Prefix)+"addlinkgc <tautan>") + " ya."
		if err := requireOwner(cc); err != nil {
			return err
		}
		if oe.deps == nil || oe.deps.Config == nil {
			return &dispatch.UsageError{Message: "config-nya belum dimuat nih, ga bisa baca daftar tautan sekarang."}
		}
		snap := oe.deps.Config.Snapshot()
		if snap == nil || len(snap.Cfg.GCURLs) == 0 {
			return replyText(ctx, cc, "*Undangan Grup*\n\n"+empty)
		}
		return oe.deps.resultURLs(ctx, cc, "Undangan Grup", uiFact("Hapus undangan", uiCommand(menuPrefix(cc.Envelope.Prefix)+"dellinkgc <nomor>")), "Buka Undangan", snap.Cfg.GCURLs...)
	}
}

// errGCURLFull aborts an Update that would exceed the required-group cap.
var errGCURLFull = errors.New("linkgc: list would exceed the cap")

// ── .masuk / .join ─────────────────────────────────────────────────────────
//
// v1 (owner.js:2013) joins the group of a chat.whatsapp.com invite link via
// Exp.group.joinGroupViaInvite. The link->code conversion is owner-requested
// only: .masuk joins exactly the group the owner names, never the 32
// cfg.gcurl entries automatically.

// GroupJoiner is the command-local native join seam, asserted on the already
// wired Deps.GroupLister (one waAdapter satisfies it). The live implementation
// lives in a NEW parent-owned app file.
type GroupJoiner interface {
	// JoinGroupByInvite joins the group for a chat.whatsapp.com invite code,
	// returning the joined group JID.
	JoinGroupByInvite(ctx context.Context, inviteCode string) (groupJID string, err error)
}

// groupJoinerOf resolves the live join transport from GroupLister.
func groupJoinerOf(d *Deps) GroupJoiner {
	if d == nil || d.GroupLister == nil {
		return nil
	}
	j, _ := d.GroupLister.(GroupJoiner)
	return j
}

func (oe *operatorExtra) joinCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		prefix := menuPrefix(cc.Envelope.Prefix)
		usage := usageText("Masuk grup lewat tautan undangan.",
			[]string{prefix + "masuk https://chat.whatsapp.com/xxxx"}, []string{prefix + "join https://chat.whatsapp.com/xxxx"})
		if err := requireOwner(cc); err != nil {
			return err
		}
		env := cc.Envelope
		raw := ""
		if len(env.URLs) > 0 {
			raw = env.URLs[0]
		} else if len(env.Args) > 0 {
			raw = env.Args[0]
		}
		code := gcInviteCode(raw)
		if code == "" {
			return &dispatch.UsageError{Message: usage}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if cc.Reply == nil {
			return &dispatch.UsageError{Message: "pengirim pesannya" + NotReady}
		}
		joiner := groupJoinerOf(oe.deps)
		if joiner == nil {
			return &dispatch.UsageError{Message: "koneksi WhatsApp-nya" + NotReady}
		}
		if _, err := joiner.JoinGroupByInvite(ctx, code); err != nil {
			return fmt.Errorf("masuk: %w", err)
		}
		return replyText(ctx, cc, "undangan grupnya udah diterima ya.")
	}
}

// gcInviteCode extracts and validates the bare invite code from a
// chat.whatsapp.com link, or "" when it is not one.
func gcInviteCode(raw string) string {
	m := gcInviteLinkRe.FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return ""
	}
	return m[1]
}

// ── .reaction family ───────────────────────────────────────────────────────

func (oe *operatorExtra) reactionMenuCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		return replyText(ctx, cc, reactionMenuText)
	}
}

// ── .hextorgba / .rgbatohex / .change ──────────────────────────────────────

func (oe *operatorExtra) hexColorCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		prefix := menuPrefix(cc.Envelope.Prefix)
		usage := usageText("Ubah kode warna HEX dan RGBA.",
			[]string{prefix + "hextorgba #ff5733"}, []string{prefix + "rgbatohex rgba(255,87,51,1)"})
		args := strings.TrimSpace(cc.Envelope.RawArgs)
		if args == "" {
			return &dispatch.UsageError{Message: usage}
		}
		if strings.Contains(strings.ToLower(args), "rgb") {
			out, err := rgbaToHex(args)
			if err != nil {
				return &dispatch.UsageError{Message: err.Error()}
			}
			return replyText(ctx, cc, out)
		}
		out, err := hexToRgba(args, prefix)
		if err != nil {
			return &dispatch.UsageError{Message: err.Error()}
		}
		return replyText(ctx, cc, out)
	}
}

// rgbaToHex converts "rgba(r, g, b, a)" to #rrggbb(/#rrggbbaa). Components are
// parsed numerically with explicit 0..255 / 0..1 bounds.
func rgbaToHex(args string) (string, error) {
	m := regexp.MustCompile(`\(([^)]*)\)`).FindStringSubmatch(args)
	if m == nil {
		return "", &dispatch.UsageError{Message: "formatnya belum bener nih. contoh: rgba(255,87,51,1)"}
	}
	parts := strings.Split(m[1], ",")
	if len(parts) != 4 && len(parts) != 3 {
		return "", &dispatch.UsageError{Message: "formatnya belum bener nih. contoh: rgba(255,87,51,1)"}
	}
	components := make([]int, 3)
	for i := 0; i < 3; i++ {
		n, err := strconv.Atoi(strings.TrimSpace(parts[i]))
		if err != nil || n < 0 || n > 255 {
			return "", &dispatch.UsageError{Message: "komponen RGB-nya harus angka 0-255 ya."}
		}
		components[i] = n
	}
	alpha := 1.0
	if len(parts) == 4 {
		a, err := strconv.ParseFloat(strings.TrimSpace(parts[3]), 64)
		if err != nil || math.IsNaN(a) || math.IsInf(a, 0) || a < 0 || a > 1 {
			return "", &dispatch.UsageError{Message: "alpha-nya harus angka 0-1 ya."}
		}
		alpha = a
	}
	hex := fmt.Sprintf("#%02x%02x%02x", components[0], components[1], components[2])
	if alpha < 1 {
		hex += fmt.Sprintf("%02x", int(alpha*255+0.5))
	}
	return hex, nil
}

// hexToRgba converts #rrggbb/#rrggbbaa to "rgba(r, g, b, a)". Non-hex noise is
// stripped like v1; the remaining length must be exactly 6 or 8.
func hexToRgba(args string, prefixes ...string) (string, error) {
	prefix := "."
	if len(prefixes) > 0 {
		prefix = menuPrefix(prefixes[0])
	}
	badFormat := &dispatch.UsageError{Message: "formatnya belum bener nih. contoh: " + uiCommand(prefix+"hextorgba #ff5733")}
	var b strings.Builder
	for _, r := range args {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F') {
			b.WriteRune(r)
		}
	}
	hex := b.String()
	if len(hex) != 6 && len(hex) != 8 {
		return "", badFormat
	}
	r, err1 := strconv.ParseUint(hex[0:2], 16, 8)
	g, err2 := strconv.ParseUint(hex[2:4], 16, 8)
	bl, err3 := strconv.ParseUint(hex[4:6], 16, 8)
	if err1 != nil || err2 != nil || err3 != nil {
		return "", badFormat
	}
	alpha := 1.0
	if len(hex) == 8 {
		a, err := strconv.ParseUint(hex[6:8], 16, 8)
		if err != nil {
			return "", badFormat
		}
		alpha = float64(a) / 255
	}
	return fmt.Sprintf("rgba(%d, %d, %d, %.2f)", r, g, bl, alpha), nil
}

// ── .getchid family ────────────────────────────────────────────────────────

// parseChannelURL validates a whatsapp.com/channel link and returns its path
// segments after "channel": [channel, <invite>, (<msg>)]. Only https
// whatsapp.com on the default port with no credentials is accepted, exactly 2
// or 3 segments are allowed, and any query is discarded (never echoed) - so a
// lookalike link, a userinfo trick, or a high-port redirect can never drive a
// live newsletter lookup.
func parseChannelURL(raw string) ([]string, bool) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" {
		return nil, false
	}
	if u.User != nil || u.Port() != "" {
		return nil, false
	}
	switch strings.ToLower(u.Host) {
	case "whatsapp.com", "www.whatsapp.com":
	default:
		return nil, false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 2 && len(parts) != 3 {
		return nil, false
	}
	if parts[0] != "channel" {
		return nil, false
	}
	invite := parts[1]
	if invite == "" || len(invite) > 128 {
		return nil, false
	}
	for _, r := range invite {
		if r != '-' && r != '_' && (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') {
			return nil, false
		}
	}
	if len(parts) == 3 {
		if _, err := strconv.Atoi(parts[2]); err != nil {
			return nil, false
		}
	}
	return parts, true
}

func (oe *operatorExtra) newsletterInfoCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		prefix := menuPrefix(cc.Envelope.Prefix)
		usage := usageText("Lihat info saluran dari tautannya.",
			[]string{prefix + "getchid https://whatsapp.com/channel/xxxx"},
			[]string{prefix + "getchannelid ...", prefix + "getsaluranid ...", prefix + "getidsaluran ..."})
		env := cc.Envelope
		var link string
		if len(env.URLs) > 0 {
			link = env.URLs[0]
		} else {
			link = strings.TrimSpace(env.RawArgs)
		}
		parts, ok := parseChannelURL(link)
		if !ok {
			if strings.TrimSpace(env.RawArgs) == "" {
				return &dispatch.UsageError{Message: usage}
			}
			return &dispatch.UsageError{Message: "tautan channel-nya ga valid. pakai tautan https://whatsapp.com/channel/xxxx"}
		}
		// Canceled admission / missing reply surface is refused before the
		// live client is touched.
		if err := ctx.Err(); err != nil {
			return err
		}
		if cc.Reply == nil {
			return &dispatch.UsageError{Message: "pengirim pesannya" + NotReady}
		}
		transport, ok := newsletterTransport(oe.deps, cc)
		if !ok {
			return &dispatch.UsageError{Message: "koneksi WhatsApp-nya" + NotReady}
		}
		info, err := transport.NewsletterInfoByInvite(ctx, parts[1])
		if err != nil {
			return fmt.Errorf("getchid: %w", err)
		}
		return replyText(ctx, cc, renderNewsletterInfo(info))
	}
}

func newsletterReactionLabel(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "all":
		return "Semua emoji"
	case "basic":
		return "Emoji dasar"
	case "none":
		return "Nonaktif"
	case "blocklist":
		return "Sebagian emoji diblokir"
	}
	return "Tidak diketahui"
}

func renderNewsletterInfo(info NewsletterInfo) string {
	status := "Belum terverifikasi"
	if info.Verified {
		status = "Terverifikasi"
	}
	created := "-"
	if !info.CreatedAt.IsZero() {
		created = uiDate(info.CreatedAt.Format(time.RFC3339))
	}
	card := uiCard("Kanal WhatsApp",
		uiFact("ID", orDash(boundRunes(info.JID, 128))),
		uiFact("Nama", orDash(boundRunes(info.Name, 256))),
		uiFact("Status", status),
		uiFact("Pengikut", uiMetric(fmt.Sprint(info.Subscribers))),
		uiFact("Kode undangan", orDash(boundRunes(info.InviteCode, 128))),
		uiFact("Nama pengguna", orDash(boundRunes(info.Handle, 128))),
		uiFact("Reaksi", newsletterReactionLabel(info.ReactionCodes)),
		uiFact("Dibuat pada", created),
	)
	text := card
	if desc := strings.TrimSpace(boundRunes(info.Description, waTextCapRunes)); desc != "" {
		text = uiJoin(card, uiBold("Deskripsi")+"\n"+desc)
	}
	// The description alone may already be waTextCapRunes, so the assembled
	// card is clamped once more to the same ceiling.
	return boundRunes(text, waTextCapRunes)
}

// ── .rch ───────────────────────────────────────────────────────────────────

// newsletterDefaultEmoji is v1's fallback list first element when the args
// carry no emoji.
const newsletterDefaultEmoji = "\U0001F602"

func (oe *operatorExtra) newsletterReactCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		prefix := menuPrefix(cc.Envelope.Prefix)
		usage := usageText("Beri reaksi ke pesan saluran.",
			[]string{prefix + "rch https://whatsapp.com/channel/xxxx/12345 "}, nil)
		env := cc.Envelope
		if len(env.URLs) == 0 || strings.TrimSpace(env.RawArgs) == "" {
			return &dispatch.UsageError{Message: usage}
		}
		parts, ok := parseChannelURL(env.URLs[0])
		if !ok || len(parts) != 3 {
			return &dispatch.UsageError{Message: "tautan channel-nya ga valid. pakai tautan pesan: https://whatsapp.com/channel/<id>/<message-id>"}
		}
		serverID, err := strconv.Atoi(parts[2])
		if err != nil || serverID <= 0 {
			return &dispatch.UsageError{Message: "message id channel harus angka. contoh: https://whatsapp.com/channel/xxxx/12345"}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if cc.Reply == nil {
			return &dispatch.UsageError{Message: "pengirim pesannya" + NotReady}
		}
		transport, ok := newsletterTransport(oe.deps, cc)
		if !ok {
			return &dispatch.UsageError{Message: "koneksi WhatsApp-nya" + NotReady}
		}
		info, err := transport.NewsletterInfoByInvite(ctx, parts[1])
		if err != nil {
			return fmt.Errorf("rch: %w", err)
		}
		if info.JID == "" || !strings.HasSuffix(strings.ToLower(info.JID), "@newsletter") {
			return &dispatch.UsageError{Message: "info channel-nya belum kebaca dengan bener nih, coba lagi ya."}
		}
		emoji := firstEmoji(env.RawArgs)
		if emoji == "" {
			emoji = newsletterDefaultEmoji
		}
		if err := transport.NewsletterReact(ctx, info.JID, serverID, emoji); err != nil {
			return fmt.Errorf("rch: %w", err)
		}
		return replyText(ctx, cc, "udah react "+emoji+" ya.")
	}
}

// firstEmoji returns the first emoji-shaped rune in s. v1 used the
// Emoji_Presentation/Extended_Pictographic Unicode properties, which Go's RE2
// regexp does not expose; this bounded range scan is the practical equivalent.
func firstEmoji(s string) string {
	for _, r := range s {
		if isEmojiRune(r) {
			return string(r)
		}
	}
	return ""
}

func isEmojiRune(r rune) bool {
	switch {
	case r >= 0x1F000 && r <= 0x1FAFF, // pictographs, emoticons, symbols
		r >= 0x1F1E6 && r <= 0x1F1FF, // flags
		r >= 0x2600 && r <= 0x27BF,   // misc symbols + dingbats
		r >= 0x2B00 && r <= 0x2BFF,
		r >= 0x2300 && r <= 0x23FF,
		r >= 0x25A0 && r <= 0x25FF,
		r == 0x2764:
		return true
	}
	return false
}
