// rhinapi_upload_test.go — uploader + .setdata audio integration with the
// shared RhinAPI tools.tourl service. All service calls are fake transports;
// result URLs use public literal IPs so the existing public-URL guards never
// perform live DNS.
package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	aitools "github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func rhinAPIUploadJSON(rawURL, provider string) string {
	return fmt.Sprintf(
		`{"data":{"url":%q,"filename":"f.png","size":3},"meta":{"request_id":"req-upload","provider":%q,"attempts":1,"cached":false,"latency_ms":1}}`,
		rawURL, provider)
}

func TestRhinAPIUploadAliasesUseSharedTourlAndShowActualProvider(t *testing.T) {
	cases := []struct {
		command        string
		provider       string
		actualProvider string
		rawURL         string
	}{
		{"tourl", "termaicdn", "tmpfiles", "https://93.184.216.34/tourl.png"},
		{"termaicdn", "termaicdn", "tmpfiles", "https://93.184.216.34/termaicdn.png"},
		{"upload", "termaicdn", "tmpfiles", "https://93.184.216.34/upload.png"},
		{"cdn", "termaicdn", "tmpfiles", "https://93.184.216.34/cdn.png"},
		{"catbox", "catbox", "catbox", "https://93.184.216.34/catbox.png"},
		{"tmpfile", "tmpfiles", "tmpfiles", "https://93.184.216.34/tmpfile.png"},
		{"tmpfiles", "tmpfiles", "tmpfiles", "https://93.184.216.34/tmpfiles.png"},
	}
	for _, tc := range cases {
		t.Run(tc.command, func(t *testing.T) {
			u, _, msgr := newTestUtilDeps(t)
			u.deps.Env = nil // no TERMAI_CDN_KEY/XTERM_API_KEY gate
			u.ud.fetchPostForm = func(context.Context, string, *formBody) ([]byte, error) {
				t.Error("legacy multipart uploader must not be called")
				return nil, errors.New("legacy")
			}
			mediaBytes := []byte("raw-media-" + tc.command)
			u.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
				return mediaBytes, "image/png", nil
			}
			var calls int
			u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != http.MethodPost || r.URL.Path != "/v1/tools/tourl" || r.URL.RawQuery != "" {
					t.Errorf("upload request = %s %s?%s, want POST /v1/tools/tourl without query", r.Method, r.URL.Path, r.URL.RawQuery)
				}
				if got := r.Header.Get("Content-Type"); got != "application/octet-stream" {
					t.Errorf("Content-Type = %q, want application/octet-stream", got)
				}
				if got := r.Header.Get("Authorization"); got != "Bearer synthetic-rhinapi-key" {
					t.Errorf("Authorization = %q, want RhinAPI bearer", got)
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read upload body: %v", err)
				}
				if !bytes.Equal(body, mediaBytes) {
					t.Errorf("uploaded body = %q, want raw media bytes %q", body, mediaBytes)
				}
				return rhinAPIJSONResponse(r, http.StatusOK, rhinAPIUploadJSON(tc.rawURL, tc.actualProvider)), nil
			}))
			env := ingest.Envelope{ChatJID: "c", Command: tc.command, Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"}}
			cc := &dispatch.CommandContext{Envelope: env, Reply: msgr}
			if err := u.uploadCmd(tc.provider)(context.Background(), cc); err != nil {
				t.Fatalf("%s upload: %v", tc.command, err)
			}
			if calls != 1 {
				t.Fatalf("service calls = %d, want 1", calls)
			}
			if cc.MediaFailed() {
				t.Fatal("successful upload marked media failed")
			}
			if len(msgr.sent) != 1 || len(msgr.replies) != 0 {
				t.Fatal("want exactly one native action")
			}
			out := msgr.sent[0].GetInteractiveMessage().GetBody().GetText()
			assertResultCTA(t, msgr.sent[0], "Buka Media", tc.rawURL)
			for _, banned := range []string{"provider", "penyedia", "provider:"} {
				if strings.Contains(strings.ToLower(out), strings.ToLower(banned)) {
					t.Fatalf("reply %q leaked provider attribution %q", out, banned)
				}
			}
		})
	}
}

