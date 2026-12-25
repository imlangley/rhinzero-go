// Package wa is the WhatsApp transport layer: whatsmeow client supervision
// (v1 connection/client.js), pairing (v1 connection/pairing.js + wa.js), and
// outbound sending (v1 connection/send.js). Ingest of inbound messages lives in
// internal/wa/ingest (parallel lane).
package wa

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/skip2/go-qrcode"
	"go.mau.fi/whatsmeow"
	wabinary "go.mau.fi/whatsmeow/binary"
	waCompanionReg "go.mau.fi/whatsmeow/proto/waCompanionReg"
	waWa6 "go.mau.fi/whatsmeow/proto/waWa6"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/observability"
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
	// "replaced", "max_reconnect" or "paired". The app layer exits/relaunches on it.
	OnTerminal func(reason string)
	// HistoryDays is how much history the phone is asked for when this number is
	// linked, 0 for all it gives. It has no effect on a linked session.
	HistoryDays int
	// OnHistory keeps one part of the history the phone sends after linking. The
	// next part is fetched when it returns, so only one is in memory.
	OnHistory func(ctx context.Context, evt *events.HistorySync)
	// CallPolicy resolves the live cfg.call {block, reject} (v1 index.js:637).
	// Nil = never react to calls.
	CallPolicy func() (block, reject bool)
}

// waLogNode renders a protocol node as its tag only. whatsmeow logs whole
// stanzas at Warn/Error; their attributes carry names, URLs and bodies that
// pattern redaction cannot mask, so the raw stanza never reaches the sink.
type waLogNode struct{ tag string }

func (n waLogNode) String() string { return "<" + n.tag + ">" }

// waLogf formats one whatsmeow log line: stanza arguments collapse to their tag
// and the shared redactor masks JIDs, phone numbers and tokens.
func waLogf(format string, args ...any) string {
	for i, arg := range args {
		switch node := arg.(type) {
		case wabinary.Node:
			args[i] = waLogNode{tag: node.Tag}
		case *wabinary.Node:
			if node != nil {
				args[i] = waLogNode{tag: node.Tag}
			}
		}
	}
	return observability.RedactString(fmt.Sprintf(format, args...))
}

// waLogger adapts *slog.Logger onto whatsmeow's waLog interface.
type waLogger struct{ log *slog.Logger }

func (l *waLogger) Sub(string) waLog.Logger   { return l }
func (l *waLogger) Warnf(f string, a ...any)  { l.log.Warn(waLogf(f, a...)) }
func (l *waLogger) Errorf(f string, a ...any) { l.log.Error(waLogf(f, a...)) }
func (l *waLogger) Infof(f string, a ...any)  { l.log.Info(waLogf(f, a...)) }
func (l *waLogger) Debugf(f string, a ...any) { l.log.Debug(waLogf(f, a...)) }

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
	handlers  []func(context.Context, any)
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

	// Immutable after New/Boot; read without s.mu:
	//   rootCtx, cancel  — service lifecycle, set in New.
	//   startCh          — closed by Boot to release the worker supervisor.
	//   connectedCh      — closed by Boot once ConnectContext succeeded.
	//   done             — closed when every service worker has exited.
	//   client, pairMgr  — set once during Boot before callbacks are accepted.
	rootCtx     context.Context
	cancel      context.CancelFunc
	startCh     chan struct{}
	connectedCh chan struct{}
	done        chan struct{}
	// bootStarted is set (under mu) once Boot has launched the supervisor, so
	// Disconnect on a never-Booted service returns immediately instead of
	// waiting on a done channel nothing will close.
	bootStarted bool
}

// New builds a Service. Boot opens the connection. rootCtx is a placeholder
// cancelled on a failed/never-run Boot; Boot itself derives the real lifecycle
// context from the caller's ctx so shutdown follows the App's cancels.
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
	rootCtx, cancel := context.WithCancel(context.Background())
	return &Service{
		opts:  opts,
		state: StateDisconnected,
		// ponytail: one slow AI turn must not freeze whatsmeow's stream loop
		// (live: "Node handling took 697s") — bounded FIFO pump keeps order;
		// aux is the fixed bounded lane for non-message transport work.
		evtCh:       make(chan func(), 256),
		auxCh:       make(chan func(), 64),
		sender:      &Sender{logger: opts.Logger},
		rootCtx:     rootCtx,
		cancel:      cancel,
		startCh:     make(chan struct{}),
		connectedCh: make(chan struct{}),
		done:        make(chan struct{}),
	}, nil
}

