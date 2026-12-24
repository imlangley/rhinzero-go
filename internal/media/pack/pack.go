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
//     C, EXCEPT for the opt-in immutable LEGACY collection (legacy.go) that the
//     operator explicitly imports from v1. That collection is shared by design;
//     it is never written by runtime capture, and no chat's private scope is
//     ever exposed to another chat. (v1 shared every newly produced sticker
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
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/media"
	mediaimage "github.com/imlangley/rhinzero-go/internal/media/image"
	"golang.org/x/image/webp"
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
	// PackName and Publisher are the WhatsApp pack identity
	// (v1 toolkit/media/stickerPackStore.js:11-12,316-317), separate from the
	// 『 R 』 EXIF watermark the maker commands stamp (maker_cmds.go).
	PackName  = "rhinzu pack"
	Publisher = "rhin"
	// MaxStoredStickerBytes bounds what the pack store accepts. A generated
	// sticker always fits the WhatsApp caps, but v1's legacy import admitted up
	// to 1 MiB, so this is a STORAGE/import ceiling — never the WA send limit
	// (100 KiB static / 500 KiB animated). BuildBundle enforces the send limit
	// on the real bytes.
	MaxStoredStickerBytes = media.MaxPackStickerBytes
	// MaxStickerDimension bounds the cover decode.
	MaxStickerDimension = 4096
	// CoverSide is the square pack cover/tray size.
	CoverSide = 252

	defaultEmoji        = "🦏"
	blobSuffix          = ".webp"
	soundSuffix         = ".sound"
	MaxStoredSoundBytes = media.MaxPackSoundBytes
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
	// Shrink re-encodes a still sticker under the WhatsApp size limit. Old
	// captures can exceed it; the stored file is never changed.
	Shrink func(ctx context.Context, webp []byte) ([]byte, error)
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
	return s.capture(ctx, chatID, webp, nil)
}

// SoundSticker is the bounded audio payload paired with a stored WebP.
type SoundSticker struct {
	Audio      []byte
	DurationMS uint32
	Waveform   []byte
}

// CaptureSound stores a bot-produced sound sticker after its send was accepted.
func SoundKey(webp, audio []byte) string {
	h := sha256.New()
	var size [8]byte
	binary.LittleEndian.PutUint32(size[:4], uint32(len(webp)))
	binary.LittleEndian.PutUint32(size[4:], uint32(len(audio)))
	_, _ = h.Write(size[:])
	_, _ = h.Write(webp)
	_, _ = h.Write(audio)
	return hex.EncodeToString(h.Sum(nil))
}

func (s *Store) CaptureSound(ctx context.Context, chatID string, webp []byte, audio []byte, durationMS uint32, waveform []byte) error {
	if len(audio) == 0 || len(audio) > MaxStoredSoundBytes {
		return fmt.Errorf("pack: sound sticker audio is %d bytes, must be 1..%d", len(audio), MaxStoredSoundBytes)
	}
	if durationMS == 0 || durationMS > media.MaxStickerSeconds*1000 {
		return fmt.Errorf("pack: sound sticker duration is %d ms, must be 1..%d", durationMS, media.MaxStickerSeconds*1000)
	}
	if len(waveform) != 64 {
		return fmt.Errorf("pack: sound sticker waveform is %d bars, must be 64", len(waveform))
	}
	return s.capture(ctx, chatID, webp, &SoundSticker{Audio: audio, DurationMS: durationMS, Waveform: waveform})
}

