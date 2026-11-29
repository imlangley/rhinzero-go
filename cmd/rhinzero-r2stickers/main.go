// rhinzero-r2stickers materializes the complete v1 sticker archive from R2 into
// a v1-compatible staging directory for cmd/rhinzero-packimport.
//
// DRY RUN is the default: it lists R2 and reports what is local vs R2-only.
// -download writes files/<hash>.webp, files/<hash>.audio.ogg, index.json,
// packs.json and legacy-sounds.json. The v1 pool snapshot is read-only; the
// output directory must be new or empty and is never overwritten. Credentials,
// signed URLs, source provenance and per-key names are never logged or emitted.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
	"github.com/imlangley/rhinzero-go/internal/media/r2"
)

const (
	maxStickerBytes = 1 << 20
	maxSoundBytes   = 2 << 20
	maxPCMBytes     = 320000 // 10s of 16 kHz mono s16le
	maxObjectsHard  = 5000
	maxPagesHard    = 40
	maxWorkersHard  = 4
	defaultEmoji    = "\U0001F98F" // pack.defaultEmoji
	restoredAt      = "1970-01-01T00:00:00.000Z"
	partialMarker   = ".partial"
)

// r2Reader is the narrow read surface this tool needs; *r2.Client implements it.
type r2Reader interface {
	Configured() bool
	ListPrefix(ctx context.Context, prefix string, maxKeys, maxPages int) ([]string, error)
	GetObject(ctx context.Context, key string, maxBytes int64) ([]byte, error)
}

type options struct {
	SourceDir  string
	OutDir     string
	EnvFile    string
	FFmpeg     string
	Prefix     string
	MaxObjects int
	MaxPages   int
	Workers    int
	Report     string
	Download   bool
}

func main() {
	os.Exit(mainExit(os.Args[1:], os.Stdout, os.Stderr))
}

func mainExit(args []string, stdout, stderr io.Writer) int {
	opts, err := parseFlags(args, stderr)
	if err != nil {
		return 2
	}
	if err := config.LoadDotEnvFile(opts.EnvFile); err != nil {
		fmt.Fprintf(stderr, "rhinzero-r2stickers: %v\n", err)
		return 1
	}
	if opts.FFmpeg == "" {
		opts.FFmpeg = resolveFFmpeg("") // after .env so FFMPEG_BINARY is honored
	}
	env := config.LoadEnv(os.LookupEnv)
	if !r2.Configured(env) {
		fmt.Fprintln(stderr, "rhinzero-r2stickers: R2 is not configured (R2_ENABLED and R2_* credentials are required)")
		return 1
	}
	client := r2.New(env)
	defer client.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	rep, err := run(ctx, opts, client, opts.FFmpeg)
	if data, jerr := json.MarshalIndent(rep, "", "  "); jerr == nil {
		data = append(data, '\n')
		_ = writeFileAtomic(opts.Report, data)
		_, _ = stdout.Write(data)
	}
	if err != nil {
		fmt.Fprintf(stderr, "rhinzero-r2stickers: %v\n", err)
		return 1
	}
	if !rep.Complete {
		fmt.Fprintln(stderr, "rhinzero-r2stickers: staging is INCOMPLETE (see report)")
		return 1
	}
	return 0
}

