// rhinapi_media_new_test.go — focused regressions for the R8 new explicit
// RhinAPI media/text ops (small parser/happy/ambiguity paths, no network).
package commands

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func TestRhinAPITranscriptRender(t *testing.T) {
	lines := []ytTranscriptLine{
		{Text: "halo semua", Start: "0", Duration: "2.5"},
		{Text: "lanjut", Start: "65.2", Duration: "1"},
		{Text: "dengan stamp", Start: "1:02"},
	}
	out := renderTranscript("Judul", "Kanal", "fallback text", lines)
	for _, want := range []string{"Judul · Kanal", "[00:00] halo semua", "[01:05] lanjut", "[1:02] dengan stamp"} {
		if !strings.Contains(out, want) {
			t.Fatalf("transcript missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "fallback text") {
		t.Fatal("lines present must win over text fallback")
	}
	if !strings.Contains(out, "bukan subtitle resmi") {
		t.Fatalf("transcript must not claim official subtitles:\n%s", out)
	}

	only := renderTranscript("J", "", "cuma teks", nil)
	if !strings.Contains(only, "cuma teks") {
		t.Fatalf("text fallback missing:\n%s", only)
	}
	if renderTranscript("", "", "  ", nil) != "" {
		t.Fatal("empty transcript must return empty string")
	}
}

func TestRhinAPIBabyGenderGate(t *testing.T) {
	for _, ok := range []string{"boy", "girl", "random"} {
		if !babyGenderAllowed(ok) {
			t.Fatalf("gender %q must be allowed", ok)
		}
	}
	for _, bad := range []string{"", "male", "boy girl", "BABY"} {
		if babyGenderAllowed(bad) {
			t.Fatalf("gender %q must be rejected", bad)
		}
	}
}

func TestRhinAPIBabyInputCap(t *testing.T) {
	if err := validateBabyInput(make([]byte, media.MaxMediaToolBytes+1)); err == nil {
		t.Fatal("oversize baby input must be rejected before upload")
	}
	if err := validateBabyInput([]byte("bukan gambar")); err == nil {
		t.Fatal("non-image baby input must be rejected")
	}
	if err := validateBabyInput(nil); err == nil {
		t.Fatal("empty baby input must be rejected")
	}
}

func TestRhinAPIBabyInputErrorsStayUserSafe(t *testing.T) {
	cases := []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"oversize", make([]byte, media.MaxMediaToolBytes+1)},
		{"not-image", []byte("bukan gambar")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateBabyInput(tc.data)
			if err == nil {
				t.Fatal("invalid baby input accepted")
			}
			for _, leak := range []string{"content-type", "unknown format", "byte", "16777217"} {
				if strings.Contains(strings.ToLower(err.Error()), leak) {
					t.Fatalf("validation error leaks %q: %q", leak, err.Error())
				}
			}
			usage := babyInputUsage("pertamanya", err)
			if !strings.HasPrefix(usage.Message, "gambar pertamanya ") {
				t.Fatalf("usage message = %q", usage.Message)
			}
			for _, leak := range []string{"content-type", "unknown format", "byte", "16777217"} {
				if strings.Contains(strings.ToLower(usage.Message), leak) {
					t.Fatalf("usage error leaks %q: %q", leak, usage.Message)
				}
			}
		})
	}
}

func TestRhinAPICanvasStylesUniqueAndPaginated(t *testing.T) {
	if len(canvasStyles) != 16 {
		t.Fatalf("canvasStyles = %d, want 16 approved styles", len(canvasStyles))
	}
	seen := map[string]bool{}
	for _, s := range canvasStyles {
		if seen[s] {
			t.Fatalf("duplicate canvas style %q", s)
		}
		seen[s] = true
	}
	for _, dup := range []string{"triggered", "delete", "blur", "profile", "qc", "iqc", "brat", "ngl"} {
		if seen[dup] {
			t.Fatalf("local-duplicate style %q exposed", dup)
		}
	}
	pages := (len(canvasStyles) + rhinapiPickMaxChoices - 1) / rhinapiPickMaxChoices
	if pages != 1 {
		t.Fatalf("canvas pages = %d, want one full list (max %d rows)", pages, rhinapiPickMaxChoices)
	}
}

