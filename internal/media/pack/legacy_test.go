package pack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type legacyFixtureItem struct {
	WebP     []byte
	Emoji    string
	Disabled bool
	Audio    []byte
	AudioMS  uint32
}

const testLegacyUUID = "11111111-2222-3333-4444-555555555555"

// importFixture writes the shared collection exactly as the v1 import left it on
// disk: one manifest plus content-addressed blobs.
func importFixture(t *testing.T, items []legacyFixtureItem) string {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, legacyDir)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name string, data []byte) {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(name)), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m := legacyManifest{Version: legacyManifestVer, SourcePackUUID: testLegacyUUID, Name: "legacy pack", Publisher: "rinz"}
	for _, item := range items {
		entry := legacyItem{Hash: sha256Hex(item.WebP), Emoji: item.Emoji, Animated: isAnimatedWebP(item.WebP), Disabled: item.Disabled}
		write(blobName(legacyDir, entry.Hash), item.WebP)
		if item.Audio != nil {
			entry.Sound = SoundKey(item.WebP, item.Audio)
			write(soundName(legacyDir, entry.Sound), encodeSoundBlob(item.WebP,
				SoundSticker{Audio: item.Audio, DurationMS: item.AudioMS, Waveform: bytes.Repeat([]byte{7}, 64)}))
		}
		m.Items = append(m.Items, entry)
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	write(legacyDir+"/"+legacyManifestName, raw)
	return dir
}