func TestRhinAPIUploadUnconfiguredUsageError(t *testing.T) {
	if _, err := rhinAPIUpload(context.Background(), nil, []byte("x")); !isUsageErr(err, "fitur upload") {
		t.Fatalf("nil deps upload err = %v, want shared UsageError", err)
	}
	for _, provider := range []string{"termaicdn", "catbox", "tmpfiles"} {
		t.Run(provider, func(t *testing.T) {
			u, _, msgr := newTestUtilDeps(t)
			calls := 0
			u.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
				calls++
				return []byte("fixture"), "image/png", nil
			}
			env := ingest.Envelope{ChatJID: "c", Command: provider, Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"}}
			cc := &dispatch.CommandContext{Envelope: env, Reply: msgr}
			err := u.uploadCmd(provider)(context.Background(), cc)
			var usage *dispatch.UsageError
			if !errors.As(err, &usage) || !strings.Contains(usage.Message, "fitur upload") {
				t.Fatalf("unconfigured %s err = %v, want shared UsageError", provider, err)
			}
			if calls != 0 || cc.MediaFailed() || len(msgr.replies) != 0 {
				t.Fatalf("unconfigured upload did work: calls=%d failed=%v replies=%v", calls, cc.MediaFailed(), msgr.replies)
			}
		})
	}
}

func TestRhinAPIUploadOversizeRejectedBeforePOST(t *testing.T) {
	u, _, _ := newTestUtilDeps(t)
	calls := 0
	u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return rhinAPIJSONResponse(r, http.StatusOK, rhinAPIUploadJSON("https://93.184.216.34/x.png", "catbox")), nil
	}))
	_, err := rhinAPIUpload(context.Background(), u.deps, make([]byte, uploadServiceMaxInput+1))
	var size *media.SizeError
	if !errors.As(err, &size) || size.Cap != uploadServiceMaxInput {
		t.Fatalf("oversize err = %v, want SizeError cap %d", err, uploadServiceMaxInput)
	}
	if strings.Contains(size.Hint(), "MiB") || !strings.Contains(size.Hint(), "kompres") {
		t.Fatalf("oversize hint = %q, want actionable guidance", size.Hint())
	}
	if calls != 0 {
		t.Fatalf("oversize made %d HTTP calls, want 0", calls)
	}

	// The service cap is 64 MiB, not the legacy 16 MiB multipart global.
	seventeenMiB := make([]byte, 17<<20)
	var gotLen int
	u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		body, _ := io.ReadAll(r.Body)
		gotLen = len(body)
		return rhinAPIJSONResponse(r, http.StatusOK, rhinAPIUploadJSON("https://93.184.216.34/x.png", "catbox")), nil
	}))
	if _, err := rhinAPIUpload(context.Background(), u.deps, seventeenMiB); err != nil {
		t.Fatalf("17 MiB upload rejected by legacy global cap: %v", err)
	}
	if calls != 1 || gotLen != len(seventeenMiB) {
		t.Fatalf("17 MiB upload calls=%d bodyLen=%d, want 1 POST with %d bytes", calls, gotLen, len(seventeenMiB))
	}
}

func TestRhinAPIUploadTypedErrorsStopOnePOST(t *testing.T) {
	cases := []struct {
		name          string
		status        int
		body          string
		wantCode      string
		wantRetryable bool
		wantOutcome   bool
	}{
		{
			name: "quota", status: http.StatusTooManyRequests,
			body:     `{"error":{"code":"rate_limited","message":"SECRET","retryable":true},"meta":{"request_id":"r"}}`,
			wantCode: "rate_limited", wantRetryable: true, wantOutcome: false,
		},
		{
			name: "ambiguous", status: http.StatusServiceUnavailable,
			body:     `{"error":{"code":"upstream_unavailable","message":"SECRET","retryable":false,"outcome_unknown":true},"meta":{"request_id":"r"}}`,
			wantCode: "upstream_unavailable", wantRetryable: false, wantOutcome: true,
		},
		{
			name: "output cap", status: http.StatusOK,
			body:          strings.Repeat("x", uploadServiceMaxOutput+1),
			wantCode:      "response_too_large",
			wantRetryable: false, wantOutcome: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u, _, msgr := newTestUtilDeps(t)
			calls := 0
			u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				return rhinAPIJSONResponse(r, tc.status, tc.body), nil
			}))
			env := ingest.Envelope{ChatJID: "c", Command: "catbox", Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"}}
			cc := &dispatch.CommandContext{Envelope: env, Reply: msgr}
			err := u.uploadCmd("catbox")(context.Background(), cc)
			var apiErr *rhinapi.Error
			if !errors.As(err, &apiErr) || apiErr.Status != tc.status || apiErr.Code != tc.wantCode ||
				apiErr.Retryable != tc.wantRetryable || apiErr.OutcomeUnknown != tc.wantOutcome {
				t.Fatalf("err = %v, want *rhinapi.Error status=%d code=%q retryable=%t outcome_unknown=%t",
					err, tc.status, tc.wantCode, tc.wantRetryable, tc.wantOutcome)
			}
			if calls != 1 {
				t.Fatalf("service calls = %d, want 1 (no retry/fallback)", calls)
			}
			if !cc.MediaFailed() || len(msgr.replies) != 0 {
				t.Fatalf("failed upload failed=%v replies=%v, want media failure and no reply", cc.MediaFailed(), msgr.replies)
			}
		})
	}
}