func TestRhinAPITextArgBoundsRejectNotTruncate(t *testing.T) {
	if _, _, err := parseThemeTextArgs("tema "+strings.Repeat("a", 101), 512, 100); err == nil {
		t.Fatal("overlong text-effect text must be rejected, not truncated")
	}
	// Specs bounds are runes: 100 multibyte runes (200 bytes) are still valid.
	if theme, text, err := parseThemeTextArgs("https://textpro.me/x-1.html "+strings.Repeat("é", 100), 512, 100); err != nil || theme != "https://textpro.me/x-1.html" || len([]rune(text)) != 100 {
		t.Fatalf("multibyte rune bound rejected = %q %q %v", theme, text, err)
	}
	if _, _, err := parseTranslateArgs("en"); err == nil {
		t.Fatal("translate needs text after target")
	}
	if to, text, err := parseTranslateArgs("EN halo dunia"); err != nil || to != "en" || text != "halo dunia" {
		t.Fatalf("translate parse = %q %q %v", to, text, err)
	}
	if _, _, err := parseTranslateArgs("xx halo"); err == nil {
		t.Fatal("unknown translate target must be rejected")
	}
}

func TestRhinAPINewMediaImageEditHappyAndSendAmbiguity(t *testing.T) {
	h := newMediaToolsHarness(t)
	m := &rhinapiNewMedia{mediaToolsRegistry: h.m}

	cc := h.cc("colorize", ingest.MediaImage, "")
	if err := m.imageEditCmd("colorize", colorizeUsage)(context.Background(), cc); err != nil {
		t.Fatalf("colorize: %v", err)
	}
	if len(h.media.images) != 1 {
		t.Fatalf("colorize images sent = %d, want 1", len(h.media.images))
	}
	if !cc.NoRetry() {
		t.Fatal("work attempt must be marked no-retry")
	}
	if len(h.rhinRequests) != 2 || h.rhinRequests[1].query().Get("style") != "colorize" {
		t.Fatalf("requests = %+v, want tourl then image-edit style=colorize", h.rhinRequests)
	}

	// An ambiguous send failure keeps the real error, flags media/no-retry and
	// never retries or sends a second bubble.
	h2 := newMediaToolsHarness(t)
	m2 := &rhinapiNewMedia{mediaToolsRegistry: h2.m}
	h2.media.sendErr = errors.New("send timeout (ambiguous)")
	cc2 := h2.cc("colorize", ingest.MediaImage, "")
	if err := m2.imageEditCmd("colorize", colorizeUsage)(context.Background(), cc2); err == nil {
		t.Fatal("ambiguous send must return an error")
	}
	if !cc2.NoRetry() || !cc2.MediaFailed() {
		t.Fatalf("ambiguity flags noRetry=%v mediaFailed=%v, want both true", cc2.NoRetry(), cc2.MediaFailed())
	}
	if len(h2.media.images) != 1 {
		t.Fatalf("ambiguous send attempts = %d, want exactly 1", len(h2.media.images))
	}
}

func TestRhinAPICanvasNoArgMenuIsFreeAndOffline(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.m.deps.RhinAPIPicker = NewRhinAPIPicker(h.m.deps)
	m := &rhinapiNewMedia{mediaToolsRegistry: h.m}

	cc := h.cc("canvas", ingest.MediaNone, "")
	err := m.canvasCmd()(context.Background(), cc)
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) || usage.Message != "" {
		t.Fatalf("canvas no-arg = %v, want silent UsageError after menu", err)
	}
	if len(h.rhinRequests) != 0 {
		t.Fatalf("free canvas menu issued %d RhinAPI requests, want 0", len(h.rhinRequests))
	}
	if len(h.msgr.replies) == 0 {
		t.Fatal("canvas menu was not delivered")
	}

	ccLong := h.cc("canvas", ingest.MediaNone, "kiss "+strings.Repeat("é", 201))
	if err := m.canvasCmd()(context.Background(), ccLong); !errors.As(err, &usage) || usage.Message != canvasUsageFor("") {
		t.Fatalf("overlong canvas text = %v, want usage rejection (no truncation)", err)
	}
}

