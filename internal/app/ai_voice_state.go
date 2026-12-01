package app

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/tts"
)

// v1 toolkit/voiceCircuitBreaker.js keeps transient failures for five minutes.
// Chat+sender scope is narrower than v1's global sender map; no timer is needed.
type aiVoiceState struct {
	mu    sync.Mutex
	until map[string]time.Time
}

func (s *aiVoiceState) blocked(chat, sender string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := chat + "\x00" + sender
	until := s.until[key]
	if !now.Before(until) {
		delete(s.until, key)
		return false
	}
	return true
}

func (s *aiVoiceState) record(chat, sender string, err error, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := chat + "\x00" + sender
	if err == nil {
		delete(s.until, key)
		return
	}
	var usage *dispatch.UsageError
	if errors.Is(err, context.Canceled) || errors.As(err, &usage) || errors.Is(err, tts.ErrUsage) {
		return
	}
	// These are safe error classifications, not upstream bodies or key values.
	message := strings.ToLower(err.Error())
	for _, permanent := range []string{"http 401", "unauthorized", "http 403", "quota_exceeded", "quota exceeded", "account suspended", "plan exceeded"} {
		if strings.Contains(message, permanent) {
			return
		}
	}
	if s.until == nil {
		s.until = make(map[string]time.Time)
	}
	for key, until := range s.until {
		if !now.Before(until) {
			delete(s.until, key)
		}
	}
	if len(s.until) >= 500 {
		var oldest string
		for key := range s.until {
			if oldest == "" || s.until[key].Before(s.until[oldest]) {
				oldest = key
			}
		}
		delete(s.until, oldest)
	}
	s.until[key] = now.Add(5 * time.Minute)
}
