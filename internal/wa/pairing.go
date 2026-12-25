// pairing.go — v1 connection/pairing.js + connection/wa.js pairing supervisor.
//
// `code` mode (default): request a link code for WA_PHONE_NUMBER. When the
// endpoint answers 429 (rate-overlimit), the QR the server keeps pushing is the
// live fallback and the code endpoint is re-polled in the background with the
// configured interval until PairingRetryMax is reached.
//
// `qr` mode: never request a link code; rely on the QR only.
//
// PairManager is transport-narrow: it depends on CodeClient (link-code request)
// plus a QR source, so unit tests verify code requests, 429→QR fallback, PNG
// writes and retry caps without touching WhatsApp servers.
package wa

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// CodeClient is the narrow link-code transport (satisfied by
// whatsmeowCodeClient; fakes in tests).
type CodeClient interface {
	// RequestPairCode requests a pairing code for the given phone digits and
	// returns the server-minted 8-char code the phone must type.
	RequestPairCode(ctx context.Context, phone string) (string, error)
}

// PairOptions configures PairManager.
type PairOptions struct {
	CodeClient    CodeClient
	Mode          string        // "code" | "qr" (normalized by config.Env)
	Phone         string        // digits only; empty disables code pairing
	RetryInterval time.Duration // 429 retry interval (WA_PAIRING_RETRY_MS)
	RetryMax      int           // background code retries after a 429
	QRPNGPath     string        // where the scannable QR PNG is written
	Logger        *slog.Logger
}

// PairManager runs the pairing loop. Run blocks until pairing succeeds or the
// context is cancelled; the Service keeps the websocket up meanwhile.
type PairManager struct {
	opts PairOptions

	// qrCh receives rotated QR payloads from the Service event bridge.
	qrCh chan string

	mu       sync.Mutex
	status   string // "requesting_code" | "rate_limited_qr_fallback" | "qr_only" | "code_issued" | "paired"
	code     string // last server-minted pairing code (display only)
	lastQR   string
	secrets  [][2]string        // replaced secrets, old then new, for codes still to be shown
	stopQRs  context.CancelFunc // ends the current rotation
	qrWrites int
	attempts int
	stopped  bool
	paired   bool // genuine PairSuccess recorded; blocks status overwrite/code request

	// pairedCh is closed once the device is ACTUALLY paired (PairSuccess).
	// Issuing a link code only means the server minted a code — it must never
	// be reported as logged in.
	pairedOnce sync.Once
	pairedCh   chan struct{}
	freshCh    chan struct{} // a new connection brought new QR codes
}

// How long WhatsApp shows the first QR code of a connection, and each next one.
const (
	firstQRTime = 60 * time.Second
	nextQRTime  = 20 * time.Second
)

// ShowQRs shows the codes of one connection in turn. When they run out the
// connection ends as well, so neither a QR nor a link code works any more.
func (p *PairManager) ShowQRs(ctx context.Context, codes []string) {
	p.showQRs(ctx, codes, firstQRTime, nextQRTime)
}

func (p *PairManager) showQRs(ctx context.Context, codes []string, first, next time.Duration) {
	ctx, cancel := context.WithCancel(ctx)
	p.mu.Lock()
	if p.stopQRs != nil {
		p.stopQRs()
	}
	p.stopQRs, p.secrets = cancel, nil
	p.mu.Unlock()
	select {
	case p.freshCh <- struct{}{}:
	default:
	}
	go func() {
		defer cancel()
		wait := first
		for _, code := range codes {
			p.PushQR(p.withSecret(code))
			select {
			case <-time.After(wait):
			case <-p.pairedCh:
				return
			case <-ctx.Done():
				return
			}
			wait = next
		}
		p.Expire()
	}()
}

// Expire takes away a QR and a link code that no longer work.
func (p *PairManager) Expire() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopQRs != nil {
		p.stopQRs()
	}
	p.code, p.lastQR = "", ""
}

// SwapSecret follows WhatsApp replacing the secret inside the codes.
func (p *PairManager) SwapSecret(old, now string) {
	p.mu.Lock()
	p.secrets = append(p.secrets, [2]string{old, now})
	shown := p.lastQR
	p.mu.Unlock()
	if shown != "" {
		p.PushQR(p.withSecret(shown))
	}
}

func (p *PairManager) withSecret(code string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, s := range p.secrets {
		code = strings.ReplaceAll(code, s[0], s[1])
	}
	return code
}

// MarkPaired records a genuine PairSuccess and stops the pairing loop. Safe to
// call more than once and from the event goroutine.
func (p *PairManager) MarkPaired() {
	p.pairedOnce.Do(func() {
		p.mu.Lock()
		p.paired = true
		p.status = "paired"
		p.mu.Unlock()
		close(p.pairedCh)
	})
}

// setStatus writes status unless a genuine PairSuccess already latched it, so a
// late Run can never downgrade "paired" back to a pre-pairing status.
func (p *PairManager) setStatus(s string) {
	p.mu.Lock()
	if !p.paired {
		p.status = s
	}
	p.mu.Unlock()
}

// NewPairManager builds a pairing supervisor.
func NewPairManager(opts PairOptions) *PairManager {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.RetryInterval <= 0 {
		opts.RetryInterval = 90 * time.Second
	}
	if opts.RetryMax <= 0 {
		opts.RetryMax = 8
	}
	return &PairManager{opts: opts, qrCh: make(chan string, 8), status: "starting", pairedCh: make(chan struct{}), freshCh: make(chan struct{}, 1)}
}

