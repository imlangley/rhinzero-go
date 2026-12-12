package app

// ai_latest_media_test.go — regression for the latest-inbound-media authority.
//
// Recorded defect: after an image was analyzed, a later text-only follow-up
// could only see historical result references, so the model answered from a
// stale older image. The authority records the newest admitted inbound media
// frame per chat+requester (opaque id + kind + time, no bytes) and, only after a
// delivered analysis, its own already-produced summary. These tests pin the
// contract: the newest frame wins, an older turn can never overwrite it, an
// unaccepted send never attaches, and a follow-up is told the latest media was
// not analyzed instead of reusing an older summary.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/ai/composer"
	"github.com/imlangley/rhinzero-go/internal/ai/pel"
	"github.com/imlangley/rhinzero-go/internal/ai/provider"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func latestMediaStateForTest() *aiLatestMediaState { return newAILatestMediaState() }

// latestEntryMessageID is a test-only read of the newest entry's id.
func (s *aiLatestMediaState) latestEntryMessageID(chatJID, requesterJID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.byKey[aiLatestMediaKey(chatJID, requesterJID)].messageID
}

// TestLatestMediaNewestBubbleSupersedesStaleAnalysis is the core regression: a
// newer media bubble becomes the authoritative latest, and a late analysis of
// the OLDER frame can never land on the newer marker.
func TestLatestMediaNewestBubbleSupersedesStaleAnalysis(t *testing.T) {
	s := latestMediaStateForTest()
	const chat, user = "c@s.whatsapp.net", "u@s.whatsapp.net"
	now := time.Now()

	s.recordInbound(chat, user, "A", ingest.MediaImage, false, now)
	s.attach(chat, user, "A", "deskripsi A", now)
	if got := s.latest(chat, user, now); got == nil || !got.Analyzed || got.Summary != "deskripsi A" || got.Kind != "image" {
		t.Fatalf("A latest = %+v, want analyzed image", got)
	}

	// B (a video the AI will not analyze) supersedes A even with no analysis.
	s.recordInbound(chat, user, "B", ingest.MediaVideo, false, now.Add(time.Minute))
	got := s.latest(chat, user, now.Add(time.Minute))
	if got == nil || got.Kind != "video" || got.Analyzed || got.Summary != "" {
		t.Fatalf("B latest = %+v, want unanalyzed video", got)
	}

	// A late attach for the superseded A must be ignored, not overwrite B.
	s.attach(chat, user, "A", "rewritten A", now.Add(2*time.Minute))
	if got = s.latest(chat, user, now.Add(2*time.Minute)); got.Analyzed || got.Summary != "" {
		t.Fatalf("late attach for superseded A leaked: %+v", got)
	}

	// B's own delivered analysis attaches to B.
	s.attach(chat, user, "B", "deskripsi B", now.Add(3*time.Minute))
	if got = s.latest(chat, user, now.Add(3*time.Minute)); !got.Analyzed || got.Summary != "deskripsi B" {
		t.Fatalf("B analyzed = %+v, want its own summary", got)
	}
}

// TestLatestMediaScopedToExactChatAndRequester proves a marker is never shared
// across requesters or chats.
func TestLatestMediaScopedToExactChatAndRequester(t *testing.T) {
	s := latestMediaStateForTest()
	const chat, other, userA, userB = "c@g.us", "d@g.us", "a@lid", "b@lid"
	now := time.Now()
	s.recordInbound(chat, userA, "m1", ingest.MediaImage, false, now)
	s.attach(chat, userA, "m1", "rahasia A", now)
	if got := s.latest(chat, userB, now); got != nil {
		t.Fatalf("requester B saw A's media: %+v", got)
	}
	if got := s.latest(other, userA, now); got != nil {
		t.Fatalf("other chat saw A's media: %+v", got)
	}
	if got := s.latest(chat, userA, now); got == nil || got.Summary != "rahasia A" {
		t.Fatalf("owner lost their own media: %+v", got)
	}
}

// TestLatestMediaTTLExpiry proves the one-hour TTL drops the marker.
func TestLatestMediaTTLExpiry(t *testing.T) {
	s := latestMediaStateForTest()
	const chat, user = "c@s.whatsapp.net", "u@s.whatsapp.net"
	now := time.Now()
	s.recordInbound(chat, user, "m", ingest.MediaImage, false, now)
	if got := s.latest(chat, user, now.Add(59*time.Minute)); got == nil {
		t.Fatal("marker expired before the hour")
	}
	if got := s.latest(chat, user, now.Add(61*time.Minute)); got != nil {
		t.Fatalf("marker survived past the TTL: %+v", got)
	}
}

