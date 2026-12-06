// tts_cmds.go — the voice/elevenlabs command family (v1 helpers/Events/tts.js
// register block): `.voice`/`.tts`/`.vn` plus every operator voice name as a
// dynamic alias, and `.elevenlabs voice|text`.
//
// Scope note: the gTTS half of v1 tts.js (`.gtts`, services/tts/gtts.js) is
// owned by the gap writer's util_cmds.go; this file registers no `.gtts` route
// and never claims `.tts` from it. The parent drops the `tts` alias from that
// gtts route before RegisterAll so both families coexist.
//
// Wiring: RegisterAll passes the optional root tts_voices catalog at boot.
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
	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"github.com/imlangley/rhinzero-go/internal/media/tts"
	"github.com/imlangley/rhinzero-go/internal/xterm"
)

// ttsCategory groups the family in .menu (media).
const ttsCategory = "media"

// DefaultVoices is the v1 static voice catalog (toolkit/set/global.js:235-254),
// used as the fallback when tts_voices carries no voice list. It is a safe,
// non-secret default; provider name casing is preserved (MasKhanID, Myka,
// CelzoID) while dynamic aliases register lowercased.
var DefaultVoices = []string{
	"prabowo", "yanzgpt", "bella", "megawati", "echilling", "adam",
	"thomas_shelby", "michi_jkt48", "nokotan", "jokowi", "boboiboy",
	"keqing", "anya", "yanami_anna", "MasKhanID", "Myka", "raiden", "CelzoID",
}

// VoiceOptions carries the operator-resolved voice catalog plus the env view
// the relay needs. Voices comes from FileConfig.TTSVoices; Env supplies the
// XTERM_API_KEY/URL that outrank config.json api.xterm (v1 xtermApi.js).
type VoiceOptions struct {
	Voices []string
	Env    *config.Env
	// Fetch overrides the relay transport; nil uses the SSRF-safe default.
	// Tests inject a fake so the family runs 100% offline.
	Fetch tts.FetchFunc
}

