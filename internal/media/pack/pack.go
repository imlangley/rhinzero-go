// Package pack persists bot-produced stickers in a per-chat scoped cache and
// builds WhatsApp sticker-pack bundles from it (v1 toolkit/media/stickerPool.js
// + stickerPackStore.js, with that code's shared-global-pool privacy flaw
// fixed).
//
// Privacy contract — the whole reason this package exists:
//   - Stickers are stored PER CHAT. The scope directory name is
//     sha256(canonical chat id), so the chat id never touches disk and no PII
//     appears in any file name or path.
//   - A pack built for chat C can only ever contain stickers captured in chat
//     C. There is no global pool and no path by which one chat's produced
//     stickers can be replayed into another. (v1 shared every produced sticker
//     across all users in one pool — that leak is not ported.)
//   - Only stickers the bot itself produced are captured. Capture is a
//     deliberate call on the maker send paths, never an automatic sweep of a
//     user's raw photos.
//
// Persistence is content-addressed with no metadata store: each scope directory
// holds <sha256(webp)>.webp files, ordered by file mtime (tie-broken by content
// hash). Everything lives under one os.Root, so a name that would escape the
// cache root (traversal, absolute path, symlink) is rejected by the kernel-level
// root handle before any file is touched.
package pack

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
)

const (
	// ActiveEntryCap bounds each chat scope's sticker count. Beyond the cap the
	// oldest stickers (by mtime) and their files are evicted — this is the
	// pack's own cache, never v1 data. This is a PER-CHAT entry cap: there is no
	// global disk cap across chats, so total on-disk size grows with the number
	// of chats that produce stickers.
	ActiveEntryCap = 500
	// StickersPerPack is v1 STICKERS_PER_PACK: packs are consecutive slices of
	// the ordered scope, never duplicated.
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
	blobSuffix   = ".webp"
	// animProbeBytes is enough to see the RIFF/WEBP header plus a VP8X chunk and
	// the fourcc of the animation chunk that follows it, without reading a whole
	// sticker just to count animated entries.
	animProbeBytes = 64
)

// Store is the per-chat content-addressed sticker cache rooted at one directory.
type Store struct {
	dir  string
	root *os.Root
	mu   sync.Mutex // serializes cache mutations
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
	return &Store{dir: dir, root: root}, nil
}

// Close releases the underlying root handle. It is NOT safe to call while a
// Capture/List/BuildBundle is in flight: os.Root makes concurrent operations
// safe against each other, but it does not guard a close racing an open handle.
// Callers stop writers first, then Close.
func (s *Store) Close() error { return s.root.Close() }

// scopeKey hashes a canonical chat id into the per-chat scope directory name.
// The chat id never reaches disk: only this hex digest does, so scopes carry no
// PII.
func scopeKey(chatID string) string {
	sum := sha256.Sum256([]byte(chatID))
	return hex.EncodeToString(sum[:])
}

// ScopeKey exposes scopeKey so a transport can reject a bundle whose Scope does
// not belong to the chat it is asked to deliver to (cross-chat leak guard). The
// caller supplies the canonical chat id; nothing here guesses a namespace.
func ScopeKey(chatID string) string { return scopeKey(chatID) }

// Capture stores one sticker the bot produced in chat chatID. Storage is
// content addressed: identical bytes are stored once, so a re-capture in the
// same chat is a no-op that keeps the sticker's original position.
func (s *Store) Capture(ctx context.Context, chatID string, webp []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(chatID) == "" {
		return errors.New("pack: empty chat id")
	}
	if len(webp) == 0 {
		return errors.New("pack: empty sticker")
	}
	if len(webp) > MaxStickerBytes {
		return fmt.Errorf("pack: sticker %d bytes exceeds %d", len(webp), MaxStickerBytes)
	}
	if err := validateSticker(webp); err != nil {
		return err
	}
	scope := scopeKey(chatID)
	hash := sha256Hex(webp)

	s.mu.Lock()
	defer s.mu.Unlock()
	// Recheck after the lock: a canceled caller must not persist or evict.
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.root.MkdirAll(scope, 0o700); err != nil {
		return fmt.Errorf("pack: create scope: %w", err)
	}
	name := blobName(scope, hash)
	if _, err := s.root.Stat(name); err == nil {
		return nil // already captured in this chat
	}
	if err := s.writeFileAtomic(name, webp); err != nil {
		return err
	}
	return s.enforceCap(scope)
}

