package pack

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"os"

	"github.com/disintegration/imaging"
	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
)

// ErrPackEmpty reports an empty chat scope.
var ErrPackEmpty = errors.New("pack: no stickers captured yet")

// ErrPackNotFound reports a pack number past the end of the scope.
var ErrPackNotFound = errors.New("pack: pack number not found")

// Bundle is one built pack: a real ZIP on disk plus the small cover/tray images
// and the proto-visible sticker list. Sticker bytes are streamed into the ZIP
// one at a time, so building a 60-sticker pack never holds the whole set in
// memory. A transport streams the same bytes back out via StickerBytes.
type Bundle struct {
	Scope         string // hashed chat scope this pack belongs to (no PII)
	PackNumber    int
	StickerPackID string
	Name          string
	Publisher     string

	ZipPath    string
	FileLength uint64
	FileSHA256 []byte

	TrayFileName   string
	TrayIcon       []byte // PNG, a separate ZIP entry from every sticker
	CoverThumbnail []byte // JPEG, the downloadable thumbnail upload

	Stickers      []StickerRef
	AnimatedCount int

	store   *Store            // backs StickerBytes for transports that stream stickers
	backing map[string]string // hash -> actual scope, restricts StickerBytes to members
}

// Remove deletes the temporary ZIP backing the bundle.
func (b *Bundle) Remove() {
	if b != nil && b.ZipPath != "" {
		_ = os.Remove(b.ZipPath)
	}
}

