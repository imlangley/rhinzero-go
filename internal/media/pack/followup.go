package pack

import (
	"context"
	"errors"
	"io/fs"
	"math/rand/v2"
	"sort"
	"strings"
)

// FollowUpCandidate is one bot-produced sticker in a chat scope. SoundKey is
// empty for an ordinary sticker; when set, SoundSticker loads its paired audio.
type FollowUpCandidate struct {
	Hash     string
	SoundKey string
}

// FollowUpCandidates picks up to max random stickers from one pool: everything
// this chat captured plus, when opted in, the whole shared legacy collection.
// Every sticker has the same chance, so neither age nor source is favored.
// Corrupt sound sidecars are skipped; the ordinary sticker stays a candidate.
func (s *Store) FollowUpCandidates(ctx context.Context, chatID string, max int) ([]FollowUpCandidate, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if max <= 0 {
		return nil, nil
	}
	legacy, err := s.loadLegacy(ctx)
	if err != nil {
		return nil, err
	}
	scope := scopeKey(chatID)
	entries, err := s.listScope(scope, false)
	if err != nil {
		return nil, err
	}
	entries = legacy.filterDisabled(entries)
	pool := make([]FollowUpCandidate, 0, len(entries))
	private := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		private[e.hash] = struct{}{}
		pool = append(pool, FollowUpCandidate{Hash: e.hash})
	}
	if legacy != nil {
		for _, item := range legacy.served {
			if _, seen := private[item.Hash]; !seen {
				pool = append(pool, FollowUpCandidate{Hash: item.Hash, SoundKey: item.Sound})
			}
		}
	}
	rand.Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })
	pool = pool[:min(max, len(pool))]

	picked := make(map[string]int, len(pool))
	for i, c := range pool {
		if _, ok := private[c.Hash]; ok {
			picked[c.Hash] = i
		}
	}
	if len(picked) == 0 {
		return pool, nil
	}
	for _, key := range s.followUpSoundKeys(ctx, scope, ActiveEntryCap) {
		if legacy != nil && legacy.isDisabledSound(key) {
			continue
		}
		webp, _, err := readSoundBlob(s.root, scope, key)
		if err != nil {
			continue
		}
		if i, ok := picked[sha256Hex(webp)]; ok {
			pool[i].SoundKey = key
		}
	}
	return pool, nil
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

// Sticker reads one validated WebP by content hash. A disabled/inactive legacy
// hash is denied before the private scope is consulted, so a later private copy
// cannot revive it. Otherwise the chat's own scope wins, then an enabled legacy
// entry; no other private scope is ever consulted.
func (s *Store) Sticker(ctx context.Context, chatID, hash string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !isHash(hash) {
		return nil, errors.New("pack: bad sticker hash")
	}
	legacy, lerr := s.loadLegacy(ctx)
	if lerr != nil {
		return nil, lerr
	}
	if legacy != nil && legacy.isDisabled(hash) {
		return nil, fs.ErrNotExist
	}
	raw, err := s.readBlob(scopeKey(chatID), hash)
	if err == nil {
		return s.sendable(ctx, raw)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if legacy != nil && legacy.hasHash(hash) {
		if raw, err = s.readBlob(legacyDir, hash); err != nil {
			return nil, err
		}
		return s.sendable(ctx, raw)
	}
	return nil, err
}
