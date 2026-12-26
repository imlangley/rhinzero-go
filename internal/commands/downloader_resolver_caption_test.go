package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
	"github.com/imlangley/rhinzero-go/internal/wa"
	"go.mau.fi/whatsmeow/types"
)

func TestDownloadCaptionFieldsClampAndControlStrip(t *testing.T) {
	meta := download.MediaMetadata{
		Title: "Judul\x00bersih", Uploader: "@akun", Channel: "channel",
		ViewCount: 1500, LikeCount: 2_000_000, Duration: 3661,
		UploadDate: "20261125", Format: "mp4", FileSize: 2048,
	}
	caption := buildDownloadCaption(meta, download.PlatformTikTok, 0, "video.mp4")
	for _, want := range []string{
		"*TikTok*", "*Judul*: Judul bersih", "*Media*: Video · MP4", "*Kanal*: @akun",
		"*Ditonton*: 1.500", "*Disukai*: 2.000.000", "*Durasi*: 1:01:01",
		"*Diunggah*: 25 November 2026",
	} {
		if !strings.Contains(caption, want) {
			t.Errorf("caption missing %q: %s", want, caption)
		}
	}
	if !strings.HasPrefix(caption, "*TikTok*\n") || strings.Contains(caption, "KiB") {
		t.Fatalf("caption heading not on the shared bold header: %s", caption)
	}
	assertFramedCard(t, "download caption", caption)
	for _, r := range caption {
		if r != '\n' && (r < 32 || r == 127) {
			t.Fatalf("control rune %q in caption", r)
		}
	}
	long := clampDownloadCaption("╭─ *YOUTUBE*\n" + strings.Repeat("x", maxDownloadCaptionRunes+100))
	if len([]rune(long)) > maxDownloadCaptionRunes || !strings.HasSuffix(long, "...") {
		t.Fatalf("clamped caption len=%d suffix=%q", len([]rune(long)), long[len(long)-8:])
	}
	fallback := buildDownloadCaption(download.MediaMetadata{}, download.PlatformPinterest, 1234, "pin.jpg")
	if !strings.Contains(fallback, "Pinterest") || !strings.Contains(fallback, "pin.jpg") || strings.Contains(fallback, "*Ukuran*:") {
		t.Fatalf("metadata-miss caption = %s", fallback)
	}
}

func TestCaptionDateLocalizesValidDates(t *testing.T) {
	for in, want := range map[string]string{
		"20261125":         "25 November 2026",
		"2026-11-25":       "25 November 2026",
		"2026--0-9":        "2026--0-9",
		"2026-11-25T01:02": "25 November 2026",
	} {
		if got := captionDate(in); got != want {
			t.Errorf("captionDate(%q) = %q, want %q", in, got, want)
		}
	}
}

type captionRecordingMedia struct {
	*fakeMedia
	videoCaptions []string
	imageCaptions []string
	audioCaptions []string
	docCaptions   []string
}

func (m *captionRecordingMedia) SendVideo(ctx context.Context, chat, quoted, caption string, data []byte) error {
	m.videoCaptions = append(m.videoCaptions, caption)
	return m.fakeMedia.SendVideo(ctx, chat, quoted, "", data)
}

func (m *captionRecordingMedia) SendImage(ctx context.Context, chat, quoted, caption string, data []byte) error {
	m.imageCaptions = append(m.imageCaptions, caption)
	return m.fakeMedia.SendImage(ctx, chat, quoted, "", data)
}

func (m *captionRecordingMedia) SendAudioCaption(ctx context.Context, chat, quoted, caption string, audio []byte, ptt bool) error {
	m.audioCaptions = append(m.audioCaptions, caption)
	return m.SendAudio(ctx, chat, quoted, audio, ptt)
}

func (m *captionRecordingMedia) SendDocument(_ context.Context, _, _, fileName, mime string, data []byte) error {
	return nil
}

func (m *captionRecordingMedia) SendDocumentCaption(ctx context.Context, chat, quoted, fileName, mime, caption string, data []byte) error {
	m.docCaptions = append(m.docCaptions, caption)
	return nil
}

