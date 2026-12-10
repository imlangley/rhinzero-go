package actions

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

// buildCatalog is the finite v1 union: 7 URL rules, 22 runtime tools,
// 39 static tools, imageedit, videoenhance and docask. It is not the offered
// per-turn set; Eligible + the parent callback decide that. Vimeo, Dailymotion
// and Twitch URL rules were removed with their downloader support (operator
// request 2026-12-04).
func buildCatalog() []Descriptor {
	list := []Descriptor{
		// ── URL_TOOL_RULES (7) ─────────────────────────────────────────────
		action("yt", "yt", "Download media from a YouTube link present in the message.", hasURLOrRef, urlOnly(),
			msgField(), urlField(true)),
		action("tt", "tiktok", "Download video/audio from a TikTok link present in the message.", hasURLOrRef, urlOnly(),
			msgField(), urlField(true)),
		action("ig", "instagramdl", "Download media from an Instagram link present in the message.", hasURLOrRef, urlOnly(),
			msgField(), urlField(true)),
		action("fb", "facebookdl", "Download video from a Facebook link present in the message.", hasURLOrRef, urlOnly(),
			msgField(), urlField(true)),
		action("x", "x", "Download video from an X/Twitter link present in the message.", hasURLOrRef, urlOnly(),
			msgField(), urlField(true)),
		action("rd", "rd", "Download media from a Reddit link present in the message.", hasURLOrRef, urlOnly(),
			msgField(), urlField(true)),
		action("sc", "soundcloud", "Download audio from a SoundCloud link present in the message.", hasURLOrRef, urlOnly(),
			msgField(), urlField(true), enumField("type", "audio", false, "audio")),

		// ── AI_RUNTIME_TOOLS (22) ─────────────────────────────────────────
		action("text2img", "txt2img", "Generate a new image from a text prompt.", always, argsFrom("args"),
			msgField(), argsField(true, "complete visual prompt"), genField()),
		action("removebg", "removebg", "Remove the background from an attached/quoted image.", mediaKind("image"), fixedArgs(""),
			msgField(), argsField(false, "")),
		action("tourl", "tourl", "Upload attached/quoted media and return a URL.", mediaKind("image", "sticker", "video", "audio", "document", "pdf"), fixedArgs(""),
			msgField(), argsField(false, "")),
		action("transcribe", "transcribe", "Transcribe attached/quoted audio or voice note.", mediaKind("audio"), fixedArgs(""),
			msgField(), argsField(false, "")),
		action("whatmusic", "whatmusic", "Identify the song in attached/quoted audio.", mediaKind("audio"), fixedArgs(""),
			msgField(), argsField(false, "")),
		action("ssweb", "ssweb", "Screenshot a public URL already present in the message.", hasURLOrRef, urlFromArgs(),
			msgField(), argsField(true, "exact URL from the message")),
		action("objectdetection", "objectdetection", "Detect objects/bounding boxes in an attached/quoted image.", mediaKind("image"), fixedArgs(""),
			msgField(), argsField(false, "")),
		action("docinfo", "docinfo", "Read metadata of an attached/quoted document.", mediaKind("document", "pdf"), fixedArgs(""),
			msgField(), argsField(false, "")),
		action("pdftext", "pdftext", "Extract raw text from an attached/quoted PDF.", mediaKind("pdf"), argsFrom("args"),
			msgField(), argsField(false, "optional page range such as 23-30")),
		action("img2prompt", "img2prompt", "Turn an attached/quoted image into a generation prompt.", mediaKind("image"), fixedArgs(""),
			msgField(), argsField(false, "")),
		action("remini", "remini", "Upscale/HD an attached/quoted image without changing its content.", mediaKind("image"), fixedArgs(""),
			msgField(), argsField(false, "")),
		action("animesearch", "animesearch", "Find the anime source of an attached/quoted screenshot.", mediaKind("image"), fixedArgs(""),
			msgField(), argsField(false, "")),
		action("pinsticker", "pinstik", "Search Pinterest and turn one result into a sticker (sends the sticker only, no gallery). Use when the user asks to make a sticker/meme from a Pinterest search; call it once per requested sticker.", always, argsQuery(),
			msgField(), argsField(true, "clean Pinterest query")),
		action("textdoc", "textdoc", "Turn user-provided text into a PDF document.", always, argsFrom("args"),
			msgField(), argsField(true, "source text for the document")),
		declaredAction("getchid", "getchid", "Read a WhatsApp channel id from a channel link in the message.", urlFromArgs(),
			msgField(), argsField(true, "WhatsApp channel link from the message")),
		declaredAction("hextorgba", "hextorgba", "Convert a HEX color to RGBA.", argsFrom("args"),
			msgField(), argsField(true, "HEX color")),
		declaredAction("rgbatohex", "rgbatohex", "Convert an RGB/RGBA color to HEX.", argsFrom("args"),
			msgField(), argsField(true, "RGB/RGBA color")),
		declaredAction("profile", "profile", "Show the sender's own usage profile.", fixedArgs(""),
			msgField(), argsField(false, "")),
		declaredAction("stats", "stats", "Show bot statistics.", fixedArgs(""),
			msgField(), argsField(false, "")),
		declaredAction("reactionmenu", "reactionmenu", "Show reaction shortcut menu.", fixedArgs(""),
			msgField(), argsField(false, "")),
		declaredAction("infogc", "infogc", "Show info for the current group.", fixedArgs(""),
			msgField(), argsField(false, "")),
		declaredAction("afk", "afk", "Mark the sender AFK with an optional reason.", argsFrom("args"),
			msgField(), argsField(false, "optional AFK reason")),

		// ── imageedit / videoenhance / docask (3) ─────────────────────────
		action("imageedit", "imageedit", "Edit an attached/quoted image according to the user's visual request.", mediaKind("image", "sticker"), argsFrom("prompt"),
			msgField(),
			enumField("intent", "edit intent", false, "edit_image"),
			numberField("confidence", "model confidence", false, 0, 1),
			boundedText("prompt", "concise English edit instruction", true, 4000),
			genField()),
		action("videoenhance", "vhd", "Enhance/upscale an attached/quoted video.", mediaKind("video"), fixedArgs(""),
			msgField()),
		action("docask", "docask", "Answer a question grounded in an attached/quoted PDF.", mediaKind("pdf"), docAskArgs(),
			msgField(), boundedText("question", "question about the document", true, 500),
			boundedText("pages", "optional page range", false, 64)),

		// ── STATIC_TOOLS (39) ─────────────────────────────────────────────
		output("download_choice", "send_button", "Offer a short download format choice with buttons.", always,
			buttonChoiceFields()...),
		output("download_platform_list", "send_list", "Offer a categorized downloader platform list.", always,
			platformListFields()...),
		output("send_button", "send_button", "Offer 2-3 short predicted answers as interactive buttons.", always,
			buttonChoiceFields()...),
		output("send_list", "send_list", "Offer a categorized list when 4+ choices or categories are needed.", always,
			platformListFields()...),
		action("voice", "voice", "Reply with a voice note when the trusted voice quota is available; msg is the spoken script.", voiceAvailable, messageArgs(),
			boundedText("msg", "spoken script, not chat text", true, 4096)),
		output("voice_limit", "text", "The trusted voice quota is exhausted. Reply honestly that voice notes are temporarily unavailable or over the limit and offer text; never invent jokes or excuses.", voiceLimitHit,
			boundedText("msg", "honest limit/unavailable text", true, 4096)),
		action("remind", "remind", "Create a personal reminder: a one-shot time or a bounded recurring series.", always, remindArgs(),
			msgField(),
			enumField("action", "add or preview", true, "add", "preview"),
			boundedText("duration", "relative duration, absolute WIB time, or bounded series (max 30x/90d) such as 10 menit, besok jam 8 pagi, tiap jumat 19:30", true, 64),
			boundedText("text", "reminder text", true, 512)),
		action("checklist", "checklist", "Create a persistent checklist with a title and concrete items.", always, checklistArgs(),
			msgField(),
			enumField("action", "add or preview", true, "add", "preview"),
			boundedText("title", "short checklist title", true, 200),
			listField("items", "concrete checklist items", true, 1, 100)),
		native("memory_save", "Save explicit private user facts through the existing native memory_save tool.", memoryConsent,
			msgField(),
			objectListField("facts", "short key/value facts", true, 1, 20,
				boundedText("key", "fact key", true, 100),
				boundedText("value", "fact value; empty forgets the key", false, 500))),
		output("long_answer_delivery", "text", "Deliver a long answer with an optional Chat/File offer.", always,
			boundedText("msg", "complete answer for Chat mode", true, 32000),
			objectField("delivery", "delivery offer", true,
				boolField("offer", "offer Chat/File choice", true),
				boundedText("reason", "short reason", false, 128),
				boundedText("title", "optional title", false, 256),
				boundedText("offerText", "natural offer sentence", false, 1024),
				boundedText("fileName", "optional file name", false, 256),
				objectListField("files", "optional files for ZIP delivery", false, 0, 20,
					Field{Name: "path", Kind: String, Description: "safe relative path", Required: true, MaxLen: 256, SafePath: true},
					longText("content", "exact file content", true)))),
		outputNoConfirm("image_source_chooser", "image_source_chooser", "Ask which image source to use only when the request fits several sources or the user asks to choose.", always,
			boundedText("msg", "natural source question", true, 4096),
			queryField(true),
			amountField(),
			boundedText("footer", "optional footer", false, 256)),
		action("pinterest", "pin", "Search Pinterest images (general meme/photo/scenery/reference) for a clean query.", always, queryArgs(),
			msgField(), queryField(true), amountField()),
		action("pinterestvideo", "pinvid", "Search Pinterest videos (general motion clips) for a clean query.", always, queryArgs(),
			msgField(), queryField(true), amountField()),
		action("pinterestdl", "pinterestdl", "Download media from an exact Pinterest link in the message.", hasURLOrRef, urlOnly(),
			msgField(), urlField(true)),
		action("googleimage", "gis", "Search Google Images (general real-world photo/scenery/product/logo/diagram) for a descriptive query.", always, queryArgs(),
			msgField(), queryField(true), amountField()),
		action("safebooru", "safebooru", "Search safe anime/manga fanart on Safebooru.", always, queryArgs(),
			msgField(), queryField(true), amountField()),
		action("danbooru", "danbooru", "Search Danbooru anime/manga fanart/art; NSFW needs explicit user confirmation.", always, queryArgs(),
			msgField(), queryField(true), amountField()),
		action("waifu", "waifu", "Search waifu.im anime character/waifu art; NSFW needs explicit user confirmation.", always, queryArgs(),
			msgField(), queryField(true), amountField()),
		action("neko", "neko", "Search safe anime neko/catgirl art on NekosAPI; not real cats (use googleimage or openimg for real animals).", always, nekoArgs(),
			msgField(), queryField(false), amountField()),
		action("openimg", "openimg", "Search open-license real-world images on Openverse.", always, queryArgs(),
			msgField(), queryField(true), amountField()),
		action("pixiv_safe", "pixiv", "Search safe Pixiv anime/manga artwork.", always, queryArgs(),
			msgField(), queryField(true), amountField()),
		action("pixiv_nsfw", "pixiv_nsfw", "Search Pixiv NSFW adult artwork; requires explicit user confirmation.", always, queryArgs(),
			msgField(), queryField(true), amountField()),
		action("sticker", "s", "Create a plain sticker from attached/quoted media.", mediaKind("image", "sticker", "video"), stickerArgs(),
			msgField(), boundedText("text", "must stay empty; meme text uses smeme", false, 4096)),
		action("soundsticker", "soundsticker", "Create a sound sticker from an attached/quoted video or a video artifact prepared earlier in this turn. For a source link, obtain the video with a downloader first.", mediaKind("video"), fixedArgs(""),
			msgField()),
		action("smeme", "smeme", "Create a sticker meme with top|bottom text.", mediaKind("image", "sticker", "video"), argsFrom("text"),
			msgField(), boundedText("text", "meme caption, top|bottom", true, 4096)),
		actionWithCommand("convert_media", "Convert attached/quoted media to another format.", mediaKind("image", "sticker", "video", "audio", "document", "pdf"), convertCommand, fixedArgs(""),
			msgField(),
			enumField("to", "target format", true, "mp4", "video", "gif", "image", "img", "jpg", "jpeg", "png", "audio", "mp3", "vn"),
			enumField("from", "optional source format", false, "webp", "mp4", "image", "sticker", "media")),
		actionWithCommand("ytdlp", "Download media from a real URL with yt-dlp.", hasURLOrRef, downloadCommandFor, urlOnly(),
			msgField(), urlField(true), enumField("type", "optional output type", false, "video", "audio", "mp3", "vn")),
		action("lyrics", "lyrics", "Look up song lyrics by title and artist.", always, queryArgs(),
			msgField(), boundedText("query", "song title and artist", true, 300)),
		action("menu", "menu", "Show the bot menu.", always, fixedArgs(""),
			msgField()),
		action("opengroup", "group", "Open the current group; admin/owner and bot admin only.", groupManager, fixedArgs("open"),
			msgField()),
		action("closegroup", "group", "Close the current group; admin/owner and bot admin only.", groupManager, fixedArgs("close"),
			msgField()),
		action("kick", "kick", "Kick a mentioned/quoted member; admin/owner and bot admin only.", groupManager, targetOnly(),
			msgField(), boundedText("target", "target hint; parent resolves mentions/quote/self", true, 64),
			boolField("confirm", "confirmation flag", false)),
		action("promote", "promote", "Promote a mentioned/quoted member to admin.", groupManager, targetOnly(),
			msgField(), boundedText("target", "target hint; parent resolves mentions/quote", true, 64)),
		action("demote", "demote", "Demote a mentioned/quoted admin.", groupManager, targetOnly(),
			msgField(), boundedText("target", "target hint; parent resolves mentions/quote", true, 64)),
		action("grouplink", "group", "Get the current group invite link; bot admin only.", groupBotAdmin, fixedArgs("linkgc"),
			msgField()),
		action("setdesc", "setdesc", "Change the group description; admin/owner and bot admin only.", groupManager, argsFrom("value"),
			msgField(), boundedText("value", "new group description", true, 4096)),
		action("setname", "setname", "Change the group name; admin/owner and bot admin only.", groupManager, argsFrom("value"),
			msgField(), boundedText("value", "new group name", true, 256)),
		action("hidetag", "hidetag", "Mention all members without listing names; admin/owner and bot admin only.", groupManager, messageArgs(),
			msgField()),
		action("add", "add", "Add a mentioned member to the group; admin/owner and bot admin only.", groupManager, targetOnly(),
			msgField(), boundedText("target", "target hint; parent resolves mentions/quote", true, 64)),
		actionWithCommand("toggle", "Enable or disable a group feature; admin/owner and bot admin only.", groupManager, toggleCommand, argsFrom("feature"),
			msgField(),
			enumField("feature", "group feature", true,
				"welcome", "leave", "antilink", "antitagall", "mute", "antibot",
				"antidelete", "antitoxic", "autosticker", "autodownload", "onlyadmin"),
			boolField("enabled", "true to enable, false to disable", true)),
		action("resetlink", "group", "Reset the group invite link; admin/owner and bot admin only.", groupManager, fixedArgs("resetlink"),
			msgField()),
	}
	applyActionRefs(list)
	for i := range list {
		list[i].Name = "action_" + list[i].Source
		if list[i].Eligible == nil {
			list[i].Eligible = always
		}
		schema := schemaFor(list[i].fields)
		raw, err := json.Marshal(schema)
		if err != nil {
			panic(fmt.Sprintf("actions: schema %s: %v", list[i].Source, err))
		}
		list[i].Parameters = raw
	}
	return list
}

