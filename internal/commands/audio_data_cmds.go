// audio_data_cmds.go — owner `setdata audio <welcome|leave> <URL>`, plus
// `getdata audio <list>` / `deldata audio <list> <url|all>` listing/removal
// (v1 helpers/Events/owner.js:1337-1340,1346-1389,1453-1471). v1 pushed the
// raw URL into Data.audio[list], or downloaded a quoted audio, uploaded it via
// TermaiCdn, and pushed the returned path. Go keeps the same append/list/delete
// semantics but bounds the payload and refuses private URLs.
package commands

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	aitools "github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// audioDataMaxBytes bounds one quoted audio download and its MP3 output. It is
// the shared stored-audio bound (the same number the welcome/leave list and the
// outbound audio path use).
const audioDataMaxBytes = media.MaxStoredAudioBytes

type audioDataRegistry struct {
	deps        *Deps
	validateURL func(context.Context, string) error
	convertMP3  func(context.Context, []byte) ([]byte, error)
	upload      func(context.Context, []byte) (uploadResult, error)
}

func newAudioDataRegistry(deps *Deps) *audioDataRegistry {
	return &audioDataRegistry{
		deps: deps,
		validateURL: func(ctx context.Context, raw string) error {
			_, err := aitools.ValidatePublicURL(ctx, raw, nil)
			return err
		},
		convertMP3: func(ctx context.Context, data []byte) ([]byte, error) {
			return ffmpeg.Convert(ctx, data, ffmpeg.FormatMP3)
		},
		upload: func(ctx context.Context, data []byte) (uploadResult, error) {
			return audioDataRhinAPIUpload(ctx, deps, data)
		},
	}
}

// RegisterAudioDataCommands registers the three owner audio-list routes. It
// is wired from RegisterAll; tests can call registerAudioData with offline
// seams.
func RegisterAudioDataCommands(reg *dispatch.Registry, deps *Deps) error {
	return registerAudioData(reg, newAudioDataRegistry(deps))
}

func registerAudioData(reg *dispatch.Registry, a *audioDataRegistry) error {
	specs := []dispatch.RouteSpec{
		{Name: "setdata", Category: "owner", OwnerOnly: true,
			Description: "Simpan audio sambutan atau perpisahan", Handler: a.setDataCmd()},
		{Name: "getdata", Category: "owner", OwnerOnly: true,
			Description: "Daftar audio sambutan dan perpisahan", Handler: a.getDataCmd()},
		{Name: "deldata", Category: "owner", OwnerOnly: true,
			Description: "Hapus audio sambutan atau perpisahan", Handler: a.delDataCmd()},
	}
	for _, spec := range specs {
		if err := reg.Register(spec); err != nil {
			return err
		}
	}
	return nil
}

func audioDataUsage(prefix string) string {
	return uiJoin(
		uiCard("Audio Sambutan dan Perpisahan",
			uiFact("Dari audio", "balas audionya dengan "+uiCommand(prefix+"setdata audio welcome")),
			uiFact("Dari tautan", uiCommand(prefix+"setdata audio welcome <tautan>"))),
		uiNote("Pakai leave untuk audio perpisahan."))
}

