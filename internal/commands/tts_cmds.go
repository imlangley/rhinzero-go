// tts_cmds.go — the voice/elevenlabs command family (v1 helpers/Events/tts.js
// register block): `.voice`/`.tts`/`.vn` plus every operator voice name as a
// dynamic alias, and `.elevenlabs voice|text`.
//
// Scope note: the gTTS half of v1 tts.js (`.gtts`, services/tts/gtts.js) is
// owned by the gap writer's util_cmds.go; this file registers no `.gtts` route
// and never claims `.tts` from it. The parent drops the `tts` alias from that
// gtts route before RegisterAll so both families coexist.
//
// Wiring: RegisterVoiceCommands is the single entry point. The parent resolves
// the voice catalog from configExtras at startup and passes it here, so no
// voice list is invented in this package. This file does NOT register itself
// into builtin/app; the parent threads it.
//
// Outcome contract (matches the corrected dispatcher): the handler never sends
// its own hint.
//   - "nothing to do / bad input" (empty or unknown voice, empty text, no
//     provider key) returns *UsageError so the dispatcher refunds in FULL and
//     sends exactly one usage message (or none when Message is empty).
//   - a real failure (provider limit, malformed body, timeout, send error) is
//     returned as a plain error so the dispatcher owns the single failure
//     message and the refund.
//
// Neither path replies directly: a handler reply plus a returned error would
// double the user-visible message once the dispatcher correction lands.
package commands

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/tts"
)

// ttsCategory groups the family in .menu (media).
const ttsCategory = "media"

// DefaultVoices is the v1 static voice catalog (toolkit/set/global.js:235-254),
// used as the fallback when configExtras carries no voice list. It is a safe,
// non-secret default; provider name casing is preserved (MasKhanID, Myka,
// CelzoID) while dynamic aliases register lowercased.
var DefaultVoices = []string{
	"prabowo", "yanzgpt", "bella", "megawati", "echilling", "adam",
	"thomas_shelby", "michi_jkt48", "nokotan", "jokowi", "boboiboy",
	"keqing", "anya", "yanami_anna", "MasKhanID", "Myka", "raiden", "CelzoID",
}

// VoiceOptions carries the operator-resolved voice catalog plus the env view
// the relay needs. Voices comes from migrated configExtras; Env supplies the
// XTERM_API_KEY that outranks config.json api.xterm.key (v1 xtermApi.js).
type VoiceOptions struct {
	Voices []string
	Env    *config.Env
	// Fetch overrides the relay transport; nil uses the SSRF-safe default.
	// Tests inject a fake so the family runs 100% offline.
	Fetch tts.FetchFunc
}

// UsageError reports "the input was wrong / there was nothing to do here" — a
// help-shaped outcome, not a command failure. The handler returns it instead of
// replying, so the dispatcher can refund the lease in FULL exactly once and
// send exactly one usage message; the handler never replies on this path.
//
// Shape-compatible with dispatch.UsageError{Message string}.
//
// shortcut: mirrored locally only because internal/dispatch is not writable in
// this lane. When dispatch.UsageError lands, the parent swaps every
// &UsageError{Message: …} for &dispatch.UsageError{Message: …} (one-line change
// per site) and deletes this type.
type UsageError struct {
	// Message is the single user-facing hint (empty means say nothing).
	Message string
}

// Error implements error.
func (e *UsageError) Error() string {
	if e == nil || e.Message == "" {
		return "commands: usage"
	}
	return "commands: usage: " + e.Message
}

// ResolveVoices returns the operator-supplied catalog from configExtras, or
// DefaultVoices when none is supplied — the parent never has to read live
// config/.env just to get a usable catalog.
func ResolveVoices(configured []string) []string {
	if len(configured) > 0 {
		return configured
	}
	return DefaultVoices
}

