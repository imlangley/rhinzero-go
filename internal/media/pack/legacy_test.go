package pack

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
)

// ── v1-shaped source fixture ───────────────────────────────────────────────

type legacyFixtureItem struct {
	WebP         []byte
	Emoji        string
	Animated     bool
	Active       *bool // nil = active
	Disabled     bool
	HasAudio     bool
	Audio        []byte
	AudioMS      uint32
	R2Only       bool
	SkipFile     bool
	IndexMissing bool
	DeclaredHash string
	Path         string
}

func legacyWaveform() string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 64))
}

func writeLegacySource(t *testing.T, items []legacyFixtureItem) string {
	t.Helper()
	root := t.TempDir()
	files := filepath.Join(root, "files")
	if err := os.MkdirAll(files, 0o700); err != nil {
		t.Fatal(err)
	}
	var index []map[string]any
	var packItems []map[string]any
	sounds := map[string]any{}
	for _, item := range items {
		hash := item.DeclaredHash
		if hash == "" {
			hash = sha256Hex(item.WebP)
		}
		rel := item.Path
		if rel == "" {
			rel = "files/" + hash + ".webp"
		}
		if !item.SkipFile && !item.R2Only && item.WebP != nil {
			if err := os.WriteFile(filepath.Join(files, hash+".webp"), item.WebP, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if !item.IndexMissing {
			entry := map[string]any{
				"hash": hash, "file": rel, "path": rel,
			}
			if item.Active != nil {
				entry["active"] = *item.Active
			} else {
				entry["active"] = true
			}
			if item.Disabled {
				entry["disabled"] = true
			}
			if item.HasAudio {
				entry["hasAudio"] = true
				entry["audioFile"] = "files/" + hash + ".audio.ogg"
			}
			if item.R2Only {
				entry["r2Key"] = "stickers/" + hash + ".webp"
			}
			index = append(index, entry)
		}
		packItems = append(packItems, map[string]any{
			"hash": hash, "emoji": item.Emoji, "isAnimated": item.Animated,
			"active":   item.Active == nil || *item.Active,
			"disabled": item.Disabled,
		})
		if item.HasAudio && item.Audio != nil {
			audioRel := "files/" + hash + ".audio.ogg"
			if err := os.WriteFile(filepath.Join(files, hash+".audio.ogg"), item.Audio, 0o600); err != nil {
				t.Fatal(err)
			}
			ms := item.AudioMS
			if ms == 0 {
				ms = 1200
			}
			sounds[hash] = map[string]any{
				"file": audioRel, "durationMS": ms, "waveform": legacyWaveform(),
			}
		}
	}
	writeFixtureJSON(t, filepath.Join(root, "index.json"), map[string]any{"stickers": index})
	writeFixtureJSON(t, filepath.Join(root, "packs.json"), map[string]any{"packs": []any{map[string]any{
		"id": "rhinzu-default-pack", "uuid": testLegacyUUID, "name": "legacy pack", "publisher": "rinz",
		"isDefault": true, "items": packItems,
	}}})
	if len(sounds) > 0 {
		writeFixtureJSON(t, filepath.Join(root, legacySoundFile), sounds)
	}
	return root
}

const testLegacyUUID = "11111111-2222-3333-4444-555555555555"

func writeFixtureJSON(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func importFixture(t *testing.T, items []legacyFixtureItem) (string, LegacyImportReport) {
	t.Helper()
	src := writeLegacySource(t, items)
	dir := t.TempDir()
	rep, err := ImportLegacy(context.Background(), LegacyImportOptions{
		SourceDir: src, TargetDir: dir, Apply: true, AllowSharedLegacy: true,
	})
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if !rep.Applied {
		t.Fatalf("import did not apply: %+v", rep)
	}
	return dir, rep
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
	dir, _ := importFixture(t, []legacyFixtureItem{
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
	dir, _ := importFixture(t, []legacyFixtureItem{
		{WebP: first, Emoji: "📌", Animated: false},
		{WebP: animated, Emoji: "🔊", Animated: true},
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
	dir, _ := importFixture(t, []legacyFixtureItem{{WebP: legacy}})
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
	dir, rep := importFixture(t, []legacyFixtureItem{
		{WebP: webp, Emoji: "🔊", HasAudio: true, Audio: opus, AudioMS: 1400},
	})
	if rep.SoundImported != 1 || rep.SoundPending != 0 {
		t.Fatalf("sound report = %+v", rep)
	}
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

func TestLegacyImportExcludesInvalidEntries(t *testing.T) {
	good := variantSticker(t, 50)
	invalidWebP := []byte("definitely not a webp")
	cases := []struct {
		name         string
		item         legacyFixtureItem
		wantImported int
		check        func(*testing.T, LegacyImportReport)
	}{
		{name: "inactive", item: legacyFixtureItem{WebP: variantSticker(t, 51), Active: proto.Bool(false)}, wantImported: 2, check: func(t *testing.T, r LegacyImportReport) {
			if r.ImportedDisabled != 1 {
				t.Fatalf("preserved inactive = %d", r.ImportedDisabled)
			}
		}},
		{name: "disabled", item: legacyFixtureItem{WebP: variantSticker(t, 52), Disabled: true}, wantImported: 2, check: func(t *testing.T, r LegacyImportReport) {
			if r.ImportedDisabled != 1 {
				t.Fatalf("preserved disabled = %d", r.ImportedDisabled)
			}
		}},
		{name: "disabled-r2-pending", item: legacyFixtureItem{WebP: variantSticker(t, 60), Disabled: true, R2Only: true}, wantImported: 1, check: func(t *testing.T, r LegacyImportReport) {
			if r.DisabledMissing != 1 || r.R2Pending != 1 {
				t.Fatalf("disabled missing = %d r2_pending = %d", r.DisabledMissing, r.R2Pending)
			}
		}},
		{name: "inactive-missing-file", item: legacyFixtureItem{WebP: variantSticker(t, 63), Active: proto.Bool(false), SkipFile: true}, wantImported: 1, check: func(t *testing.T, r LegacyImportReport) {
			if r.DisabledMissing != 1 || r.MissingFile != 1 {
				t.Fatalf("disabled missing = %d missing_file = %d", r.DisabledMissing, r.MissingFile)
			}
		}},
		{name: "r2-pending", item: legacyFixtureItem{WebP: variantSticker(t, 53), R2Only: true}, wantImported: 1, check: func(t *testing.T, r LegacyImportReport) {
			if r.R2Pending != 1 {
				t.Fatalf("r2 = %d", r.R2Pending)
			}
		}},
		{name: "missing-file", item: legacyFixtureItem{WebP: variantSticker(t, 54), SkipFile: true}, wantImported: 1, check: func(t *testing.T, r LegacyImportReport) {
			if r.MissingFile != 1 {
				t.Fatalf("missing = %d", r.MissingFile)
			}
		}},
		{name: "missing-index", item: legacyFixtureItem{WebP: variantSticker(t, 55), IndexMissing: true}, wantImported: 1, check: func(t *testing.T, r LegacyImportReport) {
			if r.MissingIndex != 1 {
				t.Fatalf("index = %d", r.MissingIndex)
			}
		}},
		{name: "invalid-webp", item: legacyFixtureItem{WebP: invalidWebP}, wantImported: 1, check: func(t *testing.T, r LegacyImportReport) {
			if r.InvalidWebP != 1 {
				t.Fatalf("invalid webp = %d", r.InvalidWebP)
			}
		}},
		{name: "hash-mismatch", item: legacyFixtureItem{WebP: variantSticker(t, 56), DeclaredHash: strings.Repeat("a", 64)}, wantImported: 1, check: func(t *testing.T, r LegacyImportReport) {
			if r.HashMismatch != 1 {
				t.Fatalf("mismatch = %d", r.HashMismatch)
			}
		}},
		{name: "path-traversal", item: legacyFixtureItem{WebP: variantSticker(t, 57), Path: "../escaped.webp"}, wantImported: 1, check: func(t *testing.T, r LegacyImportReport) {
			if r.MissingFile != 1 {
				t.Fatalf("traversal = %d", r.MissingFile)
			}
		}},
		{name: "sound-pending", item: legacyFixtureItem{WebP: variantSticker(t, 58), HasAudio: true}, wantImported: 2, check: func(t *testing.T, r LegacyImportReport) {
			if r.SoundPending != 1 || r.SoundImported != 0 {
				t.Fatalf("pending = %d imported = %d", r.SoundPending, r.SoundImported)
			}
		}},
		{name: "sound-invalid", item: legacyFixtureItem{WebP: variantSticker(t, 59), HasAudio: true, Audio: []byte("not-opus")}, wantImported: 2, check: func(t *testing.T, r LegacyImportReport) {
			if r.SoundInvalid != 1 {
				t.Fatalf("invalid sound = %d", r.SoundInvalid)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := writeLegacySource(t, []legacyFixtureItem{{WebP: good}, tc.item})
			dir := t.TempDir()
			rep, err := ImportLegacy(context.Background(), LegacyImportOptions{
				SourceDir: src, TargetDir: dir, Apply: true, AllowSharedLegacy: true,
			})
			if err != nil {
				t.Fatalf("import: %v", err)
			}
			if rep.Imported != tc.wantImported {
				t.Fatalf("imported = %d, want %d", rep.Imported, tc.wantImported)
			}
			tc.check(t, rep)
		})
	}
}

func TestLegacyImportDryRunDoesNotWrite(t *testing.T) {
	src := writeLegacySource(t, []legacyFixtureItem{{WebP: variantSticker(t, 61)}})
	dir := t.TempDir()
	rep, err := ImportLegacy(context.Background(), LegacyImportOptions{SourceDir: src, TargetDir: dir})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !rep.DryRun || rep.Applied || rep.Imported != 1 {
		t.Fatalf("report = %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(dir, legacyDir)); !os.IsNotExist(err) {
		t.Fatalf("dry run wrote legacy scope: %v", err)
	}
}

func TestLegacyImportCancellationAndOverflow(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	src := writeLegacySource(t, []legacyFixtureItem{{WebP: variantSticker(t, 62)}})
	dir := t.TempDir()
	if _, err := ImportLegacy(ctx, LegacyImportOptions{SourceDir: src, TargetDir: dir, Apply: true, AllowSharedLegacy: true}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled import err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, legacyDir)); !os.IsNotExist(err) {
		t.Fatalf("cancelled import wrote legacy scope: %v", err)
	}

	items := make([]legacyFixtureItem, 0, ActiveEntryCap+1)
	for i := 0; i <= ActiveEntryCap; i++ {
		items = append(items, legacyFixtureItem{WebP: variantSticker(t, 1000+i)})
	}
	overflowSrc := writeLegacySource(t, items)
	overflowDir := t.TempDir()
	rep, err := ImportLegacy(context.Background(), LegacyImportOptions{
		SourceDir: overflowSrc, TargetDir: overflowDir, Apply: true, AllowSharedLegacy: true,
	})
	if err == nil || !rep.Overflow {
		t.Fatalf("overflow import err=%v report=%+v", err, rep)
	}
	if _, err := os.Stat(filepath.Join(overflowDir, legacyDir)); !os.IsNotExist(err) {
		t.Fatalf("overflow import promoted a partial collection: %v", err)
	}
}

func TestLegacyImportKeepsExistingTargetAndPrivateScopes(t *testing.T) {
	first := variantSticker(t, 71)
	dir, _ := importFixture(t, []legacyFixtureItem{{WebP: first}})
	s := openStoreAt(t, dir)
	ctx := context.Background()
	priv := variantSticker(t, 72)
	if err := s.Capture(ctx, chatA, priv); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(dir, legacyDir, legacyManifestName))
	if err != nil {
		t.Fatal(err)
	}

	second := writeLegacySource(t, []legacyFixtureItem{{WebP: variantSticker(t, 73)}})
	if _, err := ImportLegacy(context.Background(), LegacyImportOptions{
		SourceDir: second, TargetDir: dir, Apply: true, AllowSharedLegacy: true,
	}); err == nil {
		t.Fatal("import overwrote a different existing legacy collection")
	}
	after, err := os.ReadFile(filepath.Join(dir, legacyDir, legacyManifestName))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("existing manifest changed err=%v", err)
	}
	if got, err := s.Sticker(ctx, chatA, sha256Hex(priv)); err != nil || !bytes.Equal(got, priv) {
		t.Fatalf("private sticker disturbed: %v", err)
	}
}

func TestLegacyImportRerunIsNoop(t *testing.T) {
	webp := variantSticker(t, 81)
	src := writeLegacySource(t, []legacyFixtureItem{{WebP: webp}})
	dir := t.TempDir()
	opts := LegacyImportOptions{SourceDir: src, TargetDir: dir, Apply: true, AllowSharedLegacy: true}
	if rep, err := ImportLegacy(context.Background(), opts); err != nil || !rep.Applied {
		t.Fatalf("first apply = %+v err=%v", rep, err)
	}
	before, err := os.ReadFile(filepath.Join(dir, legacyDir, legacyManifestName))
	if err != nil {
		t.Fatal(err)
	}
	rep, err := ImportLegacy(context.Background(), opts)
	if err != nil || !rep.Unchanged || rep.Applied {
		t.Fatalf("rerun = %+v err=%v", rep, err)
	}
	after, err := os.ReadFile(filepath.Join(dir, legacyDir, legacyManifestName))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("manifest changed on rerun err=%v", err)
	}
}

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
	dir, rep := importFixture(t, []legacyFixtureItem{
		{WebP: enabled, Emoji: "🦏"},
		{WebP: disabled, Emoji: "🚫", Disabled: true},
	})
	if rep.Imported != 2 || rep.ImportedDisabled != 1 {
		t.Fatalf("report = %+v", rep)
	}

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

	dir, rep := importFixture(t, []legacyFixtureItem{
		{WebP: enabled, Emoji: "🦏"},
		{WebP: disabled, Emoji: "🚫", Disabled: true, HasAudio: true, Audio: legacyAudio, AudioMS: 1200},
	})
	if rep.Imported != 2 || rep.ImportedDisabled != 1 {
		t.Fatalf("report = %+v", rep)
	}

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
