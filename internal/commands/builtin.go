// Package commands wires the foundational user-facing commands (menu,
// about, profile/status card, pricing, affinity, owner .set shell, and
// .d/.del revoke) onto the dispatch Registry. Handlers are closures over a
// shared Deps snapshot; every registration happens once at boot — there is
// no per-invocation re-registration (the v1 hot-reload tax).
package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/botlabel"
	"github.com/imlangley/rhinzero-go/internal/buildinfo"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/media/document"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ephemeral"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// EphemeralOnSeconds is the v1 EPHEMERAL_ON_SECONDS on value.
const EphemeralOnSeconds = 86400

// Deps carries every service the builtin + domain commands need. Router is
// assigned by the boot shell right after Registry.Freeze, before the first
// dispatch. Media/group/AI/download fields are optional: commands degrade to
// usage hints when the live WhatsApp adapter (M5 shell) is absent, and every
// NULLABLE surface is an interface so tests fake it 100% offline.
type Deps struct {
	Router  *dispatch.Router
	Credits *credits.Service
	DB      *store.DB // shared app-data store (custom commands, audio data)
	Config  *config.Manager
	// BotLabels owns the bot's About and group tags; nil without WhatsApp.
	BotLabels    *botlabel.Service
	quoteAvatars quoteAvatars
	menuLeaves   menuLeafCache
	// Env carries the typed environment (provider key: TENOR_API_KEY) for the utility commands.
	Env *config.Env
	// RhinAPI is the one shared RhinAPI gateway client built once at boot from
	// RHINAPI_BASE_URL/RHINAPI_API_KEY. nil ⇒ lyrics is unconfigured.
	RhinAPI *rhinapi.Client
	// searchMem is the image search cursor shared by every search route.
	searchMem *searchMemory
	// RhinAPIPicker is the shared opaque picker for cached RhinAPI menus.
	// Constructed and registered by the boot shell; nil keeps domain offers
	// fail-closed rather than inventing a second picker.
	RhinAPIPicker *RhinAPIPicker
	// ProviderHTTPClient is a per-instance HTTP test seam for the utility/media
	// provider calls. nil keeps production clients unchanged. The URL publicness
	// check, redirect policy, body caps, MIME checks and key redaction stay real;
	// a custom transport must open no sockets (it bypasses the dial-time pin).
	ProviderHTTPClient *http.Client
	// ProviderLookup resolves the provider hosts those calls validate. nil keeps
	// the system resolver. It only changes how a host is resolved: every address
	// it returns still goes through the tools public-IP block list.
	ProviderLookup tools.LookupFunc
	// Tiers is cfg.cfg.affinity_tiers (custom XP ladder override).
	Tiers     map[string]int
	StartedAt time.Time

	// Media sends + download plumbing for sticker/image/voice commands
	// (nil ⇒ media commands answer with a usage hint).
	Media MediaMessenger
	// PackStore is the per-chat sticker cache. Broadcast uses it to restore the
	// audio track of a bot sound sticker: forwarding the quoted proto delivers
	// a silent sticker (observed live), while the cache still holds the exact
	// WebP (named by its FileSHA256) and the audio captured when the bot sent
	// it. nil ⇒ broadcast keeps the plain sticker forward.
	PackStore *pack.Store
	// DownloadMedia resolves one Envelope's attached/quoted media bytes.
	// nil ⇒ same usage-hint degradation.
	DownloadMedia DownloadMediaFunc
	// PrepareMedia uploads one picture, video or document once, so a broadcast
	// can send it to many chats.
	PrepareMedia func(ctx context.Context, kind, mime, name string, data []byte) (*waE2E.Message, error)
	// OnBroadcast hears that a batch moved on; nil skips it.
	OnBroadcast func(id string)
	// broadcasts is the send quota and running batches .bc shares with the panel.
	broadcasts *broadcastState
	// ViewOnceLookup resolves a quoted stanza id to the inbound view-once leaf
	// retained by the runtime. WhatsApp omits quoted view-once media, so a reply
	// needs this store. nil ⇒ only a quote that still carries its payload works.
	ViewOnceLookup func(ctx context.Context, chatJID, stanzaID string) (*waE2E.Message, error)
	// BotJID is the bot's own canonical user JID (group admin checks).
	BotJID string

	// AI plumbing for the M3 command family (nil ⇒ AI commands answer a
	// "AI belum dikonfigurasi" hint and refund).
	AI         *pel.Engine
	ImageEditP ai.ImageEditProvider
	// STT transcribes voice notes and audio; nil when RhinAI is not configured.
	STT ai.TranscribeProvider

	// GroupActionTransport drives the kick/promote/demote/link/photo calls
	// (nil ⇒ those sub-commands degrade to an "adapter belum siap" hint).
	GroupsTransport GroupActionTransport

	// GroupLister drives the read-only group surfaces (.listgc/.infogc/
	// .tagall/.hidetag/.leave). nil ⇒ same degradation hint.
	GroupLister GroupLister

	// Queue is the yt-dlp download queue, GalleryQueue the gallery-dl one
	// (nil ⇒ downloader commands answer an offline hint and refund).
	Queue        *download.Queue
	GalleryQueue *download.Queue
	// OnDownload hears whether one link of a site could be fetched; nil skips it.
	OnDownload func(site string, ok bool, took time.Duration)
	// TempDir overrides os.TempDir for download scratch dirs (tests).
	TempDir string

	// DocExtractor is the optional per-instance Poppler extractor seam used by
	// the .docinfo/.pdftext/.docask family and the AI document preparation.
	// nil ⇒ the native pdftotext/pdfinfo extractor (production default). Tests
	// inject a non-nil Extractor with a Run seam; magic/size/cancel still run.
	DocExtractor *document.Extractor
	// DownloadExec optionally overrides the download CLI process runner. nil ⇒
	// the production system runner. Tests inject a fake that writes a real temp
	// file; queue/URL/SSRF guards are untouched.
	DownloadExec download.ExecRunner
	// ResolveDownloadTarget optionally overrides URL→resolver planning. nil ⇒
	// download.ResolveTarget (public-URL/shortlink guards unchanged).
	ResolveDownloadTarget func(ctx context.Context, raw string) (download.Target, error)
	// Logger carries safe downloader attempt/send telemetry (no URLs, cookie
	// values, stderr or identities). nil ⇒ logging disabled.
	Logger *slog.Logger
	// downloadModes is the per-instance RAM memory of a winning proxy/cookie
	// recovery mode. Lazy, bounded and nil-safe; never persisted.
	downloadModes     *downloadModeCache
	downloadModesOnce sync.Once

	// EphemeralToggle drives one `.set ephemeral` change out to WhatsApp
	// (account default + group sweep, v1 ephemeralPolicy). nil ⇒ config-only.
	EphemeralToggle ephemeral.ToggleFunc
	// InteractiveSender sends a pre-built interactive proto (list menu).
	// nil ⇒ .menu degrades to the text fallback.
	InteractiveSender InteractiveSender
	// GameRenderer sends a pre-built rich-HTML bubble (game family).
	// nil → .game degrades to the text fallback.
	GameRenderer RichHTMLSender

	// Confirms owns one-tap Ya/Batal confirmations (bulk AI reset, AI group
	// mutations). nil → those surfaces answer an honest "belum tersedia" hint.
	Confirms *Confirms
	// OwnerCheck answers whether one identity is a bot owner. It lets the manual
	// warn family protect owner targets; nil leaves that check off (never grants
	// an owner claim).
	OwnerCheck func(senderJID, senderLID string) bool
	// warnTokens is the lazy, bounded RAM store for manual-warn decisions. One
	// Deps owns one store; a restart drops every pending prompt safely.
	warnTokens     *manualWarnTokens
	warnTokensOnce sync.Once
	// RunAIReset runs one chat's AI reset as a real barrier: queued/in-flight AI
	// work for that chat finishes first, then the reset runs, and the call
	// returns only after it completed (or with an honest error). nil → bulk
	// reset refuses instead of bypassing the barrier.
	RunAIReset func(ctx context.Context, chatJID string) error
	// AIMentionReply optionally upgrades one group AI reply part to a native
	// mention send (ContextInfo.MentionedJID) by resolving @<userpart> tokens
	// against the verified member list of THIS chat. handled=false keeps the
	// plain ReplyText path. nil → always plain.
	AIMentionReply func(ctx context.Context, env ingest.Envelope, text string) (handled bool, err error)
	// LatestMediaAnalysis records one DELIVERED `.rhin` media analysis against
	// the exact inbound media frame (chat/requester/message scoped), so a later
	// turn's prompt reports the latest media's own analysis or its absence
	// instead of a stale older one. Called only after an accepted send; nil-safe.
	LatestMediaAnalysis func(chatJID, requesterJID, messageID, summary string)

	// Diagnostics returns one bounded in-RAM runtime snapshot for the owner
	// .aidiag card. It must not probe a provider, DB or log. nil ⇒ the card
	// reports every observed metric as unobserved, never healthy.
	Diagnostics func() RuntimeDiagnostics
}

