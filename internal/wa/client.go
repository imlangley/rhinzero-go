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

// Terminal errors: the session cannot resume in this process. main returns
// them as a nonzero exit so systemd Restart=on-failure owns recovery.
var (
	ErrTerminalLoggedOut    = errors.New("wa: logged out (session cannot resume; re-pair required)")
	ErrTerminalReplaced     = errors.New("wa: session replaced by another process")
	ErrTerminalMaxReconnect = errors.New("wa: reconnect attempts exhausted")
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
	// sender is the ONE stable Sender for this Service: Sender() always
	// returns this pointer so the app adapter and every AddHook(ephemeral)
	// mutate the same hook list.
	sender *Sender

	handlerMu sync.RWMutex
	handlers  []func(any)
	evtCh     chan func() // serialized async handler pump (order-preserving)
	// auxCh carries non-message transport work (call policy, presence, status
	// story) OFF whatsmeow's synchronous stream callback. Fixed count, bounded,
	// tracked; saturation backpressures the ordered callback (never a
	// goroutine-per-event).
	auxCh chan func()

	statusStory func() (reactOn bool, emojis []string, readSW bool) // set by app (cfg.reactsw/autoreadsw)

	mu         sync.Mutex
	state      State
	failures   int // consecutive disconnects since last success
	terminated bool

	rootCtx context.Context // service lifecycle; background work derives from it
	wg      sync.WaitGroup  // joins the pump + aux worker
	cancel  context.CancelFunc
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
		// (live: "Node handling took 697s") — bounded FIFO pump keeps order;
		// aux is the fixed bounded lane for non-message transport work.
		evtCh:   make(chan func(), 256),
		auxCh:   make(chan func(), 64),
		sender:  &Sender{logger: opts.Logger},
		rootCtx: context.Background(),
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

// aux runs the fixed bounded auxiliary lane (call policy, presence, status
// story) so those network calls stay off whatsmeow's stream callback.
func (s *Service) aux(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case f := <-s.auxCh:
			f()
		}
	}
}

// enqueueAux routes bounded auxiliary transport work onto the fixed lane. It
// blocks while the lane is saturated (honest backpressure) but returns false
// immediately once the service context is cancelled, so it never hangs after
// shutdown.
func (s *Service) enqueueAux(f func()) bool {
	select {
	case <-s.rootCtx.Done():
		return false
	default:
	}
	select {
	case s.auxCh <- f:
		return true
	case <-s.rootCtx.Done():
		return false
	}
}