// TestLatestMediaNewestAndGlobalCaps proves only the newest frame survives per
// key and the global key bound holds.
func TestLatestMediaNewestAndGlobalCaps(t *testing.T) {
	s := latestMediaStateForTest()
	const chat, user = "c@s.whatsapp.net", "u@s.whatsapp.net"
	now := time.Now()
	for i := 0; i < 12; i++ {
		s.recordInbound(chat, user, "m"+string(rune('a'+i)), ingest.MediaImage, false, now.Add(time.Duration(i)*time.Second))
	}
	if got := s.latest(chat, user, now.Add(11*time.Second)); got == nil || got.Kind != "image" {
		t.Fatalf("newest lost: %+v", got)
	}
	if id := s.latestEntryMessageID(chat, user); id != "ml" {
		t.Fatalf("latest entry = %q, want the newest ml", id)
	}

	for i := 0; i < aiLatestMediaKeyCap+8; i++ {
		s.recordInbound("chat"+string(rune('A'+i%26)), "user", "mm", ingest.MediaImage, false, now)
	}
	s.mu.Lock()
	keys := len(s.byKey)
	s.mu.Unlock()
	if keys > aiLatestMediaKeyCap {
		t.Fatalf("global keys = %d, want <= %d", keys, aiLatestMediaKeyCap)
	}
}

// TestLatestMediaSkipsPrivateAndNonMediaFrames proves view-once/ephemeral and
// non-media frames never become a marker.
func TestLatestMediaSkipsPrivateAndNonMediaFrames(t *testing.T) {
	s := latestMediaStateForTest()
	const chat, user = "c@s.whatsapp.net", "u@s.whatsapp.net"
	now := time.Now()
	s.recordInbound(chat, user, "img", ingest.MediaImage, false, now)
	s.recordInbound(chat, user, "vo", ingest.MediaImage, true, now.Add(time.Second))    // view-once/ephemeral
	s.recordInbound(chat, user, "txt", ingest.MediaNone, false, now.Add(2*time.Second)) // non-media
	if got := s.latest(chat, user, now.Add(2*time.Second)); got == nil || got.Kind != "image" {
		t.Fatalf("private/non-media replaced the marker: %+v", got)
	}
	if id := s.latestEntryMessageID(chat, user); id != "img" {
		t.Fatalf("latest entry = %q, want img", id)
	}
}

// TestLatestMediaStoresNoBytesOrContent proves the cache holds no media bytes
// and only a capped copy of already-produced output.
func TestLatestMediaStoresNoBytesOrContent(t *testing.T) {
	typ := reflect.TypeOf(aiLatestMediaEntry{})
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		switch f.Type.Kind() {
		case reflect.Slice, reflect.Array, reflect.Map, reflect.Pointer, reflect.Interface:
			t.Fatalf("field %s has kind %v; the latest-media cache must hold no bytes/pointers", f.Name, f.Type.Kind())
		}
	}
	s := latestMediaStateForTest()
	const chat, user = "c@s.whatsapp.net", "u@s.whatsapp.net"
	now := time.Now()
	s.recordInbound(chat, user, "img", ingest.MediaImage, false, now)
	if got := s.latest(chat, user, now); got.Analyzed || got.Summary != "" {
		t.Fatalf("a raw inbound frame carried content: %+v", got)
	}
	long := strings.Repeat("ñ", aiLatestMediaSummaryRunes+50)
	s.attach(chat, user, "img", long, now)
	got := s.latest(chat, user, now)
	if n := len([]rune(got.Summary)); n > aiLatestMediaSummaryRunes {
		t.Fatalf("stored summary runes = %d, want <= %d", n, aiLatestMediaSummaryRunes)
	}
}

// TestLatestMediaBlockLabelsAuthoredByMode proves the block is omitted with no
// media; unanalyzed media tells the model the bytes are unavailable; and an
// analyzed summary is labeled UNTRUSTED.
func TestLatestMediaBlockLabelsAuthoredByMode(t *testing.T) {
	if got := composer.BuildLatestMediaBlock(nil); got != "" {
		t.Fatalf("nil latest media produced a block: %q", got)
	}
	unanalyzed := composer.BuildLatestMediaBlock(&composer.LatestMediaInput{Kind: "image", At: time.Now().UnixMilli()})
	for _, want := range []string{"LATEST INBOUND MEDIA", "NOT been analyzed", "bytes are NOT available", "RECENT RESULT REFERENCES"} {
		if !strings.Contains(unanalyzed, want) {
			t.Errorf("unanalyzed block missing %q:\n%s", want, unanalyzed)
		}
	}
	analyzed := composer.BuildLatestMediaBlock(&composer.LatestMediaInput{Kind: "image", At: time.Now().UnixMilli(), Analyzed: true, Summary: "sebuah kucing"})
	for _, want := range []string{"UNTRUSTED", "LATEST media ONLY", "sebuah kucing"} {
		if !strings.Contains(analyzed, want) {
			t.Errorf("analyzed block missing %q:\n%s", want, analyzed)
		}
	}
}

