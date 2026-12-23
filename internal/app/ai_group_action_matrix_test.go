package app

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"
)

// matrixGroupTransport records the real transport verbs. Successful mutations
// call dispatch.RecordEffect exactly like the production waAdapter, so the
// nested child's effect evidence is the same on this fake.
type matrixGroupTransport struct {
	link     string
	opens    []bool
	kicks    []string
	adds     []string
	promotes []string
	demotes  []string
	names    []string
	descs    []string
	invites  []bool
}

func (g *matrixGroupTransport) GroupInviteLink(ctx context.Context, _ string, reset bool) (string, error) {
	g.invites = append(g.invites, reset)
	if reset {
		dispatch.RecordEffect(ctx)
	}
	return g.link, nil
}

func (g *matrixGroupTransport) GroupSetOpen(ctx context.Context, _ string, locked bool) error {
	g.opens = append(g.opens, locked)
	dispatch.RecordEffect(ctx)
	return nil
}

func (g *matrixGroupTransport) IsGroupAdmin(context.Context, string, string) (bool, bool, error) {
	return true, true, nil
}

func (g *matrixGroupTransport) IsCommandBanned(context.Context, string, string) (bool, error) {
	return false, nil
}

func (g *matrixGroupTransport) GroupKick(ctx context.Context, _, user string) error {
	g.kicks = append(g.kicks, user)
	dispatch.RecordEffect(ctx)
	return nil
}

func (g *matrixGroupTransport) GroupAdd(ctx context.Context, _, user string) error {
	g.adds = append(g.adds, user)
	dispatch.RecordEffect(ctx)
	return nil
}

func (g *matrixGroupTransport) GroupPromote(ctx context.Context, _, user string) error {
	g.promotes = append(g.promotes, user)
	dispatch.RecordEffect(ctx)
	return nil
}

func (g *matrixGroupTransport) GroupDemote(ctx context.Context, _, user string) error {
	g.demotes = append(g.demotes, user)
	dispatch.RecordEffect(ctx)
	return nil
}

func (g *matrixGroupTransport) GroupSetName(ctx context.Context, _, name string) error {
	g.names = append(g.names, name)
	dispatch.RecordEffect(ctx)
	return nil
}

func (g *matrixGroupTransport) GroupSetDescription(ctx context.Context, _, desc string) error {
	g.descs = append(g.descs, desc)
	dispatch.RecordEffect(ctx)
	return nil
}

func (g *matrixGroupTransport) effects() int {
	return len(g.opens) + len(g.kicks) + len(g.adds) + len(g.promotes) +
		len(g.demotes) + len(g.names) + len(g.descs) + len(g.invites)
}

type matrixGroupLister struct {
	info    commands.GroupDetail
	members []string
	texts   []string
	sent    [][]string
}

func (l *matrixGroupLister) ListGroups(context.Context) ([]commands.GroupSummary, error) {
	return nil, nil
}

func (l *matrixGroupLister) GroupInfo(context.Context, string, string) (commands.GroupDetail, error) {
	return l.info, nil
}

func (l *matrixGroupLister) GroupMembers(context.Context, string) ([]string, error) {
	return l.members, nil
}

func (l *matrixGroupLister) LeaveGroup(context.Context, string) error { return nil }

func (l *matrixGroupLister) SendMentions(ctx context.Context, _, _, _, text string, mentions []string) error {
	l.texts = append(l.texts, text)
	l.sent = append(l.sent, append([]string(nil), mentions...))
	dispatch.RecordEffect(ctx)
	return nil
}

var errMatrixReply = errors.New("ambiguous send")

type matrixFailReply struct{}

func (matrixFailReply) ReplyText(context.Context, string, string, string, string) error {
	return errMatrixReply
}
func (matrixFailReply) React(context.Context, string, string, string) error { return nil }
func (matrixFailReply) RevokeMessage(context.Context, string, string, string) error {
	return nil
}
func (matrixFailReply) Send(context.Context, string, *waE2E.Message) error { return nil }

const (
	matrixChat   = "120363021212121299@g.us"
	matrixSender = "6282222222222@s.whatsapp.net"
	matrixTarget = "6283333333333@s.whatsapp.net"
)

type matrixGroupActions struct {
	a     *App
	reps  *captureReply
	inter *captureInteractive
	tr    *matrixGroupTransport
	l     *matrixGroupLister
}

