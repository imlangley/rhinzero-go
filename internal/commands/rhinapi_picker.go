// rhinapi_picker.go — the one shareable native picker + cached pagination seam
// for the RhinAPI command families.
//
// Contract (a domain lane calls this instead of building its own UI):
//
//   - A caller offers ONE message: a title, a complete body and at most 10
//     trusted choices per page. Offer is the one-page convenience over Show.
//   - Every row/button id is `.<prefix>rhinapi_pick <opaque>`; the opaque token
//     is a random 128-bit value that resolves only to RAM state. A model or a
//     user can never smuggle a command, URL or number through the id: the
//     stored operation was fixed by the caller at offer time.
//   - State is chat+requester bound, RAM-only, lazily expired (10 minutes) and
//     bounded (128 sessions / ~2 MiB / 100 pages / 10 choices per page). A
//     restart simply drops everything.
//   - Navigation re-reads the cached page: no provider call, no charge. Page
//     links stay usable until the session expires; choosing an ACTION consumes
//     that exact token BEFORE the nested attempt, so one row can run at most
//     once and an ambiguous failure is never retried or re-sent.
//   - Exactly one message per offer/navigation. The text fallback (no native
//     sender, or a builder failure) runs only BEFORE the send and carries the
//     complete body plus every current choice in command syntax. After an
//     ambiguous send there is no fallback and no orphaned token.
//   - Show returning nil means the page really was delivered. Cost mapping
//     stays with the caller: this seam never touches credits.
package commands

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

const (
	// rhinapiPickTTL bounds how long one offered menu stays live. It matches the
	// existing one-tap confirm/choice stores so a phone never shows a button that
	// outlives every other pending action.
	rhinapiPickTTL = 10 * time.Minute
)

const (
	// rhinapiPickMaxSessions / rhinapiPickMaxBytes bound the whole store: a cold
	// number of live menus and the text they hold, never media bytes.
	rhinapiPickMaxSessions = 128
	rhinapiPickMaxBytes    = 2 << 20
	// rhinapiPickMaxPages bounds one offered document. A domain lane paginates;
	// this seam never splits a body by itself.
	rhinapiPickMaxPages = 100
	// rhinapiPickMaxChoices is WhatsApp's native list row limit: 11 choices is a
	// caller bug and is rejected, never silently truncated.
	rhinapiPickMaxChoices = 10
	// rhinapiPickMaxBody is the largest complete body one page may carry. It is a
	// hard safety bound only: a caller keeps a page near the client's own body
	// limit instead of filling this.
	rhinapiPickMaxBody = 8000
	// rhinapiPickMaxTitle / rhinapiPickRowTitle clamp UI labels only; the body is
	// always delivered whole.
	rhinapiPickMaxTitle = 60
	rhinapiPickRowTitle = 24
	// rhinapiPickMaxRawArgs matches dispatch's nested raw-args limit so a stored
	// operation accepted here can actually run through ExecuteNested.
	rhinapiPickMaxRawArgs = 4096
	// rhinapiPickMaxCommand matches dispatch's nested command-name limit.
	rhinapiPickMaxCommand = 64
)

const (
	rhinapiPickDefaultTitle = "RHINAPI"
	rhinapiPickButton       = "Pilih"
)

const (
	rhinapiPickStale      = "pilihan RhinAPI tidak dikenal atau sudah kadaluarsa."
	rhinapiPickNoMenu     = "menu pilihan RhinAPI belum tersedia."
	rhinapiPickNoExecutor = "aksi RhinAPI belum bisa dijalankan dari tombol ini."
)

// RhinAPIChoice is one trusted selectable action. Command is the registered
// operation the caller decided on (never a URL or a model-supplied string) and
// RawArgs is its prepared argument text.
type RhinAPIChoice struct {
	Title   string
	Command string
	RawArgs string
	// Jump is a 1-based cached page number. When set (and Command/RawArgs are
	// empty) tapping the row navigates to that already-offered page without
	// refetching or running a nested command.
	Jump int
}