func buttonChoiceFields() []Field {
	return []Field{
		msgField(),
		boundedText("footer", "optional footer", false, 256),
		objectListField("buttons", "2-3 choices", true, 1, 3,
			boundedText("displayText", "button label", true, 128),
			boundedText("id", "stable choice id", true, 64)),
	}
}

func platformListFields() []Field {
	return []Field{
		msgField(),
		boundedText("buttonText", "list button label", true, 128),
		boundedText("footer", "optional footer", false, 256),
		boundedText("title", "optional list title", false, 256),
		objectListField("sections", "list categories", true, 1, 10,
			boundedText("title", "category title", true, 128),
			objectListField("rows", "category rows", true, 1, 10,
				boundedText("title", "row title", true, 128),
				boundedText("description", "row description", false, 256),
				boundedText("id", "stable row id", true, 64))),
	}
}

func action(source, command, desc string, eligible func(ai.ToolContext) bool, m mapFn, fields ...Field) Descriptor {
	return Descriptor{Source: source, Command: command, Description: desc, Eligible: eligible, fields: fields, mapArgs: m}
}

// declaredAction keeps a v1 declaration in the inventory but never offers it:
// these runtime rows were not part of buildAiAgentCommands' effective union.
func declaredAction(source, command, desc string, m mapFn, fields ...Field) Descriptor {
	return Descriptor{Source: source, Command: command, Description: desc, Eligible: never, NotOffered: true, fields: fields, mapArgs: m}
}

