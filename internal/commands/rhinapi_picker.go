// rhinapi_picker.go — the one shareable native picker seam for the RhinAPI
// command families.
//
// Contract (a domain lane calls this instead of building its own UI):
//
//   - A caller offers ONE message with its complete body and every trusted
//     choice in one full scrollable native list. Show folds old multi-page
//     bodies/choices into that same single list; there are no prev/next or
//     page-number navigation controls.
//   - A semantic cached-detail choice (legacy Jump target or explicit
//     RhinAPIChoice.Detail) carries its own opaque token and opens a cached
//     entity drilldown view for free. It never refetches or charges; the view
//     has no Prev/Next. Generated "Kembali"/"Halaman N"/"Prev"/"Next" entries
//     are recognized and omitted, never emitted as navigation.
//   - Every row/button id is `.<prefix>rhinapi_pick <opaque>`; the opaque token
//     is a random 128-bit value that resolves only to RAM state. A model or a
//     user can never smuggle a command, URL or number through the id: the
//     stored operation was fixed by the caller at offer time.
//   - State is chat+requester bound, RAM-only, lazily expired (10 minutes) and
//     bounded (128 sessions / ~2 MiB). A restart simply drops everything.
//   - Choosing an ACTION consumes that exact token BEFORE the nested attempt,
//     so one row can run at most once and an ambiguous failure is never
//     retried or re-sent. Cached detail/card views are free reusable tokens.
//   - Exactly one message per offer or detail tap. The text fallback (no
//     native sender, a builder failure, or a body-only detail) runs only
//     BEFORE the send and carries the complete current view. After an
//     ambiguous send there is no fallback and no orphaned token.
//   - Show returning nil means the message really was delivered. Cost mapping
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
	// number of live menus and the text/token cost they hold, never media bytes.
	rhinapiPickMaxSessions = 128
	rhinapiPickMaxBytes    = 2 << 20
	// rhinapiPickMaxPages bounds cached native-flow pages, not list pagination.
	rhinapiPickMaxPages = 500
	// rhinapiPickMaxChoices bounds one native list payload; no list pagination is implied.
	rhinapiPickMaxChoices = 500
	// rhinapiPickTokenBytes matches newOpaqueToken's 16-byte raw URL-safe base64.
	rhinapiPickTokenBytes = 22
	// rhinapiPickMaxBody is the largest body one offered message/view may carry.
	// It is a hard safety bound per cached view; overflow root bodies become
	// concise overview + cached detail rows, never a giant joined body.
	rhinapiPickMaxBody = 8000
	// Header and row visible titles are short; complete row labels stay in
	// descriptions and are never moved to a body legend.
	rhinapiPickMaxTitle = 60
	rhinapiPickRowTitle = 24
	// rhinapiPickMaxRawArgs matches dispatch's nested raw-args limit so a stored
	// operation accepted here can actually run through ExecuteNested.
	rhinapiPickMaxRawArgs = 4096
	// rhinapiPickMaxCommand matches dispatch's nested command-name limit.
	rhinapiPickMaxCommand = 64
)

const (
	rhinapiPickDefaultTitle = "Rhinzero"
	rhinapiPickButton       = "Pilih"
)

const (
	rhinapiPickStale      = "pilihan ini ga dikenal atau udah kedaluwarsa nih. mulai lagi dari menu command ya."
	rhinapiPickNoMenu     = "menu pilihannya belum nyala nih, coba lagi bentar ya."
	rhinapiPickNoExecutor = "aksi ini belum bisa dijalanin dari tombol."
)

// RhinAPIDetail is cached entity content opened for free by a choice row. Its
// Choices are trusted actions only (no nested Jump/Detail), so a detail tap can
// never trigger a fetch until the user explicitly taps an action.
type RhinAPIDetail struct {
	Body    string
	Choices []RhinAPIChoice
	CTAs    []interactive.CTA
}

// RhinAPIChoice is one trusted selectable action or cached-detail choice.
// Command is the registered operation the caller decided on (never a URL or a
// model-supplied string) and RawArgs is its prepared argument text. Jump keeps
// caller compatibility with legacy page indices and becomes a semantic cached
// detail choice unless its label is generated navigation.
type RhinAPIChoice struct {
	Title       string
	Description string
	Command     string
	RawArgs     string
	Jump        int
	Detail      *RhinAPIDetail
}

