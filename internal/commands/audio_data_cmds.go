// audio_data_cmds.go — owner `.setdata audio <welcome|leave> <URL>`, plus
// `.getdata audio <list>` / `.deldata audio <list> <url|all>` listing/removal
// (v1 helpers/Events/owner.js:1337-1340,1346-1389,1453-1471). v1 pushed the
// raw URL into Data.audio[list], or downloaded a quoted audio, uploaded it via
// TermaiCdn, and pushed the returned path. Go keeps the same append/list/delete
// semantics but bounds the payload and refuses private URLs.
package commands

import (
	"context"
	"errors"
	"fmt"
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
			Description: "Tambah audio welcome/leave (owner)", Handler: a.setDataCmd()},
		{Name: "getdata", Category: "owner", OwnerOnly: true,
			Description: "Lihat daftar audio welcome/leave (owner)", Handler: a.getDataCmd()},
		{Name: "deldata", Category: "owner", OwnerOnly: true,
			Description: "Hapus audio dari daftar welcome/leave (owner)", Handler: a.delDataCmd()},
	}
	for _, spec := range specs {
		if err := reg.Register(spec); err != nil {
			return err
		}
	}
	return nil
}

const audioDataUsage = "*Set Audio*\n\n" +
	"Cara 1: Reply audio + .setdata audio <welcome|leave>\n" +
	"Cara 2: .setdata audio <welcome|leave> <url>"

func (a *audioDataRegistry) setDataCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := requireOwner(cc); err != nil {
			return err
		}
		if a == nil || a.deps == nil || a.deps.DB == nil {
			return &dispatch.UsageError{Message: "Penyimpanan audio belum siap."}
		}
		args := cc.Envelope.Args
		if len(args) < 2 || !strings.EqualFold(args[0], "audio") {
			return &dispatch.UsageError{Message: audioDataUsage}
		}
		list := strings.ToLower(args[1])
		if !store.ValidAudioList(list) {
			return &dispatch.UsageError{Message: audioDataUsage + "\n\nList: welcome, leave"}
		}

		audioURL := ""
		if len(args) > 2 {
			audioURL = strings.TrimSpace(strings.Join(args[2:], " "))
			if audioURL == "" {
				return &dispatch.UsageError{Message: audioDataUsage}
			}
		} else {
			if !audioDataQuoted(cc.Envelope) || a.deps.DownloadMedia == nil {
				return &dispatch.UsageError{Message: audioDataUsage}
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
				return &dispatch.UsageError{Message: "Reply harus audio (mp3/opus)."}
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
				return fmt.Errorf("setdata audio upload: provider %s tidak menjamin link permanen", uploadProviderLabel(res.Provider))
			}
			if !isHTTPSPublicURL(res.URL) {
				cc.MarkMediaFailed()
				return errors.New("setdata audio upload: hasil provider bukan URL HTTPS publik")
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
			return &dispatch.UsageError{Message: "URL audio tidak valid / bukan alamat publik."}
		}
		if err := a.deps.DB.AppendAudioURL(ctx, list, audioURL); err != nil {
			switch {
			case errors.Is(err, store.ErrAudioListFull):
				return &dispatch.UsageError{Message: fmt.Sprintf("List audio %s sudah penuh (%d).", list, store.MaxAudioListEntries)}
			case errors.Is(err, store.ErrAudioURLInvalid), errors.Is(err, store.ErrAudioListInvalid):
				return &dispatch.UsageError{Message: "URL audio tidak valid / bukan alamat publik."}
			}
			return fmt.Errorf("setdata audio: %w", err)
		}
		// The append is durable: a failed receipt below must not replay this
		// frame into a duplicate entry.
		cc.MarkEffect()
		env := cc.Envelope
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
			fmt.Sprintf("audio udah disimpen ke %s\n\naudio: %s", list, audioURL))
	}
}