// StickerBytes reads one of this bundle's stickers by hash. It lets a transport
// stream stickers one at a time without touching the store directly; a bundle
// built by a nil store (test literal) has no backing and returns an error. Only
// a hash that is actually a member of this bundle is readable, and it is read
// from the scope that backs that member (legacy or this chat), never from a
// caller-chosen one.
func (b *Bundle) StickerBytes(ctx context.Context, hash string) ([]byte, error) {
	if b == nil || b.store == nil {
		return nil, errors.New("pack: bundle has no backing store")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	scope, ok := b.backing[hash]
	if !ok {
		return nil, errors.New("pack: sticker is not part of this bundle")
	}
	return b.store.readBlob(scope, hash)
}

// BuildBundle assembles chat chatID's pack packNumber. Legacy pages (when opted
// in) come from the shared immutable collection with their source identity;
// private pages come only from stickers captured in chatID. Bundle.Scope stays
// the destination chat so the transport guard still applies, while each sticker
// is read from the scope that actually backs it.
func (s *Store) BuildBundle(ctx context.Context, chatID string, packNumber int) (*Bundle, error) {
	scope := scopeKey(chatID)
	refs, err := s.packRefs(ctx, chatID, packNumber)
	if err != nil {
		return nil, err
	}
	meta, err := s.Meta(ctx)
	if err != nil {
		return nil, err
	}

	name, publisher, packID := meta.Name, meta.Publisher, ""
	if refs[0].scope == legacyDir {
		legacy, lerr := s.loadLegacy(ctx)
		if lerr != nil {
			return nil, lerr
		}
		if legacy == nil {
			return nil, errors.New("pack: legacy manifest vanished")
		}
		name, publisher = legacy.name(meta), legacy.publisher(meta)
		packID = legacy.stickerPackID(packNumber)
	} else {
		packID = "rhinzu-" + refs[0].Hash[:8] + "-" + fmt.Sprint(packNumber)
	}

	tmp, err := os.CreateTemp(s.dir, "pack-*.zip")
	if err != nil {
		return nil, fmt.Errorf("pack: create bundle: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}

	hasher := sha256.New()
	counter := &countingWriter{w: io.MultiWriter(tmp, hasher)}
	zw := zip.NewWriter(counter)

	bundle := &Bundle{
		Scope:         scope,
		PackNumber:    packNumber,
		StickerPackID: packID,
		Name:          name,
		Publisher:     publisher,
		ZipPath:       tmpName,
		Stickers:      refs,
		store:         s,
		backing:       make(map[string]string, len(refs)),
	}

	var cover []byte
	coverAnimated := false
	for i := range bundle.Stickers {
		if err := ctx.Err(); err != nil {
			cleanup()
			return nil, err
		}
		ref := &bundle.Stickers[i]
		refScope := ref.scope
		if refScope == "" {
			refScope = scope
		}
		raw, err := s.readBlob(refScope, ref.Hash)
		if err != nil {
			cleanup()
			return nil, fmt.Errorf("pack: read sticker %s: %w", ref.Hash, err)
		}
		// The byte-level send contract is checked here, not at storage: the
		// store also holds v1 legacy imports and reads them unchanged.
		animated := isAnimatedWebP(raw)
		if err := validateOutboundSticker(raw, animated); err != nil {
			cleanup()
			return nil, fmt.Errorf("pack: sticker %d/%d: %w", i+1, len(bundle.Stickers), err)
		}
		if err := writeZipEntry(zw, ref.FileName, raw); err != nil {
			cleanup()
			return nil, err
		}
		bundle.backing[ref.Hash] = refScope
		ref.Animated = ref.Animated || animated
		if ref.Animated {
			bundle.AnimatedCount++
		}
		// Cover source: the first still sticker, else the first sticker.
		if i == 0 || (coverAnimated && !ref.Animated) {
			cover, coverAnimated = raw, ref.Animated
		}
	}

	coverImg, err := decodeCover(cover)
	if err != nil {
		cleanup()
		return nil, err
	}
	square := imaging.Fill(coverImg, CoverSide, CoverSide, imaging.Center, imaging.Lanczos)
	if bundle.CoverThumbnail, err = encodeJPEG(square); err != nil {
		cleanup()
		return nil, err
	}
	if bundle.TrayIcon, err = encodePNG(square); err != nil {
		cleanup()
		return nil, err
	}
	bundle.TrayFileName = trayFileName(bundle.Stickers, refs[0].Hash)

	if err := writeZipEntry(zw, bundle.TrayFileName, bundle.TrayIcon); err != nil {
		cleanup()
		return nil, err
	}
	if err := zw.Close(); err != nil {
		cleanup()
		return nil, fmt.Errorf("pack: close zip: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return nil, fmt.Errorf("pack: close bundle: %w", err)
	}
	bundle.FileLength = counter.n
	bundle.FileSHA256 = hasher.Sum(nil)
	return bundle, nil
}

// writeZipEntry adds one stored (uncompressed) entry. CreateRaw with a fully
// populated header keeps the data-descriptor flag clear so the local header
// carries the real CRC and sizes, matching the v1 zapo-js writer; some native
// pack readers trust the local header over the central directory. Header
// timestamps stay zero so identical content yields identical archive bytes.
func writeZipEntry(zw *zip.Writer, name string, data []byte) error {
	size := uint64(len(data))
	hdr := &zip.FileHeader{
		Name:               name,
		Method:             zip.Store,
		CRC32:              crc32.ChecksumIEEE(data),
		CompressedSize64:   size,
		UncompressedSize64: size,
		ReaderVersion:      20,
		CreatorVersion:     20,
	}
	w, err := zw.CreateRaw(hdr)
	if err != nil {
		return fmt.Errorf("pack: zip header %s: %w", name, err)
	}
	if _, err := w.Write(data); err != nil {
		return fmt.Errorf("pack: zip write %s: %w", name, err)
	}
	return nil
}

// trayFileName derives a tray entry name that can never collide with a sticker
// entry (`<sha256>.webp`).
func trayFileName(stickers []StickerRef, firstHash string) string {
	base := "tray-" + firstHash[:8] + ".png"
	for _, s := range stickers {
		if s.FileName == base {
			return "tray-" + firstHash[:8] + "-icon.png"
		}
	}
	return base
}

// decodeCover decodes the cover sticker under a strict byte and dimension
// bound (never trusts a size from the container header).
func decodeCover(raw []byte) (image.Image, error) {
	img, _, err := mediaimage.DecodeBounded(bytes.NewReader(raw), int64(len(raw)), MaxStickerDimension)
	if err != nil {
		return nil, fmt.Errorf("pack: decode cover: %w", err)
	}
	return img, nil
}

func encodeJPEG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		return nil, fmt.Errorf("pack: encode cover jpeg: %w", err)
	}
	return buf.Bytes(), nil
}

func encodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("pack: encode tray png: %w", err)
	}
	return buf.Bytes(), nil
}

// countingWriter tracks the byte count as bytes stream through.
type countingWriter struct {
	w io.Writer
	n uint64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += uint64(n)
	return n, err
}
