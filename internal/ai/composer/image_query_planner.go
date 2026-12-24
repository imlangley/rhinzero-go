package composer

import (
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

const maxImageQueryPlannerChars = 4500

// imageQueryPlannerSources is ordered. A line appears only when that action is
// actually offered this turn. pinterestdl is a URL downloader, not a query
// planner, so it is deliberately absent.
var imageQueryPlannerSources = []struct {
	name string
	line string
}{
	{"action_image_source_chooser", "Source chooser: ask which offered source only when no single source clearly fits or the user asks to choose; never claim images already exist or were found."},
	{"action_pinterest", "Pinterest: natural keyword query (subject + style/mood/use-case) for general meme/photo/scenery/reference discovery, not booru tags or operators."},
	{"action_pinsticker", "Pinterest Sticker: one call searches and sends one plain sticker (no gallery, not a custom meme caption, already complete); call it once per requested sticker; never chain it unless the user explicitly asked for a further edit."},
	{"action_pinterestvideo", "Pinterest Video: emphasize action/motion/video intent in a natural query for general motion clips; not booru tags."},
	{"action_googleimage", "Google Images: descriptive broad query for general real-world photo/scenery/product/logo/diagram; add photo/png/logo/diagram/wallpaper only when requested."},
	{"action_safebooru", "Safebooru: lowercase_underscore tags for safe anime/manga fanart (character + franchise + visual modifiers); safe only; drop NSFW/source words; if unsafe intent conflicts with safe-only, ask before querying."},
	{"action_danbooru", "Danbooru: lowercase underscore tags for anime/manga fanart/art; add rating:safe only when the user asks safe; add adult tags only when the user asks."},
	{"action_waifu", "waifu.im: supported short categories only (waifu, maid, uniform) for anime character/waifu art; safe by default; never invent unsupported character tags."},
	{"action_neko", "NekosAPI: safe random/category only for anime neko/catgirl art; no character search and not real cats."},
	{"action_openimg", "Openverse: factual, open-license-friendly query (real subject + context) for real-world/open-license photos; avoid obscure anime/fanart."},
	{"action_rhinapi_carigambar", "carigambar source by image type: bing = general web photos; wikimedia = places/people/history; wallpaper = phone/desktop wallpapers; yande, konachan = anime art (lowercase_underscore tags); pinterest, google as above."},
	{"action_pixiv", "Pixiv: character/franchise tags for anime/manga artwork/fanart, prefer official localized Pixiv tags when known; add adult tags only when the user asks."},
}

// buildImageQueryPlannerBlock renders the v1 query-planner guidance once for
// the image actions actually offered. Nil, empty, download-only, web-only and
// non-image catalogs yield "".
func buildImageQueryPlannerBlock(specs []ai.ToolSpec) string {
	if len(specs) == 0 {
		return ""
	}
	present := make(map[string]bool, len(specs))
	for _, spec := range specs {
		present[spec.Name] = true
	}

	var names, sourceLines []string
	for _, src := range imageQueryPlannerSources {
		if present[src.name] {
			names = append(names, src.name)
			sourceLines = append(sourceLines, "- "+src.line)
		}
	}
	if len(names) == 0 {
		return ""
	}

	ambiguous := "ask a short text question"
	if present["action_send_button"] {
		ambiguous = "ask only with action_send_button"
	}
	sourceChoice := "pick the best matching offered source yourself from its purpose"
	if present["action_image_source_chooser"] {
		sourceChoice = "pick the best matching offered source yourself from its purpose; use action_image_source_chooser only when the request genuinely fits several sources or the user asks to choose"
	}

	lines := []string{
		"[IMAGE QUERY PLANNING]",
		"Applies to these offered image actions: " + strings.Join(names, ", ") + ".",
		"- Normalize the request into one clean visual query: subject/character + useful style or modifiers. Remove Indonesian chat filler (yaudah/gas/sip/oke/plis/dong/deh/nih/udah/wkwk/haha/profanity), request/source words (cari/cariin/gambar/foto/source/provider names), and never copy the raw chat.",
		"- Resolve ambiguous subjects from the latest turn, reply and history; if still ambiguous, " + ambiguous + ". Never guess.",
		"- Honor a source the user explicitly chose. A clear visual request with no chosen source: " + sourceChoice + ".",
		"- Never invent characters, franchises, tags, or visual details the user did not state or confirm.",
		"- Count: 1 to 10 images per search, default 1 when the user did not state one; put it in the action `amount` field (`count` for action_rhinapi_carigambar), never inside the query text.",
		"- A found-image request that ends in a consumer (e.g. \"buatin stiker meme X\", \"cari X buat stiker\") is multi-stage even when phrased consumer-first: call the search with `amount` = the requested count, then the consumer once per returned `artifact:<id>` in the SAME turn; never stop after the gallery, never ask the user to repeat. A delivered image/video opens one handoff round automatically; set `continue=false` only for a pure gallery/download with no follow-up.",
		"- When the user asks for N outputs (e.g. \"2 aja\"), search amount N and produce up to N consumer results in the same turn; if the per-turn cap stops you, say honestly how many were made.",
	}
	if present["action_danbooru"] || present["action_waifu"] || present["action_pixiv"] {
		lines = append(lines, "- Never add --confirm or self-consent: NSFW confirmation is the runtime's explicit user guard and must not be bypassed.")
	}
	if present["web_search"] {
		lines = append(lines, "- web_search only when needed to verify an unknown name or tag; it is query research only, never the final image result and never a delivery claim.")
	}
	lines = append(lines, "- Do not claim images were found or sent before a real action succeeds.")
	lines = append(lines, sourceLines...)

	block := strings.Join(lines, "\n")
	if len(block) > maxImageQueryPlannerChars {
		// shortcut: hard cap keeps the block bounded; the all-source test guards the budget.
		if cut := strings.LastIndex(block[:maxImageQueryPlannerChars], "\n"); cut > 0 {
			block = block[:cut]
		} else {
			block = block[:maxImageQueryPlannerChars]
		}
	}
	return block
}
