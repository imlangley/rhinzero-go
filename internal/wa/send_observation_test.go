// send_observation_test.go — offline tests for the transport observation hook
// and the bounded snapshot extractor. No socket, client, provider or FFmpeg is
// used: the send/upload seams and the pack uploader are injected fakes.
package wa

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow"
	waCommon "go.mau.fi/whatsmeow/proto/waCommon"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

func snapshotJSON(t *testing.T, snap *SendSnapshot) string {
	t.Helper()
	b, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	return string(b)
}

func nfButton(name, params string) *waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton {
	return &waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton{
		Name:             proto.String(name),
		ButtonParamsJSON: proto.String(params),
	}
}

// The observer must see the real post-hook message and the ACK id, exactly once.
func TestSendObservationPostHookMessageAndACK(t *testing.T) {
	s := &Sender{send: func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (SendResult, error) {
		return SendResult{ID: "ack-1"}, nil
	}}
	s.AddHook(func(types.JID, *waE2E.Message) *waE2E.Message {
		return &waE2E.Message{Conversation: proto.String("hooked")}
	})
	var got []SendObservation
	s.SetObserver(func(o SendObservation) { got = append(got, o) })

	res, err := s.SendProto(context.Background(), types.NewJID("123", types.DefaultUserServer),
		&waE2E.Message{Conversation: proto.String("original")}, nil)
	if err != nil || res.ID != "ack-1" {
		t.Fatalf("send = %q, %v", res.ID, err)
	}
	if len(got) != 1 {
		t.Fatalf("observations = %d, want 1", len(got))
	}
	o := got[0]
	if o.Phase != SendPhaseSend || o.Err != nil || o.Result.ID != "ack-1" {
		t.Fatalf("observation = %+v", o)
	}
	if o.Message.GetConversation() != "hooked" {
		t.Fatalf("observer saw %q, want post-hook payload", o.Message.GetConversation())
	}
	if snap := SnapshotMessage(o.Message); snap == nil || snap.Kind != "text" || snap.Text != "hooked" {
		t.Fatalf("snapshot = %+v", snap)
	}
}

// An ambiguous attempt keeps its cause and the observer sees the same classified
// error the caller gets; a pre-send sentinel stays retryable and observed too.
func TestSendObservationErrorIdentityUnchanged(t *testing.T) {
	cases := []struct {
		name      string
		err       error
		ambiguous bool
	}{
		{"ack timeout", whatsmeow.ErrMessageTimedOut, true},
		{"no session", whatsmeow.ErrNoSession, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &Sender{send: func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (SendResult, error) {
				return SendResult{}, tc.err
			}}
			var got []SendObservation
			s.SetObserver(func(o SendObservation) { got = append(got, o) })
			_, err := s.SendProto(context.Background(), types.NewJID("123", types.DefaultUserServer),
				&waE2E.Message{Conversation: proto.String("hi")}, nil)
			if !errors.Is(err, tc.err) {
				t.Fatalf("returned err = %v, want cause %v", err, tc.err)
			}
			if IsSendAmbiguous(err) != tc.ambiguous {
				t.Fatalf("ambiguous = %v, want %v", IsSendAmbiguous(err), tc.ambiguous)
			}
			if len(got) != 1 || got[0].Err == nil || !errors.Is(got[0].Err, tc.err) {
				t.Fatalf("observation err = %+v, want cause %v", got, tc.err)
			}
		})
	}
}