// RhinAPIPage is one bounded page of a cached read: a complete body plus the
// choices that belong to it. Navigation between pages is free.
type RhinAPIPage struct {
	Body    string
	Choices []RhinAPIChoice
}

// RhinAPIPicker owns the opaque session/token store. Deps is read only; the
// parent instantiates one instance, wires it into Deps and installs the nested
// executor after the dispatcher exists.
type RhinAPIPicker struct {
	deps     *Deps
	executor func(context.Context, dispatch.NestedInvocation) error

	mu       sync.Mutex
	sessions map[string]*rhinapiSession
	tokens   map[string]*rhinapiToken
	bytes    int
}

// rhinapiPageState / rhinapiRowState / rhinapiToken / rhinapiSession are frozen
// at creation: a live entry is never mutated, only deleted, so a handler can
// read its copy without holding the lock.
type rhinapiPageState struct {
	body string
	nav  string
	rows []rhinapiRowState
}

type rhinapiRowState struct {
	title string
	token string
	inv   dispatch.NestedInvocation
	jump  int // 0 = action; >0 = 1-based cached page target
}

type rhinapiSession struct {
	id    string
	scope string // chat:sender captured at offer time
	title string // UI header, reused on every cached page
	exp   time.Time
	bytes int
	pages []rhinapiPageState
}

type rhinapiToken struct {
	session string
	page    int
	nav     bool
	inv     dispatch.NestedInvocation
	exp     time.Time
}

// NewRhinAPIPicker builds an empty picker over deps.
func NewRhinAPIPicker(deps *Deps) *RhinAPIPicker {
	return &RhinAPIPicker{
		deps:     deps,
		sessions: make(map[string]*rhinapiSession),
		tokens:   make(map[string]*rhinapiToken),
	}
}

// SetExecutor installs the guarded nested runner used for a chosen action. The
// parent supplies dispatcher.ExecuteNested (live guards + credit lease re-run on
// the click). Without it an action tap answers a usage hint and keeps the menu.
func (p *RhinAPIPicker) SetExecutor(fn func(context.Context, dispatch.NestedInvocation) error) {
	if p == nil {
		return
	}
	p.executor = fn
}

// Register exposes the opaque-token picker route. Hidden on purpose: it is an
// internal action, never a menu category, and the only reachable work is state
// the caller stored.
func (p *RhinAPIPicker) Register(reg *dispatch.Registry) error {
	if reg == nil || p == nil {
		return errors.New("commands: rhinapi picker needs a registry")
	}
	return reg.Register(dispatch.RouteSpec{
		Name: "rhinapi_pick", Category: "rhinapi", Hidden: true,
		Description: "Pilih hasil RhinAPI (token sekali pakai)",
		Handler:     p.pickHandler(),
	})
}

// Offer shows one page: the complete body plus its trusted choices. It is the
// same code path as Show, so the row limit, the single send and the text
// fallback can never diverge between the two entry points.
func (p *RhinAPIPicker) Offer(ctx context.Context, cc *dispatch.CommandContext, title, body string, choices []RhinAPIChoice) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return p.Show(ctx, cc, title, []RhinAPIPage{{Body: body, Choices: choices}})
}

// Show stores the pages, then delivers page 1 as ONE message. Returning nil
// means that message really was delivered; every failure before the send leaves
// nothing behind and no charge decision (that mapping stays with the caller).
func (p *RhinAPIPicker) Show(ctx context.Context, cc *dispatch.CommandContext, title string, pages []RhinAPIPage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if p == nil || cc == nil {
		return &dispatch.UsageError{Message: rhinapiPickNoMenu}
	}
	scope := confirmScope(cc.Envelope)
	if scope == "" {
		return &dispatch.UsageError{Message: "konteks chat/pengirim tidak lengkap, menu tidak bisa dibuat."}
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = rhinapiPickDefaultTitle
	}
	frozen, cost, err := rhinapiFreezePages(pages)
	if err != nil {
		return err
	}
	// A single page with nothing to choose is pure text: no session, no token,
	// one complete reply even when the native sender exists.
	if len(frozen) == 1 && len(frozen[0].rows) == 0 {
		return p.replyComplete(ctx, cc, frozen[0].body)
	}
	cost += len(title)
	session, err := p.addSession(scope, title, frozen, cost)
	if err != nil {
		return err
	}
	if err := p.sendPage(ctx, cc, session, 0); err != nil {
		// The offered message was never confirmed delivered, so nothing may stay
		// reachable from it (a native ambiguous failure already dropped it).
		p.dropSession(session.id)
		return err
	}
	return nil
}

