// Package wa is the WhatsApp transport layer: whatsmeow client supervision
// (v1 connection/client.js), pairing (v1 connection/pairing.js + wa.js), and
// outbound sending (v1 connection/send.js). Ingest of inbound messages lives in
// internal/wa/ingest (parallel lane).
package wa

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/skip2/go-qrcode"
	"go.mau.fi/whatsmeow"
	waCompanionReg "go.mau.fi/whatsmeow/proto/waCompanionReg"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"

	"github.com/imlangley/rhinzero-go/internal/config"
	appstore "github.com/imlangley/rhinzero-go/internal/store"
)

// State is the connection lifecycle reported to /readyz (v1 readiness contract).
type State string

const (
	StateDisconnected State = "disconnected"
	StateConnecting   State = "connecting"
	StatePairing      State = "pairing"
	StateConnected    State = "connected"
	StateLoggedOut    State = "logged_out"
	StateReplaced     State = "replaced"
)

// Options configures Service.
type Options struct {
	// Store supplies the whatsmeow sqlstore container (store.DB.Whatsmeow()).
	Store *appstore.DB
	// Env carries the typed WA env contract.
	Env config.Env
	// Logger for service events.
	Logger *slog.Logger
	// OnTerminal fires exactly once per terminal condition: "logged_out",
	// "replaced" or "max_reconnect". The app layer exits/relaunches on it.
	OnTerminal func(reason string)
	// CallPolicy resolves the live cfg.call {block, reject} (v1 index.js:637).
	// Nil = never react to calls.
	CallPolicy func() (block, reject bool)
}

// waLogger adapts *slog.Logger onto whatsmeow's waLog interface.
type waLogger struct{ log *slog.Logger }

func (l *waLogger) Sub(string) waLog.Logger   { return l }
func (l *waLogger) Warnf(f string, a ...any)  { l.log.Warn(fmt.Sprintf(f, a...)) }
func (l *waLogger) Errorf(f string, a ...any) { l.log.Error(fmt.Sprintf(f, a...)) }
func (l *waLogger) Infof(f string, a ...any)  { l.log.Info(fmt.Sprintf(f, a...)) }
func (l *waLogger) Debugf(f string, a ...any) { l.log.Debug(fmt.Sprintf(f, a...)) }

// Service wraps *whatsmeow.Client with the v1 close-supervisor invariants.
// All exported methods are safe for concurrent use.
type Service struct {
	opts Options

	client  *whatsmeow.Client
	pairMgr *PairManager

	handlerMu sync.RWMutex
	handlers  []func(any)
	evtCh     chan func() // serialized async handler pump (order-preserving)

	statusStory func() (reactOn bool, emojis []string, readSW bool) // set by app (cfg.reactsw/autoreadsw)

	mu         sync.Mutex
	state      State
	failures   int // consecutive disconnects since last success
	terminated bool

	cancel context.CancelFunc
}

// New builds a Service. Boot opens the connection.
func New(opts Options) (*Service, error) {
	if opts.Store == nil {
		return nil, errors.New("wa: Store is required")
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.Env.MaxReconnect <= 0 {
		opts.Env.MaxReconnect = 10
	}
	return &Service{
		opts:  opts,
		state: StateDisconnected,
		// ponytail: one slow AI turn must not freeze whatsmeow's stream loop
		// (live: "Node handling took 697s") — bounded FIFO pump keeps order.
		evtCh: make(chan func(), 256),
	}, nil
}

// pump runs the serialized handler fan-out. Started by Boot; exits on ctx.
func (s *Service) pump(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case h := <-s.evtCh:
			h()
		}
	}
}

