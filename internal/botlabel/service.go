// Package botlabel keeps the bot's own About and its tag in each group in step
// with the owner settings and the automatic text.
package botlabel

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/store"
)

const (
	// DefaultTag is shown until a group has one full day of counted chats.
	DefaultTag = "aku bot, ketik .menu"
	// MaxTagRunes and MaxAboutRunes are the WhatsApp input limits.
	MaxTagRunes   = 30
	MaxAboutRunes = 139

	recapHour      = 7
	quietDayChats  = 20
	recordAfter    = 7 // recaps before a new high counts as a record
	keepDays       = 8 // the panel charts a week
	maxTagsPerTick = 3 // one tick a minute, so groups never change all at once
	retryDelay     = time.Hour
	joinedRefresh  = 10 * time.Minute
)

// Service owns every About and tag change. All work runs under one lock, so a
// periodic tick cannot overwrite a setting the owner is saving.
type Service struct {
	DB       *store.DB
	SetAbout func(ctx context.Context, text string) error
	SetTag   func(ctx context.Context, groupJID, text string) error
	// Joined lists every group the bot is in, so silent and new ones get a tag too.
	Joined func(ctx context.Context) ([]string, error)
	// Write asks the fast model for one About text.
	Write   func(ctx context.Context, instruction string) (string, error)
	Offline func() bool
	Build   string // running commit; empty when unknown

	mu        sync.Mutex
	prunedDay string
	joined    []string
	joinedAt  time.Time
}

// View is what the owner panel shows.
type View struct {
	Mode      string // "text", "on" or "off"
	Inherited bool   // a group following the all-groups setting
	Text      string // owner text
	ExpiresAt int64
	Shown     string
}

func resolve(l store.BotLabel) string {
	if l.Text != "" {
		return "text"
	}
	return l.Mode
}

// load reads a label and drops an owner text whose time is up.
func (s *Service) load(ctx context.Context, scope string, now time.Time) (store.BotLabel, error) {
	l, err := s.DB.GetBotLabel(ctx, scope)
	if err != nil || l.Text == "" || l.ExpiresAt == 0 || now.UnixMilli() < l.ExpiresAt {
		return l, err
	}
	l.Text, l.ExpiresAt, l.RetryAt = "", 0, 0
	return l, s.DB.SaveBotLabel(ctx, l)
}

// effective applies the defaults: About and tags run by themselves, and a group
// without its own setting follows all groups.
func (s *Service) effective(ctx context.Context, l store.BotLabel, now time.Time) (View, error) {
	v := View{Mode: resolve(l), Text: l.Text, ExpiresAt: l.ExpiresAt, Shown: l.Shown}
	if v.Mode != "" {
		return v, nil
	}
	switch l.Scope {
	case store.BotLabelAbout, store.BotLabelAllGroups:
		v.Mode = "on"
	default:
		all, err := s.load(ctx, store.BotLabelAllGroups, now)
		if err != nil {
			return v, err
		}
		v.Mode, v.Text, v.ExpiresAt, v.Inherited = resolve(all), all.Text, all.ExpiresAt, true
		if v.Mode == "" {
			v.Mode = "on"
		}
	}
	return v, nil
}

// View reports the current setting of one scope.
func (s *Service) View(ctx context.Context, scope string) (View, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	l, err := s.load(ctx, scope, now)
	if err != nil {
		return View{}, err
	}
	return s.effective(ctx, l, now)
}

// SetText shows an owner text; a zero duration never expires.
func (s *Service) SetText(ctx context.Context, scope, text string, d time.Duration) error {
	return s.change(ctx, scope, true, func(l *store.BotLabel, now time.Time) {
		l.Mode, l.Text, l.ExpiresAt = "on", text, expiry(now, d)
	})
}

// SetDuration restarts the clock of the current owner text.
func (s *Service) SetDuration(ctx context.Context, scope string, d time.Duration) error {
	return s.change(ctx, scope, false, func(l *store.BotLabel, now time.Time) { l.ExpiresAt = expiry(now, d) })
}

// SetMode drops the owner text and switches to "on", "off" or "" (default).
func (s *Service) SetMode(ctx context.Context, scope, mode string) error {
	return s.change(ctx, scope, mode != "", func(l *store.BotLabel, _ time.Time) {
		l.Mode, l.Text, l.ExpiresAt = mode, "", 0
	})
}

func expiry(now time.Time, d time.Duration) int64 {
	if d <= 0 {
		return 0
	}
	return now.Add(d).UnixMilli()
}

// change saves a setting and applies it at once. All-groups settings reach the
// groups through the ticks instead. force resends even an unchanged value,
// because the value set outside the bot is unknown.
func (s *Service) change(ctx context.Context, scope string, force bool, edit func(*store.BotLabel, time.Time)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	l, err := s.load(ctx, scope, now)
	if err != nil {
		return err
	}
	edit(&l, now)
	l.RetryAt = 0
	if err := s.DB.SaveBotLabel(ctx, l); err != nil || scope == store.BotLabelAllGroups {
		return err
	}
	if _, err := s.apply(ctx, l, now, force); err != nil {
		return &ApplyError{Err: err}
	}
	return nil
}

// ApplyError means the setting is saved but WhatsApp did not take it yet.
type ApplyError struct{ Err error }

func (e *ApplyError) Error() string { return "botlabel: apply: " + e.Err.Error() }
func (e *ApplyError) Unwrap() error { return e.Err }

