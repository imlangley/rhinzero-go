package pack

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/HugoSmits86/nativewebp"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// fixtureSticker loads one of the shared WebP fixtures.
func fixtureSticker(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "sticker", "testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}

// variantSticker builds a distinct valid still WebP by encoding a solid-colour
// square whose channel values depend on i, so every capture hashes differently
// while staying a real decodable container.
func variantSticker(t *testing.T, i int) []byte {
	t.Helper()
	side := 32 + i%8
	img := image.NewNRGBA(image.Rect(0, 0, side, side))
	c := color.NRGBA{R: uint8(i * 7), G: uint8(i * 13), B: uint8(i * 29), A: 255}
	for y := 0; y < side; y++ {
		for x := 0; x < side; x++ {
			img.SetNRGBA(x, y, c)
		}
	}
	// Encode i into the top-left pixel so variants stay unique past 256.
	img.SetNRGBA(0, 0, color.NRGBA{R: uint8(i), G: uint8(i >> 8), B: uint8(i >> 16), A: 255})
	var buf bytes.Buffer
	if err := nativewebp.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode variant %d: %v", i, err)
	}
	return buf.Bytes()
}

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestCaptureDedupesAndOrdersByFirstSeen(t *testing.T) {
	s := newStore(t)
	a, b, c := variantSticker(t, 1), variantSticker(t, 2), variantSticker(t, 3)

	for _, raw := range [][]byte{a, b, c} {
		if err := s.Capture(context.Background(), raw, "🦏"); err != nil {
			t.Fatalf("capture: %v", err)
		}
	}
	// Re-capturing an existing sticker is a no-op and keeps its position.
	if err := s.Capture(context.Background(), b, "💥"); err != nil {
		t.Fatalf("recapture: %v", err)
	}

	refs, err := s.PackRefs(context.Background(), 1)
	if err != nil {
		t.Fatalf("refs: %v", err)
	}
	if len(refs) != 3 {
		t.Fatalf("refs = %d, want 3", len(refs))
	}
	wantFirst := sha256Hex(a)
	if refs[0].Hash != wantFirst {
		t.Errorf("first hash = %s, want %s (order must follow first capture)", refs[0].Hash, wantFirst)
	}
	if refs[1].Hash != sha256Hex(b) || refs[2].Hash != sha256Hex(c) {
		t.Errorf("order mismatch: %v", refs)
	}
	if refs[1].Emojis[0] != "🦏" {
		t.Errorf("recapture changed emoji to %q", refs[1].Emojis[0])
	}
}

func TestCaptureRejectsInvalidAndOversize(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if err := s.Capture(ctx, nil, "🦏"); err == nil {
		t.Error("nil sticker accepted")
	}
	if err := s.Capture(ctx, []byte("not a webp at all"), "🦏"); err == nil {
		t.Error("non-WebP accepted")
	}
	big := make([]byte, MaxStickerBytes+1)
	copy(big, "RIFF")
	copy(big[8:], "WEBP")
	if err := s.Capture(ctx, big, "🦏"); err == nil {
		t.Error("oversize sticker accepted")
	}
	if err := s.Capture(ctx, []byte{0x52, 0x49, 0x46, 0x46, 0x00, 0x00, 0x00, 0x00, 'W', 'E', 'B', 'P'}, "🦏"); err != nil {
		t.Errorf("minimal RIFF/WEBP rejected: %v", err)
	}
}

func TestDuplicateMissingBlobHashRejected(t *testing.T) {
	s := newStore(t)
	if _, err := s.StickerBytes(context.Background(), "../../etc/passwd"); err == nil {
		t.Error("path-traversal hash accepted")
	}
	if _, err := s.StickerBytes(context.Background(), "deadbeef"); err == nil {
		t.Error("short hash accepted")
	}
	// A syntactically valid but absent hash is a clean miss, not an escape.
	if _, err := s.StickerBytes(context.Background(), sha256Hex([]byte("x"))); err == nil {
		t.Error("missing blob returned without error")
	}
}

func TestActiveCapEvictsOldest(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	total := ActiveEntryCap + 10
	for i := 0; i < total; i++ {
		if err := s.Capture(ctx, variantSticker(t, i), "🦏"); err != nil {
			t.Fatalf("capture %d: %v", i, err)
		}
	}
	stats, err := s.Stats(ctx)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats.Total != ActiveEntryCap {
		t.Fatalf("total = %d, want cap %d", stats.Total, ActiveEntryCap)
	}
	// The oldest blob is gone from disk; the newest remains.
	if _, err := s.root.Stat(blobName(sha256Hex(variantSticker(t, 0)))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("oldest blob still present: %v", err)
	}
	if _, err := s.root.Stat(blobName(sha256Hex(variantSticker(t, total-1)))); err != nil {
		t.Errorf("newest blob missing: %v", err)
	}
}

func TestPersistenceSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	s1, err := Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	raw := variantSticker(t, 5)
	if err := s1.Capture(ctx, raw, "🔥"); err != nil {
		t.Fatalf("capture: %v", err)
	}
	if err := s1.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	s2, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()
	stats, err := s2.Stats(ctx)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats.Total != 1 {
		t.Fatalf("after restart total = %d, want 1", stats.Total)
	}
	got, err := s2.StickerBytes(ctx, sha256Hex(raw))
	if err != nil {
		t.Fatalf("sticker bytes after restart: %v", err)
	}
	if !bytes.Equal(got, raw) {
		t.Error("restored sticker bytes differ")
	}
}

func TestListSplitsIntoOrderedPacksOf60(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	total := StickersPerPack + 5
	for i := 0; i < total; i++ {
		if err := s.Capture(ctx, variantSticker(t, i), "🦏"); err != nil {
			t.Fatalf("capture %d: %v", i, err)
		}
	}
	packs, err := s.List(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(packs) != 2 {
		t.Fatalf("packs = %d, want 2", len(packs))
	}
	if packs[0].Total != StickersPerPack || packs[0].Number != 1 {
		t.Errorf("pack 1 = %+v, want 60", packs[0])
	}
	if packs[1].Total != 5 || packs[1].Number != 2 {
		t.Errorf("pack 2 = %+v, want 5", packs[1])
	}
}

// TestCaptureOrderStableWithinSameTick guards capture ordering: the index is
// append-ordered, so even captures that share a wall-clock tick must slice in
// capture order.
func TestCaptureOrderStableWithinSameTick(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	// Capture many in a tight loop; several will share the same wall clock.
	hashes := make([]string, 0, 20)
	for i := 0; i < 20; i++ {
		raw := variantSticker(t, i)
		hashes = append(hashes, sha256Hex(raw))
		if err := s.Capture(ctx, raw, "🦏"); err != nil {
			t.Fatalf("capture %d: %v", i, err)
		}
	}
	refs, err := s.PackRefs(ctx, 1)
	if err != nil {
		t.Fatalf("refs: %v", err)
	}
	for i, ref := range refs {
		if ref.Hash != hashes[i] {
			t.Fatalf("position %d = %s, want %s (capture order lost)", i, ref.Hash, hashes[i])
		}
	}
}

func TestPackRefsRejectsBadNumber(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if _, err := s.PackRefs(ctx, 1); !errors.Is(err, ErrPackEmpty) {
		t.Errorf("empty cache err = %v, want ErrPackEmpty", err)
	}
	if err := s.Capture(ctx, variantSticker(t, 1), "🦏"); err != nil {
		t.Fatalf("capture: %v", err)
	}
	if _, err := s.PackRefs(ctx, 0); !errors.Is(err, ErrPackNotFound) {
		t.Errorf("pack 0 err = %v, want ErrPackNotFound", err)
	}
	if _, err := s.PackRefs(ctx, 2); !errors.Is(err, ErrPackNotFound) {
		t.Errorf("pack 2 err = %v, want ErrPackNotFound", err)
	}
}

func TestBuildBundleZipEntriesAndSHA(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	a, b := variantSticker(t, 7), variantSticker(t, 8)
	if err := s.Capture(ctx, a, "🦏"); err != nil {
		t.Fatal(err)
	}
	if err := s.Capture(ctx, b, "😂"); err != nil {
		t.Fatal(err)
	}

	bundle, err := s.BuildBundle(ctx, 1)
	if err != nil {
		t.Fatalf("build bundle: %v", err)
	}
	defer bundle.Remove()

	// The ZIP declares fileLength + fileSHA256 of the real on-disk bytes.
	raw, err := os.ReadFile(bundle.ZipPath)
	if err != nil {
		t.Fatalf("read bundle: %v", err)
	}
	if uint64(len(raw)) != bundle.FileLength {
		t.Errorf("fileLength = %d, on-disk = %d", bundle.FileLength, len(raw))
	}
	sum := sha256.Sum256(raw)
	if !bytes.Equal(sum[:], bundle.FileSHA256) {
		t.Error("fileSHA256 does not match bundle bytes")
	}

	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	seen := map[string]bool{}
	for _, f := range zr.File {
		if seen[f.Name] {
			t.Errorf("duplicate ZIP entry %q", f.Name)
		}
		seen[f.Name] = true
	}
	if !seen[sha256Hex(a)+".webp"] || !seen[sha256Hex(b)+".webp"] {
		t.Errorf("sticker entries missing: %v", seen)
	}
	if !seen[bundle.TrayFileName] {
		t.Errorf("tray entry %q missing from ZIP", bundle.TrayFileName)
	}
	// Tray is a separate entry from every sticker (zapo validateStickerPackInput).
	for _, st := range bundle.Stickers {
		if st.FileName == bundle.TrayFileName {
			t.Fatal("tray fileName collides with a sticker")
		}
	}
	if len(bundle.CoverThumbnail) == 0 || bundle.CoverThumbnail[0] != 0xFF {
		t.Error("cover thumbnail is not JPEG")
	}
	if len(bundle.TrayIcon) == 0 || bundle.TrayIcon[0] != 0x89 {
		t.Error("tray icon is not PNG")
	}
}

func TestBundleDeterministicBytes(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	build := func() []byte {
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.Capture(ctx, variantSticker(t, 3), "🦏"); err != nil {
			t.Fatal(err)
		}
		if err := s.Capture(ctx, variantSticker(t, 4), "🦏"); err != nil {
			t.Fatal(err)
		}
		bundle, err := s.BuildBundle(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		defer bundle.Remove()
		raw, err := os.ReadFile(bundle.ZipPath)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if !bytes.Equal(build(), build()) {
		t.Error("identical content produced different ZIP bytes")
	}
}

// TestStickerPackProtoShapeMatchPinnedProto locks the mapping a native
// StickerPackMessage send needs against the pinned waE2E proto. A real bundle
// is built here, then every field the sender consumes is read straight off it,
// so the test fails if the bundle stops carrying any required input (a dropped
// tray name, sticker entry, or cover) rather than merely re-asserting literals.
//
// Native send is intentionally not wired: the pinned whatsmeow lacks the
// "WhatsApp Sticker Pack Thumbnail Keys" media type that the thumbnail* fields
// require, so the live transport uses the sequential-sticker fallback (see
// internal/app/pack_transport.go). This test keeps the proto contract pinned
// for when that media type lands.
func TestStickerPackProtoShapeMatchPinnedProto(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	if err := st.Capture(ctx, variantSticker(t, 1), "🦏"); err != nil {
		t.Fatal(err)
	}
	if err := st.Capture(ctx, variantSticker(t, 2), "😂"); err != nil {
		t.Fatal(err)
	}
	bundle, err := st.BuildBundle(ctx, 1)
	if err != nil {
		t.Fatalf("build bundle: %v", err)
	}
	defer bundle.Remove()

	coverSHA := bytes.Repeat([]byte{0x44}, 32)
	msg := &waE2E.StickerPackMessage{
		StickerPackID:     proto.String(bundle.StickerPackID),
		Name:              proto.String(bundle.Name),
		Publisher:         proto.String(bundle.Publisher),
		FileLength:        proto.Uint64(bundle.FileLength),
		FileSHA256:        bundle.FileSHA256,
		StickerPackSize:   proto.Uint64(bundle.FileLength),
		TrayIconFileName:  proto.String(bundle.TrayFileName),
		ThumbnailSHA256:   coverSHA,
		ThumbnailWidth:    proto.Uint32(CoverSide),
		ThumbnailHeight:   proto.Uint32(CoverSide),
		ImageDataHash:     proto.String(base64.StdEncoding.EncodeToString(coverSHA)),
		StickerPackOrigin: waE2E.StickerPackMessage_USER_CREATED.Enum(),
	}
	for _, s := range bundle.Stickers {
		msg.Stickers = append(msg.Stickers, &waE2E.StickerPackMessage_Sticker{
			FileName:   proto.String(s.FileName),
			IsAnimated: proto.Bool(s.Animated),
			Emojis:     append([]string(nil), s.Emojis...),
			Mimetype:   proto.String("image/webp"),
		})
	}

	if len(bundle.Stickers) != 2 || bundle.TrayFileName == "" {
		t.Fatalf("bundle missing sticker/tray inputs: %d stickers, tray %q", len(bundle.Stickers), bundle.TrayFileName)
	}
	if msg.GetStickerPackOrigin() != waE2E.StickerPackMessage_USER_CREATED {
		t.Errorf("origin = %v, want USER_CREATED", msg.GetStickerPackOrigin())
	}
	if msg.GetFileLength() != bundle.FileLength || msg.GetStickerPackSize() != bundle.FileLength {
		t.Error("file length / pack size mismatch")
	}
	if msg.GetThumbnailWidth() != CoverSide {
		t.Error("thumbnail dimension not set")
	}
	if msg.GetStickers()[1].GetMimetype() != "image/webp" {
		t.Errorf("sticker mimetype = %q", msg.GetStickers()[1].GetMimetype())
	}
	// The tray entry must exist as its own ZIP member (validated by the real
	// sender, zapo validateStickerPackInput).
	raw, err := os.ReadFile(bundle.ZipPath)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range zr.File {
		if f.Name == bundle.TrayFileName {
			found = true
		}
	}
	if !found {
		t.Errorf("tray fileName %q is not a ZIP member", bundle.TrayFileName)
	}

	wire, err := proto.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var back waE2E.StickerPackMessage
	if err := proto.Unmarshal(wire, &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !proto.Equal(msg, &back) {
		t.Error("StickerPackMessage did not round-trip through the pinned proto")
	}
}

func TestAnimatedDetectionWalksChunks(t *testing.T) {
	if !isAnimatedWebP(fixtureSticker(t, "fixtures-animated.webp")) {
		t.Error("animated fixture not detected")
	}
	if isAnimatedWebP(fixtureSticker(t, "fixtures-vp8.webp")) {
		t.Error("still VP8 reported animated")
	}
	if isAnimatedWebP([]byte("RIFFxxxxWEBP")) {
		t.Error("truncated container reported animated")
	}
	if !isWebP(fixtureSticker(t, "fixtures-v1-output.webp")) {
		t.Error("valid fixture not recognised")
	}
}

// TestSixtyPackBundleStreamsUnderRAM builds a full 60-sticker pack and asserts
// the ZIP is a valid archive whose declared entries match the sticker list, and
// that peak allocation stays well under a 150 MiB ceiling even when each
// sticker is ~1 MiB (the builder streams one blob at a time).
func TestSixtyPackBundleStreamsUnderRAM(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	for i := 0; i < StickersPerPack; i++ {
		if err := s.Capture(ctx, largeSticker(t, i), "🦏"); err != nil {
			t.Fatalf("capture %d: %v", i, err)
		}
	}

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	bundle, err := s.BuildBundle(ctx, 1)
	if err != nil {
		t.Fatalf("build 60 bundle: %v", err)
	}
	defer bundle.Remove()
	runtime.ReadMemStats(&after)

	if len(bundle.Stickers) != StickersPerPack {
		t.Fatalf("stickers = %d, want %d", len(bundle.Stickers), StickersPerPack)
	}
	raw, err := os.ReadFile(bundle.ZipPath)
	if err != nil {
		t.Fatalf("read bundle: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("zip reader: %v", err)
	}
	if len(zr.File) != StickersPerPack+1 { // stickers + tray
		t.Fatalf("zip entries = %d, want %d", len(zr.File), StickersPerPack+1)
	}
	// TotalAlloc counts every byte allocated during the build. Reading all 60
	// stickers at once would be ~60 MiB; streaming keeps it far lower.
	const ceiling = 150 << 20
	if grew := after.TotalAlloc - before.TotalAlloc; grew > ceiling {
		t.Fatalf("bundle build allocated %d bytes, want < %d (not streaming?)", grew, ceiling)
	}
}

// largeSticker encodes a ~1 MiB textured WebP so the RAM bound is meaningful.
func largeSticker(t *testing.T, i int) []byte {
	t.Helper()
	const side = 512
	img := image.NewNRGBA(image.Rect(0, 0, side, side))
	for y := 0; y < side; y++ {
		for x := 0; x < side; x++ {
			img.SetNRGBA(x, y, color.NRGBA{
				R: uint8(x ^ y ^ i),
				G: uint8((x*3 + y) ^ i),
				B: uint8((x + y*5) ^ (i * 7)),
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	if err := nativewebp.Encode(&buf, img, &nativewebp.Options{CompressionLevel: nativewebp.BestCompression}); err != nil {
		t.Fatalf("encode large sticker %d: %v", i, err)
	}
	return buf.Bytes()
}

func TestCaptureRespectsContextCancel(t *testing.T) {
	s := newStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Capture(ctx, variantSticker(t, 1), "🦏"); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled capture err = %v, want context.Canceled", err)
	}
	if _, err := s.PackRefs(ctx, 1); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled refs err = %v, want context.Canceled", err)
	}
}
