// user_facts.go — durable, explicit facts about the requesting user.
//
// Parity source: ../rhinzero/toolkit/ai/userFacts.js (v1, read-only). v1 kept a
// ten-fact ring per sender in appDataStore under "userFacts". v2 keeps the same
// bounded metadata in SQL, scoped to (chat, owner) so another group or another
// identity can never read it. Writing is only authorized by an explicit user
// request; this store has no consent, capture or import logic of its own.
//
// Values are sanitized at the boundary. Prompt markers, control characters and
// excess whitespace are removed, keys are lowercased, sensitive facts are
// rejected (empty values still delete), and caller timestamps are ignored.
// Nothing here logs a key or value.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// UserFactSchemaSQL is the exact additive DDL appended as migration 10.
const UserFactSchemaSQL = `
CREATE TABLE user_facts (
	chat_jid   TEXT NOT NULL,
	owner_jid  TEXT NOT NULL,
	fact_key   TEXT NOT NULL,
	fact_value TEXT NOT NULL,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (chat_jid, owner_jid, fact_key)
);
CREATE INDEX idx_user_facts_scope_recent
	ON user_facts(chat_jid, owner_jid, updated_at DESC);
`

const (
	// MaxUserFacts leaves room for social accounts and game IDs beside
	// ordinary preferences; the oldest fact falls off first.
	MaxUserFacts = 30
	// MaxUserFactKeyRunes and MaxUserFactValueRunes match v1's cleanText caps.
	MaxUserFactKeyRunes   = 24
	MaxUserFactValueRunes = 120
	// MaxIncomingUserFacts bounds a runaway/malformed tool burst before work.
	MaxIncomingUserFacts = 20

	maxUserFactJIDBytes = 256
	// maxUserFactRawRunes bounds a single raw field before regex work. v1's
	// marker spans are at most 80 chars and the final value cap is 120, so a
	// 512-rune prefix keeps the same first 120 clean chars.
	maxUserFactRawRunes = 512
)

// ErrUserFactScope rejects a scope that is not the owner's own DM or a group
// the owner is addressing. No LID/PN inference or canonicalization happens.
var ErrUserFactScope = errors.New("store: user fact scope invalid")

// UserFact is one explicit fact. UpdatedAt is server-owned on write; callers
// supply it only when reading rows back.
type UserFact struct {
	Key       string
	Value     string
	UpdatedAt int64
}

// UserFactUpdate mirrors v1's added/updated/removed/rejected counters. Empty
// normalized keys are silently skipped, as in v1; sensitive non-empty facts are
// counted in Rejected and never stored.
type UserFactUpdate struct {
	Added    int
	Updated  int
	Removed  int
	Rejected int
}

var (
	userFactControlRE = regexp.MustCompile(`[\r\n\t]+`)
	userFactMarkerRE  = regexp.MustCompile(`\[[^\]\n]{0,80}\]|<<[^>\n]{0,80}>>|<\|[^|\n]{0,80}\|>`)
	userFactSpaceRE   = regexp.MustCompile(`\s+`)
	userFactPhoneRE   = regexp.MustCompile(`^\+?62\d{8,13}$|^0\d{9,13}$|^\+?\d{10,15}$`)
	userFactAddressRE = regexp.MustCompile(`(?i)\b(?:jl\.?|jalan|gang|gg\.?|blok|komplek|perumahan|rt\s?0?\d|rw\s?0?\d)\b.*\d|\b\d.*\b(?:jl\.?|jalan|gang|gg\.?|blok|komplek|perumahan)\b`)
	// Privacy improvement over v1: obvious credentials/identifiers embedded in
	// the value are rejected even when the key looks harmless.
	userFactEmailRE = regexp.MustCompile(`(?i)\b[A-Z0-9._%+\-]+@[A-Z0-9.\-]+\.[A-Z]{2,}\b`)
	userFactTokenRE = regexp.MustCompile(`(?i)\b(?:sk-[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9]{20,}|xox[baprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|Bearer\s+[A-Za-z0-9._~+/=-]{12,})`)
)

var userFactSensitiveTokens = map[string]bool{
	"password": true, "passwd": true, "pwd": true, "pass": true, "sandi": true,
	"otp": true, "pin": true, "token": true, "apikey": true, "api": true,
	"key": true, "secret": true, "rahasia": true, "seed": true, "mnemonic": true,
	"wallet": true, "cvv": true, "cvc": true, "ktp": true, "nik": true,
	"rekening": true, "norek": true, "ibanking": true, "mobilebanking": true,
	"kartukredit": true, "creditcard": true, "hp": true, "nowa": true,
	"nowhatsapp": true, "kontak": true, "alamat": true, "address": true,
}

