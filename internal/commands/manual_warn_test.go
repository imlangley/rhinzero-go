package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func TestManualWarnRoutes(t *testing.T) {
	h := newSmokeHarness(t)
	for _, family := range []string{"warn warning tegur peringatan", "warnlist listwarn cekwarn", "unwarn delwarn kurangiwarn", "resetwarn clearwarn hapuswarn", "warn_confirm"} {
		names := strings.Fields(family)
		for _, name := range names {
			r, ok := h.router.Lookup(name)
			if !ok || r.Name() != names[0] || !r.Spec.GroupOnly || !r.Spec.AdminOnly || r.Spec.Hidden != (name == "warn_confirm") || credits.CommandCost(name).Cost != 0 {
				t.Errorf("%s: missing free admin group route for %s", name, names[0])
			}
		}
	}
}

const (
	warnGroupJIDStr = "120363021212121212@g.us"
	warnTargetJID   = "628222222222@s.whatsapp.net"
	warnAdminJID    = "628333333333@s.whatsapp.net"
	warnOtherJID    = "628444444444@s.whatsapp.net"
)

// warnFakeLister is the GroupLister+GroupSnapshotter+GroupMemberDirectory stub:
// one live snapshot plus recorded native mentions. snapDetail overrides the
// snapshot's group (cross-group guard test).
type warnFakeLister struct {
	detail      GroupDetail
	snapDetail  GroupDetail
	dirReads    int
	members     []GroupMemberName
	mentionText string
	mentionTo   []string
	mentionErr  error
}

func (l *warnFakeLister) ListGroups(context.Context) ([]GroupSummary, error) { return nil, nil }
func (l *warnFakeLister) GroupInfo(context.Context, string, string) (GroupDetail, error) {
	return l.detail, nil
}
func (l *warnFakeLister) GroupMembers(context.Context, string) ([]string, error) {
	out := make([]string, 0, len(l.members))
	for _, m := range l.members {
		out = append(out, m.JID)
	}
	return out, nil
}
func (l *warnFakeLister) LeaveGroup(context.Context, string) error { return nil }
func (l *warnFakeLister) SendMentions(_ context.Context, _, _, _, text string, mentions []string) error {
	l.mentionText, l.mentionTo = text, append([]string(nil), mentions...)
	return l.mentionErr
}
func (l *warnFakeLister) GroupSnapshot(context.Context, string, string) (GroupSnapshot, error) {
	detail := l.detail
	if l.snapDetail.JID != "" {
		detail = l.snapDetail
	}
	return GroupSnapshot{Detail: detail, Members: l.members}, nil
}
func (l *warnFakeLister) GroupMemberNames(context.Context, string) ([]GroupMemberName, error) {
	l.dirReads++
	return l.members, nil
}

// warnFakeInteractive records the native confirmation protos and reports the
// accepted message ID (bound to the prompt's quote stanza).
type warnFakeInteractive struct {
	msgs []*waE2E.Message
	ids  []string
	err  error
}

func (f *warnFakeInteractive) SendInteractive(ctx context.Context, chatJID string, msg *waE2E.Message) error {
	_, err := f.SendInteractiveID(ctx, chatJID, msg)
	return err
}

func (f *warnFakeInteractive) SendInteractiveID(_ context.Context, _ string, msg *waE2E.Message) (string, error) {
	f.msgs = append(f.msgs, msg)
	if f.err != nil {
		return "", f.err
	}
	id := fmt.Sprintf("warn-prompt-%d", len(f.msgs))
	f.ids = append(f.ids, id)
	return id, nil
}

// warnKickFailGroups fails the kick while keeping the fake's call log.
type warnKickFailGroups struct {
	fakeGroups
	err error
}

func (f *warnKickFailGroups) GroupKick(ctx context.Context, group, target string) error {
	f.calls = append(f.calls, "kick:"+target)
	return f.err
}

func newWarnHarness(t *testing.T) (*smokeHarness, *warnFakeLister, *warnFakeInteractive) {
	t.Helper()
	h := newSmokeHarness(t)
	h.chatID = warnGroupJIDStr
	lister := &warnFakeLister{
		detail: GroupDetail{JID: warnGroupJIDStr, IsBotAdmin: true},
		members: []GroupMemberName{
			{JID: warnTargetJID, Name: "Target"},
			{JID: warnAdminJID, Name: "Admin"},
			{JID: warnOtherJID, Name: "Admin B"},
			{JID: userJID, Name: "Actor"},
			{JID: ownerJID, Name: "Owner"},
			{JID: h.deps.BotJID, Name: "Bot"},
		},
	}
	it := &warnFakeInteractive{}
	h.deps.GroupLister = lister
	h.deps.InteractiveSender = it
	h.deps.OwnerCheck = func(jid, lid string) bool {
		return jid == h.ownerJID || lid == h.ownerJID
	}
	return h, lister, it
}

// warnEnv builds one synthetic group command frame.
func (h *smokeHarness) warnEnv(sender, cmd, args string, quoted *ingest.QuotedMessage, mentioned []string) ingest.Envelope {
	return ingest.Envelope{
		MessageID: fmt.Sprintf("warn-%s-%d", cmd, time.Now().UnixNano()),
		ChatJID:   h.chatID, SenderJID: sender, Timestamp: time.Now(), Kind: ingest.KindMessage,
		IsGroup: true, Prefix: ".", Command: cmd, RawArgs: args, Args: fieldsOf(args),
		Quoted: quoted, MentionedJIDs: mentioned,
	}
}