// supervise is the SINGLE completion owner: one goroutine, started before any
// callback can be accepted, waits for Boot to publish (startCh), then runs the
// ordered pump + fixed bounded aux lane + the pairing loop until they all exit,
// and only then closes done. Because every worker is spawned here and done is
// closed last, no worker can be Added after a join has begun.
func (s *Service) supervise() {
	defer close(s.done)
	select {
	case <-s.startCh:
	case <-s.rootCtx.Done():
		return
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); s.pump(s.rootCtx) }()
	go func() { defer wg.Done(); s.aux(s.rootCtx) }()
	if pm := s.pairingManager(); pm != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case <-s.connectedCh:
				// ConnectContext succeeded: the socket is up, so PairPhone can
				// actually reach the server. Running Run earlier would race a
				// not-yet-connected client into ErrNotConnected.
			case <-s.rootCtx.Done():
				return
			}
			pm.Run(s.rootCtx)
		}()
	}
	wg.Wait()
}

// pairingManager returns the PairManager installed by Boot, or nil for a
// resumed session. Locked so it is race-free against Boot's publish.
func (s *Service) pairingManager() *PairManager {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pairMgr
}

// pump runs the serialized handler fan-out. Started by supervise; exits on ctx.
func (s *Service) pump(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case h := <-s.evtCh:
			s.runCallback("pump", h)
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
			s.runCallback("aux", f)
		}
	}
}

// runCallback isolates one queued callback: a panic is logged with its stack
// and the worker continues with the next item instead of crashing the bot.
func (s *Service) runCallback(lane string, fn func()) {
	if fn == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			s.opts.Logger.Error("wa_callback_panic",
				"lane", lane,
				"err", observability.RedactString(fmt.Sprint(r)),
				"stack", string(debug.Stack()))
		}
	}()
	fn()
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

// Boot creates the whatsmeow client, connects, and installs the pairing
// supervisor when the stored session has no credentials. Safe to call once; a
// second call is a no-op.
//
// Ordering matters: the PairManager is INSTALLED before ConnectContext so a QR
// arriving during the handshake has somewhere to land, but its Run loop is only
// released after ConnectContext succeeds (supervise waits on connectedCh) —
// PairPhone before the socket is up just returns ErrNotConnected.
//
// On error every service worker is cancelled and joined before returning, so
// the caller can close the store immediately afterwards.
func (s *Service) Boot(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	if s.bootStarted {
		// Single-flight: a concurrent or re-entrant Boot must not start a
		// second supervisor (which would double-close startCh/done).
		s.mu.Unlock()
		return nil
	}
	container := s.opts.Store.Whatsmeow()
	if container == nil {
		s.mu.Unlock()
		return errors.New("wa: whatsmeow container not opened (store Options.WhatsmeowPath missing)")
	}
	s.bootStarted = true
	// Derive the real lifecycle context from the caller's ctx so cancelling the
	// App's boot/run context cancels every service worker. The New-time
	// placeholder is released here.
	oldCancel := s.cancel
	rootCtx, cancel := context.WithCancel(ctx)
	s.rootCtx = rootCtx
	s.cancel = cancel
	// Single completion owner: one supervisor goroutine, started before any
	// callback can be accepted. Every worker is started by that supervisor, so
	// no worker is ever Added after a join has begun.
	go s.supervise()
	s.mu.Unlock()
	oldCancel() // release the New-time placeholder parent

	booted := false
	defer func() {
		if !booted {
			cancel()
			s.mu.Lock()
			c := s.client
			s.mu.Unlock()
			if c != nil {
				c.Disconnect() // stop whatsmeow's own goroutines on a failed boot
			}
			<-s.done // join the supervisor and everything it owns
		}
	}()

	// Android identity needs a fresh pair; unset env keeps the default web identity.
	applyDeviceOverrides(s.opts.Env)
	askFullHistory(s.opts.HistoryDays)

	device, err := container.GetFirstDevice(s.rootCtx)
	if err != nil {
		return fmt.Errorf("wa: load device: %w", err)
	}
	// Session decision comes from the STORED credentials, not IsLoggedIn right
	// after ConnectContext (that flips only once the auth handshake finishes):
	// a device with an ID is a stored session to resume; no ID means genuinely
	// unpaired and the pairing path must be installed before the first QR.
	unpaired := needsPairing(device)

	if !unpaired {
		device.EventBuffer = s.opts.Store.RetryBuffer(device.EventBuffer, *device.ID)
	}
	client := whatsmeow.NewClient(device, &waLogger{s.opts.Logger})
	client.UseRetryMessageStore = true
	client.DisableLoginAutoReconnect = unpaired // see pairDone
	if strings.EqualFold(s.opts.Env.DeviceBrowser, "smb_android") {
		// Baileys #2782 pairs SMB Android using a Chrome-typed QR.
		client.QRClientType = whatsmeow.PairClientChrome
	}
	client.AddEventHandler(s.handleEvent)
	s.sender.setClient(client, s.rootCtx, s.auxCh)
	pm := (*PairManager)(nil)
	if unpaired {
		pm = NewPairManager(PairOptions{
			CodeClient:    &whatsmeowCodeClient{client: client},
			Mode:          s.opts.Env.PairingMode,
			Phone:         s.opts.Env.WAPhoneNumber,
			RetryInterval: s.opts.Env.PairingRetry,
			RetryMax:      s.opts.Env.PairingRetryMax,
			QRPNGPath:     s.opts.Env.QRPNGPath,
			Logger:        s.opts.Logger,
		})
	}
	// Publish client + pairing under the mutex so any concurrent reader
	// (State, Client, the QR bridge) sees a consistent pair.
	s.mu.Lock()
	s.client = client
	s.pairMgr = pm
	s.mu.Unlock()
	if unpaired {
		s.setState(StatePairing)
	} else {
		s.setState(StateConnecting)
	}

	// Release the supervisor now that client/pairMgr are published; its
	// pairing loop still waits for connectedCh.
	close(s.startCh)

	if err := client.ConnectContext(s.rootCtx); err != nil {
		if !errors.Is(err, whatsmeow.ErrAlreadyConnected) {
			s.setState(StateDisconnected)
			return fmt.Errorf("wa: connect: %w", err)
		}
	}
	close(s.connectedCh) // pairing Run may now use the socket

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

	booted = true // workers now belong to the running service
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
		store.SetOSInfo(cmp.Or(env.DeviceOSName, store.DeviceProps.GetOs()), v)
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
		case "android":
			// Baileys #2201: Android user-agent, no webInfo, Android device props.
			store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_ANDROID_PHONE.Enum()
			store.BaseClientPayload.UserAgent.Platform = waWa6.ClientPayload_UserAgent_ANDROID.Enum()
			store.BaseClientPayload.WebInfo = nil
		case "smb_android":
			// Business accounts require SMB_ANDROID with webInfo (#2782).
			store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_ANDROID_PHONE.Enum()
			store.BaseClientPayload.UserAgent.Platform = waWa6.ClientPayload_UserAgent_SMB_ANDROID.Enum()
			store.BaseClientPayload.WebInfo = &waWa6.ClientPayload_WebInfo{
				WebSubPlatform: waWa6.ClientPayload_WebInfo_WEB_BROWSER.Enum(),
			}
		default:
			store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_CHROME.Enum()
		}
	}
}