// RhinAPIPage is one input slice of a caller's read: a complete body plus the
// choices that belong to it. Show folds pages into one full list; semantic Jump
// targets become free cached detail views and generated navigation is omitted.
type RhinAPIPage struct {
	Title   string
	Body    string
	Choices []RhinAPIChoice
	// Kind names one row ("Suara", "Hasil") when a row has no purpose of its own.
	Kind string
	// CTAs optionally attach validated external link buttons.
	CTAs []interactive.CTA
	// Cards optionally hold a cached visual deck (2-10 items) shown for free
	// through the "Lihat kartu" quick reply. Every card still needs a media
	// header; invalid/insufficient decks are ignored and the picker stays.
	Cards []rhinapiCard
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

// rhinapiPageIn / rhinapiChoiceState / rhinapiDetailState / rhinapiPickView are
// frozen at creation: a live entry is never mutated, only deleted, so a handler
// can read its copy without holding the lock.
type rhinapiPageIn struct {
	title, body string
	kind        string
	choices     []rhinapiChoiceState
	ctas        []interactive.CTA
	cards       []rhinapiCard
}

type rhinapiChoiceState struct {
	title       string
	description string
	inv         dispatch.NestedInvocation
	jump        int
	generated   bool
	detail      *rhinapiDetailState
}

type rhinapiDetailState struct {
	body    string
	choices []rhinapiChoiceState
	ctas    []interactive.CTA
}

type rhinapiPickSection struct {
	title string
	rows  []rhinapiRowState
}

type rhinapiPickView struct {
	body      string
	sections  []rhinapiPickSection
	ctas      []interactive.CTA
	cards     []rhinapiCard
	cardToken string
}

func (v rhinapiPickView) allRows() []rhinapiRowState {
	var out []rhinapiRowState
	for _, sec := range v.sections {
		out = append(out, sec.rows...)
	}
	return out
}

type rhinapiRowState struct {
	title       string
	description string
	token       string
	inv         dispatch.NestedInvocation
	view        int // cached detail view index when inv.Command is empty
}

type rhinapiSession struct {
	id    string
	scope string // chat:sender captured at offer time
	title string // UI header
	exp   time.Time
	bytes int
	views []rhinapiPickView
}

type rhinapiToken struct {
	session string
	action  bool
	cards   bool
	view    int
	inv     dispatch.NestedInvocation
	exp     time.Time
}

type rhinapiFrozen struct {
	views []rhinapiPickView
	cost  int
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
		Description: "internal action with a scoped one-shot token",
		Handler:     p.pickHandler(),
	})
}

// Offer shows one full list: the complete body plus its trusted choices. It is
// the same code path as Show, so full-list bounds, cached details, the single
// send and the text fallback can never diverge between the two entry points.
func (p *RhinAPIPicker) Offer(ctx context.Context, cc *dispatch.CommandContext, title, body string, choices []RhinAPIChoice) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return p.Show(ctx, cc, title, []RhinAPIPage{{Body: body, Choices: choices}})
}

// Show validates the supplied pages, freezes their full-list/cached-detail
// views, then delivers the root view as ONE message. Returning nil means that
// message really was delivered; every failure before the send leaves nothing
// behind and no charge decision (that mapping stays with the caller).
func (p *RhinAPIPicker) Show(ctx context.Context, cc *dispatch.CommandContext, title string, pages []RhinAPIPage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if p == nil || cc == nil {
		return &dispatch.UsageError{Message: rhinapiPickNoMenu}
	}
	scope := confirmScope(cc.Envelope)
	if scope == "" {
		return &dispatch.UsageError{Message: "konteks chat/pengirim ga lengkap nih, menunya ga bisa dibuat."}
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = rhinapiPickDefaultTitle
	}
	frozen, err := rhinapiFreezePages(pages)
	if err != nil {
		return err
	}
	root := frozen.views[0]
	// Standalone links require no tokens and can use the regular proto sender.
	if len(root.allRows()) == 0 && len(root.ctas) > 0 && len(root.cards) < 2 {
		return p.deps.replyResultLinks(ctx, cc, title, root.body, root.ctas)
	}
	// A body with nothing to choose, link, or show as cards is pure text: no
	// session, no token, one complete reply even when the native sender exists.
	if len(root.allRows()) == 0 && len(root.ctas) == 0 && len(root.cards) < 2 {
		return p.replyComplete(ctx, cc, root.body)
	}
	cost := frozen.cost + len(title)
	session, err := p.addSession(scope, title, frozen, cost)
	if err != nil {
		return err
	}
	if err := p.sendList(ctx, cc, session, 0); err != nil {
		// The offered message was never confirmed delivered, so nothing may stay
		// reachable from it (a native ambiguous failure already dropped it).
		p.dropSession(session.id)
		return err
	}
	return nil
}