// rhinapiFreezePages validates and copies the caller's payload. Nothing is
// truncated: an oversized body, page count or choice count is an honest
// usage error before any state or send exists.
func rhinapiFreezePages(pages []RhinAPIPage) ([]rhinapiPageState, int, error) {
	if len(pages) == 0 {
		return nil, 0, &dispatch.UsageError{Message: "tidak ada halaman RhinAPI untuk ditampilkan."}
	}
	if len(pages) > rhinapiPickMaxPages {
		return nil, 0, &dispatch.UsageError{
			Message: fmt.Sprintf("halaman RhinAPI kebanyakan (maks %d).", rhinapiPickMaxPages),
		}
	}
	out := make([]rhinapiPageState, len(pages))
	cost := 0
	for i, page := range pages {
		body := page.Body
		if strings.TrimSpace(body) == "" {
			return nil, 0, &dispatch.UsageError{Message: fmt.Sprintf("halaman %d kosong.", i+1)}
		}
		if utf8.RuneCountInString(body) > rhinapiPickMaxBody {
			return nil, 0, &dispatch.UsageError{
				Message: fmt.Sprintf("halaman %d kepanjangan (maks %d karakter); pecah jadi beberapa halaman.",
					i+1, rhinapiPickMaxBody),
			}
		}
		if len(page.Choices) > rhinapiPickMaxChoices {
			return nil, 0, &dispatch.UsageError{
				Message: fmt.Sprintf("halaman %d punya %d pilihan (maks %d).",
					i+1, len(page.Choices), rhinapiPickMaxChoices),
			}
		}
		state := rhinapiPageState{body: body, rows: make([]rhinapiRowState, 0, len(page.Choices))}
		cost += len(body)
		for j, choice := range page.Choices {
			label := strings.TrimSpace(choice.Title)
			if label == "" {
				return nil, 0, &dispatch.UsageError{
					Message: fmt.Sprintf("pilihan %d di halaman %d tanpa judul.", j+1, i+1),
				}
			}
			if choice.Jump != 0 {
				if choice.Jump < 1 || choice.Jump > len(pages) || choice.Jump == i+1 {
					return nil, 0, &dispatch.UsageError{
						Message: fmt.Sprintf("pilihan %d di halaman %d menuju halaman tidak valid.", j+1, i+1),
					}
				}
				if strings.TrimSpace(choice.Command) != "" || strings.TrimSpace(choice.RawArgs) != "" {
					return nil, 0, &dispatch.UsageError{
						Message: fmt.Sprintf("pilihan %d di halaman %d mencampur navigasi dan aksi.", j+1, i+1),
					}
				}
				state.rows = append(state.rows, rhinapiRowState{
					title: clampRunes(label, rhinapiPickRowTitle),
					jump:  choice.Jump,
				})
				cost += len(label)
				continue
			}
			inv, err := rhinapiTrustedInvocation(choice)
			if err != nil {
				return nil, 0, err
			}
			state.rows = append(state.rows, rhinapiRowState{
				title: clampRunes(label, rhinapiPickRowTitle),
				inv:   inv,
			})
			cost += len(label) + len(inv.Command) + len(inv.RawArgs)
		}
		out[i] = state
	}
	return out, cost, nil
}

// rhinapiTrustedInvocation accepts only a plain registered command word plus
// bounded raw args, matching dispatch's own nested limits. A stored operation
// that could never run (or that looks like a URL) is refused at offer time.
func rhinapiTrustedInvocation(choice RhinAPIChoice) (dispatch.NestedInvocation, error) {
	command := strings.ToLower(strings.TrimSpace(choice.Command))
	if !rhinapiCommandWord(command) {
		return dispatch.NestedInvocation{}, &dispatch.UsageError{Message: "operasi pilihan RhinAPI tidak valid."}
	}
	raw := strings.TrimSpace(choice.RawArgs)
	if len(raw) > rhinapiPickMaxRawArgs {
		return dispatch.NestedInvocation{}, &dispatch.UsageError{Message: "argumen pilihan RhinAPI kepanjangan."}
	}
	return dispatch.NestedInvocation{Command: command, RawArgs: raw}, nil
}