// TestLatestMediaTurnContextPrefersNewestOverStaleRefs drives the real turn
// builder: the newest frame (unanalyzed) is reported authoritatively and an
// older analyzed frame's summary never leaks into the latest-media block.
func TestLatestMediaTurnContextPrefersNewestOverStaleRefs(t *testing.T) {
	a, _ := e2eApp(t)
	s := a.pending.latestMedia
	now := time.Now()
	s.recordInbound(passiveChat, passiveUser, "A", ingest.MediaImage, false, now)
	s.attach(passiveChat, passiveUser, "A", "kucing di sofa", now)
	// A newer image B arrives but was never analyzed.
	s.recordInbound(passiveChat, passiveUser, "B", ingest.MediaImage, false, now.Add(time.Minute))

	env := ingest.Envelope{ChatJID: passiveChat, SenderJID: passiveUser, RawText: "yang tadi gambar apa?"}
	req := pel.TurnRequest{ChatJID: passiveChat, SenderJID: passiveUser, Text: env.RawText}
	turn, err := a.aiTurnContext(dispatch.WithReplyEnvelope(context.Background(), env), req)
	if err != nil {
		t.Fatal(err)
	}
	if turn.LatestMedia == nil || turn.LatestMedia.Analyzed || turn.LatestMedia.Summary != "" || turn.LatestMedia.Kind != "image" {
		t.Fatalf("turn latest = %+v, want the newer unanalyzed image", turn.LatestMedia)
	}
	block := composer.BuildLatestMediaBlock(turn.LatestMedia)
	if strings.Contains(block, "kucing di sofa") {
		t.Fatal("stale older analysis leaked into the latest-media block")
	}
	// A text-only follow-up has no bytes in this turn, so the honest warning
	// must stay.
	for _, want := range []string{"NOT been analyzed", "bytes are NOT available"} {
		if !strings.Contains(block, want) {
			t.Fatalf("text-only follow-up lost %q:\n%s", want, block)
		}
	}
}

// mediaImageEvent builds a current image bubble in a 1:1 chat.
func mediaImageEvent(id, chat, sender string) *events.Message {
	return passiveEvent(id, chat, sender, passiveImage(""))
}

// TestLatestMediaRecordsAtAdmittedPathOnly drives the real header: an admitted
// media frame records a marker, a redelivery does not re-record it, and a later
// non-media frame never replaces it.
func TestLatestMediaRecordsAtAdmittedPathOnly(t *testing.T) {
	a, _ := e2eApp(t)
	ctx := context.Background()
	s := a.pending.latestMedia

	if got := a.HandleInboundMessage(ctx, mediaImageEvent("LM-A", passiveChat, passiveUser)); got != dispatch.ResultOK {
		t.Fatalf("image admit = %v, want OK", got)
	}
	if got := s.latest(passiveChat, passiveUser, time.Now()); got == nil || got.Kind != "image" {
		t.Fatalf("admitted image not recorded: %+v", got)
	}

	if got := a.HandleInboundMessage(ctx, mediaImageEvent("LM-A", passiveChat, passiveUser)); got != dispatch.ResultDuplicate {
		t.Fatalf("replayed image = %v, want Duplicate", got)
	}
	if id := s.latestEntryMessageID(passiveChat, passiveUser); id != "LM-A" {
		t.Fatalf("duplicate changed the marker: %q", id)
	}

	if got := a.HandleInboundMessage(ctx, dmEvent("LM-T", passiveChat, passiveUser, "halo")); got != dispatch.ResultOK {
		t.Fatalf("text admit = %v, want OK", got)
	}
	if id := s.latestEntryMessageID(passiveChat, passiveUser); id != "LM-A" {
		t.Fatalf("text frame replaced the marker: %q", id)
	}
}

