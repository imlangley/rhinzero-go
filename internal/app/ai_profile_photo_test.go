package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

type photoBridgeLister struct {
	commands.GroupLister
	data []byte
	mime string
	ok   bool
	err  error
	got  string
}

func (l *photoBridgeLister) ProfilePhoto(_ context.Context, jid string) ([]byte, string, bool, error) {
	l.got = jid
	return l.data, l.mime, l.ok, l.err
}

func (l *photoBridgeLister) InviteInfo(context.Context, string) (commands.GroupInviteDetail, error) {
	return commands.GroupInviteDetail{}, nil
}

type photoPlainLister struct{ commands.GroupLister }

func TestAIProfilePhotoBackendReusesNativeTransport(t *testing.T) {
	pic := passivePNG(t)
	l := &photoBridgeLister{data: pic, mime: "image/png", ok: true}
	a := &App{}
	data, mime, ok, err := a.aiProfilePhotoBackend(context.Background(),
		&commands.Deps{GroupLister: l}, "62812@s.whatsapp.net")
	if err != nil || !ok || string(data) != string(pic) || mime != "image/png" {
		t.Fatalf("backend = %q %q %v %v", data, mime, ok, err)
	}
	if l.got != "62812@s.whatsapp.net" {
		t.Fatalf("transport target = %q", l.got)
	}
}

func TestAIProfilePhotoBackendNoPhotoUntouched(t *testing.T) {
	l := &photoBridgeLister{ok: false}
	a := &App{}
	data, mime, ok, err := a.aiProfilePhotoBackend(context.Background(),
		&commands.Deps{GroupLister: l}, "62812@s.whatsapp.net")
	if err != nil || ok || len(data) != 0 || mime != "" {
		t.Fatalf("no-photo backend = %q %q %v %v, want untouched empty", data, mime, ok, err)
	}
}

// TestAIProfilePhotoBackendPassesUnreadableBytesThrough proves the decode gate
// guards the CHARGE only: malformed bytes are returned untouched so the tool's
// own validation reports "not readable", and nothing is charged.
func TestAIProfilePhotoBackendPassesUnreadableBytesThrough(t *testing.T) {
	l := &photoBridgeLister{data: []byte("jpeg-bytes"), mime: "image/jpeg", ok: true}
	a := &App{}
	data, mime, ok, err := a.aiProfilePhotoBackend(context.Background(),
		&commands.Deps{GroupLister: l}, "62812@s.whatsapp.net")
	if err != nil || !ok || string(data) != "jpeg-bytes" || mime != "image/jpeg" {
		t.Fatalf("unreadable backend = %q %q %v %v", data, mime, ok, err)
	}
}

func TestAIProfilePhotoBackendFailsClosed(t *testing.T) {
	a := &App{}
	ctx := context.Background()
	if _, _, _, err := a.aiProfilePhotoBackend(ctx, nil, "62812@s.whatsapp.net"); err == nil {
		t.Fatal("nil deps must fail closed")
	}
	if _, _, _, err := a.aiProfilePhotoBackend(ctx, &commands.Deps{}, "62812@s.whatsapp.net"); err == nil {
		t.Fatal("missing lister must fail closed")
	}
	if _, _, _, err := a.aiProfilePhotoBackend(ctx,
		&commands.Deps{GroupLister: photoPlainLister{}}, "62812@s.whatsapp.net"); err == nil {
		t.Fatal("lister without the native transport must fail closed")
	}
}

func TestAIProfilePhotoBackendKeepsTransportCause(t *testing.T) {
	boom := errors.New("synthetic photo transport down")
	l := &photoBridgeLister{err: boom}
	a := &App{}
	if _, _, _, err := a.aiProfilePhotoBackend(context.Background(),
		&commands.Deps{GroupLister: l}, "62812@s.whatsapp.net"); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the transport cause", err)
	}
}