// ── Mockable domain surfaces (v1's mythical "handler without a socket") ─────

// MediaMessenger is the optional media/outbound surface domain commands use.
// ReplyMessenger stays text/react/revoke for guards + builtin commands; media
// commands type-assert the additional interface on Deps.Media so the builtin
// tests never need a stub, and the M5 WhatsApp adapter satisfies both with
// one type.
type MediaMessenger interface {
	// SendSticker sends a WebP sticker, quoting quotedID when non-empty.
	SendSticker(ctx context.Context, chatJID, quotedID string, webp []byte) error
	// SendImage sends an image with an optional caption.
	SendImage(ctx context.Context, chatJID, quotedID, caption string, img []byte) error
	// SendVideo sends a video with an optional caption.
	SendVideo(ctx context.Context, chatJID, quotedID, caption string, video []byte) error
	// SendAudio sends audio; ptt=true sends it as a voice note.
	SendAudio(ctx context.Context, chatJID, quotedID string, audio []byte, ptt bool) error
}

// DownloadMediaFunc resolves one envelope's media bytes (attached message or
// its quoted target) plus the sniffed MIME type.
type DownloadMediaFunc func(ctx context.Context, env ingest.Envelope) (data []byte, mime string, err error)

// ErrMediaUnavailable marks a media request whose frame carries no usable
// payload to download — a view-once WhatsApp never delivered, or a stub with no
// direct path / a dead (404/410) URL. It is a no-work outcome: the shared media
// handlers turn it into a *dispatch.UsageError so the dispatcher refunds once,
// sends a single honest hint, and records no command, instead of reporting a
// processing failure the user could only retry blindly.
var ErrMediaUnavailable = errors.New("commands: media unavailable")

