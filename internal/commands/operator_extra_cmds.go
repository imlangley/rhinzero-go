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
//   - .cekapikey renders a whitelist of usage/limit metrics only; the key and
//     any unlisted provider field never reach the reply.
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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/mention"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// maxKeyCheckerResponse bounds the key-checker body (a small usage report).
const maxKeyCheckerResponse = 256 << 10

// Key-checker render bounds: a hostile/odd provider response cannot inflate the
// reply or smuggle a giant string. Feature count and every rendered string are
// capped, and the configured key is redacted from ALL rendered text.
const (
	maxKeyCheckerFeatures = 64
	maxKeyCheckerString   = 256
)

// errKeyCheckerShape is the generic, non-echoing cause for a malformed
// key-checker response: the raw provider body (which may echo the key) is never
// embedded in the error.
var errKeyCheckerShape = errors.New("cekapikey: invalid key-checker response")

// reactionMenuText is v1 toolkit/set/locale/id.js Data.infos.reaction.menu
// verbatim (emoji escapes kept so the source file stays ASCII-safe).
const reactionMenuText = "*reaction command*\n\n" +
	"sticker: \U0001F5A8\uFE0F \U0001F5BC\uFE0F \U0001F933\n" +
	"hapus: \u274C \U0001F5D1\n" +
	"kick: \U0001F9B5 \U0001F9B6\n" +
	"play audio: \U0001F3B5 \U0001F3B6 \U0001F3A7 \u25B6\uFE0F\n" +
	"download: \u2B07\uFE0F \U0001F4E5\n" +
	"screenshot: \U0001F4F8 \U0001F4F7\n" +
	"ai: \U0001F50D \U0001F50E\n" +
	"tts: \U0001F508 \U0001F509 \U0001F50A \U0001F399\uFE0F \U0001F3A4\n" +
	"translate: \U0001F194 \U0001F310\n" +
	"upload: \U0001F517 \U0001F4CE \U0001F3F7\uFE0F \u2B06\uFE0F \U0001F4E4\n" +
	"burik/blur: \U0001F9F1 \U0001F32B\n\n" +
	"react aja ke pesan orang pake emoji di atas."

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
	deps       *Deps
	fetchKeyed func(ctx context.Context, rawURL string, maxBytes int64) ([]byte, error)
}

