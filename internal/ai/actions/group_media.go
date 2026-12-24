package actions

import (
	"errors"
	"strconv"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

func inGroup(tc ai.ToolContext) bool { return tc.IsGroup }

func inPrivate(tc ai.ToolContext) bool { return !tc.IsGroup }

// groupAdmin is for commands that only need the sender to be admin.
func groupAdmin(tc ai.ToolContext) bool { return tc.IsGroup && (tc.IsOwner || tc.IsAdmin) }

// groupMediaActions exposes the group tools and media commands that v1 never
// offered to its model. Group mutations still wait for the sender's Ya/Batal
// tap (isAIGroupMutation in the runtime bridge).
func groupMediaActions() []Descriptor {
	target := func() Field { return boundedText("target", "mentioned/quoted member", true, 64) }
	return []Descriptor{
		actionWithCommand("setwelcome", "Set the group's welcome or goodbye text.", groupAdmin, welcomeCommand, welcomeArgs,
			msgField(), enumField("event", "which text", true, "welcome", "leave"),
			boundedText("text", "new text; optional tags @subject @members @desc", true, 2000)),
		actionWithCommand("closetime", "Close or open the group later: once after a duration, or weekly at a time.", groupManager, closetimeCommand, argsFrom("when"),
			msgField(), enumField("action", "close or open", true, "close", "open"),
			boundedText("when", `duration ("1 jam 30 menit") or "HH:MM" plus days ("22:00 senin-jumat", "05:00 all")`, true, 100)),
		action("schedule", "schedule", "Add or delete a daily group schedule that sends a message and may open/close the group.", groupManager, scheduleArgs,
			msgField(), enumField("op", "add or delete", true, "add", "delete"),
			boundedText("time", "HH:MM WIB", true, 5),
			enumField("action", "group action when adding", false, "open", "close", "none"),
			boundedText("text", "message to send when adding", false, 1000)),
		action("schedule_list", "schedule", "List the group's schedules.", groupManager, fixedArgs("list"), msgField()),
		action("warn", "warn", "Give a mentioned/quoted member one warning.", groupManager, targetWithReason,
			msgField(), target(), boundedText("reason", "short reason", false, 120)),
		action("unwarn", "unwarn", "Remove one warning from a mentioned/quoted member.", groupAdmin, targetOnly(), msgField(), target()),
		action("resetwarn", "resetwarn", "Clear all warnings of a mentioned/quoted member.", groupAdmin, targetOnly(), msgField(), target()),
		action("warnlist", "warnlist", "List members with warnings in this group.", groupAdmin, fixedArgs(""), msgField()),

		action("memory", "memory", "Show what the bot remembers about the sender (private chat only).", inPrivate, fixedArgs(""), msgField()),

		action("enhance", "enhance", "Upscale an attached/quoted image with a chosen mode; use remini when the user names no mode.", mediaKind("image"), argsFrom("mode"),
			msgField(), enumField("mode", "pho=photo ani=anime std=standard cf=face text=text", true, "phox2", "phox4", "anix2", "anix4", "stdx2", "stdx4", "cf", "text")),
		action("triggered", "triggered", "Make a shaking TRIGGERED sticker from an attached/quoted image.", mediaKind("image"), fixedArgs(""), msgField()),
		action("swm", "swm", "Make a sticker with a custom pack name from attached/quoted media.", mediaKind("image", "sticker", "video"), argsFrom("pack"),
			msgField(), boundedText("pack", "sticker pack name", true, 100)),
		action("brat", "brat", "Make a brat-style text sticker.", always, argsFrom("text"), msgField(), boundedText("text", "sticker text", true, 300)),
		action("bratv", "bratv", "Make an animated brat-style text sticker.", always, argsFrom("text"), msgField(), boundedText("text", "sticker text", true, 300)),
		action("iqc", "iqc", "Draw text as an iPhone WhatsApp chat screenshot.", always, argsFrom("text"), msgField(), boundedText("text", "chat text", true, 500)),
		action("gtts", "gtts", "Read text aloud in a chosen language with a plain machine voice; use voice for the bot's own voice.", always, pipeArgs("lang", "text"),
			msgField(), boundedText("lang", "language code such as id, en, ja", true, 8), boundedText("text", "text to read", true, 1000)),
		action("elevenlabs", "elevenlabs", "Read text aloud with a voice the user named.", always, pipeArgs("voice", "text"),
			msgField(), boundedText("voice", "voice name from the user", true, 64), boundedText("text", "text to read", true, 1000)),

		action("pack", "pack", "List this chat's sticker packs, or send one of them to the chat.", always, packArgs,
			msgField(), enumField("op", "list or send", true, "list", "send"), boundedText("number", "pack number when sending", false, 4)),
		actionWithCommand("burik", "Deliberately lower the quality of attached/quoted media, or blur it.", mediaKind("image", "sticker", "video", "audio"), burikCommand, fixedArgs(""),
			msgField(), enumField("effect", "burik = lower quality (default)", false, "burik", "blur")),

		action("mediafire", "mediafire", "Download a file from a MediaFire link in the message.", hasURLOrRef, urlOnly(), msgField(), urlField(true)),
		action("spotify", "spotify", "Download a song from a Spotify track link in the message.", hasURLOrRef, urlOnly(), msgField(), urlField(true)),
		action("gitclone", "gitclone", "Download a GitHub repository link in the message as ZIP.", hasURLOrRef, urlOnly(), msgField(), urlField(true)),
	}
}

func welcomeCommand(v map[string]any) string {
	if valueString(v["event"]) == "leave" {
		return "setleave"
	}
	return "setwelcome"
}

func welcomeArgs(v map[string]any) (string, string, string, error) {
	return "text " + strings.TrimSpace(valueString(v["text"])), "", "", nil
}

func closetimeCommand(v map[string]any) string {
	if valueString(v["action"]) == "open" {
		return "opentime"
	}
	return "closetime"
}

// scheduleArgs writes the command's own form: "add text|action|HH:MM,zone".
func scheduleArgs(v map[string]any) (string, string, string, error) {
	at := strings.TrimSpace(valueString(v["time"]))
	if valueString(v["op"]) == "delete" {
		return "delete " + at, "", "", nil
	}
	action := valueString(v["action"])
	text := strings.TrimSpace(strings.ReplaceAll(valueString(v["text"]), "|", "/"))
	if action == "" {
		action = "none"
	}
	if text == "" && action == "none" {
		return "", "", "", errors.New("schedule needs a text or an open/close action")
	}
	return "add " + text + "|" + action + "|" + at + ",Asia/Jakarta", "", "", nil
}

func targetWithReason(v map[string]any) (string, string, string, error) {
	return strings.TrimSpace(valueString(v["reason"])), strings.TrimSpace(valueString(v["target"])), "", nil
}

func pipeArgs(head, tail string) mapFn {
	return func(v map[string]any) (string, string, string, error) {
		return strings.TrimSpace(valueString(v[head])) + "|" + strings.TrimSpace(valueString(v[tail])), "", "", nil
	}
}

func packArgs(v map[string]any) (string, string, string, error) {
	if valueString(v["op"]) != "send" {
		return "list", "", "", nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(valueString(v["number"])))
	if err != nil || n < 1 {
		return "", "", "", errors.New("pack send needs a pack number from the list")
	}
	return "send " + strconv.Itoa(n), "", "", nil
}

// burikCommand picks the route alias, which is how the handler tells them apart.
func burikCommand(v map[string]any) string {
	if valueString(v["effect"]) == "blur" {
		return "blur"
	}
	return "burik"
}