func withRoutingExec(t *testing.T, exec download.ExecRunner) {
	t.Helper()
	withPassthroughPrepare(t)
	prev := downloadExec
	downloadExec = func() download.ExecRunner { return exec }
	t.Cleanup(func() {
		downloadExec = prev
	})
}

func withTargetPlan(t *testing.T) {
	t.Helper()
	prev := downloadTarget
	downloadTarget = func(ctx context.Context, raw string) (download.Target, error) {
		plan := download.PlanForURL(raw)
		return download.Target{URL: raw, Gallery: plan.Primary == download.ResolverGalleryDL, Plan: plan}, nil
	}
	t.Cleanup(func() { downloadTarget = prev })
}

// routingExec fabricates finished media without any binary or socket and
// records which resolver actually ran.
type routingExec struct {
	ytErr       error
	galleryErr  error
	metadata    string
	sidecar     string
	calls       []string
	args        [][]string
	invocations int
}

func (e *routingExec) Run(ctx context.Context, opts download.ExecOptions) (string, string, error) {
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	e.invocations++
	e.args = append(e.args, append([]string{}, opts.Args...))
	if hasArg(opts.Args, "--filename") {
		e.calls = append(e.calls, "gallery")
		if e.galleryErr != nil {
			return "", "", e.galleryErr
		}
		for _, name := range []string{"item_1.png", "item_2.png"} {
			var buf bytes.Buffer
			img := image.NewRGBA(image.Rect(0, 0, 2, 2))
			img.Set(0, 0, color.RGBA{R: 255, A: 255})
			if err := png.Encode(&buf, img); err != nil {
				return "", "", err
			}
			if err := os.WriteFile(filepath.Join(opts.Dir, name), buf.Bytes(), 0o600); err != nil {
				return "", "", err
			}
		}
		if e.sidecar != "" {
			if err := os.WriteFile(filepath.Join(opts.Dir, "item_1.json"), []byte(e.sidecar), 0o600); err != nil {
				return "", "", err
			}
		}
		return "", "", nil
	}
	e.calls = append(e.calls, "yt")
	if e.ytErr != nil {
		return "", "", e.ytErr
	}
	path := filepath.Join(opts.Dir, "video.mp4")
	payload := append([]byte{0, 0, 0, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}, []byte("video-bytes")...)
	// The fake must emit bytes whose sniffed type matches the plan, because
	// wa.ValidateInlineAudio rejects a video container sent as audio.
	if audioFmt := argValue(opts.Args, "--audio-format"); audioFmt != "" {
		switch audioFmt {
		case "opus":
			path = filepath.Join(opts.Dir, "audio.opus")
			payload = append([]byte("OggS\x00"), append([]byte("OpusHead"), []byte("audio-bytes")...)...)
		case "mp3":
			path = filepath.Join(opts.Dir, "audio.mp3")
			payload = append([]byte("ID3"), []byte("audio-bytes")...)
		default: // m4a
			path = filepath.Join(opts.Dir, "audio.m4a")
			payload = append([]byte{0, 0, 0, 0x18, 'f', 't', 'y', 'p', 'M', '4', 'A', ' '}, []byte("audio-bytes")...)
		}
	}
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		return "", "", err
	}
	if e.metadata != "" {
		info := strings.TrimSuffix(path, filepath.Ext(path)) + ".info.json"
		if err := os.WriteFile(info, []byte(e.metadata), 0o600); err != nil {
			return "", "", err
		}
	}
	return "__RHIN_YTDLP_FILE__:" + path, "", nil
}

const captionMetaJSON = `{"title":"Judul Asli","uploader":"@pembuat","duration":95,"view_count":9000,"like_count":450,"upload_date":"20261126","format":"mp4"}`