// A panicking observer must not change a successful result nor a returned error.
func TestSendObservationCallbackPanicDoesNotChangeResult(t *testing.T) {
	ok := &Sender{send: func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (SendResult, error) {
		return SendResult{ID: "ack-2"}, nil
	}}
	ok.SetObserver(func(SendObservation) { panic("observer boom") })
	res, err := ok.SendProto(context.Background(), types.NewJID("123", types.DefaultUserServer),
		&waE2E.Message{Conversation: proto.String("hi")}, nil)
	if err != nil || res.ID != "ack-2" {
		t.Fatalf("send changed by observer panic: %q, %v", res.ID, err)
	}

	cause := whatsmeow.ErrMessageTimedOut
	bad := &Sender{send: func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (SendResult, error) {
		return SendResult{}, cause
	}}
	bad.SetObserver(func(SendObservation) { panic("observer boom") })
	_, err = bad.SendProto(context.Background(), types.NewJID("123", types.DefaultUserServer),
		&waE2E.Message{Conversation: proto.String("hi")}, nil)
	if !errors.Is(err, cause) || !IsSendAmbiguous(err) {
		t.Fatalf("error changed by observer panic: %v", err)
	}
}

// Without an observer the send path is unchanged.
func TestSendObservationNoObserverUnchanged(t *testing.T) {
	s := &Sender{send: func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (SendResult, error) {
		return SendResult{ID: "plain"}, nil
	}}
	res, err := s.SendProto(context.Background(), types.NewJID("123", types.DefaultUserServer),
		&waE2E.Message{Conversation: proto.String("hi")}, nil)
	if err != nil || res.ID != "plain" {
		t.Fatalf("send = %q, %v", res.ID, err)
	}
}

// A transport panic is observed as an unknown failure (never "delivered") and
// the original panic still propagates to the caller.
func TestSendObservationSendPanicObservedAsUnknown(t *testing.T) {
	s := &Sender{send: func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (SendResult, error) {
		panic("transport boom")
	}}
	var got []SendObservation
	s.SetObserver(func(o SendObservation) { got = append(got, o) })
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("send panic must propagate")
			}
		}()
		_, _ = s.SendProto(context.Background(), types.NewJID("123", types.DefaultUserServer),
			&waE2E.Message{Conversation: proto.String("hi")}, nil)
	}()
	if len(got) != 1 || got[0].Err == nil || !got[0].Unknown || got[0].Result.ID != "" {
		t.Fatalf("panic observation = %+v, want an unknown failure", got)
	}
}

// Nil input and a hook that drops the message are observed once, as failures
// with no message, and keep their original errors.
func TestSendObservationNilAndDroppedMessage(t *testing.T) {
	s := &Sender{send: func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (SendResult, error) {
		return SendResult{ID: "unused"}, nil
	}}
	var got []SendObservation
	s.SetObserver(func(o SendObservation) { got = append(got, o) })

	if _, err := s.SendProto(context.Background(), types.NewJID("123", types.DefaultUserServer), nil, nil); err == nil {
		t.Fatal("nil message must error")
	}
	if len(got) != 1 || got[0].Err == nil || got[0].Message != nil {
		t.Fatalf("nil-message observation = %+v", got)
	}

	s.AddHook(func(types.JID, *waE2E.Message) *waE2E.Message { return nil })
	got = nil
	if _, err := s.SendProto(context.Background(), types.NewJID("123", types.DefaultUserServer),
		&waE2E.Message{Conversation: proto.String("hi")}, nil); err == nil {
		t.Fatal("dropped message must error")
	}
	if len(got) != 1 || got[0].Err == nil || got[0].Message != nil {
		t.Fatalf("dropped-message observation = %+v", got)
	}
}

