package commands

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/ai"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

// Offline seams only: the provider is a fake RhinAPI transport, so no DNS,
// socket or live provider call.
func quotedAudioBytes() []byte { return []byte("OggS-fake-audio") }

func quotedAudioMessage() *waE2E.Message {
	ptt := true
	return &waE2E.Message{AudioMessage: &waE2E.AudioMessage{PTT: &ptt}}
}

func quotedVoiceEnv(id string, seconds uint32) ingest.Envelope {
	return ingest.Envelope{
		MessageID: id,
		ChatJID:   userJID,
		SenderJID: userJID,
		Kind:      ingest.KindMessage,
		Command:   "rhin",
		Raw:       nil,
		Quoted: &ingest.QuotedMessage{
			StanzaID:    "q-" + id,
			Participant: "628222@s.whatsapp.net",
			Media: ingest.MediaInfo{
				Kind:     ingest.MediaVoiceNote,
				MimeType: "audio/ogg",
				Size:     uint64(len(quotedAudioBytes())),
				Seconds:  seconds,
			},
			RawQuoted: quotedAudioMessage(),
		},
	}
}

func fakeQuotedVoiceProvider(t *testing.T, h *harness, textJSON string, postErr error, calls *int) {
	t.Helper()
	h.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		(*calls)++
		if req.Method != http.MethodPost || req.URL.Path != "/v1/ai/audio" || req.URL.Query().Get("mode") != "transcribe" {
			t.Errorf("provider request = %s %s?%s, want POST /v1/ai/audio?mode=transcribe",
				req.Method, req.URL.Path, req.URL.RawQuery)
		}
		if postErr != nil {
			return nil, postErr
		}
		return rhinAPIJSONResponse(req, http.StatusOK,
			`{"data":{"mode":"transcribe","text":`+textJSON+`},"meta":{"request_id":"req-quoted","provider":"termai"}}`), nil
	}))
}

func quotedVoiceDownloader(t *testing.T, data []byte, calls *int) DownloadMediaFunc {
	t.Helper()
	return func(_ context.Context, env ingest.Envelope) ([]byte, string, error) {
		(*calls)++
		if env.Raw != nil {
			t.Errorf("quoted download saw a current leaf: %p", env.Raw)
		}
		if env.Quoted == nil || !isAudioKind(env.Quoted.Media.Kind) {
			t.Fatalf("quoted download got media = %+v", env.Quoted)
		}
		return data, "audio/ogg", nil
	}
}

func lastUserText(p *fakeAIProvider) string {
	var out string
	for _, msg := range p.req.Messages {
		if msg.Role == ai.RoleUser {
			out = msg.Text
		}
	}
	return out
}

func TestTruncateAICharsUsesV1UTF16Cap(t *testing.T) {
	long := strings.Repeat("a", quotedVoiceTranscriptLimit+100)
	if got := ai.CutUTF16(long, quotedVoiceTranscriptLimit); ai.UTF16Len(got) != quotedVoiceTranscriptLimit {
		t.Fatalf("capped length = %d, want %d", ai.UTF16Len(got), quotedVoiceTranscriptLimit)
	}
	emoji := "😀" + strings.Repeat("b", quotedVoiceTranscriptLimit)
	if got := ai.CutUTF16(emoji, quotedVoiceTranscriptLimit); !strings.HasPrefix(got, "😀") || ai.UTF16Len(got) != quotedVoiceTranscriptLimit {
		t.Fatalf("surrogate cap = %q (%d units)", got, ai.UTF16Len(got))
	}
}

