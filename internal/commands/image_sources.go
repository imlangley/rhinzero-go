// image_sources.go - one list of image sources, reachable as their own command
// and as `.carigambar <query> -source` with identical results and price, plus
// the admin approval a group needs before a source that can show adult content.
package commands

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/search"
)

const (
	carigambarRoute     = "carigambar"
	carigambarUsageText = "Cari gambar dari berbagai sumber"
)

type imageSource struct {
	name    string // the -source word
	command string // the command that serves it
}

// Picker order. neko is left out on purpose: it takes no query.
var imageSources = []imageSource{
	{"pinterest", "pin"},
	{"google", "gis"},
	{"bing", "bing"},
	{"pixiv", "pixiv"},
	{"danbooru", "danbooru"},
	{"yande", "yande"},
	{"konachan", "konachan"},
	{"safebooru", "safebooru"},
	{"openverse", "openimg"},
	{"wikimedia", "wikimedia"},
	{"wallpaper", "wallpaper"},
	{"waifu", "waifu"},
}

// findImageSource accepts the source word or the command name.
func findImageSource(word string) (imageSource, bool) {
	i := slices.IndexFunc(imageSources, func(s imageSource) bool { return s.name == word || s.command == word })
	if i < 0 {
		return imageSource{}, false
	}
	return imageSources[i], true
}

func newSearchCmds(deps *Deps, client SearchClient) *searchCmds {
	sc := &searchCmds{deps: deps, client: client, mem: newSearchMemory()}
	if deps != nil {
		// One memory for both doors, so a "Lagi" tap after .carigambar finds
		// the cursor the direct command continues from.
		if deps.searchMem == nil {
			deps.searchMem = sc.mem
		}
		sc.mem = deps.searchMem
	}
	return sc
}

// sourceHandlers maps each source command to its handler.
func (sc *searchCmds) sourceHandlers() map[string]dispatch.HandlerFunc {
	return map[string]dispatch.HandlerFunc{
		"pin":       sc.pinterestCmd(),
		"gis":       sc.googleImageCmd(),
		"pixiv":     sc.gated(sc.sourceCmd("Pixiv", "pixiv")),
		"danbooru":  sc.gated(sc.danbooruCmd()),
		"yande":     sc.gated(sc.sourceCmd("Yande", "yande")),
		"konachan":  sc.gated(sc.sourceCmd("Konachan", "konachan")),
		"bing":      sc.sourceCmd("Bing", "bing"),
		"safebooru": sc.safebooruCmd(),
		"openimg":   sc.openverseCmd(),
		"wikimedia": sc.sourceCmd("Wikimedia", "wikimedia"),
		"wallpaper": sc.sourceCmd("Wallpaper", "wallpaper"),
		"waifu":     sc.waifuCmd(),
	}
}

// sourceCmd serves a source that needs nothing beyond the shared image batch.
func (sc *searchCmds) sourceCmd(title, source string) dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		return sc.imageResults(ctx, cc, title, func(prefix string) string {
			return searchUsage("Cari gambar di "+title+".", prefix+source+" hatsune miku", prefix+source+" hatsune miku --geser 10")
		}, func(ctx context.Context, args search.Args) ([]search.Result, error) {
			return sc.client.ImageSearch(ctx, args, source)
		})
	}
}

// gated asks for approval before a source that can show adult content.
func (sc *searchCmds) gated(next dispatch.HandlerFunc) dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		q := search.ParseArgs(stripBatchFlags(cc.Envelope.RawArgs), search.DefaultAmount)
		if q.Text != "" && sc.ready() {
			if ok, err := sc.allowRisky(ctx, cc, q.Text, q.Page); !ok {
				return err
			}
		}
		return next(ctx, cc)
	}
}

// allowRisky reports whether the search may run now. In a group it first needs a
// tap from a group admin or the owner; the offer is refunded and the approved
// run is charged to whoever asked. The approval covers this query's "Lagi".
func (sc *searchCmds) allowRisky(ctx context.Context, cc *dispatch.CommandContext, query string, page int) (bool, error) {
	env := cc.Envelope
	if !env.IsGroup {
		return true, nil
	}
	if sc.deps.Confirms == nil || sc.deps.InteractiveSender == nil {
		return false, &dispatch.UsageError{Message: "tombol persetujuannya" + NotReady}
	}
	key := env.ChatJID + "|" + env.Command + "|" + strings.ToLower(query)
	if isConfirmedSearch(ctx) {
		sc.deps.Confirms.grant(key)
		return true, nil
	}
	if page > 1 && interactiveTap(env.Raw) && sc.deps.Confirms.granted(key) {
		return true, nil
	}
	inv := dispatch.NestedInvocation{Command: env.Command, RawArgs: env.RawArgs, Args: env.Args, As: &env}
	if err := sc.deps.Confirms.Offer(ctx, cc.Reply, env,
		"Sumber ini bisa menampilkan konten dewasa. Lanjut cari?",
		"Hanya admin grup atau owner bot yang bisa menyetujui.", "Lanjut",
		ConfirmPayload{Kind: confirmGroupImage, Inv: inv}); err != nil {
		return false, err
	}
	// The prompt was delivered: an AI turn that led here is waiting, not idle.
	cc.MarkEffect()
	return false, &dispatch.UsageError{}
}