// A media prepare failure is one prepare observation (with destination and
// bounded metadata), never a duplicate success/send callback.
func TestSendObservationPrepareFailureNotDuplicated(t *testing.T) {
	boom := errors.New("upload failed")
	up := &fakeUpload{err: boom}
	s := &Sender{upload: up.fn}
	var got []SendObservation
	s.SetObserver(func(o SendObservation) { got = append(got, o) })

	to := types.NewJID("123", types.DefaultUserServer)
	_, err := s.SendMedia(context.Background(), to, MediaSpec{
		Kind: MediaKindImage, Data: pngFixture(t), Caption: "cap",
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want upload cause", err)
	}
	if len(got) != 1 {
		t.Fatalf("observations = %d, want exactly 1 prepare", len(got))
	}
	o := got[0]
	if o.Phase != SendPhasePrepare || o.To != to {
		t.Fatalf("observation = %+v, want prepare to %s", o, to)
	}
	if o.Media == nil || o.Media.Kind != MediaKindImage || o.Media.Size == 0 || o.Media.Caption != "cap" {
		t.Fatalf("media meta = %+v", o.Media)
	}

	// A validation failure is also one prepare observation, with no upload.
	got = nil
	if _, err := s.SendMedia(context.Background(), to, MediaSpec{Kind: MediaKindImage, Data: []byte("not-an-image")}); err == nil {
		t.Fatal("invalid image must fail validation")
	}
	if len(got) != 1 || got[0].Phase != SendPhasePrepare || up.calls != 1 {
		t.Fatalf("validation observation = %+v, uploads = %d", got, up.calls)
	}

	// An oversized caption is bounded and the truncation is reported, not
	// silently dropped.
	got = nil
	huge := strings.Repeat("c", MaxSnapshotTextBytes+16)
	_, _ = s.SendMedia(context.Background(), to, MediaSpec{Kind: MediaKindImage, Data: pngFixture(t), Caption: huge})
	if len(got) != 1 || got[0].Media == nil || !got[0].Media.Truncated || len(got[0].Media.Caption) != MaxSnapshotTextBytes {
		t.Fatalf("caption truncation = %+v", got)
	}
}

// A sticker-pack upload failure is one prepare observation carrying bundle
// metadata; a successful pack send is observed once by SendProto, not twice.
func TestObservedStickerPackPrepareAndSend(t *testing.T) {
	bundle, _, _ := stickerPackTestBundle(t)
	defer bundle.Remove()
	to := types.NewJID("123", types.DefaultUserServer)

	// Failure before handoff.
	boom := errors.New("raw upload failed")
	failSender := &Sender{send: func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (SendResult, error) {
		t.Fatal("send must not run after a pre-send failure")
		return SendResult{}, nil
	}}
	var failGot []SendObservation
	failSender.SetObserver(func(o SendObservation) { failGot = append(failGot, o) })
	sp := &StickerPackSender{sender: failSender, uploader: &fakeStickerPackUploader{rawErr: boom}, observe: failSender.observeSend}
	if _, err := sp.Send(context.Background(), to, bundle); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want upload cause", err)
	}
	if len(failGot) != 1 {
		t.Fatalf("failure observations = %d, want 1", len(failGot))
	}
	if failGot[0].Phase != SendPhasePrepare || failGot[0].Pack == nil ||
		failGot[0].Pack.Count != len(bundle.Stickers) || failGot[0].Pack.FileSize == 0 {
		t.Fatalf("pack failure observation = %+v", failGot[0])
	}

	// Success: exactly one send observation, no prepare duplicate.
	okSender := &Sender{send: func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (SendResult, error) {
		return SendResult{ID: "pack-ack"}, nil
	}}
	var okGot []SendObservation
	okSender.SetObserver(func(o SendObservation) { okGot = append(okGot, o) })
	sp = &StickerPackSender{sender: okSender, uploader: &fakeStickerPackUploader{}, observe: okSender.observeSend}
	res, err := sp.Send(context.Background(), to, bundle)
	if err != nil || res.ID != "pack-ack" {
		t.Fatalf("pack send = %q, %v", res.ID, err)
	}
	if len(okGot) != 1 || okGot[0].Phase != SendPhaseSend || okGot[0].Result.ID != "pack-ack" {
		t.Fatalf("pack success observations = %+v", okGot)
	}
	if snap := SnapshotMessage(okGot[0].Message); snap == nil || snap.Kind != "sticker_pack" || snap.Count != len(bundle.Stickers) {
		t.Fatalf("pack snapshot = %+v", snap)
	}
}