func rhinapiCommandWord(command string) bool {
	if command == "" || len(command) > rhinapiPickMaxCommand {
		return false
	}
	for _, r := range command {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '_' || r == '-':
		default:
			return false
		}
	}
	return true
}

// addSession mints the session plus one reusable navigation token per page and
// one one-shot token per choice. Admission (session count / byte cap) is checked
// under the same lock that publishes the tokens, so a full store never leaks a
// half-offered menu.
func (p *RhinAPIPicker) addSession(scope, title string, pages []rhinapiPageState, cost int) (*rhinapiSession, error) {
	id, err := newOpaqueToken()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	session := &rhinapiSession{id: id, scope: scope, title: title, exp: now.Add(rhinapiPickTTL), pages: pages}
	for i := range session.pages {
		nav, err := newOpaqueToken()
		if err != nil {
			return nil, err
		}
		session.pages[i].nav = nav
		cost += len(nav)
		for j := range session.pages[i].rows {
			token, err := newOpaqueToken()
			if err != nil {
				return nil, err
			}
			session.pages[i].rows[j].token = token
			cost += len(token)
		}
	}
	session.bytes = cost

	p.mu.Lock()
	defer p.mu.Unlock()
	p.pruneLocked(now)
	if len(p.sessions) >= rhinapiPickMaxSessions || p.bytes+cost > rhinapiPickMaxBytes {
		return nil, &dispatch.UsageError{
			Message: "terlalu banyak menu RhinAPI yang menunggu. coba lagi nanti ya.",
		}
	}
	p.sessions[id] = session
	p.bytes += cost
	for i := range session.pages {
		page := &session.pages[i]
		p.tokens[page.nav] = &rhinapiToken{session: id, page: i, nav: true, exp: session.exp}
		for _, row := range page.rows {
			if row.jump > 0 {
				p.tokens[row.token] = &rhinapiToken{session: id, page: row.jump - 1, nav: true, exp: session.exp}
				continue
			}
			p.tokens[row.token] = &rhinapiToken{
				session: id, page: i, inv: row.inv, exp: session.exp,
			}
		}
	}
	return session, nil
}

// sendPage delivers one cached page as exactly one message: native when the
// platform can carry it, otherwise the complete text fallback. The fallback is
// decided strictly BEFORE the send; a failed native send drops the session so no
// orphaned button can ever run and no second message can appear.
func (p *RhinAPIPicker) sendPage(ctx context.Context, cc *dispatch.CommandContext, session *rhinapiSession, page int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if session == nil || page < 0 || page >= len(session.pages) {
		return &dispatch.UsageError{Message: rhinapiPickStale}
	}
	prefix := menuPrefix(cc.Envelope.Prefix)
	if p.deps == nil || p.deps.InteractiveSender == nil {
		return p.replyComplete(ctx, cc, rhinapiFallbackText(prefix, session.pages, page))
	}
	msg, err := rhinapiPageMessage(prefix, session.title, session.pages, page)
	if err != nil {
		// The builder refused before any send: the text card is still complete.
		return p.replyComplete(ctx, cc, rhinapiFallbackText(prefix, session.pages, page))
	}
	cc.MarkNoRetry()
	if err := p.deps.InteractiveSender.SendInteractive(ctx, cc.Envelope.ChatJID, msg); err != nil {
		p.dropSession(session.id)
		return fmt.Errorf("rhinapi picker: %w", err)
	}
	cc.MarkEffect()
	return nil
}