// Tick applies whatever is due. It is skipped while an owner change runs.
func (s *Service) Tick(ctx context.Context, now time.Time) error {
	if !s.mu.TryLock() {
		return nil
	}
	defer s.mu.Unlock()
	if day := store.WIBDay(now); day != s.prunedDay {
		if err := s.DB.PruneGroupDays(ctx, store.WIBDay(now.AddDate(0, 0, -keepDays))); err != nil {
			return err
		}
		s.prunedDay = day
	}
	all, err := s.load(ctx, store.BotLabelAllGroups, now)
	if err != nil {
		return err
	}
	allOn := resolve(all) != "off"
	groups, err := s.DB.BotLabelGroups(ctx, allOn)
	if err != nil {
		return err
	}
	var errs []error
	if s.Joined != nil {
		if now.Sub(s.joinedAt) >= joinedRefresh {
			s.joinedAt = now
			joined, err := s.Joined(ctx)
			if err != nil {
				errs = append(errs, fmt.Errorf("botlabel: joined groups: %w", err))
			} else {
				s.joined = joined
			}
		}
		// Once known, the joined list decides: a group that was left or a
		// community parent takes no tag, whatever rows it still has.
		if s.joined != nil {
			known := groups
			groups = nil
			for _, jid := range s.joined {
				if allOn || slices.Contains(known, jid) {
					groups = append(groups, jid)
				}
			}
		}
	}
	sent := 0
	for _, scope := range append([]string{store.BotLabelAbout}, groups...) {
		if sent >= maxTagsPerTick || ctx.Err() != nil {
			break
		}
		l, err := s.load(ctx, scope, now)
		if err != nil {
			return errors.Join(append(errs, err)...)
		}
		tried, err := s.apply(ctx, l, now, false)
		if tried && scope != store.BotLabelAbout {
			sent++
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// apply refreshes the automatic text when due and sends the label if it changed.
// It reports whether a send was attempted.
func (s *Service) apply(ctx context.Context, l store.BotLabel, now time.Time, force bool) (bool, error) {
	v, err := s.effective(ctx, l, now)
	if err != nil {
		return false, err
	}
	before := l
	want := ""
	switch {
	case v.Mode == "text":
		want = v.Text
	case v.Mode == "off":
		l.Since = "" // counting starts over when the recap is turned on again
	case l.Scope == store.BotLabelAbout:
		s.refreshAbout(ctx, &l, now)
		want = l.AutoText
	default:
		if err := s.refreshTag(ctx, &l, now); err != nil {
			return false, err
		}
		want = l.AutoText
	}
	if l != before {
		if err := s.DB.SaveBotLabel(ctx, l); err != nil {
			return false, err
		}
	}
	if want == "" && l.Shown == "" && v.Mode == "on" {
		return false, nil // no text could be written yet: keep what is there now
	}
	if !force && (want == l.Shown || now.UnixMilli() < l.RetryAt) {
		return false, nil
	}
	if l.Scope == store.BotLabelAbout {
		err = s.SetAbout(ctx, want)
	} else {
		err = s.SetTag(ctx, l.Scope, want)
	}
	if err != nil {
		l.RetryAt = now.Add(retryDelay).UnixMilli()
		return true, errors.Join(fmt.Errorf("botlabel: send: %w", err), s.DB.SaveBotLabel(context.WithoutCancel(ctx), l))
	}
	l.Shown, l.RetryAt = want, 0
	return true, s.DB.SaveBotLabel(context.WithoutCancel(ctx), l)
}

// refreshTag computes the recap once per day, at 07.00 WIB, from yesterday.
func (s *Service) refreshTag(ctx context.Context, l *store.BotLabel, now time.Time) error {
	periodDay := now.Add(-recapHour * time.Hour)
	period := store.WIBDay(periodDay)
	if l.Since != "" && l.Period == period {
		return nil
	}
	total, err := s.DB.GroupChatTotal(ctx, l.Scope)
	if err != nil {
		return err
	}
	if l.Since == "" {
		l.Since, l.Period, l.AutoText, l.Total, l.Record = store.WIBDay(now), period, DefaultTag, total, 0
		return nil
	}
	l.Period, l.AutoText = period, DefaultTag
	yesterday := store.WIBDay(periodDay.AddDate(0, 0, -1))
	if yesterday <= l.Since { // the day it was turned on is not a full day
		return nil
	}
	chats, members, err := s.DB.GroupDayActivity(ctx, l.Scope, yesterday)
	if err != nil {
		return err
	}
	since, err := time.ParseInLocation(time.DateOnly, l.Since, store.WIB)
	if err != nil {
		return fmt.Errorf("botlabel: recap start: %w", err)
	}
	seasoned := store.WIBDay(since.AddDate(0, 0, recordAfter)) < yesterday
	l.AutoText = recap(chats, members, milestone(l.Total), milestone(total), seasoned && chats > l.Record)
	l.Record, l.Total = max(l.Record, chats), total
	return nil
}

func recap(chats, members, before, reached int64, record bool) string {
	if chats < quietDayChats {
		return DefaultTag
	}
	text := "kemarin " + dots(chats) + " chat, " + dots(members) + " aktif"
	if reached > before {
		text = "tembus " + dots(reached) + " chat!"
	} else if record {
		text = "rekor! " + dots(chats) + " chat sehari"
	}
	if len(text) > MaxTagRunes {
		return dots(chats) + " chat kemarin"
	}
	return text
}

// milestone is the highest round number total has reached.
func milestone(total int64) int64 {
	switch {
	case total >= 100_000:
		return total / 100_000 * 100_000
	case total >= 50_000:
		return 50_000
	case total >= 10_000:
		return 10_000
	}
	return 0
}

// dots formats a count with Indonesian thousands separators.
func dots(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "." + s[i:]
	}
	return s
}
