// welcome_audio.go — v1's optional extra audio send after a join/leave notice
// (helpers/stubTypeMsg.js:125-129,209-213). The URL list is owner-managed by
// `.setdata audio` and persisted in the app-data DB. Fetch is SSRF-safe and
// bounded, and the typed WA audio leaf is prepared by the shared sender.
package app

import (
	"context"
	crand "crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"time"

	aitools "github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/store"
	wapkg "github.com/imlangley/rhinzero-go/internal/wa"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

// noticeAudioMIME is the fixed MIME v1 uses for this extra send. The shared
// sender re-sniffs the bytes and refuses a mismatch.
const noticeAudioMIME = "audio/mpeg"

// nativeFetchTimeout bounds one SafeFetch call on the native notice-audio and
// profile-photo paths so a stalled CDN cannot pin an ordinary scheduler worker.
// It is a variable so focused tests can shorten the budget without waiting 15s.
var nativeFetchTimeout = 15 * time.Second

// noticeAudioFetch is the SSRF-safe bounded GET seam; tests replace it.
var noticeAudioFetch = func(ctx context.Context, rawURL string, maxBytes int) ([]byte, error) {
	data, _, err := aitools.SafeFetch(ctx, nil, rawURL, maxBytes)
	return data, err
}

// appendNoticeAudio runs only after the primary notice send succeeded. Every
// failure is logged and ignored: v1's audio send is fire-and-forget and never
// claims that the append or the playback succeeded.
func (w *welcomer) appendNoticeAudio(ctx context.Context, to types.JID, isLeave bool) {
	if w == nil || w.db == nil {
		return
	}
	if err := ctx.Err(); err != nil {
		w.logger.Warn("group_notice_audio_canceled", "err", err.Error())
		return
	}
	list := store.WelcomeAudioList
	if isLeave {
		list = store.LeaveAudioList
	}
	urls, err := w.db.ListAudioURLs(ctx, list)
	if err != nil {
		w.logger.Warn("group_notice_audio_list_failed", "list", list, "err", err.Error())
		return
	}
	if len(urls) == 0 {
		return
	}
	raw := w.pickNoticeAudioURL(urls)
	if raw == "" {
		w.logger.Info("group_notice_audio_pick_failed", "list", list)
		return
	}
	data, err := w.fetchNoticeAudio(ctx, raw)
	if err != nil {
		w.logger.Warn("group_notice_audio_fetch_failed", "list", list, "err", err.Error())
		return
	}
	msg, err := w.prepareNoticeAudio(ctx, data)
	if err != nil {
		w.logger.Warn("group_notice_audio_prepare_failed", "list", list, "err", err.Error())
		return
	}
	if msg.GetAudioMessage() == nil {
		w.logger.Warn("group_notice_audio_missing_leaf", "list", list)
		return
	}
	if err := w.sendProto(ctx, to, msg); err != nil {
		w.logger.Warn("group_notice_audio_send_failed", "list", list, "err", err.Error())
	}
}

func (w *welcomer) pickNoticeAudioURL(urls []string) string {
	if w.audioPickFn != nil {
		return w.audioPickFn(urls)
	}
	n, err := crand.Int(crand.Reader, big.NewInt(int64(len(urls))))
	if err != nil {
		return ""
	}
	return urls[n.Int64()]
}

func (w *welcomer) fetchNoticeAudio(ctx context.Context, rawURL string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fetchCtx, cancel := context.WithTimeout(ctx, nativeFetchTimeout)
	defer cancel()
	var data []byte
	var err error
	if w.audioFetchFn != nil {
		data, err = w.audioFetchFn(fetchCtx, rawURL)
	} else {
		data, err = noticeAudioFetch(fetchCtx, rawURL, mediaAudioVideoCap)
	}
	if err != nil {
		return nil, fmt.Errorf("group notice audio fetch: %w", aitools.SanitizeURLError(err))
	}
	if len(data) == 0 {
		return nil, errors.New("group notice audio: empty payload")
	}
	if int64(len(data)) > mediaAudioVideoCap {
		return nil, fmt.Errorf("group notice audio: %d bytes exceeds the %d byte cap", len(data), mediaAudioVideoCap)
	}
	return data, nil
}

func (w *welcomer) prepareNoticeAudio(ctx context.Context, data []byte) (*waE2E.Message, error) {
	if w.prepareFn != nil {
		return w.prepareFn(ctx, data, noticeAudioMIME, "")
	}
	if w.sender == nil {
		return nil, errors.New("group notice audio: no sender")
	}
	return w.sender.PrepareMedia(ctx, wapkg.MediaSpec{
		Kind: wapkg.MediaKindAudio, Data: data, MimeType: noticeAudioMIME,
	})
}