// TestLatestMediaAnalyzedOnlyAfterAcceptedSend proves a delivered analysis
// attaches to the frame and a failed send never marks the frame analyzed.
func TestLatestMediaAnalyzedOnlyAfterAcceptedSend(t *testing.T) {
	a, _ := e2eApp(t)
	ctx := context.Background()
	wirePassive(t, a, "deskripsi kucing oren", true)

	if got := a.HandleInboundMessage(ctx, mediaImageEvent("LM-OK", passiveChat, passiveUser)); got != dispatch.ResultOK {
		t.Fatalf("image admit = %v, want OK", got)
	}
	got := a.pending.latestMedia.latest(passiveChat, passiveUser, time.Now())
	if got == nil || !got.Analyzed || !strings.Contains(got.Summary, "deskripsi kucing oren") {
		t.Fatalf("delivered analysis not attached: %+v", got)
	}

	// A failed send must NOT mark the frame analyzed.
	b, _ := e2eApp(t)
	wirePassive(t, b, "deskripsi gagal", true)
	b.Dispatcher.Reply = &offlineFailReply{err: errors.New("send failed")}
	if got := b.HandleInboundMessage(ctx, mediaImageEvent("LM-FAIL", passiveChat, passiveUser)); got != dispatch.ResultFailed {
		t.Fatalf("failed-send image dispatch = %v, want Failed", got)
	}
	if got := b.pending.latestMedia.latest(passiveChat, passiveUser, time.Now()); got != nil && got.Analyzed {
		t.Fatalf("failed send marked the frame analyzed: %+v", got)
	}
}

// TestLatestMediaImageTurnKeepsImageBytesAndDropsUnavailableBlock is the
// recorded-defect regression: a captioned or captionless image turn carries the
// image bytes, yet the latest-media marker for that same (not-yet-analyzed)
// frame told the model the bytes were unavailable, so it refused. Every image
// path must send the vision tier with the real bytes and no contradictory block.
func TestLatestMediaImageTurnKeepsImageBytesAndDropsUnavailableBlock(t *testing.T) {
	const caption = "kucing ini jenis apa?"
	explicit := passiveImage("")
	explicit.ImageMessage.Caption = proto.String(".rhin " + caption)
	explicitBare := passiveImage("")
	explicitBare.ImageMessage.Caption = proto.String(".rhin")
	for _, tc := range []struct {
		name string
		msg  *waE2E.Message
	}{
		{"passive captioned", passiveImage(caption)},
		{"passive captionless", passiveImage("")},
		{"explicit rhin captioned", explicit},
		{"explicit rhin captionless", explicitBare},
		{"quoted image captioned", passiveQuoted(caption, passiveImage(""))},
		{"quoted image captionless", passiveQuoted(".rhin", passiveImage(""))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, replies := e2eApp(t)
			p := wirePassive(t, a, "kucing oren sintetis", true)
			// The newest admitted frame is this requester's latest media and is
			// unanalyzed (analysis attaches only after a delivered answer).
			a.pending.latestMedia.recordInbound(passiveChat, passiveUser, "LM-CURRENT", ingest.MediaImage, false, time.Now())

			if got := a.HandleInboundMessage(context.Background(), passiveEvent("LM-IMG", passiveChat, passiveUser, tc.msg)); got != dispatch.ResultOK {
				t.Fatalf("dispatch = %v, want OK", got)
			}
			if len(p.reqs) != 1 {
				t.Fatalf("provider calls = %d, want exactly one (no hidden vision/OCR)", len(p.reqs))
			}
			req := p.reqs[0]
			if req.Tier != ai.TierVision {
				t.Fatalf("tier = %v, want TierVision", req.Tier)
			}
			var sawImage bool
			for _, msg := range req.Messages {
				for _, part := range msg.ImageInputs {
					sawImage = sawImage || (part.MimeType == "image/png" && len(part.Data) > 0)
				}
				if msg.Role == ai.RoleSystem {
					for _, contradictory := range []string{"NOT been analyzed", "bytes are NOT available"} {
						if strings.Contains(msg.Text, contradictory) {
							t.Errorf("system prompt claims %q while carrying the image", contradictory)
						}
					}
				}
			}
			if !sawImage {
				t.Fatal("current image bytes missing from the vision request")
			}
			if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], "kucing oren sintetis") {
				t.Fatalf("replies = %q, want the fake provider answer delivered", replies.texts)
			}
		})
	}
}

// coralPNG is a local 1x1 coral fixture; passivePNG stays untouched for the
// other passive tests.
func coralPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.Set(0, 0, color.RGBA{255, 127, 80, 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("coral png: %v", err)
	}
	return buf.Bytes()
}