func TestRhinAPIUploadBadResultURLTerminalNoRetry(t *testing.T) {
	cases := []struct {
		name        string
		rawURL      string
		wantPrivate bool
	}{
		{"non-https", "http://93.184.216.34/x.png", false},
		{"private", "https://127.0.0.1/x.png", true},
		{"empty", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u, _, msgr := newTestUtilDeps(t)
			calls := 0
			u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				return rhinAPIJSONResponse(r, http.StatusOK, rhinAPIUploadJSON(tc.rawURL, "catbox")), nil
			}))
			env := ingest.Envelope{ChatJID: "c", Command: "tourl", Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"}}
			cc := &dispatch.CommandContext{Envelope: env, Reply: msgr}
			err := u.uploadCmd("termaicdn")(context.Background(), cc)
			if err == nil {
				t.Fatal("bad result URL must be rejected")
			}
			var usage *dispatch.UsageError
			if errors.As(err, &usage) {
				t.Fatalf("bad result URL masked as UsageError: %v", err)
			}
			if tc.wantPrivate && !errors.Is(err, aitools.ErrPrivateAddress) {
				t.Fatalf("private result err = %v, want preserved ErrPrivateAddress cause", err)
			}
			if calls != 1 {
				t.Fatalf("service calls = %d, want 1 (no retry after validation failure)", calls)
			}
			if len(msgr.replies) != 0 {
				t.Fatalf("bad result URL rendered replies: %v", msgr.replies)
			}
		})
	}
}

func TestRhinAPIUploadCanceledContextPreservesCause(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	calls := 0
	u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return nil, r.Context().Err()
	}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	env := ingest.Envelope{ChatJID: "c", Command: "catbox", Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"}}
	cc := &dispatch.CommandContext{Envelope: env, Reply: msgr}
	err := u.uploadCmd("catbox")(ctx, cc)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled upload err = %v, want errors.Is context.Canceled", err)
	}
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || !apiErr.OutcomeUnknown {
		t.Fatalf("canceled upload err = %v, want preserved *rhinapi.Error with OutcomeUnknown", err)
	}
	if calls > 1 || len(msgr.replies) != 0 {
		t.Fatalf("canceled upload calls=%d replies=%v, want <=1 call and no reply", calls, msgr.replies)
	}
}

func TestRhinAPIUploadStagingWrapperReturnsActualURL(t *testing.T) {
	u, _, _ := newTestUtilDeps(t)
	calls := 0
	const wantURL = "https://93.184.216.34/staged.png"
	u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return rhinAPIJSONResponse(r, http.StatusOK, rhinAPIUploadJSON(wantURL, "tmpfiles")), nil
	}))
	got, err := u.upload(context.Background(), "termaicdn", []byte("bytes"), "image/png")
	if err != nil || got != wantURL {
		t.Fatalf("staging upload = (%q, %v), want exact URL %q without provider suffix", got, err, wantURL)
	}
	if calls != 1 {
		t.Fatalf("staging service calls = %d, want 1", calls)
	}
}