// warnDispatch runs one group command through a real dispatcher with admin/bot
// admin granted, exactly like the production guard pipeline.
func (h *smokeHarness) warnDispatch(t *testing.T, sender, cmd, args string, quoted *ingest.QuotedMessage, mentioned []string) (dispatch.Result, *captureMessenger) {
	t.Helper()
	return h.warnDispatchEnvelope(t, h.warnEnv(sender, cmd, args, quoted, mentioned))
}

func (h *smokeHarness) warnDispatchEnvelope(t *testing.T, env ingest.Envelope) (dispatch.Result, *captureMessenger) {
	t.Helper()
	return h.warnDispatchAs(t, env, func(jid, _ string) bool { return jid == h.ownerJID }, true, true)
}

func (h *smokeHarness) warnDispatchAs(t *testing.T, env ingest.Envelope, owner func(string, string) bool, admin, botAdmin bool) (dispatch.Result, *captureMessenger) {
	t.Helper()
	msgr := &captureMessenger{}
	d := &dispatch.Dispatcher{
		Router: h.router, Credits: h.deps.Credits, DB: h.deps.DB,
		Deduper:       ingest.NewDeduper(0, 0, 0),
		Reply:         msgr,
		Owner:         owner,
		Groups:        &fakeInspector{admin: admin, botAdmin: botAdmin},
		AbortReaction: func(context.Context, *dispatch.CommandContext, string) {},
	}
	return d.Dispatch(context.Background(), env, time.Now()), msgr
}

type warnButton struct {
	Title string `json:"display_text"`
	ID    string `json:"id"`
}

func warnButtons(t *testing.T, msg *waE2E.Message) []warnButton {
	t.Helper()
	nf := msg.GetInteractiveMessage().GetNativeFlowMessage()
	if nf == nil {
		t.Fatal("warn offer is not a native-flow interactive message")
	}
	out := make([]warnButton, 0, len(nf.GetButtons()))
	for _, b := range nf.GetButtons() {
		var p warnButton
		if err := json.Unmarshal([]byte(b.GetButtonParamsJSON()), &p); err != nil {
			t.Fatalf("button params: %v", err)
		}
		out = append(out, p)
	}
	return out
}

// warnTapEnvelope turns one actually-sent button ID into the envelope the real
// ingest parser produces for a phone tap quoting the prompt stanza.
func warnTapEnvelope(t *testing.T, chat, sender, id, promptID string) ingest.Envelope {
	t.Helper()
	chatJID, err := types.ParseJID(chat)
	if err != nil {
		t.Fatalf("chat jid: %v", err)
	}
	senderJID, err := types.ParseJID(sender)
	if err != nil {
		t.Fatalf("sender jid: %v", err)
	}
	evt := &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chatJID, Sender: senderJID, IsGroup: true},
			ID:            "tap-" + id, PushName: "tapper", Timestamp: time.Now(),
		},
		Message: &waE2E.Message{InteractiveResponseMessage: &waE2E.InteractiveResponseMessage{
			ContextInfo: &waE2E.ContextInfo{StanzaID: proto.String(promptID)},
			InteractiveResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage_{
				NativeFlowResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage{
					ParamsJSON: proto.String(fmt.Sprintf(`{"id":%q}`, id)),
				},
			},
		}},
	}
	env, decision, reason := ingest.Normalize(evt, ingest.NormalizeOptions{Prefixes: []string{"."}})
	if decision != ingest.DecisionNext {
		t.Fatalf("tap normalize decision=%v reason=%s", decision, reason)
	}
	if env.Command != "warn_confirm" || len(env.Args) != 1 {
		t.Fatalf("tap parsed command=%q args=%v, want warn_confirm <token>", env.Command, env.Args)
	}
	return env
}

func warnCount(t *testing.T, h *smokeHarness, member string) int {
	t.Helper()
	n, err := h.deps.DB.ManualWarnCount(context.Background(), warnGroupJIDStr, member)
	if err != nil {
		t.Fatalf("manual warn count: %v", err)
	}
	return n
}

