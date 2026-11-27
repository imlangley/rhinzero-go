package download

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

// mediaFireFixture mirrors the real landing-page shape the scraper relies on
// (promoDownloadName label + downloadButton[data-scrambled-url]).
func mediaFireFixture(scrambled, title string) []byte {
	return []byte(`<!DOCTYPE html><html><body>` +
		`<div class="promoDownloadName"><div class="dl-btn-label" title="` + title + `"></div></div>` +
		`<a id="downloadButton" class="input popsok" data-scrambled-url="` + scrambled + `">Download (12.3 MB)</a>` +
		`</body></html>`)
}

func scrambled(link string) string {
	return base64.StdEncoding.EncodeToString([]byte(link))
}

func TestParseMediaFireHTMLScrambledURL(t *testing.T) {
	link := "https://download2392.mediafire.com/abc/file.zip"
	file, err := ParseMediaFireHTML(mediaFireFixture(scrambled(link), "paket.zip"))
	if err != nil {
		t.Fatalf("ParseMediaFireHTML: %v", err)
	}
	if file.Link != link {
		t.Errorf("link = %q, want %q", file.Link, link)
	}
	if file.Title != "paket.zip" {
		t.Errorf("title = %q, want paket.zip", file.Title)
	}
	if file.Size != "12.3 MB" || file.SizeBytes != 12897485 {
		t.Errorf("size = %q/%d, want 12.3 MB/12897485", file.Size, file.SizeBytes)
	}
	if file.Mime != "zip" {
		t.Errorf("mime = %q, want zip", file.Mime)
	}
}

// TestParseMediaFireHTMLHrefFallback pins the non-scrambled fallback (the task
// names base64 plus fallback): a plain public href on the same button.
func TestParseMediaFireHTMLHrefFallback(t *testing.T) {
	page := []byte(`<a id="downloadButton" href="https://download.mediafire.com/x/file.bin">Download (700 B)</a>`)
	file, err := ParseMediaFireHTML(page)
	if err != nil {
		t.Fatalf("ParseMediaFireHTML: %v", err)
	}
	if file.Link != "https://download.mediafire.com/x/file.bin" {
		t.Errorf("link = %q", file.Link)
	}
	if file.SizeBytes != 700 {
		t.Errorf("sizeBytes = %d, want 700", file.SizeBytes)
	}
	if file.Title != "Unknown file" {
		t.Errorf("title = %q, want the v1 fallback", file.Title)
	}
}

func TestParseMediaFireHTMLRejectsUnsafeShapes(t *testing.T) {
	cases := []struct {
		name string
		page []byte
		want error
	}{
		{"no-button", []byte(`<html>nothing</html>`), ErrMediaFireNoDownload},
		{"no-link", []byte(`<a id="downloadButton">Download (1 MB)</a>`), ErrMediaFireNoLink},
		{"bad-base64", mediaFireFixture("!!!not-base64!!!", "x.zip"), ErrMediaFireNoLink},
		{"javascript", mediaFireFixture(scrambled("javascript:alert(1)"), "x.zip"), ErrMediaFireBadLink},
		{"credentials", mediaFireFixture(scrambled("https://user:pass@download.mediafire.com/x"), "x.zip"), ErrMediaFireBadLink},
		{"hostless", mediaFireFixture(scrambled("/relative/file"), "x.zip"), ErrMediaFireBadLink},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseMediaFireHTML(tc.page)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if err != nil && strings.Contains(err.Error(), "http") {
				t.Fatalf("error leaked the page URL: %v", err)
			}
		})
	}
}

func TestParseMediaFireSizeUnits(t *testing.T) {
	cases := []struct {
		in     string
		want   int64
		wantOK bool
	}{
		{"700 B", 700, true},
		{"1.5 MB", 1572864, true},
		{"2,345 KB", 2401280, true},
		{"1,234.5 KB", 1264128, true},
		{"1,5 MB", 1572864, true},
		{"2 GB", 2147483648, true},
		{"Unknown size", 0, false},
		{"", 0, false},
		{"0 MB", 0, false},
		// A float that would overflow int64 must fail, never wrap negative.
		{"10000000000 TB", 0, false},
		{"10000000000000 GB", 0, false},
	}
	for _, tc := range cases {
		got, ok := ParseMediaFireSize(tc.in)
		if ok != tc.wantOK || (ok && got != tc.want) {
			t.Errorf("ParseMediaFireSize(%q) = (%d,%v), want (%d,%v)", tc.in, got, ok, tc.want, tc.wantOK)
		}
		if got < 0 {
			t.Errorf("ParseMediaFireSize(%q) returned a negative size %d", tc.in, got)
		}
	}
}

// The parser enforces its own cap so a caller that bypassed the fetch bound
// cannot scan an unbounded buffer.
func TestParseMediaFireHTMLEnforcesCap(t *testing.T) {
	oversized := make([]byte, MediaFireMaxHTMLBytes+1)
	if _, err := ParseMediaFireHTML(oversized); !errors.Is(err, ErrMediaFireTooLarge) {
		t.Fatalf("err = %v, want ErrMediaFireTooLarge", err)
	}
}