func TestVideoCaptionComesFromYtMetadata(t *testing.T) {
	exec := &routingExec{metadata: captionMetaJSON}
	withRoutingExec(t, exec)
	withTargetPlan(t)
	media := &captionRecordingMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}
	if err := d.downloadAndSend(context.Background(), "chat", "", "https://www.youtube.com/watch?v=abc", planVideo); err != nil {
		t.Fatal(err)
	}
	if len(media.videoCaptions) != 1 || !strings.Contains(media.videoCaptions[0], "Judul Asli") ||
		!strings.Contains(media.videoCaptions[0], "9.000") || !strings.Contains(media.videoCaptions[0], "*YouTube*") {
		t.Fatalf("video captions = %q", media.videoCaptions)
	}
	if exec.invocations != 1 || len(exec.args) != 1 {
		t.Fatalf("yt-dlp processes = %d, args = %d, want one", exec.invocations, len(exec.args))
	}
	joined := strings.Join(exec.args[0], " ")
	for _, flag := range []string{"--write-info-json", "--print", "after_move:__RHIN_YTDLP_FILE__:"} {
		if !strings.Contains(joined, flag) {
			t.Errorf("one-process args missing %q: %s", flag, joined)
		}
	}
}

func TestBadInfoJsonStillShipsVerifiedMedia(t *testing.T) {
	exec := &routingExec{metadata: `{"title":"broken"`}
	withRoutingExec(t, exec)
	withTargetPlan(t)
	media := &captionRecordingMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}
	if err := d.downloadAndSend(context.Background(), "chat", "", "https://www.youtube.com/watch?v=abc", planVideo); err != nil {
		t.Fatal(err)
	}
	if len(media.videoCaptions) != 1 || !strings.Contains(media.videoCaptions[0], "*YouTube*") ||
		!strings.Contains(media.videoCaptions[0], "*Judul*: video.mp4") || !strings.Contains(media.videoCaptions[0], "*Media*: Video · MP4") {
		t.Fatalf("fallback caption = %q", media.videoCaptions)
	}
	for _, banned := range []string{"broken", "*Ukuran*", "23 B", "http://", "https://"} {
		if strings.Contains(media.videoCaptions[0], banned) {
			t.Fatalf("fallback caption exposed %q: %q", banned, media.videoCaptions[0])
		}
	}
	if len(media.videos) != 1 || len(media.audios)+len(media.images) != 0 || !bytes.Equal(media.videos[0], append([]byte{0, 0, 0, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}, []byte("video-bytes")...)) {
		t.Fatal("metadata failure must not change the verified video or its send type")
	}
	if exec.invocations != 1 {
		t.Fatalf("yt-dlp processes = %d, want one", exec.invocations)
	}
}

func TestAudioAndDocumentCaptionsReachTheirSendPath(t *testing.T) {
	withRoutingExec(t, &routingExec{metadata: captionMetaJSON})
	withTargetPlan(t)
	audio := &captionRecordingMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: audio, TempDir: t.TempDir()}
	if err := d.downloadAndSend(context.Background(), "chat", "", "https://soundcloud.com/track/abc", planForCommand("play")); err != nil {
		t.Fatal(err)
	}
	if len(audio.audioCaptions) != 1 || !strings.Contains(audio.audioCaptions[0], "*SoundCloud*") {
		t.Fatalf("audio captions = %q / replies = %q", audio.audioCaptions, audio.replies)
	}
	if len(audio.replies) != 0 {
		t.Fatalf("captioned audio duplicated a text stanza: %q", audio.replies)
	}

	doc := &captionRecordingMedia{fakeMedia: &fakeMedia{}}
	d.Media = doc
	if err := d.downloadAndSend(context.Background(), "chat", "", "https://youtube.com/watch?v=abc", planForCommand("ytmp3")); err != nil {
		t.Fatal(err)
	}
	if len(doc.docCaptions) != 1 || !strings.Contains(doc.docCaptions[0], "*YouTube*") {
		t.Fatalf("document captions = %q", doc.docCaptions)
	}
	if len(doc.replies) != 0 {
		t.Fatalf("captioned document duplicated a text stanza: %q", doc.replies)
	}
}

func TestAudioShortlinkUsesResolverBeforeYt(t *testing.T) {
	exec := &routingExec{}
	withRoutingExec(t, exec)
	prev := downloadTarget
	downloadTarget = func(ctx context.Context, raw string) (download.Target, error) {
		if raw != "https://on.soundcloud.com/short" {
			t.Fatalf("unexpected resolve input %q", raw)
		}
		canonical := "https://soundcloud.com/account/track"
		return download.Target{URL: canonical, Plan: download.PlanForURL(canonical)}, nil
	}
	t.Cleanup(func() { downloadTarget = prev })

	media := &captionRecordingMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}
	if err := d.downloadAndSend(context.Background(), "chat", "", "https://on.soundcloud.com/short", planForCommand("play")); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(exec.args[0], " ")
	if !strings.Contains(joined, "https://soundcloud.com/account/track") || strings.Contains(joined, "on.soundcloud.com/short") {
		t.Fatalf("audio shortlink was not expanded before yt-dlp: %s", joined)
	}
	if exec.invocations != 1 {
		t.Fatalf("yt-dlp processes = %d, want one", exec.invocations)
	}
}