// TestManualWarnFlow drives three warnings (mention then reply), checks the
// single native 3/3 prompt, parses a real sent button ID through ingest and
// proves the kick runs once, clears the count and rejects the sibling replay.
func TestManualWarnFlow(t *testing.T) {
	h, lister, it := newWarnHarness(t)
	quoted := &ingest.QuotedMessage{StanzaID: "q-target", Participant: warnTargetJID}

	res, _ := h.warnDispatch(t, userJID, "warn", "spam link", nil, []string{warnTargetJID})
	if res != dispatch.ResultOK {
		t.Fatalf("warn #1 (mention) = %v, want OK", res)
	}
	if lister.mentionText == "" || len(lister.mentionTo) != 1 || lister.mentionTo[0] != warnTargetJID {
		t.Fatalf("warn #1 native mention = %q to %v", lister.mentionText, lister.mentionTo)
	}
	for i := 2; i <= 3; i++ {
		res, _ = h.warnDispatch(t, userJID, "warn", "spam link", quoted, nil)
		if res != dispatch.ResultOK {
			t.Fatalf("warn #%d = %v, want OK", i, res)
		}
	}
	if got := warnCount(t, h, warnTargetJID); got != store.ManualWarnMax {
		t.Fatalf("count after 3 warns = %d, want %d", got, store.ManualWarnMax)
	}
	if len(it.msgs) != 1 {
		t.Fatalf("3/3 sent %d interactive messages, want exactly 1", len(it.msgs))
	}
	body := it.msgs[0].GetInteractiveMessage().GetBody().GetText()
	if !strings.Contains(body, "spam link") || !strings.Contains(body, "keluarin dari grup?") ||
		!strings.Contains(body, "*Maafkan*, hitungannya balik ke 0") || !strings.Contains(body, "*Batal* biarin tetap 3/3") {
		t.Fatalf("3/3 prompt body = %q, want reason + Maafkan/Batal meaning", body)
	}
	// Repeating .warn at 3 must re-offer without raising the count.
	res, _ = h.warnDispatch(t, userJID, "warn", "", quoted, nil)
	if res != dispatch.ResultOK || warnCount(t, h, warnTargetJID) != store.ManualWarnMax || len(it.msgs) != 2 {
		t.Fatalf("repeat at 3: result=%v count=%d offers=%d", res, warnCount(t, h, warnTargetJID), len(it.msgs))
	}
	// The repeat invalidated the first prompt; the newest offer is the live one.
	buttons := warnButtons(t, it.msgs[1])
	if len(buttons) != 3 || buttons[0].Title != "Kick" || buttons[1].Title != "Maafkan" || buttons[2].Title != "Batal" {
		t.Fatalf("buttons = %+v, want Kick/Maafkan/Batal", buttons)
	}

	kickEnv := warnTapEnvelope(t, warnGroupJIDStr, userJID, buttons[0].ID, it.ids[1])
	for _, roles := range [][2]bool{{false, true}, {true, false}} {
		denied := kickEnv
		denied.MessageID = fmt.Sprintf("denied-%t-%t", roles[0], roles[1])
		got, _ := h.warnDispatchAs(t, denied, h.deps.OwnerCheck, roles[0], roles[1])
		if got != dispatch.ResultGuardRejected || len(h.groups.calls) != 0 || warnCount(t, h, warnTargetJID) != 3 {
			t.Fatalf("lost admin rights %v: result=%v calls=%v", roles, got, h.groups.calls)
		}
	}
	res, msgr := h.warnDispatchEnvelope(t, kickEnv)
	if res != dispatch.ResultOK {
		t.Fatalf("kick tap = %v, want OK", res)
	}
	if len(h.groups.calls) != 1 || h.groups.calls[0] != "kick:"+warnTargetJID {
		t.Fatalf("kick calls = %v, want one kick of %s", h.groups.calls, warnTargetJID)
	}
	if got := warnCount(t, h, warnTargetJID); got != 0 {
		t.Fatalf("count after kick = %d, want 0", got)
	}
	if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "udah dikick") {
		t.Fatalf("kick reply = %v", msgr.replies)
	}

	// The Batal sibling of the SAME prompt is already consumed: no second kick.
	cancelEnv := warnTapEnvelope(t, warnGroupJIDStr, userJID, buttons[2].ID, it.ids[1])
	res, msgr = h.warnDispatchEnvelope(t, cancelEnv)
	if res != dispatch.ResultOK {
		t.Fatalf("sibling tap = %v, want usage outcome", res)
	}
	if len(h.groups.calls) != 1 {
		t.Fatalf("sibling tap kicked again: %v", h.groups.calls)
	}
	if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "nggak berlaku") {
		t.Fatalf("stale sibling reply = %v", msgr.replies)
	}
}