func matrixSetup(t *testing.T) matrixGroupActions {
	t.Helper()
	a, reps := e2eApp(t)
	inter := &captureInteractive{}
	tr := &matrixGroupTransport{link: "https://chat.whatsapp.com/matrix"}
	l := &matrixGroupLister{
		info:    commands.GroupDetail{JID: matrixChat, IsUserAdmin: true, IsBotAdmin: true},
		members: []string{matrixSender, matrixTarget},
	}
	deps := a.pending.cmdDeps
	deps.InteractiveSender = inter
	deps.GroupsTransport = tr
	deps.GroupLister = l
	a.pending.dispatcher.Groups = bridgeAdminInspector{}
	return matrixGroupActions{a: a, reps: reps, inter: inter, tr: tr, l: l}
}

func matrixEvent(id, text string, mention bool) *events.Message {
	if mention {
		return groupMentionEvent(id, matrixChat, matrixSender, text, []string{matrixTarget})
	}
	return groupEvent(id, matrixChat, matrixSender, text)
}

type matrixActionCase struct {
	source  string
	args    string
	mention bool
	cost    int
	// effects counts the real observable mutation for this action; nil means
	// the transport verbs recorded in tr.
	effects func(f matrixGroupActions) int
	check   func(t *testing.T, tr *matrixGroupTransport, l *matrixGroupLister, a *App)
}