// allHistoryDays is about the most a phone sends, by mautrix-whatsapp's notes.
const allHistoryDays = 3 * 365

// askFullHistory makes the next pairing ask for a year or more of messages
// instead of about three months.
func askFullHistory(days int) {
	if days <= 0 {
		days = allHistoryDays
	}
	store.DeviceProps.RequireFullSync = proto.Bool(true)
	store.DeviceProps.HistorySyncConfig.FullSyncDaysLimit = proto.Uint32(uint32(min(days, allHistoryDays)))
	store.DeviceProps.HistorySyncConfig.FullSyncSizeMbLimit = proto.Uint32(store.DeviceProps.HistorySyncConfig.GetStorageQuotaMb())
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
// message/receipt/group events here). fn receives the service lifecycle context
// so downstream work (dispatch, AI, downloads) is cancelled with the service
// rather than running on a detached context. Register before Boot so seeds.
func (s *Service) RegisterHandler(fn func(context.Context, any)) {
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
func (s *Service) Client() *whatsmeow.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.client
}

// currentClient is the locked client read for the event goroutine. Boot writes
// s.client under s.mu, so unlocked reads here would be a data race.
func (s *Service) currentClient() *whatsmeow.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.client
}

// SetStatusStoryPolicy wires the live status-story policy (v1 cfg.reactsw +
// cfg.autoreadsw): reactOn with emojis reacts to stories, else readSW marks
// them read. Call once after boot; nil clears.
func (s *Service) SetStatusStoryPolicy(fn func() (reactOn bool, emojis []string, readSW bool)) {
	s.statusStory = fn
}