// TestManualWarnOfferMentionsTarget proves the 3/3 native prompt tags the same
// verified target as the 1/3 notice: one @<userpart> body token plus exactly one
// MentionedJID on the interactive leaf. The live 3/3 prompt rendered only digits
// because its body carried a bare userpart and the leaf had no mention metadata.
// Covers an empty roster name (the reported case), a LID target (opaque, never
// rewritten to a PN) and a device-suffixed JID (stripped).
func TestManualWarnOfferMentionsTarget(t *testing.T) {
	for _, tc := range []struct {
		name   string
		jid    string
		token  string
		target string
	}{
		{"pn-no-name", "628555666777@s.whatsapp.net", "@628555666777", "628555666777@s.whatsapp.net"},
		{"lid-no-name", "150000000000001@lid", "@150000000000001", "150000000000001@lid"},
		{"device-suffix", "628555666779:7@s.whatsapp.net", "@628555666779", "628555666779@s.whatsapp.net"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, lister, it := newWarnHarness(t)
			lister.members[0] = GroupMemberName{JID: tc.jid}
			quoted := &ingest.QuotedMessage{StanzaID: "q", Participant: tc.jid}
			for i := 0; i < 3; i++ {
				if res, _ := h.warnDispatch(t, userJID, "warn", "spam", quoted, nil); res != dispatch.ResultOK {
					t.Fatalf("warn #%d = %v, want OK", i+1, res)
				}
				if i < 2 && (!strings.Contains(lister.mentionText, tc.token) || !strings.Contains(lister.mentionText, fmt.Sprintf("%d/3", i+1)) ||
					len(lister.mentionTo) != 1 || lister.mentionTo[0] != tc.target) {
					t.Fatalf("%d/3 notice = %q to %v, want token %q to [%s]", i+1, lister.mentionText, lister.mentionTo, tc.token, tc.target)
				}
			}
			if len(it.msgs) != 1 {
				t.Fatalf("3/3 sent %d interactive messages, want exactly 1", len(it.msgs))
			}
			msg := it.msgs[0]
			body := msg.GetInteractiveMessage().GetBody().GetText()
			if !strings.Contains(body, tc.token) {
				t.Fatalf("3/3 body = %q, want the same mention token %q as 1/3", body, tc.token)
			}
			// The visible tag is the bare userpart: a server suffix or device
			// suffix would render literally instead of the contact name.
			for _, leaked := range []string{"@lid", "@s.whatsapp.net"} {
				if strings.Contains(body, leaked) || strings.Contains(lister.mentionText, leaked) {
					t.Fatalf("mention text leaked %q: body=%q notice=%q", leaked, body, lister.mentionText)
				}
			}
			if strings.Contains(body, tc.token+":") || strings.Contains(lister.mentionText, tc.token+":") {
				t.Fatalf("mention text kept a device suffix: body=%q notice=%q", body, lister.mentionText)
			}
			mentions := msg.GetInteractiveMessage().GetContextInfo().GetMentionedJID()
			if len(mentions) != 1 || mentions[0] != tc.target {
				t.Fatalf("3/3 MentionedJID = %v, want exactly [%s]", mentions, tc.target)
			}
			if n := strings.Count(body, tc.token); n != 1 || len(mentions) != 1 {
				t.Fatalf("3/3 body has %d copies of %q for %d MentionedJID, want one target", n, tc.token, len(mentions))
			}
			if !strings.Contains(body, "alasan: spam") {
				t.Fatalf("3/3 body = %q, want the sanitized reason", body)
			}
			if buttons := warnButtons(t, msg); len(buttons) != 3 || buttons[0].Title != "Kick" || buttons[2].Title != "Batal" {
				t.Fatalf("3/3 buttons = %+v, want Kick/Maafkan/Batal", buttons)
			}
			if footer := msg.GetInteractiveMessage().GetFooter().GetText(); !strings.Contains(footer, "menit") {
				t.Fatalf("3/3 footer = %q, want the 5-minute note", footer)
			}
		})
	}
}