func (s *Store) capture(ctx context.Context, chatID string, webp []byte, sound *SoundSticker) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(chatID) == "" {
		return errors.New("pack: empty chat id")
	}
	if len(webp) == 0 {
		return errors.New("pack: empty sticker")
	}
	if len(webp) > MaxStoredStickerBytes {
		return fmt.Errorf("pack: sticker %d bytes exceeds %d", len(webp), MaxStoredStickerBytes)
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
	if _, err := s.root.Stat(name); errors.Is(err, fs.ErrNotExist) {
		if err := s.writeFileAtomic(name, webp); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if sound != nil {
		// Audio bytes are part of the key: distinct sound tracks never overwrite.
		key := SoundKey(webp, sound.Audio)
		if err := s.writeFileAtomic(soundName(scope, key), encodeSoundBlob(webp, *sound)); err != nil {
			return err
		}
	}
	if err := s.enforceCap(scope); err != nil {
		return err
	}
	return s.enforceSoundCap(scope)
}

// encodeSoundBlob serializes the paired WebP+audio payload. Audio bytes are part
// of the key, and the header carries both lengths plus the waveform so a read
// can reject a lying or truncated sidecar.
func encodeSoundBlob(webp []byte, sound SoundSticker) []byte {
	var raw bytes.Buffer
	_ = binary.Write(&raw, binary.LittleEndian, sound.DurationMS)
	_ = binary.Write(&raw, binary.LittleEndian, uint32(len(webp)))
	_ = binary.Write(&raw, binary.LittleEndian, uint32(len(sound.Audio)))
	_, _ = raw.Write(sound.Waveform)
	_, _ = raw.Write(webp)
	_, _ = raw.Write(sound.Audio)
	return raw.Bytes()
}

// SoundSticker reads a persisted sound sticker by its WebP+audio content key.
// A key or paired WebP belonging to a disabled/inactive legacy entry is denied
// before any private copy is returned; otherwise the chat's own scope wins,
// then an enabled legacy key. No other private scope is ever consulted.
func (s *Store) SoundSticker(ctx context.Context, chatID, key string) ([]byte, SoundSticker, error) {
	if err := ctx.Err(); err != nil {
		return nil, SoundSticker{}, err
	}
	if !isHash(key) {
		return nil, SoundSticker{}, errors.New("pack: bad sound sticker hash")
	}
	legacy, lerr := s.loadLegacy(ctx)
	if lerr != nil {
		return nil, SoundSticker{}, lerr
	}
	webp, sound, err := readSoundBlob(s.root, scopeKey(chatID), key)
	if err == nil {
		if legacy != nil && (legacy.isDisabled(sha256Hex(webp)) || legacy.isDisabledSound(key)) {
			return nil, SoundSticker{}, fs.ErrNotExist
		}
		return webp, sound, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, SoundSticker{}, err
	}
	if legacy == nil {
		return nil, SoundSticker{}, err
	}
	if legacy.isDisabledSound(key) {
		return nil, SoundSticker{}, fs.ErrNotExist
	}
	if legacy.hasSound(key) {
		webp, sound, lerr := readSoundBlob(s.root, legacyDir, key)
		if lerr != nil {
			return nil, SoundSticker{}, lerr
		}
		if legacy.isDisabled(sha256Hex(webp)) {
			return nil, SoundSticker{}, fs.ErrNotExist
		}
		return webp, sound, nil
	}
	return nil, SoundSticker{}, err
}

// readSoundBlob reads and validates one encoded sound payload from scope.
func readSoundBlob(root *os.Root, scope, key string) ([]byte, SoundSticker, error) {
	if !isHash(key) {
		return nil, SoundSticker{}, errors.New("pack: bad sound sticker hash")
	}
	f, err := root.Open(soundName(scope, key))
	if err != nil {
		return nil, SoundSticker{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, SoundSticker{}, err
	}
	if !info.Mode().IsRegular() {
		return nil, SoundSticker{}, errors.New("pack: sound sticker is not a regular file")
	}
	if limit := int64(MaxStoredStickerBytes + MaxStoredSoundBytes + 76); info.Size() > limit {
		return nil, SoundSticker{}, fmt.Errorf("pack: sound sticker is %d bytes, over the %d byte cap", info.Size(), limit)
	}
	raw, err := io.ReadAll(io.LimitReader(f, MaxStoredStickerBytes+MaxStoredSoundBytes+77))
	if err != nil {
		return nil, SoundSticker{}, err
	}
	if int64(len(raw)) != info.Size() || len(raw) < 76 {
		return nil, SoundSticker{}, errors.New("pack: corrupt sound sticker")
	}
	webpLen, audioLen := binary.LittleEndian.Uint32(raw[4:8]), binary.LittleEndian.Uint32(raw[8:12])
	if webpLen == 0 || webpLen > MaxStoredStickerBytes || audioLen == 0 || audioLen > MaxStoredSoundBytes || uint64(76)+uint64(webpLen)+uint64(audioLen) != uint64(len(raw)) || SoundKey(raw[76:76+webpLen], raw[76+webpLen:]) != key {
		return nil, SoundSticker{}, errors.New("pack: invalid sound sticker lengths")
	}
	webp := raw[76 : 76+webpLen]
	sound := SoundSticker{DurationMS: binary.LittleEndian.Uint32(raw[:4]), Waveform: append([]byte(nil), raw[12:76]...), Audio: append([]byte(nil), raw[76+webpLen:]...)}
	return append([]byte(nil), webp...), sound, nil
}

// SoundFor returns the sound payload captured with the stored WebP whose
// content hash is webpHash, in this chat's own scope. Sidecars are keyed by
// WebP+audio (SoundKey), not by the WebP hash, so this walks the scope's
// sidecars (bounded by ActiveEntryCap) and compares each paired WebP's hash.
// Corrupt sidecars are skipped. ok=false means this chat never captured a sound
// for that sticker — the caller falls back to a plain forward.
func (s *Store) SoundFor(ctx context.Context, chatID, webpHash string) (SoundSticker, bool, error) {
	if err := ctx.Err(); err != nil {
		return SoundSticker{}, false, err
	}
	if !isHash(webpHash) {
		return SoundSticker{}, false, errors.New("pack: bad sticker hash")
	}
	scope := scopeKey(chatID)
	for _, key := range s.followUpSoundKeys(ctx, scope, ActiveEntryCap) {
		webp, sound, err := readSoundBlob(s.root, scope, key)
		if err != nil {
			continue
		}
		if sha256Hex(webp) == webpHash {
			return sound, true, nil
		}
	}
	return SoundSticker{}, false, nil
}

// PackInfo describes one pack slice of a chat's ordered cache.
type PackInfo struct {
	Number    int
	Name      string
	Publisher string
	Total     int
	Animated  int
}

// List returns chat chatID's packs as consecutive StickersPerPack slices. When
// the opt-in legacy collection is present its pages come first, preserving the
// v1 source order; this chat's private pages follow, so a short legacy page is
// never mixed with private entries.
func (s *Store) List(ctx context.Context, chatID string) ([]PackInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	meta, err := s.Meta(ctx)
	if err != nil {
		return nil, err
	}
	legacy, err := s.loadLegacy(ctx)
	if err != nil {
		return nil, err
	}
	entries, err := s.listScope(scopeKey(chatID), true)
	if err != nil {
		return nil, err
	}
	entries = legacy.filterKnown(entries)
	legacyPages := 0
	if legacy != nil {
		legacyPages = legacy.pages
	}
	packs := make([]PackInfo, 0, legacyPages+(len(entries)+StickersPerPack-1)/StickersPerPack)
	for n := 1; n <= legacyPages; n++ {
		chunk := legacy.itemsForPage(n)
		p := PackInfo{
			Number:    n,
			Name:      fmt.Sprintf("%s %d", legacy.name(meta), n),
			Publisher: legacy.publisher(meta),
			Total:     len(chunk),
		}
		for _, e := range chunk {
			if e.Animated {
				p.Animated++
			}
		}
		packs = append(packs, p)
	}
	for i := 0; i < len(entries); i += StickersPerPack {
		chunk := entries[i:min(i+StickersPerPack, len(entries))]
		p := PackInfo{
			Number:    legacyPages + i/StickersPerPack + 1,
			Name:      meta.Name,
			Publisher: meta.Publisher,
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
	Name            string
	Publisher       string
}

// Stats aggregates chat chatID's cache and, when opted in, the shared legacy
// collection. The identity shown is the legacy pack's own when present, so the
// source name/publisher is not silently replaced by the Go defaults.
func (s *Store) Stats(ctx context.Context, chatID string) (Stats, error) {
	meta, err := s.Meta(ctx)
	if err != nil {
		return Stats{}, err
	}
	legacy, err := s.loadLegacy(ctx)
	if err != nil {
		return Stats{}, err
	}
	packs, err := s.List(ctx, chatID)
	if err != nil {
		return Stats{}, err
	}
	st := Stats{Name: meta.Name, Publisher: meta.Publisher, StickersPerPack: StickersPerPack, PackCount: len(packs)}
	if legacy != nil {
		st.Name = legacy.name(meta)
		st.Publisher = legacy.publisher(meta)
	}
	for _, p := range packs {
		st.Total += p.Total
		st.Animated += p.Animated
	}
	return st, nil
}

// ── global pack identity ────────────────────────────────────────────────────

const packMetaFile = "pack.json"

// MaxPackMetaLen bounds operator-set pack name/publisher text.
const MaxPackMetaLen = 60

// PackMeta is the operator-set pack identity. It is GLOBAL (one per bot
// instance) and applies to every chat's packs; it is text only, so it leaks no
// per-chat sticker data. Empty fields fall back to the PackName/Publisher
// defaults. It is the storage seam a future admin panel will read/write.
type PackMeta struct {
	Name      string `json:"name,omitempty"`
	Publisher string `json:"publisher,omitempty"`
}

// Meta returns the global pack identity, filling defaults for unset fields. A
// corrupt meta file is an error, never a silent default.
func (s *Store) Meta(ctx context.Context) (PackMeta, error) {
	if err := ctx.Err(); err != nil {
		return PackMeta{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readMetaLocked()
}

func (s *Store) readMetaLocked() (PackMeta, error) {
	m := PackMeta{Name: PackName, Publisher: Publisher}
	f, err := s.root.Open(packMetaFile)
	if errors.Is(err, fs.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return PackMeta{}, fmt.Errorf("pack: open meta: %w", err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil {
		return PackMeta{}, fmt.Errorf("pack: read meta: %w", err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return m, nil
	}
	var stored PackMeta
	if err := json.Unmarshal(raw, &stored); err != nil {
		return PackMeta{}, fmt.Errorf("pack: corrupt meta: %w", err)
	}
	if strings.TrimSpace(stored.Name) != "" {
		m.Name = stored.Name
	}
	if strings.TrimSpace(stored.Publisher) != "" {
		m.Publisher = stored.Publisher
	}
	return m, nil
}

// SetMeta writes the global pack identity. An empty Name/Publisher clears that
// key so the default applies. Unknown JSON keys in an existing file are
// preserved, and a corrupt existing file is rejected rather than overwritten.
func (s *Store) SetMeta(ctx context.Context, m PackMeta) error {
	m.Name = strings.TrimSpace(m.Name)
	m.Publisher = strings.TrimSpace(m.Publisher)
	if len(m.Name) > MaxPackMetaLen || len(m.Publisher) > MaxPackMetaLen {
		return fmt.Errorf("pack: meta text is %d/%d characters, over the %d character cap", len(m.Name), len(m.Publisher), MaxPackMetaLen)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	fields := map[string]json.RawMessage{}
	switch f, err := s.root.Open(packMetaFile); {
	case err == nil:
		raw, rerr := io.ReadAll(io.LimitReader(f, 64<<10))
		_ = f.Close()
		if rerr != nil {
			return fmt.Errorf("pack: read meta: %w", rerr)
		}
		if len(bytes.TrimSpace(raw)) > 0 {
			if uerr := json.Unmarshal(raw, &fields); uerr != nil {
				return fmt.Errorf("pack: refusing to overwrite corrupt meta: %w", uerr)
			}
		}
	case errors.Is(err, fs.ErrNotExist):
		// fresh file
	default:
		return fmt.Errorf("pack: open meta: %w", err)
	}
	setMetaField(fields, "name", m.Name)
	setMetaField(fields, "publisher", m.Publisher)
	data, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return fmt.Errorf("pack: encode meta: %w", err)
	}
	return s.writeFileAtomic(packMetaFile, data)
}

// ResetMeta removes the global pack identity so the defaults apply again.
func (s *Store) ResetMeta(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.root.Remove(packMetaFile); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("pack: reset meta: %w", err)
	}
	return nil
}

func setMetaField(fields map[string]json.RawMessage, key, val string) {
	if val == "" {
		delete(fields, key)
		return
	}
	enc, _ := json.Marshal(val)
	fields[key] = enc
}

// StickerRef is one ordered sticker in a pack, without its bytes loaded. Its
// Animated flag is filled by BuildBundle, which already reads the bytes.
//
// scope is the backing scope for a legacy-collection entry; empty means the
// bundle's destination chat scope. It stays unexported so a transport cannot
// point a read at another scope: Bundle membership is the only way in.
type StickerRef struct {
	Hash     string
	FileName string
	Emojis   []string
	Animated bool

	scope string
}

// packRefs returns chat chatID's ordered sticker references for visible pack
// packNumber. Legacy pages (when the shared collection is opted in) occupy the
// first pages and keep their source order, emoji and animation flag; private
// pages follow unchanged. It returns ErrPackEmpty when the chat has nothing and
// ErrPackNotFound when the number is past the end.
func (s *Store) packRefs(ctx context.Context, chatID string, packNumber int) ([]StickerRef, error) {
	if packNumber < 1 {
		return nil, ErrPackNotFound
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	legacy, err := s.loadLegacy(ctx)
	if err != nil {
		return nil, err
	}
	if legacy != nil && packNumber <= legacy.pages {
		return legacy.refs(packNumber), nil
	}
	if legacy != nil {
		packNumber -= legacy.pages
	}
	entries, err := s.listScope(scopeKey(chatID), false)
	if err != nil {
		return nil, err
	}
	entries = legacy.filterKnown(entries)
	if len(entries) == 0 {
		// Requesting a page past an existing legacy collection is "not found",
		// not "nothing captured": this chat may have no private pages yet.
		if legacy != nil && legacy.pages > 0 {
			return nil, ErrPackNotFound
		}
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
func soundName(scope, hash string) string { return scope + "/" + hash + soundSuffix }

func (s *Store) enforceSoundCap(scope string) error {
	f, err := s.root.Open(scope)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return err
	}
	type entry struct {
		name string
		mod  time.Time
	}
	var sounds []entry
	for _, de := range entries {
		if !de.IsDir() && strings.HasSuffix(de.Name(), soundSuffix) && isHash(strings.TrimSuffix(de.Name(), soundSuffix)) {
			info, err := de.Info()
			if err != nil {
				return err
			}
			sounds = append(sounds, entry{de.Name(), info.ModTime()})
		}
	}
	sort.Slice(sounds, func(i, j int) bool { return sounds[i].mod.Before(sounds[j].mod) })
	for _, old := range sounds[:max(0, len(sounds)-ActiveEntryCap)] {
		if err := s.root.Remove(scope + "/" + old.name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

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
// MaxStoredStickerBytes+1, and the bytes must hash to the requested name. The
// read is never truncated to fit — a lying length is an error, not a silent
// short read.
func (s *Store) readBlob(scope, hash string) ([]byte, error) {
	return readBlobRoot(s.root, scope, hash)
}

func readBlobRoot(root *os.Root, scope, hash string) ([]byte, error) {
	if !isHash(hash) {
		return nil, errors.New("pack: bad blob hash")
	}
	f, err := root.Open(blobName(scope, hash))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %w", errPackIneligible, err)
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: blob is not a regular file", errPackIneligible)
	}
	if info.Size() > MaxStoredStickerBytes {
		return nil, fmt.Errorf("%w: blob is %d bytes, over the %d byte sticker cap", errPackIneligible, info.Size(), MaxStoredStickerBytes)
	}
	raw, err := io.ReadAll(io.LimitReader(f, MaxStoredStickerBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxStoredStickerBytes {
		return nil, fmt.Errorf("pack: blob grew to %d bytes, over the %d byte sticker cap", len(raw), MaxStoredStickerBytes)
	}
	if int64(len(raw)) != info.Size() {
		return nil, errors.New("pack: blob changed size during read")
	}
	if sha256Hex(raw) != hash {
		return nil, fmt.Errorf("%w: blob content does not match its name", errPackIneligible)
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

// oversizeStill reports a still sticker WhatsApp refuses only for its size.
func (s *Store) oversizeStill(raw []byte) bool {
	return s.Shrink != nil && len(raw) > media.MaxStickerStaticBytes && !isAnimatedWebP(raw)
}

// sendable returns raw, or a smaller copy when it is an oversize still sticker.
func (s *Store) sendable(ctx context.Context, raw []byte) ([]byte, error) {
	if !s.oversizeStill(raw) {
		return raw, nil
	}
	out, err := s.Shrink(ctx, raw)
	if err != nil {
		return nil, fmt.Errorf("pack: shrink sticker: %w", err)
	}
	return out, nil
}

// stickerDurationDriftMS is the encoder frame-duration rounding allowance: the
// ladder trims to MaxStickerSeconds and its slowest rung is 4 fps, so per-frame
// ms rounding can sum under one frame (250 ms) over the cap.
const stickerDurationDriftMS = 250

// validateOutboundSticker enforces the WhatsApp SEND contract on the real WebP
// bytes before they enter a bundle: static ≤100 KiB, animated ≤500 KiB, a
// canvas side ≤512, and an animation no longer than 10 s. The store admits up
// to MaxStoredStickerBytes for v1 legacy imports, so a stored sticker can be
// larger than WA accepts; the bundle is the send boundary. EXIF is never
// inspected: generated stickers already carry the shared EXIF and these guards
// must not reject a valid container because of it.
func validateOutboundSticker(raw []byte, animated bool) error {
	limit := media.MaxStickerStaticBytes
	if animated {
		limit = media.MaxStickerAnimatedBytes
	}
	if len(raw) > limit {
		return media.TooLarge(uint64(len(raw)), int64(limit))
	}
	if animated {
		if !mediaimage.ValidateAnimatedWebP(raw, media.StickerSide) {
			return fmt.Errorf("pack: animated sticker is not a valid %dpx animation", media.StickerSide)
		}
		ms, ok := mediaimage.WebPDurationMS(raw)
		if !ok {
			return errors.New("pack: animated sticker duration could not be read")
		}
		// One second of tolerance: the ladder trims to MaxStickerSeconds, but
		// per-frame ms rounding can sum a few ms over (its slowest rung is 4 fps,
		// so the drift stays under one frame). A generated sticker must not be
		// rejected for that; a legacy import far over the cap still is.
		if ms > media.MaxStickerSeconds*1000+stickerDurationDriftMS {
			return fmt.Errorf("pack: animated sticker is %d ms, over the %d s cap", ms, media.MaxStickerSeconds)
		}
		return nil
	}
	cfg, err := webp.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("pack: still sticker is not a decodable WebP: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > media.StickerSide || cfg.Height > media.StickerSide {
		return fmt.Errorf("pack: still sticker is %dx%d, over the %dpx side cap", cfg.Width, cfg.Height, media.StickerSide)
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