// Text/caption and quote extraction, including the fabricated-empty quote case.
func TestSendObservationSnapshotTextAndQuote(t *testing.T) {
	ci := &waE2E.ContextInfo{
		StanzaID:      proto.String("q-1"),
		Participant:   proto.String("62811@s.whatsapp.net"),
		QuotedMessage: &waE2E.Message{Conversation: proto.String("quoted text")},
	}
	msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String("hello world"),
		ContextInfo: ci,
	}}
	snap := SnapshotMessage(msg)
	if snap.Kind != "text" || snap.Text != "hello world" {
		t.Fatalf("snapshot = %+v", snap)
	}
	if snap.Quote == nil || snap.Quote.ID != "q-1" || snap.Quote.Text != "quoted text" || snap.Quote.Unverified {
		t.Fatalf("quote = %+v", snap.Quote)
	}
	// The raw quoted sender must never be copied into the snapshot.
	if js := snapshotJSON(t, snap); strings.Contains(js, "62811") {
		t.Fatalf("snapshot leaked raw sender: %s", js)
	}

	// replyContextInfo fabricates an empty conversation when the real leaf is
	// unknown: annotate it instead of showing it as real quote text.
	fake := SnapshotMessage(&waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String("reply"),
		ContextInfo: &waE2E.ContextInfo{StanzaID: proto.String("q-2"), QuotedMessage: &waE2E.Message{Conversation: proto.String("")}},
	}})
	if fake.Quote == nil || !fake.Quote.Unverified || fake.Quote.Text != "" {
		t.Fatalf("fake quote = %+v", fake.Quote)
	}
}

// Media extraction keeps caption/mime/size but never URL, direct path, media
// key, thumbnail bytes or the raw quote participant.
func TestSendObservationSnapshotMediaNoSecrets(t *testing.T) {
	ci := &waE2E.ContextInfo{
		StanzaID:      proto.String("q-3"),
		Participant:   proto.String("62811@s.whatsapp.net"),
		QuotedMessage: &waE2E.Message{Conversation: proto.String("orig")},
	}
	msg := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Caption:       proto.String("cap"),
		Mimetype:      proto.String("image/png"),
		FileLength:    proto.Uint64(123),
		URL:           proto.String("https://secret.example/xyz"),
		DirectPath:    proto.String("/secret-direct-path"),
		MediaKey:      []byte("SECRETMEDIAKEY-0123456789"),
		JPEGThumbnail: []byte("THUMBNAIL-BYTES"),
		ContextInfo:   ci,
	}}
	snap := SnapshotMessage(msg)
	if snap.Kind != "image" || snap.Caption != "cap" || snap.MimeType != "image/png" || snap.FileSize != 123 {
		t.Fatalf("snapshot = %+v", snap)
	}
	if snap.Quote == nil || snap.Quote.ID != "q-3" || snap.Quote.Text != "orig" {
		t.Fatalf("quote = %+v", snap.Quote)
	}
	js := snapshotJSON(t, snap)
	for _, secret := range []string{"secret.example", "secret-direct-path", "SECRETMEDIAKEY", "THUMBNAIL-BYTES", "62811"} {
		if strings.Contains(js, secret) {
			t.Fatalf("snapshot leaked %q: %s", secret, js)
		}
	}
}