// Boot creates the whatsmeow client, connects, and starts pairing when the
// stored session has no credentials. Safe to call once; a second call is a no-op.
//
// Every worker this starts is tracked in s.wg, and every error path after the
// first worker starts cancels + joins them before returning: a failed Boot
// leaves no goroutine behind (and the App closes the DB right after).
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

	rootCtx, cancel := context.WithCancel(ctx)
	s.rootCtx = rootCtx
	s.cancel = cancel
	// Workers start only after every fallible step below has a deferred
	// teardown registered — no Add/Wait race and no leaked worker on error.
	s.wg.Add(2)
	go func() { defer s.wg.Done(); s.pump(rootCtx) }()
	go func() { defer s.wg.Done(); s.aux(rootCtx) }()
	started := true
	defer func() {
		if started {
			cancel()
			s.mu.Lock()
			c := s.client
			s.mu.Unlock()
			if c != nil {
				c.Disconnect() // stop whatsmeow's own goroutines on a failed boot
			}
			s.wg.Wait()
		}
	}()

	// Device identity overrides (v1 resolveDeviceOverrides): unset env means
	// keep whatsmeow's own default identity — overriding the browser breaks
	// pairing crypto, so only explicit values are applied, before NewClient.
	applyDeviceOverrides(s.opts.Env)

	device, err := container.GetFirstDevice(rootCtx)
	if err != nil {
		s.mu.Unlock()
		return fmt.Errorf("wa: load device: %w", err)
	}
	// Session decision comes from the STORED credentials, not IsLoggedIn right
	// after ConnectContext (that flips only once the auth handshake finishes):
	// a device with an ID is a stored session to resume; no ID means genuinely
	// unpaired and the QR/code pairing path must start now, before the first
	// QR event can arrive and be dropped.
	unpaired := needsPairing(device)

	client := whatsmeow.NewClient(device, &waLogger{s.opts.Logger})
	client.AddEventHandler(s.handleEvent)
	s.sender.setClient(client, rootCtx)
	s.client = client
	s.mu.Unlock()

	// Pairing starts BEFORE connecting so a QR that lands during the connect
	// handshake has a live PairManager to receive it.
	if unpaired {
		s.setState(StatePairing)
		pm := NewPairManager(PairOptions{
			CodeClient:    &whatsmeowCodeClient{client: client},
			Mode:          s.opts.Env.PairingMode,
			Phone:         s.opts.Env.WAPhoneNumber,
			RetryInterval: s.opts.Env.PairingRetry,
			RetryMax:      s.opts.Env.PairingRetryMax,
			QRPNGPath:     s.opts.Env.QRPNGPath,
			Logger:        s.opts.Logger,
		})
		s.mu.Lock()
		s.pairMgr = pm
		s.mu.Unlock()
		s.wg.Add(1)
		go func() { defer s.wg.Done(); pm.Run(rootCtx) }()
	} else {
		s.setState(StateConnecting)
	}

	if err := client.ConnectContext(rootCtx); err != nil {
		if !errors.Is(err, whatsmeow.ErrAlreadyConnected) {
			s.setState(StateDisconnected)
			return fmt.Errorf("wa: connect: %w", err)
		}
	}

	// A stored session is only "connected" once the real connection/auth event
	// arrives (handleEvent *events.Connected) — never on a presence proxy.
	if !unpaired && s.opts.Env.MarkOnline {
		// Announce presence so the server pushes messages immediately (v1
		// markOnlineOnConnect). Runs on the bounded aux lane, not a raw
		// untracked goroutine.
		s.enqueueAux(func() {
			pctx, cancel := context.WithTimeout(s.rootCtx, 10*time.Second)
			defer cancel()
			if err := client.SendPresence(pctx, types.PresenceAvailable); err != nil {
				s.opts.Logger.Warn("wa_presence_failed", "err", err)
			}
		})
	}

	started = false // workers now belong to the running service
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

