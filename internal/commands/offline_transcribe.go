// offline_transcribe.go — the offline DM branch's audio step
// (v1 helpers/interactive.js:1217-1222). It reuses the .transcribe provider
// contract (v1 services/media/transcribe.js:35-67) instead of adding a second
// client or a local speech model.
package commands

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// v1 services/media/transcribe.js:6-12 picks one of four random failure lines;
// keep the deterministic first one so the user sees one stable hint.
const offlineTranscribeFailure = "eh gua belum bisa denger vn-nya nih, kayaknya kuping bot gua lagi error. coba ulang bentar lagi atau ketik aja intinya."

// v1 only caps the request time (30s). This metadata cap rejects obviously
// corrupt/spoofed long notes before a download or provider call.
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
	if len(data) > media.MaxMediaToolBytes {
		return "", &dispatch.UsageError{Message: media.SizeHint(uint64(len(data)), media.MaxMediaToolBytes)}
	}
	if len(data) == 0 || validateAudioInput(data) != nil {
		return "", usage
	}
	base, key, ok := m.u.xterm()
	if !ok {
		return "", usage
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	body, err := m.postRaw(ctx, base+"/api/audioProcessing/transcribe?key="+url.QueryEscape(key), data, maxMediaToolJSON)
	if err != nil {
		return "", fmt.Errorf("offline transcribe provider: %w", err)
	}
	text, err := parseTranscribe(body)
	if err != nil {
		return "", fmt.Errorf("offline transcribe response: %w", err)
	}
	text = strings.TrimSpace(m.redactKey(text))
	if _, ok := boundReply(text); !ok {
		return "", fmt.Errorf("offline transcribe: transcript too long (%d bytes)", len(text))
	}
	return text, nil
}
