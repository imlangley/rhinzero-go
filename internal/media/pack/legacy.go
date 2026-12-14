package pack

// legacy.go — an OPT-IN, immutable, shared sticker collection imported once from
// the v1 pool. It exists for the operator's explicit consent to re-expose the
// old bot-wide sticker set; the default store stays strictly per chat.
//
// Layout, all under the same os.Root as the private scopes:
//
//	_legacy/manifest.json      ordered source identity + items
//	_legacy/<sha256>.webp      sticker bytes (validated, content addressed)
//	_legacy/<sound key>.sound  optional paired audio, same format as private
//
// The private scope name is a hash; "_legacy" can never collide with one. The
// manifest is the membership list every read goes through, so an orphan file in
// the directory is never served. A missing/corrupt manifest is an error, never
// a silent empty reset.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	mrand "math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/media"
)

const (
	legacyDir            = "_legacy"
	legacyManifestName   = "manifest.json"
	legacyManifestVer    = 1
	legacyManifestMax    = 512 << 10
	legacySourceMaxIndex = 8 << 20
	legacySourceMaxPacks = 8 << 20
	legacySourceMaxSound = 8 << 20
	legacyMaxTextLen     = 120
	legacyMaxIDLen       = 128
	legacyDefaultPackID  = "rhinzu-default-pack"
	legacySoundFile      = "legacy-sounds.json"
)

// legacyItem is one ordered entry. It carries no chat id, sender, source URL or
// other provenance: only what a pack needs to render the sticker.
type legacyItem struct {
	Hash     string `json:"hash"`
	Emoji    string `json:"emoji,omitempty"`
	Animated bool   `json:"animated,omitempty"`
	Sound    string `json:"sound,omitempty"` // SoundKey, empty for silent stickers
	// Disabled preserves the file and metadata but never serves it: v1 kept
	// owner-disabled stickers in the pool for management without listing them.
	Disabled bool `json:"disabled,omitempty"`
}

// legacyManifest is the immutable imported collection. SourcePackUUID derives
// the per-page StickerPackID, exactly like v1 (`${uuid}-${number}`).
type legacyManifest struct {
	Version         int          `json:"version"`
	SourcePackID    string       `json:"source_pack_id,omitempty"`
	SourcePackUUID  string       `json:"source_pack_uuid"`
	Name            string       `json:"name,omitempty"`
	Publisher       string       `json:"publisher,omitempty"`
	StickersPerPack int          `json:"stickers_per_pack,omitempty"`
	Items           []legacyItem `json:"items"`
}

type legacyCollection struct {
	manifest legacyManifest
	served   []legacyItem // enabled items only; disabled stay on disk, never served
	pages    int
}

// servedLegacyItems keeps source order but drops owner-disabled/inactive
// entries. Disabled entries are preserved for the record, not for delivery.
func servedLegacyItems(items []legacyItem) []legacyItem {
	out := make([]legacyItem, 0, len(items))
	for _, item := range items {
		if !item.Disabled {
			out = append(out, item)
		}
	}
	return out
}

func (l *legacyCollection) name(meta PackMeta) string {
	if n := strings.TrimSpace(l.manifest.Name); n != "" {
		return n
	}
	return meta.Name
}

func (l *legacyCollection) publisher(meta PackMeta) string {
	if p := strings.TrimSpace(l.manifest.Publisher); p != "" {
		return p
	}
	return meta.Publisher
}

func (l *legacyCollection) stickerPackID(page int) string {
	return l.manifest.SourcePackUUID + "-" + strconv.Itoa(page)
}

func (l *legacyCollection) itemsForPage(page int) []legacyItem {
	start := (page - 1) * StickersPerPack
	if start < 0 || start >= len(l.served) {
		return nil
	}
	return l.served[start:min(start+StickersPerPack, len(l.served))]
}

func (l *legacyCollection) refs(page int) []StickerRef {
	chunk := l.itemsForPage(page)
	refs := make([]StickerRef, 0, len(chunk))
	for _, item := range chunk {
		emoji := strings.TrimSpace(item.Emoji)
		if emoji == "" {
			emoji = defaultEmoji
		}
		refs = append(refs, StickerRef{
			Hash:     item.Hash,
			FileName: item.Hash + blobSuffix,
			Emojis:   []string{emoji},
			Animated: item.Animated,
			scope:    legacyDir,
		})
	}
	return refs
}