func parseFlags(args []string, stderr io.Writer) (options, error) {
	fs := flag.NewFlagSet("rhinzero-r2stickers", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o options
	var dryRun bool
	fs.StringVar(&o.SourceDir, "source-dir", "", "read-only v1 pool snapshot (index.json, packs.json, files/)")
	fs.StringVar(&o.OutDir, "out-dir", "", "new or empty staging directory; required with -download")
	fs.StringVar(&o.EnvFile, "env-file", ".env", "operator env file (read by config.LoadDotEnvFile)")
	fs.StringVar(&o.FFmpeg, "ffmpeg", "", "ffmpeg binary (default FFMPEG_BINARY, then ffmpeg)")
	fs.StringVar(&o.Prefix, "prefix", "stickers/", "R2 key prefix holding <sha256>.webp / <sha256>.audio.ogg")
	fs.IntVar(&o.MaxObjects, "max-objects", 2000, "hard cap on listed archive objects")
	fs.IntVar(&o.MaxPages, "max-pages", 20, "ListObjectsV2 page cap")
	fs.IntVar(&o.Workers, "workers", 2, "concurrent download workers (1..4)")
	fs.StringVar(&o.Report, "report", "", "write the aggregate JSON report to this file")
	fs.BoolVar(&o.Download, "download", false, "materialize files and JSON (default: list/report only)")
	fs.BoolVar(&dryRun, "dry-run", false, "explicit dry run (default when -download is absent)")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if dryRun && o.Download {
		return o, errors.New("-dry-run and -download are mutually exclusive")
	}
	if strings.TrimSpace(o.SourceDir) == "" {
		return o, errors.New("-source-dir is required")
	}
	if o.Download && strings.TrimSpace(o.OutDir) == "" {
		return o, errors.New("-out-dir is required with -download")
	}
	if o.MaxObjects <= 0 || o.MaxObjects > maxObjectsHard {
		return o, fmt.Errorf("-max-objects must be 1..%d", maxObjectsHard)
	}
	if o.MaxPages <= 0 || o.MaxPages > maxPagesHard {
		return o, fmt.Errorf("-max-pages must be 1..%d", maxPagesHard)
	}
	if o.Workers <= 0 || o.Workers > maxWorkersHard {
		return o, fmt.Errorf("-workers must be 1..%d", maxWorkersHard)
	}
	o.Prefix = strings.TrimSpace(o.Prefix)
	if o.Prefix == "" {
		o.Prefix = "stickers/"
	}
	if !strings.HasSuffix(o.Prefix, "/") {
		o.Prefix += "/"
	}
	if o.Prefix != "stickers/" {
		return o, errors.New("-prefix must be stickers/ (the only read namespace)")
	}
	o.FFmpeg = strings.TrimSpace(o.FFmpeg)
	return o, nil
}

// resolveFFmpeg prefers the flag, then FFMPEG_BINARY, then PATH. An empty
// result means audio metadata is unavailable: the tool reports sound_pending,
// it never fabricates duration or a zero waveform.
func resolveFFmpeg(flagValue string) string {
	candidate := strings.TrimSpace(flagValue)
	if candidate == "" {
		candidate = strings.TrimSpace(os.Getenv("FFMPEG_BINARY"))
	}
	if candidate == "" {
		candidate = "ffmpeg"
	}
	if p, err := exec.LookPath(candidate); err == nil {
		return p
	}
	return ""
}

// ── staging report ─────────────────────────────────────────────────────────

type stagingReport struct {
	DryRun             bool  `json:"dry_run"`
	Complete           bool  `json:"complete"`
	ListedWebP         int   `json:"listed_webp"`
	ListedAudio        int   `json:"listed_audio"`
	LocalCopied        int   `json:"local_copied"`
	DownloadedWebP     int   `json:"downloaded_webp"`
	DownloadedAudio    int   `json:"downloaded_audio"`
	MissingR2          int   `json:"missing_r2"`
	InvalidWebP        int   `json:"invalid_webp"`
	HashMismatch       int   `json:"hash_mismatch"`
	SoundStaged        int   `json:"sound_staged"`
	SoundPending       int   `json:"sound_pending"`
	DisabledPreserved  int   `json:"disabled_preserved"`
	RestoredIndexAdded int   `json:"restored_index_added"`
	PackItemsAdded     int   `json:"pack_items_added"`
	BytesTotal         int64 `json:"bytes_total"`
}

// ── v1 source snapshot ─────────────────────────────────────────────────────

type sourceIndexEntry struct {
	Hash      string `json:"hash"`
	File      string `json:"file"`
	Path      string `json:"path"`
	FilePath  string `json:"filePath"`
	FileName  string `json:"fileName"`
	R2Key     string `json:"r2Key"`
	HasAudio  bool   `json:"hasAudio"`
	AudioFile string `json:"audioFile"`
	AudioPath string `json:"audioPath"`
	CreatedAt string `json:"createdAt"`
	Active    *bool  `json:"active"`
	Disabled  bool   `json:"disabled"`
}

func (e sourceIndexEntry) stickerPath() string {
	for _, p := range []string{e.Path, e.FilePath, e.File, e.FileName} {
		if strings.TrimSpace(p) != "" {
			return p
		}
	}
	return ""
}

func (e sourceIndexEntry) soundPath() string {
	for _, p := range []string{e.AudioPath, e.AudioFile} {
		if strings.TrimSpace(p) != "" {
			return p
		}
	}
	return ""
}

type sourcePackItem struct {
	Hash       string `json:"hash"`
	Emoji      string `json:"emoji"`
	IsAnimated bool   `json:"isAnimated"`
	Active     *bool  `json:"active"`
	Disabled   bool   `json:"disabled"`
}

type sourcePack struct {
	ID        string           `json:"id"`
	UUID      string           `json:"uuid"`
	Name      string           `json:"name"`
	Publisher string           `json:"publisher"`
	IsDefault bool             `json:"isDefault"`
	Items     []sourcePackItem `json:"items"`
}

type sourcePacks struct {
	Packs []sourcePack `json:"packs"`
}

type sourceSnapshot struct {
	root       *os.Root
	index      []sourceIndexEntry
	byHash     map[string]sourceIndexEntry
	wrapper    bool
	packs      []sourcePack
	defaultIdx int
}

func loadSource(dir string) (sourceSnapshot, error) {
	var snap sourceSnapshot
	root, err := os.OpenRoot(dir)
	if err != nil {
		return snap, fmt.Errorf("open source-dir: %w", err)
	}
	snap.root = root

	raw, err := readRootFile(root, "index.json", 8<<20)
	if err != nil {
		_ = root.Close()
		return snap, fmt.Errorf("read source index.json: %w", err)
	}
	snap.wrapper = bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{"))
	var entries []sourceIndexEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		var w struct {
			Stickers []sourceIndexEntry `json:"stickers"`
		}
		if werr := json.Unmarshal(raw, &w); werr != nil {
			_ = root.Close()
			return snap, errors.New("source index.json is not a v1 sticker index")
		}
		entries = w.Stickers
	}
	snap.byHash = make(map[string]sourceIndexEntry, len(entries))
	for _, e := range entries {
		if !isHash(e.Hash) {
			continue
		}
		if _, dup := snap.byHash[e.Hash]; dup {
			continue
		}
		snap.byHash[e.Hash] = e
		snap.index = append(snap.index, e)
	}

	rawPacks, err := readRootFile(root, "packs.json", 8<<20)
	if err != nil {
		_ = root.Close()
		return snap, fmt.Errorf("read source packs.json: %w", err)
	}
	var pf sourcePacks
	if err := json.Unmarshal(rawPacks, &pf); err != nil {
		_ = root.Close()
		return snap, errors.New("source packs.json is not a v1 pack file")
	}
	snap.packs = pf.Packs
	idx, err := chooseDefaultPack(snap.packs)
	if err != nil {
		_ = root.Close()
		return snap, err
	}
	snap.defaultIdx = idx
	return snap, nil
}

func (s sourceSnapshot) close() {
	if s.root != nil {
		_ = s.root.Close()
	}
}

// chooseDefaultPack mirrors pack.ImportLegacy: exactly one explicit default
// (isDefault or the v1 default id), or the only pack. Anything ambiguous is an
// error rather than an invented merge target.
func chooseDefaultPack(packs []sourcePack) (int, error) {
	var defaults []int
	for i, p := range packs {
		if p.IsDefault || p.ID == "rhinzu-default-pack" {
			defaults = append(defaults, i)
		}
	}
	switch {
	case len(defaults) == 1:
		return defaults[0], nil
	case len(defaults) > 1:
		return 0, fmt.Errorf("source has %d default packs; refusing to merge", len(defaults))
	case len(packs) == 1:
		return 0, nil
	case len(packs) == 0:
		return 0, errors.New("source packs.json has no packs")
	default:
		return 0, errors.New("source has no default pack")
	}
}

func isHash(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func readRootFile(root *os.Root, rel string, max int64) ([]byte, error) {
	name, err := safeSourcePath(rel)
	if err != nil {
		return nil, err
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > max {
		return nil, errors.New("source entry has an invalid size")
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != info.Size() || int64(len(data)) > max {
		return nil, errors.New("source entry changed during read")
	}
	return data, nil
}

func safeSourcePath(rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	if rel == "" || strings.ContainsRune(rel, 0) {
		return "", errors.New("invalid source path")
	}
	name := filepath.Clean(filepath.FromSlash(rel))
	if name == "." || filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, ".."+string(os.PathSeparator)) {
		return "", errors.New("source path escapes its root")
	}
	return name, nil
}

// ── materializer ───────────────────────────────────────────────────────────

type soundSpec struct {
	File       string `json:"file"`
	DurationMS uint32 `json:"durationMS"`
	Waveform   string `json:"waveform"`
}

type itemOutcome struct {
	hash         string
	webpOK       bool
	localWebP    bool
	r2WebP       bool
	webpBytes    int
	animated     bool
	invalidWebP  bool
	hashMismatch bool
	audioNeeded  bool
	audioOK      bool
	r2Audio      bool
	audioBytes   int
	sound        *soundSpec
}

type materializer struct {
	src       r2Reader
	snap      sourceSnapshot
	outFiles  string // "" in dry run
	webpKeys  map[string]string
	audioKeys map[string]string
	ffmpeg    string
	mu        sync.Mutex
	writeErr  error
}

func (m *materializer) process(ctx context.Context, hash string) itemOutcome {
	out := itemOutcome{hash: hash}
	entry, hasEntry := m.snap.byHash[hash]

	localStatus := "missing"
	if raw := m.firstLocal(hasEntry, entry.stickerPath(), "files/"+hash+".webp", maxStickerBytes); raw != nil {
		animated, err := validateWebP(raw)
		switch {
		case err != nil:
			localStatus = "invalid"
		case sha256Hex(raw) != hash:
			localStatus = "mismatch"
		default:
			localStatus = "ok"
			out.webpOK, out.localWebP = true, true
			out.webpBytes = len(raw)
			out.animated = animated
			m.writeFile(hash+".webp", raw)
		}
	}

	if !out.webpOK {
		if key, ok := m.webpKeys[hash]; ok {
			if raw, err := m.src.GetObject(ctx, key, maxStickerBytes); err == nil {
				animated, verr := validateWebP(raw)
				switch {
				case verr != nil:
					out.invalidWebP = true
				case sha256Hex(raw) != hash:
					out.hashMismatch = true
				default:
					out.webpOK, out.r2WebP = true, true
					out.webpBytes = len(raw)
					out.animated = animated
					m.writeFile(hash+".webp", raw)
				}
			}
		} else {
			switch localStatus {
			case "invalid":
				out.invalidWebP = true
			case "mismatch":
				out.hashMismatch = true
			}
		}
	}

	audioKey, audioListed := m.audioKeys[hash]
	out.audioNeeded = audioListed || (hasEntry && (entry.HasAudio || entry.soundPath() != ""))
	if !out.audioNeeded {
		return out
	}
	audio := m.firstLocal(hasEntry, entry.soundPath(), "files/"+hash+".audio.ogg", maxSoundBytes)
	if len(audio) > 0 && !isOpusOgg(audio) {
		audio = nil
	}
	// A local file can be a truncated header that still starts with OggS/OpusHead.
	// With ffmpeg available, validate/decode before trusting it; otherwise fall
	// back to the archived copy.
	var sound *soundSpec
	if len(audio) > 0 && out.webpOK && m.ffmpeg != "" {
		ms, wave, err := probeOpus(ctx, m.ffmpeg, audio)
		if err == nil {
			sound = &soundSpec{File: "files/" + hash + ".audio.ogg", DurationMS: ms, Waveform: wave}
		} else {
			audio = nil
		}
	}
	if len(audio) == 0 && audioListed {
		if raw, err := m.src.GetObject(ctx, audioKey, maxSoundBytes); err == nil && isOpusOgg(raw) {
			audio, out.r2Audio = raw, true
			if out.webpOK && m.ffmpeg != "" {
				if ms, wave, perr := probeOpus(ctx, m.ffmpeg, audio); perr == nil {
					sound = &soundSpec{File: "files/" + hash + ".audio.ogg", DurationMS: ms, Waveform: wave}
				} else {
					audio = nil
				}
			}
		}
	}
	if len(audio) == 0 {
		return out
	}
	out.audioOK = true
	out.audioBytes = len(audio)
	m.writeFile(hash+".audio.ogg", audio)
	out.sound = sound
	return out
}

func (m *materializer) firstLocal(hasEntry bool, entryPath, fallback string, max int64) []byte {
	var candidates []string
	if hasEntry && strings.TrimSpace(entryPath) != "" {
		candidates = append(candidates, entryPath)
	}
	candidates = append(candidates, fallback)
	seen := make(map[string]struct{}, len(candidates))
	for _, rel := range candidates {
		if _, dup := seen[rel]; dup {
			continue
		}
		seen[rel] = struct{}{}
		raw, err := readRootFile(m.snap.root, rel, max)
		if err == nil {
			return raw
		}
	}
	return nil
}

func (m *materializer) writeFile(name string, data []byte) {
	if m.outFiles == "" {
		return
	}
	if err := writeFileExclusive(filepath.Join(m.outFiles, name), data); err != nil {
		m.mu.Lock()
		if m.writeErr == nil {
			m.writeErr = err
		}
		m.mu.Unlock()
		fmt.Fprintf(os.Stderr, "rhinzero-r2stickers: write %s failed: %v\n", name, err)
	}
}

// probeOpus decodes bounded mono 16 kHz PCM and derives duration + the exact v1
// 64-bar waveform (commands/maker_cmds.go soundWaveform).
func probeOpus(ctx context.Context, bin string, audio []byte) (uint32, string, error) {
	tmp, err := os.CreateTemp("", "rhinzero-r2stickers-*.ogg")
	if err != nil {
		return 0, "", err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(audio); err != nil {
		_ = tmp.Close()
		return 0, "", err
	}
	if err := tmp.Close(); err != nil {
		return 0, "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "-nostdin", "-v", "error", "-i", name,
		"-t", "10", "-ac", "1", "-ar", "16000", "-f", "s16le", "-")
	pcm := &boundedBuffer{max: maxPCMBytes + 2048}
	cmd.Stdout = pcm
	cmd.Stderr = io.Discard // bounded: diagnostics are not needed and may carry paths
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return 0, "", ctx.Err()
		}
		return 0, "", fmt.Errorf("ffmpeg decode failed: %w", err)
	}
	if pcm.overflow || len(pcm.buf) == 0 {
		return 0, "", errors.New("ffmpeg output outside the 10s bound")
	}
	// Opus pre-skip/padding can add a few samples past -t 10. Truncate to the
	// exact 10s ceiling so a 10.013s source becomes a valid 10.000s sticker.
	if len(pcm.buf) > maxPCMBytes {
		pcm.buf = pcm.buf[:maxPCMBytes]
	}
	samples := len(pcm.buf) / 2
	ms := (samples*1000 + 15999) / 16000
	if ms < 1 || ms > 10000 {
		return 0, "", errors.New("ffmpeg duration outside 1..10000ms")
	}
	return uint32(ms), base64.StdEncoding.EncodeToString(soundWaveform(pcm.buf)), nil
}

type boundedBuffer struct {
	buf      []byte
	max      int
	overflow bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if len(b.buf)+len(p) > b.max {
		b.overflow = true
		return 0, errors.New("ffmpeg output exceeds bound")
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

// soundWaveform is the v1 mean-absolute amplitude normalized to 64 bars
// (internal/commands/maker_cmds.go:278-300).
func soundWaveform(pcm []byte) []byte {
	bars := make([]byte, 64)
	samples, block := len(pcm)/2, (len(pcm)/2+63)/64
	var levels [64]float64
	peak := 0.001
	for bar := range bars {
		start, end := bar*block, min((bar+1)*block, samples)
		for i := start; i < end; i++ {
			v := int32(int16(binary.LittleEndian.Uint16(pcm[2*i:])))
			if v < 0 {
				v = -v
			}
			levels[bar] += float64(v) / 32768
		}
		if end > start {
			levels[bar] /= float64(end - start)
		}
		peak = max(peak, levels[bar])
	}
	for i := range bars {
		bars[i] = byte(levels[i] / peak * 100)
	}
	return bars
}

func isOpusOgg(b []byte) bool {
	if len(b) < 16 || string(b[:4]) != "OggS" {
		return false
	}
	head := b
	if len(head) > 256 {
		head = head[:256]
	}
	return bytes.Contains(head, []byte("OpusHead"))
}

// validateWebP is pack.validateSticker's contract without the unexported pack
// helpers: a complete RIFF walk, then a bounded decode for a still image. An
// animated WebP (which x/image/webp cannot decode) is structural-only.
func validateWebP(b []byte) (bool, error) {
	if len(b) < 12 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WEBP" {
		return false, errors.New("not a WebP container")
	}
	if int64(binary.LittleEndian.Uint32(b[4:8]))+8 != int64(len(b)) {
		return false, errors.New("truncated WebP container")
	}
	animated, frame, off := false, false, 12
	for {
		if off+8 > len(b) {
			if off != len(b) {
				return false, errors.New("truncated WebP chunk header")
			}
			break
		}
		fourcc := string(b[off : off+4])
		size := int64(binary.LittleEndian.Uint32(b[off+4 : off+8]))
		next := int64(off) + 8 + size + size&1
		if next <= int64(off) || next > int64(len(b)) {
			return false, errors.New("malformed WebP chunk")
		}
		switch fourcc {
		case "ANIM", "ANMF":
			animated = true
			if fourcc == "ANMF" {
				frame = true
			}
		case "VP8 ", "VP8L":
			frame = true
		}
		off = int(next)
	}
	if !frame {
		return false, errors.New("WebP carries no frame")
	}
	if animated {
		return true, nil
	}
	if _, _, err := mediaimage.DecodeBounded(bytes.NewReader(b), int64(len(b)), 4096); err != nil {
		return false, err
	}
	return false, nil
}

// ── run ────────────────────────────────────────────────────────────────────

func run(ctx context.Context, opts options, reader r2Reader, ffmpeg string) (stagingReport, error) {
	rep := stagingReport{DryRun: !opts.Download}
	if reader == nil || !reader.Configured() {
		return rep, errors.New("R2 is not configured")
	}
	if opts.Download && strings.TrimSpace(opts.OutDir) == "" {
		return rep, errors.New("-out-dir is required with -download")
	}
	if opts.Workers <= 0 || opts.Workers > maxWorkersHard {
		return rep, fmt.Errorf("workers must be 1..%d", maxWorkersHard)
	}
	snap, err := loadSource(opts.SourceDir)
	if err != nil {
		return rep, err
	}
	defer snap.close()
	if err := ctx.Err(); err != nil {
		return rep, err
	}

	keys, err := reader.ListPrefix(ctx, opts.Prefix, 1000, opts.MaxPages)
	if err != nil {
		return rep, err
	}
	if len(keys) > opts.MaxObjects {
		return rep, fmt.Errorf("R2 lists %d objects, above -max-objects %d", len(keys), opts.MaxObjects)
	}
	webpRE := regexp.MustCompile("^" + regexp.QuoteMeta(opts.Prefix) + "([a-f0-9]{64})\\.webp$")
	audioRE := regexp.MustCompile("^" + regexp.QuoteMeta(opts.Prefix) + "([a-f0-9]{64})\\.audio\\.ogg$")
	webpKeys := make(map[string]string)
	audioKeys := make(map[string]string)
	for _, key := range keys {
		if mm := webpRE.FindStringSubmatch(key); mm != nil {
			webpKeys[mm[1]] = key
		} else if mm := audioRE.FindStringSubmatch(key); mm != nil {
			audioKeys[mm[1]] = key
		}
	}
	rep.ListedWebP, rep.ListedAudio = len(webpKeys), len(audioKeys)

	hashes := unionHashes(snap, webpKeys)
	m := &materializer{
		src: reader, snap: snap, webpKeys: webpKeys, audioKeys: audioKeys,
		ffmpeg: ffmpeg,
	}
	if !opts.Download {
		return assess(m, hashes), nil
	}
	if err := prepareOutDir(opts.OutDir); err != nil {
		return rep, err
	}
	m.outFiles = filepath.Join(opts.OutDir, "files")
	if err := os.MkdirAll(m.outFiles, 0o700); err != nil {
		return rep, fmt.Errorf("create output files dir: %w", err)
	}
	if err := os.WriteFile(filepath.Join(opts.OutDir, partialMarker), []byte("incomplete staging\n"), 0o600); err != nil {
		return rep, fmt.Errorf("write .partial marker: %w", err)
	}

	results := make([]itemOutcome, len(hashes))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < opts.Workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				results[i] = m.process(ctx, hashes[i])
			}
		}()
	}
feed:
	for i := range hashes {
		select {
		case <-ctx.Done():
			break feed
		case jobs <- i:
		}
	}
	close(jobs)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return rep, err // .partial (if any) stays; no index/packs are promoted
	}
	if m.writeErr != nil {
		return rep, fmt.Errorf("write staging files: %w", m.writeErr)
	}

	materialized := make(map[string]itemOutcome, len(results))
	for _, out := range results {
		switch {
		case out.webpOK:
			if out.localWebP {
				rep.LocalCopied++
			}
			if out.r2WebP {
				rep.DownloadedWebP++
			}
			if opts.Download {
				rep.BytesTotal += int64(out.webpBytes)
			}
			materialized[out.hash] = out
		case out.invalidWebP:
			rep.InvalidWebP++
		case out.hashMismatch:
			rep.HashMismatch++
		default:
			rep.MissingR2++
		}
		if out.r2Audio && out.audioOK {
			rep.DownloadedAudio++
		}
		if opts.Download && out.audioOK {
			rep.BytesTotal += int64(out.audioBytes)
		}
		if out.sound != nil {
			rep.SoundStaged++
		} else if out.audioNeeded {
			rep.SoundPending++
		}
	}
	sounds := make(map[string]soundSpec)
	for _, out := range materialized {
		if out.sound != nil {
			sounds[out.hash] = *out.sound
		}
	}

	for _, item := range snap.packs[snap.defaultIdx].Items {
		if item.Disabled {
			rep.DisabledPreserved++
		}
	}

	outIndex, outPacks := emit(snap, materialized, &rep)
	// Complete means the sticker archive is whole. Audio is reported separately:
	// a corrupt source audio is preserved as a silent sticker, never fabricated.
	rep.Complete = len(materialized) > 0 && rep.MissingR2 == 0 && rep.InvalidWebP == 0 &&
		rep.HashMismatch == 0

	if len(materialized) == 0 {
		return rep, errors.New("no WebP sticker could be materialized")
	}
	if err := writeJSONAtomic(opts.OutDir, "index.json", outIndex); err != nil {
		return rep, err
	}
	if err := writeJSONAtomic(opts.OutDir, "packs.json", outPacks); err != nil {
		return rep, err
	}
	if len(sounds) > 0 {
		if err := writeJSONAtomic(opts.OutDir, "legacy-sounds.json", sounds); err != nil {
			return rep, err
		}
	}
	if rep.Complete {
		if err := os.Remove(filepath.Join(opts.OutDir, partialMarker)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return rep, fmt.Errorf("clear .partial marker: %w", err)
		}
	}
	return rep, nil
}