// rhinapiFreezePages validates and copies the caller's payload into frozen
// full-list and cached-detail views. Nothing is truncated or silently dropped:
// oversized single bodies or invalid choices are honest usage errors before
// state/send; old multi-page bodies become concise overview + cached details.
func rhinapiFreezePages(pages []RhinAPIPage) (rhinapiFrozen, error) {
	if len(pages) == 0 {
		return rhinapiFrozen{}, &dispatch.UsageError{Message: "ga ada pilihan buat ditampilin nih."}
	}
	if len(pages) > rhinapiPickMaxPages {
		return rhinapiFrozen{}, &dispatch.UsageError{
			Message: fmt.Sprintf("bagian pilihannya kebanyakan nih (maks %d).", rhinapiPickMaxPages),
		}
	}
	in := make([]rhinapiPageIn, len(pages))
	cost := 0
	plannedRows := 0
	budgetExceeded := func() error {
		if cost+plannedRows*rhinapiPickTokenBytes > rhinapiPickMaxBytes {
			return &dispatch.UsageError{Message: "menu yang nunggu kebanyakan nih. coba lagi bentar ya."}
		}
		return nil
	}
	for i, page := range pages {
		body := page.Body
		if strings.TrimSpace(body) == "" {
			return rhinapiFrozen{}, &dispatch.UsageError{Message: fmt.Sprintf("bagian %d kosong nih.", i+1)}
		}
		if utf8.RuneCountInString(body) > rhinapiPickMaxBody {
			return rhinapiFrozen{}, &dispatch.UsageError{
				Message: fmt.Sprintf("bagian %d kepanjangan nih (maks %d karakter).",
					i+1, rhinapiPickMaxBody),
			}
		}
		if len(page.Choices) > rhinapiPickMaxChoices {
			return rhinapiFrozen{}, &dispatch.UsageError{
				Message: fmt.Sprintf("bagian %d isinya %d pilihan (maks %d).",
					i+1, len(page.Choices), rhinapiPickMaxChoices),
			}
		}
		cost += len(body)
		if err := budgetExceeded(); err != nil {
			return rhinapiFrozen{}, err
		}
		pin := rhinapiPageIn{title: strings.TrimSpace(page.Title), body: body, kind: fallback(strings.TrimSpace(page.Kind), "Pilihan")}
		var costAdd int
		pin.ctas, costAdd = rhinapiFreezeCTAs(page.CTAs)
		cost += costAdd
		pin.cards, costAdd = rhinapiFreezeCards(page.Cards)
		cost += costAdd
		for j, choice := range page.Choices {
			state, ccost, err := rhinapiFreezeChoice(choice, i, j, len(pages))
			if err != nil {
				return rhinapiFrozen{}, err
			}
			cost += ccost
			if !state.generated {
				plannedRows++
			}
			if state.detail != nil {
				plannedRows += len(state.detail.choices)
			}
			if err := budgetExceeded(); err != nil {
				return rhinapiFrozen{}, err
			}
			pin.choices = append(pin.choices, state)
		}
		in[i] = pin
	}

	targets := map[int]bool{}
	for _, page := range in {
		for _, choice := range page.choices {
			if choice.jump != 0 && !choice.generated {
				targets[choice.jump-1] = true
			}
		}
	}
	hasSemanticJump := len(targets) > 0
	var rootPages, extraPages []int
	if hasSemanticJump {
		rootPages = []int{0}
		for i := 1; i < len(in); i++ {
			if !targets[i] {
				extraPages = append(extraPages, i)
			}
		}
	} else {
		for i := range in {
			rootPages = append(rootPages, i)
		}
	}

	frozen := rhinapiFrozen{cost: cost}
	frozen.views = append(frozen.views, rhinapiPickView{}) // root always index 0
	nextView := func() int {
		frozen.views = append(frozen.views, rhinapiPickView{})
		return len(frozen.views) - 1
	}
	detailPageView := map[int]int{}
	for i := range in {
		if targets[i] {
			detailPageView[i] = nextView()
		}
	}
	buildRows := func(pageIdx int) []rhinapiRowState {
		page := in[pageIdx]
		rows := make([]rhinapiRowState, 0, len(page.choices))
		for _, choice := range page.choices {
			switch {
			case choice.generated:
				continue
			case choice.detail != nil:
				viewIdx := nextView()
				detailRows := make([]rhinapiRowState, 0, len(choice.detail.choices))
				for _, action := range choice.detail.choices {
					detailRows = append(detailRows, rhinapiRowState{title: action.title, description: action.description, inv: action.inv})
				}
				frozen.views[viewIdx] = rhinapiPickView{
					body:     choice.detail.body,
					sections: rhinapiSections("Pilihan", detailRows, nil),
					ctas:     append([]interactive.CTA(nil), choice.detail.ctas...),
				}
				rows = append(rows, rhinapiRowState{title: choice.title, description: choice.description, view: viewIdx})
			case choice.jump != 0:
				viewIdx, ok := detailPageView[choice.jump-1]
				if !ok {
					viewIdx = nextView()
					detailPageView[choice.jump-1] = viewIdx
				}
				rows = append(rows, rhinapiRowState{title: choice.title, description: choice.description, view: viewIdx})
			default:
				rows = append(rows, rhinapiRowState{title: choice.title, description: choice.description, inv: choice.inv})
			}
		}
		return rows
	}

	for i := range in {
		viewIdx, ok := detailPageView[i]
		if !ok {
			continue
		}
		rows := buildRows(i)
		frozen.views[viewIdx] = rhinapiPickView{
			body:     in[i].body,
			sections: rhinapiSections(in[i].kind, rows, nil),
			ctas:     append([]interactive.CTA(nil), in[i].ctas...),
			cards:    append([]rhinapiCard(nil), in[i].cards...),
		}
	}

	combinedBodies := make([]string, 0, len(rootPages))
	for _, idx := range rootPages {
		combinedBodies = append(combinedBodies, in[idx].body)
	}
	combined := strings.Join(combinedBodies, "\n\n")
	common := rhinapiCommonLines(combinedBodies)
	switch {
	case hasSemanticJump:
		rootRows := buildRows(0)
		var extraRows []rhinapiRowState
		for _, idx := range extraPages {
			rows := buildRows(idx)
			viewIdx := nextView()
			frozen.views[viewIdx] = rhinapiPickView{
				body:     in[idx].body,
				sections: rhinapiSections(in[idx].kind, rows, nil),
				ctas:     append([]interactive.CTA(nil), in[idx].ctas...),
				cards:    append([]rhinapiCard(nil), in[idx].cards...),
			}
			extraRows = append(extraRows, rhinapiRowState{title: rhinapiChunkTitle(in[idx], common), view: viewIdx})
		}
		frozen.views[0] = rhinapiPickView{
			body:     in[0].body,
			sections: rhinapiSections(in[0].kind, rootRows, extraRows),
			ctas:     append([]interactive.CTA(nil), in[0].ctas...),
			cards:    append([]rhinapiCard(nil), in[0].cards...),
		}
	case utf8.RuneCountInString(combined) <= rhinapiPickMaxBody:
		var allRows []rhinapiRowState
		var ctas []interactive.CTA
		var cards []rhinapiCard
		for _, idx := range rootPages {
			allRows = append(allRows, buildRows(idx)...)
			ctas = append(ctas, in[idx].ctas...)
			cards = append(cards, in[idx].cards...)
		}
		ctas = rhinapiDedupeCTAs(ctas)
		if len(cards) < 2 || len(cards) > rhinapiCardMaxCards {
			cards = nil
		}
		frozen.views[0] = rhinapiPickView{
			body:     combined,
			sections: rhinapiSections(in[0].kind, allRows, nil),
			ctas:     ctas,
			cards:    cards,
		}
	default:
		var primaryRows []rhinapiRowState
		var ctas []interactive.CTA
		var cards []rhinapiCard
		for _, idx := range rootPages {
			primaryRows = append(primaryRows, buildRows(idx)...)
			ctas = append(ctas, in[idx].ctas...)
			cards = append(cards, in[idx].cards...)
		}
		ctas = rhinapiDedupeCTAs(ctas)
		if len(cards) < 2 || len(cards) > rhinapiCardMaxCards {
			cards = nil
		}
		var chunkRows []rhinapiRowState
		for _, idx := range rootPages {
			viewIdx := nextView()
			frozen.views[viewIdx] = rhinapiPickView{body: in[idx].body}
			chunkRows = append(chunkRows, rhinapiRowState{title: rhinapiChunkTitle(in[idx], common), view: viewIdx})
		}
		frozen.views[0] = rhinapiPickView{
			body:     rhinapiOverviewBody(common),
			sections: rhinapiSections(in[0].kind, primaryRows, chunkRows),
			ctas:     ctas,
			cards:    cards,
		}
	}
	for _, view := range frozen.views {
		if len(view.allRows()) > rhinapiPickMaxChoices {
			return rhinapiFrozen{}, &dispatch.UsageError{
				Message: fmt.Sprintf("pilihannya kebanyakan buat satu tampilan nih (maks %d).", rhinapiPickMaxChoices),
			}
		}
	}
	rowTokens := 0
	for _, view := range frozen.views {
		if len(view.cards) >= 2 {
			rowTokens++
		}
		rowTokens += len(view.allRows())
	}
	if frozen.cost+rowTokens*rhinapiPickTokenBytes > rhinapiPickMaxBytes {
		return rhinapiFrozen{}, &dispatch.UsageError{
			Message: "menu yang nunggu kebanyakan nih. coba lagi bentar ya.",
		}
	}
	return frozen, nil
}