// replyComplete sends the one complete text message of this request.
func (p *RhinAPIPicker) replyComplete(ctx context.Context, cc *dispatch.CommandContext, text string) error {
	if cc.Reply == nil {
		return &dispatch.UsageError{Message: "pengirim pesan belum tersedia."}
	}
	cc.MarkNoRetry()
	if err := cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, text); err != nil {
		return fmt.Errorf("rhinapi picker: %w", err)
	}
	cc.MarkEffect()
	return nil
}

// rhinapiPageMessage builds the single native message of one page: its complete
// body plus at most 10 selectable rows, with the prev/next links riding the same
// payload as quick replies. A body-only page of a longer document keeps just the
// two navigation actions.
func rhinapiPageMessage(prefix, title string, pages []rhinapiPageState, page int) (*waE2E.Message, error) {
	state := pages[page]
	header := clampRunes(title, rhinapiPickMaxTitle)
	var nav []interactive.QuickReply
	if page > 0 {
		nav = append(nav, interactive.QuickReply{
			Title: "Sebelumnya",
			ID:    rhinapiPickID(prefix, pages[page-1].nav),
		})
	}
	if page+1 < len(pages) {
		nav = append(nav, interactive.QuickReply{
			Title: "Berikutnya",
			ID:    rhinapiPickID(prefix, pages[page+1].nav),
		})
	}
	if len(state.rows) == 0 {
		if len(nav) == 0 {
			return nil, errors.New("rhinapi picker: page has no action")
		}
		return interactive.BuildNativeFlowQuickReplies(header, state.body, rhinapiPickPageFooter(pages, page), nav)
	}
	rows := make([]interactive.ListRow, 0, len(state.rows))
	for _, row := range state.rows {
		rows = append(rows, interactive.ListRow{Title: row.title, RowID: rhinapiPickID(prefix, row.token)})
	}
	sections := []interactive.ListSection{{Title: "Pilihan", Rows: rows}}
	return interactive.BuildListMessageWithActions(header, state.body, rhinapiPickButton, "", sections, nav, nil)
}

// rhinapiPickPageFooter is UI-only page chrome for a navigation-only page.
func rhinapiPickPageFooter(pages []rhinapiPageState, page int) string {
	if len(pages) < 2 {
		return ""
	}
	return fmt.Sprintf("Halaman %d/%d", page+1, len(pages))
}

// rhinapiFallbackText is one complete text card: the whole body plus every
// current choice (and the available navigation) in copy-pasteable command
// syntax. Used only before a send.
func rhinapiFallbackText(prefix string, pages []rhinapiPageState, page int) string {
	state := pages[page]
	var lines []string
	for _, row := range state.rows {
		lines = append(lines, uiItem(row.title+": "+uiCommand(rhinapiPickID(prefix, row.token))))
	}
	var nav []string
	if page > 0 {
		nav = append(nav, uiCommand(rhinapiPickID(prefix, pages[page-1].nav)))
	}
	if page+1 < len(pages) {
		nav = append(nav, uiCommand(rhinapiPickID(prefix, pages[page+1].nav)))
	}
	if len(nav) > 0 {
		lines = append(lines, uiFact("Navigasi", strings.Join(nav, " · ")))
	}
	if len(lines) == 0 {
		return state.body
	}
	return state.body + "\n\n" + strings.Join(lines, "\n")
}

// rhinapiPickID is the ONLY id shape this seam emits: the registered internal
// route plus one opaque token. No command, JID, URL or number rides here.
func rhinapiPickID(prefix, token string) string {
	return prefix + "rhinapi_pick " + token
}