func TestRhinAPIUploadSetDataAudioProviderDurability(t *testing.T) {
	for _, tc := range []struct {
		name       string
		provider   string
		wantStored bool
	}{
		{"catbox persists", "catbox", true},
		{"tmpfiles rejected", "tmpfiles", false},
		{"irengcloud rejected", "irengcloud", false},
		{"unknown rejected", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newAudioDataHarness(t)
			var calls int
			var gotBody []byte
			const uploadURL = "https://93.184.216.34/uploaded.mp3"
			h.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != http.MethodPost || r.URL.Path != "/v1/tools/tourl" {
					t.Errorf("audio upload request = %s %s, want POST /v1/tools/tourl", r.Method, r.URL.Path)
				}
				gotBody, _ = io.ReadAll(r.Body)
				return rhinAPIJSONResponse(r, http.StatusOK, rhinAPIUploadJSON(uploadURL, tc.provider)), nil
			}))
			h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
				return []byte("OggS-opus"), "audio/ogg", nil
			}
			a := newAudioDataRegistry(h.deps)
			a.convertMP3 = h.audio.convertMP3
			raw := &waE2E.Message{AudioMessage: &waE2E.AudioMessage{Mimetype: proto.String("audio/ogg")}}
			env := audioEnv("audio leave", quotedAudio(ingest.MediaVoiceNote, "audio/ogg", raw))
			cc := &dispatch.CommandContext{Envelope: env, Reply: h.msgr, IsOwner: true}
			err := a.setDataCmd()(context.Background(), cc)
			if calls != 1 {
				t.Fatalf("audio upload calls = %d, want 1 (no retry after provider result)", calls)
			}
			if !bytes.Equal(gotBody, []byte("ID3\x04\x00\x00\x00\x00\x00\x00")) {
				t.Fatalf("uploaded audio body = %q, want converted MP3 bytes", gotBody)
			}
			got, dbErr := h.db.ListAudioURLs(context.Background(), store.LeaveAudioList)
			if dbErr != nil {
				t.Fatalf("list audio: %v", dbErr)
			}
			if tc.wantStored {
				if err != nil {
					t.Fatalf("catbox setdata: %v", err)
				}
				if len(got) != 1 || got[0] != uploadURL {
					t.Fatalf("stored = %v, want [%s]", got, uploadURL)
				}
				if len(h.msgr.sent) != 1 {
					t.Fatal("missing audio receipt")
				}
				assertResultCTA(t, h.msgr.sent[0], "Buka Audio", uploadURL)
			} else {
				if err == nil {
					t.Fatal("non-durable provider result must be rejected")
				}
				if len(got) != 0 {
					t.Fatalf("non-durable provider persisted %v", got)
				}
				if len(h.msgr.replies) != 0 {
					t.Fatalf("non-durable provider replied %v", h.msgr.replies)
				}
			}
		})
	}

	t.Run("injected seam cannot bypass durability", func(t *testing.T) {
		h := newAudioDataHarness(t)
		h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
			return []byte("OggS-opus"), "audio/ogg", nil
		}
		seamCalls := 0
		h.audio.upload = func(context.Context, []byte) (uploadResult, error) {
			seamCalls++
			return uploadResult{URL: "https://93.184.216.34/x.mp3", Provider: "tmpfiles"}, nil
		}
		raw := &waE2E.Message{AudioMessage: &waE2E.AudioMessage{Mimetype: proto.String("audio/ogg")}}
		env := audioEnv("audio leave", quotedAudio(ingest.MediaVoiceNote, "audio/ogg", raw))
		if result := h.dispatch(env); result != dispatch.ResultFailed {
			t.Fatalf("result = %v, want failed", result)
		}
		if seamCalls != 1 {
			t.Fatalf("upload seam calls = %d, want 1", seamCalls)
		}
		got, err := h.db.ListAudioURLs(context.Background(), store.LeaveAudioList)
		if err != nil || len(got) != 0 {
			t.Fatalf("stored = %v, err = %v, want empty", got, err)
		}
	})

	t.Run("validation failure after upload is terminal", func(t *testing.T) {
		h := newAudioDataHarness(t)
		h.deps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
			return []byte("OggS-opus"), "audio/ogg", nil
		}
		seamCalls := 0
		h.audio.upload = func(context.Context, []byte) (uploadResult, error) {
			seamCalls++
			return uploadResult{URL: "https://93.184.216.34/x.mp3", Provider: "catbox"}, nil
		}
		h.audio.validateURL = func(context.Context, string) error { return errors.New("blocked") }
		raw := &waE2E.Message{AudioMessage: &waE2E.AudioMessage{Mimetype: proto.String("audio/ogg")}}
		env := audioEnv("audio leave", quotedAudio(ingest.MediaVoiceNote, "audio/ogg", raw))
		if result := h.dispatch(env); result != dispatch.ResultFailed {
			t.Fatalf("result = %v, want failed", result)
		}
		if seamCalls != 1 {
			t.Fatalf("upload seam calls = %d, want 1 (no retry after validation failure)", seamCalls)
		}
		got, err := h.db.ListAudioURLs(context.Background(), store.LeaveAudioList)
		if err != nil || len(got) != 0 {
			t.Fatalf("stored = %v, err = %v, want empty", got, err)
		}
	})
}
