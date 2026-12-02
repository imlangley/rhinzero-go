// ai_confirm.go - bounded one-tap Ya/Batal confirmation (D1 bulk reset,
// D2/D5 AI group mutations). Tokens are opaque, chat+actor scoped, one-shot
// and RAM-only like the ai_choice store; a restart expires them safely. A
// button click is the only thing that can run a stored action - the AI model
// never approves itself, and every guard is re-checked by the nested dispatch
// at execution time.
package commands

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
)

const (
	aiConfirmTTL = 10 * time.Minute
	aiConfirmMax = 64
)

// ErrAIResetQueueFull is the barrier's honest admission failure: nothing was
// queued, so no reset was claimed.
var ErrAIResetQueueFull = errors.New("commands: ai reset queue full")

// confirmedSearchKey marks the nested child of a user-confirmed image search, so
// the child runs the provider instead of asking for consent a second time.
type confirmedSearchKey struct{}

func withConfirmedSearch(ctx context.Context) context.Context {
	return context.WithValue(ctx, confirmedSearchKey{}, true)
}

func isConfirmedSearch(ctx context.Context) bool {
	confirmed, _ := ctx.Value(confirmedSearchKey{}).(bool)
	return confirmed
}

// ConfirmPayload is the trusted action a Ya tap must run.
type ConfirmPayload struct {
	Kind  string // "reset_bulk" | "group_action" | "image_search"
	Scope string // reset_bulk: "private_all" | "group_all"
	Inv   dispatch.NestedInvocation
}

// Confirms owns the pending confirmations. Deps is read only; the parent
// wires the instance into Deps.Confirms and registers the route pre-freeze.
type Confirms struct {
	deps     *Deps
	executor func(context.Context, dispatch.NestedInvocation) error

	mu      sync.Mutex
	pending map[string]*confirmEntry
	order   []string // token insertion order, compacted on eviction
}

type confirmEntry struct {
	token, group, scope, action string
	kind, bulkScope             string
	inv                         dispatch.NestedInvocation
	exp                         time.Time
}

// NewConfirms builds an empty confirmation store.
func NewConfirms(deps *Deps) *Confirms {
	return &Confirms{deps: deps, pending: make(map[string]*confirmEntry)}
}

// SetGroupExecutor installs the guarded runner for confirmations that execute a
// nested command (group_action, image_search).
func (c *Confirms) SetGroupExecutor(fn func(context.Context, dispatch.NestedInvocation) error) {
	c.executor = fn
}

// Register exposes the opaque-token confirmation route. Like ai_choice, the
// model can never choose the command string: only the stored payload runs.
// classifyLane pins this route to the ordinary lane: the bulk reset barrier
// waits on the target chat's AI FIFO, which would deadlock if the click itself
// occupied that lane.
func (c *Confirms) Register(reg *dispatch.Registry) error {
	return reg.Register(dispatch.RouteSpec{
		Name: "ai_confirm", Category: "ai", Hidden: true,
		Description: "Konfirmasi tombol sekali pakai (bulk reset / aksi grup / pencarian NSFW)",
		Handler:     c.confirmHandler(),
	})
}

func confirmScope(env ingest.Envelope) string {
	chat, sender := strings.TrimSpace(env.ChatJID), strings.TrimSpace(env.SenderJID)
	if chat == "" || sender == "" {
		return ""
	}
	return chat + ":" + sender
}

// Offer sends ONE button message with two tokens (confirm + batal) in the same
// group. A failed send removes both tokens so no orphaned pending can ever run.
func (c *Confirms) Offer(ctx context.Context, _ dispatch.ReplyMessenger, env ingest.Envelope, prompt, footer, confirmLabel string, payload ConfirmPayload) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c == nil || c.deps == nil || c.deps.InteractiveSender == nil {
		return &dispatch.UsageError{Message: "tombol konfirmasi belum tersedia."}
	}
	prompt = strings.TrimSpace(prompt)
	confirmLabel = strings.TrimSpace(confirmLabel)
	if prompt == "" || confirmLabel == "" || len([]rune(confirmLabel)) > 80 {
		return &dispatch.UsageError{Message: "prompt/konfirmasi tidak valid."}
	}
	group, err := newOpaqueToken()
	if err != nil {
		return err
	}
	confirmToken, err := c.addEntry(env, group, "confirm", payload)
	if err != nil {
		return err
	}
	cancelToken, err := c.addEntry(env, group, "cancel", ConfirmPayload{})
	if err != nil {
		c.drop(group)
		return err
	}
	// Buttons are prefix+command IDs so the inbound router parses the click
	// into the ai_confirm route (same shape as the .resetaichat picker).
	prefix := menuPrefix(env.Prefix)
	buttons := []interactive.QuickReply{
		{Title: confirmLabel, ID: prefix + "ai_confirm " + confirmToken},
		{Title: "Batal", ID: prefix + "ai_confirm " + cancelToken},
	}
	msg, err := interactive.BuildNativeFlowQuickReplies("Konfirmasi", prompt, footer, buttons)
	if err != nil {
		c.drop(group)
		return fmt.Errorf("ai confirm offer: %w", err)
	}
	// The prompt send may be ambiguous; never let the parent frame retry and
	// re-offer a second confirmation.
	dispatch.MarkNoRetry(ctx)
	if err := c.deps.InteractiveSender.SendInteractive(ctx, env.ChatJID, msg); err != nil {
		c.drop(group)
		return fmt.Errorf("ai confirm offer: %w", err)
	}
	return nil
}