// InteractiveSender sends one pre-built interactive message (list menu).
// The adapter implementation rides interactive.SendRequestExtraOf's biz
// node through SendProto so WhatsApp renders the native-flow payload.
type InteractiveSender interface {
	SendInteractive(ctx context.Context, chatJID string, msg *waE2E.Message) error
}

// InteractiveIDSender is the optional InteractiveSender capability that reports
// the accepted outbound message ID. A one-tap flow that binds tokens to the
// actual sent prompt stanza requires it; a sender without it fails closed.
type InteractiveIDSender interface {
	SendInteractiveID(ctx context.Context, chatJID string, msg *waE2E.Message) (string, error)
}

// GroupActionTransport is the WhatsApp group-mutation surface the admin
// commands drive (v1 client.group.*).
type GroupActionTransport interface {
	// GroupInviteLink returns the group's invite link; reset forces a new one.
	GroupInviteLink(ctx context.Context, groupJID string, reset bool) (string, error)
	// GroupSetOpen opens (locked==false) or closes (locked==true) the group.
	GroupSetOpen(ctx context.Context, groupJID string, locked bool) error
	// GroupKick / GroupAdd / GroupPromote / GroupDemote mutate membership+ranks.
	GroupKick(ctx context.Context, groupJID, userJID string) error
	GroupAdd(ctx context.Context, groupJID, userJID string) error
	GroupPromote(ctx context.Context, groupJID, userJID string) error
	GroupDemote(ctx context.Context, groupJID, userJID string) error
}

// GroupDetailsTransport is the OPTIONAL group name/description mutation
// surface. It is separate from GroupActionTransport so existing fakes and
// mutation-only adapters stay valid; commands type-assert for it.
type GroupDetailsTransport interface {
	GroupSetName(ctx context.Context, groupJID, name string) error
	GroupSetDescription(ctx context.Context, groupJID, description string) error
}

// GroupLister provides the read-only group metadata operations needed by the
// lightweight group commands. Kept separate from GroupActionTransport so
// existing fakes and mutation-only adapters remain valid.
type GroupLister interface {
	ListGroups(ctx context.Context) ([]GroupSummary, error)
	GroupInfo(ctx context.Context, groupJID, viewerJID string) (GroupDetail, error)
	GroupMembers(ctx context.Context, groupJID string) ([]string, error)
	LeaveGroup(ctx context.Context, groupJID string) error
	// SendMentions sends text mentioning users (v1 sendMessage {text, mentions}).
	SendMentions(ctx context.Context, chatJID, quotedID, quotedSender, text string, mentions []string) error
}

// GroupMemberName is one verified participant of a group as the AI roster tool
// may show it: a canonical JID plus an optional display name. No About, phone
// or private profile fields. AltJID is the participant's verified other
// PN/LID form (from the group stanza or this device's own pairing), never
// derived from matching digits; JID stays the primary sendable form.
type GroupMemberName struct {
	JID    string
	AltJID string
	Name   string
}

// GroupMemberDirectory is the OPTIONAL richer roster surface the AI member
// tool uses. It stays separate from GroupLister so existing fakes/adapters
// remain valid; the WhatsApp adapter implements it from one bounded
// GetGroupInfo read plus this device's own PN/LID pairing (no extra IQ).
type GroupMemberDirectory interface {
	GroupMemberNames(ctx context.Context, groupJID string) ([]GroupMemberName, error)
}

// GroupSnapshot is one group-metadata read: the detail plus the same read's
// roster, so a caller that needs both never repeats the IQ.
type GroupSnapshot struct {
	Detail  GroupDetail
	Members []GroupMemberName
}

// GroupSnapshotter is the OPTIONAL single-read group surface. A lister that
// implements it lets the AI tools resolve detail+roster from ONE GetGroupInfo;
// others keep the separate GroupInfo/GroupMembers calls. Read-only metadata
// only: mutations still re-check live state.
type GroupSnapshotter interface {
	GroupSnapshot(ctx context.Context, groupJID, viewerJID string) (GroupSnapshot, error)
}