// Boot creates the whatsmeow client, connects, and starts pairing when the
// stored session is not logged in. Safe to call once; a second call is a no-op.
func (s *Service) Boot(ctx context.Context) error {
	s.mu.Lock()
	if s.client != nil {
		s.mu.Unlock()
		return nil
	}
	container := s.opts.Store.Whatsmeow()
	if container == nil {
		s.mu.Unlock()
		return errors.New("wa: whatsmeow container not opened (store Options.WhatsmeowPath missing)")
	}

	ctx, s.cancel = context.WithCancel(ctx)
	go s.pump(ctx)

	// Device identity overrides (v1 resolveDeviceOverrides): unset env means
	// keep whatsmeow's own default identity — overriding the browser breaks
	// pairing crypto, so only explicit values are applied, before NewClient.
	applyDeviceOverrides(s.opts.Env)

	device, err := container.GetFirstDevice(ctx)
	if err != nil {
		s.mu.Unlock()
		return fmt.Errorf("wa: load device: %w", err)
	}
	s.client = whatsmeow.NewClient(device, &waLogger{s.opts.Logger})
	s.client.AddEventHandler(s.handleEvent)
	s.mu.Unlock()

	s.setState(StateConnecting)
	if err := s.client.ConnectContext(ctx); err != nil {
		if !errors.Is(err, whatsmeow.ErrAlreadyConnected) {
			s.setState(StateDisconnected)
			return fmt.Errorf("wa: connect: %w", err)
		}
	}

	if s.client.IsLoggedIn() {
		s.setState(StateConnected)
		if s.opts.Env.MarkOnline {
			// Announce presence so the server pushes messages immediately
			// (v1 markOnlineOnConnect comment).
			go func() {
				pctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if err := s.client.SendPresence(pctx, types.PresenceAvailable); err != nil {
					s.opts.Logger.Warn("wa_presence_failed", "err", err)
				}
			}()
		}
		return nil
	}

	// Unpaired: run the pairing supervisor.
	s.setState(StatePairing)
	s.mu.Lock()
	s.pairMgr = NewPairManager(PairOptions{
		CodeClient:    &whatsmeowCodeClient{client: s.client},
		Mode:          s.opts.Env.PairingMode,
		Phone:         s.opts.Env.WAPhoneNumber,
		RetryInterval: s.opts.Env.PairingRetry,
		RetryMax:      s.opts.Env.PairingRetryMax,
		QRPNGPath:     s.opts.Env.QRPNGPath,
		Logger:        s.opts.Logger,
	})
	s.mu.Unlock()
	go s.pairMgr.Run(ctx)
	return nil
}

// applyDeviceOverrides mutates whatsmeow's package-level DeviceProps (the
// documented extension point; it must happen before client creation).
func applyDeviceOverrides(env config.Env) {
	if env.DeviceOSName == "" && env.DeviceOSVersion == "" && env.DeviceBrowser == "" {
		return
	}
	if env.DeviceOSName != "" {
		store.DeviceProps.Os = proto.String(env.DeviceOSName)
	}
	if env.DeviceOSVersion != "" {
		var v [3]uint32
		parts := strings.SplitN(env.DeviceOSVersion, ".", 3)
		for i, p := range parts {
			if n, err := strconv.ParseUint(p, 10, 32); err == nil {
				v[i] = uint32(n)
			}
		}
		store.SetOSInfo(firstNonEmpty(env.DeviceOSName, store.DeviceProps.GetOs()), v)
	}
	if env.DeviceBrowser != "" {
		// Map common browser names onto PlatformType; unknown → Chrome.
		switch strings.ToLower(env.DeviceBrowser) {
		case "firefox":
			store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_FIREFOX.Enum()
		case "chrome":
			store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_CHROME.Enum()
		case "edge":
			store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_EDGE.Enum()
		case "safari":
			store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_SAFARI.Enum()
		default:
			store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_CHROME.Enum()
		}
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// State returns the current connection state string (health provider hook).
func (s *Service) State() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.state)
}

// RegisterHandler subscribes fn to every whatsmeow event (ingest lane hooks
// message/receipt/group events here).
func (s *Service) RegisterHandler(fn func(any)) {
	s.handlerMu.Lock()
	defer s.handlerMu.Unlock()
	s.handlers = append(s.handlers, fn)
}

// Sender returns the outbound sender bound to this client.
func (s *Service) Sender() *Sender {
	return &Sender{client: s.client, logger: s.opts.Logger}
}

// Client exposes the underlying whatsmeow client for the app adapter, whose
// media download and group IQs call client-level APIs Sender doesn't wrap.
func (s *Service) Client() *whatsmeow.Client { return s.client }

// ResolveLIDToPN best-effort resolves a "<digits>@lid" string to its phone
// form via whatsmeow's LID store. Returns "" for non-LIDs or unknown mapping.
// Callers should prefer the stanza's own SenderAlt and only fall back here;
// this is never used on the inbound hot path.
func (s *Service) ResolveLIDToPN(ctx context.Context, jid string) string {
	l, err := types.ParseJID(jid)
	if err != nil || l.Server != types.HiddenUserServer || l.IsEmpty() || s.client == nil {
		return ""
	}
	pn, err := s.client.Store.LIDs.GetPNForLID(ctx, l)
	if err != nil || pn.IsEmpty() {
		return ""
	}
	return pn.String()
}

// SetStatusStoryPolicy wires the live status-story policy (v1 cfg.reactsw +
// cfg.autoreadsw): reactOn with emojis reacts to stories, else readSW marks
// them read. Call once after boot; nil clears.
func (s *Service) SetStatusStoryPolicy(fn func() (reactOn bool, emojis []string, readSW bool)) {
	s.statusStory = fn
}