var userFactSuffixes = []string{"", "ku", "mu", "nya"}

var userFactPhoneSep = strings.NewReplacer(".", "", "(", "", ")", "", "-", "")

func validateUserFactScope(chatJID, ownerJID string) error {
	if chatJID == "" || ownerJID == "" ||
		len(chatJID) > maxUserFactJIDBytes || len(ownerJID) > maxUserFactJIDBytes ||
		strings.HasSuffix(ownerJID, "@g.us") {
		return ErrUserFactScope
	}
	// A DM is the owner's own memory only; a group key stays in that group.
	if !strings.HasSuffix(chatJID, "@g.us") && chatJID != ownerJID {
		return ErrUserFactScope
	}
	return nil
}

// cleanUserFactText mirrors userFacts.js cleanText, but bounds the raw field
// before regex work and slices on rune boundaries.
func cleanUserFactText(raw string, max int) string {
	if utf8.RuneCountInString(raw) > maxUserFactRawRunes {
		raw = string([]rune(raw)[:maxUserFactRawRunes])
	}
	s := userFactControlRE.ReplaceAllString(raw, " ")
	s = userFactMarkerRE.ReplaceAllString(s, " ")
	s = userFactSpaceRE.ReplaceAllString(s, " ")
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) > max {
		return string(r[:max])
	}
	return s
}

func normalizeUserFact(fact UserFact) (key, value string, ok bool) {
	key = strings.ToLower(cleanUserFactText(fact.Key, MaxUserFactKeyRunes))
	value = cleanUserFactText(fact.Value, MaxUserFactValueRunes)
	return key, value, key != ""
}

func userFactSensitiveKey(key string) bool {
	tokens := strings.FieldsFunc(strings.ToLower(key), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
	for _, token := range tokens {
		for _, suffix := range userFactSuffixes {
			if strings.HasSuffix(token, suffix) && userFactSensitiveTokens[strings.TrimSuffix(token, suffix)] {
				return true
			}
		}
	}
	return false
}

// userFactAccountTokens name a platform in a fact key. A long number under one
// of them is a game or account ID, not a phone number.
var userFactAccountTokens = map[string]bool{
	"ig": true, "instagram": true, "tiktok": true, "twitter": true, "x": true, "github": true,
	"youtube": true, "discord": true, "facebook": true, "fb": true, "roblox": true, "pinterest": true,
	"threads": true, "spotify": true, "steam": true, "mlbb": true, "ml": true, "ff": true,
	"freefire": true, "genshin": true, "hok": true, "coc": true, "8ballpool": true,
	"stumbleguys": true, "pubg": true, "valorant": true, "codm": true,
}

var userFactMobileRE = regexp.MustCompile(`(?:^|\D)(?:\+?62|0)8\d{7,12}|\+\d{9,15}`)

func userFactAccountKey(key string) bool {
	return slices.ContainsFunc(strings.FieldsFunc(strings.ToLower(key), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	}), func(token string) bool { return userFactAccountTokens[token] })
}

func looksLikeUserFactPhone(value string) bool {
	digits := 0
	for _, r := range value {
		if unicode.IsDigit(r) {
			digits++
		}
	}
	if digits >= 10 {
		return true
	}
	tokens := strings.FieldsFunc(value, func(r rune) bool {
		return unicode.IsSpace(r) || r == ',' || r == ';' || r == '|'
	})
	for _, token := range tokens {
		compact := userFactPhoneSep.Replace(token)
		if !strings.ContainsAny(compact, "0123456789") {
			continue
		}
		if userFactPhoneRE.MatchString(compact) {
			return true
		}
	}
	return false
}

func isSensitiveUserFact(key, value string) bool {
	phone := looksLikeUserFactPhone(value)
	if userFactAccountKey(key) {
		// Only an Indonesian mobile or a +country number is still refused here.
		phone = userFactMobileRE.MatchString(userFactPhoneSep.Replace(strings.Join(strings.Fields(value), "")))
	}
	return userFactSensitiveKey(key) || phone ||
		userFactAddressRE.MatchString(value) || userFactEmailRE.MatchString(value) ||
		userFactTokenRE.MatchString(value)
}

type normalizedUserFact struct {
	key      string
	value    string
	remove   bool
	rejected bool
}