// ErrGroupListRateLimited marks a joined-group listing that WhatsApp refused
// with a 429. Callers turn it into an operator hint; it is never retried.
var ErrGroupListRateLimited = errors.New("commands: whatsapp rate-limited the group list")

type GroupSummary struct {
	JID, Subject string
	Created      time.Time
	Members      int
	IsBotAdmin   bool
}

type GroupDetail struct {
	JID, Subject, Topic, Owner                string
	Created                                   time.Time
	Size                                      int
	Announce, Locked, IsBotAdmin, IsUserAdmin bool
	// EphemeralSeconds is the live disappearing timer in SECONDS (0 = off);
	// JoinApproval is the parsed membership-approval state, not mere presence.
	EphemeralSeconds uint32
	JoinApproval     bool
	Admins           []string
}

// RegisterAll registers the builtin core plus every domain command family
// (AI M3, maker M4, downloader M5, group M6). Domain command registration
// degrades to usage hints, it never fails boot when the live adapter or the
// AI provider is absent — only duplicate/alias collisions abort the boot.
func RegisterAll(reg *dispatch.Registry, deps *Deps) error {
	if deps.RhinAPIPicker == nil {
		deps.RhinAPIPicker = NewRhinAPIPicker(deps)
	}
	if err := deps.RhinAPIPicker.Register(reg); err != nil {
		return err
	}
	if err := Register(reg, deps); err != nil {
		return err
	}
	if err := registerAICommands(reg, deps); err != nil {
		return err
	}
	if err := registerMakerCommands(reg, deps); err != nil {
		return err
	}
	if err := registerDownloaderCommands(reg, deps); err != nil {
		return err
	}
	if err := RegisterExtraDownloadCommands(reg, deps); err != nil {
		return err
	}
	if err := registerUtilCommands(reg, deps); err != nil {
		return err
	}
	if err := registerGroupCommands(reg, deps); err != nil {
		return err
	}
	if err := RegisterGroupExtraCommands(reg, deps); err != nil {
		return err
	}
	if err := RegisterGroupStatusCommands(reg, deps); err != nil {
		return err
	}
	if err := registerGameCommands(reg, deps); err != nil {
		return err
	}
	if err := RegisterRhinAPIQuizCommands(reg, deps); err != nil {
		return err
	}
	if err := RegisterRhinAPIGameDataCommands(reg, deps); err != nil {
		return err
	}
	for _, register := range []func(*dispatch.Registry, *Deps) error{
		RegisterRhinAPIResearchCommands,
		RegisterRhinAPICatalogCommands,
		RegisterRhinAPIInfoCommands,
		RegisterRhinAPIMediaCommands,
	} {
		if err := register(reg, deps); err != nil {
			return err
		}
	}
	if err := RegisterPersonalCommands(reg, deps); err != nil {
		return err
	}
	if err := RegisterMemoryCommands(reg, deps); err != nil {
		return err
	}
	if err := registerConverterCommands(reg, deps); err != nil {
		return err
	}
	if err := RegisterDocumentCommands(reg, deps); err != nil {
		return err
	}
	if deps.DB != nil {
		if err := RegisterCustomCommands(reg, deps); err != nil {
			return err
		}
		if err := RegisterAudioDataCommands(reg, deps); err != nil {
			return err
		}
	}
	voiceOpts := VoiceOptions{}
	if deps.Config != nil {
		if snap := deps.Config.Snapshot(); snap != nil {
			voiceOpts.Voices = snap.TTSVoices
		}
	}
	// Independent families require explicit boot wiring; keep them in RegisterAll
	// so every declared route is available before the registry freezes.
	if err := RegisterMediaToolsCommands(reg, deps); err != nil {
		return err
	}
	if err := RegisterBroadcastCommands(reg, deps); err != nil {
		return err
	}
	if err := RegisterOperatorExtraCommands(reg, deps); err != nil {
		return err
	}
	return RegisterVoiceCommands(reg, deps, voiceOpts)
}