func (l *legacyCollection) hasHash(hash string) bool {
	for _, item := range l.served {
		if item.Hash == hash {
			return true
		}
	}
	return false
}

func (l *legacyCollection) hasSound(key string) bool {
	for _, item := range l.served {
		if item.Sound != "" && item.Sound == key {
			return true
		}
	}
	return false
}

// hasManifestHash reports any manifest membership, enabled or disabled. It is
// used for dedupe/suppression: a disabled legacy hash must not come back to
// life through a private copy captured later.
func (l *legacyCollection) hasManifestHash(hash string) bool {
	for _, item := range l.manifest.Items {
		if item.Hash == hash {
			return true
		}
	}
	return false
}

// isDisabled reports an owner-disabled/inactive legacy entry for hash.
func (l *legacyCollection) isDisabled(hash string) bool {
	for _, item := range l.manifest.Items {
		if item.Hash == hash && item.Disabled {
			return true
		}
	}
	return false
}

// isDisabledSound reports a sound key owned by a disabled entry.
func (l *legacyCollection) isDisabledSound(key string) bool {
	for _, item := range l.manifest.Items {
		if item.Disabled && item.Sound != "" && item.Sound == key {
			return true
		}
	}
	return false
}

// filterKnown drops private entries whose bytes already exist in the legacy
// manifest, enabled or disabled. Enabled duplicates are still served from the
// legacy page; disabled duplicates are suppressed so a private copy cannot
// revive an owner-disabled sticker.
func (l *legacyCollection) filterKnown(entries []scopeEntry) []scopeEntry {
	if l == nil || len(entries) == 0 {
		return entries
	}
	out := make([]scopeEntry, 0, len(entries))
	for _, e := range entries {
		if !l.hasManifestHash(e.hash) {
			out = append(out, e)
		}
	}
	return out
}

// filterDisabled drops only private copies of disabled manifest hashes. It is
// the follow-up variant: enabled duplicates still compete normally with their
// enabled legacy row.
func (l *legacyCollection) filterDisabled(entries []scopeEntry) []scopeEntry {
	if l == nil || len(entries) == 0 {
		return entries
	}
	out := make([]scopeEntry, 0, len(entries))
	for _, e := range entries {
		if !l.isDisabled(e.hash) {
			out = append(out, e)
		}
	}
	return out
}

// legacyRandStart picks a window start. Tests pin it to exercise every offset.
var legacyRandStart = mrand.IntN

// rotate returns a bounded legacy window with a fresh random start on each
// call, so successive replies can reach every enabled sticker instead of
// replaying one fixed slice. Manifest order is preserved inside the window.
func (l *legacyCollection) rotate(_ string, max int) []legacyItem {
	items := l.served
	if max <= 0 || len(items) == 0 {
		return nil
	}
	if max >= len(items) {
		return items
	}
	return legacyWindow(items, legacyRandStart(len(items)), max)
}

// legacyWindow returns max consecutive served items starting at start, wrapping
// once. Disabled entries never enter served, so they cannot be selected.
func legacyWindow(items []legacyItem, start, max int) []legacyItem {
	if max <= 0 || len(items) == 0 {
		return nil
	}
	if max >= len(items) {
		return append([]legacyItem(nil), items...)
	}
	if start < 0 || start >= len(items) {
		start = ((start % len(items)) + len(items)) % len(items)
	}
	out := make([]legacyItem, 0, max)
	for i := 0; i < max; i++ {
		out = append(out, items[(start+i)%len(items)])
	}
	return out
}

func (s *Store) loadLegacy(ctx context.Context) (*legacyCollection, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return readLegacy(s.root)
}

