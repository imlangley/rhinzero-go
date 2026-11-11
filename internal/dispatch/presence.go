// presence.go — the composing chatstate renewal that keeps the typing
// indicator alive while one command handler runs.
//
// v1 parity (helpers/interactive/runtimeHelpers.js withThinkingPresence):
// one composing ping before the work, a renewal every
// THINKING_PRESENCE_INTERVAL (4.5s), a hard THINKING_PRESENCE_MAX (120s) stop,
// and exactly one paused after the work finished.
//
// v2 hardening on top of that shape:
//   - every send is bounded by a timeout and inherits the handler context, so
//     a dead socket can never park the dispatcher goroutine;
//   - the renewal goroutine is canceled AND joined before paused is sent, so
//     no composing ping can land after the final paused;
//   - the final paused runs on a detached short-lived context, so a canceled
//     request does not silently drop the indicator cleanup.
//
// One session per dispatch: no global registry, no refcount, no extra user
// config, nothing to leak between messages.
package dispatch

import (
	"context"
	"sync"
	"time"
)

// v1 runtimeHelpers.js:10-11 (THINKING_PRESENCE_INTERVAL / THINKING_PRESENCE_MAX)
// plus the v2 send bounds.
const (
	typingRenewInterval  = 4500 * time.Millisecond
	typingRenewCap       = 120 * time.Second
	typingSendTimeout    = 5 * time.Second
	typingCleanupTimeout = 2 * time.Second
)

// typingSession owns the renewal goroutine for exactly one dispatch.
type typingSession struct {
	presence ChatPresence
	chatJID  string
	interval time.Duration
	cap      time.Duration
	timeout  time.Duration

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	stopOnce sync.Once
}

// startTypingSession sends the first composing ping and starts the renewal
// goroutine. A nil presence, an empty chat id or a nil context yields a nil
// session whose Stop is a no-op, so callers never branch on chatstate support.
func startTypingSession(ctx context.Context, presence ChatPresence, chatJID string, interval, cap, timeout time.Duration) *typingSession {
	if presence == nil || chatJID == "" || ctx == nil {
		return nil
	}
	if interval <= 0 {
		interval = typingRenewInterval
	}
	if cap <= 0 {
		cap = typingRenewCap
	}
	if timeout <= 0 {
		timeout = typingSendTimeout
	}
	sessionCtx, cancel := context.WithCancel(ctx)
	s := &typingSession{
		presence: presence,
		chatJID:  chatJID,
		interval: interval,
		cap:      cap,
		timeout:  timeout,
		ctx:      sessionCtx,
		cancel:   cancel,
		done:     make(chan struct{}),
	}
	// v1 awaits the first ping before starting the interval.
	s.send(sessionCtx, true)
	go s.renew()
	return s
}

// renew pings composing until the handler context ends, the session is
// stopped, or the 120s-style cap fires (v1 maxTimer clears the interval).
func (s *typingSession) renew() {
	defer close(s.done)
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	limit := time.NewTimer(s.cap)
	defer limit.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-limit.C:
			return
		case <-ticker.C:
			s.send(s.ctx, true)
		}
	}
}

// Stop cancels and JOINS the renewal goroutine, then sends exactly one paused.
// The paused send is detached from cleanupParent's cancellation so a canceled
// request still clears the indicator. Safe to call more than once and on a nil
// session.
func (s *typingSession) Stop(cleanupParent context.Context) {
	if s == nil {
		return
	}
	s.stopOnce.Do(func() {
		s.cancel()
		<-s.done
		if cleanupParent == nil {
			cleanupParent = context.Background()
		}
		s.sendWithin(context.WithoutCancel(cleanupParent), false, typingCleanupTimeout)
	})
}

// send emits one chatstate bounded by the session's send timeout.
func (s *typingSession) send(ctx context.Context, composing bool) {
	s.sendWithin(ctx, composing, s.timeout)
}

// sendWithin emits one chatstate with an explicit timeout derived from ctx.
// Errors are ignored: presence is cosmetic and never fatal (v1 parity).
func (s *typingSession) sendWithin(ctx context.Context, composing bool, timeout time.Duration) {
	if s.presence == nil || ctx == nil {
		return
	}
	if timeout <= 0 {
		timeout = typingSendTimeout
	}
	sendCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_ = s.presence.SendChatState(sendCtx, s.chatJID, composing)
}