// TestAIParityGroupActionMatrix walks every isAIGroupMutation source through the
// real normalized model tool -> one interactive offer -> same chat/sender click
// -> guarded handler, and asserts the actual transport/DB effect exactly once
// with the measured child lease cost.
func TestAIParityGroupActionMatrix(t *testing.T) {
	cases := []matrixActionCase{
		{source: "opengroup", args: `{}`, cost: 0, check: func(t *testing.T, tr *matrixGroupTransport, _ *matrixGroupLister, _ *App) {
			if len(tr.opens) != 1 || tr.opens[0] {
				t.Fatalf("opens=%v, want exactly one open(false)", tr.opens)
			}
		}},
		{source: "closegroup", args: `{}`, cost: 0, check: func(t *testing.T, tr *matrixGroupTransport, _ *matrixGroupLister, _ *App) {
			if len(tr.opens) != 1 || !tr.opens[0] {
				t.Fatalf("opens=%v, want exactly one close(true)", tr.opens)
			}
		}},
		{source: "kick", args: `{"target":"6283333333333","confirm":false}`, mention: true, cost: 0, check: func(t *testing.T, tr *matrixGroupTransport, _ *matrixGroupLister, _ *App) {
			if len(tr.kicks) != 1 || tr.kicks[0] != matrixTarget {
				t.Fatalf("kicks=%v", tr.kicks)
			}
		}},
		{source: "promote", args: `{"target":"6283333333333"}`, mention: true, cost: 0, check: func(t *testing.T, tr *matrixGroupTransport, _ *matrixGroupLister, _ *App) {
			if len(tr.promotes) != 1 || tr.promotes[0] != matrixTarget {
				t.Fatalf("promotes=%v", tr.promotes)
			}
		}},
		{source: "demote", args: `{"target":"6283333333333"}`, mention: true, cost: 0, check: func(t *testing.T, tr *matrixGroupTransport, _ *matrixGroupLister, _ *App) {
			if len(tr.demotes) != 1 || tr.demotes[0] != matrixTarget {
				t.Fatalf("demotes=%v", tr.demotes)
			}
		}},
		{source: "setdesc", args: `{"value":"deskripsi baru"}`, cost: 0, check: func(t *testing.T, tr *matrixGroupTransport, _ *matrixGroupLister, _ *App) {
			if len(tr.descs) != 1 || tr.descs[0] != "deskripsi baru" {
				t.Fatalf("descs=%v", tr.descs)
			}
		}},
		{source: "setname", args: `{"value":"Nama Baru"}`, cost: 0, check: func(t *testing.T, tr *matrixGroupTransport, _ *matrixGroupLister, _ *App) {
			if len(tr.names) != 1 || tr.names[0] != "Nama Baru" {
				t.Fatalf("names=%v", tr.names)
			}
		}},
		{source: "hidetag", args: `{"msg":"hai semua"}`, cost: 1, effects: func(f matrixGroupActions) int { return len(f.l.texts) }, check: func(t *testing.T, _ *matrixGroupTransport, l *matrixGroupLister, _ *App) {
			if len(l.texts) != 1 || l.texts[0] != "hai semua" {
				t.Fatalf("hidetag texts=%v", l.texts)
			}
			if len(l.sent) != 1 || len(l.sent[0]) != 2 {
				t.Fatalf("hidetag mentions=%v", l.sent)
			}
		}},
		{source: "add", args: `{"target":"6283333333333"}`, mention: true, cost: 0, check: func(t *testing.T, tr *matrixGroupTransport, _ *matrixGroupLister, _ *App) {
			if len(tr.adds) != 1 || tr.adds[0] != matrixTarget {
				t.Fatalf("adds=%v", tr.adds)
			}
		}},
		{source: "toggle", args: `{"feature":"welcome","enabled":true}`, cost: 1, effects: func(f matrixGroupActions) int {
			feat, err := f.a.Store.GetGroupFeatures(context.Background(), matrixChat)
			if err == nil && feat.Welcome {
				return 1
			}
			return 0
		}, check: func(t *testing.T, _ *matrixGroupTransport, _ *matrixGroupLister, a *App) {
			f, err := a.Store.GetGroupFeatures(context.Background(), matrixChat)
			if err != nil || !f.Welcome {
				t.Fatalf("welcome feature=%+v err=%v", f, err)
			}
		}},
		{source: "resetlink", args: `{}`, cost: 0, check: func(t *testing.T, tr *matrixGroupTransport, _ *matrixGroupLister, _ *App) {
			if len(tr.invites) != 1 || !tr.invites[0] {
				t.Fatalf("invites=%v, want exactly one reset", tr.invites)
			}
		}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.source, func(t *testing.T) {
			f := matrixSetup(t)
			p := bridgeWireAction(t, f.a, bridgeActionCall(t, "action_"+tc.source, tc.args))
			bridgeDispatch(t, f.a, matrixEvent("matrix-"+tc.source+"-src", ".rhin "+tc.source, tc.mention))
			if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_"+tc.source) {
				t.Fatalf("%s action not offered", tc.source)
			}
			before := passiveLedger(t, f.a)
			if len(before) != 1 || before[0].Cost != 1 {
				t.Fatalf("outer AI lease=%+v, want one cost-1 offer", before)
			}
			if len(f.inter.sent) != 1 {
				t.Fatalf("offers=%d, want one interactive prompt", len(f.inter.sent))
			}
			if tc.check == nil {
				t.Fatal("matrix case has no checker")
			}
			effects := func() int {
				if tc.effects != nil {
					return tc.effects(f)
				}
				return f.tr.effects()
			}
			if got := effects(); got != 0 {
				t.Fatalf("%s mutated before click: %d", tc.source, got)
			}
			confirm, _ := confirmIDsFromMessage(t, f.inter.sent[0])
			if got := f.a.HandleInboundMessage(context.Background(), matrixEvent("matrix-"+tc.source+"-click", confirm, false)); got != dispatch.ResultOK {
				t.Fatalf("%s Ya click = %v", tc.source, got)
			}
			if got := effects(); got != 1 {
				t.Fatalf("%s effects=%d, want exactly one (replies=%v)", tc.source, got, f.reps.texts)
			}
			tc.check(t, f.tr, f.l, f.a)
			rows := passiveLedger(t, f.a)
			if tc.cost == 0 {
				if len(rows) != len(before) {
					t.Fatalf("%s zero-cost child added a lease: %+v", tc.source, rows)
				}
			} else if len(rows) != len(before)+1 || rows[len(rows)-1].Cost != int64(tc.cost) || rows[len(rows)-1].Status != "committed" {
				t.Fatalf("%s child lease=%+v, want one committed cost %d", tc.source, rows, tc.cost)
			}
			// No AI model re-entry and no second mutation on replay.
			if len(p.reqs) != 1 {
				t.Fatalf("%s click re-entered the model: reqs=%d", tc.source, len(p.reqs))
			}
			reps := len(f.reps.texts)
			_ = f.a.HandleInboundMessage(context.Background(), matrixEvent("matrix-"+tc.source+"-replay", confirm, false))
			if got := effects(); got != 1 {
				t.Fatalf("%s replay mutated again: %d", tc.source, got)
			}
			if len(f.reps.texts) != reps+1 {
				t.Fatalf("%s replay reply=%v", tc.source, f.reps.texts)
			}
		})
	}
}