// readLegacy returns nil (no error) when the opt-in directory does not exist. If
// it exists, the manifest must exist and be valid.
func readLegacy(root *os.Root) (*legacyCollection, error) {
	info, err := root.Stat(legacyDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("pack: stat legacy: %w", err)
	}
	if !info.IsDir() {
		return nil, errors.New("pack: legacy scope is not a directory")
	}
	f, err := root.Open(legacyDir + "/" + legacyManifestName)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errors.New("pack: legacy manifest missing")
	}
	if err != nil {
		return nil, fmt.Errorf("pack: open legacy manifest: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("pack: stat legacy manifest: %w", err)
	}
	if !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > legacyManifestMax {
		return nil, errors.New("pack: invalid legacy manifest size")
	}
	raw, err := io.ReadAll(io.LimitReader(f, legacyManifestMax+1))
	if err != nil {
		return nil, fmt.Errorf("pack: read legacy manifest: %w", err)
	}
	if len(raw) > legacyManifestMax || int64(len(raw)) != fi.Size() {
		return nil, errors.New("pack: legacy manifest changed during read")
	}
	var m legacyManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("pack: corrupt legacy manifest: %w", err)
	}
	if err := validateLegacyManifest(&m); err != nil {
		return nil, err
	}
	served := servedLegacyItems(m.Items)
	return &legacyCollection{manifest: m, served: served, pages: (len(served) + StickersPerPack - 1) / StickersPerPack}, nil
}

func validateLegacyManifest(m *legacyManifest) error {
	if m.Version != legacyManifestVer {
		return fmt.Errorf("pack: legacy manifest version %d unsupported", m.Version)
	}
	if m.StickersPerPack != 0 && m.StickersPerPack != StickersPerPack {
		return fmt.Errorf("pack: legacy manifest uses %d stickers per pack, want %d", m.StickersPerPack, StickersPerPack)
	}
	if !safeLegacyID(m.SourcePackUUID) {
		return errors.New("pack: legacy manifest has an invalid source pack uuid")
	}
	if !legacyTextOK(m.Name) || !legacyTextOK(m.Publisher) {
		return errors.New("pack: legacy manifest has invalid name/publisher")
	}
	if len(m.Items) > ActiveEntryCap {
		return fmt.Errorf("pack: legacy manifest has %d items, cap is %d", len(m.Items), ActiveEntryCap)
	}
	seen := make(map[string]struct{}, len(m.Items))
	for i := range m.Items {
		item := &m.Items[i]
		if !isHash(item.Hash) {
			return fmt.Errorf("pack: legacy manifest item %d has an invalid hash", i)
		}
		if _, dup := seen[item.Hash]; dup {
			return fmt.Errorf("pack: legacy manifest repeats hash %s", item.Hash)
		}
		seen[item.Hash] = struct{}{}
		if item.Sound != "" && !isHash(item.Sound) {
			return fmt.Errorf("pack: legacy manifest item %s has an invalid sound key", item.Hash)
		}
		item.Emoji = strings.TrimSpace(item.Emoji)
		if item.Emoji == "" {
			item.Emoji = defaultEmoji
		}
		if !legacyTextOK(item.Emoji) {
			return fmt.Errorf("pack: legacy manifest item %s has an invalid emoji", item.Hash)
		}
	}
	return nil
}

