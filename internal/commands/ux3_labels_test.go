package commands

import (
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/download"
	"github.com/imlangley/rhinzero-go/internal/wa/interactive"
)

func TestDurationWordsSkipsZeroParts(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0:                             "beberapa detik",
		90 * time.Second:              "1 menit 30 detik",
		2 * time.Hour:                 "2 jam",
		26*time.Hour + 3*time.Minute:  "1 hari 2 jam 3 menit",
		24*time.Hour + 15*time.Second: "1 hari 15 detik",
	} {
		if got := DurationWords(d); got != want {
			t.Errorf("DurationWords(%s) = %q, want %q", d, got, want)
		}
	}
	if got := formatDuration(20 * time.Second); got != "kurang dari 1 menit" {
		t.Errorf("formatDuration(20s) = %q", got)
	}
}

// Rates arrive as percentages, so a value below one must not be scaled up.
func TestGameDataRateKeepsSourceScale(t *testing.T) {
	for in, want := range map[string]string{"52.49": "52,5%", "0.5": "0,5%", "12%": "12%", "tinggi": "tinggi"} {
		if got := gameDataRate(in); got != want {
			t.Errorf("gameDataRate(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestInfoWindTextReadsCompass(t *testing.T) {
	for _, tc := range [][3]string{
		{"4.6 N", "", "4,6 km/jam dari utara"}, {"10", "SW", "10 km/jam dari barat daya"},
		{"7", "", "7 km/jam"}, {"tenang", "", "tenang"}, {"", "", ""},
	} {
		if got := infoWindText(tc[0], tc[1]); got != tc[2] {
			t.Errorf("infoWindText(%q, %q) = %q, want %q", tc[0], tc[1], got, tc[2])
		}
	}
}

func TestQuizPromptNamesTheGameNotItsToken(t *testing.T) {
	for kind := range quizTypeLabels {
		got := quizPromptText(".", kind, rhinapiQuizQuestion{Question: "Berapa 1+1?"})
		heading, _, _ := strings.Cut(got, "\n")
		if strings.Contains(got, "Jenis") || strings.Contains(heading, "Kuis Kuis") || !strings.Contains(got, "\n\nBerapa 1+1?\n\n") {
			t.Errorf("%s prompt = %q", kind, got)
		}
	}
}

// A few links stay buttons on the page; a long set becomes a list.
func TestCatalogLinksStayOnThePage(t *testing.T) {
	link := func(n string) catalogSegment {
		return catalogSegment{cta: &interactive.CTA{Text: "Tautan " + n, URL: "https://example.com/" + n}}
	}
	short, err := catalogPaginator{title: "Anime", segments: []catalogSegment{link("1"), link("2")}}.pages()
	if err != nil || len(short) != 1 || len(short[0].CTAs) != 2 || len(short[0].Choices) != 0 {
		t.Fatalf("short pages = %+v err=%v, want two buttons and no list", short, err)
	}
	long, err := catalogPaginator{title: "Anime", kind: "Tautan", segments: []catalogSegment{link("1"), link("2"), link("3"), link("4")}}.pages()
	if err != nil || len(long) != 1 || len(long[0].Choices) != 4 || long[0].Kind != "Tautan" {
		t.Fatalf("long pages = %+v err=%v, want one list of four", long, err)
	}
}

func TestDownloadCaptionHidesPlaceholderFileName(t *testing.T) {
	if got := buildDownloadCaption(download.MediaMetadata{}, download.PlatformTikTok, 10, "media.opus"); strings.Contains(got, "Judul") || strings.Contains(got, "media.opus") {
		t.Fatalf("caption = %q, want no placeholder title", got)
	}
}

func TestBroadcastPreviewButtonsNeedNoTypedCommands(t *testing.T) {
	sess := broadcastSession{mode: broadcastModeChat, draft: broadcastDraft{text: "halo"}}
	body := renderBroadcastPreviewBody(sess)
	if strings.Contains(body, "broadcast confirm") || strings.Contains(body, "Simulasi") {
		t.Fatalf("button preview = %q", body)
	}
	sess.dryRun = true
	if !strings.Contains(renderBroadcastPreviewBody(sess), "tidak ada pesan yang dikirim") {
		t.Fatal("dry run is not explained")
	}
	if !strings.Contains(renderBroadcastPreview(sess, "."), "`.broadcast confirm y`") {
		t.Fatal("typed preview lost its command")
	}
}