func rhinapiFreezeChoice(choice RhinAPIChoice, pageIdx, choiceIdx, pageCount int) (rhinapiChoiceState, int, error) {
	title := strings.TrimSpace(choice.Title)
	if title == "" {
		return rhinapiChoiceState{}, 0, &dispatch.UsageError{
			Message: fmt.Sprintf("pilihan %d di bagian %d ga ada judulnya nih.", choiceIdx+1, pageIdx+1),
		}
	}
	kinds := 0
	if choice.Detail != nil {
		kinds++
	}
	if choice.Jump != 0 {
		kinds++
	}
	if strings.TrimSpace(choice.Command) != "" || strings.TrimSpace(choice.RawArgs) != "" {
		kinds++
	}
	if kinds != 1 {
		return rhinapiChoiceState{}, 0, &dispatch.UsageError{
			Message: fmt.Sprintf("pilihan %d di bagian %d ga valid nih.", choiceIdx+1, pageIdx+1),
		}
	}
	state := rhinapiChoiceState{title: title, description: strings.TrimSpace(choice.Description)}
	cost := len(title) + len(state.description)
	switch {
	case choice.Detail != nil:
		detail, dcost, err := rhinapiFreezeDetail(*choice.Detail)
		if err != nil {
			return rhinapiChoiceState{}, 0, err
		}
		state.detail = detail
		cost += dcost
	case choice.Jump != 0:
		if choice.Jump < 1 || choice.Jump > pageCount || choice.Jump == pageIdx+1 {
			return rhinapiChoiceState{}, 0, &dispatch.UsageError{
				Message: fmt.Sprintf("pilihan %d di bagian %d ngarah ke bagian yang ga valid nih.", choiceIdx+1, pageIdx+1),
			}
		}
		state.jump = choice.Jump
		state.generated = rhinapiGeneratedNavLabel(title)
	default:
		inv, err := rhinapiTrustedInvocation(choice)
		if err != nil {
			return rhinapiChoiceState{}, 0, err
		}
		state.inv = inv
		cost += len(inv.Command) + len(inv.RawArgs)
	}
	return state, cost, nil
}

