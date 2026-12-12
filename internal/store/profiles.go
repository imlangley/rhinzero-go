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
	PeriodCreditUsed int64
	DailyWindowKey   string
	XP               int64
	AIUsageCount     int64
	CommandCount     int64
	// Private-chat activity (DM only), keyed by this canonical profile row.
	// Group activity lives in group_member_stats; these counters never mix.
	PCMessages       int64
	PCCommands       int64
	PCStickers       int64
	PCMedia          int64
	PCLastSeenAt     int64
	AffinityOverride sql.NullString
	Banned           bool
	ExtraJSON        string
	CreatedAt        int64
	UpdatedAt        int64
}

// ErrNotFound is returned by point lookups that miss.
var ErrNotFound = errors.New("store: not found")

const profileColumns = `jid, lid, push_name, plan, credits, daily_credits, period_credit_used, daily_window_key,
	xp, ai_usage_count, command_count, pc_messages, pc_commands, pc_stickers, pc_media, pc_last_seen_at,
	affinity_override, banned, extra_json, created_at, updated_at`

func scanProfile(row interface{ Scan(...any) error }) (*Profile, error) {
	var p Profile
	var banned int
	if err := row.Scan(&p.JID, &p.LID, &p.PushName, &p.Plan, &p.Credits, &p.DailyCredits,
		&p.PeriodCreditUsed, &p.DailyWindowKey, &p.XP, &p.AIUsageCount, &p.CommandCount,
		&p.PCMessages, &p.PCCommands, &p.PCStickers, &p.PCMedia, &p.PCLastSeenAt,
		&p.AffinityOverride, &banned, &p.ExtraJSON, &p.CreatedAt, &p.UpdatedAt); err != nil {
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
// matching v1's recordAiTurn findOneAndUpdate($inc, upsert). It also promotes
// the persisted affinity tier upward when the new XP reaches a higher rung
// (v1 recordAiTurn never demotes, never reaches soulbound from XP, and never
// touches usage/topup).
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
		var xp int64
		var override sql.NullString
		if err := tx.QueryRow(`SELECT xp, affinity_override FROM user_profiles WHERE jid = ?`, jid).
			Scan(&xp, &override); err != nil {
			return fmt.Errorf("store: load affinity after ai turn: %w", err)
		}
		target := ResolveAffinityTier(int(xp), db.affinityThresholds())
		if affinityRank(target) > affinityRank(override.String) {
			if _, err := tx.Exec(`UPDATE user_profiles SET affinity_override = ?, updated_at = ? WHERE jid = ?`,
				target, now, jid); err != nil {
				return fmt.Errorf("store: promote affinity: %w", err)
			}
			// The promotion raises the billable allowance; keep the daily mirror
			// consistent with canonical usage (a stale window is left untouched).
			return refreshDailyMirrorTx(tx, jid, now, db.affinityThresholds())
		}
		return nil
	})
}

// PrivateUserStat is one additive private-chat activity increment, keyed by the
// canonical profile JID (one person, one row).
type PrivateUserStat struct {
	UserJID    string
	Messages   int64
	Commands   int64
	Stickers   int64
	Media      int64
	LastSeenAt int64
}