// assess is the dry-run projection: it reads only the source snapshot and the
// listed key names. No GET, no ffmpeg, no writes.
func assess(m *materializer, hashes []string) stagingReport {
	rep := stagingReport{DryRun: true, ListedWebP: len(m.webpKeys), ListedAudio: len(m.audioKeys)}
	inIndex := make(map[string]struct{}, len(m.snap.index))
	for _, e := range m.snap.index {
		inIndex[e.Hash] = struct{}{}
	}
	packSet := make(map[string]struct{}, len(m.snap.packs[m.snap.defaultIdx].Items))
	for _, item := range m.snap.packs[m.snap.defaultIdx].Items {
		packSet[item.Hash] = struct{}{}
		if item.Disabled {
			rep.DisabledPreserved++
		}
	}
	for _, h := range hashes {
		entry, hasEntry := m.snap.byHash[h]
		status := "missing"
		resolvable := false
		if raw := m.firstLocal(hasEntry, entry.stickerPath(), "files/"+h+".webp", maxStickerBytes); raw != nil {
			_, err := validateWebP(raw)
			switch {
			case err != nil:
				status = "invalid"
			case sha256Hex(raw) != h:
				status = "mismatch"
			default:
				status = "ok"
				rep.LocalCopied++
				resolvable = true
			}
		}
		if !resolvable {
			if _, listed := m.webpKeys[h]; listed {
				rep.DownloadedWebP++
				resolvable = true
			} else {
				switch status {
				case "invalid":
					rep.InvalidWebP++
				case "mismatch":
					rep.HashMismatch++
				default:
					rep.MissingR2++
				}
			}
		}
		if resolvable {
			if _, ok := inIndex[h]; !ok {
				rep.RestoredIndexAdded++
				if _, ok := packSet[h]; !ok {
					rep.PackItemsAdded++
				}
			}
		}
		_, audioListed := m.audioKeys[h]
		audioNeeded := audioListed || (hasEntry && (entry.HasAudio || entry.soundPath() != ""))
		if !audioNeeded {
			continue
		}
		audioFound := false
		if raw := m.firstLocal(hasEntry, entry.soundPath(), "files/"+h+".audio.ogg", maxSoundBytes); len(raw) > 0 && isOpusOgg(raw) {
			audioFound = true
		}
		if audioListed {
			audioFound = true
		}
		if audioFound && m.ffmpeg != "" {
			rep.SoundStaged++
		} else {
			rep.SoundPending++
		}
	}
	rep.Complete = rep.LocalCopied+rep.DownloadedWebP > 0 && rep.MissingR2 == 0 &&
		rep.InvalidWebP == 0 && rep.HashMismatch == 0
	return rep
}

