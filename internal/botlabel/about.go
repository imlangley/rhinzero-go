package botlabel

import (
	"context"
	"fmt"
	"math/rand/v2"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/store"
)

const (
	autoAboutRunes = 60
	keepRecent     = 6
	writeTries     = 2
	writeTimeout   = 30 * time.Second
	wakeHour       = 7
	sleepHour      = 22

	// shortcut: fixed chats-per-hour bounds over all groups, make them relative
	// to the bot's own average if the state is often wrong.
	busyPerHour  = 200
	quietPerHour = 10
)

// aboutSlots are the daily change windows in minutes from midnight WIB.
var aboutSlots = []struct{ start, spread int }{{7 * 60, 120}, {15 * 60, 120}, {19 * 60, 150}}

// refreshAbout writes a new text when a slot is due. A failed attempt keeps the
// old text and waits for the next slot.
func (s *Service) refreshAbout(ctx context.Context, l *store.BotLabel, now time.Time) {
	hour := now.In(store.WIB).Hour()
	if now.UnixMilli() < l.NextAt || hour < wakeHour || hour >= sleepHour || s.Write == nil {
		return
	}
	l.NextAt = nextSlot(now).UnixMilli()
	var recent []string
	if l.Recent != "" {
		recent = strings.Split(l.Recent, "\n")
	}
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	prompt := aboutPrompt(s.aboutState(ctx, *l, now), now, recent)
	for range writeTries {
		raw, err := s.Write(ctx, prompt)
		if err != nil {
			return
		}
		text, ok := cleanAbout(raw)
		if !ok || similarToAny(text, recent) {
			continue
		}
		recent = append(recent, text)
		l.AutoText, l.Period = text, s.Build
		l.Recent = strings.Join(recent[max(0, len(recent)-keepRecent):], "\n")
		return
	}
}

// nextSlot picks a random minute in the first window that starts after now.
func nextSlot(now time.Time) time.Time {
	wib := now.In(store.WIB)
	for day := 0; ; day++ {
		for _, slot := range aboutSlots {
			start := time.Date(wib.Year(), wib.Month(), wib.Day()+day, 0, slot.start, 0, 0, store.WIB)
			if start.After(wib) {
				return start.Add(time.Duration(rand.IntN(slot.spread*60)) * time.Second) //nolint:gosec // timing jitter, not a secret
			}
		}
	}
}

// aboutState names the most important true state; the text may claim only this.
func (s *Service) aboutState(ctx context.Context, l store.BotLabel, now time.Time) string {
	if s.Offline != nil && s.Offline() {
		return "lagi offline, belum bisa bales"
	}
	if s.Build != "" && l.Period != "" && s.Build != l.Period {
		return "baru aja diperbarui"
	}
	chats, err := s.DB.ChatsOnDay(ctx, store.WIBDay(now))
	if err != nil {
		return "biasa aja"
	}
	switch perHour := chats / int64(max(1, now.In(store.WIB).Hour())); {
	case perHour >= busyPerHour:
		return "lagi rame, banyak chat masuk"
	case perHour < quietPerHour:
		return "lagi sepi, dikit yang chat"
	}
	return "biasa aja"
}

func aboutPrompt(state string, now time.Time, recent []string) string {
	hour := now.In(store.WIB).Hour()
	part := "malam"
	switch {
	case hour < 11:
		part = "pagi"
	case hour < 15:
		part = "siang"
	case hour < 18:
		part = "sore"
	}
	var b strings.Builder
	fmt.Fprintf(&b, `Write your own WhatsApp About line, the short text people see on your profile.

Only facts you may use:
- state: %s
- time of day: %s
- things you can do: bikin stiker, download video, cari gambar, edit foto, kuis

Rules:
- One line, at most %d characters, casual Indonesian in your own voice, lowercase start.
- Sound like a person typing it in a second, not a slogan, ad or greeting.
- Never invent an event, activity, place, meal or feeling's cause. Never mention people, chats' contents, numbers or links.
- Mention a feature only if it fits naturally; usually leave it out.
- Reply with the line only, no quotes.`, state, part, autoAboutRunes)
	if len(recent) > 0 {
		b.WriteString("\n\nAlready used, write something clearly different:\n- " + strings.Join(recent, "\n- "))
	}
	return b.String()
}

var aboutForbiddenRe = regexp.MustCompile(`(?i)[\r\n@—{}<>]|https?:|www\.|\d{4,}`)

// cleanAbout accepts model output only when it is one short plain line.
func cleanAbout(raw string) (string, bool) {
	text := strings.TrimSpace(strings.Trim(strings.TrimSpace(raw), "\"'`“”*_"))
	if n := utf8.RuneCountInString(text); n == 0 || n > autoAboutRunes || aboutForbiddenRe.MatchString(text) {
		return "", false
	}
	return text, true
}

// similarToAny reports whether most words of text already appeared together.
func similarToAny(text string, previous []string) bool {
	words := wordSet(text)
	for _, p := range previous {
		other, shared := wordSet(p), 0
		for w := range words {
			if other[w] {
				shared++
			}
		}
		if shared*2 > min(len(words), len(other)) {
			return true
		}
	}
	return false
}

func wordSet(s string) map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.Fields(strings.ToLower(s)) {
		if w = strings.Trim(w, ".,!?…"); w != "" {
			set[w] = true
		}
	}
	return set
}