func (a *audioDataRegistry) setDataCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := requireOwner(cc); err != nil {
			return err
		}
		if a == nil || a.deps == nil || a.deps.DB == nil {
			return &dispatch.UsageError{Message: "tempat nyimpen audionya belum siap nih"}
		}
		args := cc.Envelope.Args
		if len(args) < 2 || !strings.EqualFold(args[0], "audio") {
			return &dispatch.UsageError{Message: audioDataUsage(menuPrefix(cc.Envelope.Prefix))}
		}
		list := strings.ToLower(args[1])
		if !store.ValidAudioList(list) {
			return &dispatch.UsageError{Message: audioDataUsage(menuPrefix(cc.Envelope.Prefix))}
		}

		audioURL := ""
		if len(args) > 2 {
			audioURL = strings.TrimSpace(strings.Join(args[2:], " "))
			if audioURL == "" {
				return &dispatch.UsageError{Message: audioDataUsage(menuPrefix(cc.Envelope.Prefix))}
			}
		} else {
			if !audioDataQuoted(cc.Envelope) || a.deps.DownloadMedia == nil {
				return &dispatch.UsageError{Message: audioDataUsage(menuPrefix(cc.Envelope.Prefix))}
			}
			data, mime, err := a.deps.DownloadMedia(ctx, cc.Envelope)
			if err != nil {
				cc.MarkMediaFailed()
				return fmt.Errorf("setdata audio download: %w", err)
			}
			if len(data) == 0 {
				cc.MarkMediaFailed()
				return fmt.Errorf("setdata audio: empty media")
			}
			if int64(len(data)) > audioDataMaxBytes {
				cc.MarkMediaFailed()
				return fmt.Errorf("setdata audio: %w", media.TooLarge(uint64(len(data)), audioDataMaxBytes))
			}
			if !strings.HasPrefix(strings.ToLower(mime), "audio/") && !audioDataIsMP3(data) {
				cc.MarkMediaFailed()
				return &dispatch.UsageError{Message: "reply-nya harus audio ya, mp3/opus"}
			}
			mp3, err := a.convertMP3(ctx, data)
			if err != nil {
				cc.MarkMediaFailed()
				return fmt.Errorf("setdata audio convert: %w", err)
			}
			if len(mp3) == 0 || !audioDataIsMP3(mp3) {
				cc.MarkMediaFailed()
				return fmt.Errorf("setdata audio: conversion did not produce MP3 bytes")
			}
			if int64(len(mp3)) > audioDataMaxBytes {
				cc.MarkMediaFailed()
				return fmt.Errorf("setdata audio: %w", media.TooLarge(uint64(len(mp3)), audioDataMaxBytes))
			}
			res, err := a.upload(ctx, mp3)
			if err != nil {
				var usage *dispatch.UsageError
				if errors.As(err, &usage) {
					return err
				}
				cc.MarkMediaFailed()
				return fmt.Errorf("setdata audio upload: %w", err)
			}
			if !durableUploadProvider(res.Provider) {
				cc.MarkMediaFailed()
				return errors.New("setdata audio upload: layanan upload tidak menjamin link permanen")
			}
			if !isHTTPSPublicURL(res.URL) {
				cc.MarkMediaFailed()
				return errors.New("setdata audio upload: layanan tidak mengembalikan URL HTTPS publik")
			}
			audioURL = res.URL
		}

		// Public-address/DNS check happens at the write boundary: a private or
		// credential-bearing URL can never become a stored notice URL. The
		// event-time fetch re-validates every hop.
		if err := a.validateURL(ctx, audioURL); err != nil {
			if len(args) == 2 {
				cc.MarkMediaFailed()
				return fmt.Errorf("setdata audio upload URL: %w", err)
			}
			return &dispatch.UsageError{Message: "link audionya ga valid ya, kasih link publik yang bener"}
		}
		if err := a.deps.DB.AppendAudioURL(ctx, list, audioURL); err != nil {
			switch {
			case errors.Is(err, store.ErrAudioListFull):
				return &dispatch.UsageError{Message: fmt.Sprintf("daftar audio %s udah penuh nih (maks %d ya)", list, store.MaxAudioListEntries)}
			case errors.Is(err, store.ErrAudioURLInvalid), errors.Is(err, store.ErrAudioListInvalid):
				return &dispatch.UsageError{Message: "link audionya ga valid ya, kasih link publik yang bener"}
			}
			return fmt.Errorf("setdata audio: %w", err)
		}
		// The append is durable: a failed receipt below must not replay this
		// frame into a duplicate entry.
		cc.MarkEffect()
		return a.deps.resultURLs(ctx, cc, "Audio Tersimpan", "audionya udah gua simpan di daftar "+audioListLabel(list)+" ya.", "Buka Audio", audioURL)
	}
}

// audioListArgs reads only the v1 audio subset. No generic store bucket is
// exposed: `getdata fquoted`, `deldata fquoted`, etc. stay unported.
func audioListArgs(cc *dispatch.CommandContext, usage string) (string, error) {
	args := cc.Envelope.Args
	if len(args) < 2 || !strings.EqualFold(args[0], "audio") {
		return "", &dispatch.UsageError{Message: usage}
	}
	list := strings.ToLower(args[1])
	if !store.ValidAudioList(list) {
		return "", &dispatch.UsageError{Message: usage}
	}
	return list, nil
}

func audioListBullets(urls []string) string {
	if len(urls) == 0 {
		return uiItem("Belum ada audio")
	}
	return uiFact("Jumlah audio", fmt.Sprint(len(urls)))
}

func audioListLabel(list string) string {
	if list == store.WelcomeAudioList {
		return "Sambutan"
	}
	return "Perpisahan"
}

func audioListCard(list string, urls []string) string {
	return uiCard("Daftar Audio "+audioListLabel(list), audioListBullets(urls))
}

func (a *audioDataRegistry) getDataCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := requireOwner(cc); err != nil {
			return err
		}
		if a == nil || a.deps == nil || a.deps.DB == nil {
			return &dispatch.UsageError{Message: "tempat nyimpen audionya belum siap nih"}
		}
		prefix := menuPrefix(cc.Envelope.Prefix)
		list, err := audioListArgs(cc, commandUsage("Lihat audio sambutan atau perpisahan.", prefix+"getdata audio welcome", prefix+"getdata audio leave"))
		if err != nil {
			return err
		}
		urls, err := a.deps.DB.ListAudioURLs(ctx, list)
		if err != nil {
			return fmt.Errorf("getdata audio: %w", err)
		}
		if len(urls) == 0 {
			return replyText(ctx, cc, audioListCard(list, urls))
		}
		return a.deps.resultURLs(ctx, cc, "Daftar Audio "+audioListLabel(list), uiFact("Hapus audio", uiCommand(prefix+"deldata audio "+list+" <nomor>")), "Buka Audio", urls...)
	}
}