// PushQR delivers a fresh QR payload (called from the event bridge).
func (p *PairManager) PushQR(qr string) {
	if qr == "" {
		return
	}
	select {
	case p.qrCh <- qr:
	default:
		// Drop stale QRs faster than the loop drains them; only the newest
		// matters (v1 rotates the hosted object on every auth_qr too).
		select {
		case <-p.qrCh:
		default:
		}
		select {
		case p.qrCh <- qr:
		default:
		}
	}
}

// Status returns the current pairing status for the health layer.
func (p *PairManager) Status() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status
}

// Attempts returns how many link-code requests were made (test hook).
func (p *PairManager) Attempts() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.attempts
}

// Run drives the pairing loop until paired or ctx is done. If a genuine
// PairSuccess already landed before Run started (MarkPaired closed pairedCh),
// Run returns immediately without overwriting the paired status or requesting a
// link code the phone no longer needs.
func (p *PairManager) Run(ctx context.Context) {
	select {
	case <-p.pairedCh:
		p.opts.Logger.Info("pairing_already_complete")
		return
	default:
	}

	mode := p.opts.Mode
	if mode == "qr" {
		p.setStatus("qr_only")
		p.opts.Logger.Info("pairing_qr_mode")
	} else {
		p.setStatus("requesting_code")
		p.opts.Logger.Info("pairing_mode", "mode", "code", "has_phone", p.opts.Phone != "")
	}

	var retryTimer *time.Timer
	var retryC <-chan time.Time
	if mode == "code" && p.opts.Phone != "" {
		_ = p.attemptCode(ctx) // logged; the QR stays
		if p.Status() == "rate_limited_qr_fallback" {
			retryTimer = time.NewTimer(p.opts.RetryInterval)
			retryC = retryTimer.C
		}
	}

	for {
		select {
		case qr := <-p.qrCh:
			p.writeQR(qr)
		case <-p.pairedCh:
			if retryTimer != nil {
				retryTimer.Stop()
			}
			p.opts.Logger.Info("pairing_complete")
			return
		case <-retryC:
			// Code endpoint may have drained its bucket — re-poll (v1
			// schedulePairingCodeRetry), until the retry cap.
			select {
			case qr := <-p.qrCh:
				p.writeQR(qr)
			default:
			}
			_ = p.attemptCode(ctx) // logged; the QR stays
			p.mu.Lock()
			// RetryMax caps the retries after the initial request:
			// total attempts <= 1 + RetryMax.
			capped := p.attempts >= p.opts.RetryMax+1
			p.mu.Unlock()
			if p.Status() != "rate_limited_qr_fallback" {
				return
			}
			if capped {
				p.opts.Logger.Info("pairing_code_retry_giving_up",
					"attempts", p.Attempts(), "max", p.opts.RetryMax)
				return
			}
			retryTimer.Reset(p.opts.RetryInterval)
		case <-ctx.Done():
			p.mu.Lock()
			p.stopped = true
			p.mu.Unlock()
			if retryTimer != nil {
				retryTimer.Stop()
			}
			return
		}
	}
}

// attemptCode requests a link code once, classifying rate limits (429 → QR
// fallback) and hard failures (log + QR stays available).
func (p *PairManager) attemptCode(ctx context.Context) error {
	if p.isPaired() {
		// A genuine PairSuccess already landed: never request a code the phone
		// no longer needs, and never rewrite the paired status.
		return nil
	}
	if p.opts.Phone == "" {
		p.opts.Logger.Warn("pairing_code_skipped", "reason", "WA_PHONE_NUMBER not set")
		p.setStatus("qr_only")
		return errNoPairPhone
	}
	if p.opts.CodeClient == nil {
		p.opts.Logger.Warn("pairing_code_skipped", "reason", "no code transport")
		p.setStatus("qr_only")
		return errors.New("wa: no code transport")
	}
	reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	p.mu.Lock()
	p.attempts++
	p.mu.Unlock()
	code, err := p.opts.CodeClient.RequestPairCode(reqCtx, p.opts.Phone)
	switch {
	case err == nil:
		p.mu.Lock()
		p.code = code
		p.mu.Unlock()
		// A server-minted code is NOT a paired device: the phone still has to
		// type it. Only events.PairSuccess marks the session paired.
		p.setStatus("code_issued")
		// Server-minted code is what the phone types; display it grouped.
		p.opts.Logger.Info("pairing_code_ready", "display", groupCode(code))
	case IsRateLimited(err):
		p.setStatus("rate_limited_qr_fallback")
		p.opts.Logger.Warn("pairing_code_rate_limited",
			"reason", err.Error(), "fallback", "qr", "retry_ms", p.opts.RetryInterval.Milliseconds())
	default:
		p.opts.Logger.Info("pairing_code_skipped", "reason", err.Error())
	}
	return err
}

var errNoPairPhone = errors.New("wa: WA_PHONE_NUMBER is not set")

// isPaired reports whether a genuine PairSuccess has been recorded.
func (p *PairManager) isPaired() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.paired
}

// writeQR renders one QR rotation to the PNG path (best-effort; storage trouble
// never blocks pairing — v1 renderQrToPng returns null on failure).
func (p *PairManager) writeQR(qr string) {
	if p.opts.QRPNGPath == "" {
		return
	}
	if err := WriteQRPNG(qr, p.opts.QRPNGPath); err != nil {
		p.opts.Logger.Warn("pairing_qr_render_failed", "reason", err.Error())
		return
	}
	p.mu.Lock()
	p.lastQR = qr
	p.qrWrites++
	p.mu.Unlock()
	p.opts.Logger.Info("pairing_qr_ready", "png", p.opts.QRPNGPath,
		"hint", "scan with WhatsApp -> Linked devices -> Link a device")
}

// groupCode formats an 8-char pairing code as XXXX-XXXX (v1 display format).
func groupCode(code string) string {
	if len(code) == 8 {
		return code[:4] + "-" + code[4:]
	}
	return code
}