func actionWithCommand(source, desc string, eligible func(ai.ToolContext) bool, commandFor func(map[string]any) string, m mapFn, fields ...Field) Descriptor {
	return Descriptor{Source: source, Description: desc, Eligible: eligible, commandFor: commandFor, fields: fields, mapArgs: m}
}

func output(source, outputCommand, desc string, eligible func(ai.ToolContext) bool, fields ...Field) Descriptor {
	return Descriptor{Source: source, Description: desc, Output: true, OutputCommand: outputCommand, Eligible: eligible, fields: fields}
}

func outputNoConfirm(source, outputCommand, desc string, eligible func(ai.ToolContext) bool, fields ...Field) Descriptor {
	d := output(source, outputCommand, desc, eligible, fields...)
	d.validate = func(v map[string]any) error {
		if hasConfirmToken(valueString(v["query"])) {
			return errors.New("--confirm requires an explicit user confirmation, not a model argument")
		}
		return nil
	}
	return d
}

func native(source, desc string, eligible func(ai.ToolContext) bool, fields ...Field) Descriptor {
	return Descriptor{Source: source, Description: desc, Native: true, Eligible: eligible, fields: fields}
}

func schemaFor(fields []Field) map[string]any {
	props := make(map[string]any, len(fields))
	required := make([]string, 0, len(fields))
	for _, f := range fields {
		props[f.Name] = schemaField(f)
		if f.Required {
			required = append(required, f.Name)
		}
	}
	schema := map[string]any{
		"type":                 "object",
		"properties":           props,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func schemaField(f Field) map[string]any {
	typ := "string"
	switch f.Kind {
	case Bool:
		typ = "boolean"
	case Int:
		typ = "integer"
	case Number:
		typ = "number"
	case StringArray, ObjectArray:
		typ = "array"
	case Object:
		typ = "object"
	}
	out := map[string]any{"type": typ, "description": f.Description}
	if len(f.Enum) > 0 {
		out["enum"] = f.Enum
	}
	if f.Pattern != "" {
		out["pattern"] = f.Pattern
	}
	if f.MaxLen > 0 {
		out["maxLength"] = f.MaxLen
	}
	if f.MinItems > 0 {
		out["minItems"] = f.MinItems
	}
	if f.MaxItems > 0 {
		out["maxItems"] = f.MaxItems
	}
	if f.Kind == Object {
		sub := schemaFor(f.Fields)
		out["properties"] = sub["properties"]
		out["additionalProperties"] = false
		if req, ok := sub["required"]; ok {
			out["required"] = req
		}
	}
	if f.Kind == ObjectArray {
		sub := schemaFor(f.Fields)
		item := map[string]any{
			"type":                 "object",
			"properties":           sub["properties"],
			"additionalProperties": false,
		}
		if req, ok := sub["required"]; ok {
			item["required"] = req
		}
		out["items"] = item
	}
	if f.Kind == StringArray {
		out["items"] = map[string]any{"type": "string"}
	}
	if (f.Kind == Number || f.Kind == Int) && f.HasRange {
		out["minimum"] = f.Min
		out["maximum"] = f.Max
	}
	return out
}

// actionRefSpecs declares the compatible-composition contract per source: which
// artifact kinds a source can consume through "ref", which payload field the
// resolved value replaces, and which kinds a successful stage can hand to a
// later stage. It is deliberately not a two-pair whitelist: every URL
// downloader and the text->text/document producers are included, and any pair
// outside these contracts is an explicit no-work, never a hidden conversion.
var actionRefSpecs = map[string]actionRefSpec{
	// URL downloaders: consume a trusted url, re-emit the same trusted url so a
	// follow-up downloader (for example video -> mp3) can chain within the turn.
	// Their produced MEDIA is captured at the outbound ACK, so the media kinds
	// the command can actually send must be declared here or the capture gate
	// drops them and no consumer becomes eligible.
	"yt":          {consumes: []string{"url"}, produces: []string{"url", "video", "audio"}, payload: "url"},
	"tt":          {consumes: []string{"url"}, produces: []string{"url", "video", "image"}, payload: "url"},
	"ig":          {consumes: []string{"url"}, produces: []string{"url", "video", "image"}, payload: "url"},
	"fb":          {consumes: []string{"url"}, produces: []string{"url", "video", "image"}, payload: "url"},
	"x":           {consumes: []string{"url"}, produces: []string{"url", "video", "image"}, payload: "url"},
	"rd":          {consumes: []string{"url"}, produces: []string{"url", "video", "image"}, payload: "url"},
	"sc":          {consumes: []string{"url"}, produces: []string{"url", "audio"}, payload: "url"},
	"pinterestdl": {consumes: []string{"url"}, produces: []string{"url", "image", "video"}, payload: "url"},
	"ytdlp":       {consumes: []string{"url"}, produces: []string{"url", "video", "audio"}, payload: "url"},
	// ssweb produces the actual screenshot IMAGE (captured at ACK), not the
	// source page URL. It consumes a trusted url.
	"ssweb": {consumes: []string{"url"}, produces: []string{"image"}, payload: "args"},
	// Text producers/consumers: a prior produced text (analysis, transcript,
	// document answer) becomes a prompt/source without a model-supplied path.
	"text2img": {consumes: []string{"text"}, produces: []string{"image"}, payload: "args"},
	"textdoc":  {consumes: []string{"text"}, produces: []string{"document"}, payload: "args"},
	// tourl uploads produced/attached media and returns a trusted URL.
	"tourl": {consumes: []string{"image", "sticker", "video", "audio", "document"}, produces: []string{"url"}},
	// voice turns a trusted text script into a voice note (audio captured at ACK).
	"voice":     {consumes: []string{"text"}, produces: []string{"audio"}, payload: "msg"},
	"remind":    {consumes: []string{"text"}, payload: "text"},
	"checklist": {consumes: []string{"text"}, payload: "items"},
	"setdesc":   {consumes: []string{"text"}, payload: "value"},
	"setname":   {consumes: []string{"text"}, payload: "value"},
	"hidetag":   {consumes: []string{"text"}, payload: "msg"},
	"lyrics":    {consumes: []string{"text"}, produces: []string{"text"}, payload: "query"},
	// Media consumers: consume the EXACT bytes an earlier stage produced in this
	// turn (captured at the outbound ACK), never a shared source-page URL. They
	// keep their own required fields; the ref only swaps the media source.
	"removebg":        {consumes: []string{"image"}, produces: []string{"image"}},
	"img2prompt":      {consumes: []string{"image"}, produces: []string{"text"}},
	"remini":          {consumes: []string{"image"}, produces: []string{"image"}},
	"objectdetection": {consumes: []string{"image"}, produces: []string{"image"}},
	"animesearch":     {consumes: []string{"image"}, produces: []string{"text"}},
	"imageedit":       {consumes: []string{"image", "sticker"}, produces: []string{"image"}},
	"sticker":         {consumes: []string{"image", "sticker", "video"}, produces: []string{"sticker"}},
	"smeme":           {consumes: []string{"image", "sticker", "video"}, produces: []string{"sticker"}},
	"soundsticker":    {consumes: []string{"video"}, produces: []string{"sticker", "audio"}},
	"videoenhance":    {consumes: []string{"video"}, produces: []string{"video"}},
	"convert_media":   {consumes: []string{"image", "sticker", "video", "audio", "document"}, produces: []string{"image", "video", "audio", "document"}},
	"transcribe":      {consumes: []string{"audio"}, produces: []string{"text"}},
	"whatmusic":       {consumes: []string{"audio"}, produces: []string{"text"}},
	"docinfo":         {consumes: []string{"document"}, produces: []string{"text"}},
	"pdftext":         {consumes: []string{"document"}, produces: []string{"text"}},
	"docask":          {consumes: []string{"document"}, produces: []string{"text"}},
	// Image/video search galleries: each delivered item is captured at its own
	// outbound ACK as a distinct media artifact, so a compatible consumer can
	// take one actual item (never the shared query page).
	"googleimage":    {produces: []string{"image"}},
	"pinterest":      {produces: []string{"image"}},
	"pinterestvideo": {produces: []string{"video"}},
	"pinsticker":     {produces: []string{"sticker"}},
	"safebooru":      {produces: []string{"image"}},
	"danbooru":       {produces: []string{"image"}},
	"waifu":          {produces: []string{"image"}},
	"neko":           {produces: []string{"image"}},
	"openimg":        {produces: []string{"image"}},
	"pixiv_safe":     {produces: []string{"image"}},
	"pixiv_nsfw":     {produces: []string{"image"}},
}

type actionRefSpec struct {
	consumes []string
	produces []string
	payload  string
}

// applyActionRefs attaches the optional "ref" (consumer) / "continue" and
// "stage_only" (producer) fields and the consume/produce contract to the
// descriptors that support composition. It also makes a ref-capable payload
// optional at the schema level
// so the model can offer EITHER a payload OR a trusted ref; Build still enforces
// that at least one is present. It runs before schema rendering so the offered
// schema advertises the fields.
func applyActionRefs(list []Descriptor) {
	for i := range list {
		d := &list[i]
		spec, ok := actionRefSpecs[d.Source]
		if ok {
			d.Consumes = spec.consumes
			d.Produces = spec.produces
			d.refPayload = spec.payload
			if len(spec.consumes) > 0 {
				d.fields = append(d.fields, Field{
					Name: "ref", Kind: String, Required: false, MaxLen: 64,
					Description: `trusted reference: "item:N" for an earlier displayed item, "quote", "prev", or "artifact:<id>" exposed by an earlier stage of THIS turn. A ref replaces the media/URL/text input, so a search result can feed a sticker/meme/edit without re-sending it.`,
				})
			}
			if spec.payload != "" {
				d.fields = relaxRequired(d.fields, spec.payload)
			}
		}
		// Only a producer has a result to prepare for a later tool; a mutation,
		// output or non-producer action has nothing to stage.
		if len(spec.produces) > 0 {
			d.fields = append(d.fields, Field{
				Name: "stage_only", Kind: Bool, Required: false,
				Description: "true prepares this result internally for a later tool without sending it; use for intermediate inputs only; omit/false delivers requested output",
			})
		}
		// Only actions that can hand a result to a later stage advertise the
		// opt-in: adding the field to every terminal action would repeat its
		// description across the whole tool schema for no usable follow-up.
		if len(spec.produces) > 0 || len(spec.consumes) > 0 {
			d.offersContinue = true
			d.fields = append(d.fields, Field{
				Name: "continue", Kind: Bool, Required: false,
				Description: "true opens one more round after this successful action (for example to use its result); false ends the turn after it; omit it and an action that produced image/video opens one automatic handoff round so you can use the exposed artifact handle.",
			})
		}
	}
}

// catalog is built last so actionRefSpecs (read inside buildCatalog) is already
// initialized when the manifest is assembled.
var catalog = buildCatalog()