func (a *audioDataRegistry) delDataCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := requireOwner(cc); err != nil {
			return err
		}
		if a == nil || a.deps == nil || a.deps.DB == nil {
			return &dispatch.UsageError{Message: "tempat nyimpen audionya belum siap nih"}
		}
		prefix := menuPrefix(cc.Envelope.Prefix)
		list, err := audioListArgs(cc, commandUsage("Hapus audio sambutan atau perpisahan.", prefix+"deldata audio welcome <nomor>", prefix+"deldata audio leave <nomor>"))
		if err != nil {
			return err
		}
		current, err := a.deps.DB.ListAudioURLs(ctx, list)
		if err != nil {
			return fmt.Errorf("deldata audio: %w", err)
		}
		args := cc.Envelope.Args
		if len(args) < 3 {
			return replyText(ctx, cc, uiJoin(
				uiCard("Hapus Audio "+audioListLabel(list),
					uiFact("Satu audio", uiCommand(fmt.Sprintf("%sdeldata audio %s <nomor>", prefix, list))),
					uiFact("Semua audio", uiCommand(fmt.Sprintf("%sdeldata audio %s all", prefix, list))),
					uiFact("Lihat nomor", uiCommand(fmt.Sprintf("%sgetdata audio %s", prefix, list)))),
				audioListCard(list, current)))
		}
		target := strings.TrimSpace(strings.Join(args[2:], " "))
		if target == "" {
			return &dispatch.UsageError{Message: "link audionya ga valid ya"}
		}
		var removed int64
		if strings.EqualFold(target, "all") {
			removed, err = a.deps.DB.ClearAudioList(ctx, list)
		} else {
			// The list shows numbered buttons instead of URLs, so a number is
			// the normal way to name one entry.
			if n, convErr := strconv.Atoi(target); convErr == nil {
				if n < 1 || n > len(current) {
					return &dispatch.UsageError{Message: fmt.Sprintf("audio nomor %d ga ada nih. cek nomornya di %s ya.", n, uiCommand(prefix+"getdata audio "+list))}
				}
				target = current[n-1]
			}
			if !store.ValidAudioListURL(target) {
				return &dispatch.UsageError{Message: "audionya ga kebaca nih. pakai nomor dari " + uiCommand(prefix+"getdata audio "+list) + " ya."}
			}
			removed, err = a.deps.DB.DeleteAudioURLs(ctx, list, target)
		}
		if err != nil {
			return fmt.Errorf("deldata audio: %w", err)
		}
		if removed == 0 && !strings.EqualFold(target, "all") {
			return replyText(ctx, cc, uiJoin(
				"audionya ga ada nih di daftar "+audioListLabel(list)+".",
				audioListCard(list, current)))
		}
		remaining, err := a.deps.DB.ListAudioURLs(ctx, list)
		if err != nil {
			return fmt.Errorf("deldata audio: %w", err)
		}
		if strings.EqualFold(target, "all") {
			return replyText(ctx, cc, "semua audio "+audioListLabel(list)+" udah gua hapus ya.")
		}
		return replyText(ctx, cc, uiJoin("audionya udah gua hapus ya.", audioListCard(list, remaining)))
	}
}

// audioDataQuoted accepts only a quoted audio/voice-note leaf. The command's
// own attached media is never captured (v1 `is.quoted?.audio`).
func audioDataQuoted(env ingest.Envelope) bool {
	if env.Quoted == nil {
		return false
	}
	kind := env.Quoted.Media.Kind
	if kind == ingest.MediaNone {
		kind = ingest.DetectMediaKind(env.Quoted.RawQuoted)
	}
	return kind == ingest.MediaAudio || kind == ingest.MediaVoiceNote
}

// audioDataIsMP3 is the narrow post-conversion check: ID3 or an MPEG frame
// sync. ffmpeg.Convert already verifies its own output signature.
func audioDataIsMP3(data []byte) bool {
	if len(data) >= 3 && string(data[:3]) == "ID3" {
		return true
	}
	return len(data) >= 2 && data[0] == 0xff && data[1]&0xe0 == 0xe0
}

// audioDataRhinAPIUpload is the shared setdata audio upload binding: one raw
// POST to RhinAPI tools.tourl; no legacy Termai CDN endpoint remains.
func audioDataRhinAPIUpload(ctx context.Context, deps *Deps, data []byte) (uploadResult, error) {
	return rhinAPIUpload(ctx, deps, data)
}

// durableUploadProvider whitelists only providers whose result is known to be
// durable: catbox (no expiry guarantee, but not temporary); tmpfiles is
// temporary and irengcloud/unknown providers are refused before persistence.
func durableUploadProvider(provider string) bool {
	return strings.TrimSpace(provider) == "catbox"
}
