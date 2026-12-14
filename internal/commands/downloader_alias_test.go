package commands

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// fakeDownloadExec is a download.ExecRunner that fabricates the output file the
// real YTDLPRunner/GalleryDLRunner would locate, so the production runner and
// its arg builders run for real without any network or external binary. It
// records every invocation's args for assertions.
type fakeDownloadExec struct {
	mu    sync.Mutex
	calls [][]string
	bins  []string
	// size, when > 0, makes the fabricated output file exactly this many bytes
	// (used to exercise the caller's RAM cap).
	size int
	// failNext makes the next N download calls fail like a generic subprocess
	// error, so a test can exercise the one transport recovery.
	failNext int
	// metadata, when set, is returned by the metadata-only yt-dlp invocation.
	// It is not a download call and must not pollute recorded args.
	metadata string
}

func (f *fakeDownloadExec) Run(_ context.Context, opts download.ExecOptions) (string, string, error) {
	if hasArg(opts.Args, "--dump-single-json") {
		if f.metadata == "" {
			return "", "", errors.New("download fixture has no metadata response")
		}
		return f.metadata, "", nil
	}
	f.mu.Lock()
	f.calls = append(f.calls, append([]string{}, opts.Args...))
	f.bins = append(f.bins, opts.Binary)
	size := f.size
	fail := f.failNext > 0
	if fail {
		f.failNext--
	}
	f.mu.Unlock()
	if fail {
		return "", "", download.ErrSubprocessFailed
	}

	if opts.Dir == "" {
		return "", "", errors.New("download test fake requires an isolated output directory")
	}
	prefix := "__RHIN_YTDLP_FILE__:"
	ext := mediaExtForArgs(opts.Args)
	if hasArg(opts.Args, "--filename") { // gallery-dl
		prefix = "__RHIN_GALLERY_DL_FILE__:"
		ext = ".jpg"
	}
	path := filepath.Join(opts.Dir, "media"+ext)
	payload := []byte("media-bytes")
	switch ext {
	case ".jpg":
		var encoded bytes.Buffer
		if err := png.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
			return "", "", err
		}
		payload = encoded.Bytes()
	case ".mp4":
		payload = append([]byte{0, 0, 0, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}, payload...)
	case ".m4a":
		// The M4A brand sniffs as audio/mp4 so wa.ValidateInlineAudio accepts it.
		payload = append([]byte{0, 0, 0, 0x18, 'f', 't', 'y', 'p', 'M', '4', 'A', ' '}, payload...)
	case ".opus":
		// PTT preflight needs real Ogg Opus framing, not a bare Ogg header.
		payload = append([]byte("OggS\x00"), append([]byte("OpusHead"), payload...)...)
	case ".mp3":
		payload = append([]byte("ID3"), payload...)
	}
	if size > 0 {
		// Sparse: exercise the cap without allocating the file in RAM.
		head := payload[:min(len(payload), 16)]
		if err := os.WriteFile(path, head, 0o600); err != nil {
			return "", "", err
		}
		if err := os.Truncate(path, int64(size)); err != nil {
			return "", "", err
		}
		return prefix + path + "\n", "", nil
	}
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		return "", "", err
	}
	return prefix + path + "\n", "", nil
}

func (f *fakeDownloadExec) lastArgs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		return nil
	}
	return f.calls[len(f.calls)-1]
}

