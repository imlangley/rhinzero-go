package pack

// legacy.go — reads the OPT-IN, immutable, shared sticker collection that was
// imported once from the v1 pool (the importer is gone; see git history). It exists for the operator's explicit consent to re-expose the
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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	mrand "math/rand/v2"
	"os"
	"strconv"
	"strings"
)

const (
	legacyDir          = "_legacy"
	legacyManifestName = "manifest.json"
	legacyManifestVer  = 1
	legacyManifestMax  = 512 << 10
	legacyMaxTextLen   = 120
	legacyMaxIDLen     = 128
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
