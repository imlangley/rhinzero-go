// sticker_followup.go — v1's post-AI sticker surprise (interactive.js:162-194)
// without its global sticker pool: only this chat's bot-produced stickers are
// replayed. The delay and send run INSIDE the caller's AI-lane job, so shutdown
// cancels them, the scheduler joins them, and no detached worker survives a
// successful AI turn.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
)

const (
	stickerFollowUpChance         = 0.12
	stickerFollowUpCooldown       = 3 * time.Minute
	stickerFollowUpMinDelay       = 800 * time.Millisecond
	stickerFollowUpDelayJitter    = 1200 * time.Millisecond
	stickerFollowUpCandidateLimit = 60
)

// followUpStore is the per-chat pack surface. The concrete *pack.Store scopes
// every read by chatID; a fake can inject storage failures without touching a
// filesystem.
type followUpStore interface {
	FollowUpCandidates(context.Context, string, int) ([]pack.FollowUpCandidate, error)
	Sticker(context.Context, string, string) ([]byte, error)
	SoundSticker(context.Context, string, string) ([]byte, pack.SoundSticker, error)
}

// followUpStickerSender is deliberately NOT commands.MediaMessenger: those
// send methods recapture the replay into the pack. These adapter methods send
// the same typed sticker/sound-sticker media without a new capture.
type followUpStickerSender interface {
	SendFollowUpSticker(context.Context, string, string, []byte) error
	SendFollowUpSoundSticker(context.Context, string, string, []byte, []byte, uint32, []byte) error
}

// stickerFollowUp owns ONE process-wide decision/cooldown state. active reserves
// a turn across concurrent AI replies; last is set only after an accepted send,
// so a failed optional replay does not consume the cooldown.
type stickerFollowUp struct {
	mu     sync.Mutex
	last   time.Time
	active bool
	// now/rng/delay are hermetic test seams; nil selects the production values.
	now  func() time.Time
	rng  func() float64
	wait func(context.Context, time.Duration) error
	// store overrides the booted pack cache in focused tests.
	store followUpStore
}

func (f *stickerFollowUp) timeNow() time.Time {
	if f != nil && f.now != nil {
		return f.now()
	}
	return time.Now()
}

func (f *stickerFollowUp) roll() float64 {
	if f != nil && f.rng != nil {
		return f.rng()
	}
	return rand.Float64()
}

func (f *stickerFollowUp) claim(at time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.active || (!f.last.IsZero() && at.Sub(f.last) < stickerFollowUpCooldown) {
		return false
	}
	f.active = true
	return true
}

func (f *stickerFollowUp) settle(sent bool, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if sent {
		f.last = at
	}
	f.active = false
}