// Register registers all builtin commands into reg.
func Register(reg *dispatch.Registry, deps *Deps) error {
	if deps.StartedAt.IsZero() {
		deps.StartedAt = time.Now()
	}
	specs := []dispatch.RouteSpec{
		{Name: "menu", Aliases: []string{"m", "commands", "help", "guide", "panduan", "cara"}, Category: "umum", AllowReaction: true,
			Description: "Buka menu utama", Handler: deps.menu()},
		{Name: "allmenu", Aliases: []string{"menuall"}, Category: "umum", AllowReaction: true,
			Description: "Daftar lengkap semua perintah tanpa tombol", Handler: deps.menuAll()},
		{Name: "setthumb", Aliases: []string{"setvideo"}, Category: "owner", OwnerOnly: true,
			Description: "Atur gambar menu", Handler: deps.setMenuMedia()},
		{Name: "owner", Aliases: []string{"ownercontact", "kontakowner", "contactowner", "ownercontacts"}, Category: "umum",
			Description: "Kontak pemilik bot", Handler: deps.ownerContacts()},
		{Name: "about", Aliases: []string{"info", "ping", "runtime"}, Category: "umum",
			Description: "Info dan kecepatan bot", Handler: deps.about()},
		{Name: "profile", Aliases: []string{"limit", "credit", "credits", "me", "status", "myplan", "balance", "cek", "whoami", "prof", "saldo"}, Category: "umum",
			Description: "Lihat kredit dan affinity", Handler: deps.profile()},
		{Name: "pricing", Aliases: []string{"plan", "plans", "topup", "buycredit"}, Category: "umum",
			Description: "Harga paket dan isi ulang", Handler: deps.pricing()},
		{Name: "affinity", Aliases: []string{"tier", "tiers", "level", "xp", "aff", "cekaffinity"}, Category: "umum",
			Description: "Tingkat kedekatan dan XP", Handler: deps.affinity()},
		{Name: "set", Category: "owner", OwnerOnly: true,
			Description: "Atur bot", Handler: deps.set()},
		{Name: "d", Aliases: []string{"del", "delete"}, Category: "umum", AllowReaction: true,
			Description: "Hapus pesan bot yang dibalas", Handler: deps.del()},
	}
	for _, s := range specs {
		if err := reg.Register(s); err != nil {
			return err
		}
	}
	return nil
}

// menu is implemented in menu_cmds.go to keep its display helpers together.
// ---------- .owner contacts (v1 others.js sendOwnerContacts) ----------

// ownerContact is one normalized contact entry (v1 buildOwnerContacts).
type ownerContact struct {
	Name  string
	Vcard string
}

type objContact struct {
	Number      string `json:"number"`
	DisplayName string `json:"displayName"`
	Email       string `json:"email"`
	URL         string `json:"url"`
}

// parseOwnerContact reads one configured element: a string, a number or an object.
func parseOwnerContact(el json.RawMessage) (o objContact, ok bool) {
	if err := json.Unmarshal(el, &o.Number); err == nil {
		return o, true
	}
	// A JSON number (628123..., 628123.0, 6.28123e11): v1 String()s it.
	var num json.Number
	if err := json.Unmarshal(el, &num); err == nil {
		return objContact{Number: num.String()}, true
	}
	err := json.Unmarshal(el, &o)
	return o, err == nil
}

// buildOwnerContacts normalizes cfg menu.ownerContacts (a bare string, a JSON
// number, or an object with number/displayName/email/url keys) into vCards,
// falling back to FileConfig.Owner phone numbers (v1 global.owner) —
// others.js:37-99. v1 coerces every element with String(contact?.number ||
// contact), so a numeric element is a valid phone, not a skip.
func buildOwnerContacts(raw []json.RawMessage, defaults map[string]string, fallback []string, ownerName string) []ownerContact {
	raws := make([]objContact, 0, len(raw))
	for _, el := range raw {
		if c, ok := parseOwnerContact(el); ok {
			raws = append(raws, c)
		}
	}
	if len(raws) == 0 {
		for _, n := range fallback {
			raws = append(raws, objContact{Number: n})
		}
	}
	out := make([]ownerContact, 0, len(raws))
	for _, c := range raws {
		digits := digitsOnly(c.Number)
		if digits == "" {
			continue
		}
		name := c.DisplayName
		if name == "" {
			name = ownerName
		}
		if name == "" {
			name = "Owner"
		}
		var b strings.Builder
		b.WriteString("BEGIN:VCARD\nVERSION:3.0\n")
		fmt.Fprintf(&b, "FN:%s\n", vcardEscape(name))
		// waid is digits-only by construction, so it needs no escaping.
		fmt.Fprintf(&b, "TEL;type=CELL;type=VOICE;waid=%s:+%s\n", digits, digits)
		email := c.Email
		if email == "" {
			email = defaults["email"]
		}
		if email != "" {
			fmt.Fprintf(&b, "item2.EMAIL;type=INTERNET:%s\nitem2.X-ABLabel:Email\n", vcardEscape(email))
		}
		url := c.URL
		if url == "" {
			url = defaults["url"]
		}
		if url != "" {
			fmt.Fprintf(&b, "item3.URL:%s\nitem3.X-ABLabel:Instagram\n", vcardEscape(url))
		}
		b.WriteString("END:VCARD")
		out = append(out, ownerContact{Name: name, Vcard: b.String()})
	}
	return out
}