// lookup resolves one tap. Chat+requester+expiry are checked before anything is
// consumed; an expired or foreign token never reveals whether it once existed.
func (p *RhinAPIPicker) lookup(env ingest.Envelope, token string) (*rhinapiToken, *rhinapiSession, error) {
	scope := confirmScope(env)
	if scope == "" || token == "" {
		return nil, nil, &dispatch.UsageError{Message: rhinapiPickStale}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	p.pruneLocked(now)
	entry, ok := p.tokens[token]
	if !ok || !now.Before(entry.exp) {
		return nil, nil, &dispatch.UsageError{Message: rhinapiPickStale}
	}
	session, ok := p.sessions[entry.session]
	if !ok || session.scope != scope || !now.Before(session.exp) {
		return nil, nil, &dispatch.UsageError{Message: rhinapiPickStale}
	}
	return entry, session, nil
}

// pickHandler serves both token kinds. A navigation tap re-renders the cached
// page (no provider call, no charge). An action tap consumes its one-shot token
// before the nested attempt and runs the stored invocation at most once.
func (p *RhinAPIPicker) pickHandler() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if p == nil || cc == nil {
			return &dispatch.UsageError{Message: rhinapiPickStale}
		}
		token := ""
		if len(cc.Envelope.Args) > 0 {
			token = strings.TrimSpace(cc.Envelope.Args[0])
		}
		entry, session, err := p.lookup(cc.Envelope, token)
		if err != nil {
			return err
		}
		if entry.nav {
			return p.sendPage(ctx, cc, session, entry.page)
		}
		if p.executor == nil {
			// Nothing was attempted, so the menu stays usable once the parent
			// wires the nested runner.
			return &dispatch.UsageError{Message: rhinapiPickNoExecutor}
		}
		// Validate and consume the one-shot action token BEFORE the nested
		// attempt: even an unknown/ambiguous outcome can never replay it, while
		// the cached page links stay usable until the session expires.
		if !p.takeActionToken(cc.Envelope, token) {
			return &dispatch.UsageError{Message: rhinapiPickStale}
		}
		cc.MarkNoRetry()
		if err := p.executor(ctx, entry.inv); err != nil {
			return rhinapiPickActionFailure(entry.inv, err)
		}
		cc.MarkEffect()
		return nil
	}
}

// rhinapiPickActionFailure keeps the nested command's honest FailureNote (or
// names the failed action) instead of letting the parent dispatcher emit a
// generic "command rhinapi_pick gagal diproses" bubble.
func rhinapiPickActionFailure(inv dispatch.NestedInvocation, err error) error {
	var usage *dispatch.UsageError
	if errors.As(err, &usage) {
		return err
	}
	label := strings.TrimSpace(inv.Command)
	if raw := strings.TrimSpace(inv.RawArgs); raw != "" {
		label += " " + raw
	}
	note := "aksi " + uiCommand(clampRunes(label, 60)) + " gagal dijalankan."
	var child *dispatch.FailureNote
	if errors.As(err, &child) && strings.TrimSpace(child.Note) != "" {
		note = "aksi " + uiCommand(clampRunes(label, 60)) + " gagal: " + child.Note
	}
	return &dispatch.FailureNote{Note: note, Err: err, ExplainNoop: true}
}

// takeActionToken removes exactly one action token after re-checking
// chat+requester+expiry+kind under the lock. False means the tap lost a race or
// was never valid, so the caller must not execute anything.
func (p *RhinAPIPicker) takeActionToken(env ingest.Envelope, token string) bool {
	scope := confirmScope(env)
	if scope == "" || token == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	p.pruneLocked(now)
	entry, ok := p.tokens[token]
	if !ok || entry.nav || !now.Before(entry.exp) {
		return false
	}
	session, ok := p.sessions[entry.session]
	if !ok || session.scope != scope || !now.Before(session.exp) {
		return false
	}
	delete(p.tokens, token)
	return true
}

// dropSession deletes one session and every token it owns.
func (p *RhinAPIPicker) dropSession(id string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dropSessionLocked(id)
}

func (p *RhinAPIPicker) dropSessionLocked(id string) {
	session, ok := p.sessions[id]
	if !ok {
		return
	}
	delete(p.sessions, id)
	p.bytes -= session.bytes
	if p.bytes < 0 {
		p.bytes = 0
	}
	for _, page := range session.pages {
		delete(p.tokens, page.nav)
		for _, row := range page.rows {
			delete(p.tokens, row.token)
		}
	}
}

// pruneLocked expires whole sessions lazily, under the lock that already guards
// the map: no timer, no goroutine, no background sweep.
func (p *RhinAPIPicker) pruneLocked(now time.Time) {
	for id, session := range p.sessions {
		if !now.Before(session.exp) {
			p.dropSessionLocked(id)
		}
	}
}