// unionHashes orders materialization as: default pack items first (source
// order), then source index rows, then R2-only keys.
func unionHashes(snap sourceSnapshot, webpKeys map[string]string) (hashes []string) {
	seen := make(map[string]struct{})
	add := func(h string) {
		if _, ok := seen[h]; ok {
			return
		}
		seen[h] = struct{}{}
		hashes = append(hashes, h)
	}
	for _, item := range snap.packs[snap.defaultIdx].Items {
		if isHash(item.Hash) {
			add(item.Hash)
		}
	}
	for _, e := range snap.index {
		add(e.Hash)
	}
	r2Only := make([]string, 0, len(webpKeys))
	for h := range webpKeys {
		if _, ok := seen[h]; !ok {
			r2Only = append(r2Only, h)
		}
	}
	sort.Strings(r2Only)
	for _, h := range r2Only {
		add(h)
	}
	return hashes
}

// ── emission ───────────────────────────────────────────────────────────────

type emittedEntry struct {
	Hash           string  `json:"hash"`
	File           string  `json:"file"`
	Path           string  `json:"path"`
	HasAudio       bool    `json:"hasAudio,omitempty"`
	AudioFile      string  `json:"audioFile,omitempty"`
	AudioMime      string  `json:"audioMime,omitempty"`
	AudioSeconds   float64 `json:"audioSeconds,omitempty"`
	Active         *bool   `json:"active,omitempty"`
	Disabled       bool    `json:"disabled,omitempty"`
	CreatedAt      string  `json:"createdAt,omitempty"`
	RestoredFromR2 bool    `json:"restoredFromR2,omitempty"`
}