// vcardEscape applies RFC 6350 ┬º3.4 text escaping to one vCard value:
// backslash first, then comma/semicolon, then CR/LF as literal \n. Without
// this a displayName like "a\nEND:VCARD" could forge card structure.
func vcardEscape(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case ',':
			b.WriteString(`\,`)
		case ';':
			b.WriteString(`\;`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			// dropped: CRLF collapses into the single \n above
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (dp *Deps) ownerContacts() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		var raw []json.RawMessage
		var defaults map[string]string
		var fallback []string
		displayName := ""
		ownerName := ""
		if dp.Config != nil {
			snap := dp.Config.Snapshot()
			raw = snap.Cfg.Menu.OwnerContacts
			defaults = snap.Cfg.Menu.OwnerContactDefaults
			displayName = snap.Cfg.Menu.OwnerContactsDisplayName
			fallback = snap.Owner
			ownerName = snap.OwnerName
		}
		contacts := buildOwnerContacts(raw, defaults, fallback, ownerName)
		if len(contacts) == 0 {
			return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "kontak owner belum diatur nih")
		}
		if displayName == "" {
			displayName = fmt.Sprintf("%d Kontak", len(contacts))
		}
		pbContacts := make([]*waE2E.ContactMessage, 0, len(contacts))
		for _, c := range contacts {
			pbContacts = append(pbContacts, &waE2E.ContactMessage{
				DisplayName: proto.String(c.Name),
				Vcard:       proto.String(c.Vcard),
			})
		}
		return cc.Reply.Send(ctx, cc.Envelope.ChatJID, &waE2E.Message{ContactsArrayMessage: &waE2E.ContactsArrayMessage{
			DisplayName: proto.String(displayName),
			Contacts:    pbContacts,
		}})
	}
}

// ---------- .about ----------

func (dp *Deps) about() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		version, _, _ := buildinfo.Summary()
		uptime := "baru aja nyala"
		if !dp.StartedAt.IsZero() {
			uptime = formatDuration(time.Since(dp.StartedAt))
		}
		latency := "-"
		if snap := cc.Timer.Snapshot(); snap != nil {
			latency = uiMetric(fmt.Sprintf("%.1f", float64(snap["total"])/1000)) + " ms"
		}
		botName := dp.botDisplayName()
		text := uiCard(botName,
			uiFact("Versi", version),
			uiFact("Lama aktif", uptime),
			uiFact("Waktu respons", latency),
		)
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, text)
	}
}

// ---------- .profile (STATUS card) ----------

func (dp *Deps) profile() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		// v1 STATUS: owners may inspect another user by mention/reply/phone in
		// DM only. Everyone else stays pinned to self. Groups never resolve a
		// target, so another user's paid card cannot enter the room.
		jid, pushName, isOwner := cc.Envelope.SenderJID, cc.Envelope.PushName, cc.IsOwner
		if cc.IsOwner && !cc.Envelope.IsGroup {
			target, err := resolveOwnerTarget(cc.Envelope)
			switch {
			case err == nil && target.JID != jid:
				// No trusted per-target owner check here: render other users as
				// ordinary users instead of claiming an owner plan for them.
				jid, pushName, isOwner = target.JID, "", false
			case err != nil && !errors.Is(err, errTargetMissing):
				return replyText(ctx, cc, targetFailureText("profile", err))
			}
		}
		st, err := dp.Credits.PeekStatus(ctx, jid, pushName, isOwner, dp.Tiers)
		if err != nil {
			return fmt.Errorf("profile: %w", err)
		}
		// Paid plan and balances never leak into a group room (v1 DM vs Group
		// boundary): the group card uses the redacted summary.
		if cc.Envelope.IsGroup {
			st = st.PublicGroupSummary()
		}
		// st.XP rides the same profile snapshot that produced status; the old
		// extra point-read could observe a different concurrent write.
		xp := st.XP
		name := st.Name
		if jid == cc.Envelope.SenderJID && cc.Envelope.PushName != "" {
			name = cc.Envelope.PushName
		}
		ownerName := "Owner"
		if dp.Config != nil && dp.Config.Snapshot().OwnerName != "" {
			ownerName = dp.Config.Snapshot().OwnerName
		}
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID,
			renderProfile(st, isOwner, xp, name, cc.Envelope.IsGroup, ownerName))
	}
}