func rhinapiFreezeDetail(detail RhinAPIDetail) (*rhinapiDetailState, int, error) {
	if strings.TrimSpace(detail.Body) == "" {
		return nil, 0, &dispatch.UsageError{Message: "rincian pilihannya kosong nih."}
	}
	if utf8.RuneCountInString(detail.Body) > rhinapiPickMaxBody {
		return nil, 0, &dispatch.UsageError{
			Message: fmt.Sprintf("rincian pilihannya kepanjangan nih (maks %d karakter).", rhinapiPickMaxBody),
		}
	}
	if len(detail.Choices) > rhinapiPickMaxChoices {
		return nil, 0, &dispatch.UsageError{
			Message: fmt.Sprintf("rincian pilihannya kebanyakan nih (maks %d).", rhinapiPickMaxChoices),
		}
	}
	state := &rhinapiDetailState{body: detail.Body}
	cost := len(detail.Body)
	ctas, ccost := rhinapiFreezeCTAs(detail.CTAs)
	state.ctas = ctas
	cost += ccost
	for _, choice := range detail.Choices {
		title := strings.TrimSpace(choice.Title)
		if title == "" {
			return nil, 0, &dispatch.UsageError{Message: "aksi rinciannya ga ada judulnya nih."}
		}
		if choice.Jump != 0 || choice.Detail != nil {
			return nil, 0, &dispatch.UsageError{Message: "rincian pilihan cuma bisa berisi aksi ya."}
		}
		inv, err := rhinapiTrustedInvocation(choice)
		if err != nil {
			return nil, 0, err
		}
		state.choices = append(state.choices, rhinapiChoiceState{title: title, description: strings.TrimSpace(choice.Description), inv: inv})
		cost += len(title) + len(choice.Description) + len(inv.Command) + len(inv.RawArgs)
		if cost > rhinapiPickMaxBytes {
			return nil, 0, &dispatch.UsageError{Message: "menu yang nunggu kebanyakan nih. coba lagi bentar ya."}
		}
	}
	return state, cost, nil
}

func rhinapiGeneratedNavLabel(title string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(title))
	switch trimmed {
	case "kembali", "sebelumnya", "berikutnya", "previous", "prev", "next":
		return true
	}
	fields := strings.Fields(trimmed)
	if len(fields) != 2 || fields[0] != "halaman" {
		return false
	}
	for _, r := range fields[1] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return fields[1] != ""
}

func rhinapiFreezeCTAs(ctas []interactive.CTA) ([]interactive.CTA, int) {
	var out []interactive.CTA
	seen := map[string]bool{}
	cost := 0
	for _, cta := range ctas {
		label := strings.TrimSpace(cta.Text)
		safeURL, err := rhinapiResearchPublicURL(cta.URL)
		if label == "" || err != nil || safeURL == "" || seen[safeURL] {
			continue
		}
		seen[safeURL] = true
		out = append(out, interactive.CTA{Text: clampRunes(label, 30), URL: safeURL})
		cost += len(label) + len(safeURL)
	}
	return out, cost
}

func rhinapiDedupeCTAs(ctas []interactive.CTA) []interactive.CTA {
	var out []interactive.CTA
	seen := map[string]bool{}
	for _, cta := range ctas {
		if seen[cta.URL] {
			continue
		}
		seen[cta.URL] = true
		out = append(out, cta)
	}
	return out
}