func legacyTextOK(s string) bool {
	if len(s) > legacyMaxTextLen {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func safeLegacyID(s string) bool {
	if len(s) == 0 || len(s) > legacyMaxIDLen {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-', r == '_', r == '.', r == ':':
		default:
			return false
		}
	}
	return true
}

// ── importer ───────────────────────────────────────────────────────────────

// LegacyImportOptions selects the v1 staging copy to import. Apply stays off by
// default; a shared collection is never promoted without AllowSharedLegacy.
type LegacyImportOptions struct {
	SourceDir         string
	TargetDir         string // the pack store directory; required only with Apply
	Apply             bool
	AllowSharedLegacy bool
}

// LegacyImportReport is the bounded, aggregate result. It never carries chat
// ids, sender names, provider URLs or any other source provenance.
type LegacyImportReport struct {
	DryRun           bool   `json:"dry_run"`
	Applied          bool   `json:"applied"`
	Unchanged        bool   `json:"unchanged"`
	SourcePackID     string `json:"source_pack_id,omitempty"`
	SourcePackUUID   string `json:"source_pack_uuid,omitempty"`
	Name             string `json:"name,omitempty"`
	Publisher        string `json:"publisher,omitempty"`
	Candidates       int    `json:"candidates"`
	Imported         int    `json:"imported"`
	ImportedDisabled int    `json:"imported_disabled"` // preserved but never served
	DisabledMissing  int    `json:"disabled_missing"`  // disabled/inactive with no usable file
	SoundImported    int    `json:"sound_imported"`
	MissingIndex     int    `json:"missing_index"`
	MissingFile      int    `json:"missing_file"`
	R2Pending        int    `json:"r2_pending"`
	InvalidWebP      int    `json:"invalid_webp"`
	HashMismatch     int    `json:"hash_mismatch"`
	InvalidHash      int    `json:"invalid_hash"`
	InvalidMetadata  int    `json:"invalid_metadata"`
	DuplicateHashes  int    `json:"duplicate_hashes"`
	SoundPending     int    `json:"sound_pending"`
	SoundInvalid     int    `json:"sound_invalid"`
	Overflow         bool   `json:"overflow"`
}

type v1IndexEntry struct {
	Hash      string `json:"hash"`
	File      string `json:"file"`
	Path      string `json:"path"`
	FilePath  string `json:"filePath"`
	FileName  string `json:"fileName"`
	R2Key     string `json:"r2Key"`
	HasAudio  bool   `json:"hasAudio"`
	AudioFile string `json:"audioFile"`
	AudioPath string `json:"audioPath"`
	Active    *bool  `json:"active"`
	Disabled  bool   `json:"disabled"`
}

func (e v1IndexEntry) sourcePath(hash string) string {
	for _, p := range []string{e.Path, e.FilePath, e.File, e.FileName} {
		if strings.TrimSpace(p) != "" {
			return p
		}
	}
	return "files/" + hash + blobSuffix
}

type v1PackFile struct {
	Packs []v1Pack `json:"packs"`
}

type v1Pack struct {
	ID        string       `json:"id"`
	UUID      string       `json:"uuid"`
	Name      string       `json:"name"`
	Publisher string       `json:"publisher"`
	IsDefault bool         `json:"isDefault"`
	Items     []v1PackItem `json:"items"`
}

type v1PackItem struct {
	Hash       string `json:"hash"`
	Emoji      string `json:"emoji"`
	IsAnimated bool   `json:"isAnimated"`
	Active     *bool  `json:"active"`
	Disabled   bool   `json:"disabled"`
}

type v1SoundSpec struct {
	File       string `json:"file"`
	DurationMS uint32 `json:"durationMS"`
	Waveform   string `json:"waveform"` // base64 of exactly 64 bytes
}

// ImportLegacy validates a v1 staging copy and, only with Apply and explicit
// AllowSharedLegacy, atomically promotes it to <target>/_legacy. Individual bad
// entries are counted and skipped; an unreadable index/packs file, an ambiguous
// default pack, an overflow, or a differing pre-existing collection is an error.
func ImportLegacy(ctx context.Context, opts LegacyImportOptions) (LegacyImportReport, error) {
	rep := LegacyImportReport{DryRun: !opts.Apply}
	if err := ctx.Err(); err != nil {
		return rep, err
	}
	if strings.TrimSpace(opts.SourceDir) == "" {
		return rep, errors.New("pack: legacy import needs a source directory")
	}
	if opts.Apply && !opts.AllowSharedLegacy {
		return rep, errors.New("pack: refusing to publish a shared legacy collection without explicit permission")
	}
	if opts.Apply && strings.TrimSpace(opts.TargetDir) == "" {
		return rep, errors.New("pack: legacy import apply needs a target directory")
	}

	src, err := os.OpenRoot(opts.SourceDir)
	if err != nil {
		return rep, fmt.Errorf("pack: open legacy source: %w", err)
	}
	defer src.Close()

	index, err := readV1Index(src)
	if err != nil {
		return rep, err
	}
	packs, err := readV1Packs(src)
	if err != nil {
		return rep, err
	}
	pack, err := chooseDefaultPack(packs)
	if err != nil {
		return rep, err
	}
	if !safeLegacyID(pack.UUID) {
		return rep, errors.New("pack: legacy default pack has no valid uuid")
	}
	sounds, err := readV1Sounds(src)
	if err != nil {
		return rep, err
	}
	rep.SourcePackID = pack.ID
	rep.SourcePackUUID = pack.UUID
	rep.Name = pack.Name
	rep.Publisher = pack.Publisher

	manifest := legacyManifest{
		Version:         legacyManifestVer,
		SourcePackID:    strings.TrimSpace(pack.ID),
		SourcePackUUID:  pack.UUID,
		Name:            strings.TrimSpace(pack.Name),
		Publisher:       strings.TrimSpace(pack.Publisher),
		StickersPerPack: StickersPerPack,
		Items:           make([]legacyItem, 0, min(len(pack.Items), ActiveEntryCap)),
	}
	if manifest.Name == "" {
		manifest.Name = PackName
	}
	if manifest.Publisher == "" {
		manifest.Publisher = Publisher
	}
	if !legacyTextOK(manifest.Name) || !legacyTextOK(manifest.Publisher) {
		return rep, errors.New("pack: legacy default pack name/publisher is too long")
	}

	var (
		target   *os.Root
		staging  string
		promoted bool
	)
	if opts.Apply {
		target, err = os.OpenRoot(opts.TargetDir)
		if err != nil {
			return rep, fmt.Errorf("pack: open legacy target: %w", err)
		}
		defer target.Close()
		staging, err = newStagingDir(target)
		if err != nil {
			return rep, err
		}
		defer func() {
			if !promoted {
				_ = removeFlatDir(target, staging)
			}
		}()
	}

	seen := make(map[string]struct{}, len(pack.Items))
	for _, item := range pack.Items {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		rep.Candidates++
		if !isHash(item.Hash) {
			rep.InvalidHash++
			continue
		}
		if _, dup := seen[item.Hash]; dup {
			rep.DuplicateHashes++
			continue
		}
		entry, ok := index[item.Hash]
		if !ok {
			rep.MissingIndex++
			continue
		}
		if rep.Imported >= ActiveEntryCap {
			rep.Overflow = true
			return rep, fmt.Errorf("pack: legacy import reached %d stickers, over the %d cap", rep.Imported+1, ActiveEntryCap)
		}
		// v1 keeps owner-disabled / evicted rows in the pool for management but
		// never serves them. Preserve the same contract: store the file and mark
		// it disabled, but never re-enable it.
		disabled := item.Disabled || (item.Active != nil && !*item.Active) ||
			entry.Disabled || (entry.Active != nil && !*entry.Active)

		raw, ferr := readRootFileBounded(src, entry.sourcePath(item.Hash), MaxStoredStickerBytes)
		if ferr != nil {
			if disabled {
				rep.DisabledMissing++
			}
			switch {
			case errors.Is(ferr, fs.ErrNotExist) && strings.TrimSpace(entry.R2Key) != "":
				rep.R2Pending++
			case errors.Is(ferr, fs.ErrNotExist):
				rep.MissingFile++
			default:
				rep.MissingFile++
			}
			continue
		}
		if err := validateSticker(raw); err != nil {
			if disabled {
				rep.DisabledMissing++
			}
			rep.InvalidWebP++
			continue
		}
		if sha256Hex(raw) != item.Hash {
			if disabled {
				rep.DisabledMissing++
			}
			rep.HashMismatch++
			continue
		}

		emoji := strings.TrimSpace(item.Emoji)
		if emoji == "" {
			emoji = defaultEmoji
		}
		if !legacyTextOK(emoji) {
			rep.InvalidMetadata++
			continue
		}
		imported := legacyItem{
			Hash:     item.Hash,
			Emoji:    emoji,
			Animated: item.IsAnimated || isAnimatedWebP(raw),
			Disabled: disabled,
		}
		if entry.HasAudio {
			key, ok, err := importLegacySound(ctx, src, target, staging, opts.Apply, sounds, item.Hash, raw, &rep)
			if err != nil {
				return rep, err
			}
			if ok {
				imported.Sound = key
			}
		}
		if opts.Apply {
			if err := writeRootFileExclusive(target, blobName(staging, item.Hash), raw); err != nil {
				return rep, err
			}
		}
		seen[item.Hash] = struct{}{}
		manifest.Items = append(manifest.Items, imported)
		rep.Imported++
		if disabled {
			rep.ImportedDisabled++
		}
	}

	if rep.Imported == 0 {
		return rep, errors.New("pack: legacy import found no usable stickers")
	}
	if opts.Apply {
		data, err := json.MarshalIndent(manifest, "", "  ")
		if err != nil {
			return rep, fmt.Errorf("pack: encode legacy manifest: %w", err)
		}
		data = append(data, '\n')
		if err := writeRootFile(target, staging+"/"+legacyManifestName, data); err != nil {
			return rep, err
		}
		existing, err := readLegacy(target)
		if err != nil {
			return rep, err
		}
		if existing != nil {
			if !legacyManifestEqual(existing.manifest, manifest) {
				return rep, errors.New("pack: a different legacy collection is already present")
			}
			if err := verifyLegacyCollection(target, &manifest); err != nil {
				return rep, err
			}
			rep.Unchanged = true
			return rep, nil
		}
		if err := target.Rename(staging, legacyDir); err != nil {
			return rep, fmt.Errorf("pack: promote legacy collection: %w", err)
		}
		promoted = true
		rep.Applied = true
	}
	return rep, nil
}

func importLegacySound(ctx context.Context, src, target *os.Root, staging string, apply bool, sounds map[string]v1SoundSpec, hash string, webp []byte, rep *LegacyImportReport) (string, bool, error) {
	spec, ok := sounds[hash]
	if !ok {
		rep.SoundPending++
		return "", false, nil
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	audio, err := readRootFileBounded(src, spec.File, MaxStoredSoundBytes)
	if err != nil || !isOpusOgg(audio) || spec.DurationMS == 0 || spec.DurationMS > media.MaxStickerSeconds*1000 {
		rep.SoundInvalid++
		return "", false, nil
	}
	waveform, err := decodeLegacyWaveform(spec.Waveform)
	if err != nil {
		rep.SoundInvalid++
		return "", false, nil
	}
	key := SoundKey(webp, audio)
	if apply {
		blob := encodeSoundBlob(webp, SoundSticker{Audio: audio, DurationMS: spec.DurationMS, Waveform: waveform})
		if err := writeRootFileExclusive(target, soundName(staging, key), blob); err != nil {
			return "", false, err
		}
	}
	rep.SoundImported++
	return key, true, nil
}

func legacyManifestEqual(a, b legacyManifest) bool {
	if a.Version != b.Version || a.SourcePackID != b.SourcePackID || a.SourcePackUUID != b.SourcePackUUID ||
		a.Name != b.Name || a.Publisher != b.Publisher {
		return false
	}
	if len(a.Items) != len(b.Items) {
		return false
	}
	for i := range a.Items {
		if a.Items[i] != b.Items[i] {
			return false
		}
	}
	return true
}

func verifyLegacyCollection(root *os.Root, m *legacyManifest) error {
	for _, item := range m.Items {
		if _, err := readBlobRoot(root, legacyDir, item.Hash); err != nil {
			return fmt.Errorf("pack: existing legacy sticker %s is unreadable: %w", item.Hash, err)
		}
		if item.Sound != "" {
			webp, _, err := readSoundBlob(root, legacyDir, item.Sound)
			if err != nil {
				return fmt.Errorf("pack: existing legacy sound %s is unreadable: %w", item.Sound, err)
			}
			if sha256Hex(webp) != item.Hash {
				return fmt.Errorf("pack: existing legacy sound %s does not belong to %s", item.Sound, item.Hash)
			}
		}
	}
	return nil
}

// ── source reading ─────────────────────────────────────────────────────────

func chooseDefaultPack(packs []v1Pack) (v1Pack, error) {
	var defaults []v1Pack
	for _, p := range packs {
		if p.IsDefault || p.ID == legacyDefaultPackID {
			defaults = append(defaults, p)
		}
	}
	switch {
	case len(defaults) == 1:
		return defaults[0], nil
	case len(defaults) > 1:
		return v1Pack{}, fmt.Errorf("pack: legacy source has %d default packs, refusing to merge", len(defaults))
	case len(packs) == 1:
		return packs[0], nil
	default:
		return v1Pack{}, errors.New("pack: legacy source has no default pack")
	}
}

func readV1Index(root *os.Root) (map[string]v1IndexEntry, error) {
	raw, ok, err := readRootJSON(root, "index.json", legacySourceMaxIndex)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("pack: legacy source has no index.json")
	}
	var entries []v1IndexEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		var wrapper struct {
			Stickers []v1IndexEntry `json:"stickers"`
		}
		if uerr := json.Unmarshal(raw, &wrapper); uerr != nil {
			return nil, fmt.Errorf("pack: invalid legacy index: %w", err)
		}
		entries = wrapper.Stickers
	}
	out := make(map[string]v1IndexEntry, len(entries))
	for _, e := range entries {
		if !isHash(e.Hash) {
			continue
		}
		if prev, dup := out[e.Hash]; dup {
			if prev.sourcePath(e.Hash) != e.sourcePath(e.Hash) {
				return nil, fmt.Errorf("pack: legacy index repeats %s with conflicting paths", e.Hash)
			}
			continue
		}
		out[e.Hash] = e
	}
	return out, nil
}