// Adjustment and action feedback stays passive. Only verified list members are tagged.
func TestManualWarnFeedbackLabels(t *testing.T) {
	quoted := func() *ingest.QuotedMessage {
		return &ingest.QuotedMessage{StanzaID: "q", Participant: warnTargetJID}
	}
	noPing := func(t *testing.T, text string) {
		t.Helper()
		if strings.Contains(text, "@") || strings.Contains(text, jidUser(warnTargetJID)) {
			t.Fatalf("passive reply leaked a number/LID or mention: %q", text)
		}
	}
	warnN := func(t *testing.T, h *smokeHarness, n int) {
		t.Helper()
		for i := 0; i < n; i++ {
			if res, _ := h.warnDispatch(t, userJID, "warn", "", quoted(), nil); res != dispatch.ResultOK {
				t.Fatalf("warn #%d = %v", i+1, res)
			}
		}
	}

	t.Run("notice-fallback", func(t *testing.T) {
		// No GroupLister: the notice must use the safe label, never a bare
		// @number that would render without mention context.
		d := &Deps{}
		msgr := &captureMessenger{}
		cc := &dispatch.CommandContext{
			Envelope: ingest.Envelope{ChatJID: warnGroupJIDStr, MessageID: "m", SenderJID: userJID},
			Reply:    msgr,
		}
		for _, m := range []GroupMemberName{{JID: warnTargetJID, Name: "Target"}, {JID: warnTargetJID}} {
			if err := d.warnSendNotice(context.Background(), cc, m, 1, ""); err != nil {
				t.Fatalf("fallback notice: %v", err)
			}
			got := msgr.replies[len(msgr.replies)-1]
			want := "Target"
			if m.Name == "" {
				want = "anggota"
			}
			if !strings.Contains(got, want) {
				t.Fatalf("fallback notice = %q, want %q", got, want)
			}
			noPing(t, got)
		}
	})

	t.Run("unwarn-resetwarn", func(t *testing.T) {
		h, _, _ := newWarnHarness(t)
		warnN(t, h, 2)
		res, msgr := h.warnDispatch(t, userJID, "unwarn", "", quoted(), nil)
		if res != dispatch.ResultOK || len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "Target") {
			t.Fatalf("unwarn = %v replies=%v, want the safe name", res, msgr.replies)
		}
		noPing(t, msgr.replies[0])
		res, msgr = h.warnDispatch(t, userJID, "resetwarn", "", quoted(), nil)
		if res != dispatch.ResultOK || len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "Target") {
			t.Fatalf("resetwarn = %v replies=%v, want the safe name", res, msgr.replies)
		}
		noPing(t, msgr.replies[0])
	})

	t.Run("forgive", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			strip bool
			want  string
		}{
			{"named", false, "Target"},
			{"no-name", true, "anggota"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, lister, it := newWarnHarness(t)
				if tc.strip {
					lister.members[0] = GroupMemberName{JID: warnTargetJID}
				}
				warnN(t, h, 3)
				buttons := warnButtons(t, it.msgs[0])
				res, msgr := h.warnDispatchEnvelope(t, warnTapEnvelope(t, warnGroupJIDStr, userJID, buttons[1].ID, it.ids[0]))
				if res != dispatch.ResultOK || len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], tc.want) {
					t.Fatalf("forgive = %v replies=%v, want %q", res, msgr.replies, tc.want)
				}
				noPing(t, msgr.replies[0])
			})
		}
	})

	t.Run("kick", func(t *testing.T) {
		h, _, it := newWarnHarness(t)
		warnN(t, h, 3)
		buttons := warnButtons(t, it.msgs[0])
		res, msgr := h.warnDispatchEnvelope(t, warnTapEnvelope(t, warnGroupJIDStr, userJID, buttons[0].ID, it.ids[0]))
		if res != dispatch.ResultOK || len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "Target") {
			t.Fatalf("kick = %v replies=%v, want the safe name", res, msgr.replies)
		}
		noPing(t, msgr.replies[0])
		if len(h.groups.calls) != 1 || h.groups.calls[0] != "kick:"+warnTargetJID {
			t.Fatalf("kick calls = %v", h.groups.calls)
		}
	})

	t.Run("warnlist-foreign-snapshot", func(t *testing.T) {
		// A foreign snapshot must neither supply names nor trigger another IQ.
		h, lister, _ := newWarnHarness(t)
		warnN(t, h, 1)
		lister.snapDetail = GroupDetail{JID: "999@g.us"}
		lister.dirReads = 0
		res, msgr := h.warnDispatch(t, userJID, "warnlist", "1", nil, nil)
		if lister.dirReads != 0 {
			t.Fatal("warnlist retried a foreign snapshot via the directory")
		}
		if res != dispatch.ResultOK || len(msgr.replies) == 0 {
			t.Fatalf("warnlist = %v replies=%v", res, msgr.replies)
		}
		got := msgr.replies[0]
		if strings.Contains(got, "Target") || !strings.Contains(got, "anggota ") {
			t.Fatalf("warnlist = %q, want indexes from this group only, no foreign name", got)
		}
		noPing(t, got)
	})

	t.Run("warnlist", func(t *testing.T) {
		h, lister, _ := newWarnHarness(t)
		warnN(t, h, 1)
		lister.mentionText, lister.mentionTo = "", nil
		unknowns := []string{"628999900001@s.whatsapp.net", "628999900002@s.whatsapp.net"}
		for _, unknown := range unknowns {
			if _, err := h.deps.DB.ManualWarnAdd(context.Background(), warnGroupJIDStr, unknown, time.Now().UnixMilli()); err != nil {
				t.Fatalf("seed unknown warn: %v", err)
			}
		}
		res, msgr := h.warnDispatch(t, userJID, "warnlist", "1", nil, nil)
		if res != dispatch.ResultOK || len(msgr.replies) != 0 {
			t.Fatalf("warnlist = %v replies=%v", res, msgr.replies)
		}
		got := lister.mentionText
		if !strings.Contains(got, "@"+jidUser(warnTargetJID)+" — 1/3") || len(lister.mentionTo) != 1 || lister.mentionTo[0] != warnTargetJID {
			t.Fatalf("warnlist = %q to %v, want one verified target", got, lister.mentionTo)
		}
		// Unknown members keep distinct indexes instead of a bare number/LID.
		indexes := map[string]bool{}
		fields := strings.Fields(got)
		for i := 0; i+1 < len(fields); i++ {
			if fields[i] == "anggota" {
				indexes[fields[i+1]] = true
			}
		}
		if len(indexes) != len(unknowns) {
			t.Fatalf("warnlist = %q, want %d distinct anggota indexes, got %v", got, len(unknowns), indexes)
		}
		for _, unknown := range unknowns {
			if strings.Contains(got, jidUser(unknown)) {
				t.Fatalf("warnlist leaked the unknown member's number: %q", got)
			}
		}
	})
}

// TestManualWarnForeignAndStale proves a foreign requester cannot use a token
// and a count change invalidates the pending prompt.
func TestManualWarnForeignAndStale(t *testing.T) {
	h, _, it := newWarnHarness(t)
	quoted := &ingest.QuotedMessage{StanzaID: "q", Participant: warnTargetJID}
	for i := 0; i < 3; i++ {
		if res, _ := h.warnDispatch(t, userJID, "warn", "", quoted, nil); res != dispatch.ResultOK {
			t.Fatalf("warn #%d = %v", i+1, res)
		}
	}
	buttons := warnButtons(t, it.msgs[0])

	// Foreign sender: same chat, different requester.
	foreign := warnTapEnvelope(t, warnGroupJIDStr, warnOtherJID, buttons[0].ID, it.ids[0])
	res, msgr := h.warnDispatchEnvelope(t, foreign)
	if res != dispatch.ResultOK || len(h.groups.calls) != 0 {
		t.Fatalf("foreign tap result=%v kicks=%v", res, h.groups.calls)
	}
	if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "nggak berlaku") {
		t.Fatalf("foreign reply = %v", msgr.replies)
	}

	// Count change via .unwarn invalidates the original prompt.
	if res, _ := h.warnDispatch(t, userJID, "unwarn", "", quoted, nil); res != dispatch.ResultOK {
		t.Fatalf("unwarn = %v", res)
	}
	if got := warnCount(t, h, warnTargetJID); got != 2 {
		t.Fatalf("count after unwarn = %d, want 2", got)
	}
	stale := warnTapEnvelope(t, warnGroupJIDStr, userJID, buttons[0].ID, it.ids[0])
	res, _ = h.warnDispatchEnvelope(t, stale)
	if res != dispatch.ResultOK || len(h.groups.calls) != 0 {
		t.Fatalf("stale tap result=%v kicks=%v", res, h.groups.calls)
	}
}