// Native-flow, list and carousel payloads expose bounded button ids/labels but
// never URLs, flow tokens or other opaque params; an unknown shape is flagged.
func TestSendObservationSnapshotInteractive(t *testing.T) {
	nfMsg := &waE2E.InteractiveMessage{
		Header: &waE2E.InteractiveMessage_Header{Title: proto.String("Head")},
		Body:   &waE2E.InteractiveMessage_Body{Text: proto.String("Body")},
		Footer: &waE2E.InteractiveMessage_Footer{Text: proto.String("Foot")},
	}
	nfMsg.InteractiveMessage = &waE2E.InteractiveMessage_NativeFlowMessage_{
		NativeFlowMessage: &waE2E.InteractiveMessage_NativeFlowMessage{
			Buttons: []*waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton{
				nfButton("quick_reply", `{"display_text":"Menu","id":"menu:open"}`),
				nfButton("single_select", `{"title":"Pick","sections":[{"title":"S","rows":[{"id":"menu:next","title":"Next"}]}]}`),
				nfButton("cta_url", `{"display_text":"Open","url":"https://OPENURL-BEARER.example"}`),
				nfButton("flow", `{"flow_token":"FLOW-TOKEN-SECRET","flow_id":"f1"}`),
			},
		},
	}
	snap := SnapshotMessage(&waE2E.Message{InteractiveMessage: nfMsg})
	if snap.Kind != "interactive" || snap.Interactive == nil {
		t.Fatalf("snapshot = %+v", snap)
	}
	if snap.Interactive.Header != "Head" || snap.Interactive.Body != "Body" || snap.Interactive.Footer != "Foot" {
		t.Fatalf("interactive = %+v", snap.Interactive)
	}
	got := map[string]string{}
	for _, b := range snap.Interactive.Buttons {
		got[b.ID] = b.Label
	}
	for _, id := range []string{"menu:open", "menu:next"} {
		if _, ok := got[id]; !ok {
			t.Fatalf("missing button id %q in %+v", id, snap.Interactive.Buttons)
		}
	}
	if !snap.ContentOmitted {
		t.Fatal("opaque flow button must set ContentOmitted")
	}
	js := snapshotJSON(t, snap)
	for _, secret := range []string{"OPENURL-BEARER", "FLOW-TOKEN-SECRET"} {
		if strings.Contains(js, secret) {
			t.Fatalf("snapshot leaked %q: %s", secret, js)
		}
	}

	// ListMessage rows become bounded buttons.
	list := &waE2E.Message{ListMessage: &waE2E.ListMessage{
		Title:       proto.String("Menu"),
		Description: proto.String("Pick one"),
		ButtonText:  proto.String("Open"),
		Sections: []*waE2E.ListMessage_Section{{
			Title: proto.String("S"),
			Rows:  []*waE2E.ListMessage_Row{{RowID: proto.String("row:1"), Title: proto.String("One")}},
		}},
	}}
	ls := SnapshotMessage(list)
	if ls.Kind != "list" || ls.Interactive == nil || len(ls.Interactive.Buttons) != 1 ||
		ls.Interactive.Buttons[0].ID != "row:1" || ls.Interactive.Buttons[0].Label != "One" {
		t.Fatalf("list snapshot = %+v", ls)
	}

	// Carousel cards flatten to bounded buttons.
	card := &waE2E.InteractiveMessage{}
	card.InteractiveMessage = &waE2E.InteractiveMessage_NativeFlowMessage_{
		NativeFlowMessage: &waE2E.InteractiveMessage_NativeFlowMessage{
			Buttons: []*waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton{
				nfButton("quick_reply", `{"display_text":"Card","id":"card:1"}`),
			},
		},
	}
	carMsg := &waE2E.InteractiveMessage{}
	carMsg.InteractiveMessage = &waE2E.InteractiveMessage_CarouselMessage_{
		CarouselMessage: &waE2E.InteractiveMessage_CarouselMessage{
			Cards: []*waE2E.InteractiveMessage{card},
		},
	}
	cs := SnapshotMessage(&waE2E.Message{InteractiveMessage: carMsg})
	if cs.Kind != "carousel" || cs.Interactive == nil || len(cs.Interactive.Buttons) != 1 || cs.Interactive.Buttons[0].ID != "card:1" {
		t.Fatalf("carousel snapshot = %+v", cs)
	}
}

