// Package media defines the shared transport policy and local memory guards.
package media

import (
	"context"
	"fmt"
	"sync/atomic"
)

const (
	// Chat uses decimal units. Only streamed documents may use the full ceiling.
	MaxInlineBytes           = 100_000_000
	MaxInlineVideoBytes      = MaxInlineBytes
	MaxInlineImageAudioBytes = MaxInlineBytes
	MaxDocumentBytes         = 2_000_000_000
	MaxStatusVideoSeconds    = 90
	StickerSide              = 512
	MaxStickerSeconds        = 10
	MaxStickerStaticBytes    = 100 << 10
	MaxStickerAnimatedBytes  = 500 << 10

	// Local resource guards, not WhatsApp or provider limits. See docs/media-limits.md.
	MaxDownloadBytes        = 200_000_000
	StreamThresholdBytes    = 16 << 20
	MaxInlineImagePixels    = 32 << 20
	MaxDecodeBytes          = 16 << 20
	MaxConvertBytes         = 64 << 20
	MaxProviderStreamBytes  = 8 << 20
	MaxMediaToolBytes       = 16 << 20
	MaxAnimeBytes           = 8 << 20
	MaxVisionBytes          = 8 << 20
	MaxAITurnBytes          = 16 << 20
	MaxPDFBytes             = 15 << 20
	MaxMenuImageBytes       = 8 << 20
	MaxMenuVideoBytes       = 32 << 20
	MaxThumbnailBytes       = 64 << 10
	MaxThumbnailSourceBytes = 1 << 20
	MaxSearchBytes          = 16 << 20
	MaxTTSBytes             = 15 << 20
	MaxGTTSPartBytes        = 4 << 20
	MaxGTTSTotalBytes       = 16 << 20
	MaxMultipartBytes       = 16 << 20
	MaxStoredAudioBytes     = 16 << 20
	MaxPackStickerBytes     = 1 << 20
	MaxPackSoundBytes       = 2 << 20
	MaxPackZIPBytes         = 128 << 20
	MaxStatusCacheBytes     = 16 << 20
	MaxStatusTextBytes      = 16 << 10
	MaxRelayProtoBytes      = 1 << 20
)

// SizeError carries safe numbers across wrappers, not provider response text.
type SizeError struct {
	Size    uint64
	Cap     int64
	Minimum bool
}

func (e *SizeError) Error() string {
	if e.Minimum {
		return fmt.Sprintf("media: at least %d bytes > %d cap", e.Size, e.Cap)
	}
	return fmt.Sprintf("wa adapter: media too large (%d bytes > %d cap)", e.Size, e.Cap)
}

func TooLarge(size uint64, limit int64) error { return &SizeError{Size: size, Cap: limit} }

// AtLeast is used when a bounded read stops at limit+1 without knowing the total.
func AtLeast(size uint64, limit int64) error {
	return &SizeError{Size: size, Cap: limit, Minimum: true}
}

func SizeHint(size uint64, limit int64) string {
	return (&SizeError{Size: size, Cap: limit}).Hint()
}

func (e *SizeError) Hint() string {
	qualifier := ""
	if e.Minimum {
		qualifier = "setidaknya "
	}
	return fmt.Sprintf("file kebesaran: %s%d byte (batas %s).", qualifier, e.Size, LimitLabel(e.Cap))
}

func LimitLabel(n int64) string {
	for _, unit := range []struct {
		size int64
		name string
	}{{1_000_000_000, "GB"}, {1_000_000, "MB"}, {1 << 20, "MiB"}, {1 << 10, "KiB"}} {
		if n > 0 && n%unit.size == 0 {
			return fmt.Sprintf("%d %s / %d byte", n/unit.size, unit.name, n)
		}
	}
	return fmt.Sprintf("%d byte", n)
}

// Share one slot with the downloader, including nested AI commands.
var downloadRAM = make(chan struct{}, 1)

type payloadKey struct{}

// AcquirePayload scopes ownership to synchronous work, not to the lifetime of
// a detached context which might outlive the command.
func AcquirePayload(ctx context.Context) (context.Context, func(), error) {
	release, err := AcquireDownloadRAM(ctx)
	if err != nil {
		return ctx, nil, err
	}
	if ownsPayload(ctx) {
		return ctx, release, nil
	}
	var active atomic.Bool
	active.Store(true)
	return context.WithValue(ctx, payloadKey{}, &active), func() {
		if active.Swap(false) {
			release()
		}
	}, nil
}

func ownsPayload(ctx context.Context) bool {
	active, ok := ctx.Value(payloadKey{}).(*atomic.Bool)
	return ok && active.Load()
}

// AcquireDownloadRAM holds the bounded download payload phase until release.
func AcquireDownloadRAM(ctx context.Context) (release func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ownsPayload(ctx) {
		return func() {}, nil
	}
	select {
	case downloadRAM <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-downloadRAM
			return nil, err
		}
		return func() { <-downloadRAM }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