func renderProfile(st credits.UserCreditStatus, isOwner bool, xp int64, displayName string, isGroup bool, ownerName string) string {
	phone := "Belum diketahui"
	if st.JID != "" {
		phone = maskJIDUser(st.JID)
	}
	if displayName == "" {
		displayName = phone
	}
	rows := []string{
		uiFact("Nama", displayName),
		uiFact("Nomor", phone),
		uiFact("Status", map[bool]string{true: "Pemilik bot", false: "Pengguna"}[isOwner]),
	}
	if st.Plan != "" || st.Unlimited {
		rows = append(rows, uiFact("Paket", st.PlanName))
		if st.Unlimited {
			rows = append(rows, uiFact("Kredit", "Tanpa batas"))
		} else {
			rows = append(rows,
				uiFact("Kredit", creditLine(st)),
				uiFact("Isi ulang", uiMetric(fmt.Sprint(st.TopupBalance))),
				uiFact("Total sisa", uiMetric(fmt.Sprint(st.TotalRemaining))),
			)
		}
	}
	rows = append(rows,
		uiFact("Kedekatan", affinityLabel(st)),
		uiFact("XP", uiMetric(fmt.Sprint(xp))),
		uiFact("Total chat", uiMetric(fmt.Sprint(st.AIUsageCount))),
	)
	if isGroup {
		rows = append(rows, uiFact("Jenis chat", "Grup"))
	} else {
		rows = append(rows, uiFact("Jenis chat", "Pribadi"))
	}
	if isOwner {
		rows = append(rows, uiFact("Pemilik terverifikasi", ownerName))
	}
	if st.Affinity.NextTier != "" {
		rows = append(rows, uiFact("Tingkat berikutnya", fmt.Sprintf("%s (%s XP lagi)", st.Affinity.NextTier, uiMetric(fmt.Sprint(st.Affinity.XPToNext)))))
	} else {
		rows = append(rows, uiFact("Tingkat", "Tertinggi"))
	}
	if !isGroup && st.Window.NextResetLabel != "" {
		rows = append(rows, uiFact("Pembaruan kredit", st.Window.NextResetLabel))
	}
	return uiCard("Profil Pengguna", rows...)
}

// creditLine is v1 creditLineFor: used/limit with the affinity bonus spelled
// out when one applies. Returns only the value now; renderProfile owns the row.
func creditLine(st credits.UserCreditStatus) string {
	line := fmt.Sprintf("%d/%d", st.PlanRemaining, st.PlanLimit)
	if st.AffinityBonus > 0 {
		line += fmt.Sprintf(" (%d+%d bonus)", st.BasePlanLimit, st.AffinityBonus)
	}
	return line
}

func affinityLabel(st credits.UserCreditStatus) string {
	if st.Affinity.IsOwner {
		return "Soulbound (Owner)"
	}
	return st.Affinity.TierLabel
}

// ---------- .pricing / .affinity ----------

func (dp *Deps) pricing() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, pricingText())
	}
}

func pricingText() string {
	table := credits.CurrentPlans()
	plans := make([]credits.Plan, 0, len(table))
	for _, p := range table {
		if p.Key == "owner" {
			continue
		}
		plans = append(plans, p)
	}
	sort.Slice(plans, func(i, j int) bool { return plans[i].Price < plans[j].Price })
	planRows := make([]string, 0, len(plans))
	for _, p := range plans {
		planRows = append(planRows, uiFact(p.Name, fmt.Sprintf("Rp%s · %s kredit harian", uiMetric(fmt.Sprint(p.Price)), uiMetric(fmt.Sprint(p.CreditLimit)))))
	}
	topups := credits.CurrentTopups()
	pkgs := make([]credits.TopupPackage, 0, len(topups))
	for _, p := range topups {
		pkgs = append(pkgs, p)
	}
	sort.Slice(pkgs, func(i, j int) bool { return pkgs[i].Price < pkgs[j].Price })
	topupRows := make([]string, 0, len(pkgs))
	for _, p := range pkgs {
		topupRows = append(topupRows, uiFact(p.Name, fmt.Sprintf("Rp%s · %s kredit permanen", uiMetric(fmt.Sprint(p.Price)), uiMetric(fmt.Sprint(p.Credit)))))
	}
	return uiJoin(
		uiCard("Paket", planRows...),
		uiCard("Isi Ulang", topupRows...),
		uiNote("Kredit isi ulang tidak kedaluwarsa saat kuota diperbarui."),
	)
}

func (dp *Deps) affinity() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		st, err := dp.Credits.PeekStatus(ctx, cc.Envelope.SenderJID, cc.Envelope.PushName, cc.IsOwner, dp.Tiers)
		if err != nil {
			return fmt.Errorf("affinity: %w", err)
		}
		rows := []string{
			uiFact("level", affinityLabel(st)),
			uiFact("XP", uiMetric(fmt.Sprint(st.XP))),
		}
		if st.Affinity.NextTier != "" {
			rows = append(rows, uiFact("Berikutnya", fmt.Sprintf("%s (%s XP lagi)", tierLabel(string(st.Affinity.NextTier)), uiMetric(fmt.Sprint(st.Affinity.XPToNext)))))
		}
		ladder := make([]string, 0)
		for _, t := range ladderRows(dp.Tiers) {
			ladder = append(ladder, uiFact(t.label, uiMetric(fmt.Sprint(t.threshold))+" XP"))
		}
		return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, uiJoin(
			uiCard("Kedekatan", rows...),
			uiCard("Tingkatan", ladder...),
			uiNote("Soulbound khusus owner, ga bisa dicapai pake XP."),
		))
	}
}

type ladderRow struct {
	label     string
	threshold int
}

