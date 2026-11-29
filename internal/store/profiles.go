// profiles.go — user_profiles repository.
//
// Every read is a single indexed point query (the #1 architectural win over
// v1, which SELECTed and JSON.parsed the entire user_profiles table per read).
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Profile mirrors one row of user_profiles. Times are Unix milliseconds.
type Profile struct {
	JID              string
	LID              string
	PushName         string
	Plan             string
	Credits          int64
	DailyCredits     int64
	DailyWindowKey   string
	XP               int64
	AIUsageCount     int64
	CommandCount     int64
	AffinityOverride sql.NullString
	Banned           bool
	ExtraJSON        string
	CreatedAt        int64
	UpdatedAt        int64
}

// ErrNotFound is returned by point lookups that miss.
var ErrNotFound = errors.New("store: not found")

const profileColumns = `jid, lid, push_name, plan, credits, daily_credits, daily_window_key,
	xp, ai_usage_count, command_count, affinity_override, banned, extra_json, created_at, updated_at`

func scanProfile(row interface{ Scan(...any) error }) (*Profile, error) {
	var p Profile
	var banned int
	if err := row.Scan(&p.JID, &p.LID, &p.PushName, &p.Plan, &p.Credits, &p.DailyCredits,
		&p.DailyWindowKey, &p.XP, &p.AIUsageCount, &p.CommandCount, &p.AffinityOverride,
		&banned, &p.ExtraJSON, &p.CreatedAt, &p.UpdatedAt); err != nil {
		return nil, err
	}
	p.Banned = banned != 0
	return &p, nil
}

// GetProfile returns the profile for jid, or ErrNotFound.
func (db *DB) GetProfile(ctx context.Context, jid string) (*Profile, error) {
	row := db.QueryRowContext(ctx, `SELECT `+profileColumns+` FROM user_profiles WHERE jid = ?`, jid)
	p, err := scanProfile(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get profile: %w", err)
	}
	return p, nil
}

// GetOrCreateProfile returns the profile, inserting a default row on first
// sight. pushName is only written when the profile is new or empty.

func (db *DB) GetOrCreateProfile(ctx context.Context, jid, pushName string) (*Profile, error) {
	now := nowMillis()
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO user_profiles (jid, push_name, created_at, updated_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(jid) DO NOTHING`, jid, pushName, now, now)
		if err != nil {
			return err
		}
		if pushName != "" {
			// Keep push_name fresh but never clobber a set name with empty.
			_, err = tx.Exec(`UPDATE user_profiles SET push_name = ?, updated_at = ?
				WHERE jid = ? AND push_name = ''`, pushName, now, jid)
		}
		return err
	}); err != nil {
		return nil, fmt.Errorf("store: get-or-create profile: %w", err)
	}
	return db.GetProfile(ctx, jid)
}

// RecordAITurn is the SOLE writer of ai_usage_count and xp: +1 usage and
// +xpDelta (the AI turn handler passes 3 by default) in one atomic upsert,
// matching v1's recordAiTurn findOneAndUpdate($inc, upsert).
func (db *DB) RecordAITurn(ctx context.Context, jid string, xpDelta int64) error {
	if xpDelta < 0 {
		xpDelta = 3
	}
	now := nowMillis()
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO user_profiles (jid, xp, ai_usage_count, created_at, updated_at)
			VALUES (?, ?, 1, ?, ?)
			ON CONFLICT(jid) DO UPDATE SET
				xp = xp + excluded.xp,
				ai_usage_count = ai_usage_count + 1,
				updated_at = excluded.updated_at`,
			jid, xpDelta, now, now)
		if err != nil {
			return fmt.Errorf("store: record ai turn: %w", err)
		}
		return nil
	})
}

// AIInteractiveExtraKey is the extra_json key holding a user's explicit
// private auto-AI preference. Absent means "inherit the configured default".
const AIInteractiveExtraKey = "aiInteractive"

// GetAIInteractiveOverride reports the sender's explicit private AI preference.
// set=false means no override (or no profile row): the caller inherits config.
// Corrupt extra_json is an error so the caller fails closed, never a silent wipe.
func (db *DB) GetAIInteractiveOverride(ctx context.Context, jid string) (value, set bool, err error) {
	var raw string
	if err := db.QueryRowContext(ctx, `SELECT extra_json FROM user_profiles WHERE jid = ?`, jid).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, false, nil
		}
		return false, false, fmt.Errorf("store: get ai preference: %w", err)
	}
	extra, err := decodeExtraJSON(raw)
	if err != nil {
		return false, false, err
	}
	v, ok := extra[AIInteractiveExtraKey]
	if !ok {
		return false, false, nil
	}
	if err := json.Unmarshal(v, &value); err != nil {
		return false, false, fmt.Errorf("store: malformed ai preference: %w", err)
	}
	return value, true, nil
}

// SetAIInteractiveOverride persists an explicit private AI preference in
// extra_json, preserving every other key and the profile's numeric columns. A
// missing profile row is created first; corrupt extra_json fails closed.
func (db *DB) SetAIInteractiveOverride(ctx context.Context, jid string, on bool) error {
	now := nowMillis()
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO user_profiles (jid, created_at, updated_at)
			VALUES (?, ?, ?) ON CONFLICT(jid) DO NOTHING`, jid, now, now); err != nil {
			return fmt.Errorf("store: ensure profile: %w", err)
		}
		extra, err := readExtraJSON(tx, jid)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(on)
		if err != nil {
			return fmt.Errorf("store: encode ai preference: %w", err)
		}
		extra[AIInteractiveExtraKey] = raw
		encoded, err := json.Marshal(extra)
		if err != nil {
			return fmt.Errorf("store: encode extra json: %w", err)
		}
		if _, err := tx.Exec(`UPDATE user_profiles SET extra_json = ?, updated_at = ? WHERE jid = ?`,
			string(encoded), now, jid); err != nil {
			return fmt.Errorf("store: set ai preference: %w", err)
		}
		return nil
	})
}

// SetLID links the current LID (WhatsApp companion id) onto a profile.
func (db *DB) SetLID(ctx context.Context, jid, lid string) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE user_profiles SET lid = ?, updated_at = ? WHERE jid = ?`,
			lid, nowMillis(), jid)
		return err
	})
}

// AddCredits grants permanent credits (top-ups, plan upgrades, affinity bonus).
func (db *DB) AddCredits(ctx context.Context, jid string, delta int64) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE user_profiles SET credits = MAX(0, credits + ?), updated_at = ? WHERE jid = ?`,
			delta, nowMillis(), jid)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// SetDailyCredits sets the daily allowance row value (window rollover / plan change).
func (db *DB) SetDailyCredits(ctx context.Context, jid string, daily int64, windowKey string) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE user_profiles SET daily_credits = ?, daily_window_key = ?, updated_at = ?
			WHERE jid = ?`, daily, windowKey, nowMillis(), jid)
		return err
	})
}

func nowMillis() int64 { return time.Now().UnixMilli() }