// Disconnect stops the event loop and closes the websocket cleanly.
func (s *Service) Disconnect() {
	s.mu.Lock()
	cancel := s.cancel
	s.cancel = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if s.client != nil {
		s.client.Disconnect() // self-initiated: no Disconnected event fired
	}
	s.setState(StateDisconnected)
}

// handleEvent is the whatsmeow event hook: supervision + fan-out.
func (s *Service) handleEvent(evt any) {
	switch e := evt.(type) {
	case *events.Connected:
		s.mu.Lock()
		s.failures = 0
		s.state = StateConnected
		s.mu.Unlock()
		s.opts.Logger.Info("wa_connected")

	case *events.Disconnected:
		s.superviseDisconnect()

	case *events.LoggedOut:
		// Terminal: session can never resume. whatsmeow already deleted the
		// stored credentials for device_removed/connect-failure logouts; delete
		// defensively for the stream-error case so a relaunch re-pairs (v1
		// logged_out_credentials_cleared).
		s.mu.Lock()
		s.state = StateLoggedOut
		terminated := s.terminated
		s.terminated = true
		s.mu.Unlock()
		s.opts.Logger.Error("wa_logged_out", "on_connect", e.OnConnect, "reason", int(e.Reason))
		s.clearCredentials()
		if !terminated && s.opts.OnTerminal != nil {
			s.opts.OnTerminal("logged_out")
		}

	case *events.StreamReplaced:
		// Terminal: NEVER fight another active process on this number.
		s.mu.Lock()
		s.state = StateReplaced
		terminated := s.terminated
		s.terminated = true
		s.mu.Unlock()
		s.opts.Logger.Error("wa_stream_replaced", "reason", "another process linked this session")
		if !terminated && s.opts.OnTerminal != nil {
			s.opts.OnTerminal("replaced")
		}

	case *events.QR:
		// Bridge QR rotations to the pairing supervisor.
		s.mu.Lock()
		pm := s.pairMgr
		s.mu.Unlock()
		if pm != nil && len(e.Codes) > 0 {
			pm.PushQR(e.Codes[0])
		}

	case *events.PairSuccess:
		s.opts.Logger.Info("wa_pair_success", "jid", e.ID.String())

	case *events.PairError:
		s.opts.Logger.Warn("wa_pair_error", "err", fmt.Sprint(e.Error))

	case *events.CallOffer:
		// v1 index.js:637 handleIncomingCall: reject and optionally block.
		if s.opts.CallPolicy == nil {
			return
		}
		block, reject := s.opts.CallPolicy()
		from := e.CallCreator
		if e.From.Server == types.DefaultUserServer {
			from = e.From
		}
		if !reject && !block {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if reject && s.client != nil {
			if err := s.client.RejectCall(ctx, from, e.CallID); err != nil {
				s.opts.Logger.Warn("call_reject_failed", "err", err)
			} else {
				s.opts.Logger.Info("call_rejected")
			}
			if _, err := s.client.SendMessage(ctx, from, &waE2E.Message{Conversation: proto.String("JANGAN TELFON!")}); err != nil {
				s.opts.Logger.Warn("call_reply_failed", "err", err)
			}
		}
		if block {
			// v1 replies with the block notice + owner contact before blocking.
			if _, err := s.client.SendMessage(ctx, from, &waE2E.Message{Conversation: proto.String("*KAMU TELAH DI BLOKIR!*\n- Menelfon tidak diizinkan\n> _Hubungi owner untuk unblock_")}); err != nil {
				s.opts.Logger.Warn("call_block_reply_failed", "err", err)
			}
			// ponytail: whatsmeow has no block API for multidevice — skip the
			// v1 privacy.blockUser tail; the reject+notice is the live policy
			// anyway (v1 live cfg.call.block=false).
		}

	default:
		s.handleStatusStory(evt)
	}
	s.fanOut(evt)
}

// handleStatusStory reacts to / reads status@broadcast updates (v1
// index.js:424-442): cfg.reactsw.on → random emoji react; else
// cfg.autoreadsw → read receipt. Everything else ignores stories. The policy
// closure (SetStatusStoryPolicy) carries both live flags.
func (s *Service) handleStatusStory(evt any) {
	msg, ok := evt.(*events.Message)
	if !ok || msg == nil || msg.Info.Chat.Server != "broadcast" || msg.Info.Chat.User != "status" || msg.Info.IsFromMe {
		return
	}
	var reactswOn bool
	var emojis []string
	readsw := false
	if s.statusStory != nil {
		reactswOn, emojis, readsw = s.statusStory()
	}
	if reactswOn && len(emojis) > 0 && s.client != nil {
		emoji := emojis[time.Now().UnixNano()%int64(len(emojis))]
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := s.client.SendMessage(ctx, msg.Info.Chat, s.client.BuildReaction(
			msg.Info.Chat, msg.Info.MessageSource.Sender, msg.Info.ID, emoji)); err != nil {
			s.opts.Logger.Warn("status_react_failed", "err", err)
		}
		return
	}
	if readsw && msg.Info.ID != "" && s.client != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := s.client.MarkRead(ctx, []types.MessageID{msg.Info.ID}, time.Now(), msg.Info.Chat, msg.Info.Sender); err != nil {
			s.opts.Logger.Warn("status_read_failed", "err", err)
		}
	}
}