func readV1Packs(root *os.Root) ([]v1Pack, error) {
	raw, ok, err := readRootJSON(root, "packs.json", legacySourceMaxPacks)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("pack: legacy source has no packs.json")
	}
	var file v1PackFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("pack: invalid legacy packs.json: %w", err)
	}
	return file.Packs, nil
}

// readV1Sounds loads the optional prepared audio metadata. A present but
// malformed file is fatal: silently dropping it would misreport sound parity.
func readV1Sounds(root *os.Root) (map[string]v1SoundSpec, error) {
	raw, ok, err := readRootJSON(root, legacySoundFile, legacySourceMaxSound)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	var m map[string]v1SoundSpec
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("pack: invalid %s: %w", legacySoundFile, err)
	}
	out := make(map[string]v1SoundSpec, len(m))
	for k, v := range m {
		if isHash(k) {
			out[k] = v
		}
	}
	return out, nil
}

func readRootJSON(root *os.Root, name string, max int64) ([]byte, bool, error) {
	raw, err := readRootFileBounded(root, name, max)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("pack: read legacy %s: %w", name, err)
	}
	return raw, true, nil
}

func readRootFileBounded(root *os.Root, rel string, max int64) ([]byte, error) {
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
	if !info.Mode().IsRegular() {
		return nil, errors.New("pack: legacy source entry is not a regular file")
	}
	if info.Size() <= 0 || info.Size() > max {
		return nil, errors.New("pack: legacy source entry has an invalid size")
	}
	raw, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) != info.Size() || int64(len(raw)) > max {
		return nil, errors.New("pack: legacy source entry changed during read")
	}
	return raw, nil
}