// Fan-out is capped; a view-once frame suppresses all content (including its
// quote) while an ephemeral wrapper unwraps safely.
func TestSendObservationSnapshotCapsAndViewOnce(t *testing.T) {
	rows := make([]*waE2E.ListMessage_Row, 0, MaxSnapshotButtons+50)
	for i := 0; i < MaxSnapshotButtons+50; i++ {
		rows = append(rows, &waE2E.ListMessage_Row{RowID: proto.String("r"), Title: proto.String("t")})
	}
	capped := SnapshotMessage(&waE2E.Message{ListMessage: &waE2E.ListMessage{
		Sections: []*waE2E.ListMessage_Section{{Rows: rows}},
	}})
	if len(capped.Interactive.Buttons) != MaxSnapshotButtons || !capped.Truncated {
		t.Fatalf("cap = %d buttons, truncated=%v", len(capped.Interactive.Buttons), capped.Truncated)
	}

	voCI := &waE2E.ContextInfo{
		StanzaID:      proto.String("q-vo"),
		QuotedMessage: &waE2E.Message{Conversation: proto.String("QUOTED SECRET")},
	}
	voLeaf := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Caption:     proto.String("SECRET CAPTION"),
		ViewOnce:    proto.Bool(true),
		ContextInfo: voCI,
	}}
	vs := SnapshotMessage(&waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: voLeaf}})
	if vs.Kind != "view_once" || !vs.ViewOnce {
		t.Fatalf("view-once snapshot = %+v", vs)
	}
	if vs.Text != "" || vs.Caption != "" || vs.Quote != nil || vs.Interactive != nil {
		t.Fatalf("view-once content leaked: %+v", vs)
	}
	if js := snapshotJSON(t, vs); strings.Contains(js, "SECRET CAPTION") || strings.Contains(js, "QUOTED SECRET") {
		t.Fatalf("view-once content leaked: %s", js)
	}

	eph := SnapshotMessage(&waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("ephemeral text")},
	}}})
	if eph.Kind != "text" || eph.Text != "ephemeral text" || !eph.Ephemeral || eph.ViewOnce {
		t.Fatalf("ephemeral snapshot = %+v", eph)
	}
}

// A view-once frame that mixes media/text with an interactive payload must not
// bypass suppression; only a pure interactive envelope is exempt.
func TestSendObservationMixedViewOnceSuppressed(t *testing.T) {
	ci := &waE2E.ContextInfo{
		StanzaID:      proto.String("q-mixed"),
		QuotedMessage: &waE2E.Message{Conversation: proto.String("MIXED QUOTE")},
	}
	mixedLeaf := &waE2E.Message{
		ImageMessage: &waE2E.ImageMessage{
			Caption:     proto.String("MIXED CAPTION"),
			ViewOnce:    proto.Bool(true),
			ContextInfo: ci,
		},
		InteractiveMessage: &waE2E.InteractiveMessage{
			Body: &waE2E.InteractiveMessage_Body{Text: proto.String("MIXED BODY")},
		},
	}
	mixed := SnapshotMessage(&waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: mixedLeaf}})
	if mixed.Kind != "view_once" || !mixed.ViewOnce || mixed.Text != "" || mixed.Caption != "" ||
		mixed.Quote != nil || mixed.Interactive != nil {
		t.Fatalf("mixed view-once leaked: %+v", mixed)
	}
	if js := snapshotJSON(t, mixed); strings.Contains(js, "MIXED CAPTION") ||
		strings.Contains(js, "MIXED BODY") || strings.Contains(js, "MIXED QUOTE") {
		t.Fatalf("mixed view-once leaked: %s", js)
	}

	// A pure interactive envelope wrapped for transport is still extracted.
	pure := &waE2E.Message{ViewOnceMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{
		InteractiveMessage: &waE2E.InteractiveMessage{
			Body: &waE2E.InteractiveMessage_Body{Text: proto.String("menu body")},
		},
	}}}
	ps := SnapshotMessage(pure)
	if ps.Kind != "interactive" || ps.Interactive == nil || ps.Interactive.Body != "menu body" || ps.ViewOnce {
		t.Fatalf("pure interactive envelope = %+v", ps)
	}
}