// audioListArgs reads only the v1 audio subset. No generic store bucket is
// exposed: `.getdata fquoted`, `.deldata fquoted`, etc. stay unported.
func audioListArgs(cc *dispatch.CommandContext, usage string) (string, error) {
	args := cc.Envelope.Args
	if len(args) < 2 || !strings.EqualFold(args[0], "audio") {
		return "", &dispatch.UsageError{Message: usage}
	}
	list := strings.ToLower(args[1])
	if !store.ValidAudioList(list) {
		return "", &dispatch.UsageError{Message: usage + "\n\nList: welcome, leave"}
	}
	return list, nil
}

func audioListBullets(urls []string) string {
	if len(urls) == 0 {
		return "- (kosong)"
	}
	return "- " + strings.Join(urls, "\n- ")
}

func (a *audioDataRegistry) getDataCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := requireOwner(cc); err != nil {
			return err
		}
		if a == nil || a.deps == nil || a.deps.DB == nil {
			return &dispatch.UsageError{Message: "Penyimpanan audio belum siap."}
		}
		list, err := audioListArgs(cc, "`LIST YANG TERSEDIA`:\n\n- audio\n\n> Contoh: .getdata audio welcome")
		if err != nil {
			return err
		}
		urls, err := a.deps.DB.ListAudioURLs(ctx, list)
		if err != nil {
			return fmt.Errorf("getdata audio: %w", err)
		}
		return replyText(ctx, cc, fmt.Sprintf(
			"`LIST AUDIO`:\n\n%s\n\n> `Untuk menghapus audio dalam daftar`:\n .deldata audio %s <url>",
			audioListBullets(urls), list))
	}
}

func (a *audioDataRegistry) delDataCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := requireOwner(cc); err != nil {
			return err
		}
		if a == nil || a.deps == nil || a.deps.DB == nil {
			return &dispatch.UsageError{Message: "Penyimpanan audio belum siap."}
		}
		list, err := audioListArgs(cc, "`LIST YANG TERSEDIA`:\n\n- audio\n\n> Contoh: .deldata audio welcome <url|all>")
		if err != nil {
			return err
		}
		current, err := a.deps.DB.ListAudioURLs(ctx, list)
		if err != nil {
			return fmt.Errorf("deldata audio: %w", err)
		}
		args := cc.Envelope.Args
		if len(args) < 3 {
			return replyText(ctx, cc, fmt.Sprintf(
				"- *Untuk menghapus list audio:*\n - _.deldata audio %s <url>_\n\n"+
					"- *Untuk menghapus semua list audio dalam data %s*:\n - _.deldata audio %s all_\n\n"+
					"`LIST AUDIO YANG TERSEDIA`:\n%s", list, list, list, audioListBullets(current)))
		}
		target := strings.TrimSpace(strings.Join(args[2:], " "))
		if target == "" {
			return &dispatch.UsageError{Message: "URL audio tidak valid."}
		}
		var removed int64
		if strings.EqualFold(target, "all") {
			removed, err = a.deps.DB.ClearAudioList(ctx, list)
		} else {
			if !store.ValidAudioListURL(target) {
				return &dispatch.UsageError{Message: "URL audio tidak valid."}
			}
			removed, err = a.deps.DB.DeleteAudioURLs(ctx, list, target)
		}
		if err != nil {
			return fmt.Errorf("deldata audio: %w", err)
		}
		if removed == 0 && !strings.EqualFold(target, "all") {
			return replyText(ctx, cc, fmt.Sprintf(
				"*Audio _%s_ tidak tersedia dalam data %s*!\n\n`LIST AUDIO YANG TERSEDIA`:\n%s",
				target, list, audioListBullets(current)))
		}
		remaining, err := a.deps.DB.ListAudioURLs(ctx, list)
		if err != nil {
			return fmt.Errorf("deldata audio: %w", err)
		}
		if strings.EqualFold(target, "all") {
			return replyText(ctx, cc, fmt.Sprintf("*berhasil menghapus data %s*\n\n`LIST AUDIO YANG TERSISA`:\n%s",
				list, audioListBullets(remaining)))
		}
		return replyText(ctx, cc, fmt.Sprintf("*berhasil menghapus %s dari dalam data audio > %s*\n\n`LIST AUDIO YANG TERSISA`:\n%s",
			target, list, audioListBullets(remaining)))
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

// audioDataRhinAPIUpload is the shared .setdata audio upload binding: one raw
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