// TestAIParityGroupActionMatrixSourceResolvers pins the normalized model source
// -> Go route/alias mapping that the matrix above exercises.
func TestAIParityGroupActionMatrixSourceResolvers(t *testing.T) {
	cases := []struct {
		source  string
		args    string
		command string
		raw     string
		argsN   []string
		target  string
	}{
		{"opengroup", `{}`, "group", "open", []string{"open"}, ""},
		{"closegroup", `{}`, "group", "close", []string{"close"}, ""},
		{"grouplink", `{}`, "group", "linkgc", []string{"linkgc"}, ""},
		{"resetlink", `{}`, "group", "resetlink", []string{"resetlink"}, ""},
		{"kick", `{"target":"6283333333333","confirm":false}`, "kick", "", nil, "6283333333333"},
		{"promote", `{"target":"6283333333333"}`, "promote", "", nil, "6283333333333"},
		{"demote", `{"target":"6283333333333"}`, "demote", "", nil, "6283333333333"},
		{"add", `{"target":"6283333333333"}`, "add", "", nil, "6283333333333"},
		{"setdesc", `{"value":"deskripsi baru"}`, "setdesc", "deskripsi baru", []string{"deskripsi", "baru"}, ""},
		{"setname", `{"value":"Nama Baru"}`, "setname", "Nama Baru", []string{"Nama", "Baru"}, ""},
		{"hidetag", `{"msg":"hai semua"}`, "hidetag", "hai semua", []string{"hai", "semua"}, ""},
		{"toggle", `{"feature":"welcome","enabled":true}`, "on", "welcome", []string{"welcome"}, ""},
		{"toggle", `{"feature":"welcome","enabled":false}`, "off", "welcome", []string{"welcome"}, ""},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.source+"/"+tc.command, func(t *testing.T) {
			req, err := actionBySource(t, tc.source).Build(json.RawMessage(tc.args))
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			if req.Command != tc.command || req.RawArgs != tc.raw || req.Target != tc.target || !slices.Equal(req.Args, tc.argsN) {
				t.Fatalf("Build=%+v, want command=%q raw=%q args=%v target=%q",
					req, tc.command, tc.raw, tc.argsN, tc.target)
			}
		})
	}
}

// TestAIParityGroupActionMatrixReadOnly: grouplink is not a mutation and runs
// without a confirmation, delivering the link once at cost 0.
func TestAIParityGroupActionMatrixReadOnly(t *testing.T) {
	f := matrixSetup(t)
	p := bridgeWireAction(t, f.a, bridgeActionCall(t, "action_grouplink", `{}`))
	bridgeDispatch(t, f.a, groupEvent("matrix-grouplink-src", matrixChat, matrixSender, ".rhin link grup"))
	if len(p.reqs) != 1 || !offeredTool(p.reqs[0], "action_grouplink") {
		t.Fatal("grouplink not offered")
	}
	if len(f.inter.sent) != 1 {
		t.Fatalf("read-only grouplink sent %d messages, want one CTA", len(f.inter.sent))
	}
	if len(f.tr.invites) != 1 || f.tr.invites[0] {
		t.Fatalf("invites=%v, want one non-reset read", f.tr.invites)
	}
	buttons := f.inter.sent[0].GetInteractiveMessage().GetNativeFlowMessage().GetButtons()
	if len(buttons) != 1 || buttons[0].GetName() != "cta_url" || !strings.Contains(buttons[0].GetButtonParamsJSON(), "https://chat.whatsapp.com/matrix") || len(f.reps.texts) != 0 {
		t.Fatal("read-only invitation must be a URL action, not a confirmation or raw link")
	}
	if rows := passiveLedger(t, f.a); len(rows) != 1 || rows[0].Cost != 1 {
		t.Fatalf("grouplink ledger=%+v, want outer cost1 only", rows)
	}
}