// DisconnectContext is Disconnect with a join deadline. It returns ctx.Err()
// if service workers do not finish in time, so the caller can keep the store
// open instead of closing it underneath live workers.
func (s *Service) DisconnectContext(ctx context.Context) error {
	s.cancel()
	s.mu.Lock()
	c := s.client
	started := s.bootStarted
	s.mu.Unlock()
	if c != nil {
		c.Disconnect() // self-initiated: no Disconnected event fired
	}
	if !started {
		s.setState(StateDisconnected)
		return nil
	}
	// s.done is closed by the supervisor only after every worker it owns has
	// exited, so a single wait covers pump + aux + pairing.
	select {
	case <-s.done:
		s.setState(StateDisconnected)
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Reconnect drops the live connection and opens a new one with the same
// session. When it is already down it connects now instead of waiting.
func (s *Service) Reconnect() error {
	s.mu.Lock()
	client, over := s.client, s.terminated
	s.mu.Unlock()
	if client == nil || over {
		return ErrNotReconnectable
	}
	if pm := s.pairingManager(); pm != nil && !pm.isPaired() {
		client.Disconnect() // whatsmeow only reconnects a linked session by itself
		pm.Expire()
	} else if client.IsConnected() {
		client.ResetConnection()
		return nil
	}
	if err := client.ConnectContext(s.rootCtx); err != nil && !errors.Is(err, whatsmeow.ErrAlreadyConnected) {
		return fmt.Errorf("wa: reconnect: %w", err)
	}
	return nil
}

// waitSessionGone waits, for a while, until whatsmeow deleted a dead session.
// Starting again with it would only log out once more.
func (s *Service) waitSessionGone() {
	ctx, cancel := context.WithTimeout(s.rootCtx, 5*time.Second)
	defer cancel()
	for {
		device, err := s.opts.Store.Whatsmeow().GetFirstDevice(ctx)
		if err == nil && device.ID == nil {
			return
		}
		select {
		case <-time.After(50 * time.Millisecond):
		case <-ctx.Done():
			s.opts.Logger.Error("wa_dead_session_kept", "err", err)
			return
		}
	}
}

// pairConfirmWait is how long WhatsApp gets to confirm a pairing.
const pairConfirmWait = 10 * time.Second

// pairDone starts the bot again once it is linked, so everything knows the new
// account before its history arrives.
func (s *Service) pairDone() {
	if s.markTerminal(StateConnecting) && s.opts.OnTerminal != nil {
		s.opts.OnTerminal("paired")
	}
}

// ErrNotReconnectable means only a restart can bring this session back.
var ErrNotReconnectable = errors.New("wa: session cannot reconnect")

// pairWait bounds how long a new connection may take before a code is asked for.
const pairWait = 20 * time.Second

// PairCode asks for a link code on a new connection, so it works as long as
// possible: about 160 seconds.
func (s *Service) PairCode(ctx context.Context) error {
	pm := s.pairingManager()
	if pm == nil || pm.isPaired() {
		return ErrNotReconnectable
	}
	select {
	case <-pm.freshCh:
	default:
	}
	if err := s.Reconnect(); err != nil {
		return err
	}
	select {
	case <-pm.freshCh: // the server is ready for a code once it has sent the QR
	case <-time.After(pairWait):
		return errors.New("wa: no answer from WhatsApp")
	case <-ctx.Done():
		return ctx.Err()
	}
	return pm.attemptCode(ctx)
}

// Pairing returns what the owner's phone needs to link this bot: a code or the
// current QR text. Both are empty when they ran out; waiting is false once paired.
func (s *Service) Pairing() (code, qr string, waiting bool) {
	pm := s.pairingManager()
	if pm == nil {
		return "", "", false
	}
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if pm.paired {
		return "", "", false
	}
	if pm.code != "" {
		code = groupCode(pm.code)
	}
	return code, pm.lastQR, true
}

// callBlockNotice is the neutral pre-block message. It deliberately does not
// say the caller is blocked: the block may still fail.
const callBlockNotice = "Panggilan tidak diizinkan. Akses chat akan diblokir; hubungi owner kalau perlu bantuan."

// blockCaller applies the v1 call-block order with the corrected honesty rule:
// a neutral notice is sent first (a failure there is non-fatal — the block is
// the point), then the real block. The returned error is the block API's, so a
// rejected block never reports success.
func blockCaller(
	ctx context.Context,
	notice func(context.Context, string) error,
	block func(context.Context) error,
) error {
	_ = notice(ctx, callBlockNotice)
	return block(ctx)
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
		if pm := s.pairingManager(); pm != nil && !pm.isPaired() {
			pm.Expire()
		}
		s.superviseDisconnect()

	case *events.HistorySync:
		if s.opts.OnHistory != nil {
			s.opts.OnHistory(s.rootCtx, e)
		}
		return

	case *events.LoggedOut:
		// Terminal: session can never resume. whatsmeow deletes it while this
		// runs, and the end of the process would cut that off.
		fired := s.markTerminal(StateLoggedOut)
		s.opts.Logger.Error("wa_logged_out", "on_connect", e.OnConnect, "reason", int(e.Reason))
		if fired && s.opts.OnTerminal != nil {
			s.waitSessionGone()
			s.opts.OnTerminal("logged_out")
		}

	case *events.StreamReplaced:
		// Terminal: NEVER fight another active process on this number, and NEVER
		// delete the session — the other process owns it now.
		fired := s.markTerminal(StateReplaced)
		s.opts.Logger.Error("wa_stream_replaced", "reason", "another process linked this session")
		if fired && s.opts.OnTerminal != nil {
			s.opts.OnTerminal("replaced")
		}

	case *events.QR:
		// Bridge QR rotations to the pairing supervisor.
		if pm := s.pairingManager(); pm != nil && len(e.Codes) > 0 {
			s.setState(StatePairing)
			pm.ShowQRs(s.rootCtx, e.Codes)
		}

	case *events.RotateADVSecret:
		if pm := s.pairingManager(); pm != nil {
			pm.SwapSecret(e.OldSecret, e.NewSecret)
		}

	case *events.PairSuccess:
		// Genuine pairing completion. WhatsApp still has to confirm it, which
		// it does by asking for a new connection.
		s.opts.Logger.Info("wa_pair_success", "jid", e.ID.String())
		if pm := s.pairingManager(); pm != nil {
			pm.MarkPaired()
		}
		time.AfterFunc(pairConfirmWait, s.pairDone)

	case *events.ManualLoginReconnect:
		s.pairDone()

	case *events.PairError:
		if pm := s.pairingManager(); pm != nil {
			pm.Expire() // whatsmeow closed the connection
		}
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
		client := s.currentClient()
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
				if _, err := s.sender.SendText(ctx, from, "gua ga bisa menerima panggilan. kirim pesan lewat chat aja ya."); err != nil {
					s.opts.Logger.Warn("call_reply_failed", "err", err)
				}
			}
			if !block {
				return
			}
			// v1 index.js:637 order, corrected: a neutral notice first (it must
			// never claim the block already happened), then the real block, and
			// success only when the API returned without error.
			if err := blockCaller(ctx,
				func(ctx context.Context, text string) error {
					if _, err := s.sender.SendText(ctx, from, text); err != nil {
						s.opts.Logger.Warn("call_block_notice_failed", "err", err)
						return err
					}
					return nil
				},
				func(ctx context.Context) error {
					_, err := client.UpdateBlocklist(ctx, from, events.BlocklistChangeActionBlock, "")
					return err
				}); err != nil {
				s.opts.Logger.Error("call_block_failed", "jid", from.String(), "err", err)
				return
			}
			s.opts.Logger.Info("call_blocked", "jid", from.String())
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
	client := s.currentClient()
	if client != nil && reactswOn && len(emojis) > 0 {
		emoji := emojis[time.Now().UnixNano()%int64(len(emojis))]
		chat, senderJID, msgID := msg.Info.Chat, msg.Info.Sender, msg.Info.ID
		s.enqueueAux(func() {
			ctx, cancel := context.WithTimeout(s.rootCtx, 10*time.Second)
			defer cancel()
			if _, err := client.SendMessage(ctx, chat, client.BuildReaction(chat, senderJID, msgID, emoji)); err != nil {
				s.opts.Logger.Warn("status_react_failed", "err", err)
			}
		})
		return
	}
	if client != nil && readsw && msg.Info.ID != "" {
		chat, senderJID, msgID := msg.Info.Chat, msg.Info.Sender, msg.Info.ID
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
	handlers := append([]func(context.Context, any){}, s.handlers...)
	s.handlerMu.RUnlock()
	if len(handlers) == 0 || s.evtCh == nil {
		return
	}
	// Async fan-out: a slow handler (AI turn, media download) must never block
	// whatsmeow's stream loop; the pump keeps per-event order. Supervision
	// above stays synchronous. The enqueue selects on ctx so it can never hang
	// once the service is cancelled (Disconnect) or the pump has exited.
	// Cancelled services never accept new work: without this precheck the
	// select below could still pick the queue after ctx.Done() fires.
	select {
	case <-s.rootCtx.Done():
		return
	default:
	}
	e := evt
	ctx := s.rootCtx
	job := func() {
		for _, h := range handlers {
			h(ctx, e)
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
	// Chrome code type is intentional even with Android device props (#2393/#2782).
	return w.client.PairPhone(ctx, phone, true, whatsmeow.PairClientChrome, "Chrome (Linux)")
}