type emittedPackItem struct {
	Hash       string `json:"hash"`
	Emoji      string `json:"emoji,omitempty"`
	IsAnimated bool   `json:"isAnimated,omitempty"`
	Active     *bool  `json:"active,omitempty"`
	Disabled   bool   `json:"disabled,omitempty"`
}

type emittedPack struct {
	ID        string            `json:"id"`
	UUID      string            `json:"uuid"`
	Name      string            `json:"name"`
	Publisher string            `json:"publisher"`
	IsDefault bool              `json:"isDefault"`
	Items     []emittedPackItem `json:"items"`
}

type emittedPacks struct {
	Packs []emittedPack `json:"packs"`
}

func emit(snap sourceSnapshot, materialized map[string]itemOutcome, rep *stagingReport) (any, emittedPacks) {
	inIndex := make(map[string]struct{}, len(snap.index))
	entries := make([]emittedEntry, 0, len(snap.index)+len(materialized))
	for _, e := range snap.index {
		inIndex[e.Hash] = struct{}{}
		out := emittedEntry{
			Hash:      e.Hash,
			File:      "files/" + e.Hash + ".webp",
			Path:      "files/" + e.Hash + ".webp",
			Active:    e.Active,
			Disabled:  e.Disabled,
			CreatedAt: e.CreatedAt,
		}
		if o, ok := materialized[e.Hash]; ok {
			out.HasAudio = o.audioNeeded
			out.AudioFile = audioFile(o.audioOK, e.Hash)
			if o.audioOK {
				out.AudioMime = "audio/ogg; codecs=opus"
				if o.sound != nil {
					out.AudioSeconds = float64(o.sound.DurationMS) / 1000
				}
			}
		}
		entries = append(entries, out)
	}
	// R2-only / index-missing archive objects become active restored rows.
	restored := make([]string, 0)
	for h, o := range materialized {
		if _, ok := inIndex[h]; !ok {
			restored = append(restored, h)
			_ = o
		}
	}
	sort.Strings(restored)
	for _, h := range restored {
		o := materialized[h]
		active := true
		entries = append(entries, emittedEntry{
			Hash:           h,
			File:           "files/" + h + ".webp",
			Path:           "files/" + h + ".webp",
			HasAudio:       o.audioNeeded,
			AudioFile:      audioFile(o.audioOK, h),
			AudioMime:      audioMime(o.audioOK),
			AudioSeconds:   audioSeconds(o.sound),
			Active:         &active,
			CreatedAt:      restoredAt,
			RestoredFromR2: o.r2WebP,
		})
		rep.RestoredIndexAdded++
	}

	packs := make([]emittedPack, 0, len(snap.packs))
	for i, p := range snap.packs {
		items := make([]emittedPackItem, 0, len(p.Items)+len(restored))
		packSet := make(map[string]struct{}, len(p.Items))
		for _, item := range p.Items {
			packSet[item.Hash] = struct{}{}
			items = append(items, emittedPackItem(item))
		}
		if i == snap.defaultIdx {
			for _, h := range restored {
				if _, ok := packSet[h]; ok {
					continue
				}
				active := true
				items = append(items, emittedPackItem{Hash: h, Emoji: defaultEmoji, IsAnimated: materialized[h].animated, Active: &active})
				rep.PackItemsAdded++
			}
		}
		packs = append(packs, emittedPack{
			ID: p.ID, UUID: p.UUID, Name: p.Name, Publisher: p.Publisher,
			IsDefault: p.IsDefault, Items: items,
		})
	}
	if snap.wrapper {
		return struct {
			Stickers []emittedEntry `json:"stickers"`
		}{Stickers: entries}, emittedPacks{Packs: packs}
	}
	return entries, emittedPacks{Packs: packs}
}

