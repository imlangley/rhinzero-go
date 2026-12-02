package actions

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

// buildCatalog is the finite v1 union: 10 URL rules, 22 runtime tools,
// 39 static tools, imageedit, videoenhance and docask. It is not the offered
// per-turn set; Eligible + the parent callback decide that.
func buildCatalog() []Descriptor {
	list := []Descriptor{
		// ── URL_TOOL_RULES (10) ────────────────────────────────────────────
		action("yt", "yt", "Download media from a YouTube link present in the message.", hasURL, urlOnly(),
			msgField(), urlField(true)),
		action("tt", "tiktok", "Download video/audio from a TikTok link present in the message.", hasURL, urlOnly(),
			msgField(), urlField(true)),
		action("ig", "instagramdl", "Download media from an Instagram link present in the message.", hasURL, urlOnly(),
			msgField(), urlField(true)),
		action("fb", "facebookdl", "Download video from a Facebook link present in the message.", hasURL, urlOnly(),
			msgField(), urlField(true)),
		action("x", "x", "Download video from an X/Twitter link present in the message.", hasURL, urlOnly(),
			msgField(), urlField(true)),
		action("vm", "vm", "Download media from a Vimeo link present in the message.", hasURL, urlOnly(),
			msgField(), urlField(true)),
		action("dm", "dm", "Download media from a Dailymotion link present in the message.", hasURL, urlOnly(),
			msgField(), urlField(true)),
		action("tw", "tw", "Download media from a Twitch link present in the message.", hasURL, urlOnly(),
			msgField(), urlField(true)),
		action("rd", "rd", "Download media from a Reddit link present in the message.", hasURL, urlOnly(),
			msgField(), urlField(true)),
		action("sc", "soundcloud", "Download audio from a SoundCloud link present in the message.", hasURL, urlOnly(),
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
		action("ssweb", "ssweb", "Screenshot a public URL already present in the message.", hasURL, urlFromArgs(),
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
		declaredAction("pinsticker", "pinstik", "Search Pinterest and turn one result into a sticker.", argsQuery(),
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
		action("remind", "remind", "Create a personal reminder from a relative duration.", always, remindArgs(),
			msgField(),
			enumField("action", "add or preview", true, "add", "preview"),
			boundedText("duration", "relative duration such as 10 menit", true, 64),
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
		outputNoConfirm("image_source_chooser", "image_source_chooser", "Ask which image source to use for a visual request.", always,
			boundedText("msg", "natural source question", true, 4096),
			queryField(true),
			amountField(),
			boundedText("footer", "optional footer", false, 256)),
		action("pinterest", "pin", "Search Pinterest images for a clean query.", always, queryArgs(),
			msgField(), queryField(true), amountField()),
		action("pinterestvideo", "pinvid", "Search Pinterest videos for a clean query.", always, queryArgs(),
			msgField(), queryField(true), amountField()),
		action("pinterestdl", "pinterestdl", "Download media from an exact Pinterest link in the message.", hasURL, urlOnly(),
			msgField(), urlField(true)),
		action("googleimage", "gis", "Search Google Images for a descriptive query.", always, queryArgs(),
			msgField(), queryField(true), amountField()),
		action("safebooru", "safebooru", "Search safe-rated anime fanart on Safebooru.", always, queryArgs(),
			msgField(), queryField(true), amountField()),
		action("danbooru", "danbooru", "Search Danbooru; NSFW needs explicit user confirmation.", always, queryArgs(),
			msgField(), queryField(true), amountField()),
		action("waifu", "waifu", "Search waifu.im images; NSFW needs explicit user confirmation.", always, queryArgs(),
			msgField(), queryField(true), amountField()),
		action("neko", "neko", "Search safe anime neko/catgirl art on NekosAPI; not real cats (use googleimage or openimg for real animals).", always, nekoArgs(),
			msgField(), queryField(false), amountField()),
		action("openimg", "openimg", "Search open-license images on Openverse.", always, queryArgs(),
			msgField(), queryField(true), amountField()),
		action("pixiv_safe", "pixiv", "Search safe Pixiv fanart.", always, queryArgs(),
			msgField(), queryField(true), amountField()),
		action("pixiv_nsfw", "pixiv_nsfw", "Search Pixiv NSFW art; requires explicit user confirmation.", always, queryArgs(),
			msgField(), queryField(true), amountField()),
		action("sticker", "s", "Create a plain sticker from attached/quoted media.", mediaKind("image", "sticker", "video"), stickerArgs(),
			msgField(), boundedText("text", "must stay empty; meme text uses smeme", false, 4096)),
		action("soundsticker", "soundsticker", "Create a sound sticker from an attached/quoted video.", mediaKind("video"), fixedArgs(""),
			msgField()),
		action("smeme", "smeme", "Create a sticker meme with top|bottom text.", mediaKind("image", "sticker", "video"), argsFrom("text"),
			msgField(), boundedText("text", "meme caption, top|bottom", true, 4096)),
		actionWithCommand("convert_media", "Convert attached/quoted media to another format.", mediaKind("image", "sticker", "video", "audio", "document", "pdf"), convertCommand, fixedArgs(""),
			msgField(),
			enumField("to", "target format", true, "mp4", "video", "gif", "image", "img", "jpg", "jpeg", "png", "audio", "mp3", "vn"),
			enumField("from", "optional source format", false, "webp", "mp4", "image", "sticker", "media")),
		actionWithCommand("ytdlp", "Download media from a real URL with yt-dlp.", hasURL, downloadCommandFor, urlOnly(),
			msgField(), urlField(true), enumField("type", "optional output type", false, "video", "audio", "mp3", "vn")),
		action("lyrics", "lyrics", "Look up song lyrics by title and artist.", always, queryArgs(),
			msgField(), boundedText("query", "song title and artist", true, 300)),
		action("menu", "menu", "Show the bot menu.", always, fixedArgs("")),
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

var catalog = buildCatalog()