// fanOut delivers evt to registered handlers on the async pump.
func (s *Service) fanOut(evt any) {
	s.handlerMu.RLock()
	handlers := append([]func(any){}, s.handlers...)
	s.handlerMu.RUnlock()
	if len(handlers) == 0 || s.evtCh == nil {
		return
	}
	// Async fan-out: a slow handler (AI turn, media download) must never block
	// whatsmeow's stream loop; the pump keeps per-event order. Supervision
	// above stays synchronous.
	e := evt
	s.evtCh <- func() {
		for _, h := range handlers {
			h(e)
		}
	}
}

// superviseDisconnect tracks consecutive transient disconnects. whatsmeow's
// built-in auto-reconnect owns the actual retries; if it keeps failing past
// MaxReconnect we escalate to OnTerminal (v1 reconnect_gave_up → relaunch).
func (s *Service) superviseDisconnect() {
	s.mu.Lock()
	s.failures++
	s.state = StateDisconnected
	failures := s.failures
	terminated := s.terminated
	if failures >= s.opts.Env.MaxReconnect {
		s.terminated = true
	}
	s.mu.Unlock()

	s.opts.Logger.Warn("wa_disconnected", "consecutive_failures", failures,
		"max_reconnect", s.opts.Env.MaxReconnect)
	if failures >= s.opts.Env.MaxReconnect && !terminated && s.opts.OnTerminal != nil {
		s.opts.OnTerminal("max_reconnect")
	}
}

func (s *Service) setState(st State) {
	s.mu.Lock()
	s.state = st
	s.mu.Unlock()
}

func (s *Service) clearCredentials() {
	if s.client == nil || s.client.Store == nil || s.client.Store.ID == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.client.Store.Delete(ctx); err != nil {
		s.opts.Logger.Error("wa_credentials_clear_failed", "err", err)
	} else {
		s.opts.Logger.Info("wa_credentials_cleared")
	}
}

// WriteQRPNG renders qr as a PNG at path (640px, EC level M), written atomically
// with 0600 perms (v1 renderQrToPng, but without leaving partial files behind).
func WriteQRPNG(qr, path string) error {
	if path == "" {
		return errors.New("wa: qr png path is empty")
	}
	png, err := qrcode.Encode(qr, qrcode.Medium, 640)
	if err != nil {
		return fmt.Errorf("wa: encode qr: %w", err)
	}
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("wa: create qr dir: %w", err)
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".qr-*.png")
	if err != nil {
		return fmt.Errorf("wa: temp qr file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = tmp.Close(); _ = os.Remove(tmpName) }
	if _, err := tmp.Write(png); err != nil {
		cleanup()
		return fmt.Errorf("wa: write qr: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("wa: sync qr: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("wa: close qr: %w", err)
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		cleanup()
		return fmt.Errorf("wa: chmod qr: %w", err)
	}
	// Windows rename cannot clobber: remove the stale QR first (best-effort).
	_ = os.Remove(path)
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("wa: rename qr: %w", err)
	}
	return nil
}

// IsRateLimited reports whether err is the link-code 429 rate-overlimit
// response (v1 isRateLimitError).
func IsRateLimited(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "429") ||
		strings.Contains(msg, "rate-overlimit") ||
		strings.Contains(msg, "rate-over") ||
		strings.Contains(msg, "rate limit")
}

// whatsmeowCodeClient adapts *whatsmeow.Client onto the narrow CodeClient
// interface used by PairManager (keeps pairing unit-testable).
type whatsmeowCodeClient struct{ client *whatsmeow.Client }

func (w *whatsmeowCodeClient) RequestPairCode(ctx context.Context, phone string) (string, error) {
	// showPushNotification=true, clientType Chrome — matches v1
	// requestPairingCode(digits, true) web-client behavior.
	return w.client.PairPhone(ctx, phone, true, whatsmeow.PairClientChrome, "Chrome (Linux)")
}