func safeSourcePath(rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	if rel == "" || strings.ContainsRune(rel, 0) {
		return "", errors.New("pack: invalid legacy source path")
	}
	name := filepath.Clean(filepath.FromSlash(rel))
	if name == "." || filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, ".."+string(os.PathSeparator)) {
		return "", errors.New("pack: legacy source path escapes its root")
	}
	return name, nil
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

func decodeLegacyWaveform(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
		if b, err := enc.DecodeString(s); err == nil && len(b) == 64 {
			return b, nil
		}
	}
	return nil, errors.New("pack: legacy waveform must be 64 base64 bytes")
}

// ── target writes ──────────────────────────────────────────────────────────

func newStagingDir(root *os.Root) (string, error) {
	for i := 0; i < 8; i++ {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "", fmt.Errorf("pack: staging name: %w", err)
		}
		name := legacyDir + ".staging-" + hex.EncodeToString(b[:])
		if err := root.Mkdir(name, 0o700); err == nil {
			return name, nil
		} else if !errors.Is(err, fs.ErrExist) {
			return "", fmt.Errorf("pack: create staging: %w", err)
		}
	}
	return "", errors.New("pack: could not allocate a staging directory")
}

func writeRootFileExclusive(root *os.Root, name string, data []byte) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("pack: create %s: %w", name, err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("pack: write %s: %w", name, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("pack: close %s: %w", name, err)
	}
	return nil
}

func writeRootFile(root *os.Root, name string, data []byte) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("pack: create %s: %w", name, err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("pack: write %s: %w", name, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("pack: close %s: %w", name, err)
	}
	return nil
}

func removeFlatDir(root *os.Root, name string) error {
	if name == "" {
		return nil
	}
	f, err := root.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return err
	}
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		_ = root.Remove(name + "/" + de.Name())
	}
	return root.Remove(name)
}