func newOperatorExtra(deps *Deps) *operatorExtra {
	return &operatorExtra{deps: deps, fetchKeyed: operatorGetKeyed}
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
			Description: "Cek pemakaian API key xterm (owner)",
			Handler:     oe.apiKeyCmd()},
		{Name: "update", Category: "owner", OwnerOnly: true,
			Description: "Update remote sudah dimatikan permanen",
			Handler:     oe.updateCmd()},
		{Name: "reloadevents", Category: "owner", OwnerOnly: true,
			Description: "Tidak ada hot-reload di build Go",
			Handler:     oe.reloadEventsCmd()},
		{Name: "getcmd", Aliases: []string{"getevents"}, Category: "owner", OwnerOnly: true,
			Description: "Metadata registry command (owner)",
			Handler:     oe.getCmdCmd()},
		{Name: "aidiag", Category: "owner", OwnerOnly: true, PrivateOnly: true,
			Description: "Diagnostik AI runtime (owner, DM)",
			Handler:     oe.aiDiagCmd()},
		{Name: "setpp", Category: "owner", OwnerOnly: true,
			Description: "Set foto profil bot dari gambar (owner)",
			Handler:     oe.setProfilePhotoCmd()},
		{Name: "addowner", Category: "owner", OwnerOnly: true,
			Description: "Tambah owner dari mention/nomor (owner)",
			Handler:     oe.ownerListCmd(true)},
		{Name: "delowner", Category: "owner", OwnerOnly: true,
			Description: "Hapus owner dari mention/nomor (owner)",
			Handler:     oe.ownerListCmd(false)},
		{Name: "statistic", Aliases: []string{"stats"}, Category: "utility",
			Description: "Memori & uptime runtime bot",
			Handler:     oe.statsCmd()},
		{Name: "offline", Category: "owner", OwnerOnly: true,
			Description: "Set bot mode offline DM (owner)",
			Handler:     oe.offlineCmd()},
		{Name: "online", Category: "owner", OwnerOnly: true,
			Description: "Balikin bot online (owner)",
			Handler:     oe.onlineCmd()},
		{Name: "addlinkgc", Aliases: []string{"dellinkgc"}, Category: "owner", OwnerOnly: true,
			Description: "Tambah/hapus link grup wajib (owner)",
			Handler:     oe.linkGCCmd()},
		{Name: "listlinkgc", Category: "owner", OwnerOnly: true,
			Description: "Daftar link grup wajib (owner)",
			Handler:     oe.listLinkGCCmd()},
		{Name: "masuk", Aliases: []string{"join"}, Category: "owner", OwnerOnly: true,
			Description: "Join grup dari link undangan (owner)",
			Handler:     oe.joinCmd()},
		{Name: "reaction", Aliases: []string{"menureaction", "reactionmenu"}, Category: "utility",
			Description: "Panduan reaction command",
			Handler:     oe.reactionMenuCmd()},
		{Name: "hextorgba", Aliases: []string{"rgbatohex", "change"}, Category: "utility",
			Description: "Konversi hex <-> rgba",
			Handler:     oe.hexColorCmd()},
		{Name: "getchid", Aliases: []string{"getchannelid", "getsaluranid", "getidsaluran"}, Category: "utility",
			Description: "Info channel dari link undangan",
			Handler:     oe.newsletterInfoCmd()},
		{Name: "rch", Category: "utility",
			Description: "React ke pesan channel",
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
		return &dispatch.UsageError{Message: "command ini khusus owner bot"}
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
	const usage = "reply/attach gambar untuk foto profil bot: `.setpp`"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := requireOwner(cc); err != nil {
			return err
		}
		if oe == nil || oe.deps == nil {
			return &dispatch.UsageError{Message: "deps belum siap"}
		}
		setter := ownProfilePhotoSetter(oe, cc)
		if setter == nil {
			return &dispatch.UsageError{Message: "adapter WA belum siap - set foto profil butuh koneksi WA aktif"}
		}
		if cc.Reply == nil {
			return &dispatch.UsageError{Message: "reply channel belum siap, coba lagi sebentar."}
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
			" foto profil berhasil diubah")
	}
}

// ── .cekapikey ─────────────────────────────────────────────────────────────

// keyCheckerFeature is one entry of res.data.features.
type keyCheckerFeature struct {
	Max int `json:"max"`
	Use int `json:"use"`
	Hit int `json:"hit"`
}

// keyCheckerData carries only the metrics v1 renders. Nothing else in the
// provider response - in particular the API key - is ever decoded or stored.
type keyCheckerData struct {
	Limit      int    `json:"limit"`
	Usage      int    `json:"usage"`
	TotalHit   int    `json:"totalHit"`
	Remaining  int    `json:"remaining"`
	Reset      string `json:"reset"`
	Expired    string `json:"expired"`
	IsExpired  bool   `json:"isExpired"`
	ResetEvery struct {
		Format struct {
			Days    int `json:"days"`
			Hours   int `json:"hours"`
			Minutes int `json:"minutes"`
			Seconds int `json:"seconds"`
		} `json:"format"`
	} `json:"resetEvery"`
	Features map[string]keyCheckerFeature `json:"features"`
}