// v1 helpers/interactive/aiInput.js:285-301: the quoted transcript is prompt
// text, downloaded and transcribed once, with no image attached.
func TestRhinQuotedVoiceTranscriptEntersPromptOnce(t *testing.T) {
	h, provider := rhinHarness(t)
	var providerCalls, downloads int
	fakeQuotedVoiceProvider(t, h, `"isi voice note"`, nil, &providerCalls)
	h.deps.DownloadMedia = quotedVoiceDownloader(t, quotedAudioBytes(), &downloads)

	env := quotedVoiceEnv("rhin-quoted-voice", 4)
	cc := &dispatch.CommandContext{Envelope: env, Reply: h.msgr}
	if err := h.deps.rhinCommand()(context.Background(), cc); err != nil {
		t.Fatalf("rhin: %v", err)
	}
	if provider.called != 1 {
		t.Fatalf("AI calls = %d, want 1", provider.called)
	}
	user := lastUserText(provider)
	for _, want := range []string{
		"[QUOTED VOICE NOTE TRANSCRIPT]", "isi voice note", "[/QUOTED VOICE NOTE TRANSCRIPT]",
	} {
		if !strings.Contains(user, want) {
			t.Errorf("prompt missing %q:\n%s", want, user)
		}
	}
	if providerCalls != 1 {
		t.Errorf("provider calls = %d, want 1", providerCalls)
	}
	if downloads != 1 {
		t.Errorf("downloads = %d, want 1", downloads)
	}
	for _, msg := range provider.req.Messages {
		if len(msg.ImageInputs) != 0 {
			t.Fatalf("voice turn carried %d image inputs", len(msg.ImageInputs))
		}
	}
}

// Current image still wins over quoted metadata; the quoted voice is a second,
// explicit leaf download and its transcript joins the original text.
func TestRhinQuotedVoiceWithTextAndCurrentImage(t *testing.T) {
	h, provider := rhinHarness(t)
	var providerCalls, downloads int
	fakeQuotedVoiceProvider(t, h, `"dari voice"`, nil, &providerCalls)
	current := realPNG(t, 24, 24)
	h.deps.DownloadMedia = func(_ context.Context, env ingest.Envelope) ([]byte, string, error) {
		downloads++
		if env.Quoted == nil {
			return current, "image/png", nil
		}
		if env.Raw != nil {
			t.Errorf("quoted audio download saw current leaf: %p", env.Raw)
		}
		return quotedAudioBytes(), "audio/ogg", nil
	}

	env := quotedVoiceEnv("rhin-quoted-voice-image", 3)
	env.Raw = visionImageMsg()
	env.Media = ingest.MediaInfoOf(env.Raw)
	env.RawArgs = "jelasin gambarnya"
	cc := &dispatch.CommandContext{Envelope: env, Reply: h.msgr}
	if err := h.deps.rhinCommand()(context.Background(), cc); err != nil {
		t.Fatalf("rhin: %v", err)
	}
	user := lastUserText(provider)
	if !strings.Contains(user, "jelasin gambarnya") || !strings.Contains(user, "dari voice") {
		t.Fatalf("prompt lost text or transcript:\n%s", user)
	}
	requireVisionBytes(t, provider, current)
	if got := quotedImageOrigin(env); got != "current" {
		t.Fatalf("image origin = %q, want current", got)
	}
	if downloads != 2 || providerCalls != 1 {
		t.Fatalf("downloads=%d provider=%d, want 2 and 1", downloads, providerCalls)
	}
}

// Bad input is a UsageError (full refund, one hint) and never reaches AI or
// the provider.
func TestRhinQuotedVoiceBadInputIsUsageNoAI(t *testing.T) {
	cases := []struct {
		name            string
		data            []byte
		seconds         uint32
		missingDownload bool
	}{
		{name: "empty bytes", seconds: 2},
		{name: "invalid bytes", data: []byte("plain text"), seconds: 2},
		{name: "long metadata", data: quotedAudioBytes(), seconds: maxOfflineTranscribeSeconds + 1},
		{name: "missing adapter", data: quotedAudioBytes(), seconds: 2, missingDownload: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, provider := rhinHarness(t)
			var providerCalls, downloads int
			fakeQuotedVoiceProvider(t, h, `"must not happen"`, nil, &providerCalls)
			if !tc.missingDownload {
				h.deps.DownloadMedia = quotedVoiceDownloader(t, tc.data, &downloads)
			}
			cc := &dispatch.CommandContext{Envelope: quotedVoiceEnv("rhin-bad-"+tc.name, tc.seconds), Reply: h.msgr}
			err := h.deps.rhinCommand()(context.Background(), cc)
			if usage := requireUsage(t, err); usage.Message == "" {
				t.Fatal("usage error carries no hint")
			}
			wantDownloads := 1
			if tc.missingDownload {
				wantDownloads = 0
			}
			if provider.called != 0 || providerCalls != 0 || downloads != wantDownloads {
				t.Fatalf("AI=%d provider=%d downloads=%d, want 0/0/%d", provider.called, providerCalls, downloads, wantDownloads)
			}
			if cc.MediaFailed() {
				t.Fatal("bad quoted voice input marked as a real media failure")
			}
		})
	}
}

