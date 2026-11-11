// Package pack persists the bot's generated sticker cache and builds WhatsApp
// sticker-pack bundles from it (v1 toolkit/media/stickerPool.js +
// stickerPackStore.js).
//
// It is a *generated-content* cache: only stickers the bot itself produced
// through the maker commands are ever captured here, so a pack never
// republishes a user's raw private photo. The .pack command is additionally
// owner-only (see internal/commands/pack_cmds.go).
//
// Persistence is a content-addressed blob directory plus one small bounded
// JSON index under a single os.Root, so no path can escape the cache root. The
// JSON index is a rebuildable media-cache index, not user business state: it
// deliberately does NOT live in the SQLite business DB and needs no migration.
// The active set is capped at ActiveEntryCap; beyond the cap the oldest entries
// and their blobs are evicted — this is the pack's own cache, never v1 data.
package pack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"sync"
)

const (
	// ActiveEntryCap bounds the persisted sticker cache (v1 stickerPool
	// ACTIVE_ENTRY_CAP). Evicted entries' blobs are removed with them.
	ActiveEntryCap = 500
	// StickersPerPack is v1 STICKERS_PER_PACK: packs are consecutive slices of
	// the ordered active cache, never duplicated.
	StickersPerPack = 60
	// PackName and Publisher are the WhatsApp pack identity, matching the
	// 『 R 』 watermark stamped into every generated sticker's EXIF.
	PackName  = "『 R 』"
	Publisher = "『 R 』"
	// MaxStickerBytes is WhatsApp's per-sticker WebP ceiling.
	MaxStickerBytes = 1 << 20
	// MaxStickerDimension bounds the cover decode.
	MaxStickerDimension = 4096
	// CoverSide is the square pack cover/tray size.
	CoverSide = 252

	defaultEmoji = "🦏"
	indexName    = "index.json"
	blobsDir     = "blobs"
)

// indexEntry is one captured sticker in the media-cache index. The array order
// *is* the capture order: packs slice consecutively from it and eviction drops
// from the front, so no timestamp is needed.
type indexEntry struct {
	Hash     string `json:"hash"`
	Emoji    string `json:"emoji"`
	Animated bool   `json:"animated"`
}

type indexFile struct {
	Entries []indexEntry `json:"entries"`
}

// Store is the content-addressed sticker cache rooted at one directory.
type Store struct {
	dir  string
	root *os.Root
	mu   sync.Mutex // serializes index mutations
}

// Open opens (creating if needed) the pack cache at dir.
func Open(dir string) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("pack: empty store directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("pack: create %s: %w", dir, err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("pack: open root %s: %w", dir, err)
	}
	if err := root.MkdirAll(blobsDir, 0o700); err != nil {
		_ = root.Close()
		return nil, fmt.Errorf("pack: create blobs dir: %w", err)
	}
	return &Store{dir: dir, root: root}, nil
}

// Close releases the underlying root handle.
func (s *Store) Close() error { return s.root.Close() }

// Capture stores one sticker the bot generated and just sent. It is content
// addressed: the same bytes are stored once, keeping their original position
// (re-capture is a no-op). Only bot-produced stickers belong here.
func (s *Store) Capture(ctx context.Context, webp []byte, emoji string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(webp) == 0 {
		return errors.New("pack: empty sticker")
	}
	if len(webp) > MaxStickerBytes {
		return fmt.Errorf("pack: sticker %d bytes exceeds %d", len(webp), MaxStickerBytes)
	}
	if !isWebP(webp) {
		return errors.New("pack: not a WebP container")
	}
	emoji = strings.TrimSpace(emoji)
	if emoji == "" {
		emoji = defaultEmoji
	}
	hash := sha256Hex(webp)

	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := s.readIndexLocked()
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Hash == hash {
			return nil // already present; keep original position
		}
	}
	if err := s.writeBlob(hash, webp); err != nil {
		return err
	}
	entries = append(entries, indexEntry{
		Hash:     hash,
		Emoji:    emoji,
		Animated: isAnimatedWebP(webp),
	})
	kept, evicted := capEntries(entries)
	if err := s.writeIndexLocked(kept); err != nil {
		return err
	}
	for _, h := range evicted {
		_ = s.root.Remove(blobName(h))
	}
	return nil
}

// PackInfo describes one pack slice of the ordered cache.
type PackInfo struct {
	Number    int
	Name      string
	Publisher string
	Total     int
	Animated  int
}

// List returns the packs as consecutive StickersPerPack slices of the ordered
// active cache.
func (s *Store) List(ctx context.Context) ([]PackInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	entries, err := s.readIndexLocked()
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	packs := make([]PackInfo, 0, (len(entries)+StickersPerPack-1)/StickersPerPack)
	for i := 0; i < len(entries); i += StickersPerPack {
		chunk := entries[i:min(i+StickersPerPack, len(entries))]
		p := PackInfo{
			Number:    i/StickersPerPack + 1,
			Name:      PackName,
			Publisher: Publisher,
			Total:     len(chunk),
		}
		for _, e := range chunk {
			if e.Animated {
				p.Animated++
			}
		}
		packs = append(packs, p)
	}
	return packs, nil
}

