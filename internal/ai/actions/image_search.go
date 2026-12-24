package actions

import (
	"errors"
	"slices"
	"strings"
)

// imageSearchSources are the words .carigambar takes, plus neko (no query).
var imageSearchSources = []string{"pinterest", "google", "bing", "openverse", "wikimedia", "wallpaper",
	"safebooru", "danbooru", "pixiv", "yande", "konachan", "waifu", "neko"}

// imageSearchAction is the one still-image search the model sees. It runs the
// same .carigambar core as the direct commands, so results, price and the group
// approval for adult-capable sources stay identical.
func imageSearchAction() Descriptor {
	const description = "Find and send existing images. Pick the source by what is wanted. " +
		"Real-world: pinterest (ideas, memes, aesthetic, references), google (photos, products, logos, diagrams), " +
		"bing (web photos, a second index), openverse (openly licensed photos), wikimedia (places, people, history), " +
		"wallpaper (phone and desktop backgrounds). " +
		"Anime art: safebooru (safe fanart), danbooru (tagged fanart, can be adult), pixiv (Japanese illustrators, can be adult), " +
		"yande (high-resolution illustrations, can be adult), konachan (anime wallpapers), " +
		"waifu (one random waifu; leave query empty, it cannot search), neko (random anime catgirl; not real cats). " +
		"Query: natural keywords; lowercase_underscore tags for safebooru, danbooru, yande, konachan; " +
		"character and franchise names for pixiv. In a group, adult-capable sources wait for a group admin to approve."
	d := action("image_search", "carigambar", description, always, imageSearchArgs,
		msgField(), enumField("source", "image source", true, imageSearchSources...),
		queryField(false), amountField())
	d.commandFor = func(v map[string]any) string {
		if valueString(v["source"]) == "neko" {
			return "neko"
		}
		return "carigambar"
	}
	return d
}

func imageSearchArgs(v map[string]any) (string, string, string, error) {
	source := valueString(v["source"])
	query := strings.TrimSpace(valueString(v["query"]))
	switch {
	case !slices.Contains(imageSearchSources, source):
		return "", "", "", errors.New("unknown image source")
	case hasConfirmToken(query):
		return "", "", "", errors.New("--confirm requires an explicit user confirmation, not a model argument")
	case source == "neko":
		return query, "", "", nil
	case source == "waifu":
		return "-waifu", "", "", nil
	case query == "":
		return "", "", "", errors.New("query must not be empty")
	}
	return strings.TrimSpace("-" + source + " " + query), "", "", nil
}