func rhinapiFreezeCards(cards []rhinapiCard) ([]rhinapiCard, int) {
	if len(cards) < 2 || len(cards) > rhinapiCardMaxCards {
		return nil, 0
	}
	copied := make([]rhinapiCard, 0, len(cards))
	cost := 0
	for _, card := range cards {
		title := strings.TrimSpace(card.Title)
		body := strings.TrimSpace(card.Body)
		if title == "" || utf8.RuneCountInString(body) > rhinapiCardMaxBody ||
			strings.Count(body, "\n")+1 > rhinapiCardMaxLines {
			return nil, 0
		}
		if card.CTAURL != "" {
			safe, err := rhinapiResearchPublicURL(card.CTAURL)
			if err != nil || safe == "" {
				return nil, 0
			}
			card.CTAURL = safe
			if strings.TrimSpace(card.CTALabel) == "" {
				card.CTALabel = "Buka tautan"
			}
		}
		card.Title = title
		card.Body = body
		card.image = nil
		card.mediaOnly = false
		card.generatedHeader = false
		card.MediaURLs = append([]string(nil), card.MediaURLs...)
		card.Buttons = nil
		copied = append(copied, card)
		cost += len(title) + len(body) + len(card.CTAURL)
	}
	return copied, cost
}

func rhinapiSections(primaryTitle string, primary, extra []rhinapiRowState) []rhinapiPickSection {
	var out []rhinapiPickSection
	if len(primary) > 0 {
		out = append(out, rhinapiPickSection{title: primaryTitle, rows: primary})
	}
	if len(extra) > 0 {
		out = append(out, rhinapiPickSection{title: "Rincian", rows: extra})
	}
	return out
}

func rhinapiCommonLines(bodies []string) []string {
	if len(bodies) == 0 {
		return nil
	}
	split := make([][]string, len(bodies))
	for i, body := range bodies {
		split[i] = strings.Split(body, "\n")
	}
	var common []string
	for idx := 0; ; idx++ {
		if idx >= len(split[0]) || idx >= 6 {
			break
		}
		line := strings.TrimSpace(split[0][idx])
		same := true
		for _, lines := range split[1:] {
			if idx >= len(lines) || strings.TrimSpace(lines[idx]) != line {
				same = false
				break
			}
		}
		if !same {
			break
		}
		common = append(common, line)
	}
	for len(common) > 0 && common[len(common)-1] == "" {
		common = common[:len(common)-1]
	}
	return common
}

func rhinapiOverviewBody(common []string) string {
	for _, line := range common {
		if strings.TrimSpace(line) != "" {
			return clampRunes(strings.TrimSpace(line), 300)
		}
	}
	return "Pilih rincian di bawah untuk membuka isinya."
}

func rhinapiChunkTitle(page rhinapiPageIn, common []string) string {
	if title := strings.TrimSpace(page.title); title != "" {
		return clampRunes(title, 60)
	}
	skip := map[string]bool{}
	for _, line := range common {
		skip[strings.TrimSpace(line)] = true
	}
	for _, raw := range strings.Split(page.body, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || skip[line] || strings.Contains(line, "://") {
			continue
		}
		line = strings.TrimLeft(line, "-*_> ")
		line = strings.TrimSpace(line)
		if line == "" || skip[line] || strings.Contains(line, "://") {
			continue
		}
		// A chunk title is a concise derived summary; the complete chunk body
		// stays in its cached detail view, never in the root body/legend.
		return clampRunes(line, 60)
	}
	return "Rincian"
}