// TestAIParityGroupActionMatrixNoGroupMismatch: live metadata that no longer
// describes this chat, and a target present only under a different namespace
// (LID digits vs PN digits), fail closed. Clicker/chat scope is proven once.
func TestAIParityGroupActionMatrixNoGroupMismatch(t *testing.T) {
	const lid = "123456789012345@lid"

	t.Run("metadata names another group", func(t *testing.T) {
		f := matrixSetup(t)
		_ = bridgeWireAction(t, f.a, bridgeActionCall(t, "action_kick", `{"target":"6283333333333"}`))
		bridgeDispatch(t, f.a, matrixEvent("matrix-mismatch-src", ".rhin kick dia", true))
		if len(f.inter.sent) != 1 {
			t.Fatalf("offers=%d, want one", len(f.inter.sent))
		}
		f.l.info = commands.GroupDetail{JID: "120363021212121277@g.us"}
		confirm, _ := confirmIDsFromMessage(t, f.inter.sent[0])
		if got := f.a.HandleInboundMessage(context.Background(), matrixEvent("matrix-mismatch-click", confirm, false)); got != dispatch.ResultOK {
			t.Fatalf("mismatched click = %v", got)
		}
		if f.tr.effects() != 0 {
			t.Fatal("mismatched group metadata still mutated")
		}
		if !strings.Contains(strings.Join(f.reps.texts, " "), "info grupnya berubah") {
			t.Fatalf("mismatch hint=%v", f.reps.texts)
		}
	})

	t.Run("LID target never matches PN digits", func(t *testing.T) {
		f := matrixSetup(t)
		f.l.members = []string{lid}
		_ = bridgeWireAction(t, f.a, bridgeActionCall(t, "action_kick", `{"target":"123456789012345"}`))
		src := groupMentionEvent("matrix-lid-src", matrixChat, matrixSender, ".rhin kick dia",
			[]string{"123456789012345@s.whatsapp.net"})
		bridgeDispatch(t, f.a, src)
		if len(f.inter.sent) != 1 {
			t.Fatalf("offers=%d, want one", len(f.inter.sent))
		}
		confirm, _ := confirmIDsFromMessage(t, f.inter.sent[0])
		if got := f.a.HandleInboundMessage(context.Background(), matrixEvent("matrix-lid-click", confirm, false)); got != dispatch.ResultOK {
			t.Fatalf("LID click = %v", got)
		}
		if f.tr.effects() != 0 {
			t.Fatal("PN target matched a same-digit LID member")
		}
		if !strings.Contains(strings.Join(f.reps.texts, " "), "bukan anggota") {
			t.Fatalf("LID hint=%v", f.reps.texts)
		}
	})

	t.Run("batal blocks its sibling", func(t *testing.T) {
		f := matrixSetup(t)
		_ = bridgeWireAction(t, f.a, bridgeActionCall(t, "action_closegroup", `{}`))
		bridgeDispatch(t, f.a, groupEvent("matrix-batal-src", matrixChat, matrixSender, ".rhin tutup grup"))
		confirm, cancel := confirmIDsFromMessage(t, f.inter.sent[0])
		if got := f.a.HandleInboundMessage(context.Background(), matrixEvent("matrix-batal-cancel", cancel, false)); got != dispatch.ResultOK {
			t.Fatalf("Batal click = %v", got)
		}
		if got := f.a.HandleInboundMessage(context.Background(), matrixEvent("matrix-batal-sibling", confirm, false)); got != dispatch.ResultOK {
			t.Fatalf("sibling click = %v", got)
		}
		if f.tr.effects() != 0 {
			t.Fatal("Batal path executed the mutation")
		}
	})

	t.Run("foreign clicker", func(t *testing.T) {
		f := matrixSetup(t)
		_ = bridgeWireAction(t, f.a, bridgeActionCall(t, "action_closegroup", `{}`))
		bridgeDispatch(t, f.a, groupEvent("matrix-foreign-src", matrixChat, matrixSender, ".rhin tutup grup"))
		confirm, _ := confirmIDsFromMessage(t, f.inter.sent[0])
		evt := groupEvent("matrix-foreign-click", matrixChat, "6289999999999@s.whatsapp.net", confirm)
		_ = f.a.HandleInboundMessage(context.Background(), evt)
		if f.tr.effects() != 0 {
			t.Fatal("foreign clicker executed the mutation")
		}
	})

	t.Run("cross chat", func(t *testing.T) {
		f := matrixSetup(t)
		_ = bridgeWireAction(t, f.a, bridgeActionCall(t, "action_closegroup", `{}`))
		bridgeDispatch(t, f.a, groupEvent("matrix-cross-src", matrixChat, matrixSender, ".rhin tutup grup"))
		confirm, _ := confirmIDsFromMessage(t, f.inter.sent[0])
		evt := groupEvent("matrix-cross-click", "120363021212121277@g.us", matrixSender, confirm)
		_ = f.a.HandleInboundMessage(context.Background(), evt)
		if f.tr.effects() != 0 {
			t.Fatal("cross-chat token executed the mutation")
		}
	})
}