// keyCheckerDataFrom decodes only the whitelisted fields, accepting a number
// sent as a JSON string. v1 rendered whatever it received; a strict struct made
// a shape change look like an invalid key.
func keyCheckerDataFrom(body []byte) (keyCheckerData, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return keyCheckerData{}, errKeyCheckerShape
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(top["data"], &m); err != nil {
		return keyCheckerData{}, errKeyCheckerShape
	}
	var d keyCheckerData
	d.Limit = jsonInt(m["limit"])
	d.Usage = jsonInt(m["usage"])
	d.TotalHit = jsonInt(m["totalHit"])
	d.Remaining = jsonInt(m["remaining"])
	d.Reset = jsonString(m["reset"])
	d.Expired = jsonString(m["expired"])
	d.IsExpired = jsonBool(m["isExpired"])
	var every map[string]json.RawMessage
	if json.Unmarshal(m["resetEvery"], &every) == nil {
		var format map[string]json.RawMessage
		if json.Unmarshal(every["format"], &format) == nil {
			d.ResetEvery.Format.Days = jsonInt(format["days"])
			d.ResetEvery.Format.Hours = jsonInt(format["hours"])
			d.ResetEvery.Format.Minutes = jsonInt(format["minutes"])
			d.ResetEvery.Format.Seconds = jsonInt(format["seconds"])
		}
	}
	var features map[string]map[string]json.RawMessage
	if json.Unmarshal(m["features"], &features) == nil && len(features) > 0 {
		d.Features = make(map[string]keyCheckerFeature, len(features))
		for name, f := range features {
			d.Features[name] = keyCheckerFeature{
				Max: jsonInt(f["max"]), Use: jsonInt(f["use"]), Hit: jsonInt(f["hit"]),
			}
		}
	}
	return d, nil
}

// jsonInt accepts a JSON number or a numeric string; anything else is zero.
func jsonInt(raw json.RawMessage) int {
	if len(raw) == 0 {
		return 0
	}
	var n int
	if err := json.Unmarshal(raw, &n); err == nil {
		return n
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if v, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			return v
		}
	}
	return 0
}

// jsonString accepts a JSON string or a bare number.
func jsonString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err == nil {
		return n.String()
	}
	return ""
}

// jsonBool accepts a JSON bool or its "true"/"false" string form.
func jsonBool(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return b
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		v, err := strconv.ParseBool(strings.TrimSpace(s))
		return err == nil && v
	}
	return false
}

func (oe *operatorExtra) apiKeyCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := requireOwner(cc); err != nil {
			return err
		}
		// Canceled admission or a missing reply surface is checked BEFORE the
		// keyed fetch: no request is issued that could not be answered.
		if err := ctx.Err(); err != nil {
			return err
		}
		if cc == nil || cc.Reply == nil {
			return &dispatch.UsageError{Message: "reply channel belum siap, coba lagi sebentar."}
		}
		// Reuse the shared xterm resolver: an explicitly typed arg wins, then
		// XTERM_API_KEY env, then config.json api.xterm.key.
		base, configured, _ := (&utilRegistry{deps: oe.deps}).xterm()
		key := strings.TrimSpace(cc.Envelope.RawArgs)
		if key == "" {
			key = strings.TrimSpace(configured)
		}
		if key == "" {
			return &dispatch.UsageError{Message: "XTERM_API_KEY belum dikonfigurasi dan ga ada key yang diketik. contoh: .cekapikey <key>"}
		}
		api := base + "/api/tools/key-checker?key=" + url.QueryEscape(key)
		body, err := oe.fetchKeyed(ctx, api, maxKeyCheckerResponse)
		if err != nil {
			// Reuse the shared SSRF-pinned fetch; its errors never echo the
			// URL/key. Keep the cause so errors.Is still matches ctx.
			if cerr := ctx.Err(); cerr != nil {
				return cerr
			}
			return fmt.Errorf("cekapikey: %w", err)
		}
		d, err := keyCheckerDataFrom(body)
		if err != nil {
			// The raw provider body may echo the key; never wrap the decode
			// error into the reply.
			return errKeyCheckerShape
		}
		if d.Limit == 0 && d.Usage == 0 && d.TotalHit == 0 && d.Remaining == 0 &&
			len(d.Features) == 0 && d.Reset == "" && d.Expired == "" {
			return &dispatch.UsageError{Message: "respons key-checker kosong, key-nya ga kebaca. cek lagi key/limitnya."}
		}
		return replyText(ctx, cc, renderKeyChecker(d, key))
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