func TestGalleryCaptionOnlyOnFirstSequentialItem(t *testing.T) {
	withRoutingExec(t, &routingExec{sidecar: `{"title":"Judul Galeri","uploader":"@galeri","view_count":7}`})
	withTargetPlan(t)
	media := &captionRecordingMedia{fakeMedia: &fakeMedia{}}
	d := &Deps{Media: media, TempDir: t.TempDir()}
	if err := d.downloadAndSend(context.Background(), "chat", "", "https://www.tiktok.com/@a/photo/1", planVideo); err != nil {
		t.Fatal(err)
	}
	if len(media.imageCaptions) != 2 {
		t.Fatalf("sequential images = %d, want 2", len(media.imageCaptions))
	}
	for _, want := range []string{"*TikTok*", "*Judul*: Judul Galeri", "*Kanal*: @galeri", "*Ditonton*: 7"} {
		if !strings.Contains(media.imageCaptions[0], want) {
			t.Errorf("first caption missing %q: %s", want, media.imageCaptions[0])
		}
	}
	if strings.TrimSpace(media.imageCaptions[1]) != "" {
		t.Fatalf("caption placement = %q / %q", media.imageCaptions[0], media.imageCaptions[1])
	}
}

type captionAlbum struct {
	*fakeMedia
	captions []string
	result   wa.AlbumResult
	err      error
	calls    int
}

func (a *captionAlbum) SendAlbum(ctx context.Context, to types.JID, sources []wa.AlbumSource) (wa.AlbumResult, error) {
	a.calls++
	for _, source := range sources {
		spec, err := source(ctx)
		if err != nil {
			return a.result, err
		}
		a.captions = append(a.captions, spec.Caption)
	}
	result := a.result
	if a.err == nil {
		result.Sent = len(sources)
	}
	return result, a.err
}

func TestAlbumCaptionOnFirstSourceAndNoReplayAfterPartialSend(t *testing.T) {
	withRoutingExec(t, &routingExec{})
	withTargetPlan(t)
	boom := errors.New("child failed")
	media := &captionAlbum{
		fakeMedia: &fakeMedia{},
		result:    wa.AlbumResult{ParentID: "PARENT", Sent: 1},
		err:       boom,
	}
	d := &Deps{Media: media, TempDir: t.TempDir()}
	err := d.downloadAndSend(context.Background(), "chat", "", "https://www.tiktok.com/@a/photo/1", planVideo)
	if !errors.Is(err, boom) || !errors.Is(err, errAlbumPartial) {
		t.Fatalf("err = %v, want album cause + partial sentinel", err)
	}
	if media.calls != 1 || len(media.captions) != 2 ||
		!strings.Contains(media.captions[0], "TikTok") || media.captions[1] != "" {
		t.Fatalf("album calls=%d captions=%q", media.calls, media.captions)
	}
	if len(media.images) != 0 || len(media.videos) != 0 || len(media.replies) != 0 {
		t.Fatalf("partial album replayed media: images=%d videos=%d replies=%d", len(media.images), len(media.videos), len(media.replies))
	}
}

