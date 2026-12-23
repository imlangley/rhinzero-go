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
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/HugoSmits86/nativewebp"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

const (
	chatA = "628111111111@s.whatsapp.net"
	chatB = "628222222222@s.whatsapp.net"
	chatG = "1203630212223333@g.us"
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

// variantSticker builds a distinct valid still WebP whose pixels depend on i, so
// every capture hashes differently while staying a real decodable container.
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

// largeSticker encodes a full 512px WebP that stays inside the WhatsApp static
// cap (100 KiB) so the bundle send guard accepts it. A smooth gradient keeps
// the lossless encode small while still exercising a real 512 canvas.
func largeSticker(t *testing.T, i int) []byte {
	t.Helper()
	const side = 512
	img := image.NewNRGBA(image.Rect(0, 0, side, side))
	for y := 0; y < side; y++ {
		for x := 0; x < side; x++ {
			img.SetNRGBA(x, y, color.NRGBA{
				R: uint8(x / 2),
				G: uint8(y / 2),
				B: uint8(i * 3),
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

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// ── global pack identity ───────────────────────────────────────────────────

func TestStoreMetaDefaultsRoundTripAndReset(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()

	m, err := s.Meta(ctx)
	if err != nil || m.Name != PackName || m.Publisher != Publisher {
		t.Fatalf("default meta = %+v err=%v", m, err)
	}

	if err := s.SetMeta(ctx, PackMeta{Name: "Pack Gue"}); err != nil {
		t.Fatalf("set meta: %v", err)
	}
	if m, _ = s.Meta(ctx); m.Name != "Pack Gue" || m.Publisher != Publisher {
		t.Fatalf("after set = %+v, want name override + default publisher", m)
	}

	if err := s.ResetMeta(ctx); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if m, _ = s.Meta(ctx); m.Name != PackName || m.Publisher != Publisher {
		t.Fatalf("after reset = %+v", m)
	}
}

func TestStoreMetaPreservesUnknownKeysAndRejectsCorrupt(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	path := filepath.Join(s.dir, packMetaFile)

	// Splice an unknown key into the on-disk file directly.
	if err := os.WriteFile(path, []byte(`{"name":"A","publisher":"B","future":"keep me"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMeta(ctx, PackMeta{Name: "C", Publisher: "B"}); err != nil {
		t.Fatalf("set over unknown key: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "keep me") {
		t.Fatalf("unknown key dropped: %s", raw)
	}

	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Meta(ctx); err == nil {
		t.Fatal("corrupt meta read returned no error")
	}
	if err := s.SetMeta(ctx, PackMeta{Name: "X"}); err == nil {
		t.Fatal("corrupt meta overwrite returned no error")
	}
	if err := s.SetMeta(ctx, PackMeta{Name: strings.Repeat("x", MaxPackMetaLen+1)}); err == nil {
		t.Fatal("over-long meta accepted")
	}
}

// captureAt captures a sticker then pins its file mtime so ordering tests are
// deterministic regardless of filesystem timestamp resolution.
func captureAt(t *testing.T, s *Store, chatID string, webp []byte, when time.Time) {
	t.Helper()
	if err := s.Capture(context.Background(), chatID, webp); err != nil {
		t.Fatalf("capture: %v", err)
	}
	name := blobName(scopeKey(chatID), sha256Hex(webp))
	if err := s.root.Chtimes(name, when, when); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
}

// ── capture / ordering ─────────────────────────────────────────────────────

func TestCaptureDedupesAndOrdersByMtime(t *testing.T) {
	s := newStore(t)
	a, b, c := variantSticker(t, 1), variantSticker(t, 2), variantSticker(t, 3)
	base := time.Now().Add(-time.Hour)

	captureAt(t, s, chatA, a, base)
	captureAt(t, s, chatA, b, base.Add(time.Minute))
	captureAt(t, s, chatA, c, base.Add(2*time.Minute))
	// Re-capturing an existing sticker is a no-op and keeps its position/mtime.
	if err := s.Capture(context.Background(), chatA, b); err != nil {
		t.Fatalf("recapture: %v", err)
	}

	refs, err := s.packRefs(context.Background(), chatA, 1)
	if err != nil {
		t.Fatalf("refs: %v", err)
	}
	if len(refs) != 3 {
		t.Fatalf("refs = %d, want 3", len(refs))
	}
	want := []string{sha256Hex(a), sha256Hex(b), sha256Hex(c)}
	for i, r := range refs {
		if r.Hash != want[i] {
			t.Errorf("ref %d = %s, want %s", i, r.Hash, want[i])
		}
	}
}

func TestCaptureRejectsInvalidAndOversize(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if err := s.Capture(ctx, "", variantSticker(t, 1)); err == nil {
		t.Error("empty chat id accepted")
	}
	if err := s.Capture(ctx, chatA, nil); err == nil {
		t.Error("nil sticker accepted")
	}
	if err := s.Capture(ctx, chatA, []byte("not a webp at all")); err == nil {
		t.Error("non-WebP accepted")
	}
	big := make([]byte, MaxStoredStickerBytes+1)
	copy(big, "RIFF")
	copy(big[8:], "WEBP")
	if err := s.Capture(ctx, chatA, big); err == nil {
		t.Error("oversize sticker accepted")
	}
	// A 12-byte RIFF/WEBP magic-only buffer is not a decodable image: it must be
	// rejected before persistence, never stored as a "sticker".
	if err := s.Capture(ctx, chatA, []byte{'R', 'I', 'F', 'F', 0, 0, 0, 0, 'W', 'E', 'B', 'P'}); err == nil {
		t.Error("truncated RIFF/WEBP magic accepted")
	}
	// A real container whose declared RIFF length lies about its size is rejected.
	lied := append([]byte{}, fixtureSticker(t, "fixtures-vp8.webp")...)
	lied[4] ^= 0xFF
	if err := s.Capture(ctx, chatA, lied); err == nil {
		t.Error("container with a lying RIFF length accepted")
	}
	// A real still sticker, a real animated sticker, and the real EXIF-injected
	// pipeline output are all accepted and survive a read-back unchanged.
	for _, name := range []string{"fixtures-vp8.webp", "fixtures-animated.webp", "fixtures-v1-output.webp"} {
		raw := fixtureSticker(t, name)
		if err := s.Capture(ctx, chatA, raw); err != nil {
			t.Errorf("valid %s rejected: %v", name, err)
			continue
		}
		got, err := s.readBlob(scopeKey(chatA), sha256Hex(raw))
		if err != nil || !bytes.Equal(got, raw) {
			t.Errorf("%s read-back = (%d bytes, %v), want original", name, len(got), err)
		}
	}
}

// ── privacy: per-chat scoping + no PII on disk ─────────────────────────────

// TestScopesAreIsolated proves a pack for one chat can never contain another
// chat's stickers.
func TestScopesAreIsolated(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	a := variantSticker(t, 11)
	b := variantSticker(t, 22)
	if err := s.Capture(ctx, chatA, a); err != nil {
		t.Fatal(err)
	}
	if err := s.Capture(ctx, chatB, b); err != nil {
		t.Fatal(err)
	}

	bundleA, err := s.BuildBundle(ctx, chatA, 1)
	if err != nil {
		t.Fatalf("bundle A: %v", err)
	}
	defer bundleA.Remove()
	if len(bundleA.Stickers) != 1 || bundleA.Stickers[0].Hash != sha256Hex(a) {
		t.Fatalf("chat A pack = %+v, want only its own sticker", bundleA.Stickers)
	}
	for _, st := range bundleA.Stickers {
		if st.Hash == sha256Hex(b) {
			t.Fatal("chat A pack leaked chat B's sticker")
		}
	}
	// Reading chat B's sticker through chat A's bundle must miss.
	if _, err := bundleA.StickerBytes(ctx, sha256Hex(b)); err == nil {
		t.Fatal("chat A bundle resolved chat B's sticker blob")
	}
}

// TestNoChatIDOnDisk proves the chat id (PII) never appears in any path or file
// name under the cache root.
func TestNoChatIDOnDisk(t *testing.T) {
	s := newStore(t)
	if err := s.Capture(context.Background(), chatA, variantSticker(t, 5)); err != nil {
		t.Fatal(err)
	}
	needle := "628111111111"
	err := filepath.WalkDir(s.dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.Contains(filepath.ToSlash(path), needle) || strings.Contains(d.Name(), needle) {
			t.Errorf("PII %q found in cache path %q", needle, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
}

// ── path safety ────────────────────────────────────────────────────────────

func TestBadBlobHashRejected(t *testing.T) {
	s := newStore(t)
	for _, h := range []string{"../../etc/passwd", "deadbeef", "", "ZZZZ"} {
		if _, err := s.readBlob(scopeKey(chatA), h); err == nil {
			t.Errorf("hash %q accepted", h)
		}
	}
	// A syntactically valid but absent hash is a clean miss, not an escape.
	if _, err := s.readBlob(scopeKey(chatA), sha256Hex([]byte("x"))); err == nil {
		t.Error("missing blob returned without error")
	}
}

// TestSymlinkEscapeRejected proves a symlink planted in the cache cannot read a
// file outside the root: os.Root refuses the escape.
func TestSymlinkEscapeRejected(t *testing.T) {
	root := t.TempDir()
	s, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	outside := filepath.Join(t.TempDir(), "secret.webp")
	secret := []byte("RIFFxxxxWEBP-secret-outside-root")
	if err := os.WriteFile(outside, secret, 0o600); err != nil {
		t.Fatal(err)
	}
	scope := scopeKey(chatA)
	if err := os.MkdirAll(filepath.Join(root, scope), 0o700); err != nil {
		t.Fatal(err)
	}
	linkName := filepath.Join(root, scope, sha256Hex([]byte("x"))+".webp")
	if err := os.Symlink(outside, linkName); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	got, err := s.readBlob(scope, sha256Hex([]byte("x")))
	if err == nil && bytes.Equal(got, secret) {
		t.Fatal("symlink escape read a file outside the cache root")
	}
}

// ── retention cap ──────────────────────────────────────────────────────────

func TestActiveCapEvictsOldest(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	total := ActiveEntryCap + 10
	base := time.Now().Add(-time.Duration(total) * time.Minute)
	for i := 0; i < total; i++ {
		captureAt(t, s, chatA, variantSticker(t, i), base.Add(time.Duration(i)*time.Minute))
	}
	stats, err := s.Stats(ctx, chatA)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats.Total != ActiveEntryCap {
		t.Fatalf("total = %d, want cap %d", stats.Total, ActiveEntryCap)
	}
	// The oldest blobs are gone from disk; the newest remain.
	scope := scopeKey(chatA)
	for _, i := range []int{0, 5, 9} {
		if _, err := s.root.Stat(blobName(scope, sha256Hex(variantSticker(t, i)))); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("evicted blob %d still present: %v", i, err)
		}
	}
	if _, err := s.root.Stat(blobName(scope, sha256Hex(variantSticker(t, total-1)))); err != nil {
		t.Errorf("newest blob missing: %v", err)
	}
}

// ── persistence / restart ──────────────────────────────────────────────────

func TestSoundStickerPersistenceIdentityAndChatIsolation(t *testing.T) {
	dir := t.TempDir()
	webp, audioA, audioB := variantSticker(t, 91), []byte("opus-a"), []byte("opus-b")
	keyA, keyB := SoundKey(webp, audioA), SoundKey(webp, audioB)
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CaptureSound(context.Background(), chatA, webp, audioA, 1200, bytes.Repeat([]byte{1}, 64)); err != nil {
		t.Fatal(err)
	}
	if err := s.CaptureSound(context.Background(), chatA, webp, audioB, 2300, bytes.Repeat([]byte{2}, 64)); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, tc := range []struct {
		key   string
		audio []byte
		ms    uint32
	}{{keyA, audioA, 1200}, {keyB, audioB, 2300}} {
		gotWebP, got, err := s.SoundSticker(context.Background(), chatA, tc.key)
		if err != nil || !bytes.Equal(gotWebP, webp) || !bytes.Equal(got.Audio, tc.audio) || got.DurationMS != tc.ms {
			t.Fatalf("sound reload key=%s webp=%v sound=%+v err=%v", tc.key, bytes.Equal(gotWebP, webp), got, err)
		}
	}
	if _, _, err := s.SoundSticker(context.Background(), chatB, keyA); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cross-chat sound read err=%v, want not-exist", err)
	}
}

func TestPersistenceSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	raw := variantSticker(t, 5)
	s1, err := Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := s1.Capture(ctx, chatA, raw); err != nil {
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
	stats, err := s2.Stats(ctx, chatA)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats.Total != 1 {
		t.Fatalf("after restart total = %d, want 1", stats.Total)
	}
	got, err := s2.readBlob(scopeKey(chatA), sha256Hex(raw))
	if err != nil {
		t.Fatalf("read after restart: %v", err)
	}
	if !bytes.Equal(got, raw) {
		t.Error("restored sticker bytes differ")
	}
}

// ── pack slicing ───────────────────────────────────────────────────────────

func TestListSplitsIntoOrderedPacksOf60(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	total := StickersPerPack + 5
	base := time.Now().Add(-time.Duration(total) * time.Minute)
	for i := 0; i < total; i++ {
		captureAt(t, s, chatA, variantSticker(t, i), base.Add(time.Duration(i)*time.Minute))
	}
	packs, err := s.List(ctx, chatA)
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

func TestPackRefsRejectsBadNumber(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if _, err := s.packRefs(ctx, chatA, 1); !errors.Is(err, ErrPackEmpty) {
		t.Errorf("empty scope err = %v, want ErrPackEmpty", err)
	}
	if err := s.Capture(ctx, chatA, variantSticker(t, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.packRefs(ctx, chatA, 0); !errors.Is(err, ErrPackNotFound) {
		t.Errorf("pack 0 err = %v, want ErrPackNotFound", err)
	}
	if _, err := s.packRefs(ctx, chatA, 2); !errors.Is(err, ErrPackNotFound) {
		t.Errorf("pack 2 err = %v, want ErrPackNotFound", err)
	}
	// A pack number large enough that (n-1)*StickersPerPack would overflow must
	// be rejected by the pack-count bound before any multiplication, not panic.
	if _, err := s.packRefs(ctx, chatA, math.MaxInt); !errors.Is(err, ErrPackNotFound) {
		t.Errorf("max-int pack err = %v, want ErrPackNotFound", err)
	}
}

// ── bundle ─────────────────────────────────────────────────────────────────

func TestBuildBundleZipEntriesAndSHA(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	a, b := variantSticker(t, 7), variantSticker(t, 8)
	if err := s.Capture(ctx, chatA, a); err != nil {
		t.Fatal(err)
	}
	if err := s.Capture(ctx, chatA, b); err != nil {
		t.Fatal(err)
	}

	bundle, err := s.BuildBundle(ctx, chatA, 1)
	if err != nil {
		t.Fatalf("build bundle: %v", err)
	}
	defer bundle.Remove()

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
	base := time.Unix(1700000000, 0)

	build := func() []byte {
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		captureAt(t, s, chatA, variantSticker(t, 3), base)
		captureAt(t, s, chatA, variantSticker(t, 4), base.Add(time.Minute))
		bundle, err := s.BuildBundle(ctx, chatA, 1)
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

// TestSixtyPackBundleAllocIsBounded builds a full 60-sticker pack and asserts
// the archive is valid while the CUMULATIVE allocation during the build stays
// under a ceiling. runtime.MemStats.TotalAlloc is a running total of every
// allocation, not a peak, so this bounds total churn (a builder that copied the
// whole set several times would blow past it) and does NOT measure peak RSS.
func TestSixtyPackBundleAllocIsBounded(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	base := time.Now().Add(-time.Hour)
	for i := 0; i < StickersPerPack; i++ {
		captureAt(t, s, chatA, largeSticker(t, i), base.Add(time.Duration(i)*time.Minute))
	}

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	bundle, err := s.BuildBundle(ctx, chatA, 1)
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
	const ceiling = 150 << 20
	if grew := after.TotalAlloc - before.TotalAlloc; grew > ceiling {
		t.Fatalf("bundle build allocated %d bytes cumulatively, want < %d (not streaming?)", grew, ceiling)
	}
}

// ── context / concurrency ──────────────────────────────────────────────────

func TestCaptureRespectsContextCancel(t *testing.T) {
	s := newStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Capture(ctx, chatA, variantSticker(t, 1)); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled capture err = %v, want context.Canceled", err)
	}
	if _, err := s.packRefs(ctx, chatA, 1); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled refs err = %v, want context.Canceled", err)
	}
	// The canceled capture must not have created a scope directory.
	if _, err := s.root.Stat(scopeKey(chatA)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("cancelled capture created a scope: %v", err)
	}
}

// TestConcurrentCaptureAndList exercises the mutation lock against concurrent
// readers, then closes after every goroutine has joined. Close is deliberately
// NOT raced with in-flight operations (see Store.Close): os.Root guards
// operations against each other, not a close against an open handle.
func TestConcurrentCaptureAndList(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 8; i++ {
				raw := variantSticker(t, w*16+i)
				if err := s.Capture(ctx, chatA, raw); err != nil {
					t.Errorf("capture: %v", err)
					return
				}
			}
		}(w)
	}
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = s.List(ctx, chatA)
		}()
	}
	wg.Wait()
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

// ── animation probe ────────────────────────────────────────────────────────

func TestAnimatedDetection(t *testing.T) {
	anim := fixtureSticker(t, "fixtures-animated.webp")
	still := fixtureSticker(t, "fixtures-vp8.webp")
	if !isAnimatedWebP(anim) {
		t.Error("animated fixture not detected")
	}
	if isAnimatedWebP(still) {
		t.Error("still VP8 reported animated")
	}
	if isAnimatedWebP([]byte("RIFFxxxxWEBP")) {
		t.Error("truncated container reported animated")
	}
	// The bounded prefix used by listing must agree with the full-buffer walk.
	if !animatedFromPrefix(anim[:min(animProbeBytes, len(anim))]) {
		t.Error("animated prefix not detected")
	}
	if animatedFromPrefix(still) {
		t.Error("still prefix reported animated")
	}
	if !isWebP(still) {
		t.Error("valid fixture not recognised")
	}
}

// ── proto contract ─────────────────────────────────────────────────────────

// TestStickerPackProtoShapeMatchPinnedProto locks the mapping a native
// StickerPackMessage send needs against the pinned waE2E proto, using a real
// bundle so the test fails if the bundle stops carrying a required input.
//
// Native send is intentionally not wired: the pinned whatsmeow lacks the
// "WhatsApp Sticker Pack Thumbnail Keys" media type the thumbnail* fields
// require, so the live transport uses the sequential-sticker fallback (see
// internal/app/pack_transport.go). This keeps the proto contract pinned for when
// that media type lands.
func TestStickerPackProtoShapeMatchPinnedProto(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if err := s.Capture(ctx, chatA, variantSticker(t, 1)); err != nil {
		t.Fatal(err)
	}
	if err := s.Capture(ctx, chatA, variantSticker(t, 2)); err != nil {
		t.Fatal(err)
	}
	bundle, err := s.BuildBundle(ctx, chatA, 1)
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
	for _, st := range bundle.Stickers {
		msg.Stickers = append(msg.Stickers, &waE2E.StickerPackMessage_Sticker{
			FileName:   proto.String(st.FileName),
			IsAnimated: proto.Bool(st.Animated),
			Emojis:     append([]string(nil), st.Emojis...),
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
	if msg.GetStickers()[1].GetMimetype() != "image/webp" {
		t.Errorf("sticker mimetype = %q", msg.GetStickers()[1].GetMimetype())
	}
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

func isWebP(b []byte) bool {
	return len(b) >= 12 && string(b[0:4]) == "RIFF" && string(b[8:12]) == "WEBP"
}
