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

// FollowUpCandidates lists up to max stickers: this chat's own candidates plus,
// when the shared legacy collection is opted in, a rotating window of legacy
// stickers so both the chat's new stickers and the imported v1 set can appear.
// Both the sticker and sound scans are capped, so a cache at ActiveEntryCap
// cannot make one AI reply read an unbounded set of files. Corrupt sound
// sidecars are skipped; the ordinary sticker remains a valid candidate.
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
	legacy, err := s.loadLegacy(ctx)
	if err != nil {
		return nil, err
	}
	privateBudget, legacyBudget := max, 0
	if legacy != nil && len(legacy.served) > 0 {
		legacyBudget = max / 2
		if legacyBudget == 0 {
			legacyBudget = 1
		}
		privateBudget = max - legacyBudget
	}
	scope := scopeKey(chatID)
	entries, err := s.listScope(scope, false)
	if err != nil {
		return nil, err
	}
	entries = legacy.filterDisabled(entries)
	if len(entries) > privateBudget {
		entries = entries[:privateBudget]
	}
	byHash := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		byHash[e.hash] = struct{}{}
	}
	soundByHash := make(map[string]string, len(entries))
	for _, key := range s.followUpSoundKeys(ctx, scope, privateBudget) {
		webp, _, err := s.SoundSticker(ctx, chatID, key)
		if err != nil {
			continue
		}
		h := sha256Hex(webp)
		if _, ok := byHash[h]; ok {
			soundByHash[h] = key
		}
	}
	out := make([]FollowUpCandidate, 0, len(entries)+legacyBudget)
	for _, e := range entries {
		out = append(out, FollowUpCandidate{Hash: e.hash, SoundKey: soundByHash[e.hash]})
	}
	if legacy != nil && legacyBudget > 0 {
		for _, item := range legacy.rotate(scope, legacyBudget) {
			if _, seen := byHash[item.Hash]; seen {
				continue
			}
			out = append(out, FollowUpCandidate{Hash: item.Hash, SoundKey: item.Sound})
		}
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
		return raw, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if legacy != nil && legacy.hasHash(hash) {
		return s.readBlob(legacyDir, hash)
	}
	return nil, err
}