func TestResolverFallbackAllowedOnlyForTypedTransientCauses(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{download.ErrNoMedia, true},
		{download.ErrAccessChallenge, true},
		{download.ErrRateLimited, false},
		{download.ErrTimeout, true},
		{download.ErrSubprocessFailed, true},
		{download.ErrUnavailable, false},
		{download.ErrFileTooLarge, false},
		{download.ErrUnsupportedURL, false},
		{download.ErrURLRejected, false},
		{download.ErrOutputTruncated, false},
		{context.DeadlineExceeded, false},
		{context.Canceled, false},
		{errAlbumPartial, false},
		{errMediaPartial, false},
		{nil, false},
	} {
		if got := download.IsRetryableError(tc.err); got != tc.want {
			t.Errorf("download.IsRetryableError(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

func TestResolverPrimaryFallbackAndPermanentFailure(t *testing.T) {
	withTargetPlan(t)

	transient := &routingExec{ytErr: download.ErrNoMedia, metadata: captionMetaJSON}
	withRoutingExec(t, transient)
	media := &captionRecordingMedia{fakeMedia: &fakeMedia{}}
	if err := (&Deps{Media: media, TempDir: t.TempDir()}).downloadAndSend(context.Background(), "chat", "", "https://www.tiktok.com/@a/video/1", planVideo); err != nil {
		t.Fatal(err)
	}
	if len(transient.calls) != 2 || transient.calls[0] != "yt" || transient.calls[1] != "gallery" || len(media.imageCaptions) != 2 {
		t.Fatalf("transient fallback calls=%v captions=%d", transient.calls, len(media.imageCaptions))
	}

	permanent := &routingExec{ytErr: download.ErrUnavailable}
	withRoutingExec(t, permanent)
	media = &captionRecordingMedia{fakeMedia: &fakeMedia{}}
	err := (&Deps{Media: media, TempDir: t.TempDir()}).downloadAndSend(context.Background(), "chat", "", "https://www.tiktok.com/@a/video/1", planVideo)
	if !errors.Is(err, download.ErrUnavailable) || len(permanent.calls) != 1 || len(media.images)+len(media.videos) != 0 {
		t.Fatalf("permanent failure err=%v calls=%v", err, permanent.calls)
	}

	reversed := &routingExec{galleryErr: download.ErrNoMedia, metadata: captionMetaJSON}
	withRoutingExec(t, reversed)
	media = &captionRecordingMedia{fakeMedia: &fakeMedia{}}
	if err := (&Deps{Media: media, TempDir: t.TempDir()}).downloadAndSend(context.Background(), "chat", "", "https://www.tiktok.com/@a/photo/1", planVideo); err != nil {
		t.Fatal(err)
	}
	if len(reversed.calls) != 2 || reversed.calls[0] != "gallery" || reversed.calls[1] != "yt" || len(media.videoCaptions) != 1 {
		t.Fatalf("gallery→yt fallback calls=%v videos=%d", reversed.calls, len(media.videoCaptions))
	}
}

func TestUnknownRouteFailsClosed(t *testing.T) {
	exec := &routingExec{metadata: captionMetaJSON}
	withRoutingExec(t, exec)
	withTargetPlan(t)
	media := &captionRecordingMedia{fakeMedia: &fakeMedia{}}
	err := (&Deps{Media: media, TempDir: t.TempDir()}).downloadAndSend(context.Background(), "chat", "", "https://example.com/media", planVideo)
	if !errors.Is(err, download.ErrNoResolver) || len(exec.calls) != 0 || len(media.images)+len(media.videos)+len(media.audios) != 0 {
		t.Fatalf("unknown route err=%v calls=%v", err, exec.calls)
	}
}

type apiResolveCall struct {
	platform download.Platform
	mode     download.MediaMode
	single   bool
	raw      string
}

type fakeAPIResolver struct {
	t      *testing.T
	calls  []apiResolveCall
	result download.APIResult
	err    error
	errs   []error
}

func (f *fakeAPIResolver) Resolve(_ context.Context, raw string, platform download.Platform, mode download.MediaMode, single bool, dir string) (download.APIResult, error) {
	index := len(f.calls)
	f.calls = append(f.calls, apiResolveCall{platform: platform, mode: mode, single: single, raw: raw})
	if index < len(f.errs) && f.errs[index] != nil {
		return download.APIResult{}, f.errs[index]
	}
	if f.err != nil {
		return download.APIResult{}, f.err
	}
	for i := range f.result.Items {
		item := &f.result.Items[i]
		if item.Path == "" {
			item.Path = filepath.Join(dir, fmt.Sprintf("api-item-%d", i+1))
			var data []byte
			if item.Mode == download.ModeVideo {
				data = converterVideoBytes(f.t)
			} else {
				data = apiJPEGBytes(f.t)
			}
			if err := os.WriteFile(item.Path, data, 0o600); err != nil {
				return download.APIResult{}, err
			}
		}
	}
	return f.result, nil
}

func apiJPEGBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func withFakeAPI(t *testing.T, api *fakeAPIResolver) {
	t.Helper()
	prev := newDownloadAPI
	newDownloadAPI = func(*rhinapi.Client) downloadAPIResolver { return api }
	t.Cleanup(func() { newDownloadAPI = prev })
}

func apiResult(meta download.MediaMetadata, items ...download.APIItem) download.APIResult {
	meta.FileSize = 0
	return download.APIResult{Items: items, Metadata: meta}
}

func TestAPIRunAfterBothLocalResolversFail(t *testing.T) {
	withRoutingExec(t, &routingExec{ytErr: download.ErrNoMedia})
	withTargetPlan(t)
	api := &fakeAPIResolver{t: t, result: apiResult(
		download.MediaMetadata{Title: "API Judul", Uploader: "@api", ViewCount: 42},
		download.APIItem{Mode: download.ModeVideo},
	)}
	withFakeAPI(t, api)
	media := &captionRecordingMedia{fakeMedia: &fakeMedia{}}
	if err := (&Deps{Media: media, TempDir: t.TempDir()}).downloadAndSend(context.Background(), "chat", "", "https://www.youtube.com/watch?v=abc", planVideo); err != nil {
		t.Fatal(err)
	}
	if len(api.calls) != 1 || api.calls[0].platform != download.PlatformYouTube || api.calls[0].mode != download.ModeVideo || !api.calls[0].single {
		t.Fatalf("API calls = %+v, want one single-media YouTube resolve", api.calls)
	}
	if len(media.videoCaptions) != 1 || !strings.Contains(media.videoCaptions[0], "API Judul") ||
		!strings.Contains(media.videoCaptions[0], "*YouTube*") || !strings.Contains(media.videoCaptions[0], "*Ditonton*: 42") {
		t.Fatalf("API caption = %q", media.videoCaptions)
	}
}

func TestAPINotCalledOnPermanentOrRateLimitedFailure(t *testing.T) {
	for _, cause := range []error{download.ErrUnavailable, download.ErrRateLimited, download.ErrFileTooLarge} {
		withRoutingExec(t, &routingExec{ytErr: cause})
		withTargetPlan(t)
		api := &fakeAPIResolver{t: t}
		withFakeAPI(t, api)
		media := &captionRecordingMedia{fakeMedia: &fakeMedia{}}
		err := (&Deps{Media: media, TempDir: t.TempDir()}).downloadAndSend(context.Background(), "chat", "", "https://www.youtube.com/watch?v=abc", planVideo)
		if !errors.Is(err, cause) || len(api.calls) != 0 || len(media.videos) != 0 {
			t.Fatalf("cause=%v err=%v API calls=%d", cause, err, len(api.calls))
		}
	}
}

func TestAPINotCalledAfterPartialSequentialSend(t *testing.T) {
	withRoutingExec(t, &routingExec{})
	withTargetPlan(t)
	api := &fakeAPIResolver{t: t}
	withFakeAPI(t, api)
	boom := errors.New("second image failed")
	media := &nthImageFailMedia{captionRecordingMedia: &captionRecordingMedia{fakeMedia: &fakeMedia{}}, failAt: 2, err: boom}
	d := &Deps{Media: media, TempDir: t.TempDir()}
	err := d.downloadAndSend(context.Background(), "chat", "", "https://www.tiktok.com/@a/photo/1", planVideo)
	if !errors.Is(err, boom) || !errors.Is(err, download.ErrMediaPartial) || len(api.calls) != 0 {
		t.Fatalf("err=%v API calls=%d", err, len(api.calls))
	}
}

type nthImageFailMedia struct {
	*captionRecordingMedia
	calls  int
	failAt int
	err    error
}

func (m *nthImageFailMedia) SendImage(ctx context.Context, chat, quoted, caption string, data []byte) error {
	m.calls++
	if m.calls == m.failAt {
		return m.err
	}
	return m.captionRecordingMedia.SendImage(ctx, chat, quoted, caption, data)
}

func TestAPINotCalledForPlatformWithoutEndpoint(t *testing.T) {
	withRoutingExec(t, &routingExec{ytErr: download.ErrNoMedia})
	withTargetPlan(t)
	api := &fakeAPIResolver{t: t}
	withFakeAPI(t, api)
	media := &captionRecordingMedia{fakeMedia: &fakeMedia{}}
	err := (&Deps{Media: media, TempDir: t.TempDir()}).downloadAndSend(context.Background(), "chat", "", "https://soundcloud.com/track/abc", planVideo)
	if !errors.Is(err, download.ErrNoMedia) || len(api.calls) != 0 {
		t.Fatalf("err=%v API calls=%d", err, len(api.calls))
	}
}

func TestAPIMultiItemCaptionOnlyOnFirst(t *testing.T) {
	exec := &routingExec{galleryErr: download.ErrNoMedia, ytErr: download.ErrNoMedia}
	withRoutingExec(t, exec)
	withTargetPlan(t)
	api := &fakeAPIResolver{t: t, result: apiResult(
		download.MediaMetadata{Title: "API Galeri", Uploader: "@api"},
		download.APIItem{Mode: download.ModeImage},
		download.APIItem{Mode: download.ModeImage},
	)}
	withFakeAPI(t, api)
	media := &captionRecordingMedia{fakeMedia: &fakeMedia{}}
	if err := (&Deps{Media: media, TempDir: t.TempDir()}).downloadAndSend(context.Background(), "chat", "", "https://www.tiktok.com/@a/photo/1", planVideo); err != nil {
		t.Fatal(err)
	}
	if len(api.calls) != 1 || len(exec.calls) != 2 || len(media.imageCaptions) != 2 {
		t.Fatalf("API=%+v local=%v captions=%d", api.calls, exec.calls, len(media.imageCaptions))
	}
	if api.calls[0].single {
		t.Fatalf("gallery API call = %+v, want multi-item selection kept", api.calls[0])
	}
	if !strings.Contains(media.imageCaptions[0], "API Galeri") || !strings.Contains(media.imageCaptions[0], "TikTok") || media.imageCaptions[1] != "" {
		t.Fatalf("caption placement = %q / %q", media.imageCaptions[0], media.imageCaptions[1])
	}
}

func TestAPITransientResolveSingleAttempt(t *testing.T) {
	withRoutingExec(t, &routingExec{ytErr: download.ErrNoMedia})
	withTargetPlan(t)
	api := &fakeAPIResolver{
		t:    t,
		errs: []error{fmt.Errorf("download: API fetch: %w", download.ErrAPITransient)},
	}
	withFakeAPI(t, api)
	media := &captionRecordingMedia{fakeMedia: &fakeMedia{}}
	err := (&Deps{Media: media, TempDir: t.TempDir()}).downloadAndSend(context.Background(), "chat", "", "https://www.youtube.com/watch?v=abc", planVideo)
	if !errors.Is(err, download.ErrAPITransient) || len(api.calls) != 1 || len(media.videos) != 0 {
		t.Fatalf("API transient err=%v calls=%d videos=%d, want one call and no send", err, len(api.calls), len(media.videos))
	}
}

func TestAPIFailFastOnRateLimitAndPermanentResolve(t *testing.T) {
	for _, cause := range []error{download.ErrRateLimited, download.ErrAPINoMedia, download.ErrAPIBadResponse} {
		withRoutingExec(t, &routingExec{ytErr: download.ErrNoMedia})
		withTargetPlan(t)
		api := &fakeAPIResolver{t: t, errs: []error{cause}}
		withFakeAPI(t, api)
		media := &captionRecordingMedia{fakeMedia: &fakeMedia{}}
		err := (&Deps{Media: media, TempDir: t.TempDir()}).downloadAndSend(context.Background(), "chat", "", "https://www.youtube.com/watch?v=abc", planVideo)
		if !errors.Is(err, cause) || len(api.calls) != 1 {
			t.Fatalf("cause=%v err=%v API calls=%d, want one call", cause, err, len(api.calls))
		}
	}
}

func TestResolverAlternativeAllowsUnsupportedLocalFallback(t *testing.T) {
	withTargetPlan(t)
	unsupported := fmt.Errorf("%w: photo url", download.ErrUnsupportedURL)

	exec := &routingExec{ytErr: unsupported, metadata: captionMetaJSON}
	withRoutingExec(t, exec)
	media := &captionRecordingMedia{fakeMedia: &fakeMedia{}}
	if err := (&Deps{Media: media, TempDir: t.TempDir()}).downloadAndSend(context.Background(), "chat", "", "https://www.tiktok.com/@a/video/1", planVideo); err != nil {
		t.Fatal(err)
	}
	if len(exec.calls) != 2 || exec.calls[0] != "yt" || exec.calls[1] != "gallery" || len(media.imageCaptions) != 2 {
		t.Fatalf("unsupported fallback calls=%v captions=%d", exec.calls, len(media.imageCaptions))
	}

	reversed := &routingExec{galleryErr: unsupported, metadata: captionMetaJSON}
	withRoutingExec(t, reversed)
	media = &captionRecordingMedia{fakeMedia: &fakeMedia{}}
	if err := (&Deps{Media: media, TempDir: t.TempDir()}).downloadAndSend(context.Background(), "chat", "", "https://www.tiktok.com/@a/photo/1", planVideo); err != nil {
		t.Fatal(err)
	}
	if len(reversed.calls) != 2 || reversed.calls[0] != "gallery" || reversed.calls[1] != "yt" || len(media.videoCaptions) != 1 {
		t.Fatalf("gallery->yt unsupported fallback calls=%v videos=%d", reversed.calls, len(media.videoCaptions))
	}
}

func TestResolverUnsupportedBothLocalNoAPI(t *testing.T) {
	withTargetPlan(t)
	unsupported := fmt.Errorf("%w: photo url", download.ErrUnsupportedURL)
	exec := &routingExec{ytErr: unsupported, galleryErr: unsupported}
	withRoutingExec(t, exec)
	api := &fakeAPIResolver{t: t, result: apiResult(download.MediaMetadata{Title: "API"}, download.APIItem{Mode: download.ModeVideo})}
	withFakeAPI(t, api)
	media := &captionRecordingMedia{fakeMedia: &fakeMedia{}}
	err := (&Deps{Media: media, TempDir: t.TempDir()}).downloadAndSend(context.Background(), "chat", "", "https://www.tiktok.com/@a/video/1", planVideo)
	if !errors.Is(err, download.ErrUnsupportedURL) || len(exec.calls) != 2 || len(api.calls) != 0 {
		t.Fatalf("both unsupported err=%v calls=%v API calls=%d", err, exec.calls, len(api.calls))
	}
	if len(media.images)+len(media.videos) != 0 {
		t.Fatalf("both unsupported sent media: images=%d videos=%d", len(media.images), len(media.videos))
	}
}

func TestResolverAlternativeRefusesJoinedPermanent(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"unsupported alone", fmt.Errorf("run: %w", download.ErrUnsupportedURL), true},
		{"unsupported+unavailable", errors.Join(fmt.Errorf("run: %w", download.ErrUnsupportedURL), download.ErrUnavailable), false},
		{"unsupported+rejected", errors.Join(download.ErrUnsupportedURL, download.ErrURLRejected), false},
		{"unsupported+too large", errors.Join(download.ErrUnsupportedURL, download.ErrFileTooLarge), false},
		{"unsupported+rate", errors.Join(download.ErrUnsupportedURL, download.ErrRateLimited), false},
		{"unsupported+canceled", errors.Join(download.ErrUnsupportedURL, context.Canceled), false},
		{"unsupported+truncated", errors.Join(download.ErrUnsupportedURL, download.ErrOutputTruncated), false},
		{"unsupported+partial", errors.Join(download.ErrUnsupportedURL, errMediaPartial), false},
		{"transient", download.ErrNoMedia, true},
		{"nil", nil, false},
	} {
		if got := resolverAlternativeAllowed(tc.err); got != tc.want {
			t.Errorf("%s: resolverAlternativeAllowed = %v, want %v", tc.name, got, tc.want)
		}
	}
	if download.IsRetryableError(fmt.Errorf("run: %w", download.ErrUnsupportedURL)) {
		t.Error("API gate must stay closed for unsupported URL")
	}
}