// UpsertUserFacts applies at most twenty explicit facts in one transaction.
// An empty value removes that key; a sensitive key/value is rejected but never
// logged. Only the ten newest rows survive. Caller UpdatedAt is ignored.
func (db *DB) UpsertUserFacts(ctx context.Context, chatJID, ownerJID string, facts []UserFact) (UserFactUpdate, error) {
	chatJID = strings.TrimSpace(chatJID)
	ownerJID = strings.TrimSpace(ownerJID)
	if err := validateUserFactScope(chatJID, ownerJID); err != nil {
		return UserFactUpdate{}, err
	}
	if len(facts) > MaxIncomingUserFacts {
		facts = facts[:MaxIncomingUserFacts]
	}
	normalized := make([]normalizedUserFact, 0, len(facts))
	for _, raw := range facts {
		key, value, ok := normalizeUserFact(raw)
		if !ok {
			continue
		}
		if value == "" {
			normalized = append(normalized, normalizedUserFact{key: key, remove: true})
			continue
		}
		if isSensitiveUserFact(key, value) {
			normalized = append(normalized, normalizedUserFact{rejected: true})
			continue
		}
		normalized = append(normalized, normalizedUserFact{key: key, value: value})
	}

	now := nowMillis()
	counts := UserFactUpdate{}
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, fact := range normalized {
			if fact.rejected {
				counts.Rejected++
				continue
			}
			if fact.remove {
				res, err := tx.ExecContext(ctx,
					`DELETE FROM user_facts WHERE chat_jid = ? AND owner_jid = ? AND fact_key = ?`,
					chatJID, ownerJID, fact.key)
				if err != nil {
					return fmt.Errorf("store: delete user fact: %w", err)
				}
				n, err := res.RowsAffected()
				if err != nil {
					return fmt.Errorf("store: count deleted user fact: %w", err)
				}
				counts.Removed += int(n)
				continue
			}
			var exists int
			err := tx.QueryRowContext(ctx,
				`SELECT 1 FROM user_facts WHERE chat_jid = ? AND owner_jid = ? AND fact_key = ?`,
				chatJID, ownerJID, fact.key).Scan(&exists)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("store: lookup user fact: %w", err)
			}
			if err == nil {
				counts.Updated++
			} else {
				counts.Added++
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO user_facts
				(chat_jid, owner_jid, fact_key, fact_value, updated_at)
				VALUES (?,?,?,?,?)
				ON CONFLICT(chat_jid, owner_jid, fact_key) DO UPDATE SET
					fact_value = excluded.fact_value, updated_at = excluded.updated_at`,
				chatJID, ownerJID, fact.key, fact.value, now); err != nil {
				return fmt.Errorf("store: upsert user fact: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM user_facts
			WHERE chat_jid = ? AND owner_jid = ? AND fact_key NOT IN (
				SELECT fact_key FROM user_facts
				WHERE chat_jid = ? AND owner_jid = ?
				ORDER BY updated_at DESC, rowid DESC LIMIT ?)`,
			chatJID, ownerJID, chatJID, ownerJID, MaxUserFacts); err != nil {
			return fmt.Errorf("store: cap user facts: %w", err)
		}
		return nil
	})
	if err != nil {
		return UserFactUpdate{}, err
	}
	return counts, nil
}

// ListUserFacts returns at most ten newest live facts for one exact scope.
func (db *DB) ListUserFacts(ctx context.Context, chatJID, ownerJID string) ([]UserFact, error) {
	chatJID = strings.TrimSpace(chatJID)
	ownerJID = strings.TrimSpace(ownerJID)
	if err := validateUserFactScope(chatJID, ownerJID); err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT fact_key, fact_value, updated_at
		FROM user_facts WHERE chat_jid = ? AND owner_jid = ?
		ORDER BY updated_at DESC, rowid DESC LIMIT ?`,
		chatJID, ownerJID, MaxUserFacts)
	if err != nil {
		return nil, fmt.Errorf("store: list user facts: %w", err)
	}
	defer rows.Close()
	out := make([]UserFact, 0, MaxUserFacts)
	for rows.Next() {
		var fact UserFact
		if err := rows.Scan(&fact.Key, &fact.Value, &fact.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: scan user fact: %w", err)
		}
		out = append(out, fact)
	}
	return out, rows.Err()
}

// ClearUserFacts forgets every fact in one exact scope. It exists for an
// explicit "forget all" request; per-key forgetting uses an empty value.
func (db *DB) ClearUserFacts(ctx context.Context, chatJID, ownerJID string) (int64, error) {
	chatJID = strings.TrimSpace(chatJID)
	ownerJID = strings.TrimSpace(ownerJID)
	if err := validateUserFactScope(chatJID, ownerJID); err != nil {
		return 0, err
	}
	var removed int64
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`DELETE FROM user_facts WHERE chat_jid = ? AND owner_jid = ?`, chatJID, ownerJID)
		if err != nil {
			return fmt.Errorf("store: clear user facts: %w", err)
		}
		removed, err = res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: count cleared user facts: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return removed, nil
}

// SensitiveUserFact is the one rule for what may never be stored or shown.
func SensitiveUserFact(key, value string) bool { return isSensitiveUserFact(key, value) }
