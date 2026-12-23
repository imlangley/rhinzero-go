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

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"github.com/imlangley/rhinzero-go/internal/media/tts"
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

// VoiceOptions carries the operator-resolved voice catalog. Speech always uses
// the shared injected Deps.RhinAPI client; legacy xterm env/config keys do not
// unlock this family.
type VoiceOptions struct {
	Voices []string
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
	v := &voiceCommands{deps: deps, voices: voices}
	specs := []dispatch.RouteSpec{
		{Name: "voice", Aliases: append([]string{"tts", "vn"}, dynamicVoiceAliases(voices)...),
			Category: ttsCategory, AllowReaction: true, Description: "Ubah teks jadi suara karakter",
			Handler: v.voiceCmd()},
		{Name: "elevenlabs",
			Category: ttsCategory, Description: "Ubah teks jadi suara dengan pilihan suara",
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

// voiceCommands is the handler set: Deps plus the resolved catalog.
type voiceCommands struct {
	deps   *Deps
	voices []string
}

// client builds the speech client over the shared injected RhinAPI client.
// No legacy Termai/xterm key or URL can configure or unlock speech.
func (v *voiceCommands) client() *tts.Client {
	if v.deps == nil {
		return tts.NewClient(tts.Options{})
	}
	return tts.NewClient(tts.Options{RhinAPI: v.deps.RhinAPI})
}

// voiceUnavailableHint is the regular-member copy when the provider credential
// is absent. It names the feature status, never the env variable behind it.
const voiceUnavailableHint = "fitur suara belum aktif nih, bilang owner ya buat ngaktifinnya"

// catalog renders the `.voice list` card, lowercasing each entry the way v1 does
// (Data.voices.map(v => v.toLowerCase())). The title and count are Indonesian
// and the example commands use the invoking prefix.
func (v *voiceCommands) catalog(prefix string) string {
	rows := []string{uiFact("Suara", fmt.Sprintf("%d pilihan", len(v.voices)))}
	for _, name := range v.voices {
		rows = append(rows, uiItem(uiCommand(strings.ToLower(name))))
	}
	example := "nama"
	if len(v.voices) > 0 {
		example = strings.ToLower(v.voices[0])
	}
	hint := uiFact("Contoh", uiCommand(prefix+"voice "+example+" halo"))
	if len(v.voices) > 0 {
		hint = uiJoin(hint, uiFact("Alternatif", uiCommand(prefix+example+" halo")))
	}
	return uiJoin(uiCard("Pilihan Suara", rows...), hint)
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
		return &dispatch.UsageError{Message: "gua belum bisa nerima medianya nih, bentar ya"}
	}
	client := v.client()
	if !client.Configured() {
		return &dispatch.UsageError{Message: voiceUnavailableHint}
	}
	// Actual synthesis attempt starts next; a same-message redelivery after
	// any failure must not replay the generative call.
	cc.MarkNoRetry()
	audio, err := client.ElevenLabs(ctx, voice, clean, tts.DefaultSpeed)
	if err != nil {
		if errors.Is(err, tts.ErrTextTooLong) {
			return &dispatch.UsageError{Message: "teksnya terlalu panjang (maks 350 karakter), coba persingkat dulu."}
		}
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
				return &dispatch.UsageError{Message: "voice ai-nya lagi ga ada nih"}
			}
			return v.synthesizeAndSend(ctx, cc, voice, args)
		}

		switch cmd {
		case "voice", "tts", "vn":
			if args == "" || strings.EqualFold(args, "list") {
				return v.deps.exampleChoices(ctx, cc, "Pilihan Suara", "Suara", "voice", voiceLabels, v.voices, v.catalog(prefix))
			}
			fields := strings.Fields(args)
			voice := tts.ResolveVoice(fields[0], v.voices)
			if voice == "" {
				return &dispatch.UsageError{Message: fmt.Sprintf("voice-nya ga ada nih, ketik %s buat liat pilihannya", uiCommand(prefix+"voice list"))}
			}
			text := strings.TrimSpace(strings.TrimPrefix(args, fields[0]))
			if text == "" {
				// v1 delegates `voice <name>` with no text to the elevenlabs
				// handler, whose empty-text branch shows the catalog.
				return &dispatch.UsageError{Message: uiFact("Contoh", uiCommand(prefix+"voice "+fields[0]+" halo"))}
			}
			return v.synthesizeAndSend(ctx, cc, voice, text)
		default:
			// Alias invocation: the command word itself is the voice name.
			voice := tts.ResolveVoice(cmd, v.voices)
			if voice == "" {
				return &dispatch.UsageError{Message: fmt.Sprintf("voice-nya ga ada nih, ketik %s buat liat pilihannya", uiCommand(prefix+"voice list"))}
			}
			if args == "" {
				return &dispatch.UsageError{Message: "tulis teks yang mau diomongin dulu ya"}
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
			return v.deps.exampleChoices(ctx, cc, "Pilihan Suara", "Suara", "voice", voiceLabels, v.voices, v.catalog(menuPrefix(cc.Envelope.Prefix)))
		}
		return v.synthesizeAndSend(ctx, cc, voice, text)
	}
}