// Native-flow params are size-limited before parsing, sections are capped, and
// related ids are bounded; all report the cut instead of silently processing.
func TestSendObservationNativeFlowBounds(t *testing.T) {
	bigParams := `{"display_text":"` + strings.Repeat("x", MaxSnapshotParamsBytes) + `","id":"big"}`
	bigMsg := &waE2E.Message{InteractiveMessage: &waE2E.InteractiveMessage{}}
	bigMsg.InteractiveMessage.InteractiveMessage = &waE2E.InteractiveMessage_NativeFlowMessage_{
		NativeFlowMessage: &waE2E.InteractiveMessage_NativeFlowMessage{
			Buttons: []*waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton{
				nfButton("quick_reply", bigParams),
			},
		},
	}
	snap := SnapshotMessage(bigMsg)
	if !snap.Truncated || !snap.ContentOmitted {
		t.Fatalf("oversized params not flagged: %+v", snap)
	}
	if snap.Interactive == nil || len(snap.Interactive.Buttons) != 1 || snap.Interactive.Buttons[0].Label != "" {
		t.Fatalf("oversized params parsed: %+v", snap.Interactive)
	}

	sections := make([]any, 0, MaxSnapshotSections+10)
	for i := 0; i < MaxSnapshotSections+10; i++ {
		sections = append(sections, map[string]any{"rows": []any{map[string]any{"id": "r", "title": "t"}}})
	}
	params, err := json.Marshal(map[string]any{"title": "Pick", "sections": sections})
	if err != nil {
		t.Fatal(err)
	}
	secMsg := &waE2E.Message{InteractiveMessage: &waE2E.InteractiveMessage{}}
	secMsg.InteractiveMessage.InteractiveMessage = &waE2E.InteractiveMessage_NativeFlowMessage_{
		NativeFlowMessage: &waE2E.InteractiveMessage_NativeFlowMessage{
			Buttons: []*waE2E.InteractiveMessage_NativeFlowMessage_NativeFlowButton{
				nfButton("single_select", string(params)),
			},
		},
	}
	if snap := SnapshotMessage(secMsg); !snap.Truncated {
		t.Fatalf("section cap not flagged: %+v", snap)
	}

	// Related ids are bounded too.
	revoke := &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{
		Key:  &waCommon.MessageKey{ID: proto.String(strings.Repeat("k", MaxSnapshotTextBytes+16))},
		Text: proto.String("ok"),
	}}
	rs := SnapshotMessage(revoke)
	if len(rs.RelatedID) != MaxSnapshotTextBytes || !rs.Truncated {
		t.Fatalf("related id not bounded: len=%d truncated=%v", len(rs.RelatedID), rs.Truncated)
	}
}

// Unknown flags an unprovable delivery (ambiguous/panic) while a proven
// pre-send failure stays false; AttemptedID echoes the caller's hint only.
func TestSendObservationUnknownAndAttemptedID(t *testing.T) {
	s := &Sender{send: func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (SendResult, error) {
		return SendResult{}, whatsmeow.ErrMessageTimedOut
	}}
	var got []SendObservation
	s.SetObserver(func(o SendObservation) { got = append(got, o) })
	extra := &whatsmeow.SendRequestExtra{ID: types.MessageID("attempt-7")}
	_, _ = s.SendProto(context.Background(), types.NewJID("123", types.DefaultUserServer),
		&waE2E.Message{Conversation: proto.String("hi")}, extra)
	if len(got) != 1 || !got[0].Unknown || got[0].AttemptedID != "attempt-7" || got[0].Result.ID != "" {
		t.Fatalf("ambiguous observation = %+v", got)
	}

	pre := &Sender{send: func(context.Context, types.JID, *waE2E.Message, *whatsmeow.SendRequestExtra) (SendResult, error) {
		return SendResult{}, whatsmeow.ErrNoSession
	}}
	got = nil
	pre.SetObserver(func(o SendObservation) { got = append(got, o) })
	_, _ = pre.SendProto(context.Background(), types.NewJID("123", types.DefaultUserServer),
		&waE2E.Message{Conversation: proto.String("hi")}, nil)
	if len(got) != 1 || got[0].Unknown {
		t.Fatalf("pre-send observation = %+v", got)
	}
}