func (c *Confirms) addEntry(env ingest.Envelope, group, action string, payload ConfirmPayload) (string, error) {
	scope := confirmScope(env)
	if scope == "" {
		return "", &dispatch.UsageError{Message: "konteks chat/pengirim tidak lengkap, konfirmasi tidak bisa dibuat."}
	}
	token, err := newOpaqueToken()
	if err != nil {
		return "", err
	}
	now := time.Now()
	c.mu.Lock()
	for k, e := range c.pending {
		if now.After(e.exp) {
			delete(c.pending, k)
		}
	}
	c.compactOrderLocked()
	if len(c.pending) >= aiConfirmMax {
		c.mu.Unlock()
		return "", &dispatch.UsageError{Message: "terlalu banyak konfirmasi menunggu. coba lagi nanti ya."}
	}
	c.pending[token] = &confirmEntry{
		token: token, group: group, scope: scope, action: action,
		kind: payload.Kind, bulkScope: payload.Scope, inv: payload.Inv, exp: now.Add(aiConfirmTTL),
	}
	c.order = append(c.order, token)
	c.mu.Unlock()
	return token, nil
}

// takeEntry validates chat+actor+expiry BEFORE consuming, then consumes the
// whole sibling group so the same prompt can never replay a second action.
func (c *Confirms) takeEntry(env ingest.Envelope, token string) (*confirmEntry, error) {
	scope := confirmScope(env)
	if scope == "" || strings.TrimSpace(token) == "" {
		return nil, &dispatch.UsageError{Message: "konfirmasi tidak dikenal atau sudah kadaluarsa."}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.pending[token]
	if !ok || e.scope != scope || !time.Now().Before(e.exp) {
		return nil, &dispatch.UsageError{Message: "konfirmasi tidak dikenal atau sudah kadaluarsa."}
	}
	delete(c.pending, token)
	if e.group != "" {
		for k, s := range c.pending {
			if s.group == e.group {
				delete(c.pending, k)
			}
		}
	}
	c.compactOrderLocked()
	return e, nil
}

func (c *Confirms) drop(group string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, e := range c.pending {
		if e.group == group {
			delete(c.pending, k)
		}
	}
	c.compactOrderLocked()
}

func (c *Confirms) compactOrderLocked() {
	live := c.order[:0:0]
	for _, t := range c.order {
		if _, ok := c.pending[t]; ok {
			live = append(live, t)
		}
	}
	c.order = live
}

func (c *Confirms) confirmHandler() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		arg := ""
		if len(cc.Envelope.Args) > 0 {
			arg = strings.TrimSpace(cc.Envelope.Args[0])
		}
		e, err := c.takeEntry(cc.Envelope, arg)
		if err != nil {
			return err
		}
		switch e.action {
		case "cancel":
			if err := cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, "oke, batal."); err != nil {
				return err
			}
			cc.MarkEffect()
			return nil
		case "confirm":
		default:
			return &dispatch.UsageError{Message: "konfirmasi tidak dikenal."}
		}
		switch e.kind {
		case "group_action":
			if c.executor == nil {
				return &dispatch.UsageError{Message: "aksi grup belum bisa dijalankan dari tombol ini."}
			}
			if err := c.checkCurrentTarget(ctx, cc, e.inv); err != nil {
				return err
			}
			if err := c.executor(ctx, e.inv); err != nil {
				return err
			}
			cc.MarkEffect()
			return nil
		case "image_search":
			// The stored invocation already carries --confirm and the resolved
			// amount; owner/admin/provider guards re-run inside the nested
			// dispatch on this fresh click frame. The consent marker tells the
			// child it may run the provider without offering again.
			if c.executor == nil {
				return &dispatch.UsageError{Message: "pencarian NSFW belum bisa dijalankan dari tombol ini."}
			}
			if err := c.executor(withConfirmedSearch(ctx), e.inv); err != nil {
				return err
			}
			cc.MarkEffect()
			return nil
		case "reset_bulk":
			// Owner re-checked on the click, never only at offer time.
			if !cc.IsOwner {
				return &dispatch.UsageError{Message: "reset massal cuma buat owner."}
			}
			return c.runBulkReset(ctx, cc, e.bulkScope)
		}
		return &dispatch.UsageError{Message: "aksi konfirmasi tidak dikenal."}
	}
}