// TestManualWarnProtectedAndIsolation proves owner/admin/self targets are
// refused and the manual ledger never touches automatic warn types or groups.
func TestManualWarnProtectedAndIsolation(t *testing.T) {
	h, lister, _ := newWarnHarness(t)
	lister.detail.Admins = []string{warnAdminJID}

	for _, target := range []string{ownerJID, warnAdminJID, userJID, h.deps.BotJID} {
		quoted := &ingest.QuotedMessage{StanzaID: "q", Participant: target}
		res, msgr := h.warnDispatch(t, userJID, "warn", "", quoted, nil)
		if res != dispatch.ResultOK {
			t.Fatalf("protected %s = %v, want usage outcome", target, res)
		}
		if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "ga bisa dikasih warn") {
			t.Fatalf("protected %s reply = %v", target, msgr.replies)
		}
	}
	if got := warnCount(t, h, ownerJID); got != 0 {
		t.Fatalf("protected target got %d warnings", got)
	}

	// Automatic warn type stays isolated.
	ctx := context.Background()
	if _, err := h.deps.DB.WarnUpsert(ctx, warnGroupJIDStr, warnTargetJID, "antibot", 3, time.Now().UnixMilli()); err != nil {
		t.Fatalf("auto warn: %v", err)
	}
	quoted := &ingest.QuotedMessage{StanzaID: "q", Participant: warnTargetJID}
	if res, _ := h.warnDispatch(t, userJID, "warn", "", quoted, nil); res != dispatch.ResultOK {
		t.Fatalf("manual warn = %v", res)
	}
	if got := warnCount(t, h, warnTargetJID); got != 1 {
		t.Fatalf("manual count = %d, want 1", got)
	}
	var auto int
	if err := h.deps.DB.QueryRowContext(ctx, `SELECT count FROM group_warnings
		WHERE group_jid = ? AND sender_jid = ? AND warn_type = 'antibot'`,
		warnGroupJIDStr, warnTargetJID).Scan(&auto); err != nil {
		t.Fatalf("auto row: %v", err)
	}
	if auto != 1 {
		t.Fatalf("auto count = %d, want 1 (manual write leaked)", auto)
	}

	// Other groups keep their own counter.
	if _, err := h.deps.DB.ManualWarnAdd(ctx, "999@g.us", warnTargetJID, time.Now().UnixMilli()); err != nil {
		t.Fatalf("other group warn: %v", err)
	}
	if got := warnCount(t, h, warnTargetJID); got != 1 {
		t.Fatalf("group A count = %d after group B write", got)
	}
}

// TestManualWarnKickFailureKeepsCount proves a failed kick never loses the 3/3
// count and the spent token cannot be replayed.
func TestManualWarnKickFailureKeepsCount(t *testing.T) {
	h, _, it := newWarnHarness(t)
	quoted := &ingest.QuotedMessage{StanzaID: "q", Participant: warnTargetJID}
	for i := 0; i < 3; i++ {
		if res, _ := h.warnDispatch(t, userJID, "warn", "", quoted, nil); res != dispatch.ResultOK {
			t.Fatalf("warn #%d = %v", i+1, res)
		}
	}
	buttons := warnButtons(t, it.msgs[0])
	h.deps.GroupsTransport = &warnKickFailGroups{err: errors.New("kick refused")}

	kickEnv := warnTapEnvelope(t, warnGroupJIDStr, userJID, buttons[0].ID, it.ids[0])
	res, _ := h.warnDispatchEnvelope(t, kickEnv)
	if res != dispatch.ResultFailed {
		t.Fatalf("failed kick = %v, want Failed", res)
	}
	if got := warnCount(t, h, warnTargetJID); got != store.ManualWarnMax {
		t.Fatalf("count after failed kick = %d, want %d", got, store.ManualWarnMax)
	}
	// Replaying the spent token must not attempt a second kick.
	res, _ = h.warnDispatchEnvelope(t, kickEnv)
	if res != dispatch.ResultOK {
		t.Fatalf("replayed kick = %v, want usage outcome", res)
	}
	if got := h.deps.GroupsTransport.(*warnKickFailGroups).calls; len(got) != 1 {
		t.Fatalf("kick attempts = %v, want exactly 1", got)
	}
}

// TestManualWarnListPaging proves the listing is bounded and paged.
func TestManualWarnListPaging(t *testing.T) {
	h, _, _ := newWarnHarness(t)
	ctx := context.Background()
	for i := 0; i < 11; i++ {
		member := fmt.Sprintf("6285555%05d@s.whatsapp.net", i)
		if _, err := h.deps.DB.ManualWarnAdd(ctx, warnGroupJIDStr, member, time.Now().UnixMilli()); err != nil {
			t.Fatalf("seed warn: %v", err)
		}
	}
	res, msgr := h.warnDispatch(t, userJID, "warnlist", "1", nil, nil)
	if res != dispatch.ResultOK {
		t.Fatalf("warnlist 1 = %v", res)
	}
	if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "halaman 1/2") {
		t.Fatalf("page 1 reply = %v", msgr.replies)
	}
	res, msgr = h.warnDispatch(t, userJID, "warnlist", "2", nil, nil)
	if res != dispatch.ResultOK {
		t.Fatalf("warnlist 2 = %v", res)
	}
	if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "halaman 2/2") {
		t.Fatalf("page 2 reply = %v", msgr.replies)
	}

	// No target: usage only, no write.
	res, msgr = h.warnDispatch(t, userJID, "warn", "", nil, nil)
	if res != dispatch.ResultOK {
		t.Fatalf("warn without target = %v", res)
	}
	if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "reply pesan orangnya") {
		t.Fatalf("no-target reply = %v", msgr.replies)
	}
}