func audioFile(ok bool, hash string) string {
	if !ok {
		return ""
	}
	return "files/" + hash + ".audio.ogg"
}

func audioMime(ok bool) string {
	if !ok {
		return ""
	}
	return "audio/ogg; codecs=opus"
}

func audioSeconds(s *soundSpec) float64 {
	if s == nil {
		return 0
	}
	return float64(s.DurationMS) / 1000
}

// ── filesystem helpers ─────────────────────────────────────────────────────

func prepareOutDir(dir string) error {
	info, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return os.MkdirAll(dir, 0o700)
	case err != nil:
		return fmt.Errorf("stat out-dir: %w", err)
	case !info.IsDir():
		return errors.New("out-dir is not a directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read out-dir: %w", err)
	}
	if len(entries) > 0 {
		return errors.New("out-dir must be empty; refusing to overwrite")
	}
	return nil
}

func writeFileExclusive(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func writeJSONAtomic(dir, name string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", name, err)
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(dir, ".tmp-"+name+"-")
	if err != nil {
		return fmt.Errorf("create %s: %w", name, err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("write %s: %w", name, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close %s: %w", name, err)
	}
	if err := os.Rename(tmpName, filepath.Join(dir, name)); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("rename %s: %w", name, err)
	}
	return nil
}

func writeFileAtomic(path string, data []byte) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-report-")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, path)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