// FlushPrivateUserStats adds one admitted DM frame to its canonical profile row.
// The row is created on first sight with column defaults (plan/credits
// untouched); counters are additive and last-seen only moves forward. Group
// activity stays in group_member_stats.
func (db *DB) FlushPrivateUserStats(ctx context.Context, stat PrivateUserStat) error {
	if stat.UserJID == "" {
		return fmt.Errorf("store: private stats: empty user jid")
	}
	now := nowMillis()
	if stat.LastSeenAt <= 0 {
		stat.LastSeenAt = now
	}
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO user_profiles
			(jid, created_at, updated_at, pc_messages, pc_commands, pc_stickers, pc_media, pc_last_seen_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(jid) DO UPDATE SET
				pc_messages = pc_messages + excluded.pc_messages,
				pc_commands = pc_commands + excluded.pc_commands,
				pc_stickers = pc_stickers + excluded.pc_stickers,
				pc_media = pc_media + excluded.pc_media,
				pc_last_seen_at = MAX(pc_last_seen_at, excluded.pc_last_seen_at),
				updated_at = excluded.updated_at`,
			stat.UserJID, now, now, stat.Messages, stat.Commands, stat.Stickers, stat.Media, stat.LastSeenAt)
		if err != nil {
			return fmt.Errorf("store: private stats: %w", err)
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

// SetAllAIInteractive sets the explicit AI preference on EVERY existing user
// profile and group feature row in one transaction (v1 on-all/off-all,
// ai.js:225-246). Only the AI key/field is written; every other extra_json key
// and group feature field is preserved, and no row is created for chats that
// have no state. Any decode/write error rolls the whole scope back.
func (db *DB) SetAllAIInteractive(ctx context.Context, on bool) error {
	rawValue, err := json.Marshal(on)
	if err != nil {
		return fmt.Errorf("store: encode ai preference: %w", err)
	}
	now := nowMillis()
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT jid, extra_json FROM user_profiles`)
		if err != nil {
			return fmt.Errorf("store: list profiles: %w", err)
		}
		type profileUpdate struct{ jid, extra string }
		var updates []profileUpdate
		for rows.Next() {
			var jid, raw string
			if err := rows.Scan(&jid, &raw); err != nil {
				rows.Close()
				return fmt.Errorf("store: scan profile: %w", err)
			}
			extra, err := decodeExtraJSON(raw)
			if err != nil {
				rows.Close()
				return err
			}
			extra[AIInteractiveExtraKey] = rawValue
			encoded, err := json.Marshal(extra)
			if err != nil {
				rows.Close()
				return fmt.Errorf("store: encode extra json: %w", err)
			}
			updates = append(updates, profileUpdate{jid: jid, extra: string(encoded)})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("store: list profiles: %w", err)
		}
		rows.Close()
		for _, u := range updates {
			if _, err := tx.ExecContext(ctx,
				`UPDATE user_profiles SET extra_json = ?, updated_at = ? WHERE jid = ?`,
				u.extra, now, u.jid); err != nil {
				return fmt.Errorf("store: set ai preference: %w", err)
			}
		}

		groupRows, err := tx.QueryContext(ctx,
			`SELECT group_jid, COALESCE(features_json, '{}') FROM group_settings`)
		if err != nil {
			return fmt.Errorf("store: list groups: %w", err)
		}
		type groupUpdate struct{ jid, features string }
		var groupUpdates []groupUpdate
		for groupRows.Next() {
			var jid, raw string
			if err := groupRows.Scan(&jid, &raw); err != nil {
				groupRows.Close()
				return fmt.Errorf("store: scan group features: %w", err)
			}
			f, err := decodeGroupFeatures(raw)
			if err != nil {
				groupRows.Close()
				return err
			}
			f.AIInteractive = &on
			blob, err := json.Marshal(f)
			if err != nil {
				groupRows.Close()
				return fmt.Errorf("store: marshal group features: %w", err)
			}
			groupUpdates = append(groupUpdates, groupUpdate{jid: jid, features: string(blob)})
		}
		if err := groupRows.Err(); err != nil {
			groupRows.Close()
			return fmt.Errorf("store: list groups: %w", err)
		}
		groupRows.Close()
		for _, u := range groupUpdates {
			if _, err := tx.ExecContext(ctx,
				`UPDATE group_settings SET features_json = ?, updated_at = ? WHERE group_jid = ?`,
				u.features, now, u.jid); err != nil {
				return fmt.Errorf("store: set group feature: %w", err)
			}
		}
		return nil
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

// SetDailyCredits sets the legacy daily mirror (window rollover / plan change)
// and synchronizes the canonical period_credit_used from the same basis, so the
// compatibility column can never mint or hide billing debt. A negative mirror is
// rejected as corrupt, and a mirror above the billable allowance is rejected as
// ErrInvalidAmount before any write: the profile is left exactly unchanged so an
// oversize value can never be persisted with usage clamped to 0.
func (db *DB) SetDailyCredits(ctx context.Context, jid string, daily int64, windowKey string) error {
	if daily < 0 {
		return ErrInvalidAmount
	}
	now := nowMillis()
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		var plan string
		var override sql.NullString
		var xp int64
		if err := tx.QueryRow(`SELECT plan, affinity_override, xp FROM user_profiles WHERE jid = ?`, jid).
			Scan(&plan, &override, &xp); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("store: load profile for daily set: %w", err)
		}
		allowance := effectiveDailyAllowance(plan, override.String, int(xp), db.affinityThresholds())
		if daily > allowance {
			return ErrInvalidAmount
		}
		_, err := tx.Exec(`UPDATE user_profiles SET daily_credits = ?, period_credit_used = ?,
			daily_window_key = ?, updated_at = ? WHERE jid = ?`,
			daily, allowance-daily, windowKey, now, jid)
		return err
	})
}

func nowMillis() int64 { return time.Now().UnixMilli() }
