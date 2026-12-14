package commands

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// The provider/CLI remains fake; the registered alias, dispatcher, handler,
// response parser, send evidence and credit transaction are real.
type aliasEffectMedia struct{ fakeMedia }

func (m *aliasEffectMedia) SendImage(ctx context.Context, chat, quote, caption string, data []byte) error {
	if err := m.fakeMedia.SendImage(ctx, chat, quote, caption, data); err != nil {
		return err
	}
	dispatch.RecordEffect(ctx)
	return nil
}

func (m *aliasEffectMedia) SendVideo(ctx context.Context, chat, quote, caption string, data []byte) error {
	if err := m.fakeMedia.SendVideo(ctx, chat, quote, caption, data); err != nil {
		return err
	}
	dispatch.RecordEffect(ctx)
	return nil
}

func (m *aliasEffectMedia) SendAudio(ctx context.Context, chat, quote string, data []byte, ptt bool) error {
	if err := m.fakeMedia.SendAudio(ctx, chat, quote, data, ptt); err != nil {
		return err
	}
	dispatch.RecordEffect(ctx)
	return nil
}

func TestAIParityMediaAliasDispatchMatrix(t *testing.T) {
	for _, tc := range []struct {
		aliases, output string
		kind            ingest.MediaKind
		cost            int64
	}{
		{"remini hd", "image", ingest.MediaImage, 8},
		{"removebg", "image", ingest.MediaImage, 8},
		{"rbg rmbg", "image", ingest.MediaImage, 1},
		{"objectdetection", "image", ingest.MediaImage, 5},
		{"img2prompt tomprompt imgtoprompt imagetoprompt image2prompt", "text", ingest.MediaImage, 1},
		{"transcribe audio2text audio2txt", "text", ingest.MediaAudio, 5},
		{"whatmusic", "text", ingest.MediaAudio, 5},
		{"musixsearch searchmusic searchsong musicrecognition", "text", ingest.MediaAudio, 1},
		{"vhd videoenhance videohd enhancevideo vidhd hdvid hdvideo videoenhancer upscalevideo videoupscale jernihkanvideo jernihinvideo", "video", ingest.MediaVideo, 20},
	} {
		for _, alias := range strings.Fields(tc.aliases) {
			t.Run(alias, func(t *testing.T) {
				h := newHarness(t)
				mh := newMediaToolsHarness(t)
				media := &aliasEffectMedia{}
				mh.m.deps.Media = media
				reg := dispatch.NewRegistry()
				if err := registerMediaToolsSpecs(reg, mh.m); err != nil {
					t.Fatal(err)
				}
				d := &dispatch.Dispatcher{Router: reg.Freeze(), DB: h.deps.DB, Credits: h.deps.Credits,
					Reply: h.msgr, Deduper: ingest.NewDeduper(0, 0, 0)}
				if _, err := h.deps.DB.GetOrCreateProfile(context.Background(), userJID, "fixture"); err != nil {
					t.Fatal(err)
				}
				if err := h.deps.DB.AddCredits(context.Background(), userJID, 100); err != nil {
					t.Fatal(err)
				}
				env := converterEnvelope(alias, tc.kind, nil, "")
				if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
					t.Fatalf("dispatch=%v", got)
				}
				var trigger, status string
				var cost int64
				if err := h.deps.DB.QueryRow(`SELECT command, cost, status FROM credit_transactions`).Scan(&trigger, &cost, &status); err != nil || trigger != alias || cost != tc.cost || status != "committed" {
					t.Fatalf("ledger=%s/%d/%s err=%v", trigger, cost, status, err)
				}
				images, videos, texts := len(media.images), len(media.videos), len(h.msgr.replies)
				if (tc.output == "image" && (images != 1 || texts != 0)) ||
					(tc.output == "video" && (videos != 1 || texts != 0)) ||
					(tc.output == "text" && (texts != 1 || images+videos != 0)) {
					t.Fatalf("output images=%d videos=%d texts=%v", images, videos, h.msgr.replies)
				}
				if mh.downloads != 1 {
					t.Fatalf("downloads=%d", mh.downloads)
				}
				before := mh.gets + len(mh.postBodies)
				if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultDuplicate || before != mh.gets+len(mh.postBodies) {
					t.Fatal("redelivery replayed provider work")
				}
			})
		}
	}
}

func TestAIParityVoiceAliasDispatchMatrix(t *testing.T) {
	h := newHarness(t)
	media := &aliasEffectMedia{}
	h.deps.Media = media
	voices := ResolveVoices(nil)
	var requested url.Values
	reg := dispatch.NewRegistry()
	if err := RegisterVoiceCommands(reg, h.deps, VoiceOptions{Voices: voices,
		Fetch: func(_ context.Context, raw string, _ int) ([]byte, error) {
			u, err := url.Parse(raw)
			if err != nil {
				return nil, err
			}
			requested = u.Query()
			return sampleMP3, nil
		}}); err != nil {
		t.Fatal(err)
	}
	d := &dispatch.Dispatcher{Router: reg.Freeze(), DB: h.deps.DB, Credits: h.deps.Credits,
		Reply: h.msgr, Deduper: ingest.NewDeduper(0, 0, 0)}
	if _, err := h.deps.DB.GetOrCreateProfile(context.Background(), userJID, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := h.deps.DB.AddCredits(context.Background(), userJID, 1000); err != nil {
		t.Fatal(err)
	}
	type voiceCase struct{ alias, args, voice string }
	var cases []voiceCase
	for _, voice := range voices {
		cases = append(cases, voiceCase{strings.ToLower(voice), "halo dunia", voice})
	}
	for _, alias := range []string{"voice", "tts", "vn"} {
		cases = append(cases, voiceCase{alias, voices[0] + " halo dunia", voices[0]})
	}
	cases = append(cases, voiceCase{"elevenlabs", voices[0] + "|halo dunia", voices[0]})
	for _, tc := range cases {
		t.Run(tc.alias, func(t *testing.T) {
			env := converterEnvelope(tc.alias, ingest.MediaNone, nil, tc.args)
			before := len(media.audios)
			if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultOK {
				t.Fatalf("dispatch=%v", got)
			}
			if len(media.audios) != before+1 || media.ptts != 0 || requested.Get("voice") != tc.voice || requested.Get("text") != "halo dunia" {
				t.Fatalf("audio=%d ptts=%d voice=%s text=%s", len(media.audios), media.ptts, requested.Get("voice"), requested.Get("text"))
			}
			var trigger, status string
			var cost int64
			if err := h.deps.DB.QueryRow(`SELECT command, cost, status FROM credit_transactions ORDER BY rowid DESC LIMIT 1`).Scan(&trigger, &cost, &status); err != nil || trigger != tc.alias || cost != 8 || status != "committed" {
				t.Fatalf("voice lease=%s/%d/%s err=%v", trigger, cost, status, err)
			}
			if got := d.Dispatch(context.Background(), env, time.Now()); got != dispatch.ResultDuplicate || len(media.audios) != before+1 {
				t.Fatal("redelivery replayed voice synthesis")
			}
		})
	}
}
