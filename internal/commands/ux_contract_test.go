package commands

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
)

func assertResultCTA(t *testing.T, msg *waE2E.Message, label, link string) {
	t.Helper()
	leaf, _ := ingest.UnwrapMessage(msg)
	im := leaf.GetInteractiveMessage()
	if strings.Contains(im.GetBody().GetText(), link) {
		t.Error("link echoed in body")
	}
	for _, btn := range im.GetNativeFlowMessage().GetButtons() {
		if btn.GetName() != "cta_url" {
			continue
		}
		var p map[string]string
		if json.Unmarshal([]byte(btn.GetButtonParamsJSON()), &p) == nil && p["display_text"] == label && p["url"] == link && p["merchant_url"] == link {
			return
		}
	}
	t.Errorf("missing named %q action for expected destination", label)
}

func TestUX3Presentation(t *testing.T) {
	caption := buildDownloadCaption(download.MediaMetadata{Title: "Uji", ViewCount: 5900000, LikeCount: 35000, UploadDate: "20260107"}, download.Platform("youtube"), 102400, "uji.mp4")
	for _, want := range []string{"YouTube", "5.900.000", "35.000", "7 Januari 2026"} {
		if !strings.Contains(caption, want) {
			t.Errorf("caption missing %q: %s", want, caption)
		}
	}
	for _, line := range []string{caption, media.SizeHint(203904, 102400), uiCard("Contoh", uiItem("1. Buka menu")), broadcastUsageHintFor(".")} {
		for _, bad := range []string{"YOUTUBE", "KiB", "byte", "2026-01-07", "- 1. ", "--dry-run"} {
			if strings.Contains(line, bad) {
				t.Errorf("internal or duplicate markup %s", bad)
			}
		}
	}
	if rhinapiInfoWeatherMismatch("yogyakarta", rhinapiInfoData{Location: "Gondokusuman", Fields: rhinapiInfoFields{"kotkab": "Kota Yogyakarta"}}) {
		t.Error("root administrative fields ignored")
	}
	if !rhinapiInfoWeatherMismatch("Yogyakarta", rhinapiInfoData{City: "Bandung"}) {
		t.Error("wrong city admitted")
	}
}