// profilePhotoRuntimeLister is the trusted runtime seam for one group turn: the
// roster carries a verified PN/LID pair, and the native transport returns the
// avatar. It implements GroupMemberDirectory + GroupNativeTransport so the real
// runtime wiring is exercised (no direct backend call).
type profilePhotoRuntimeLister struct {
	commands.GroupLister
	info  commands.GroupDetail
	names []commands.GroupMemberName
	photo []byte
	mime  string
	ok    bool
	got   string
}

func (l *profilePhotoRuntimeLister) GroupInfo(context.Context, string, string) (commands.GroupDetail, error) {
	return l.info, nil
}

func (l *profilePhotoRuntimeLister) GroupMembers(context.Context, string) ([]string, error) {
	out := make([]string, 0, len(l.names))
	for _, n := range l.names {
		out = append(out, n.JID)
	}
	return out, nil
}

func (l *profilePhotoRuntimeLister) GroupMemberNames(context.Context, string) ([]commands.GroupMemberName, error) {
	return l.names, nil
}

func (l *profilePhotoRuntimeLister) ProfilePhoto(_ context.Context, jid string) ([]byte, string, bool, error) {
	l.got = jid
	mime := l.mime
	if mime == "" {
		mime = "image/png"
	}
	return l.photo, mime, l.ok, nil
}

func (l *profilePhotoRuntimeLister) InviteInfo(context.Context, string) (commands.GroupInviteDetail, error) {
	return commands.GroupInviteDetail{}, nil
}

func scriptedRequests(p *scriptedToolProvider) []ai.ChatRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]ai.ChatRequest(nil), p.reqs...)
}

func profilePhotoImages(req ai.ChatRequest) [][]byte {
	var out [][]byte
	for _, m := range req.Messages {
		if m.Role != ai.RoleUser {
			continue
		}
		for _, part := range m.ImageInputs {
			out = append(out, part.Data)
		}
	}
	return out
}

func profilePhotoGroupEvent(chat, sender, text string, mentions []string) *events.Message {
	chatJID, _ := types.ParseJID(chat)
	senderJID, _ := types.ParseJID(sender)
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chatJID, Sender: senderJID, IsGroup: true},
			ID:            "pp-runtime-1", PushName: "Requester", Timestamp: time.Unix(1700000000, 0),
		},
		Message: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String(text),
			ContextInfo: &waE2E.ContextInfo{MentionedJID: mentions},
		}},
	}
}

