package app

import (
	"net/http"
	"strings"
	"testing"
)

// "ini juga" with a new photo works on that photo even when the model names an
// older result; an exact artifact handle is never swapped for it.
func TestAIWrongRefUsesTheAttachedImage(t *testing.T) {
	for ref, want := range map[string]int{"item:1": 1, "prev": 1, "quote": 1, "artifact:gone": 0} {
		a, _, sent, fake := bridgeProviderApp(t)
		png := bridgePNG(t)
		a.pending.cmdDeps.DownloadMedia = (&bridgeMediaDownload{}).fn(png, "image/png")
		fake.mediaProviderRoutes(png)
		bridgeWireAction(t, a, bridgeActionCall(t, "action_remini", `{"ref":"`+ref+`"}`))
		a.HandleInboundMessage(t.Context(), bridgeImageEvent("ref", passiveUser, passiveUser, "ini jg"))
		if got := len(sent.imageBytes()); got != want {
			t.Errorf("ref %s: images = %d, want %d", ref, got, want)
		}
	}
}

func TestAIVoiceSaysWhenTheServiceIsBusy(t *testing.T) {
	a, replies, _, fake := bridgeProviderApp(t)
	fake.serve = func(req *http.Request, _ []byte) *http.Response {
		return bridgeHTTPResponse(req, http.StatusTooManyRequests, "application/json",
			[]byte(`{"ok":false,"error":{"code":"rate_limited","message":"x","retryable":true}}`))
	}
	bridgeWireAction(t, a, bridgeActionCall(t, "action_voice", `{"msg":"halo apa kabar"}`))
	a.HandleInboundMessage(t.Context(), dmEvent("busy", passiveUser, passiveUser, "balas pake suara"))
	if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], "lagi rame") {
		t.Fatalf("replies = %q", replies.texts)
	}
}
