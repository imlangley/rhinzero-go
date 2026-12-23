// manual_warn_confirm.go — the opaque one-tap decision for a manual warning at
// 3/3: Kick / Maafkan (reset) / Batal (stay at 3). Tokens are RAM-only,
// requester+chat+target scoped, one-shot and short-lived; a restart expires
// them safely. Only a real native-flow tap by the admin who received the prompt
// can run the action, and every guard is re-checked at execution time. There is
// at most ONE live prompt per chat+target across admins, and one mutation claim
// per chat+target serializes .warn/.unwarn/.resetwarn/forgive/kick so an old
// prompt can never act after a count change (no ABA).
package commands

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/mention"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

const (
	warnConfirmTTL = 5 * time.Minute
	warnConfirmMax = 64
)

// warnPending is one stored decision token. group ties the three sibling
// buttons of a single prompt together; chat+target identifies the ledger entry
// and the per-target mutation claim.
type warnPending struct {
	group  string
	chat   string
	scope  string // requester chat:sender
	target string
	alt    string
	label  string // safe display label captured at prompt time
	action string // "kick" | "forgive" | "cancel"
	msgID  string // actual accepted outbound prompt message ID (quote binding)
	exp    time.Time
}

// manualWarnTokens is the bounded RAM confirmation store. Deps owns one via
// warnStore(); a restart drops every pending prompt.
type manualWarnTokens struct {
	mu      sync.Mutex
	pending map[string]*warnPending
	// busy claims one chat+target mutation while it runs (count, offer,
	// reset/forgive, kick). The mutex is never held across network work.
	busy map[string]bool
}

func (d *Deps) warnStore() *manualWarnTokens {
	d.warnTokensOnce.Do(func() {
		d.warnTokens = &manualWarnTokens{
			pending: make(map[string]*warnPending),
			busy:    make(map[string]bool),
		}
	})
	return d.warnTokens
}

func warnTargetKey(chatJID, target string) string { return chatJID + ":" + target }

// claim reserves the chat+target mutation slot; false means another mutation is
// already in flight for that member.
func (t *manualWarnTokens) claim(chatJID, target string) bool {
	key := warnTargetKey(chatJID, target)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.busy[key] {
		return false
	}
	t.busy[key] = true
	return true
}

func (t *manualWarnTokens) release(chatJID, target string) {
	key := warnTargetKey(chatJID, target)
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.busy, key)
}

// warnStaleError never tells the admin to add a new warn: the count may be
// below 3 already, and the truthful next step is to look at the list.
func warnStaleError() error {
	return &dispatch.UsageError{Message: "tombol ini udah ga berlaku. cek warnlist dulu ya."}
}

// warnNativeTap rejects typed text even when the token is real: the action
// must come from a button/list response leaf the inbound normalizer already
// parsed, with the exact command id. Phones may deliver a quick-reply tap as
// any ingress response proto; the visible label is never trusted.
func warnNativeTap(env ingest.Envelope) bool {
	if len(env.Args) != 1 {
		return false
	}
	text, id := ingest.ExtractText(env.Raw)
	if text != "" || strings.TrimSpace(id) == "" {
		return false
	}
	fields := strings.Fields(id)
	return len(fields) == 2 && fields[0] == menuPrefix(env.Prefix)+"warn_confirm" && fields[1] == env.Args[0]
}

// bind attaches the accepted outbound message ID to every sibling token of one
// prompt. Tokens stay unusable until bound (empty msgID never matches a quote).
func (t *manualWarnTokens) bind(group, msgID string) bool {
	if t == nil || strings.TrimSpace(msgID) == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	found := false
	for _, e := range t.pending {
		if e.group == group {
			e.msgID = msgID
			found = true
		}
	}
	return found
}

// warnQuoteMatches requires the tap to quote the exact prompt stanza that was
// actually sent for this token (the phone replies to that prompt).
func warnQuoteMatches(env ingest.Envelope, e *warnPending) bool {
	if e == nil || e.msgID == "" || env.Quoted == nil {
		return false
	}
	return env.Quoted.StanzaID != "" && env.Quoted.StanzaID == e.msgID
}

// drop removes every sibling token of one prompt.
func (t *manualWarnTokens) drop(group string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for k, e := range t.pending {
		if e.group == group {
			delete(t.pending, k)
		}
	}
}

// dropFor invalidates EVERY admin's pending prompt for one chat+target (a newer
// warning or a count change makes the old decision stale). At most one prompt
// is live per chat+target.
func (t *manualWarnTokens) dropFor(chatJID, target string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for k, e := range t.pending {
		if e.chat == chatJID && e.target == target {
			delete(t.pending, k)
		}
	}
}