// renderKeyChecker builds the v1 report from whitelisted metrics only. The key
// is redacted from every rendered string, including URL-escaped occurrences and
// the feature names; the whole card collapses to at most maxKeyCheckerFeatures
// feature rows with each field bounded.
func renderKeyChecker(d keyCheckerData, key string) string {
	status := "Aktif"
	expiry := "Belum kedaluwarsa"
	if d.IsExpired {
		status = "Kedaluwarsa"
		expiry = "Sudah kedaluwarsa"
	}
	summary := uiCard("API KEY",
		uiFact("Status API Key", status),
		uiFact("Batas Harian", fmt.Sprintf("%d hit", d.Limit)),
		uiFact("Penggunaan", fmt.Sprintf("%d hit", d.Usage)),
		uiFact("Total Hit", fmt.Sprintf("%d hit", d.TotalHit)),
		uiFact("Sisa Hit", fmt.Sprintf("%d hit", d.Remaining)),
	)
	reset := uiCard("RESET",
		uiFact("Waktu Reset", boundKeyString(d.Reset, key)),
		uiFact("Interval Reset", fmt.Sprintf("%d hari %d jam %d menit %d detik",
			d.ResetEvery.Format.Days, d.ResetEvery.Format.Hours,
			d.ResetEvery.Format.Minutes, d.ResetEvery.Format.Seconds)),
		uiFact("Berakhir Pada", boundKeyString(d.Expired, key)),
		uiFact("Status Kedaluwarsa", expiry),
	)
	names := make([]string, 0, len(d.Features))
	for name := range d.Features {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) > maxKeyCheckerFeatures {
		names = names[:maxKeyCheckerFeatures]
	}
	cards := []string{summary, reset}
	if len(names) > 0 {
		rows := make([]string, 0, len(names))
		for _, name := range names {
			f := d.Features[name]
			rows = append(rows, uiItem(fmt.Sprintf("%s: maks %d/hari, dipakai %d, total %d",
				boundKeyString(name, key), f.Max, f.Use, f.Hit)))
		}
		cards = append(cards, uiCard("FITUR", rows...))
	}
	cards = append(cards, uiNote("Gunakan API secara bijak dan sesuai batas penggunaan."))
	return uiJoin(cards...)
}

// operatorGetKeyed GETs a credential-bearing URL with the shared SSRF-pinned
// transport, capped body and a same-origin-only redirect policy: the key in
// the query can never be replayed to another host.
func operatorGetKeyed(ctx context.Context, rawURL string, maxBytes int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, httpTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := tools.ValidatePublicURL(ctx, rawURL, nil); err != nil {
		return nil, err
	}
	client := tools.NewPublicHTTPClient(nil)
	defer client.CloseIdleConnections()
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= tools.MaxRedirectHops {
			return fmt.Errorf("redirect chain exceeded %d hops", tools.MaxRedirectHops)
		}
		prev := via[len(via)-1]
		if !sameOrigin(prev.URL, req.URL) {
			return errors.New("keyed redirect refused: origin changed")
		}
		_, err := tools.ValidatePublicURL(req.Context(), req.URL.String(), nil)
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, errors.New("invalid request URL")
	}
	// The Go default UA is refused by some WAF paths; v1 sent a bot UA and
	// expected JSON, so match it before parsing the payload.
	req.Header.Set("User-Agent", "rhinzero-bot/1.0")
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch: %w", sanitizeFetchError(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	out, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read: %w", err)
	}
	if int64(len(out)) > maxBytes {
		return nil, fmt.Errorf("response exceeded %d bytes", maxBytes)
	}
	return out, nil
}

// ── .update / .reloadevents ────────────────────────────────────────────────

func (oe *operatorExtra) updateCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := requireOwner(cc); err != nil {
			return err
		}
		// v1 disabled remote updates permanently; nothing is ever fetched or
		// executed here.
		return &dispatch.UsageError{Message: "fitur update remote udah dimatiin permanen. deploy/update manual aja biar aman."}
	}
}