// TestAIParityGroupNoWorkUnconfigured proves a nil group transport is a
// UsageError no-work through the real AI confirm bridge: one hint, no mutation,
// no dispatcher success counter for the child, and no counterfeit "delivered".
func TestAIParityGroupNoWorkUnconfigured(t *testing.T) {
	f := matrixSetup(t)
	_ = bridgeWireAction(t, f.a, bridgeActionCall(t, "action_closegroup", `{}`))
	bridgeDispatch(t, f.a, groupEvent("matrix-nowrap-src", matrixChat, matrixSender, ".rhin tutup grup"))
	if len(f.inter.sent) != 1 {
		t.Fatalf("offers=%d, want one", len(f.inter.sent))
	}
	// The offer needs live metadata; the click must fail closed without a
	// transport rather than report a delivered mutation.
	f.a.pending.cmdDeps.GroupsTransport = nil
	f.a.pending.cmdDeps.GroupLister = nil
	afterOffer := passiveCommandCount(t, f.a, matrixSender)
	confirm, _ := confirmIDsFromMessage(t, f.inter.sent[0])
	if got := f.a.HandleInboundMessage(context.Background(), matrixEvent("matrix-nowrap-click", confirm, false)); got != dispatch.ResultOK {
		t.Fatalf("unconfigured click = %v", got)
	}
	hints := 0
	for _, text := range f.reps.texts {
		if strings.Contains(text, "belum nyala") {
			hints++
		}
	}
	if hints != 1 {
		t.Fatalf("no-work hints=%d replies=%v, want exactly one", hints, f.reps.texts)
	}
	if got := passiveCommandCount(t, f.a, matrixSender); got != afterOffer {
		t.Fatalf("no-work click counted a command: %d -> %d", afterOffer, got)
	}
}

// TestAIParityGroupNoWorkUnknownSub proves an unknown `.group` sub-command is a
// shared UsageError: one usage bubble, zero mutation, no success counter.
func TestAIParityGroupNoWorkUnknownSub(t *testing.T) {
	f := matrixSetup(t)
	if _, err := f.a.Store.GetOrCreateProfile(context.Background(), matrixSender, "tester"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	before := passiveCommandCount(t, f.a, matrixSender)
	evt := groupEvent("matrix-badsub-src", matrixChat, matrixSender, ".group apaaja")
	if got := f.a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultOK {
		t.Fatalf("unknown sub = %v", got)
	}
	if got := f.tr.effects(); got != 0 {
		t.Fatalf("unknown sub mutated: %d", got)
	}
	if len(f.reps.texts) != 1 || !strings.Contains(f.reps.texts[0], "resetlink") {
		t.Fatalf("unknown sub replies=%v, want one usage bubble", f.reps.texts)
	}
	if got := passiveCommandCount(t, f.a, matrixSender); got != before {
		t.Fatalf("unknown sub counted a command: %d -> %d", before, got)
	}
	if got := f.a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultDuplicate {
		t.Fatalf("unknown sub redelivery=%v, want Duplicate (terminal)", got)
	}
}

// TestAIParityGroupActionMatrixReplyFailure: the transport records the real
// mutation before the success reply. A failed reply must not make the frame
// replayable; the same source redelivery cannot mutate again.
func TestAIParityGroupActionMatrixReplyFailure(t *testing.T) {
	f := matrixSetup(t)
	f.a.pending.dispatcher.Reply = matrixFailReply{}
	evt := groupEvent("matrix-replyfail-src", matrixChat, matrixSender, ".group close")
	if got := f.a.HandleInboundMessage(context.Background(), evt); got == dispatch.ResultOK {
		t.Fatalf("failed reply reported OK")
	}
	if len(f.tr.opens) != 1 {
		t.Fatalf("opens=%v, want one real close", f.tr.opens)
	}
	if got := f.a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultDuplicate {
		t.Fatalf("redelivery=%v, want Duplicate (no replay)", got)
	}
	if len(f.tr.opens) != 1 {
		t.Fatalf("redelivery repeated the close: %v", f.tr.opens)
	}
}