// checkCurrentTarget re-validates a kick/promote/demote target against the
// current group metadata at click time. The stored target itself never changes;
// missing metadata, a different group, or a target that is no longer a member
// fails closed. `add` is exempt because its target is not a member yet.
func (c *Confirms) checkCurrentTarget(ctx context.Context, cc *dispatch.CommandContext, inv dispatch.NestedInvocation) error {
	switch inv.Command {
	case "kick", "promote", "demote":
	default:
		return nil
	}
	if c.deps == nil || c.deps.GroupLister == nil {
		return &dispatch.UsageError{Message: "metadata grup belum tersedia, aksi dibatalkan."}
	}
	if len(inv.Args) == 0 || strings.TrimSpace(inv.Args[0]) == "" {
		return &dispatch.UsageError{Message: "target aksi tidak tersedia."}
	}
	chat := strings.TrimSpace(cc.Envelope.ChatJID)
	info, err := c.deps.GroupLister.GroupInfo(ctx, chat, cc.Envelope.SenderJID)
	if err != nil {
		return fmt.Errorf("ai confirm target: %w", err)
	}
	if strings.TrimSpace(info.JID) != chat {
		return &dispatch.UsageError{Message: "metadata grup berubah, aksi dibatalkan."}
	}
	members, err := c.deps.GroupLister.GroupMembers(ctx, chat)
	if err != nil {
		return fmt.Errorf("ai confirm target members: %w", err)
	}
	for _, m := range members {
		if sameUserJID(m, inv.Args[0]) {
			return nil
		}
	}
	return &dispatch.UsageError{Message: "target bukan member grup ini sekarang."}
}

func (c *Confirms) runBulkReset(ctx context.Context, cc *dispatch.CommandContext, scope string) error {
	d := c.deps
	if d == nil || d.DB == nil {
		return &dispatch.UsageError{Message: "database belum siap, reset batal."}
	}
	if d.RunAIReset == nil {
		// No barrier runtime (e.g. headless): never delete behind live/queued
		// turns just because the scheduler is absent.
		return &dispatch.UsageError{Message: "reset massal butuh runtime scheduler yang aktif."}
	}
	groupOnly := false
	switch scope {
	case "group_all":
		groupOnly = true
	case "private_all":
	default:
		return &dispatch.UsageError{Message: "scope reset massal tidak dikenal."}
	}
	ids, err := d.DB.AIChatIDs(ctx, groupOnly)
	if err != nil {
		return fmt.Errorf("ai confirm bulk reset: %w", err)
	}
	done, failed, canceled := 0, 0, false
	var firstErr error
	for _, chat := range ids {
		if ctx.Err() != nil {
			canceled = true
			break
		}
		if err := d.RunAIReset(ctx, chat); err != nil {
			failed++
			if firstErr == nil {
				firstErr = err
			}
			if ctx.Err() != nil {
				canceled = true
				break
			}
			continue
		}
		done++
	}
	text := ""
	switch {
	case len(ids) == 0:
		text = "tidak ada chat AI di namespace itu."
	case done == len(ids):
		text = fmt.Sprintf("memori AI di %d chat di-reset.", done)
	case done == 0:
		// No history changed: retain the real cause instead of hiding it behind
		// a generic usage hint.
		if ctx.Err() != nil {
			return fmt.Errorf("ai confirm bulk reset: %w", ctx.Err())
		}
		if firstErr != nil {
			return fmt.Errorf("ai confirm bulk reset: %w", firstErr)
		}
		return &dispatch.UsageError{Message: "reset massal tidak mengubah chat apa pun."}
	case canceled:
		if failed > 0 {
			text = fmt.Sprintf("reset selesai untuk %d dari %d chat; %d gagal, sisanya dibatalkan.",
				done, len(ids), failed)
		} else {
			text = fmt.Sprintf("reset selesai untuk %d dari %d chat; sisanya dibatalkan.", done, len(ids))
		}
	default:
		text = fmt.Sprintf("reset selesai untuk %d dari %d chat; %d gagal: %s",
			done, len(ids), failed, aiResetReason(firstErr))
	}
	cc.MarkEffect()
	return cc.Reply.ReplyText(ctx, cc.Envelope.ChatJID, cc.Envelope.MessageID, cc.Envelope.SenderJID, text)
}

// aiResetReason keeps the status short and free of internal paths/JIDs.
func aiResetReason(err error) string {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "dibatalkan"
	case errors.Is(err, ErrAIResetQueueFull):
		return "antrean AI penuh"
	default:
		return "coba lagi nanti"
	}
}