// offer atomically replaces any prompt for the same chat+target with the three
// sibling tokens. The caller holds the chat+target mutation claim.
func (t *manualWarnTokens) offer(chat, scope, group string, actions []string, m GroupMemberName, now time.Time) (map[string]string, error) {
	tokens := make([]string, len(actions))
	for i := range actions {
		token, err := newOpaqueToken()
		if err != nil {
			return nil, err
		}
		tokens[i] = token
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	live := 0
	for k, e := range t.pending {
		if now.After(e.exp) {
			delete(t.pending, k)
			continue
		}
		if e.chat == chat && e.target == m.JID {
			continue // replaced below
		}
		live++
	}
	if live+len(actions) > warnConfirmMax {
		return nil, &dispatch.UsageError{Message: "konfirmasi warn lagi numpuk. bentar ya."}
	}
	for k, e := range t.pending {
		if e.chat == chat && e.target == m.JID {
			delete(t.pending, k)
		}
	}
	ids := make(map[string]string, len(actions))
	label := mention.Label(m.JID, m.Name)
	for i, action := range actions {
		t.pending[tokens[i]] = &warnPending{
			group: group, chat: chat, scope: scope, target: m.JID, alt: m.AltJID,
			label: label, action: action, exp: now.Add(warnConfirmTTL),
		}
		ids[action] = tokens[i]
	}
	return ids, nil
}

// take validates scope+expiry and the per-target claim BEFORE consuming, then
// consumes the whole sibling group and takes the mutation claim atomically. The
// caller MUST release(chat, target).
func (t *manualWarnTokens) take(env ingest.Envelope, token string) (*warnPending, error) {
	scope := confirmScope(env)
	if t == nil || scope == "" || strings.TrimSpace(token) == "" {
		return nil, warnStaleError()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.pending[token]
	if !ok || e.scope != scope || !time.Now().Before(e.exp) || !warnQuoteMatches(env, e) {
		return nil, warnStaleError()
	}
	key := warnTargetKey(e.chat, e.target)
	if t.busy[key] {
		return nil, &dispatch.UsageError{Message: "aksi warn buat member ini lagi diproses, bentar ya."}
	}
	delete(t.pending, token)
	for k, s := range t.pending {
		if s.group == e.group {
			delete(t.pending, k)
		}
	}
	t.busy[key] = true
	return e, nil
}

// warnInvalidate drops every pending prompt for the target after the count
// changed under it, regardless of which admin created it.
func (d *Deps) warnInvalidate(env ingest.Envelope, target string) {
	d.warnStore().dropFor(env.ChatJID, target)
}

// warnOffer sends ONE native decision prompt for a member at 3/3. The caller
// holds the chat+target mutation claim. The prompt send may be ambiguous, so it
// is marked no-retry BEFORE sending and every token is dropped on failure.
func (d *Deps) warnOffer(ctx context.Context, cc *dispatch.CommandContext, target GroupMemberName, reason string) error {
	env := cc.Envelope
	idSender, ok := d.InteractiveSender.(InteractiveIDSender)
	if d.InteractiveSender == nil || !ok {
		return &dispatch.UsageError{Message: "tombol konfirmasi warn belum nyala, bentar ya."}
	}
	scope := confirmScope(env)
	if scope == "" {
		return &dispatch.UsageError{Message: "konteks chat/pengirimnya belum lengkap, konfirmasi ga bisa dibikin."}
	}
	group, err := newOpaqueToken()
	if err != nil {
		return err
	}
	tokens := d.warnStore()
	ids, err := tokens.offer(env.ChatJID, scope, group, []string{"kick", "forgive", "cancel"}, target, time.Now())
	if err != nil {
		return err
	}
	prefix := menuPrefix(env.Prefix)
	buttons := []interactive.QuickReply{
		{Title: "Keluarkan", ID: prefix + "warn_confirm " + ids["kick"]},
		{Title: "Maafkan", ID: prefix + "warn_confirm " + ids["forgive"]},
		{Title: "Batal", ID: prefix + "warn_confirm " + ids["cancel"]},
	}
	// Same one-target mention as the 1/3 notice: the body's @token and the
	// leaf's MentionedJID come from the shared renderer, so a device suffix or
	// a LID never splits the tagged identity.
	token := mention.Token(target.JID)
	targets := mention.Targets([]string{target.JID})
	who := mention.Label(target.JID, target.Name)
	if token != "" && len(targets) > 0 {
		who = token
	}
	body := fmt.Sprintf("%s udah kena %d peringatan.", who, store.ManualWarnMax)
	if reason != "" {
		body += "\n" + uiFact("Alasan", reason)
	}
	body += "\n\nmau gua keluarin dari grup? kalau pilih *Maafkan*, hitungannya balik ke 0. *Batal* biarin tetap 3/3."
	footer := fmt.Sprintf("cuma admin yang kasih warn ini yang bisa pilih · %d menit", int(warnConfirmTTL.Minutes()))
	msg, err := interactive.BuildNativeFlowQuickReplies(fmt.Sprintf("Peringatan %d dari %d", store.ManualWarnMax, store.ManualWarnMax), body, footer, buttons)
	if err != nil {
		tokens.drop(group)
		return fmt.Errorf("warn offer: %w", err)
	}
	if token != "" && len(targets) > 0 {
		if im := msg.GetInteractiveMessage(); im != nil {
			im.ContextInfo = &waE2E.ContextInfo{MentionedJID: targets}
		}
	}
	dispatch.MarkNoRetry(ctx)
	sentID, err := idSender.SendInteractiveID(ctx, env.ChatJID, msg)
	if err != nil {
		tokens.drop(group)
		return fmt.Errorf("warn offer: %w", err)
	}
	if strings.TrimSpace(sentID) == "" {
		tokens.drop(group)
		return fmt.Errorf("warn offer: interactive send returned no message id")
	}
	if !tokens.bind(group, sentID) {
		tokens.drop(group)
		return fmt.Errorf("warn offer: confirmation expired before send completed")
	}
	cc.MarkEffect()
	return nil
}

// warnConfirmCmd consumes one real button tap and runs exactly one action.
func (d *Deps) warnConfirmCmd() dispatch.HandlerFunc {
	return func(ctx context.Context, cc *dispatch.CommandContext) error {
		env := cc.Envelope
		if d.DB == nil {
			return &dispatch.UsageError{Message: "database belum siap, bentar ya."}
		}
		if err := warnActorGuard(cc, true); err != nil {
			return err
		}
		if !warnNativeTap(env) {
			return &dispatch.UsageError{Message: "tombol ini harus dipencet dari pesan konfirmasi warn ya."}
		}
		p, err := d.warnStore().take(env, strings.TrimSpace(env.Args[0]))
		if err != nil {
			return err
		}
		defer d.warnStore().release(p.chat, p.target)
		// The token is already spent: a later send/DB failure must not replay it.
		dispatch.MarkNoRetry(ctx)
		switch p.action {
		case "cancel":
			return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
				"oke, tetap 3/3. ga ada yang gua kick.")
		case "forgive":
			return d.warnForgive(ctx, cc, p)
		case "kick":
			return d.warnKick(ctx, cc, p)
		}
		return &dispatch.UsageError{Message: "aksi konfirmasi warn ga dikenal."}
	}
}

// warnForgive resets the count only while it is still at the ceiling.
func (d *Deps) warnForgive(ctx context.Context, cc *dispatch.CommandContext, p *warnPending) error {
	env := cc.Envelope
	count, err := d.DB.ManualWarnCount(ctx, env.ChatJID, p.target)
	if err != nil {
		return fmt.Errorf("warn forgive: %w", err)
	}
	if count < store.ManualWarnMax {
		return warnStaleError()
	}
	if err := d.DB.ManualWarnClear(ctx, env.ChatJID, p.target); err != nil {
		return fmt.Errorf("warn forgive: %w", err)
	}
	cc.MarkEffect()
	return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
		"warn "+mention.Label(p.target, p.label)+" gua reset ke 0. jangan diulang ya.")
}

