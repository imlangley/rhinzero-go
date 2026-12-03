package composer

import (
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

const maxImageQueryPlannerChars = 3500

// imageQueryPlannerSources is ordered. A line appears only when that action is
// actually offered this turn. pinterestdl is a URL downloader, not a query
// planner, so it is deliberately absent.
var imageQueryPlannerSources = []struct {
	name string
	line string
}{
	{"action_image_source_chooser", "Source chooser: ask which offered source to use; never claim images already exist or were found."},
	{"action_pinterest", "Pinterest: natural keyword query (subject + style/mood/use-case), not booru tags or operators."},
	{"action_pinterestvideo", "Pinterest Video: emphasize action/motion/video intent in a natural query; not booru tags."},
	{"action_googleimage", "Google Images: descriptive broad query for real-world subjects; add photo/png/logo/diagram/wallpaper only when requested."},
	{"action_safebooru", "Safebooru: lowercase_underscore tags (character + franchise + visual modifiers); safe only; drop NSFW/source words; if unsafe intent conflicts with safe-only, ask before querying."},
	{"action_danbooru", "Danbooru: lowercase underscore tags; add rating:safe only when the user asks safe; NSFW needs the user's explicit confirmation, never model self-consent."},
	{"action_waifu", "waifu.im: supported short categories only (waifu, maid, uniform); safe by default; never invent unsupported character tags."},
	{"action_neko", "NekosAPI: safe random/category only; no character search and not real cats."},
	{"action_openimg", "Openverse: factual, open-license-friendly query (real subject + context); avoid obscure anime/fanart."},
	{"action_pixiv_safe", "Pixiv Safe: character/franchise tags, prefer official localized Pixiv tags when known; never add R-18/NSFW even when requested; stay Safe."},
	{"action_pixiv_nsfw", "Pixiv NSFW: character/franchise first; only when the user explicitly chose it; never invent fetish/body tags; runtime confirmation still applies."},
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
	sourceChoice := "use the best matching offered source"
	if present["action_image_source_chooser"] {
		sourceChoice = "use action_image_source_chooser"
	}

	lines := []string{
		"[IMAGE QUERY PLANNING]",
		"Applies to these offered image actions: " + strings.Join(names, ", ") + ".",
		"- Normalize the request into one clean visual query: subject/character + useful style or modifiers. Remove Indonesian chat filler (yaudah/gas/sip/oke/plis/dong/deh/nih/udah/wkwk/haha/profanity), request/source words (cari/cariin/gambar/foto/source/provider names), and never copy the raw chat.",
		"- Resolve ambiguous subjects from the latest turn, reply and history; if still ambiguous, " + ambiguous + ". Never guess.",
		"- Honor a source the user explicitly chose. A clear visual request with no chosen source: " + sourceChoice + ".",
		"- Never invent characters, franchises, tags, or visual details the user did not state or confirm.",
		"- Put the result count in the action `amount` field (1-10); never encode count or page flags inside the query text.",
	}
	if present["action_danbooru"] || present["action_waifu"] || present["action_pixiv_nsfw"] {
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
