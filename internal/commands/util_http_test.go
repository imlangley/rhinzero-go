// util_http_test.go — offline tests for the utility HTTP/provider correctness
// fixes: the default fetch seams' SSRF/bound behavior, the byte-level media
// validation, the upload filename/ext derivation, and the v1 alias contract.
// No network: the SSRF cases use literal private addresses so the resolver is
// never consulted.
package commands

import (
	"context"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

// ── registration / alias contract (v1 source) ──────────────────────────────

// TestUtilRouteAliasesMatchV1 pins the alias repair: v1 has no `.mix`, `.tts`
// belongs to the separate voice family (so .gtts keeps no tts alias), and
// .tourl carries the upload/cdn aliases from tools.js:305.
func TestUtilRouteAliasesMatchV1(t *testing.T) {
	reg := dispatch.NewRegistry()
	if err := registerUtilCommands(reg, &Deps{}); err != nil {
		t.Fatalf("register: %v", err)
	}
	router := reg.Freeze()
	for _, want := range []string{"gtts", "emojimix", "tourl", "catbox", "tmpfile", "ssweb", "lyrics", "getviewonce", "upload", "cdn", "ss", "tmpfiles", "rvo", "rvome"} {
		if _, ok := router.Lookup(want); !ok {
			t.Errorf("alias/command %q not registered", want)
		}
	}
	for _, banned := range []string{"tts", "mix"} {
		if _, ok := router.Lookup(banned); ok {
			t.Errorf("%q must NOT be registered (v1: voice family / absent)", banned)
		}
	}
}

// ── SSRF guard on the default GET seam ─────────────────────────────────────

func TestHTTPGetBoundedBlocksPrivateTargets(t *testing.T) {
	cases := []string{
		"http://127.0.0.1:8080/x",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/",
		"http://localhost/x",
		"file:///etc/passwd",
	}
	for _, u := range cases {
		if _, err := httpGetBounded(context.Background(), u, 1<<20, nil); err == nil {
			t.Errorf("httpGetBounded(%q) = nil error, want blocked", u)
		}
	}
}

// TestHTTPPostFormBlocksPrivateTarget: the provider key rides the query string,
// so an arbitrary/private host must be refused before any request is built.
func TestHTTPPostFormBlocksPrivateTarget(t *testing.T) {
	form := &formBody{Fields: []formField{{Name: "file", FileName: "f.bin", Data: []byte("x")}}}
	if _, err := httpPostForm(context.Background(), "http://127.0.0.1:9/upload?key=SECRET", form); err == nil {
		t.Fatal("httpPostForm to loopback must be blocked")
	}
	if _, err := httpPostForm(context.Background(), "http://10.1.2.3/upload?key=SECRET", form); err == nil {
		t.Fatal("httpPostForm to RFC1918 must be blocked")
	}
}

// ── byte-level media validation ────────────────────────────────────────────

func TestIsPNG(t *testing.T) {
	if !isPNG([]byte("\x89PNG\r\n\x1a\nrest")) {
		t.Fatal("valid PNG signature rejected")
	}
	for _, bad := range [][]byte{nil, []byte("GIF89a"), []byte("<html>"), []byte("\x89PNG")} {
		if isPNG(bad) {
			t.Errorf("isPNG(%q) = true, want false", bad)
		}
	}
}

func TestIsAudioBytes(t *testing.T) {
	good := [][]byte{
		[]byte("ID3\x03\x00\x00\x00\x00"),      // MP3 with ID3 tag
		{0xFF, 0xFB, 0x90, 0x00},               // raw MPEG frame sync
		[]byte("OggS\x00\x02\x00\x00"),         // Ogg
		[]byte("RIFF\x00\x00\x00\x00WAVEfmt "), // WAV
	}
	for _, g := range good {
		if !isAudioBytes(g) {
			t.Errorf("isAudioBytes(%q) = false, want true", g)
		}
	}
	bad := [][]byte{nil, []byte("<html>error</html>"), []byte(`{"error":true}`), []byte("\x89PNG\r\n\x1a\n")}
	for _, b := range bad {
		if isAudioBytes(b) {
			t.Errorf("isAudioBytes(%q) = true, want false", b)
		}
	}
}

// ── upload extension + filename derivation ──────────────────────────────────

func TestUploadExtUsesActualBytes(t *testing.T) {
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 32)...)
	if ext, mime := uploadExt(png); ext != "png" || mime != "image/png" {
		t.Errorf("uploadExt(png) = (%q,%q)", ext, mime)
	}
	// A claimed MIME the bytes do not support must not produce a real ext.
	if ext, _ := uploadExt([]byte("<html>")); ext != "" {
		t.Errorf("uploadExt(html) ext = %q, want empty (falls back to bin)", ext)
	}
}

func TestBoundedUploadNameCaps(t *testing.T) {
	if got := boundedUploadName("file", "png"); got != "file.png" {
		t.Errorf("boundedUploadName = %q", got)
	}
	long := strings.Repeat("A", 500)
	if got := boundedUploadName(long, "mp4"); len(got) > 64 {
		t.Errorf("boundedUploadName len = %d, want <= 64", len(got))
	}
	if got := boundedUploadName("", "bin"); got != "file.bin" {
		t.Errorf("empty hint = %q, want file.bin", got)
	}
}
