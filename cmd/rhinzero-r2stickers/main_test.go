package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// ── fixtures ───────────────────────────────────────────────────────────────

func fixtureWebP(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "media", "sticker", "testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return raw
}

func fakeOpus() []byte {
	b := append([]byte("OggS\x00\x02"), bytes.Repeat([]byte{0}, 8)...)
	b = append(b, []byte("OpusHead")...)
	return append(b, bytes.Repeat([]byte{1}, 32)...)
}

type fixtureItem struct {
	Hash        string
	WebP        []byte
	NoIndex     bool
	NoPack      bool
	Disabled    bool
	Active      *bool
	HasAudio    bool
	Audio       []byte
	StickerPath string
	AudioPath   string
	Emoji       string
}

func writeSource(t *testing.T, items []fixtureItem) string {
	t.Helper()
	idx := make([]map[string]any, 0, len(items))
	packItems := make([]map[string]any, 0, len(items))
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "files"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		hash := item.Hash
		if hash == "" {
			hash = sha256Hex(item.WebP)
		}
		localRel := "files/" + hash + ".webp"
		if item.StickerPath != "" {
			localRel = item.StickerPath
		}
		if item.WebP != nil {
			path := filepath.Join(root, filepath.FromSlash(localRel))
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, item.WebP, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if !item.NoIndex {
			e := map[string]any{"hash": hash, "file": localRel, "path": localRel, "active": item.Active == nil || *item.Active}
			if item.Active != nil {
				e["active"] = *item.Active
			}
			if item.Disabled {
				e["disabled"] = true
			}
			if item.HasAudio {
				e["hasAudio"] = true
				e["audioFile"] = "files/" + hash + ".audio.ogg"
			}
			idx = append(idx, e)
		}
		pi := map[string]any{"hash": hash, "emoji": item.Emoji, "active": item.Active == nil || *item.Active, "disabled": item.Disabled}
		if item.Active != nil {
			pi["active"] = *item.Active
		}
		if !item.NoPack {
			packItems = append(packItems, pi)
		}
		if item.HasAudio && item.Audio != nil {
			audioRel := "files/" + hash + ".audio.ogg"
			if item.AudioPath != "" {
				audioRel = item.AudioPath
			}
			path := filepath.Join(root, filepath.FromSlash(audioRel))
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, item.Audio, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	writeJSONFixture(t, filepath.Join(root, "index.json"), map[string]any{"stickers": idx})
	writeJSONFixture(t, filepath.Join(root, "packs.json"), map[string]any{"packs": []any{map[string]any{
		"id": "rhinzu-default-pack", "uuid": "11111111-2222-3333-4444-555555555555",
		"name": "legacy pack", "publisher": "rinz", "isDefault": true, "items": packItems,
	}}})
	return root
}

func writeRawSource(t *testing.T, packs []map[string]any) string {
	t.Helper()
	root := t.TempDir()
	writeJSONFixture(t, filepath.Join(root, "index.json"), map[string]any{"stickers": []any{}})
	writeJSONFixture(t, filepath.Join(root, "packs.json"), map[string]any{"packs": packs})
	return root
}

func writeJSONFixture(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

type fakeR2 struct {
	mu         sync.Mutex
	keys       []string
	objects    map[string][]byte
	gets       int
	getErr     error
	blockOnGet bool
}

func (f *fakeR2) Configured() bool { return true }

func (f *fakeR2) ListPrefix(ctx context.Context, prefix string, maxKeys, maxPages int) ([]string, error) {
	return append([]string(nil), f.keys...), nil
}

func (f *fakeR2) GetObject(ctx context.Context, key string, maxBytes int64) ([]byte, error) {
	f.mu.Lock()
	f.gets++
	f.mu.Unlock()
	if f.blockOnGet {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if f.getErr != nil {
		return nil, f.getErr
	}
	data, ok := f.objects[key]
	if !ok {
		return nil, errors.New("missing")
	}
	return append([]byte(nil), data...), nil
}

func testOptions(src, out string, download bool) options {
	return options{
		SourceDir: src, OutDir: out, Prefix: "stickers/",
		MaxObjects: 2000, MaxPages: 5, Workers: 1, Download: download,
	}
}

func readEmittedIndex(t *testing.T, dir string) []emittedEntry {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var wrapper struct {
		Stickers []emittedEntry `json:"stickers"`
	}
	if err := json.Unmarshal(raw, &wrapper); err != nil {
		t.Fatalf("index.json: %v", err)
	}
	return wrapper.Stickers
}

// ── tests ──────────────────────────────────────────────────────────────────

func TestStagingRestoresR2OnlyAndPreservesOrder(t *testing.T) {
	a := fixtureWebP(t, "fixtures-vp8.webp")
	b := fixtureWebP(t, "fixtures-vp8l.webp")
	c := fixtureWebP(t, "fixtures-v1-output.webp")
	ha, hb, hc := sha256Hex(a), sha256Hex(b), sha256Hex(c)
	src := writeSource(t, []fixtureItem{
		{Hash: ha, WebP: a, Emoji: "\U0001F600"},
		{Hash: hb, WebP: b, Disabled: true},
		{Hash: hc, NoIndex: true, NoPack: true},
	})
	before := snapshotTree(t, src)
	fake := &fakeR2{keys: []string{"stickers/" + hc + ".webp"}, objects: map[string][]byte{"stickers/" + hc + ".webp": c}}
	out := filepath.Join(t.TempDir(), "stage")

	rep, err := run(context.Background(), testOptions(src, out, true), fake, "")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !rep.Complete {
		t.Fatalf("staging incomplete: %+v", rep)
	}
	if rep.LocalCopied != 2 || rep.DownloadedWebP != 1 || rep.DisabledPreserved != 1 {
		t.Fatalf("counts = %+v", rep)
	}
	if rep.RestoredIndexAdded != 1 || rep.PackItemsAdded != 1 {
		t.Fatalf("restore counts = %+v", rep)
	}
	for _, h := range []string{ha, hb, hc} {
		if _, err := os.Stat(filepath.Join(out, "files", h+".webp")); err != nil {
			t.Fatalf("missing staged %s: %v", h, err)
		}
	}
	if _, err := os.Stat(filepath.Join(out, partialMarker)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf(".partial marker should be cleared, stat err=%v", err)
	}

	idx := readEmittedIndex(t, out)
	if len(idx) != 3 || idx[0].Hash != ha || idx[1].Hash != hb || idx[2].Hash != hc {
		t.Fatalf("index order/rows = %+v", idx)
	}
	if !idx[2].RestoredFromR2 || idx[2].CreatedAt != restoredAt || idx[2].Active == nil || !*idx[2].Active {
		t.Fatalf("restored row = %+v", idx[2])
	}
	if idx[0].Path != "files/"+ha+".webp" || idx[1].Disabled != true {
		t.Fatalf("source rows not preserved: %+v", idx)
	}

	var packs emittedPacks
	raw, err := os.ReadFile(filepath.Join(out, "packs.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &packs); err != nil {
		t.Fatal(err)
	}
	items := packs.Packs[0].Items
	if len(items) != 3 || items[0].Hash != ha || items[1].Hash != hb || items[2].Hash != hc {
		t.Fatalf("pack order/rows = %+v", items)
	}
	if !items[1].Disabled {
		t.Fatal("disabled pack item flag lost")
	}
	if items[2].Emoji != defaultEmoji {
		t.Fatalf("restored emoji = %q, want default", items[2].Emoji)
	}
	if got := snapshotTree(t, src); got != before {
		t.Fatal("source snapshot changed")
	}
}

func TestLocalHashMismatchFallsBackToR2(t *testing.T) {
	correct := fixtureWebP(t, "fixtures-vp8.webp")
	wrong := fixtureWebP(t, "fixtures-vp8l.webp")
	h := sha256Hex(correct)
	src := writeSource(t, []fixtureItem{{Hash: h, WebP: wrong}})
	fake := &fakeR2{keys: []string{"stickers/" + h + ".webp"}, objects: map[string][]byte{"stickers/" + h + ".webp": correct}}
	out := filepath.Join(t.TempDir(), "stage")

	rep, err := run(context.Background(), testOptions(src, out, true), fake, "")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if rep.LocalCopied != 0 || rep.DownloadedWebP != 1 || rep.HashMismatch != 0 {
		t.Fatalf("counts = %+v", rep)
	}
	got, err := os.ReadFile(filepath.Join(out, "files", h+".webp"))
	if err != nil || !bytes.Equal(got, correct) {
		t.Fatalf("staged bytes wrong (err=%v)", err)
	}
}

func TestLocalHashMismatchWithoutR2Fails(t *testing.T) {
	correct := fixtureWebP(t, "fixtures-vp8.webp")
	wrong := fixtureWebP(t, "fixtures-vp8l.webp")
	h := sha256Hex(correct)
	src := writeSource(t, []fixtureItem{{Hash: h, WebP: wrong}})
	out := filepath.Join(t.TempDir(), "stage")

	rep, err := run(context.Background(), testOptions(src, out, true), &fakeR2{}, "")
	if err == nil {
		t.Fatal("staging with zero materialized WebP reported success")
	}
	if rep.HashMismatch != 1 || rep.Complete {
		t.Fatalf("report = %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(out, "index.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("index.json must not be promoted, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(out, partialMarker)); err != nil {
		t.Fatalf(".partial marker missing: %v", err)
	}
}

func TestOutDirNonEmptyRefused(t *testing.T) {
	webp := fixtureWebP(t, "fixtures-vp8.webp")
	h := sha256Hex(webp)
	src := writeSource(t, []fixtureItem{{Hash: h, WebP: webp}})
	out := t.TempDir()
	if err := os.WriteFile(filepath.Join(out, "existing.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := &fakeR2{}
	if _, err := run(context.Background(), testOptions(src, out, true), fake, ""); err == nil {
		t.Fatal("non-empty out-dir accepted")
	}
	if fake.gets != 0 {
		t.Fatalf("download started before out-dir validation: %d gets", fake.gets)
	}
	if _, err := os.Stat(filepath.Join(out, "existing.txt")); err != nil {
		t.Fatalf("existing out-dir content was disturbed: %v", err)
	}
}

func TestPackDefaultAmbiguityRefused(t *testing.T) {
	both := writeRawSource(t, []map[string]any{
		{"id": "a", "uuid": "a", "isDefault": true, "items": []any{}},
		{"id": "b", "uuid": "b", "isDefault": true, "items": []any{}},
	})
	if _, err := run(context.Background(), testOptions(both, "", false), &fakeR2{}, ""); err == nil {
		t.Fatal("two default packs accepted")
	}
	none := writeRawSource(t, []map[string]any{
		{"id": "a", "uuid": "a", "items": []any{}},
		{"id": "b", "uuid": "b", "items": []any{}},
	})
	if _, err := run(context.Background(), testOptions(none, "", false), &fakeR2{}, ""); err == nil {
		t.Fatal("ambiguous no-default pack source accepted")
	}
}

func TestContextCancelLeavesNoPromotedOutput(t *testing.T) {
	webp := fixtureWebP(t, "fixtures-vp8.webp")
	h := sha256Hex(webp)
	src := writeSource(t, []fixtureItem{{Hash: h, NoIndex: true}})
	fake := &fakeR2{keys: []string{"stickers/" + h + ".webp"}, objects: map[string][]byte{"stickers/" + h + ".webp": webp}, blockOnGet: true}
	out := filepath.Join(t.TempDir(), "stage")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	rep, err := run(ctx, testOptions(src, out, true), fake, "")
	if err == nil {
		t.Fatal("canceled staging reported success")
	}
	if rep.Complete {
		t.Fatal("canceled staging claimed complete")
	}
	if _, err := os.Stat(filepath.Join(out, "index.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("index.json promoted after cancel, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "packs.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("packs.json promoted after cancel, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(out, partialMarker)); err != nil {
		t.Fatalf(".partial marker missing: %v", err)
	}
}

func TestAudioWithoutFFmpegIsSoundPending(t *testing.T) {
	webp := fixtureWebP(t, "fixtures-vp8.webp")
	h := sha256Hex(webp)
	src := writeSource(t, []fixtureItem{{Hash: h, WebP: webp, HasAudio: true, Audio: fakeOpus()}})
	out := filepath.Join(t.TempDir(), "stage")

	rep, err := run(context.Background(), testOptions(src, out, true), &fakeR2{}, "")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if rep.SoundStaged != 0 || rep.SoundPending != 1 || !rep.Complete {
		t.Fatalf("report = %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(out, "legacy-sounds.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy-sounds.json written without ffmpeg metadata, stat err=%v", err)
	}
	idx := readEmittedIndex(t, out)
	if len(idx) != 1 || !idx[0].HasAudio || idx[0].AudioFile != "files/"+h+".audio.ogg" {
		t.Fatalf("audio index row = %+v", idx)
	}
}

func TestLongSourceAudioTrimsToTenSeconds(t *testing.T) {
	ffmpeg := resolveFFmpeg("")
	if ffmpeg == "" {
		t.Skip("ffmpeg not available; long audio trim not exercised")
	}
	gen := exec.Command(ffmpeg, "-nostdin", "-v", "error", "-f", "lavfi",
		"-i", "sine=frequency=330:duration=10.4", "-c:a", "libopus", "-f", "ogg", "pipe:1")
	audio, err := gen.Output()
	if err != nil || len(audio) == 0 {
		t.Skipf("cannot generate a long Opus fixture: %v", err)
	}
	webp := fixtureWebP(t, "fixtures-vp8.webp")
	h := sha256Hex(webp)
	src := writeSource(t, []fixtureItem{{Hash: h, WebP: webp, HasAudio: true, Audio: audio}})
	out := filepath.Join(t.TempDir(), "stage")
	rep, err := run(context.Background(), testOptions(src, out, true), &fakeR2{}, ffmpeg)
	if err != nil || !rep.Complete || rep.SoundStaged != 1 {
		t.Fatalf("long audio report=%+v err=%v", rep, err)
	}
	raw, err := os.ReadFile(filepath.Join(out, "legacy-sounds.json"))
	if err != nil {
		t.Fatal(err)
	}
	var sounds map[string]soundSpec
	if err := json.Unmarshal(raw, &sounds); err != nil {
		t.Fatal(err)
	}
	if got := sounds[h].DurationMS; got < 9999 || got > 10000 {
		t.Fatalf("long audio duration = %dms, want the 10s ceiling", got)
	}
}

func TestCorruptLocalAudioFallsBackToR2(t *testing.T) {
	ffmpeg := resolveFFmpeg("")
	if ffmpeg == "" {
		t.Skip("ffmpeg not available; audio decode fallback not exercised")
	}
	gen := exec.Command(ffmpeg, "-nostdin", "-v", "error", "-f", "lavfi",
		"-i", "sine=frequency=220:duration=0.4", "-c:a", "libopus", "-f", "ogg", "pipe:1")
	audio, err := gen.Output()
	if err != nil || len(audio) == 0 {
		t.Skipf("cannot generate an Opus fixture: %v", err)
	}
	webp := fixtureWebP(t, "fixtures-vp8.webp")
	h := sha256Hex(webp)
	src := writeSource(t, []fixtureItem{{Hash: h, WebP: webp, HasAudio: true, Audio: fakeOpus()}})
	out := filepath.Join(t.TempDir(), "stage")
	key := "stickers/" + h + ".audio.ogg"
	fake := &fakeR2{keys: []string{key}, objects: map[string][]byte{key: audio}}
	rep, err := run(context.Background(), testOptions(src, out, true), fake, ffmpeg)
	if err != nil || !rep.Complete || rep.SoundStaged != 1 || rep.DownloadedAudio != 1 {
		t.Fatalf("corrupt local audio report=%+v err=%v", rep, err)
	}
}

func TestAudioWithFFmpegStagesSound(t *testing.T) {
	ffmpeg := resolveFFmpeg("")
	if ffmpeg == "" {
		t.Skip("ffmpeg not available; sound metadata path not exercised")
	}
	gen := exec.Command(ffmpeg, "-nostdin", "-v", "error", "-f", "lavfi",
		"-i", "sine=frequency=440:duration=0.5", "-c:a", "libopus", "-f", "ogg", "pipe:1")
	audio, err := gen.Output()
	if err != nil || len(audio) == 0 {
		t.Skipf("cannot generate an Opus fixture with this ffmpeg: %v", err)
	}
	webp := fixtureWebP(t, "fixtures-vp8.webp")
	h := sha256Hex(webp)
	src := writeSource(t, []fixtureItem{{Hash: h, WebP: webp, HasAudio: true, Audio: audio}})
	out := filepath.Join(t.TempDir(), "stage")

	rep, err := run(context.Background(), testOptions(src, out, true), &fakeR2{}, ffmpeg)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !rep.Complete || rep.SoundStaged != 1 || rep.SoundPending != 0 {
		t.Fatalf("report = %+v", rep)
	}
	raw, err := os.ReadFile(filepath.Join(out, "legacy-sounds.json"))
	if err != nil {
		t.Fatal(err)
	}
	var sounds map[string]soundSpec
	if err := json.Unmarshal(raw, &sounds); err != nil {
		t.Fatal(err)
	}
	spec, ok := sounds[h]
	if !ok || spec.DurationMS < 1 || spec.DurationMS > 10000 || spec.File != "files/"+h+".audio.ogg" {
		t.Fatalf("sound spec = %+v", spec)
	}
	wave, err := base64.StdEncoding.DecodeString(spec.Waveform)
	if err != nil || len(wave) != 64 {
		t.Fatalf("waveform = %d bytes, err=%v", len(wave), err)
	}
}

func TestDryRunListsWithoutDownloadOrWrites(t *testing.T) {
	webp := fixtureWebP(t, "fixtures-vp8.webp")
	h := sha256Hex(webp)
	r2webp := fixtureWebP(t, "fixtures-v1-output.webp")
	h2 := sha256Hex(r2webp)
	src := writeSource(t, []fixtureItem{
		{Hash: h, WebP: webp},
		{Hash: h2, NoIndex: true},
	})
	fake := &fakeR2{keys: []string{"stickers/" + h2 + ".webp"}, objects: map[string][]byte{"stickers/" + h2 + ".webp": r2webp}, getErr: errors.New("must not be called")}
	out := filepath.Join(t.TempDir(), "never-created")

	rep, err := run(context.Background(), testOptions(src, out, false), fake, "")
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !rep.DryRun || rep.LocalCopied != 1 || rep.DownloadedWebP != 1 || rep.ListedWebP != 1 {
		t.Fatalf("report = %+v", rep)
	}
	if fake.gets != 0 {
		t.Fatalf("dry run performed %d GETs", fake.gets)
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry run created the out-dir, stat err=%v", err)
	}
	if !rep.Complete {
		t.Fatalf("dry run should project a complete staging: %+v", rep)
	}
}

func TestSourcePathTraversalIgnored(t *testing.T) {
	webp := fixtureWebP(t, "fixtures-vp8.webp")
	h := sha256Hex(webp)
	src := writeSource(t, []fixtureItem{{Hash: h, StickerPath: "../outside.webp"}})
	out := filepath.Join(t.TempDir(), "stage")
	rep, err := run(context.Background(), testOptions(src, out, true), &fakeR2{}, "")
	if err == nil {
		t.Fatal("source row with an escaping path and no R2 copy reported success")
	}
	if rep.MissingR2 != 1 {
		t.Fatalf("report = %+v", rep)
	}
}

// snapshotTree hashes file names+bytes so a test can prove a directory was not
// modified by the staging tool.
func snapshotTree(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if info.IsDir() {
			b.WriteString(rel + "/\n")
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		b.WriteString(rel + ":" + hex.EncodeToString(sum[:]) + "\n")
		return nil
	})
	if err != nil {
		t.Fatalf("walk source: %v", err)
	}
	return b.String()
}
func TestReportRefusesExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.json")
	original := []byte("source index")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeReportExclusive(path, []byte("report")); err == nil {
		t.Fatal("report overwrote an existing file")
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(original) {
		t.Fatalf("existing file changed: %v", err)
	}
	if err := writeReportExclusive(filepath.Join(t.TempDir(), "report.json"), []byte("{}")); err != nil {
		t.Fatalf("new report: %v", err)
	}
}
