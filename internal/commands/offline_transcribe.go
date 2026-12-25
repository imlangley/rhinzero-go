// offline_transcribe.go — the offline DM branch's audio step
// (v1 helpers/interactive.js:1217-1222). It uses the same provider as
// .transcribe.
package commands

import (
	"context"
	"errors"
	"fmt"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// v1 services/media/transcribe.js:6-12 picks one of four random failure lines;
// keep the deterministic first one so the user sees one stable hint.
const offlineTranscribeFailure = "eh gua belum bisa denger vn-nya nih, kayaknya kuping bot gua lagi error. coba ulang bentar lagi atau ketik aja intinya."

// This metadata cap rejects obviously corrupt/spoofed long notes before a
// download or provider call.
// shortcut: duration is read from the WhatsWire header, not decoded audio;
// upgrade if the provider starts accepting longer recordings.
const maxOfflineTranscribeSeconds = 2 * 60 * 60

// TranscribeOfflineAudio validates one already-downloaded voice note and
// returns its transcript. Bad input and an unconfigured provider are usage
// errors; provider/network/parse failures keep their cause for the caller,
// which owns the media-failure marking and refund.
func TranscribeOfflineAudio(ctx context.Context, deps *Deps, env ingest.Envelope, data []byte) (string, error) {
	return transcribeOfflineAudio(ctx, newMediaToolsRegistry(deps), env, data)
}

func transcribeOfflineAudio(ctx context.Context, m *mediaToolsRegistry, env ingest.Envelope, data []byte) (string, error) {
	usage := &dispatch.UsageError{Message: offlineTranscribeFailure}
	if m == nil || m.deps == nil {
		return "", usage
	}
	if env.Media.Seconds > maxOfflineTranscribeSeconds {
		return "", usage
	}
	// The one input cap every audio path shares, not the 100 MB media cap.
	if len(data) > rhinAPIAudioMaxInput {
		return "", &dispatch.UsageError{Message: media.SizeHint(uint64(len(data)), rhinAPIAudioMaxInput)}
	}
	if len(data) == 0 || validateAudioInput(data) != nil {
		return "", usage
	}
	if m.deps.STT == nil {
		return "", usage
	}
	// Once the call below starts, a same-message redelivery must not replay it.
	dispatch.MarkNoRetry(ctx)
	text, err := m.deps.STT.Transcribe(ctx, data)
	if err != nil {
		return "", providerFailureNote(fmt.Errorf("offline transcribe service: %w", err))
	}
	if text == "" {
		return "", &dispatch.FailureNote{
			Note:        offlineTranscribeFailure,
			Err:         fmt.Errorf("offline transcribe response: %w", errors.New("provider tidak mengembalikan transkrip")),
			ExplainNoop: true,
		}
	}
	if _, ok := boundReply(text); !ok {
		return "", providerFailureNote(fmt.Errorf("offline transcribe: transcript too long (%d bytes)", len(text)))
	}
	return text, nil
}