func (oe *operatorExtra) reloadEventsCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := requireOwner(cc); err != nil {
			return err
		}
		// Go registers command handlers once at boot; there is no JS event
		// module to reload. Never fake a reload.
		return &dispatch.UsageError{Message: "build Go ga punya hot-reload event handler. restart layanan buat nerapin perubahan command."}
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
			return &dispatch.UsageError{Message: "ambil metadata command apa? contoh: .getcmd menu"}
		}
		if oe.deps == nil || oe.deps.Router == nil {
			return &dispatch.UsageError{Message: "registry command belum siap, coba lagi sebentar."}
		}
		route, ok := oe.deps.Router.Lookup(arg)
		if !ok {
			// A miss is a usage outcome, not a fake "found" count.
			return &dispatch.UsageError{Message: fmt.Sprintf("command %q ga ada di registry Go.", arg)}
		}
		s := route.Spec
		aliases := "-"
		if len(s.Aliases) > 0 {
			aliases = strings.Join(s.Aliases, ", ")
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Command: %s\n", s.Name)
		fmt.Fprintf(&b, "Alias: %s\n", aliases)
		fmt.Fprintf(&b, "Kategori: %s\n", orDash(s.Category))
		fmt.Fprintf(&b, "Deskripsi: %s\n", orDash(s.Description))
		fmt.Fprintf(&b, "OwnerOnly: %s\n", yesNo(s.OwnerOnly))
		fmt.Fprintf(&b, "AdminOnly: %s\n", yesNo(s.AdminOnly))
		fmt.Fprintf(&b, "BotAdmin: %s\n", yesNo(s.BotAdminRequired))
		fmt.Fprintf(&b, "GroupOnly: %s | PrivateOnly: %s\n", yesNo(s.GroupOnly), yesNo(s.PrivateOnly))
		b.WriteString("(metadata registry Go; bukan dump source v1)")
		return replyText(ctx, cc, b.String())
	}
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
	usage := usageText("atur daftar owner bot (config.json owner)",
		[]string{"." + cmd + " @user"}, []string{"." + cmd + " 628xxxxxxxxxx"})
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := requireOwner(cc); err != nil {
			return err
		}
		if oe.deps == nil || oe.deps.Config == nil {
			return &dispatch.UsageError{Message: "config belum dimuat, daftar owner ga bisa diubah sekarang."}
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
					return &dispatch.UsageError{Message: t.Display + " di-set dari BOT_OWNER_NUMBERS, ga bisa dihapus lewat command. ubah env-nya."}
				}
			}
		}
		var applied []string
		err := oe.deps.Config.Update(func(fc *config.FileConfig) error {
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
						return errOwnerListFull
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
				if oe.deps.Env != nil {
					for _, raw := range oe.deps.Env.BotOwnerNumbers {
						if ownerListKey(raw) != "" {
							envValid++
						}
					}
				}
				if valid == 0 && envValid == 0 {
					return errLastOwner
				}
			}
			fc.Owner = next
			return nil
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
		verb := "ditambahkan"
		if !add {
			verb = "dihapus"
		}
		return replyText(ctx, cc, fmt.Sprintf("berhasil %s owner %s!", verb,
			strings.Join(applied, ", ")))
	}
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
		cards := []string{uiCard("STATISTIK BOT",
			uiFact("Go", runtime.Version()),
			uiFact("CPU", fmt.Sprintf("%d core", runtime.NumCPU())),
			uiFact("Goroutine", fmt.Sprintf("%d", runtime.NumGoroutine())),
			uiFact("Uptime", uptime),
		), uiCard("MEMORI PROSES",
			uiFact("Heap Alloc", formatStatBytes(m.HeapAlloc)),
			uiFact("Heap Sys", formatStatBytes(m.HeapSys)),
			uiFact("Stack Inuse", formatStatBytes(m.StackInuse)),
			uiFact("Sys", formatStatBytes(m.Sys)),
			uiFact("GC", fmt.Sprintf("%d kali", m.NumGC)),
		)}
		b.WriteString(uiJoin(cards...))
		return replyText(ctx, cc, b.String())
	}
}

// formatStatBytes mirrors v1 toolkit/func/format.js formatBytes.
func formatStatBytes(v uint64) string {
	const k = 1024
	switch {
	case v < k:
		return fmt.Sprintf("%d B", v)
	case v < k*k:
		return fmt.Sprintf("%.2f KB", float64(v)/k)
	case v < k*k*k:
		return fmt.Sprintf("%.2f MB", float64(v)/(k*k))
	default:
		return fmt.Sprintf("%.2f GB", float64(v)/(k*k*k))
	}
}

