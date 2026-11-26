package pack

import (
	"context"
	"errors"
	"io/fs"
	"sort"
	"strings"
)

// FollowUpCandidate is one bot-produced sticker in a chat scope. SoundKey is
// empty for an ordinary sticker; when set, SoundSticker loads its paired audio.
type FollowUpCandidate struct {
	Hash     string
	SoundKey string
}

// FollowUpCandidates lists up to max stickers from ONE chat scope. Both the
// sticker and sound scans are capped, so a cache at ActiveEntryCap cannot make
// one AI reply read an unbounded set of files. Corrupt sound sidecars are
// skipped; the ordinary sticker remains a valid candidate.
func (s *Store) FollowUpCandidates(ctx context.Context, chatID string, max int) ([]FollowUpCandidate, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if max <= 0 {
		return nil, nil
	}
	if max > ActiveEntryCap {
		max = ActiveEntryCap
	}
	scope := scopeKey(chatID)
	entries, err := s.listScope(scope, false)
	if err != nil {
		return nil, err
	}
	if len(entries) > max {
		entries = entries[:max]
	}
	byHash := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		byHash[e.hash] = struct{}{}
	}
	soundByHash := make(map[string]string, len(entries))
	for _, key := range s.followUpSoundKeys(ctx, scope, max) {
		webp, _, err := s.SoundSticker(ctx, chatID, key)
		if err != nil {
			continue
		}
		h := sha256Hex(webp)
		if _, ok := byHash[h]; ok {
			soundByHash[h] = key
		}
	}
	out := make([]FollowUpCandidate, 0, len(entries))
	for _, e := range entries {
		out = append(out, FollowUpCandidate{Hash: e.hash, SoundKey: soundByHash[e.hash]})
	}
	return out, nil
}

// followUpSoundKeys lists at most max sound sidecars in one scope, sorted so a
// capped scan is deterministic. A missing scope is an empty scope.
func (s *Store) followUpSoundKeys(ctx context.Context, scope string, max int) []string {
	if err := ctx.Err(); err != nil {
		return nil
	}
	f, err := s.root.Open(scope)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return nil
	}
	defer f.Close()
	dirents, err := f.ReadDir(-1)
	if err != nil {
		return nil
	}
	keys := make([]string, 0, len(dirents))
	for _, de := range dirents {
		name := de.Name()
		if de.IsDir() || !strings.HasSuffix(name, soundSuffix) {
			continue
		}
		key := strings.TrimSuffix(name, soundSuffix)
		if isHash(key) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	if len(keys) > max {
		keys = keys[:max]
	}
	return keys
}

// Sticker reads one validated WebP from one chat scope by content hash.
func (s *Store) Sticker(ctx context.Context, chatID, hash string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !isHash(hash) {
		return nil, errors.New("pack: bad sticker hash")
	}
	return s.readBlob(scopeKey(chatID), hash)
}