// rhinapiTrustedInvocation accepts only a plain registered command word plus
// bounded raw args, matching dispatch's own nested limits. A stored operation
// that could never run (or that looks like a URL) is refused at offer time.
func rhinapiTrustedInvocation(choice RhinAPIChoice) (dispatch.NestedInvocation, error) {
	command := strings.ToLower(strings.TrimSpace(choice.Command))
	if !rhinapiCommandWord(command) {
		return dispatch.NestedInvocation{}, &dispatch.UsageError{Message: "operasi pilihannya ga valid nih."}
	}
	raw := strings.TrimSpace(choice.RawArgs)
	if len(raw) > rhinapiPickMaxRawArgs {
		return dispatch.NestedInvocation{}, &dispatch.UsageError{Message: "argumen pilihannya kepanjangan nih."}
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

// addSession mints one token per row plus one cached-card token per view.
// Admission (session count / byte cap) is checked under the same lock that
// publishes the tokens, so a full store never leaks a half-offered menu.
func (p *RhinAPIPicker) addSession(scope, title string, frozen rhinapiFrozen, cost int) (*rhinapiSession, error) {
	rowTokens := 0
	for vi := range frozen.views {
		if len(frozen.views[vi].cards) >= 2 {
			rowTokens++
		}
		rowTokens += len(frozen.views[vi].allRows())
	}
	now := time.Now()
	p.mu.Lock()
	p.pruneLocked(now)
	if len(p.sessions) >= rhinapiPickMaxSessions || p.bytes+cost+rowTokens*rhinapiPickTokenBytes > rhinapiPickMaxBytes {
		p.mu.Unlock()
		return nil, &dispatch.UsageError{
			Message: "menu yang nunggu kebanyakan nih. coba lagi bentar ya.",
		}
	}
	p.mu.Unlock()
	id, err := newOpaqueToken()
	if err != nil {
		return nil, err
	}
	views := frozen.views
	for vi := range views {
		if len(views[vi].cards) >= 2 {
			token, err := newOpaqueToken()
			if err != nil {
				return nil, err
			}
			views[vi].cardToken = token
			cost += len(token)
		}
		for si := range views[vi].sections {
			for ri := range views[vi].sections[si].rows {
				token, err := newOpaqueToken()
				if err != nil {
					return nil, err
				}
				views[vi].sections[si].rows[ri].token = token
				cost += len(token)
			}
		}
	}
	session := &rhinapiSession{id: id, scope: scope, title: title, exp: now.Add(rhinapiPickTTL), bytes: cost, views: views}

	p.mu.Lock()
	defer p.mu.Unlock()
	p.pruneLocked(now)
	if len(p.sessions) >= rhinapiPickMaxSessions || p.bytes+cost > rhinapiPickMaxBytes {
		return nil, &dispatch.UsageError{
			Message: "menu yang nunggu kebanyakan nih. coba lagi bentar ya.",
		}
	}
	p.sessions[id] = session
	p.bytes += cost
	for vi, view := range views {
		if view.cardToken != "" {
			p.tokens[view.cardToken] = &rhinapiToken{session: id, cards: true, view: vi, exp: session.exp}
		}
		for _, sec := range view.sections {
			for _, row := range sec.rows {
				if row.inv.Command != "" {
					p.tokens[row.token] = &rhinapiToken{session: id, action: true, inv: row.inv, exp: session.exp}
					continue
				}
				p.tokens[row.token] = &rhinapiToken{session: id, view: row.view, exp: session.exp}
			}
		}
	}
	return session, nil
}

// sendList delivers one cached view as exactly one message: native when the
// platform can carry it, otherwise the complete text fallback. The fallback is
// decided strictly BEFORE the send; a failed native send drops the session so
// no orphaned button can ever run and no second message can appear.
func (p *RhinAPIPicker) sendList(ctx context.Context, cc *dispatch.CommandContext, session *rhinapiSession, viewIndex int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if session == nil || viewIndex < 0 || viewIndex >= len(session.views) {
		return &dispatch.UsageError{Message: rhinapiPickStale}
	}
	view := session.views[viewIndex]
	prefix := menuPrefix(cc.Envelope.Prefix)
	if p.deps == nil || p.deps.InteractiveSender == nil {
		return p.replyComplete(ctx, cc, rhinapiFallbackText(prefix, view))
	}
	msg, err := rhinapiListMessage(prefix, session.title, view)
	if err != nil {
		// The builder refused before any send: the text card is still complete.
		return p.replyComplete(ctx, cc, rhinapiFallbackText(prefix, view))
	}
	cc.MarkNoRetry()
	if err := p.deps.InteractiveSender.SendInteractive(ctx, cc.Envelope.ChatJID, msg); err != nil {
		p.dropSession(session.id)
		return fmt.Errorf("rhinapi picker: %w", err)
	}
	cc.MarkEffect()
	return nil
}

// sendCards shows the cached visual deck of one view for free. If the deck
// cannot be prepared as a valid carousel before any send, the view is shown
// instead; an ambiguous send is never replayed.
func (p *RhinAPIPicker) sendCards(ctx context.Context, cc *dispatch.CommandContext, session *rhinapiSession, viewIndex int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if session == nil || viewIndex < 0 || viewIndex >= len(session.views) || len(session.views[viewIndex].cards) < 2 {
		return &dispatch.UsageError{Message: rhinapiPickStale}
	}
	state := session.views[viewIndex]
	cards := append([]rhinapiCard(nil), state.cards...)
	rows := state.allRows()
	if len(cards) == len(rows) {
		prefix := menuPrefix(cc.Envelope.Prefix)
		for i := range cards {
			cards[i].Buttons = []interactive.QuickReply{{
				Title: "Detail",
				ID:    rhinapiPickID(prefix, rows[i].token),
			}}
		}
	}
	handled, err := rhinapiSendCardCarousel(ctx, cc, p.deps, session.title, "", "", cards)
	if err != nil {
		return err
	}
	if handled {
		return nil
	}
	return p.sendList(ctx, cc, session, viewIndex)
}

// replyComplete sends the one complete text message of this request.
func (p *RhinAPIPicker) replyComplete(ctx context.Context, cc *dispatch.CommandContext, text string) error {
	if cc.Reply == nil {
		return &dispatch.UsageError{Message: "pengirim pesannya belum siap nih, coba lagi bentar ya."}
	}
	cc.MarkNoRetry()
	if err := cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, text); err != nil {
		return fmt.Errorf("rhinapi picker: %w", err)
	}
	cc.MarkEffect()
	return nil
}

// rhinapiListMessage builds one native message with all choices in a scrollable
// list. Complete choice labels remain in row descriptions, not a body legend.
func rhinapiListMessage(prefix, title string, view rhinapiPickView) (*waE2E.Message, error) {
	header := clampRunes(title, rhinapiPickMaxTitle)
	const footer = ""
	var nav []interactive.QuickReply
	if view.cardToken != "" {
		nav = append(nav, interactive.QuickReply{
			Title: "Lihat kartu",
			ID:    rhinapiPickID(prefix, view.cardToken),
		})
	}
	groups := make([]listLabelGroup, 0, len(view.sections))
	for _, sec := range view.sections {
		labels := make([]string, len(sec.rows))
		for i, row := range sec.rows {
			labels[i] = row.title
		}
		groups = append(groups, listLabelGroup{title: sec.title, labels: labels})
	}
	plan := planListTitles(groups, rhinapiPickRowTitle)
	body := strings.TrimSpace(view.body)
	if len(view.sections) == 0 {
		if len(nav) == 0 && len(view.ctas) == 0 {
			return nil, errors.New("rhinapi picker: nothing to choose")
		}
		if len(view.ctas) == 0 {
			return interactive.BuildNativeFlowQuickReplies(header, body, footer, nav)
		}
		return interactive.BuildNativeFlowActions(header, body, footer, nav, view.ctas)
	}
	rows := make([]interactive.ListRow, 0, len(view.allRows()))
	for si, sec := range view.sections {
		for ri, row := range sec.rows {
			description := row.description
			if description == row.title {
				description = ""
			}
			rows = append(rows, interactive.ListRow{
				Title:       plan.titles[si][ri],
				Description: description,
				RowID:       rhinapiPickID(prefix, row.token),
			})
		}
	}
	purpose := "Pilihan"
	if len(view.sections) > 0 {
		purpose = view.sections[0].title
	}
	sections := listSingleRowSections(purpose, rows)
	for i, row := range view.allRows() {
		// A shortened label keeps its complete text in the row itself.
		out := &sections[i].Rows[0]
		if row.title != out.Title && !strings.Contains(out.Description, row.title) {
			out.Description = strings.TrimSpace(row.title + "\n" + out.Description)
		}
	}
	if len(sections) == 0 {
		return nil, errors.New("rhinapi picker: nothing to choose")
	}
	return interactive.BuildListMessageWithActions(header, body, rhinapiPickButton, footer, sections, nav, view.ctas)
}

// rhinapiFallbackText is a bounded, complete pre-send text used when no native
// list can be sent. Without buttons, the typed command and the link are the only
// way forward, so both are shown; internal picker tokens never are.
func rhinapiFallbackText(prefix string, view rhinapiPickView) string {
	var lines []string
	for _, sec := range view.sections {
		for _, row := range sec.rows {
			title := strings.TrimSpace(row.title)
			if title == "" {
				title = "Pilihan"
			}
			if row.description != "" && row.description != title {
				title += " · " + row.description
			}
			if row.inv.Command != "" {
				title += " · " + uiCommand(strings.TrimSpace(prefix+row.inv.Command+" "+row.inv.RawArgs))
			}
			lines = append(lines, uiItem(title))
		}
	}
	for _, cta := range view.ctas {
		lines = append(lines, uiFact(cta.Text, cta.URL))
	}
	if len(lines) == 0 {
		return view.body
	}
	return uiJoin(view.body, strings.Join(lines, "\n"))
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

// pickHandler serves token kinds. Cached detail/card taps re-render a frozen
// view for free. An action tap consumes its one-shot token before the nested
// attempt and runs the stored invocation at most once.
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
		if entry.cards {
			return p.sendCards(ctx, cc, session, entry.view)
		}
		if !entry.action {
			return p.sendList(ctx, cc, session, entry.view)
		}
		if p.executor == nil {
			// Nothing was attempted, so the menu stays usable once the parent
			// wires the nested runner.
			return &dispatch.UsageError{Message: rhinapiPickNoExecutor}
		}
		// Validate and consume the one-shot action token BEFORE the nested
		// attempt: even an unknown/ambiguous outcome can never replay it.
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
	note := "aksi " + uiCommand(clampRunes(label, 60)) + " gagal dijalanin nih."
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
	if !ok || !entry.action || entry.cards || !now.Before(entry.exp) {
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
	for _, view := range session.views {
		delete(p.tokens, view.cardToken)
		for _, sec := range view.sections {
			for _, row := range sec.rows {
				delete(p.tokens, row.token)
			}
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