// PackInfo describes one pack slice of a chat's ordered cache.
type PackInfo struct {
	Number    int
	Name      string
	Publisher string
	Total     int
	Animated  int
}

// List returns chat chatID's packs as consecutive StickersPerPack slices of the
// ordered cache.
func (s *Store) List(ctx context.Context, chatID string) ([]PackInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, err := s.listScope(scopeKey(chatID), true)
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
			if e.animated {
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

// Stats aggregates chat chatID's cache.
func (s *Store) Stats(ctx context.Context, chatID string) (Stats, error) {
	packs, err := s.List(ctx, chatID)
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

// StickerRef is one ordered sticker in a pack, without its bytes loaded. Its
// Animated flag is filled by BuildBundle, which already reads the bytes.
type StickerRef struct {
	Hash     string
	FileName string
	Emojis   []string
	Animated bool
}

// packRefs returns chat chatID's ordered sticker references for pack
// packNumber as a consecutive StickersPerPack slice. It returns ErrPackEmpty
// when the scope is empty and ErrPackNotFound when the number is past the end.
func (s *Store) packRefs(ctx context.Context, chatID string, packNumber int) ([]StickerRef, error) {
	if packNumber < 1 {
		return nil, ErrPackNotFound
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, err := s.listScope(scopeKey(chatID), false)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, ErrPackEmpty
	}
	// Bound the pack number against the real pack count BEFORE multiplying:
	// (packNumber-1)*StickersPerPack can overflow to a negative index for a
	// user-supplied number that is merely very large.
	packs := (len(entries) + StickersPerPack - 1) / StickersPerPack
	if packNumber > packs {
		return nil, ErrPackNotFound
	}
	start := (packNumber - 1) * StickersPerPack
	chunk := entries[start:min(start+StickersPerPack, len(entries))]
	refs := make([]StickerRef, 0, len(chunk))
	for _, e := range chunk {
		refs = append(refs, StickerRef{
			Hash:     e.hash,
			FileName: e.hash + blobSuffix,
			Emojis:   []string{defaultEmoji},
		})
	}
	return refs, nil
}

// ── filesystem ─────────────────────────────────────────────────────────────

// scopeEntry is one sticker file in a scope: its content hash, mtime (the
// ordering key), and — when probed — whether the bytes carry an animation chunk.
type scopeEntry struct {
	hash     string
	modTime  time.Time
	animated bool
}

// listScope lists one scope's stickers ordered by (mtime, hash). A missing scope
// is an empty scope, not an error. Names and mtimes need no blob I/O;
// probeAnim additionally reads a bounded prefix per file to count animated
// entries.
func (s *Store) listScope(scope string, probeAnim bool) ([]scopeEntry, error) {
	f, err := s.root.Open(scope)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("pack: open scope: %w", err)
	}
	defer f.Close()
	dirents, err := f.ReadDir(-1)
	if err != nil {
		return nil, fmt.Errorf("pack: read scope: %w", err)
	}
	entries := make([]scopeEntry, 0, len(dirents))
	for _, de := range dirents {
		if de.IsDir() {
			continue
		}
		hash, ok := hashFromBlobName(de.Name())
		if !ok {
			continue // temp files and strays are ignored
		}
		info, err := de.Info()
		if err != nil {
			continue // vanished mid-listing; the next call reconciles
		}
		e := scopeEntry{hash: hash, modTime: info.ModTime()}
		if probeAnim {
			if prefix, err := s.readPrefix(scope, hash, animProbeBytes); err == nil {
				e.animated = animatedFromPrefix(prefix)
			}
		}
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool {
		if !entries[i].modTime.Equal(entries[j].modTime) {
			return entries[i].modTime.Before(entries[j].modTime)
		}
		return entries[i].hash < entries[j].hash
	})
	return entries, nil
}

// enforceCap evicts the oldest stickers above ActiveEntryCap. Caller holds s.mu.
// Only content-addressed blob names are ever removed, so operator/unknown files
// in a scope are preserved. A removal failure is returned, never swallowed: a
// cache that cannot be bounded must not silently grow forever.
func (s *Store) enforceCap(scope string) error {
	entries, err := s.listScope(scope, false)
	if err != nil {
		return err
	}
	if len(entries) <= ActiveEntryCap {
		return nil
	}
	for _, e := range entries[:len(entries)-ActiveEntryCap] {
		if err := s.root.Remove(blobName(scope, e.hash)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("pack: evict %s: %w", e.hash, err)
		}
	}
	return nil
}

// readBlob reads one cached sticker's bytes through an open handle, so a file
// swapped in after the stat cannot slip past the bound: the handle is fstat'd,
// non-regular/oversize/growing files are rejected, the read is capped at
// MaxStickerBytes+1, and the bytes must hash to the requested name. The read is
// never truncated to fit — a lying length is an error, not a silent short read.
func (s *Store) readBlob(scope, hash string) ([]byte, error) {
	if !isHash(hash) {
		return nil, errors.New("pack: bad blob hash")
	}
	f, err := s.root.Open(blobName(scope, hash))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("pack: blob is not a regular file")
	}
	if info.Size() > MaxStickerBytes {
		return nil, errors.New("pack: blob exceeds sticker limit")
	}
	raw, err := io.ReadAll(io.LimitReader(f, MaxStickerBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxStickerBytes {
		return nil, errors.New("pack: blob exceeds sticker limit")
	}
	if int64(len(raw)) != info.Size() {
		return nil, errors.New("pack: blob changed size during read")
	}
	if sha256Hex(raw) != hash {
		return nil, errors.New("pack: blob content does not match its name")
	}
	return raw, nil
}

// readPrefix reads at most n leading bytes of a blob (animation probe).
func (s *Store) readPrefix(scope, hash string, n int) ([]byte, error) {
	if !isHash(hash) {
		return nil, errors.New("pack: bad blob hash")
	}
	f, err := s.root.Open(blobName(scope, hash))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, n)
	m, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return buf[:m], nil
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

// validateSticker rejects a sticker that is not a real, fully-framed WebP before
// it is persisted. The RIFF structure is walked first to bound the container; a
// still sticker is then decoded under the byte and dimension limits (which also
// proves its frame decodes), while an animated one — which x/image/webp cannot
// decode — is accepted on the structural walk alone, since its ANMF frames
// cannot be decoded by the installed helper.
func validateSticker(webp []byte) error {
	animated, err := validateWebPStruct(webp)
	if err != nil {
		return err
	}
	if animated {
		return nil
	}
	if _, _, err := mediaimage.DecodeBounded(bytes.NewReader(webp), int64(len(webp)), MaxStickerDimension); err != nil {
		return fmt.Errorf("pack: undecodable sticker: %w", err)
	}
	return nil
}

func blobName(scope, hash string) string { return scope + "/" + hash + blobSuffix }

// hashFromBlobName extracts the content hash from a "<hash>.webp" name, or
// reports false for anything else (temp files, foreign entries).
func hashFromBlobName(name string) (string, bool) {
	hash, ok := strings.CutSuffix(name, blobSuffix)
	if !ok || !isHash(hash) {
		return "", false
	}
	return hash, true
}