// TestManualWarnCrossAdminStale proves the prompt is invalidated across admins:
// A's 3/3, B's unwarn (3→2), B's re-warn (2→3) must not let A's OLD kick token
// fire on the new 3/3 state (no ABA).
func TestManualWarnCrossAdminStale(t *testing.T) {
	h, _, it := newWarnHarness(t)
	quoted := &ingest.QuotedMessage{StanzaID: "q", Participant: warnTargetJID}
	for i := 0; i < 3; i++ {
		if res, _ := h.warnDispatch(t, userJID, "warn", "", quoted, nil); res != dispatch.ResultOK {
			t.Fatalf("warn #%d = %v", i+1, res)
		}
	}
	oldButtons := warnButtons(t, it.msgs[0])

	// Admin B lowers the count; every admin's prompt for this target must die.
	if res, _ := h.warnDispatch(t, warnOtherJID, "unwarn", "", quoted, nil); res != dispatch.ResultOK {
		t.Fatalf("unwarn B = %v", res)
	}
	if got := warnCount(t, h, warnTargetJID); got != 2 {
		t.Fatalf("count after B unwarn = %d, want 2", got)
	}
	// B re-raises to 3, creating the only live prompt.
	if res, _ := h.warnDispatch(t, warnOtherJID, "warn", "", quoted, nil); res != dispatch.ResultOK {
		t.Fatalf("warn B = %v", res)
	}
	if len(it.msgs) != 2 {
		t.Fatalf("offers = %d, want 2", len(it.msgs))
	}
	oldKick := warnTapEnvelope(t, warnGroupJIDStr, userJID, oldButtons[0].ID, it.ids[0])
	res, msgr := h.warnDispatchEnvelope(t, oldKick)
	if res != dispatch.ResultOK || len(h.groups.calls) != 0 {
		t.Fatalf("old prompt kick result=%v calls=%v", res, h.groups.calls)
	}
	if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "nggak berlaku") {
		t.Fatalf("old prompt reply = %v", msgr.replies)
	}

	// B's Maafkan resets to 0, and no kick ever ran.
	newButtons := warnButtons(t, it.msgs[1])
	forgive := warnTapEnvelope(t, warnGroupJIDStr, warnOtherJID, newButtons[1].ID, it.ids[1])
	if res, _ := h.warnDispatchEnvelope(t, forgive); res != dispatch.ResultOK {
		t.Fatalf("forgive = %v", res)
	}
	if got := warnCount(t, h, warnTargetJID); got != 0 {
		t.Fatalf("count after forgive = %d, want 0", got)
	}
	if len(h.groups.calls) != 0 {
		t.Fatalf("kicks = %v, want none", h.groups.calls)
	}
}

// TestManualWarnPlainTextAndCancel proves a typed command cannot consume a real
// token, and Batal keeps 3/3 while its siblings die.
func TestManualWarnPlainTextAndCancel(t *testing.T) {
	h, _, it := newWarnHarness(t)
	quoted := &ingest.QuotedMessage{StanzaID: "q", Participant: warnTargetJID}
	for i := 0; i < 3; i++ {
		if res, _ := h.warnDispatch(t, userJID, "warn", "", quoted, nil); res != dispatch.ResultOK {
			t.Fatalf("warn #%d = %v", i+1, res)
		}
	}
	buttons := warnButtons(t, it.msgs[0])
	token := strings.Fields(buttons[0].ID)[1]

	plain := ingest.Envelope{
		MessageID: "plain-warn-confirm", ChatJID: warnGroupJIDStr, SenderJID: userJID,
		Timestamp: time.Now(), Kind: ingest.KindMessage, IsGroup: true,
		Prefix: ".", Command: "warn_confirm", RawArgs: token, Args: []string{token},
		Raw: &waE2E.Message{Conversation: proto.String(".warn_confirm " + token)},
	}
	res, msgr := h.warnDispatchEnvelope(t, plain)
	if res != dispatch.ResultOK || len(h.groups.calls) != 0 || warnCount(t, h, warnTargetJID) != store.ManualWarnMax {
		t.Fatalf("plain text result=%v kicks=%v count=%d", res, h.groups.calls, warnCount(t, h, warnTargetJID))
	}
	if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "harus ditekan") {
		t.Fatalf("plain text reply = %v", msgr.replies)
	}

	// The real Batal tap still works because the plain text did not consume it.
	cancel := warnTapEnvelope(t, warnGroupJIDStr, userJID, buttons[2].ID, it.ids[0])
	res, msgr = h.warnDispatchEnvelope(t, cancel)
	if res != dispatch.ResultOK || warnCount(t, h, warnTargetJID) != store.ManualWarnMax {
		t.Fatalf("cancel result=%v count=%d", res, warnCount(t, h, warnTargetJID))
	}
	if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "tetap 3/3") {
		t.Fatalf("cancel reply = %v", msgr.replies)
	}
	// A second tap on the spent Batal token is stale, not a second action.
	res, msgr = h.warnDispatchEnvelope(t, cancel)
	if res != dispatch.ResultOK || len(h.groups.calls) != 0 {
		t.Fatalf("replayed cancel result=%v kicks=%v", res, h.groups.calls)
	}
	if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "nggak berlaku") {
		t.Fatalf("replayed cancel reply = %v", msgr.replies)
	}
}