// ── .offline / .online ─────────────────────────────────────────────────────
//
// v1 (owner.js:1639): .offline sets cfg.offline {reason, time, max:10} and
// resets the per-sender counter; .online removes it. This port persists exactly
// that shape through Manager.Update. The DM non-owner admission gate and the
// per-sender AI responder that READ this config are parent runtime scope - this
// command only writes the typed field, it does not fake the gate.

// offline reason length bound (bytes) so one frame cannot inflate config.
const maxOfflineReasonBytes = 2000

func (oe *operatorExtra) offlineCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := requireOwner(cc); err != nil {
			return err
		}
		if oe.deps == nil || oe.deps.Config == nil {
			return &dispatch.UsageError{Message: "config belum dimuat, mode offline ga bisa diubah sekarang."}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		reason := strings.TrimSpace(cc.Envelope.RawArgs)
		if reason == "" {
			reason = "Tidak diketahui"
		}
		if len(reason) > maxOfflineReasonBytes {
			return &dispatch.UsageError{Message: fmt.Sprintf("alasan offline kepanjangan (maks %d byte).", maxOfflineReasonBytes)}
		}
		now := time.Now().UnixMilli()
		err := oe.deps.Config.Update(func(fc *config.FileConfig) error {
			fc.Cfg.Offline = &config.OfflineCfg{Reason: reason, Time: now, Max: 10}
			return nil
		})
		if err != nil {
			return fmt.Errorf("offline: %w", err)
		}
		return replyText(ctx, cc, fmt.Sprintf("Sekarang *OFFLINE!*\n\n- Dengan alasan: %s", reason))
	}
}