func openStoreAt(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// ── no-legacy behavior ─────────────────────────────────────────────────────

func TestLegacyAbsentKeepsBehavior(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	raw := variantSticker(t, 1)
	if err := s.Capture(ctx, chatA, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.dir, legacyDir)); !os.IsNotExist(err) {
		t.Fatalf("plain store has a legacy dir: %v", err)
	}
	stats, err := s.Stats(ctx, chatA)
	if err != nil || stats.Total != 1 || stats.Name != PackName {
		t.Fatalf("stats = %+v err=%v", stats, err)
	}
	bundle, err := s.BuildBundle(ctx, chatA, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer bundle.Remove()
	if len(bundle.Stickers) != 1 || bundle.Stickers[0].Hash != sha256Hex(raw) {
		t.Fatalf("bundle = %+v", bundle.Stickers)
	}
	if _, err := bundle.StickerBytes(ctx, sha256Hex(raw)); err != nil {
		t.Fatalf("bundle member read: %v", err)
	}
}

// ── shared legacy exposure ─────────────────────────────────────────────────

func TestLegacySharedAcrossChatsAndPrivateIsolation(t *testing.T) {
	legacyA, legacyB := variantSticker(t, 21), variantSticker(t, 22)
	dir := importFixture(t, []legacyFixtureItem{
		{WebP: legacyA, Emoji: "😂"},
		{WebP: legacyB},
	})
	s := openStoreAt(t, dir)
	ctx := context.Background()
	privA, privB := variantSticker(t, 101), variantSticker(t, 102)
	if err := s.Capture(ctx, chatA, privA); err != nil {
		t.Fatal(err)
	}
	if err := s.Capture(ctx, chatB, privB); err != nil {
		t.Fatal(err)
	}

	la, err := s.List(ctx, chatA)
	if err != nil || len(la) != 2 {
		t.Fatalf("chat A list = %+v err=%v", la, err)
	}
	if la[0].Total != 2 || la[0].Name != "legacy pack 1" || la[1].Total != 1 {
		t.Fatalf("chat A packs = %+v", la)
	}
	lb, err := s.List(ctx, chatB)
	if err != nil || len(lb) != 2 || lb[0].Total != 2 {
		t.Fatalf("chat B list = %+v err=%v", lb, err)
	}

	bundle, err := s.BuildBundle(ctx, chatA, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer bundle.Remove()
	if bundle.Scope != ScopeKey(chatA) || bundle.StickerPackID != testLegacyUUID+"-1" || bundle.Name != "legacy pack" {
		t.Fatalf("legacy bundle identity = %q %q %q", bundle.Scope, bundle.StickerPackID, bundle.Name)
	}
	if len(bundle.Stickers) != 2 || bundle.Stickers[0].Hash != sha256Hex(legacyA) || bundle.Stickers[1].Hash != sha256Hex(legacyB) {
		t.Fatalf("legacy bundle order = %+v", bundle.Stickers)
	}
	if bundle.Stickers[0].Emojis[0] != "😂" {
		t.Fatalf("legacy emoji = %v", bundle.Stickers[0].Emojis)
	}
	for _, st := range bundle.Stickers {
		if _, err := bundle.StickerBytes(ctx, st.Hash); err != nil {
			t.Fatalf("bundle member %s: %v", st.Hash, err)
		}
	}
	// A private sticker is not a member of the legacy page bundle.
	if _, err := bundle.StickerBytes(ctx, sha256Hex(privA)); err == nil {
		t.Fatal("legacy bundle served a non-member private sticker")
	}
	// The next page starts the chat's private pages (legacy pages never mix).
	privBundle, err := s.BuildBundle(ctx, chatA, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer privBundle.Remove()
	if len(privBundle.Stickers) != 1 || privBundle.Stickers[0].Hash != sha256Hex(privA) {
		t.Fatalf("private bundle = %+v", privBundle.Stickers)
	}
	// Private sticker is only in chat A's private page.
	if got, err := s.Sticker(ctx, chatB, sha256Hex(legacyA)); err != nil || !bytes.Equal(got, legacyA) {
		t.Fatalf("chat B legacy read = %d bytes err=%v", len(got), err)
	}
	if _, err := s.Sticker(ctx, chatB, sha256Hex(privA)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("chat B read chat A private sticker: %v", err)
	}

	fa, err := s.FollowUpCandidates(ctx, chatA, 10)
	if err != nil {
		t.Fatal(err)
	}
	var sawLegacy, sawPrivate bool
	for _, c := range fa {
		if c.Hash == sha256Hex(legacyA) || c.Hash == sha256Hex(legacyB) {
			sawLegacy = true
		}
		if c.Hash == sha256Hex(privA) {
			sawPrivate = true
		}
		if c.Hash == sha256Hex(privB) {
			t.Fatal("chat A follow-up leaked chat B private sticker")
		}
	}
	if !sawLegacy || !sawPrivate {
		t.Fatalf("chat A candidates = %+v", fa)
	}
	fb, err := s.FollowUpCandidates(ctx, chatB, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range fb {
		if c.Hash == sha256Hex(privA) {
			t.Fatal("chat B follow-up leaked chat A private sticker")
		}
	}
	if len(fb) == 0 {
		t.Fatal("chat B saw no legacy candidates")
	}
}

func TestLegacyOrderIdentityAndReopen(t *testing.T) {
	first, second := variantSticker(t, 31), variantSticker(t, 32)
	animated := fixtureSticker(t, "fixtures-animated.webp")
	dir := importFixture(t, []legacyFixtureItem{
		{WebP: first, Emoji: "📌"},
		{WebP: animated, Emoji: "🔊"},
		{WebP: second, Emoji: "🦏"},
	})
	s := openStoreAt(t, dir)
	_ = s.Close()
	s = openStoreAt(t, dir)
	ctx := context.Background()

	list, err := s.List(ctx, chatA)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v err=%v", list, err)
	}
	if list[0].Number != 1 || list[0].Total != 3 || list[0].Animated != 1 || list[0].Name != "legacy pack 1" {
		t.Fatalf("legacy pack = %+v", list[0])
	}
	stats, err := s.Stats(ctx, chatA)
	if err != nil || stats.Total != 3 || stats.Name != "legacy pack" || stats.Publisher != "rinz" {
		t.Fatalf("stats = %+v err=%v", stats, err)
	}
	bundle, err := s.BuildBundle(ctx, chatA, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer bundle.Remove()
	if bundle.Stickers[0].Hash != sha256Hex(first) ||
		bundle.Stickers[1].Hash != sha256Hex(animated) ||
		bundle.Stickers[2].Hash != sha256Hex(second) {
		t.Fatalf("order = %+v", bundle.Stickers)
	}
	if bundle.StickerPackID != testLegacyUUID+"-1" {
		t.Fatalf("pack id = %q", bundle.StickerPackID)
	}
	for i, want := range []string{"📌", "🔊", "🦏"} {
		if got := bundle.Stickers[i].Emojis[0]; got != want {
			t.Errorf("emoji %d = %q, want %q", i, got, want)
		}
	}
}

func TestLegacyDedupesIdenticalPrivateCapture(t *testing.T) {
	legacy := variantSticker(t, 91)
	dir := importFixture(t, []legacyFixtureItem{{WebP: legacy}})
	s := openStoreAt(t, dir)
	ctx := context.Background()
	if err := s.Capture(ctx, chatA, legacy); err != nil {
		t.Fatal(err)
	}
	list, err := s.List(ctx, chatA)
	if err != nil || len(list) != 1 || list[0].Total != 1 {
		t.Fatalf("dedupe list = %+v err=%v", list, err)
	}
	stats, err := s.Stats(ctx, chatA)
	if err != nil || stats.Total != 1 {
		t.Fatalf("dedupe stats = %+v err=%v", stats, err)
	}
	// A distinct private capture still gets its own page after the legacy page.
	if err := s.Capture(ctx, chatA, variantSticker(t, 92)); err != nil {
		t.Fatal(err)
	}
	if list, _ = s.List(ctx, chatA); len(list) != 2 || list[1].Total != 1 {
		t.Fatalf("private page after legacy = %+v", list)
	}
}

func TestLegacySoundAssociation(t *testing.T) {
	webp := variantSticker(t, 41)
	opus := append([]byte("OggS\x00\x02"), bytes.Repeat([]byte{0}, 8)...)
	opus = append(opus, []byte("OpusHead")...)
	opus = append(opus, bytes.Repeat([]byte{1}, 16)...)
	dir := importFixture(t, []legacyFixtureItem{
		{WebP: webp, Emoji: "🔊", Audio: opus, AudioMS: 1400},
	})
	s := openStoreAt(t, dir)
	ctx := context.Background()
	key := SoundKey(webp, opus)
	gotWebP, sound, err := s.SoundSticker(ctx, chatB, key)
	if err != nil || !bytes.Equal(gotWebP, webp) || !bytes.Equal(sound.Audio, opus) ||
		sound.DurationMS != 1400 || len(sound.Waveform) != 64 {
		t.Fatalf("legacy sound = %+v err=%v", sound, err)
	}
	cands, err := s.FollowUpCandidates(ctx, chatB, 10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range cands {
		if c.Hash == sha256Hex(webp) && c.SoundKey == key {
			found = true
		}
	}
	if !found {
		t.Fatalf("sound candidate missing: %+v", cands)
	}
}

// ── importer validity ──────────────────────────────────────────────────────

func TestLegacyCorruptManifestFailsLoud(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, legacyDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, legacyDir, legacyManifestName), []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := openStoreAt(t, dir)
	ctx := context.Background()
	checks := map[string]func() error{
		"list": func() error { _, err := s.List(ctx, chatA); return err },
		"stats": func() error {
			_, err := s.Stats(ctx, chatA)
			return err
		},
		"bundle": func() error {
			_, err := s.BuildBundle(ctx, chatA, 1)
			return err
		},
		"sticker": func() error { _, err := s.Sticker(ctx, chatA, sha256Hex([]byte("x"))); return err },
		"followup": func() error {
			_, err := s.FollowUpCandidates(ctx, chatA, 1)
			return err
		},
		"sound": func() error {
			_, _, err := s.SoundSticker(ctx, chatA, sha256Hex([]byte("x")))
			return err
		},
	}
	for name, check := range checks {
		if err := check(); err == nil {
			t.Errorf("%s accepted a corrupt legacy manifest", name)
		}
	}

	if err := os.Remove(filepath.Join(dir, legacyDir, legacyManifestName)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.List(ctx, chatA); err == nil {
		t.Error("missing legacy manifest was silently treated as empty")
	}
}

// TestLegacyDisabledPreservedButNeverServed pins the split from v1: owner
// disabled/inactive files stay in the pool for the record, but no public
// surface may select or send them, and they must not create empty pages.
func TestLegacyDisabledPreservedButNeverServed(t *testing.T) {
	enabled := variantSticker(t, 61)
	disabled := variantSticker(t, 62)
	dir := importFixture(t, []legacyFixtureItem{
		{WebP: enabled, Emoji: "🦏"},
		{WebP: disabled, Emoji: "🚫", Disabled: true},
	})

	s := openStoreAt(t, dir) // reopen: assertions run through the persisted manifest
	ctx := context.Background()

	if raw, err := readBlobRoot(s.root, legacyDir, sha256Hex(disabled)); err != nil || !bytes.Equal(raw, disabled) {
		t.Fatalf("disabled blob not preserved: err=%v", err)
	}
	legacy, err := s.loadLegacy(ctx)
	if err != nil || legacy == nil {
		t.Fatalf("legacy = %v err=%v", legacy, err)
	}
	marked := false
	for _, it := range legacy.manifest.Items {
		if it.Hash == sha256Hex(disabled) && it.Disabled {
			marked = true
		}
	}
	if !marked {
		t.Fatal("disabled bit not persisted")
	}

	if legacy.pages != 1 {
		t.Fatalf("pages = %d, want 1", legacy.pages)
	}
	list, err := s.List(ctx, chatA)
	if err != nil || len(list) != 1 || list[0].Total != 1 {
		t.Fatalf("list = %+v err=%v", list, err)
	}
	st, err := s.Stats(ctx, chatA)
	if err != nil || st.Total != 1 {
		t.Fatalf("stats = %+v err=%v", st, err)
	}
	if _, err := s.BuildBundle(ctx, chatA, 2); !errors.Is(err, ErrPackNotFound) {
		t.Fatalf("page 2 err = %v, want ErrPackNotFound", err)
	}

	if _, err := s.Sticker(ctx, chatA, sha256Hex(enabled)); err != nil {
		t.Fatalf("enabled sticker: %v", err)
	}
	if _, err := s.Sticker(ctx, chatA, sha256Hex(disabled)); err == nil {
		t.Fatal("disabled sticker served through Sticker")
	}
	cands, err := s.FollowUpCandidates(ctx, chatA, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cands {
		if c.Hash == sha256Hex(disabled) {
			t.Fatal("disabled sticker served as follow-up candidate")
		}
	}
	b, err := s.BuildBundle(ctx, chatA, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Remove()
	if len(b.Stickers) != 1 || b.Stickers[0].Hash != sha256Hex(enabled) {
		t.Fatalf("bundle stickers = %+v", b.Stickers)
	}
}

func TestLegacyRotateRandomStartCoversEveryOffsetAndSkipsDisabled(t *testing.T) {
	served := []legacyItem{{Hash: "a"}, {Hash: "b"}, {Hash: "c"}, {Hash: "d"}, {Hash: "e"}}
	l := &legacyCollection{served: served}
	orig := legacyRandStart
	t.Cleanup(func() { legacyRandStart = orig })

	// Every possible start yields its own window and wraps around the end.
	for start := range served {
		want := []string{served[start].Hash, served[(start+1)%len(served)].Hash}
		legacyRandStart = func(int) int { return start }
		got := l.rotate("", 2)
		if len(got) != 2 || got[0].Hash != want[0] || got[1].Hash != want[1] {
			t.Fatalf("start %d = %+v, want %v", start, got, want)
		}
	}

	// A full-width request returns the whole served slice without consuming a
	// random start, so no offset can silently truncate it.
	legacyRandStart = func(int) int {
		t.Fatal("random start used for a full-width window")
		return 0
	}
	if got := l.rotate("", 10); len(got) != len(served) {
		t.Fatalf("full width = %d, want %d", len(got), len(served))
	}

	// Disabled rows stay in the manifest but never enter served, so no offset
	// can select them.
	withDisabled := &legacyCollection{served: servedLegacyItems([]legacyItem{
		{Hash: "a"}, {Hash: "b", Disabled: true}, {Hash: "c"},
	})}
	for start := range withDisabled.served {
		legacyRandStart = func(int) int { return start }
		for _, item := range withDisabled.rotate("", 2) {
			if item.Disabled || item.Hash == "b" {
				t.Fatalf("disabled selected at start %d: %+v", start, item)
			}
		}
	}
}

// TestLegacyDisabledHashStaysHiddenWithPrivateCopy covers the overlap the review
// found: a private capture of the same hash must not revive a disabled legacy
// sticker, while its bytes and unrelated private stickers stay intact.
func TestLegacyDisabledHashStaysHiddenWithPrivateCopy(t *testing.T) {
	enabled := variantSticker(t, 81)
	disabled := variantSticker(t, 82)
	unrelated := variantSticker(t, 83)
	opus := func(seed byte) []byte {
		b := append([]byte("OggS\x00\x02"), bytes.Repeat([]byte{0}, 8)...)
		b = append(b, []byte("OpusHead")...)
		return append(b, bytes.Repeat([]byte{seed}, 16)...)
	}
	legacyAudio, privateAudio, unrelatedAudio := opus(1), opus(2), opus(3)

	dir := importFixture(t, []legacyFixtureItem{
		{WebP: enabled, Emoji: "🦏"},
		{WebP: disabled, Emoji: "🚫", Disabled: true, Audio: legacyAudio, AudioMS: 1200},
	})

	s := openStoreAt(t, dir)
	ctx := context.Background()
	if err := s.Capture(ctx, chatA, disabled); err != nil {
		t.Fatal(err)
	}
	if err := s.CaptureSound(ctx, chatA, disabled, privateAudio, 900, bytes.Repeat([]byte{7}, 64)); err != nil {
		t.Fatal(err)
	}
	if err := s.CaptureSound(ctx, chatA, unrelated, unrelatedAudio, 800, bytes.Repeat([]byte{8}, 64)); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{sha256Hex(disabled), sha256Hex(unrelated)} {
		if _, err := s.root.Stat(blobName(scopeKey(chatA), h)); err != nil {
			t.Fatalf("private blob %s removed: %v", h, err)
		}
	}

	_ = s.Close()
	s = openStoreAt(t, dir)
	legacy, err := s.loadLegacy(ctx)
	if err != nil || legacy == nil || !legacy.isDisabled(sha256Hex(disabled)) {
		t.Fatalf("disabled membership lost after reopen: %v", err)
	}

	packs, err := s.List(ctx, chatA)
	if err != nil || len(packs) != 2 || packs[0].Total != 1 || packs[1].Total != 1 {
		t.Fatalf("list = %+v err=%v", packs, err)
	}
	for n, want := range map[int]string{1: sha256Hex(enabled), 2: sha256Hex(unrelated)} {
		b, err := s.BuildBundle(ctx, chatA, n)
		if err != nil {
			t.Fatalf("bundle %d: %v", n, err)
		}
		if len(b.Stickers) != 1 || b.Stickers[0].Hash != want {
			b.Remove()
			t.Fatalf("bundle %d = %+v, want %s", n, b.Stickers, want)
		}
		if _, err := b.StickerBytes(ctx, sha256Hex(disabled)); err == nil {
			b.Remove()
			t.Fatalf("bundle %d served disabled hash", n)
		}
		b.Remove()
	}

	cands, err := s.FollowUpCandidates(ctx, chatA, 60)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, c := range cands {
		if c.Hash == sha256Hex(disabled) {
			t.Fatal("disabled hash served as follow-up candidate")
		}
		seen[c.Hash] = true
	}
	if !seen[sha256Hex(enabled)] || !seen[sha256Hex(unrelated)] {
		t.Fatalf("candidates lost enabled/unrelated: %+v", cands)
	}

	if _, err := s.Sticker(ctx, chatA, sha256Hex(disabled)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("disabled sticker read err = %v, want not-exist", err)
	}
	if _, err := s.Sticker(ctx, chatA, sha256Hex(enabled)); err != nil {
		t.Fatalf("enabled sticker read: %v", err)
	}
	if _, err := s.Sticker(ctx, chatA, sha256Hex(unrelated)); err != nil {
		t.Fatalf("unrelated private sticker read: %v", err)
	}

	if _, _, err := s.SoundSticker(ctx, chatA, SoundKey(disabled, legacyAudio)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("disabled legacy sound err = %v, want not-exist", err)
	}
	if _, _, err := s.SoundSticker(ctx, chatA, SoundKey(disabled, privateAudio)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("disabled private sound err = %v, want not-exist", err)
	}
	if _, _, err := s.SoundSticker(ctx, chatA, SoundKey(unrelated, unrelatedAudio)); err != nil {
		t.Fatalf("unrelated private sound: %v", err)
	}
}
