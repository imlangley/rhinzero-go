package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/rhinapi"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// A generated picture carries the AI's own line, never the prompt it wrote.
func TestAIImageCaptionIsRhinsLineNotThePrompt(t *testing.T) {
	const prompt = "manhwa style woman, city lights, no watermark"
	for name, tc := range map[string]struct{ tool, args, want string }{
		"the AI's line":   {"action_text2img", `{"args":"` + prompt + `","msg":"nih, kece kan"}`, "nih, kece kan"},
		"no line":         {"action_text2img", `{"args":"` + prompt + `"}`, "nih, udah jadi"},
		"prompt repeated": {"action_text2img", `{"args":"` + prompt + `","msg":"` + prompt + `"}`, "nih, udah jadi"},
		"edited picture":  {"action_imageedit", `{"prompt":"make anime"}`, "nih, udah gua edit"},
	} {
		t.Run(name, func(t *testing.T) {
			a, replies := e2eApp(t)
			sent := &bridgeSentMedia{}
			a.pending.cmdDeps.Media = sent
			a.pending.cmdDeps.ImageEditP = &bridgeImageProvider{data: bridgePNG(t)}
			a.pending.cmdDeps.DownloadMedia = func(context.Context, ingest.Envelope) ([]byte, string, error) {
				return bridgePNG(t), "image/png", nil
			}
			bridgeWireAction(t, a, bridgeActionCall(t, tc.tool, tc.args))
			event := dmEvent("caption", passiveChat, passiveUser, "bikin gambar cewe")
			if tc.tool == "action_imageedit" {
				event = bridgeImageEvent("caption", passiveChat, passiveUser, "edit gambar ini")
			}
			bridgeDispatch(t, a, event)
			if got := sent.captionsCopy(); len(got) != 1 || got[0] != tc.want {
				t.Fatalf("captions = %q, want %q", got, tc.want)
			}
			if len(replies.texts) != 0 {
				t.Fatalf("extra text = %q", replies.texts)
			}
		})
	}
}

// A failed picture says what went wrong once, not the general AI outage line.
func TestAIImageFailureNamesTheReason(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"timeout": {fmt.Errorf("provider: %w", context.DeadlineExceeded), "kelamaan"},
		"busy":    {&rhinapi.Error{Status: 429}, "lagi rame"},
		"refused": {&rhinapi.Error{Status: 400}, "ga bisa gua bikin"},
		"other":   {errors.New("provider: secret detail"), "gagal jadi"},
	} {
		t.Run(name, func(t *testing.T) {
			a, replies, _ := bridgeApp(t)
			a.pending.cmdDeps.ImageEditP = &bridgeImageProvider{err: tc.err}
			bridgeWireAction(t, a, bridgeActionCall(t, "action_text2img", `{"args":"cat"}`))
			a.HandleInboundMessage(t.Context(), dmEvent("fail", passiveChat, passiveUser, "bikin gambar kucing"))
			if len(replies.texts) != 1 || !strings.Contains(replies.texts[0], tc.want) || strings.Contains(replies.texts[0], "secret") {
				t.Fatalf("replies = %q, want one with %q", replies.texts, tc.want)
			}
		})
	}
}