func (oe *operatorExtra) onlineCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := requireOwner(cc); err != nil {
			return err
		}
		if oe.deps == nil || oe.deps.Config == nil {
			return &dispatch.UsageError{Message: "config belum dimuat, mode offline ga bisa diubah sekarang."}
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
		return replyText(ctx, cc, "Telah kembali online.")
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
		return &dispatch.UsageError{Message: "config belum dimuat, daftar link grup ga bisa diubah sekarang."}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	adding := strings.EqualFold(cc.Envelope.Command, "addlinkgc")
	usage := usageText("tambah link grup wajib",
		[]string{".addlinkgc https://chat.whatsapp.com/xxxx"},
		[]string{".dellinkgc https://chat.whatsapp.com/xxxx"})
	links := collectGCURLs(cc.Envelope)
	if len(links) == 0 {
		return &dispatch.UsageError{Message: usage + "\n(link harus https://chat.whatsapp.com/...)"}
	}
	var applied []string
	err := oe.deps.Config.Update(func(fc *config.FileConfig) error {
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
	if err != nil {
		if errors.Is(err, errGCURLFull) {
			return &dispatch.UsageError{Message: fmt.Sprintf("daftar link grup udah mentok %d. hapus dulu.", maxGCURLs)}
		}
		return fmt.Errorf("linkgc: %w", err)
	}
	if len(applied) == 0 {
		if adding {
			return &dispatch.UsageError{Message: "link-nya udah ada semua di daftar, ga ada yang ditambah."}
		}
		return &dispatch.UsageError{Message: "link-nya ga ada di daftar, ga ada yang dihapus."}
	}
	verb := "ditambahkan"
	if !adding {
		verb = "dihapus"
	}
	return replyText(ctx, cc, fmt.Sprintf("berhasil %s url:\n%s", verb,
		"- "+strings.Join(applied, "\n- ")))
}

func (oe *operatorExtra) listLinkGCCmd() dispatch.HandlerFunc {
	empty := "Tidak ada linkgroup yang tersedia!\n\n## *Jika anda ingin menambahkan linkgroup*\n- Ketik: `.addlinkgc linknya`"
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := requireOwner(cc); err != nil {
			return err
		}
		if oe.deps == nil || oe.deps.Config == nil {
			return &dispatch.UsageError{Message: "config belum dimuat, ga bisa baca daftar link sekarang."}
		}
		snap := oe.deps.Config.Snapshot()
		if snap == nil || len(snap.Cfg.GCURLs) == 0 {
			return replyText(ctx, cc, "*LIST LINK GROUP*\n\n"+empty)
		}
		links := make([]string, 0, len(snap.Cfg.GCURLs))
		for _, l := range snap.Cfg.GCURLs {
			links = append(links, "- "+l)
		}
		return replyText(ctx, cc, "*LIST LINK GROUP*\n\n"+strings.Join(links, "\n"))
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
	usage := usageText("join grup dari link undangan (owner)",
		[]string{".masuk https://chat.whatsapp.com/xxxx"}, []string{".join https://chat.whatsapp.com/xxxx"})
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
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
			return &dispatch.UsageError{Message: "reply channel belum siap, coba lagi sebentar."}
		}
		joiner := groupJoinerOf(oe.deps)
		if joiner == nil {
			return &dispatch.UsageError{Message: "adapter join grup belum siap, butuh koneksi WA aktif"}
		}
		if _, err := joiner.JoinGroupByInvite(ctx, code); err != nil {
			return fmt.Errorf("masuk: %w", err)
		}
		return replyText(ctx, cc, "invite grup diterima.")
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
	usage := usageText("rhin bakal ubah warna dari hex ke rgba atau sebaliknya",
		[]string{".hextorgba #ff5733"}, []string{".rgbatohex rgba(255,87,51,1)"})
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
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
		out, err := hexToRgba(args)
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
		return "", &dispatch.UsageError{Message: "Format salah! Contoh: rgba(255,87,51,1)"}
	}
	parts := strings.Split(m[1], ",")
	if len(parts) != 4 && len(parts) != 3 {
		return "", &dispatch.UsageError{Message: "Format salah! Contoh: rgba(255,87,51,1)"}
	}
	components := make([]int, 3)
	for i := 0; i < 3; i++ {
		n, err := strconv.Atoi(strings.TrimSpace(parts[i]))
		if err != nil || n < 0 || n > 255 {
			return "", &dispatch.UsageError{Message: "Komponen RGB harus angka 0-255."}
		}
		components[i] = n
	}
	alpha := 1.0
	if len(parts) == 4 {
		a, err := strconv.ParseFloat(strings.TrimSpace(parts[3]), 64)
		if err != nil || math.IsNaN(a) || math.IsInf(a, 0) || a < 0 || a > 1 {
			return "", &dispatch.UsageError{Message: "Alpha harus angka 0-1."}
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
func hexToRgba(args string) (string, error) {
	var b strings.Builder
	for _, r := range args {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F') {
			b.WriteRune(r)
		}
	}
	hex := b.String()
	if len(hex) != 6 && len(hex) != 8 {
		return "", &dispatch.UsageError{Message: "Format salah! Contoh: .hextorgba #ff5733"}
	}
	r, err1 := strconv.ParseUint(hex[0:2], 16, 8)
	g, err2 := strconv.ParseUint(hex[2:4], 16, 8)
	bl, err3 := strconv.ParseUint(hex[4:6], 16, 8)
	if err1 != nil || err2 != nil || err3 != nil {
		return "", &dispatch.UsageError{Message: "Format salah! Contoh: .hextorgba #ff5733"}
	}
	alpha := 1.0
	if len(hex) == 8 {
		a, err := strconv.ParseUint(hex[6:8], 16, 8)
		if err != nil {
			return "", &dispatch.UsageError{Message: "Format salah! Contoh: .hextorgba #ff5733"}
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
	usage := usageText("rhin bakal bantu ambil id channel dari link channel",
		[]string{".getchid https://whatsapp.com/channel/xxxx"},
		[]string{".getchannelid ...", ".getsaluranid ...", ".getidsaluran ..."})
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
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
			return &dispatch.UsageError{Message: "link channel-nya ga valid. pakai link https://whatsapp.com/channel/xxxx"}
		}
		// Canceled admission / missing reply surface is refused before the
		// live client is touched.
		if err := ctx.Err(); err != nil {
			return err
		}
		if cc.Reply == nil {
			return &dispatch.UsageError{Message: "reply channel belum siap, coba lagi sebentar."}
		}
		transport, ok := newsletterTransport(oe.deps, cc)
		if !ok {
			return &dispatch.UsageError{Message: "adapter newsletter belum siap, butuh koneksi WA aktif."}
		}
		info, err := transport.NewsletterInfoByInvite(ctx, parts[1])
		if err != nil {
			return fmt.Errorf("getchid: %w", err)
		}
		return replyText(ctx, cc, renderNewsletterInfo(info))
	}
}

func renderNewsletterInfo(info NewsletterInfo) string {
	status := "Tidak terverifikasi"
	if info.Verified {
		status = "Terverifikasi"
	}
	created := "-"
	if !info.CreatedAt.IsZero() {
		created = info.CreatedAt.In(time.FixedZone("WIB", 7*60*60)).Format("02/01/2006 15:04")
	}
	card := uiCard("KANAL",
		uiFact("ID", orDash(boundRunes(info.JID, 128))),
		uiFact("Nama", orDash(boundRunes(info.Name, 256))),
		uiFact("Status", status),
		uiFact("Pengikut", fmt.Sprintf("%d", info.Subscribers)),
		uiFact("Invite Code", orDash(boundRunes(info.InviteCode, 128))),
		uiFact("Handle", orDash(boundRunes(info.Handle, 128))),
		uiFact("Reaction Setting", orDash(boundRunes(info.ReactionCodes, 64))),
		uiFact("Dibuat Pada", created),
	)
	text := uiJoin(card, "Deskripsi:\n"+orDash(boundRunes(info.Description, waTextCapRunes)))
	// The description alone may already be waTextCapRunes, so the assembled
	// card is clamped once more to the same ceiling.
	return boundRunes(text, waTextCapRunes)
}

// ── .rch ───────────────────────────────────────────────────────────────────

// newsletterDefaultEmoji is v1's fallback list first element when the args
// carry no emoji.
const newsletterDefaultEmoji = "\U0001F602"

func (oe *operatorExtra) newsletterReactCmd() dispatch.HandlerFunc {
	usage := usageText("rhin bakal bantu react ke pesan channel",
		[]string{".rch https://whatsapp.com/channel/xxxx/12345 "}, nil)
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		if len(env.URLs) == 0 || strings.TrimSpace(env.RawArgs) == "" {
			return &dispatch.UsageError{Message: usage}
		}
		parts, ok := parseChannelURL(env.URLs[0])
		if !ok || len(parts) != 3 {
			return &dispatch.UsageError{Message: "link channel-nya ga valid. pakai link pesan: https://whatsapp.com/channel/<id>/<message-id>"}
		}
		serverID, err := strconv.Atoi(parts[2])
		if err != nil || serverID <= 0 {
			return &dispatch.UsageError{Message: "message id channel harus angka. contoh: https://whatsapp.com/channel/xxxx/12345"}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if cc.Reply == nil {
			return &dispatch.UsageError{Message: "reply channel belum siap, coba lagi sebentar."}
		}
		transport, ok := newsletterTransport(oe.deps, cc)
		if !ok {
			return &dispatch.UsageError{Message: "adapter newsletter belum siap, butuh koneksi WA aktif."}
		}
		info, err := transport.NewsletterInfoByInvite(ctx, parts[1])
		if err != nil {
			return fmt.Errorf("rch: %w", err)
		}
		if info.JID == "" || !strings.HasSuffix(strings.ToLower(info.JID), "@newsletter") {
			return &dispatch.UsageError{Message: "resolusi channel ga menghasilkan JID newsletter yang valid."}
		}
		emoji := firstEmoji(env.RawArgs)
		if emoji == "" {
			emoji = newsletterDefaultEmoji
		}
		if err := transport.NewsletterReact(ctx, info.JID, serverID, emoji); err != nil {
			return fmt.Errorf("rch: %w", err)
		}
		return replyText(ctx, cc, "react"+emoji+" sukses")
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