// RegisterVoiceCommands registers .voice (aliases tts, vn, plus one alias per
// catalog voice) and .elevenlabs. An empty catalog falls back to DefaultVoices
// (v1 staticData.voices), so the meta commands always have something to list.
//
// Cost: the corrected dispatcher bills the ACTUAL trigger the user typed
// (v1 getCommandCreditCost(cht.cmd)). v1 featureCosts lists only "voice" and
// "elevenlabs" (8, media); a dynamic voice alias (e.g. .prabowo) and .tts/.vn
// are not in that table, so they bill the v1 default (1). No per-alias cost is
// invented here.
func RegisterVoiceCommands(reg *dispatch.Registry, deps *Deps, opts VoiceOptions) error {
	voices := ResolveVoices(opts.Voices)
	v := &voiceCommands{deps: deps, voices: voices, env: opts.Env, fetch: opts.Fetch}
	specs := []dispatch.RouteSpec{
		{Name: "voice", Aliases: append([]string{"tts", "vn"}, dynamicVoiceAliases(voices)...),
			Category: ttsCategory, Description: "Teks jadi suara (multi voice ElevenLabs)",
			Handler: v.voiceCmd()},
		{Name: "elevenlabs",
			Category: ttsCategory, Description: "TTS ElevenLabs voice|text",
			Handler: v.elevenLabsCmd()},
	}
	for _, s := range specs {
		if err := reg.Register(s); err != nil {
			return err
		}
	}
	return nil
}

// dynamicVoiceAliases turns each catalog voice into a lowercase command alias
// (v1 Data.voices.map(a => a.toLowerCase())). The catalog itself keeps the
// provider's name casing so the relay receives it verbatim; only the alias and
// the listing are lowercased. Names that are empty, duplicated, or already
// claimed by the meta commands are dropped so registration cannot collide.
func dynamicVoiceAliases(voices []string) []string {
	if len(voices) == 0 {
		return nil
	}
	taken := map[string]struct{}{"voice": {}, "tts": {}, "vn": {}, "elevenlabs": {}}
	out := make([]string, 0, len(voices))
	for _, name := range voices {
		key := strings.ToLower(strings.TrimSpace(name))
		if key == "" {
			continue
		}
		if _, dup := taken[key]; dup {
			continue
		}
		taken[key] = struct{}{}
		out = append(out, key)
	}
	return out
}

// voiceCommands is the handler set: Deps plus the resolved catalog/env.
type voiceCommands struct {
	deps   *Deps
	voices []string
	env    *config.Env
	fetch  tts.FetchFunc
}

// client builds the relay client. Priority matches v1 xtermApi.js: the env key
// wins over config.json api.xterm.key; the base URL comes from
// api.xterm.url with api.termai.cc as the source default.
func (v *voiceCommands) client() *tts.Client {
	base, key := tts.DefaultBaseURL, ""
	if v.deps != nil && v.deps.Config != nil {
		if snap := v.deps.Config.Snapshot(); snap != nil {
			key = strings.TrimSpace(snap.API.Xterm.Key)
			if u := strings.TrimSpace(snap.API.Xterm.URL); u != "" {
				base = u
			}
		}
	}
	if v.env != nil && strings.TrimSpace(v.env.XTermAPIKey) != "" {
		key = strings.TrimSpace(v.env.XTermAPIKey)
	}
	return tts.NewClient(tts.Options{BaseURL: base, APIKey: key, Fetch: v.fetch})
}

// catalog renders the v1 `.voice list` card, lowercasing each entry the way v1
// does (Data.voices.map(v => v.toLowerCase())).
func (v *voiceCommands) catalog() string {
	var b strings.Builder
	fmt.Fprintf(&b, "*Voice Models* _(%d available)_\n\n", len(v.voices))
	for _, name := range v.voices {
		fmt.Fprintf(&b, "▸ `%s`\n", strings.ToLower(name))
	}
	b.WriteString("\n_ketik_ `.voice [nama] halo` _atau langsung_ `.prabowo halo`")
	return b.String()
}

