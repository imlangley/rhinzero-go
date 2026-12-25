package pack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
)

// manage.go lets the owner switch single stickers off and delete them. The
// list of switched-off hashes also outlives a deleted file, so sending the same
// sticker again cannot bring it back.

const (
	offFile    = "disabled.json"
	offFileMax = 8 << 20
)

// ErrStillOn refuses to delete a sticker that was not switched off first.
var ErrStillOn = errors.New("pack: sticker is still on")

// Item is one stored sticker.
type Item struct {
	Hash     string
	Sound    string // sound key, "" when silent
	Animated bool
	Legacy   bool // part of the collection imported from v1
	Off      bool
	Locked   bool // switched off in the v1 collection itself
	Bytes    int64
	AddedAt  int64 // 0 for the v1 collection
}

func (s *Store) loadOff() error {
	off := map[string]bool{}
	raw, err := s.root.ReadFile(offFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return fmt.Errorf("pack: read %s: %w", offFile, err)
	case len(raw) > offFileMax:
		return fmt.Errorf("pack: %s is too large", offFile)
	default:
		var hashes []string
		if err := json.Unmarshal(raw, &hashes); err != nil {
			return fmt.Errorf("pack: corrupt %s: %w", offFile, err)
		}
		for _, h := range hashes {
			if isHash(h) {
				off[h] = true
			}
		}
	}
	s.off.Store(&off)
	return nil
}

func (s *Store) isOff(hash string) bool { return (*s.off.Load())[hash] }

// SetOff switches one sticker off, or on again.
func (s *Store) SetOff(ctx context.Context, hash string, off bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !isHash(hash) {
		return fs.ErrNotExist
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.stored(sharedScope, hash) && !s.stored(legacyDir, hash) {
		return fs.ErrNotExist
	}
	next := maps.Clone(*s.off.Load())
	if off {
		next[hash] = true
	} else {
		delete(next, hash)
	}
	raw, err := json.Marshal(slices.Sorted(maps.Keys(next)))
	if err != nil {
		return fmt.Errorf("pack: encode %s: %w", offFile, err)
	}
	if err := s.writeFileAtomic(offFile, raw); err != nil {
		return err
	}
	s.off.Store(&next)
	return nil
}

func (s *Store) stored(scope, hash string) bool {
	info, err := s.root.Lstat(blobName(scope, hash))
	return err == nil && info.Mode().IsRegular()
}

// Delete removes a switched-off sticker and its sounds for good. Its hash stays
// switched off.
func (s *Store) Delete(ctx context.Context, hash string) error {
	if !isHash(hash) {
		return fs.ErrNotExist
	}
	if !s.isOff(hash) {
		return ErrStillOn
	}
	var sounds []string
	for _, scope := range []string{sharedScope, legacyDir} {
		for _, key := range s.followUpSoundKeys(ctx, scope) {
			if s.soundSticker(scope, key) == hash {
				sounds = append(sounds, soundName(scope, key))
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	removed := false
	for _, name := range append(sounds, blobName(sharedScope, hash), blobName(legacyDir, hash)) {
		switch err := s.root.Remove(name); {
		case err == nil:
			removed = true
		case !errors.Is(err, fs.ErrNotExist):
			return fmt.Errorf("pack: delete sticker: %w", err)
		}
	}
	if !removed {
		return fs.ErrNotExist
	}
	return nil
}

// Items lists every stored sticker, newest first, then the v1 collection.
func (s *Store) Items(ctx context.Context) ([]Item, error) {
	legacy, err := s.loadLegacy(ctx)
	if err != nil {
		return nil, err
	}
	entries, err := s.readScope(sharedScope, true)
	if err != nil {
		return nil, err
	}
	sound := map[string]string{}
	for _, key := range s.followUpSoundKeys(ctx, sharedScope) {
		if hash := s.soundSticker(sharedScope, key); hash != "" {
			sound[hash] = key
		}
	}
	out := make([]Item, 0, len(entries))
	seen := make(map[string]bool, len(entries))
	for _, e := range slices.Backward(entries) {
		seen[e.hash] = true
		out = append(out, Item{Hash: e.hash, Sound: sound[e.hash], Animated: e.animated, Off: s.isOff(e.hash), Bytes: e.size, AddedAt: e.modTime.UnixMilli()})
	}
	if legacy == nil {
		return out, nil
	}
	for _, m := range legacy.manifest.Items {
		info, err := s.root.Lstat(blobName(legacyDir, m.Hash))
		if seen[m.Hash] || err != nil {
			continue
		}
		off := s.isOff(m.Hash)
		out = append(out, Item{Hash: m.Hash, Sound: m.Sound, Animated: m.Animated, Legacy: true, Off: off || m.Disabled, Locked: m.Disabled && !off, Bytes: info.Size()})
	}
	return out, nil
}

// Raw reads the stored bytes of any sticker, also a switched-off one.
func (s *Store) Raw(hash string) ([]byte, error) {
	if !isHash(hash) {
		return nil, fs.ErrNotExist
	}
	raw, err := s.readBlob(sharedScope, hash)
	if errors.Is(err, fs.ErrNotExist) {
		return s.readBlob(legacyDir, hash)
	}
	return raw, err
}

// RawSound reads the audio of any stored sound sticker.
func (s *Store) RawSound(key string) ([]byte, error) {
	if !isHash(key) {
		return nil, fs.ErrNotExist
	}
	_, sound, err := readSoundBlob(s.root, sharedScope, key)
	if errors.Is(err, fs.ErrNotExist) {
		_, sound, err = readSoundBlob(s.root, legacyDir, key)
	}
	return sound.Audio, err
}