// Stats is the aggregate shown by `.pack info`.
type Stats struct {
	Total           int
	Animated        int
	PackCount       int
	StickersPerPack int
	Publisher       string
}

// Stats aggregates the cache.
func (s *Store) Stats(ctx context.Context) (Stats, error) {
	packs, err := s.List(ctx)
	if err != nil {
		return Stats{}, err
	}
	st := Stats{Publisher: Publisher, StickersPerPack: StickersPerPack, PackCount: len(packs)}
	for _, p := range packs {
		st.Total += p.Total
		st.Animated += p.Animated
	}
	return st, nil
}

// ── persistence ────────────────────────────────────────────────────────────

func (s *Store) readIndexLocked() ([]indexEntry, error) {
	data, err := s.root.ReadFile(indexName)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("pack: read index: %w", err)
	}
	var f indexFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("pack: parse index: %w", err)
	}
	return f.Entries, nil
}

func (s *Store) writeIndexLocked(entries []indexEntry) error {
	data, err := json.Marshal(indexFile{Entries: entries})
	if err != nil {
		return fmt.Errorf("pack: marshal index: %w", err)
	}
	return s.writeFileAtomic(indexName, data)
}

func (s *Store) writeBlob(hash string, data []byte) error {
	return s.writeFileAtomic(blobName(hash), data)
}

func (s *Store) readBlob(hash string) ([]byte, error) {
	if !isHash(hash) {
		return nil, errors.New("pack: bad blob hash")
	}
	info, err := s.root.Stat(blobName(hash))
	if err != nil {
		return nil, err
	}
	if info.Size() > MaxStickerBytes {
		return nil, errors.New("pack: blob exceeds sticker limit")
	}
	return s.root.ReadFile(blobName(hash))
}

// writeFileAtomic writes via a sibling temp file then renames within the root.
func (s *Store) writeFileAtomic(name string, data []byte) error {
	tmp := name + ".tmp"
	f, err := s.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("pack: open temp: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("pack: write temp: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("pack: close temp: %w", err)
	}
	if err := s.root.Rename(tmp, name); err != nil {
		return fmt.Errorf("pack: rename temp: %w", err)
	}
	return nil
}

// capEntries drops the oldest entries above ActiveEntryCap, returning the kept
// slice and the evicted hashes (whose blobs the caller removes). "Oldest" is
// array position — the index is append-ordered.
func capEntries(entries []indexEntry) ([]indexEntry, []string) {
	if len(entries) <= ActiveEntryCap {
		return entries, nil
	}
	kept := append([]indexEntry(nil), entries[len(entries)-ActiveEntryCap:]...)
	evicted := make([]string, 0, len(entries)-ActiveEntryCap)
	for _, e := range entries[:len(entries)-ActiveEntryCap] {
		evicted = append(evicted, e.Hash)
	}
	return kept, evicted
}

// ── helpers ────────────────────────────────────────────────────────────────

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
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

func isWebP(b []byte) bool {
	return len(b) >= 12 && string(b[0:4]) == "RIFF" && string(b[8:12]) == "WEBP"
}

func blobName(hash string) string { return blobsDir + "/" + hash + ".webp" }

// StickerRef is one ordered sticker in a pack, without its bytes loaded.
type StickerRef struct {
	Hash     string
	FileName string
	Emojis   []string
	Animated bool
}

// packRefs returns the ordered sticker references of pack packNumber as a
// consecutive StickersPerPack slice of the cache. It returns ErrPackEmpty when
// the cache is empty and ErrPackNotFound when the number is past the end.
func (s *Store) packRefs(ctx context.Context, packNumber int) ([]StickerRef, error) {
	if packNumber < 1 {
		return nil, ErrPackNotFound
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	entries, err := s.readIndexLocked()
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, ErrPackEmpty
	}
	start := (packNumber - 1) * StickersPerPack
	if start >= len(entries) {
		return nil, ErrPackNotFound
	}
	chunk := entries[start:min(start+StickersPerPack, len(entries))]
	refs := make([]StickerRef, 0, len(chunk))
	for _, e := range chunk {
		refs = append(refs, StickerRef{
			Hash:     e.Hash,
			FileName: e.Hash + ".webp",
			Emojis:   []string{emojiOr(e.Emoji)},
			Animated: e.Animated,
		})
	}
	return refs, nil
}

func emojiOr(e string) string {
	if e == "" {
		return defaultEmoji
	}
	return e
}

// stickerBytes reads one cached sticker's bytes (bounded to MaxStickerBytes).
func (s *Store) stickerBytes(ctx context.Context, hash string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.readBlob(hash)
}