func (f *stickerFollowUp) sleep(ctx context.Context, d time.Duration) error {
	if f != nil && f.wait != nil {
		return f.wait(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// withStickerFollowUp wraps ONLY the rhin route, so the surprise runs after an
// accepted AI reply and never after a usage error, a failed send, or any other
// command. Offline DMs reuse the same route and get the same optional replay.
func (a *App) withStickerFollowUp(plain dispatch.HandlerFunc) dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		var err error
		if ctx.Value(offlineTurnKey{}) != nil {
			a.mu.Lock()
			wiring := a.pending
			a.mu.Unlock()
			if wiring != nil {
				err = a.offlineTurn(ctx, cc, wiring.cmdDeps)
			} else {
				err = a.offlineTurn(ctx, cc, nil)
			}
		} else {
			err = plain(ctx, cc)
		}
		if err != nil || cc == nil || cc.Reply == nil {
			return err
		}
		// v1 only appends the surprise to a plain text reply; a successful
		// terminal action already delivered its own result.
		if cc.TerminalAction() {
			return nil
		}
		sender, ok := cc.ReplyTransport().(followUpStickerSender)
		if !ok {
			return nil
		}
		store := a.followUp.store
		if store == nil {
			if a.packCache == nil {
				return nil
			}
			store = a.packCache
		}
		a.followUp.run(ctx, store, sender, cc.Envelope.ChatJID, cc.Envelope.MessageID, a.Logger)
		return nil
	}
}

// run never returns an error: the AI reply already succeeded, so a missing
// cache, a read failure, a send failure, or cancellation only logs.
func (f *stickerFollowUp) run(ctx context.Context, store followUpStore, sender followUpStickerSender, chatID, quotedID string, logger *slog.Logger) {
	if f == nil || store == nil || sender == nil || chatID == "" || ctx.Err() != nil {
		return
	}
	if !(f.roll() <= stickerFollowUpChance) {
		return
	}
	claimAt := f.timeNow()
	if !f.claim(claimAt) {
		return
	}
	success := false
	defer func() {
		if !success {
			f.settle(false, time.Time{})
		}
	}()
	if err := f.sleep(ctx, followUpDelay(f.roll())); err != nil || ctx.Err() != nil {
		f.log(logger, "sticker_followup_canceled", err)
		return
	}
	candidates, err := store.FollowUpCandidates(ctx, chatID, stickerFollowUpCandidateLimit)
	if err != nil || ctx.Err() != nil {
		f.log(logger, "sticker_followup_list_failed", err)
		return
	}
	if len(candidates) == 0 {
		return
	}
	candidate := candidates[followUpPick(f.roll(), len(candidates))]
	attempted, err := f.sendCandidate(ctx, store, sender, chatID, quotedID, candidate, logger)
	switch {
	case attempted && err == nil:
		f.settle(true, f.timeNow())
		success = true
	case attempted:
		f.log(logger, "sticker_followup_send_failed", err)
	default:
		f.log(logger, "sticker_followup_read_failed", err)
	}
}

// sendCandidate sends one pooled sticker, with its sound when it has one. An
// unreadable sound falls back to the silent sticker before anything is sent;
// attempted reports that a send started, after which nothing is retried.
func (f *stickerFollowUp) sendCandidate(ctx context.Context, store followUpStore, sender followUpStickerSender, chatID, quotedID string, c pack.FollowUpCandidate, logger *slog.Logger) (attempted bool, err error) {
	if c.SoundKey != "" {
		webp, sound, err := store.SoundSticker(ctx, chatID, c.SoundKey)
		switch {
		case err != nil:
			f.log(logger, "sticker_followup_audio_failed", err)
		case len(webp) == 0 || len(sound.Audio) == 0 || sound.DurationMS == 0 || len(sound.Waveform) != 64:
			f.log(logger, "sticker_followup_audio_failed", fmt.Errorf("invalid paired audio"))
		case ctx.Err() != nil:
			return false, ctx.Err()
		default:
			return true, sender.SendFollowUpSoundSticker(ctx, chatID, quotedID, webp, sound.Audio, sound.DurationMS, sound.Waveform)
		}
	}
	webp, err := store.Sticker(ctx, chatID, c.Hash)
	if err != nil {
		return false, err
	}
	if len(webp) == 0 {
		return false, fmt.Errorf("empty sticker")
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return true, sender.SendFollowUpSticker(ctx, chatID, quotedID, webp)
}

func (f *stickerFollowUp) log(logger *slog.Logger, event string, err error) {
	if logger != nil && err != nil {
		logger.Warn(event, "err", err)
	}
}

// followUpDelay matches v1's 800 + floor(random()*1200) ms, clamped for an
// injected out-of-range seam.
func followUpDelay(r float64) time.Duration {
	if !(r > 0) {
		return stickerFollowUpMinDelay
	}
	if r >= 1 {
		return stickerFollowUpMinDelay + stickerFollowUpDelayJitter - time.Millisecond
	}
	d := stickerFollowUpMinDelay + time.Duration(r*float64(stickerFollowUpDelayJitter))
	if max := stickerFollowUpMinDelay + stickerFollowUpDelayJitter - time.Millisecond; d > max {
		return max
	}
	return d
}

// followUpPick clamps the RNG to a valid candidate index, matching v1's
// Math.floor(random * entries.length) for finite values in [0,1).
func followUpPick(r float64, n int) int {
	if n <= 0 {
		return -1
	}
	if !(r > 0) {
		return 0
	}
	if r >= 1 {
		return n - 1
	}
	return int(r * float64(n))
}

// SendFollowUpSticker sends a cached WebP with the v1 reply quote but WITHOUT
// recapturing the replay as a newly produced sticker.
func (w *waAdapter) SendFollowUpSticker(ctx context.Context, chatJID, quotedID string, webp []byte) error {
	_, err := w.sendMediaEffect(ctx, parseJID(chatJID), wapkg.MediaSpec{
		Kind: wapkg.MediaKindSticker, Data: webp, MimeType: "image/webp",
		Quote: w.quoteFor(ctx, chatJID, quotedID, ""),
	})
	if err != nil {
		return fmt.Errorf("wa adapter: sticker follow-up: %w", err)
	}
	return nil
}

// SendFollowUpSoundSticker is the sound counterpart; no capture after send.
func (w *waAdapter) SendFollowUpSoundSticker(ctx context.Context, chatJID, quotedID string, webp, opus []byte, durationMS uint32, waveform []byte) error {
	_, err := w.sendMediaEffect(ctx, parseJID(chatJID), wapkg.MediaSpec{
		Kind: wapkg.MediaKindSticker, Data: webp, MimeType: "image/webp",
		Quote: w.quoteFor(ctx, chatJID, quotedID, ""),
		Sound: &wapkg.SoundStickerAudio{Data: opus, DurationMS: durationMS, Waveform: waveform},
	})
	if err != nil {
		return fmt.Errorf("wa adapter: sound sticker follow-up: %w", err)
	}
	return nil
}