// ResolveVoices returns the operator-supplied catalog, or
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
// Cost: all voice aliases use one eight-credit synthesis reservation.
func RegisterVoiceCommands(reg *dispatch.Registry, deps *Deps, opts VoiceOptions) error {
	voices := ResolveVoices(opts.Voices)
	v := &voiceCommands{deps: deps, voices: voices, env: opts.Env, fetch: opts.Fetch}
	specs := []dispatch.RouteSpec{
		{Name: "voice", Aliases: append([]string{"tts", "vn"}, dynamicVoiceAliases(voices)...),
			Category: ttsCategory, AllowReaction: true, Description: "Teks jadi suara (multi voice ElevenLabs)",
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
// and URL win independently over config.json api.xterm, then defaults.
func (v *voiceCommands) client() *tts.Client {
	var envURL, envKey, cfgURL, cfgKey string
	if v.deps != nil && v.deps.Config != nil {
		if snap := v.deps.Config.Snapshot(); snap != nil {
			cfgURL, cfgKey = snap.API.Xterm.URL, snap.API.Xterm.Key
		}
	}
	if v.env != nil {
		envURL, envKey = v.env.XTermAPIURL, v.env.XTermAPIKey
	}
	base, key := xterm.Resolve(envURL, envKey, cfgURL, cfgKey)
	return tts.NewClient(tts.Options{BaseURL: base, APIKey: key, Fetch: v.fetchFn()})
}

// fetchFn resolves the relay transport per call: the registration-time option
// wins, then the per-instance Deps seam, then nil (the SSRF-safe production
// default). Reading Deps here keeps the seam injectable after boot without a
// second network path.
func (v *voiceCommands) fetchFn() tts.FetchFunc {
	if v.fetch != nil {
		return v.fetch
	}
	if v.deps != nil {
		return v.deps.VoiceFetch
	}
	return nil
}

// voiceUnavailableHint is the regular-member copy when the provider credential
// is absent. It names the feature status, never the env variable behind it.
const voiceUnavailableHint = "fitur suara belum aktif. hubungi owner buat mengaktifkannya."

// catalog renders the `.voice list` card, lowercasing each entry the way v1 does
// (Data.voices.map(v => v.toLowerCase())). The title and count are Indonesian
// and the example commands use the invoking prefix.
func (v *voiceCommands) catalog(prefix string) string {
	rows := []string{uiFact("Model", fmt.Sprintf("%d tersedia", len(v.voices)))}
	for _, name := range v.voices {
		rows = append(rows, uiItem(uiCommand(strings.ToLower(name))))
	}
	example := "nama"
	if len(v.voices) > 0 {
		example = strings.ToLower(v.voices[0])
	}
	hint := fmt.Sprintf("ketik %svoice [nama] halo, atau langsung %s%s halo", prefix, prefix, example)
	return uiJoin(uiCard("VOICE", rows...), uiNote(hint))
}

// synthesizeAndSend is the shared tail: clean the text, call the relay, then
// send. Ordinary .voice audio stays the provider MP3 with ptt=false (v1
// tts.js:123-128 sends audio/mpeg). The AI voice path keeps v1's ptt voice-note
// intent (helpers/interactive.js:1280-1288) but transcodes the provider MP3 to
// real OGG/Opus through the same converter .tovn uses, because the shared send
// boundary only accepts an Opus payload as PTT (internal/wa/send.go audioMime).
// It never replies: no-work paths return *UsageError, failures return a plain
// error (see the file header contract). A local encode failure marks the media
// failed so the dispatcher keeps its media refund handling.
func (v *voiceCommands) synthesizeAndSend(ctx context.Context, cc *dispatch.CommandContext, voice, text string) error {
	env := cc.Envelope
	clean := tts.CleanText(text)
	if clean == "" {
		return &dispatch.UsageError{Message: "teksnya kosong setelah dibersihin, coba tulis lagi tanpa wkwk."}
	}
	if v.deps == nil || v.deps.Media == nil {
		return &dispatch.UsageError{Message: "adapter media belum siap, butuh koneksi WA aktif"}
	}
	client := v.client()
	if !client.Configured() {
		return &dispatch.UsageError{Message: voiceUnavailableHint}
	}
	audio, err := client.ElevenLabs(ctx, voice, clean, tts.DefaultSpeed)
	if err != nil {
		if errors.Is(err, tts.ErrUsage) {
			// Config-shaped, not a transient failure: no charge, one hint.
			return &dispatch.UsageError{Message: voiceUnavailableHint}
		}
		// Provider limit / malformed body / timeout: a real failure. The
		// dispatcher owns the single failure line and the refund.
		return fmt.Errorf("voice: %w", err)
	}
	ptt := isAIVoice(ctx)
	if ptt {
		opus, cerr := ffmpeg.Convert(ctx, audio, ffmpeg.FormatOpus)
		if cerr != nil {
			// Nothing was sent: report the real encoder cause, and mark the
			// media failure so refund/ratio handling matches .tovn.
			cc.MarkMediaFailed()
			return fmt.Errorf("voice opus: %w", cerr)
		}
		audio = opus
	}
	if err := v.deps.Media.SendAudio(ctx, env.ChatJID, env.MessageID, audio, ptt); err != nil {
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
		prefix := menuPrefix(env.Prefix)
		if isAIVoice(ctx) && cmd == "voice" {
			voice := "bella"
			if v.deps.Config != nil {
				if snap := v.deps.Config.Snapshot(); snap != nil && strings.TrimSpace(snap.Cfg.AIVoice) != "" {
					voice = snap.Cfg.AIVoice
				}
			}
			voice = tts.ResolveVoice(voice, v.voices)
			if voice == "" {
				return &dispatch.UsageError{Message: "voice AI yang dikonfigurasi tidak tersedia."}
			}
			return v.synthesizeAndSend(ctx, cc, voice, args)
		}

		switch cmd {
		case "voice", "tts", "vn":
			if args == "" || strings.EqualFold(args, "list") {
				return &dispatch.UsageError{Message: v.catalog(prefix)}
			}
			fields := strings.Fields(args)
			voice := tts.ResolveVoice(fields[0], v.voices)
			if voice == "" {
				return &dispatch.UsageError{Message: fmt.Sprintf("voice ga ada, ketik %svoice list", prefix)}
			}
			text := strings.TrimSpace(strings.TrimPrefix(args, fields[0]))
			if text == "" {
				// v1 delegates `voice <name>` with no text to the elevenlabs
				// handler, whose empty-text branch shows the catalog.
				return &dispatch.UsageError{Message: v.catalog(prefix)}
			}
			return v.synthesizeAndSend(ctx, cc, voice, text)
		default:
			// Alias invocation: the command word itself is the voice name.
			voice := tts.ResolveVoice(cmd, v.voices)
			if voice == "" {
				return &dispatch.UsageError{Message: fmt.Sprintf("voice ga ada, ketik %svoice list", prefix)}
			}
			if args == "" {
				return &dispatch.UsageError{Message: "Harap sertakan teks untuk diucapkan!"}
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
			return &dispatch.UsageError{Message: v.catalog(menuPrefix(cc.Envelope.Prefix))}
		}
		return v.synthesizeAndSend(ctx, cc, voice, text)
	}
}