// TestManualWarnGuardMetadataAndMentions closes the dispatcher owner bypass,
// refuses wrong-group metadata and rejects ambiguous/unknown/mismatched tags.
func TestManualWarnGuardMetadataAndMentions(t *testing.T) {
	h, lister, _ := newWarnHarness(t)
	quoted := &ingest.QuotedMessage{StanzaID: "q", Participant: warnTargetJID}
	isOwner := func(jid, _ string) bool { return jid == h.ownerJID }

	// Owner but NOT a group admin: the dispatcher bypass is not enough.
	res, msgr := h.warnDispatchAs(t, h.warnEnv(ownerJID, "warn", "", quoted, nil), isOwner, false, true)
	if res != dispatch.ResultOK || warnCount(t, h, warnTargetJID) != 0 {
		t.Fatalf("owner non-admin warn result=%v count=%d", res, warnCount(t, h, warnTargetJID))
	}
	if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "khusus admin grup") {
		t.Fatalf("owner non-admin reply = %v", msgr.replies)
	}

	// The same owner, promoted to group admin, is accepted.
	res, _ = h.warnDispatchAs(t, h.warnEnv(ownerJID, "warn", "", quoted, nil), isOwner, true, true)
	if res != dispatch.ResultOK || warnCount(t, h, warnTargetJID) != 1 {
		t.Fatalf("promoted owner warn result=%v count=%d", res, warnCount(t, h, warnTargetJID))
	}

	// Metadata for another group is refused and never counted.
	lister.detail.JID = "999@g.us"
	res, msgr = h.warnDispatch(t, userJID, "warn", "", quoted, nil)
	if res != dispatch.ResultOK || warnCount(t, h, warnTargetJID) != 1 {
		t.Fatalf("wrong-group result=%v count=%d", res, warnCount(t, h, warnTargetJID))
	}
	if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "metadata grup") {
		t.Fatalf("wrong-group reply = %v", msgr.replies)
	}
	lister.detail.JID = warnGroupJIDStr

	// Unknown mention.
	res, msgr = h.warnDispatch(t, userJID, "warn", "", nil, []string{"628777777777@s.whatsapp.net"})
	if res != dispatch.ResultOK || warnCount(t, h, warnTargetJID) != 1 {
		t.Fatalf("unknown mention result=%v count=%d", res, warnCount(t, h, warnTargetJID))
	}
	if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "bukan member") {
		t.Fatalf("unknown mention reply = %v", msgr.replies)
	}

	// Two distinct mentions.
	res, msgr = h.warnDispatch(t, userJID, "warn", "", nil, []string{warnTargetJID, warnAdminJID})
	if res != dispatch.ResultOK || warnCount(t, h, warnTargetJID) != 1 {
		t.Fatalf("ambiguous mention result=%v count=%d", res, warnCount(t, h, warnTargetJID))
	}
	if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "kebanyakan") {
		t.Fatalf("ambiguous mention reply = %v", msgr.replies)
	}

	// Quote A + mention B is a mismatch.
	res, msgr = h.warnDispatch(t, userJID, "warn", "", quoted, []string{warnAdminJID})
	if res != dispatch.ResultOK || warnCount(t, h, warnTargetJID) != 1 {
		t.Fatalf("mismatch result=%v count=%d", res, warnCount(t, h, warnTargetJID))
	}
	if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "beda") {
		t.Fatalf("mismatch reply = %v", msgr.replies)
	}

	// Quote A + mention A is accepted.
	res, _ = h.warnDispatch(t, userJID, "warn", "", quoted, []string{warnTargetJID})
	if res != dispatch.ResultOK || warnCount(t, h, warnTargetJID) != 2 {
		t.Fatalf("matching quote+mention result=%v count=%d", res, warnCount(t, h, warnTargetJID))
	}
}

// TestManualWarnHints proves unwarn/reset never tell the admin to add a warn.
func TestManualWarnHints(t *testing.T) {
	h, _, _ := newWarnHarness(t)
	for _, tc := range []struct {
		cmd, want, forbidden string
	}{
		{"warn", "warn @member spam", ""},
		{"unwarn", "unwarn @member", "warn @member spam"},
		{"resetwarn", "resetwarn @member", "warn @member spam"},
	} {
		res, msgr := h.warnDispatch(t, userJID, tc.cmd, "", nil, nil)
		if res != dispatch.ResultOK {
			t.Fatalf("%s without target = %v", tc.cmd, res)
		}
		if len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], tc.want) {
			t.Fatalf("%s hint = %v, want %q", tc.cmd, msgr.replies, tc.want)
		}
		if tc.forbidden != "" && strings.Contains(msgr.replies[0], tc.forbidden) {
			t.Fatalf("%s hint wrongly suggests a warn: %v", tc.cmd, msgr.replies)
		}
	}
}
