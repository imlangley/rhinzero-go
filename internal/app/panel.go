package app

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/health"
	"github.com/imlangley/rhinzero-go/internal/panel"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/toolsupdate"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

const (
	// panelStopBound leaves most of the shutdown budget to the bot itself.
	panelStopBound = 5 * time.Second
	auditBound     = 5 * time.Second
	// chatLogPath has a folder of its own, which release backups leave out.
	chatLogPath = "data/chats/chats.sqlite"
)

// startPanel brings the web panel up when it is enabled. A panel that cannot
// start is logged and the bot carries on without it.
func (a *App) startPanel(ctx context.Context, opts panel.Options) {
	if !a.Env.PanelEnabled {
		return
	}
	opts.Env, opts.Config, opts.DB, opts.Logger = a.Env, a.ConfigMgr, a.Store, a.Logger
	opts.Root, opts.Logs, opts.OnSignIn = ".", a.panelLogs, a.notifyPanelSignIn
	opts.TellOwner = a.tellOwner
	opts.Session = func() panel.Session {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.WA == nil {
			return nil // a typed nil would look like a session
		}
		return a.WA
	}
	opts.Restart = func() { a.notifyTerminal("panel_restart") }
	// Without its file the chat page still works, until the next restart.
	chats, err := store.OpenChatLog(ctx, chatLogPath)
	if err != nil {
		a.Logger.Error("panel_chat_log_not_opened", "err", err)
	}
	opts.Chats, a.chats = chats, chats
	p, err := panel.New(opts)
	if err == nil {
		err = p.Start(ctx)
	}
	if err != nil {
		a.Logger.Error("panel_not_started", "err", err)
		return
	}
	a.panel = p
	a.Logger.Info("panel_listening", "addr", p.Addr(), "ui", panel.HasUI())
}

// prepareMedia uploads one file for a broadcast.
func (a *App) prepareMedia(ctx context.Context, kind, mime, name string, data []byte) (*waE2E.Message, error) {
	a.mu.Lock()
	svc := a.WA
	a.mu.Unlock()
	if svc == nil {
		return nil, whatsmeow.ErrNotConnected
	}
	return svc.Sender().PrepareMedia(ctx, wa.MediaSpec{Kind: wa.MediaKind(kind), MimeType: mime, FileName: name, Data: data})
}

// attachPanel gives the running panel the wired bot.
func (a *App) attachPanel(sched *scheduler) {
	if a.panel == nil || a.pending == nil {
		return
	}
	tools := a.toolUpdater
	if tools == nil { // automatic updates are off; the owner can still update
		tools = toolsupdate.New(toolsupdate.Options{BinDir: a.Env.ToolBinDir, Logger: a.Logger, GalleryDLBinary: a.Env.GalleryDLBinary})
	}
	rt := panel.Runtime{Deps: a.pending.cmdDeps, Dispatcher: a.pending.dispatcher, Tools: tools}
	rt.Send, rt.Older = a.sendFromPanel, a.askOlder
	if sched != nil {
		rt.Lanes = sched.lanes
	}
	a.panel.Attach(rt)
}

// countService counts the answers of one outside service.
func (a *App) countService(name string) func(ok bool, took time.Duration) {
	return func(ok bool, took time.Duration) {
		a.panel.Stats().Add(store.MetricService, name, !ok, took.Milliseconds())
	}
}

// observeCommand feeds the panel and logs owner commands by name only: their
// arguments can hold private text.
func (a *App) observeCommand(o dispatch.Observation) {
	if a.panel != nil {
		a.panel.Stats().Command(o)
	}
	if !o.OwnerOnly || o.Nested || o.Usage || (o.Result != dispatch.ResultOK && o.Result != dispatch.ResultFailed) {
		return
	}
	e := store.AuditEntry{Origin: store.OriginWhatsApp, Action: "command", Target: o.Command}
	if o.Result == dispatch.ResultFailed {
		e.Result = store.AuditFailed
	}
	a.appendAudit(e)
}

// auditConfig logs every accepted config change with its old and new values.
func (a *App) auditConfig(origin string, before, after *config.FileConfig) {
	// The panel logs a price change itself, in words.
	old1, new1 := *before, *after
	old1.Cfg.Prices, new1.Cfg.Prices = nil, nil
	was, errWas := json.Marshal(old1)
	now, errNow := json.Marshal(new1)
	if errWas != nil || errNow != nil {
		a.Logger.Warn("config_audit_encode_failed")
		return
	}
	old, changed := store.DiffJSON(was, now)
	if old == changed {
		return
	}
	if origin == "" {
		origin = store.OriginWhatsApp
	}
	a.appendAudit(store.AuditEntry{Origin: origin, Action: "settings", Before: old, After: changed})
}

func (a *App) appendAudit(e store.AuditEntry) {
	ctx, cancel := context.WithTimeout(context.Background(), auditBound)
	defer cancel()
	if err := a.Store.AppendAudit(ctx, e); err != nil {
		a.Logger.Warn("audit_failed", "action", e.Action, "err", err)
	}
}

// notifyPanelSignIn tells the first owner that a browser signed in.
func (a *App) notifyPanelSignIn(device string) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		text := "Panel web dibuka dari " + device + ", " + time.Now().In(store.WIB).Format("2 Jan 15.04") + " WIB.\n\nKalau bukan lu, ganti PANEL_PASSWORD di server."
		if err := a.tellOwner(ctx, text); err != nil {
			a.Logger.Warn("panel_notice_failed", "err", err)
		}
	}()
}

var errNoOwner = errors.New("app: no owner number")

// tellOwner sends one text to the first owner.
func (a *App) tellOwner(ctx context.Context, text string) error {
	a.mu.Lock()
	svc := a.WA
	a.mu.Unlock()
	owners := a.Env.BotOwnerNumbers
	if a.ConfigMgr != nil {
		owners = append(append([]string(nil), owners...), a.ConfigMgr.Snapshot().Owner...)
	}
	if svc == nil {
		return whatsmeow.ErrNotConnected
	}
	if len(owners) == 0 {
		return errNoOwner
	}
	number := credits.NormalizePhoneDigits(owners[0])
	if number == "" {
		return errNoOwner
	}
	_, err := svc.Sender().SendText(ctx, types.NewJID(number, types.DefaultUserServer), text)
	return err
}

// stopPanel runs before the store closes; its failure never blocks shutdown.
func (a *App) stopPanel(ctx context.Context) {
	if a.panel == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, panelStopBound)
	defer cancel()
	if err := a.panel.Shutdown(ctx); err != nil {
		a.Logger.Warn("panel_stop_failed", "err", err)
	}
	if a.chats != nil {
		if err := a.chats.Close(); err != nil {
			a.Logger.Warn("panel_chat_log_close_failed", "err", err)
		}
	}
}

// lanes reports the load of every inbound lane.
func (s *scheduler) lanes() []health.QueueStatus {
	lane := func(name string, queued, limit int) health.QueueStatus {
		return health.QueueStatus{Name: name, Queued: queued, Max: limit,
			Saturated: queued >= limit, NearCapacity: queued*5 >= limit*4}
	}
	ai := s.status()
	out := []health.QueueStatus{
		lane("control", len(s.control), schedControlCap),
		lane("ordinary", len(s.ordinary), schedOrdinaryCap),
		lane("heavy", len(s.heavy), schedHeavyCap),
		lane("ai", ai.Queued, ai.Limit),
	}
	out[3].Active = ai.Busy
	return out
}