// A provider/network failure keeps its cause and takes the media-failure
// refund path, with no AI call.
func TestRhinQuotedVoiceProviderFailureMarksMediaFailed(t *testing.T) {
	h, provider := rhinHarness(t)
	boom := errors.New("transcribe provider offline")
	var providerCalls int
	fakeQuotedVoiceProvider(t, h, "", boom, &providerCalls)
	h.deps.DownloadMedia = quotedVoiceDownloader(t, quotedAudioBytes(), new(int))

	cc := &dispatch.CommandContext{Envelope: quotedVoiceEnv("rhin-provider-fail", 2), Reply: h.msgr}
	err := h.deps.rhinCommand()(context.Background(), cc)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want provider cause", err)
	}
	requireNotUsage(t, err)
	if !cc.MediaFailed() || provider.called != 0 || providerCalls != 1 {
		t.Fatalf("mediaFailed=%v AI=%d provider=%d, want true/0/1", cc.MediaFailed(), provider.called, providerCalls)
	}
}

// Dispatcher evidence: invalid quoted voice refunds in full; a real provider
// failure refunds once on the media path and journals no AI/command count.
func TestRhinQuotedVoiceRefundOutcomes(t *testing.T) {
	boom := errors.New("transcribe provider offline")
	for _, tc := range []struct {
		name       string
		body       string
		postErr    error
		wantResult dispatch.Result
		wantRefund int64
		wantReason string
	}{
		{name: "usage", body: `"x"`, wantResult: dispatch.ResultOK, wantRefund: 1, wantReason: "usage"},
		{name: "provider", postErr: boom, wantResult: dispatch.ResultFailed, wantRefund: 1, wantReason: "media_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, provider := rhinHarness(t)
			seedAIUser(t, h)
			var providerCalls int
			fakeQuotedVoiceProvider(t, h, tc.body, tc.postErr, &providerCalls)
			if tc.postErr != nil {
				h.deps.DownloadMedia = quotedVoiceDownloader(t, quotedAudioBytes(), new(int))
			} else {
				h.deps.DownloadMedia = quotedVoiceDownloader(t, []byte("plain text"), new(int))
			}
			d := &dispatch.Dispatcher{
				Router: h.router, Credits: h.deps.Credits, DB: h.deps.DB,
				Deduper: ingest.NewDeduper(0, 0, 0), Reply: h.msgr,
				Logger: slog.New(slog.DiscardHandler),
			}
			env := quotedVoiceEnv("rhin-refund-"+tc.name, 2)
			if got := d.Dispatch(context.Background(), env, time.Now()); got != tc.wantResult {
				t.Fatalf("dispatch = %v, want %v", got, tc.wantResult)
			}
			if provider.called != 0 {
				t.Fatalf("AI calls = %d, want 0", provider.called)
			}
			p, err := h.deps.DB.GetProfile(context.Background(), userJID)
			if err != nil || p.AIUsageCount != 0 || p.XP != 0 || p.CommandCount != 0 {
				t.Fatalf("failed turn counted: %+v, %v", p, err)
			}
			var status, reason string
			var refunded int64
			if err := h.deps.DB.QueryRow(`SELECT status, refunded, reason FROM credit_transactions`).Scan(&status, &refunded, &reason); err != nil {
				t.Fatalf("ledger: %v", err)
			}
			if status != "refunded" || refunded != tc.wantRefund || reason != tc.wantReason {
				t.Fatalf("ledger status=%q refunded=%d reason=%q, want refunded/%d/%q", status, refunded, reason, tc.wantRefund, tc.wantReason)
			}
		})
	}
}