// needsPairing reports whether the stored device is genuinely unpaired. The
// decision is the stored credential itself (device ID), not IsLoggedIn right
// after ConnectContext: an existing device must never start the pairing
// supervisor, and an empty one must start it before the first QR arrives.
func needsPairing(device *store.Device) bool {
	return device == nil || device.ID == nil || device.ID.IsEmpty()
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

// Sender returns the ONE outbound sender bound to this Service. It is the same
// pointer on every call, so hooks registered through any handle (the app
// adapter's, the ephemeral hook's) apply to every send path.
func (s *Service) Sender() *Sender { return s.sender }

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

// Disconnect cancels the service context, closes the websocket, and joins the
// service-owned workers. Idempotent; it does not touch the DB (the App closes
// the store only after this returns).
func (s *Service) Disconnect() { _ = s.DisconnectContext(context.Background()) }

// DisconnectContext is Disconnect with a join deadline. It returns ctx.Err()
// if service workers do not finish in time, so the caller can keep the store
// open instead of closing it underneath live workers.
func (s *Service) DisconnectContext(ctx context.Context) error {
	s.mu.Lock()
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if s.client != nil {
		s.client.Disconnect() // self-initiated: no Disconnected event fired
	}
	done := make(chan struct{})
	go func() {
		s.wg.Wait() // join pump + aux + pairing before returning
		close(done)
	}()
	select {
	case <-done:
		s.setState(StateDisconnected)
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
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
		fired := s.markTerminal(StateLoggedOut)
		s.opts.Logger.Error("wa_logged_out", "on_connect", e.OnConnect, "reason", int(e.Reason))
		s.clearCredentials()
		if fired && s.opts.OnTerminal != nil {
			s.opts.OnTerminal("logged_out")
		}

	case *events.StreamReplaced:
		// Terminal: NEVER fight another active process on this number.
		fired := s.markTerminal(StateReplaced)
		s.opts.Logger.Error("wa_stream_replaced", "reason", "another process linked this session")
		if fired && s.opts.OnTerminal != nil {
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
		// v1 index.js:637 handleIncomingCall: reject and optionally block. All
		// network work runs on the fixed bounded aux lane so the stream
		// callback stays short; call policy is never silently dropped — a
		// saturated lane backpressures the callback instead.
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
		client := s.client
		if client == nil {
			return
		}
		callID := e.CallID
		s.enqueueAux(func() {
			ctx, cancel := context.WithTimeout(s.rootCtx, 30*time.Second)
			defer cancel()
			if reject {
				if err := client.RejectCall(ctx, from, callID); err != nil {
					s.opts.Logger.Warn("call_reject_failed", "err", err)
				} else {
					s.opts.Logger.Info("call_rejected")
				}
				// v1 replies "JANGAN TELFON!" through the send pipeline.
				if _, err := s.sender.SendText(ctx, from, "JANGAN TELFON!"); err != nil {
					s.opts.Logger.Warn("call_reply_failed", "err", err)
				}
			}
			if !block {
				return
			}
			// Block FIRST via the real API; a rejected block must not claim the
			// user was blocked. The notice goes out only after success.
			if _, err := client.UpdateBlocklist(ctx, from, events.BlocklistChangeActionBlock, ""); err != nil {
				s.opts.Logger.Error("call_block_failed", "jid", from.String(), "err", err)
				return
			}
			s.opts.Logger.Info("call_blocked", "jid", from.String())
			// Notice through the stable Sender so policy hooks apply. WhatsApp
			// still delivers messages the blocker sends after blocking.
			if _, err := s.sender.SendText(ctx, from,
				"*KAMU TELAH DI BLOKIR!*\n- Menelfon tidak diizinkan\n> _Hubungi owner untuk unblock_"); err != nil {
				s.opts.Logger.Warn("call_block_reply_failed", "err", err)
			}
		})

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
		chat, senderJID, msgID := msg.Info.Chat, msg.Info.MessageSource.Sender, msg.Info.ID
		client := s.client
		s.enqueueAux(func() {
			ctx, cancel := context.WithTimeout(s.rootCtx, 10*time.Second)
			defer cancel()
			if _, err := client.SendMessage(ctx, chat, client.BuildReaction(chat, senderJID, msgID, emoji)); err != nil {
				s.opts.Logger.Warn("status_react_failed", "err", err)
			}
		})
		return
	}
	if readsw && msg.Info.ID != "" && s.client != nil {
		chat, senderJID, msgID := msg.Info.Chat, msg.Info.Sender, msg.Info.ID
		client := s.client
		s.enqueueAux(func() {
			ctx, cancel := context.WithTimeout(s.rootCtx, 10*time.Second)
			defer cancel()
			if err := client.MarkRead(ctx, []types.MessageID{msgID}, time.Now(), chat, senderJID); err != nil {
				s.opts.Logger.Warn("status_read_failed", "err", err)
			}
		})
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
	// above stays synchronous. The enqueue selects on ctx so it can never hang
	// once the service is cancelled (Disconnect) or the pump has exited.
	e := evt
	job := func() {
		for _, h := range handlers {
			h(e)
		}
	}
	select {
	case s.evtCh <- job:
	case <-s.rootCtx.Done():
		// Shutting down: drop the event rather than block the stream callback.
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
	exhausted := failures >= s.opts.Env.MaxReconnect && !s.terminated
	if exhausted {
		s.terminated = true
	}
	s.mu.Unlock()

	s.opts.Logger.Warn("wa_disconnected", "consecutive_failures", failures,
		"max_reconnect", s.opts.Env.MaxReconnect)
	if exhausted && s.opts.OnTerminal != nil {
		s.opts.OnTerminal("max_reconnect")
	}
}

// markTerminal latches a terminal condition once, returning whether this call
// performed the transition (so OnTerminal fires exactly once). The reason is
// carried to main by the OnTerminal callback, which maps it to a nonzero exit
// for systemd Restart=on-failure.
func (s *Service) markTerminal(state State) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.terminated {
		return false
	}
	s.terminated = true
	s.state = state
	return true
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