// warnKick re-reads the live roster, re-checks membership/protection and the
// count, then kicks once. A failed kick keeps 3/3; a successful kick clears it.
func (d *Deps) warnKick(ctx context.Context, cc *dispatch.CommandContext, p *warnPending) error {
	env := cc.Envelope
	st, err := d.warnGroupState(ctx, env.ChatJID)
	if err != nil {
		return err
	}
	m, ok := warnMatchMember(st.members, p.target, p.alt)
	if !ok {
		return &dispatch.UsageError{Message: "target udah bukan member grup ini."}
	}
	if d.warnTargetProtected(m, st.detail, env.SenderJID) {
		return &dispatch.UsageError{Message: "owner, bot, admin grup, dan diri sendiri ga bisa gua kick dari sini ya."}
	}
	count, err := d.DB.ManualWarnCount(ctx, env.ChatJID, p.target)
	if err != nil {
		return fmt.Errorf("warn kick: %w", err)
	}
	if count < store.ManualWarnMax {
		return warnStaleError()
	}
	if d.GroupsTransport == nil {
		return &dispatch.UsageError{Message: "fitur kick belum nyala, bentar ya."}
	}
	if err := d.GroupsTransport.GroupKick(ctx, env.ChatJID, m.JID); err != nil {
		return fmt.Errorf("warn kick: %w", err)
	}
	cc.MarkEffect()
	if err := d.DB.ManualWarnClear(ctx, env.ChatJID, p.target); err != nil {
		// The kick is the real effect; never claim the counter was reset.
		if d.Logger != nil {
			d.Logger.Warn("manual_warn_clear_failed", "reason", "counter_clear_failed")
		}
		return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
			mention.Label(m.JID, m.Name)+" udah gua kick, tapi hitungan warn-nya belum kebersihin. cek warnlist ya.")
	}
	return cc.Reply.ReplyText(ctx, env.ChatJID, env.MessageID, env.SenderJID,
		mention.Label(m.JID, m.Name)+" udah gua kick. warn 3/3 gua tutup.")
}