func hasArg(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

func argValue(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// mediaExtForArgs derives the produced file extension from the audio/merge
// flags so the bytes on disk carry the shape the runner asked for.
func mediaExtForArgs(args []string) string {
	if fmt := argValue(args, "--audio-format"); fmt != "" {
		return "." + fmt
	}
	if fmt := argValue(args, "--merge-output-format"); fmt != "" {
		return "." + fmt
	}
	return ".mp4"
}

// withFakeExec swaps the production process runner for the fake for one test
// and restores it afterwards.
func withFakeExec(t *testing.T) *fakeDownloadExec {
	t.Helper()
	fake := &fakeDownloadExec{}
	prev := downloadExec
	downloadExec = func() download.ExecRunner { return fake }
	t.Cleanup(func() { downloadExec = prev })
	return fake
}

// docMedia adds the optional document surface to the shared fakeMedia so
// `.ytmp3` can be exercised without editing the shared smoke fixture.
type docMedia struct {
	*fakeMedia
	mu     sync.Mutex
	docs   []sentDoc
	docErr error
}

type sentDoc struct {
	fileName string
	mime     string
	data     []byte
}

func (m *docMedia) SendDocument(_ context.Context, _, _, fileName, mime string, data []byte) error {
	m.mu.Lock()
	m.docs = append(m.docs, sentDoc{fileName: fileName, mime: mime, data: data})
	m.mu.Unlock()
	return m.docErr
}

func (m *docMedia) lastDoc() (sentDoc, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.docs) == 0 {
		return sentDoc{}, false
	}
	return m.docs[len(m.docs)-1], true
}

// --- plan selection --------------------------------------------------------

// TestPlanForCommandMirrorsV1 pins every command word onto its v1 output shape
// (ytDlpMode). The regression this guards: `.ytmp4` must be a VIDEO, never the
// voice-note/audio handler a shared canonical alias would have forced on it.
func TestPlanForCommandMirrorsV1(t *testing.T) {
	cases := []struct {
		cmd      string
		wantKind dlKind
		wantFmt  string
	}{
		{"ytmp4", dlVideo, ""},
		{"yt", dlVideo, ""},
		{"youtube", dlVideo, ""},
		{"tiktok", dlVideo, ""},
		{"ytmp3", dlAudioDoc, "mp3"},
		{"mp3", dlAudioDoc, "mp3"},
		{"ytm4a", dlAudio, "m4a"},
		{"play", dlAudio, "m4a"},
		{"audio", dlAudio, "m4a"},
		{"playvn", dlAudioVN, "opus"},
		{"vn", dlAudioVN, "opus"},
		{"soundcloud", dlAudio, "m4a"},
		{"bandcamp", dlAudio, "m4a"},
		{"mixcloud", dlAudio, "m4a"},
		{"ytmusic", dlAudio, "m4a"},
	}
	for _, tc := range cases {
		got := planForCommand(tc.cmd)
		if got.kind != tc.wantKind || got.audioFmt != tc.wantFmt {
			t.Errorf("planForCommand(%q) = {kind:%d fmt:%q}, want {kind:%d fmt:%q}",
				tc.cmd, got.kind, got.audioFmt, tc.wantKind, tc.wantFmt)
		}
	}
}

// TestYtmp4IsNotVoiceNote is the explicit guard named in the task: the video
// command must never resolve to the voice-note shape.
func TestYtmp4IsNotVoiceNote(t *testing.T) {
	if got := planForCommand("ytmp4"); got.kind == dlAudioVN {
		t.Fatal("ytmp4 resolved to the voice-note shape")
	}
	if got := planForCommand("playvn"); got.kind != dlAudioVN {
		t.Fatal("playvn must resolve to the voice-note shape")
	}
}

// --- output plan end-to-end through the real runner ------------------------

func newDownloadDeps(t *testing.T, media MediaMessenger) *Deps {
	t.Helper()
	withPassthroughPrepare(t)
	return &Deps{Media: media, TempDir: t.TempDir()}
}

func TestDownloadAndSendVideoPlan(t *testing.T) {
	fake := withFakeExec(t)
	m := &fakeMedia{}
	d := newDownloadDeps(t, m)

	if err := d.downloadAndSend(context.Background(), "chat", "", "https://www.youtube.com/watch?v=abc", planForCommand("ytmp4")); err != nil {
		t.Fatalf("downloadAndSend: %v", err)
	}
	if len(m.videos) != 1 {
		t.Fatalf("videos sent = %d, want 1 (ytmp4 must send video)", len(m.videos))
	}
	if len(m.audios) != 0 || m.ptts != 0 {
		t.Fatalf("ytmp4 produced audio send: audios=%d ptts=%d", len(m.audios), m.ptts)
	}
	args := fake.lastArgs()
	if got := argValue(args, "--merge-output-format"); got != "mp4" {
		t.Errorf("video plan --merge-output-format = %q, want mp4", got)
	}
	if strings.Contains(strings.Join(args, " "), "--audio-format") {
		t.Errorf("video plan must not carry --audio-format: %v", args)
	}
	if got := argValue(args, "--max-filesize"); got != "2000000000" {
		t.Errorf("video --max-filesize = %q, want the 2000000000-byte document ceiling", got)
	}
}

func TestDownloadAndSendAudioM4APlan(t *testing.T) {
	fake := withFakeExec(t)
	m := &fakeMedia{}
	d := newDownloadDeps(t, m)

	if err := d.downloadAndSend(context.Background(), "chat", "", "https://www.youtube.com/watch?v=abc", planForCommand("play")); err != nil {
		t.Fatalf("downloadAndSend: %v", err)
	}
	if len(m.audios) != 1 || m.ptts != 0 {
		t.Fatalf("m4a plan: audios=%d ptts=%d, want 1/0", len(m.audios), m.ptts)
	}
	if got := argValue(fake.lastArgs(), "--audio-format"); got != "m4a" {
		t.Errorf("--audio-format = %q, want m4a", got)
	}
}

func TestDownloadAndSendMP3DocumentPlan(t *testing.T) {
	fake := withFakeExec(t)
	m := &docMedia{fakeMedia: &fakeMedia{}}
	d := newDownloadDeps(t, m)

	if err := d.downloadAndSend(context.Background(), "chat", "", "https://www.youtube.com/watch?v=abc", planForCommand("ytmp3")); err != nil {
		t.Fatalf("downloadAndSend: %v", err)
	}
	if len(m.audios) != 0 {
		t.Fatalf("mp3 plan must send a document, not audio (audios=%d)", len(m.audios))
	}
	doc, ok := m.lastDoc()
	if !ok {
		t.Fatal("mp3 plan sent no document")
	}
	if doc.mime != "audio/mpeg" {
		t.Errorf("document mime = %q, want audio/mpeg", doc.mime)
	}
	if !strings.HasSuffix(doc.fileName, ".mp3") {
		t.Errorf("document fileName = %q, want *.mp3", doc.fileName)
	}
	if got := argValue(fake.lastArgs(), "--audio-format"); got != "mp3" {
		t.Errorf("--audio-format = %q, want mp3", got)
	}
}

func TestDownloadAndSendVoicePlanUsesOpus(t *testing.T) {
	fake := withFakeExec(t)
	m := &fakeMedia{}
	d := newDownloadDeps(t, m)

	if err := d.downloadAndSend(context.Background(), "chat", "", "https://www.youtube.com/watch?v=abc", planForCommand("playvn")); err != nil {
		t.Fatalf("downloadAndSend: %v", err)
	}
	if m.ptts != 1 {
		t.Fatalf("voice plan ptt flag = %d, want 1", m.ptts)
	}
	// Codec parity: the voice note asks yt-dlp for opus, not the m4a export
	// re-labelled as a voice note.
	if got := argValue(fake.lastArgs(), "--audio-format"); got != "opus" {
		t.Errorf("--audio-format = %q, want opus", got)
	}
}

// TestMP3WithoutDocumentSurfaceFails proves a Media without SendDocument fails
// clearly instead of silently mis-sending MP3 bytes as an audio note.
func TestMP3WithoutDocumentSurfaceFails(t *testing.T) {
	withFakeExec(t)
	m := &fakeMedia{} // no SendDocument
	d := newDownloadDeps(t, m)

	err := d.downloadAndSend(context.Background(), "chat", "", "https://www.youtube.com/watch?v=abc", planForCommand("ytmp3"))
	if err == nil {
		t.Fatal("expected an error when the adapter cannot send documents")
	}
	if len(m.audios) != 0 {
		t.Fatalf("fallback mis-send: audios=%d, want 0", len(m.audios))
	}
}

// TestDownloadCommandWordInlineMode pins v1's inline mode token: `.yt <url>
// audio` selects the audio plan even though the canonical command is ytdlp.
func TestDownloadCommandWordInlineMode(t *testing.T) {
	mk := func(args ...string) ingest.Envelope {
		return ingest.Envelope{Command: "ytdlp", Args: args}
	}
	cases := []struct {
		env  ingest.Envelope
		want string
	}{
		{mk("https://a", "audio"), "ytm4a"},
		{mk("https://a", "m4a"), "ytm4a"},
		{mk("https://a", "song"), "ytm4a"},
		{mk("https://a", "mp3"), "ytmp3"},
		{mk("https://a", "vn"), "playvn"},
		{mk("https://a", "video"), "ytmp4"},
		{mk("https://a"), "ytdlp"},
	}
	for _, tc := range cases {
		if got := downloadCommandWord(tc.env); got != tc.want {
			t.Errorf("downloadCommandWord(%v) = %q, want %q", tc.env.Args, got, tc.want)
		}
	}

	// A dedicated shape command keeps its own plan even with a stray token.
	dedicated := ingest.Envelope{Command: "ytmp4", Args: []string{"https://a", "audio"}}
	if got := downloadCommandWord(dedicated); got != "ytmp4" {
		t.Errorf("ytmp4 with a stray token = %q, want ytmp4", got)
	}
}

// TestDownloadAndSendCanceledContextSkipsWork proves a canceled job context
// never reaches the runner or the send path.
func TestDownloadAndSendCanceledContextSkipsWork(t *testing.T) {
	fake := withFakeExec(t)
	m := &fakeMedia{}
	d := newDownloadDeps(t, m)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := d.downloadAndSend(ctx, "chat", "", "https://example.com/a", planForCommand("ytmp4"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got := len(fake.calls); got != 0 {
		t.Fatalf("runner invoked %d time(s) for a canceled job, want 0", got)
	}
	if len(m.videos)+len(m.audios) != 0 {
		t.Fatal("canceled job sent media")
	}
}

// TestDownloadRejectsOversizedFile proves a file above the buffered document cap
// fails clearly instead of reading an over-budget file into memory or sending it.
func TestDownloadRejectsOversizedFile(t *testing.T) {
	fake := withFakeExec(t)
	fake.size = maxDownloadBytes + 1 // just over the 200 MB per-file cap

	m := &fakeMedia{}
	d := newDownloadDeps(t, m)
	err := d.downloadAndSend(context.Background(), "chat", "", "https://www.youtube.com/watch?v=abc", planForCommand("play"))
	if err == nil {
		t.Fatal("expected a size-cap error for an over-cap file")
	}
	if !errors.Is(err, download.ErrFileTooLarge) {
		t.Fatalf("error = %v, want download.ErrFileTooLarge", err)
	}
	if len(m.audios) != 0 {
		t.Fatalf("oversized file was still sent: audios=%d", len(m.audios))
	}
}