func ladderRows(custom map[string]int) []ladderRow {
	names := []struct {
		key   credits.AffinityTier
		label string
	}{
		{credits.TierStranger, "Stranger"},
		{credits.TierAcquaintance, "Acquaintance"},
		{credits.TierHomie, "Homie"},
		{credits.TierConfidant, "Confidant"},
		{credits.TierInseparable, "Inseparable"},
	}
	rows := make([]ladderRow, 0, len(names))
	for _, n := range names {
		if v, ok := custom[string(n.key)]; ok && v >= 0 {
			rows = append(rows, ladderRow{n.label, v})
			continue
		}
		rows = append(rows, ladderRow{n.label, credits.DefaultTierThresholds[string(n.key)]})
	}
	return rows
}

// .set is implemented in settings_cmds.go; .d remains unchanged below.

// ---------- .d / .del / .delete ----------

func (dp *Deps) del() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		q := env.Quoted
		// v1 others.js:943 marks this route isQuoted, so a missing quoted
		// target is a usage miss, not a silent success. The dispatcher owns
		// the single reply and the full refund (shared dispatch.UsageError),
		// never an own hint + nil.
		if q == nil || q.StanzaID == "" {
			return &dispatch.UsageError{Message: "balas pesan bot yang mau lu delete ya."}
		}
		// Authorize BEFORE any revoke. v1 others.js:947 denies the caller
		// unless the quoted message is the bot's own (cht.quoted.sender ===
		// Exp.number) or the caller is an owner/group admin. v1's extra
		// requester check (others.js:949-957) reads the quoted message's
		// stored contextInfo.participant, provenance this build does not
		// persist; a value taken from the caller's untrusted RawQuoted would
		// be spoofable, so it is not honored. Any capability/identity failure
		// fails closed — no revoke, no fabricated admin, no permissive
		// default (cc.IsGroupAdmin is only set on AdminOnly routes; .d is not
		// one, so admins are resolved live).
		if !cc.IsOwner && !cc.IsGroupAdmin {
			admin, err := dp.liveGroupAdmin(ctx, env)
			if err != nil {
				return fmt.Errorf("delete: admin check: %w", err)
			}
			if !admin && !sameUserJID(q.Participant, dp.BotJID) {
				// v1 infos.messages.isAdmin (toolkit/set/locale/id.js).
				return &dispatch.UsageError{Message: "lu bukan admin grup woy."}
			}
		}
		if err := cc.Reply.RevokeMessage(ctx, env.ChatJID, q.Participant, q.StanzaID); err != nil {
			return fmt.Errorf("revoke: %w", err)
		}
		return nil
	}
}

// liveGroupAdmin resolves whether the caller is a group admin for a route the
// dispatcher did not gate — cc.IsGroupAdmin is populated only for
// AdminOnly/BotAdminRequired routes, so .d must resolve it live. It reuses the
// adapter's namespace-preserving PN/LID matching by type-asserting the
// existing GroupsTransport to a dispatch.GroupInspector. Outside a group, or
// with no inspector wired, it fails closed (false, nil) so an unverifiable
// admin claim is never granted, and it never derives identity from digit
// similarity.
func (dp *Deps) liveGroupAdmin(ctx context.Context, env ingest.Envelope) (bool, error) {
	if !env.IsGroup || dp.GroupsTransport == nil {
		return false, nil
	}
	insp, ok := dp.GroupsTransport.(dispatch.GroupInspector)
	if !ok {
		return false, nil // fail closed: admin capability not wired
	}
	userAdmin, _, err := insp.IsGroupAdmin(ctx, env.ChatJID, env.SenderJID)
	if err != nil {
		return false, fmt.Errorf("group admin lookup: %w", err)
	}
	return userAdmin, nil
}

// sameUserJID reports whether two user JIDs denote the same person, using
// credits.CanonicalUserJID — the same namespace-preserving normalization the
// rest of the codebase keys identity on. A device suffix is stripped and a
// phone JID collapses to "<digits>@s.whatsapp.net"; an @lid stays opaque, so
// digits shared across namespaces never match.
func sameUserJID(a, b string) bool {
	ca := credits.CanonicalUserJID(a)
	return ca != "" && ca == credits.CanonicalUserJID(b)
}

func formatDuration(d time.Duration) string {
	if d < time.Minute {
		return "kurang dari 1 menit"
	}
	return DurationWords(d.Truncate(time.Minute))
}

// DurationWords spells a duration in Indonesian and skips the zero parts.
func DurationWords(d time.Duration) string {
	parts := make([]string, 0, 4)
	for _, unit := range []struct {
		size time.Duration
		name string
	}{{24 * time.Hour, "hari"}, {time.Hour, "jam"}, {time.Minute, "menit"}, {time.Second, "detik"}} {
		if n := d / unit.size; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, unit.name))
			d -= n * unit.size
		}
	}
	if len(parts) == 0 {
		return "beberapa detik"
	}
	return strings.Join(parts, " ")
}