func TestRhinAPITranslateUnavailableHonest(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/ai/translate" {
			return rhinAPIJSONResponse(r, http.StatusServiceUnavailable,
				`{"error":{"code":"upstream_unavailable","message":"circuit open"}}`), nil
		}
		return rhinAPIJSONResponse(r, http.StatusNotFound, `{"error":{"code":"not_found","message":"unexpected route"}}`), nil
	}))
	m := &rhinapiNewMedia{mediaToolsRegistry: h.m}
	cc := h.cc("terjemahkan", ingest.MediaNone, "id how are you")
	err := m.translateCmd()(context.Background(), cc)
	var note *dispatch.FailureNote
	if !errors.As(err, &note) || note.Note != personaOutageNote || strings.Contains(note.Note, "HTTP") || strings.Contains(note.Note, "proses media") {
		t.Fatalf("err = %v, want persona outage FailureNote", err)
	}
	if !cc.MediaFailed() {
		t.Fatal("translate 503 lost its media-failure contract")
	}
	assertNoProviderAttribution(t, note.Note)
}

func TestRhinAPITranslateUpstreamInvalidHonest(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/ai/translate" {
			return rhinAPIJSONResponse(r, http.StatusBadGateway,
				`{"error":{"code":"upstream_invalid","message":"terjemahan upstream identik dengan teks sumber"},"meta":{"request_id":"req-tr","provider":"siputzx"}}`), nil
		}
		return rhinAPIJSONResponse(r, http.StatusNotFound, `{"error":{"code":"not_found","message":"unexpected route"}}`), nil
	}))
	m := &rhinapiNewMedia{mediaToolsRegistry: h.m}
	cc := h.cc("terjemahkan", ingest.MediaNone, "en halo dunia")
	err := m.translateCmd()(context.Background(), cc)
	var note *dispatch.FailureNote
	if !errors.As(err, &note) || !strings.Contains(note.Note, "belum ada terjemahan yang pas") || strings.Contains(note.Note, "HTTP 502") {
		t.Fatalf("err = %v, want honest translate FailureNote", err)
	}
	if !cc.MediaFailed() {
		t.Fatal("translate failure lost its media-failure contract")
	}
	assertNoProviderAttribution(t, note.Note)
	assertNoProviderAttribution(t, note.Error())
}

func TestRhinAPIDetectTextActualMetadataAndDisclaimer(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/ai/detect" {
			return rhinAPIJSONResponse(r, http.StatusOK,
				`{"data":{"mode":"ai-text","status":"ok","verdict":"human","text":"halo dunia","items":[{"label":"ai","score":0.25}]},"meta":{"request_id":"req-detect","provider":"jere"}}`), nil
		}
		return rhinAPIJSONResponse(r, http.StatusNotFound, `{"error":{"code":"not_found","message":"unexpected route"}}`), nil
	}))
	m := &rhinapiNewMedia{mediaToolsRegistry: h.m}
	cc := h.cc("deteksi", ingest.MediaNone, "halo dunia")
	if err := m.detectTextCmd()(context.Background(), cc); err != nil {
		t.Fatalf("deteksi: %v", err)
	}
	if len(h.msgr.replies) != 1 {
		t.Fatalf("detect replies = %d, want 1", len(h.msgr.replies))
	}
	got := h.msgr.replies[0]
	for _, want := range []string{"*Penilaian*: Manusia", "*Skor AI*: 0,25", "> halo dunia", "bukan bukti pasti"} {
		if !strings.Contains(got, want) {
			t.Fatalf("detect reply missing %q:\n%s", want, got)
		}
	}
	if !cc.NoRetry() {
		t.Fatal("detect attempt must be marked no-retry")
	}
}