// synthesizeAndSend is the shared tail: clean the text, call the relay, send
// the audio as an ordinary MP3 (v1 sends audio/mpeg with ai:true — never a
// voice note, so ptt=false). It never replies: no-work paths return
// *UsageError, failures return a plain error (see the file header contract).
func (v *voiceCommands) synthesizeAndSend(ctx context.Context, cc *dispatch.CommandContext, voice, text string) error {
	env := cc.Envelope
	clean := tts.CleanText(text)
	if clean == "" {
		return &UsageError{Message: "teksnya kosong setelah dibersihin 🙏 coba tulis lagi tanpa wkwk."}
	}
	if v.deps == nil || v.deps.Media == nil {
		return &UsageError{Message: "adapter media belum siap, butuh koneksi WA aktif 🤖"}
	}
	client := v.client()
	if !client.Configured() {
		return &UsageError{Message: "voice belum dikonfigurasi operator (XTERM_API_KEY) 🙏"}
	}
	audio, err := client.ElevenLabs(ctx, voice, clean, tts.DefaultSpeed)
	if err != nil {
		if errors.Is(err, tts.ErrUsage) {
			// Config-shaped, not a transient failure: no charge, one hint.
			return &UsageError{Message: "voice belum dikonfigurasi operator (XTERM_API_KEY) 🙏"}
		}
		// Provider limit / malformed body / timeout: a real failure. The
		// dispatcher owns the single failure line and the refund.
		return fmt.Errorf("voice: %w", err)
	}
	if err := v.deps.Media.SendAudio(ctx, env.ChatJID, env.MessageID, audio, false); err != nil {
		return fmt.Errorf("voice send: %w", err)
	}
	return nil
}

// ── .voice / .tts / .vn / .<voice> ──────────────────────────────────────────

// voiceCmd is v1's combined meta + alias handler: the meta commands show the
// catalog (no args or "list") or delegate `voice <name> <text>`; an alias
// command carries the voice name in Envelope.Command and the text in RawArgs.
// Every no-work branch returns *UsageError so listing costs nothing.
func (v *voiceCommands) voiceCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		cmd := strings.ToLower(strings.TrimSpace(env.Command))
		args := strings.TrimSpace(env.RawArgs)

		switch cmd {
		case "voice", "tts", "vn":
			if args == "" || strings.EqualFold(args, "list") {
				return &UsageError{Message: v.catalog()}
			}
			fields := strings.Fields(args)
			voice := tts.ResolveVoice(fields[0], v.voices)
			if voice == "" {
				return &UsageError{Message: "voice ga ada, ketik `.voice list`"}
			}
			text := strings.TrimSpace(strings.TrimPrefix(args, fields[0]))
			if text == "" {
				// v1 delegates `voice <name>` with no text to the elevenlabs
				// handler, whose empty-text branch shows the catalog.
				return &UsageError{Message: v.catalog()}
			}
			return v.synthesizeAndSend(ctx, cc, voice, text)
		default:
			// Alias invocation: the command word itself is the voice name.
			voice := tts.ResolveVoice(cmd, v.voices)
			if voice == "" {
				return &UsageError{Message: "voice ga ada, ketik `.voice list`"}
			}
			if args == "" {
				return &UsageError{Message: "Harap sertakan teks untuk diucapkan!"}
			}
			return v.synthesizeAndSend(ctx, cc, voice, args)
		}
	}
}

// ── .elevenlabs ─────────────────────────────────────────────────────────────

// elevenLabsCmd is v1's `.elevenlabs voice|text` (also `voice text`): a missing
// or unknown voice, or empty text, is a no-work usage outcome (catalog card,
// no charge) instead of a request.
func (v *voiceCommands) elevenLabsCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		voice, text := tts.ParseVoiceText(cc.Envelope.RawArgs, v.voices)
		if voice == "" || text == "" {
			return &UsageError{Message: v.catalog()}
		}
		return v.synthesizeAndSend(ctx, cc, voice, text)
	}
}