// RegisterRhinAPIImageSearchCommands registers .carigambar.
func RegisterRhinAPIImageSearchCommands(reg *dispatch.Registry, deps *Deps, client SearchClient) error {
	sc := newSearchCmds(deps, client)
	free := []string{""}
	for _, s := range imageSources {
		if s.name != "waifu" { // runs without a query, so it is charged
			free = append(free, s.name)
		}
	}
	return reg.Register(dispatch.RouteSpec{
		Name:         carigambarRoute,
		Category:     "search",
		Description:  carigambarUsageText,
		BadwordGuard: true,
		// Exact no-fetch words: the empty trigger and a source that needs a query.
		FreeMenuArgs: free,
		PriceAs: func(rawArgs string) string {
			source, _ := splitCarigambarSource(rawArgs)
			s, _ := findImageSource(source)
			return s.command
		},
		Handler: sc.carigambarCmd(sc.sourceHandlers()),
	})
}

func (sc *searchCmds) carigambarCmd(handlers map[string]dispatch.HandlerFunc) dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		source, rest := splitCarigambarSource(cc.Envelope.RawArgs)
		prefix := menuPrefix(cc.Envelope.Prefix)
		q := search.ParseArgs(stripBatchFlags(rest), search.DefaultAmount)
		if source == "" {
			if q.Text == "" {
				return &dispatch.UsageError{Message: carigambarUsage(prefix)}
			}
			return sc.carigambarPicker(ctx, cc, q.Text, rest)
		}
		s, ok := findImageSource(source)
		if !ok || (q.Text == "" && s.name != "waifu") {
			return &dispatch.UsageError{Message: carigambarUsage(prefix)}
		}
		cc.Envelope.Command, cc.Envelope.RawArgs, cc.Envelope.Args = s.command, rest, strings.Fields(rest)
		return handlers[s.command](ctx, cc)
	}
}

// carigambarPicker offers the sources for an already typed query: each row runs
// that source's own command. The empty UsageError refunds the menu silently.
func (sc *searchCmds) carigambarPicker(ctx context.Context, cc *dispatch.CommandContext, query, rawQuery string) error {
	if sc.deps == nil || sc.deps.RhinAPIPicker == nil {
		return &dispatch.UsageError{Message: carigambarUsage(menuPrefix(cc.Envelope.Prefix))}
	}
	choices := make([]RhinAPIChoice, 0, len(imageSources))
	for _, s := range imageSources {
		if s.name == "waifu" { // random only, it cannot use the query
			continue
		}
		label := labelFor(imageSourceLabels, s.name)
		choices = append(choices, RhinAPIChoice{
			Title:       label.title,
			Description: label.purpose,
			Command:     s.command,
			RawArgs:     strings.TrimSpace(rawQuery),
		})
	}
	if err := sc.deps.RhinAPIPicker.Offer(ctx, cc, "Cari Gambar", "Pilih sumber untuk mencari "+uiCommand(query)+".", choices); err != nil {
		return err
	}
	return &dispatch.UsageError{Message: ""}
}

// carigambarUsage shows both ways to search and names every source.
func carigambarUsage(prefix string) string {
	names := make([]string, 0, len(imageSources))
	for _, s := range imageSources {
		names = append(names, uiCommand(s.name))
	}
	return uiJoin(
		commandUsage(carigambarUsageText+".",
			prefix+"carigambar <kata kunci> (pilih sumber dari daftar)",
			prefix+"carigambar <kata kunci> -pinterest",
			fmt.Sprintf("%scarigambar pemandangan -wikimedia --geser 3 (tampilkan 3 gambar)", prefix)),
		uiFact("Sumber", strings.Join(names, ", ")),
	)
}

// splitCarigambarSource reads "-source" anywhere, or a leading source word. No
// source means the whole text is the query.
func splitCarigambarSource(raw string) (source, rest string) {
	fields := strings.Fields(raw)
	for i, field := range fields {
		if len(field) > 1 && field[0] == '-' && field[1] != '-' {
			return strings.ToLower(field[1:]), strings.Join(slices.Delete(fields, i, i+1), " ")
		}
	}
	if len(fields) > 0 {
		if s, ok := findImageSource(strings.ToLower(fields[0])); ok && s.name == strings.ToLower(fields[0]) {
			return s.name, strings.Join(fields[1:], " ")
		}
	}
	return "", strings.Join(fields, " ")
}