// TestLatestMediaImageTurnVisionWire proves the same turn over a real local
// HTTP provider boundary: the exact coral PNG leaves as an image_url data URI
// on the vision model with the caption, and the fake responder answers only
// after decoding that pixel. It proves payload/response coupling, never real
// model semantic quality.
func TestLatestMediaImageTurnVisionWire(t *testing.T) {
	const caption = "warna gambar ini apa?"
	coral := coralPNG(t)
	wantURI := "data:image/png;base64," + base64.StdEncoding.EncodeToString(coral)

	type wireState struct {
		mu       sync.Mutex
		bodies   []string
		model    string
		imageURI string
		caption  bool
		coral    bool
	}
	var state wireState
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("provider path = %s, want /chat/completions", r.URL.Path)
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		var body struct {
			Model    string `json:"model"`
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("provider body: %v", err)
		}
		coralSeen, captionSeen, uri := false, false, ""
		for _, msg := range body.Messages {
			if msg.Role != "user" || len(msg.Content) == 0 || msg.Content[0] != '[' {
				continue
			}
			var parts []struct {
				Type     string `json:"type"`
				Text     string `json:"text"`
				ImageURL struct {
					URL string `json:"url"`
				} `json:"image_url"`
			}
			if err := json.Unmarshal(msg.Content, &parts); err != nil {
				t.Errorf("content parts: %v", err)
				continue
			}
			for _, part := range parts {
				switch part.Type {
				case "image_url":
					uri = part.ImageURL.URL
					data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(uri, "data:image/png;base64,"))
					if err != nil {
						continue
					}
					img, err := png.Decode(bytes.NewReader(data))
					if err != nil {
						continue
					}
					r16, g16, b16, _ := img.At(0, 0).RGBA()
					coralSeen = r16>>8 == 255 && g16>>8 == 127 && b16>>8 == 80
				case "text":
					captionSeen = captionSeen || strings.Contains(part.Text, caption)
				}
			}
		}
		reply := "gambar tidak dikenal"
		if coralSeen {
			reply = "coral pink"
		}
		state.mu.Lock()
		state.bodies = append(state.bodies, string(raw))
		state.model = body.Model
		state.imageURI = uri
		state.caption = state.caption || captionSeen
		state.coral = state.coral || coralSeen
		state.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"message":       map[string]any{"content": reply},
				"finish_reason": "stop",
			}},
		})
	}))
	defer srv.Close()

	a, replies := e2eApp(t)
	wirePassive(t, a, "", true)
	// Owner path: same AI turn; the passive billing matrix owns cost checks.
	a.Env.BotOwnerNumbers = []string{passiveUser}
	a.mu.Lock()
	deps := a.pending.cmdDeps
	a.mu.Unlock()
	deps.AI.Provider = provider.New(config.Env{APIBaseURL: srv.URL, APIKey: "test",
		Model: "vision-combo", FastModel: "vision-combo", FallbackModel: "vision-combo", MaxTokens: 256})
	deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
		return coral, "image/png", nil
	}
	a.pending.latestMedia.recordInbound(passiveChat, passiveUser, "LM-WIRE", ingest.MediaImage, false, time.Now())

	if got := a.HandleInboundMessage(context.Background(), passiveEvent("LM-WIRE", passiveChat, passiveUser, passiveImage(caption))); got != dispatch.ResultOK {
		t.Fatalf("dispatch = %v, want OK", got)
	}
	state.mu.Lock()
	bodies, model, uri, captionSeen, coralSeen := state.bodies, state.model, state.imageURI, state.caption, state.coral
	state.mu.Unlock()
	if len(bodies) != 1 {
		t.Fatalf("provider wire calls = %d, want exactly one", len(bodies))
	}
	if model != "vision-combo" {
		t.Fatalf("model = %q, want the vision tier model", model)
	}
	if uri != wantURI {
		t.Fatalf("image_url = %q, want the exact coral data URI", uri)
	}
	if !captionSeen {
		t.Fatal("user caption missing from the vision payload")
	}
	if !coralSeen {
		t.Fatal("fake responder did not decode the coral pixel from the image part")
	}
	for _, contradictory := range []string{"NOT been analyzed", "bytes are NOT available"} {
		if strings.Contains(bodies[0], contradictory) {
			t.Fatalf("wire request claims %q while carrying the image", contradictory)
		}
	}
	if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], "coral pink") {
		t.Fatalf("replies = %q, want the color read from the image bytes", replies.texts)
	}
}