// TestAIProfilePhotoRuntimeGroupTurn drives the REAL runtime path end to end:
// an inbound group frame with an explicit mention, the model's get_profile_photo
// call, the native fake transport, the actual avatar bytes reaching the next
// provider round and synthesis, one outgoing reply, and the approved passive
// vision total (5) charged exactly once on the ORIGINAL reservation.
func TestAIProfilePhotoRuntimeGroupTurn(t *testing.T) {
	a, replies := e2eApp(t)
	ctx := context.Background()
	const chat = "120363000000000881@g.us"
	const sender = "6281111111111@s.whatsapp.net"
	const target = "6282222222222@s.whatsapp.net"
	const targetLID = "99000000000022@lid"
	pic := passivePNG(t)
	lister := &profilePhotoRuntimeLister{
		info: commands.GroupDetail{JID: chat, Subject: "PP", Size: 3},
		names: []commands.GroupMemberName{
			{JID: sender, Name: "Requester"},
			{JID: target, AltJID: targetLID, Name: "Target"},
		},
		photo: pic, ok: true,
	}
	a.pending.cmdDeps.GroupLister = lister
	cache, err := composer.NewPersonaCache("../../persona")
	if err != nil {
		t.Fatalf("persona cache: %v", err)
	}
	a.pending.cmdDeps.AI.Prompt.Cache = cache
	a.pending.cmdDeps.AI.Config.PELEnabled = true
	p := &scriptedToolProvider{
		tool: "get_profile_photo", args: `{"user_tag":"@6282222222222"}`,
		reply: "oke, foto profil lu keren",
	}
	a.pending.cmdDeps.AI.Provider = p
	if err := a.Store.SetGroupFeature(ctx, chat, func(f *store.GroupFeatures) {
		enabled := true
		f.AIInteractive = &enabled
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store.GetOrCreateProfile(ctx, sender, "tester"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := a.Store.AddCredits(ctx, sender, 100); err != nil {
		t.Fatalf("credits: %v", err)
	}

	evt := profilePhotoGroupEvent(chat, sender, "rhin @6282222222222 gw cantik ga", []string{targetLID})
	if got := a.HandleInboundMessage(ctx, evt); got != dispatch.ResultOK {
		t.Fatalf("inbound = %v, want ResultOK", got)
	}
	if len(replies.texts) != 1 || replies.texts[0] != p.reply {
		t.Fatalf("replies = %v, want one final answer", replies.texts)
	}
	if lister.got != target {
		t.Fatalf("native transport target = %q, want the roster primary", lister.got)
	}
	reqs := scriptedRequests(p)
	if len(reqs) != 3 {
		t.Fatalf("provider calls = %d, want planning, post-tool, synthesis", len(reqs))
	}
	for _, i := range []int{1, 2} {
		imgs := profilePhotoImages(reqs[i])
		if len(imgs) != 1 || string(imgs[0]) != string(pic) {
			t.Fatalf("request %d images = %d, want the exact avatar", i, len(imgs))
		}
	}
	rows := passiveLedger(t, a)
	if len(rows) != 1 || rows[0].Command != "rhin" || rows[0].Cost != 5 || rows[0].Status != "committed" {
		t.Fatalf("ledger = %+v, want one committed total-5 vision charge", rows)
	}
	prof, err := a.Store.GetProfile(ctx, sender)
	if err != nil {
		t.Fatalf("profile after turn: %v", err)
	}
	if prof.PeriodCreditUsed != 5 || prof.DailyCredits != 35 || prof.Credits != 100 {
		t.Fatalf("balances = used:%d daily:%d credits:%d, want 5/35/100 (one 5-credit daily charge)",
			prof.PeriodCreditUsed, prof.DailyCredits, prof.Credits)
	}
}

// ppFailProvider is the scripted tool provider that fails on/after a chosen
// provider round, to prove a failure AFTER the vision increase still refunds.
type ppFailProvider struct {
	*scriptedToolProvider
	failAt int
	err    error
}

func (p *ppFailProvider) Complete(_ context.Context, req ai.ChatRequest) (ai.ChatResponse, error) {
	p.mu.Lock()
	p.calls++
	call := p.calls
	p.reqs = append(p.reqs, req)
	p.mu.Unlock()
	if call >= p.failAt {
		return ai.ChatResponse{}, p.err
	}
	if call == 1 {
		return ai.ChatResponse{Model: "fake-tools", ToolCalls: []ai.ToolCall{{
			ID: "call-1", Name: p.tool, Arguments: json.RawMessage(p.args),
		}}}, nil
	}
	return ai.ChatResponse{Model: "fake-tools", Text: p.reply}, nil
}

// ppDMEvent builds a private passive (or explicit) frame from sender to their
// own DM so the profile-photo target is the sender.
func ppDMEvent(id, sender, text string, image bool) *events.Message {
	var msg *waE2E.Message
	if image {
		msg = passiveImage(text)
	} else {
		msg = &waE2E.Message{Conversation: proto.String(text)}
	}
	return passiveEvent(id, sender, sender, msg)
}

// newPPDM boots a headless DM app with auto-AI on, the scripted provider and
// the native photo lister, then seeds the sender profile/credits.
func newPPDM(t *testing.T, sender string, lister *profilePhotoRuntimeLister, provider ai.Provider, grant int64, drainDaily bool) (*App, *captureReply) {
	t.Helper()
	a, replies := e2eApp(t)
	if err := a.ConfigMgr.Update(func(fc *config.FileConfig) error {
		fc.Cfg.AIInteractive.Private = true
		return nil
	}); err != nil {
		t.Fatalf("auto-AI config: %v", err)
	}
	a.pending.cmdDeps.GroupLister = lister
	cache, err := composer.NewPersonaCache("../../persona")
	if err != nil {
		t.Fatalf("persona cache: %v", err)
	}
	a.pending.cmdDeps.AI.Prompt.Cache = cache
	a.pending.cmdDeps.AI.Config.PELEnabled = true
	a.pending.cmdDeps.AI.Provider = provider
	ctx := context.Background()
	if _, err := a.Store.GetOrCreateProfile(ctx, sender, "tester"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if drainDaily {
		if err := a.Store.SetDailyCredits(ctx, sender, 0, credits.WIBWindow(time.Now()).Key); err != nil {
			t.Fatalf("drain daily: %v", err)
		}
	}
	if grant > 0 {
		if err := a.Store.AddCredits(ctx, sender, grant); err != nil {
			t.Fatalf("credits: %v", err)
		}
	}
	return a, replies
}

// TestAIProfilePhotoRuntimeBillingMatrix pins the approved passive-vision rules
// on the REAL runtime path: only a decodable avatar raises a passive text turn
// to the total 5; empty/private/malformed stays 1; explicit .rhin stays 1;
// an already-image turn stays 5; owners write nothing; a denied increase keeps
// the original 1 and answers without vision; failures after the increase refund
// the raised 5; a duplicate never repeats.
func TestAIProfilePhotoRuntimeBillingMatrix(t *testing.T) {
	pic := passivePNG(t)
	invalid := []byte("jpeg-bytes")
	cases := []struct {
		name         string
		sender       string
		text         string
		image        bool
		photo        []byte
		photoOK      bool
		mime         string
		toolArgs     string
		grant        int64
		drainDaily   bool
		owner        bool
		failAt       int
		failSend     bool
		duplicate    bool
		wantResult   dispatch.Result
		wantRows     int
		wantCost     int64
		wantRefunded int64
		wantStatus   string
		wantCalls    int
		wantImages   int
		wantTool     string
		wantReply    bool
	}{
		{
			name: "empty private photo stays 1", text: "lihat foto gw", photoOK: false, toolArgs: "{}",
			grant: 100, wantResult: dispatch.ResultOK, wantRows: 1, wantCost: 1, wantStatus: "committed",
			wantCalls: 3, wantImages: 0, wantTool: "No profile photo", wantReply: true,
		},
		{
			name: "explicit rhin stays 1", text: ".rhin lihat foto gw", photo: pic, photoOK: true, toolArgs: "{}",
			grant: 100, wantResult: dispatch.ResultOK, wantRows: 1, wantCost: 1, wantStatus: "committed",
			wantCalls: 3, wantImages: 1, wantTool: "attached as an image", wantReply: true,
		},
		{
			name: "inbound image already 5", text: "lihat foto gw", image: true, photo: pic, photoOK: true, toolArgs: "{}",
			grant: 100, wantResult: dispatch.ResultOK, wantRows: 1, wantCost: 5, wantStatus: "committed",
			wantCalls: 3, wantImages: 1, wantTool: "attached as an image", wantReply: true,
		},
		{
			name: "owner writes no ledger", sender: passiveOwner, text: "lihat foto gw", photo: pic, photoOK: true,
			toolArgs: "{}", owner: true, wantResult: dispatch.ResultOK, wantRows: 0,
			wantCalls: 3, wantImages: 1, wantTool: "attached as an image", wantReply: true,
		},
		{
			name: "insufficient keeps base 1 without vision", text: "lihat foto gw", photo: pic, photoOK: true,
			toolArgs: "{}", grant: 1, drainDaily: true, wantResult: dispatch.ResultOK, wantRows: 1,
			wantCost: 1, wantStatus: "committed", wantCalls: 3, wantImages: 0,
			wantTool: "lookup failed", wantReply: true,
		},
		{
			name: "malformed photo stays 1", text: "lihat foto gw", photo: invalid, photoOK: true,
			mime: "image/jpeg", toolArgs: "{}", grant: 100, wantResult: dispatch.ResultOK, wantRows: 1,
			wantCost: 1, wantStatus: "committed", wantCalls: 3, wantImages: 0,
			wantTool: "could not be read", wantReply: true,
		},
		{
			name: "provider failure refunds the raised 5", text: "lihat foto gw", photo: pic, photoOK: true,
			toolArgs: "{}", grant: 100, failAt: 2, wantResult: dispatch.ResultFailed, wantRows: 1,
			wantCost: 5, wantRefunded: 5, wantStatus: "refunded", wantCalls: 2,
		},
		{
			name: "send failure refunds the raised 5", text: "lihat foto gw", photo: pic, photoOK: true,
			toolArgs: "{}", grant: 100, failSend: true, wantResult: dispatch.ResultFailed, wantRows: 1,
			wantCost: 5, wantRefunded: 5, wantStatus: "refunded", wantCalls: 3,
		},
		{
			name: "duplicate inbound does not repeat", text: "lihat foto gw", photo: pic, photoOK: true,
			toolArgs: "{}", grant: 100, duplicate: true, wantResult: dispatch.ResultOK, wantRows: 1,
			wantCost: 5, wantStatus: "committed", wantCalls: 3, wantImages: 1,
			wantTool: "attached as an image", wantReply: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sender := tc.sender
			if sender == "" {
				sender = passiveUser
			}
			lister := &profilePhotoRuntimeLister{photo: tc.photo, mime: tc.mime, ok: tc.photoOK}
			base := &scriptedToolProvider{tool: "get_profile_photo", args: tc.toolArgs, reply: "oke"}
			var provider ai.Provider = base
			if tc.failAt > 0 {
				provider = &ppFailProvider{scriptedToolProvider: base, failAt: tc.failAt, err: errors.New("provider down")}
			}
			a, replies := newPPDM(t, sender, lister, provider, tc.grant, tc.drainDaily)
			if tc.owner {
				a.Env.BotOwnerNumbers = []string{sender}
			}
			if tc.image {
				img := passivePNG(t)
				a.pending.cmdDeps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
					return img, "image/png", nil
				}
			}
			if tc.failSend {
				a.Dispatcher.Reply = &offlineFailReply{err: errors.New("send down")}
			}

			evt := ppDMEvent("pp-matrix-"+tc.name, sender, tc.text, tc.image)
			if got := a.HandleInboundMessage(context.Background(), evt); got != tc.wantResult {
				t.Fatalf("dispatch = %v, want %v", got, tc.wantResult)
			}
			if tc.duplicate {
				if got := a.HandleInboundMessage(context.Background(), evt); got != dispatch.ResultDuplicate {
					t.Fatalf("duplicate = %v, want ResultDuplicate", got)
				}
			}

			rows := passiveLedger(t, a)
			if len(rows) != tc.wantRows {
				t.Fatalf("ledger = %+v, want %d rows", rows, tc.wantRows)
			}
			if tc.wantRows == 1 {
				r := rows[0]
				if r.Command != "rhin" || r.Cost != tc.wantCost || r.Status != tc.wantStatus || r.Refunded != tc.wantRefunded {
					t.Fatalf("ledger row = %+v, want cost=%d status=%s refunded=%d",
						r, tc.wantCost, tc.wantStatus, tc.wantRefunded)
				}
			}
			if lister.got != sender {
				t.Fatalf("native transport target = %q, want %q", lister.got, sender)
			}
			reqs := scriptedRequests(base)
			if len(reqs) != tc.wantCalls {
				t.Fatalf("provider calls = %d, want %d", len(reqs), tc.wantCalls)
			}
			images := 0
			for _, req := range reqs {
				images += len(profilePhotoImages(req))
			}
			if images < tc.wantImages {
				t.Fatalf("provider images = %d, want at least %d", images, tc.wantImages)
			}
			if tc.wantTool != "" {
				found := false
				for _, text := range base.toolTexts() {
					if strings.Contains(text, tc.wantTool) {
						found = true
					}
				}
				if !found {
					t.Fatalf("tool texts = %v, want one containing %q", base.toolTexts(), tc.wantTool)
				}
			}
			if tc.wantReply && len(replies.texts) != 1 {
				t.Fatalf("replies = %v, want one delivered answer", replies.texts)
			}
		})
	}
}
