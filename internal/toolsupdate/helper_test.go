package toolsupdate

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeMarker is appended to a copy of the test binary so the helper prints the
// version of whichever file was executed (current vs downloaded asset).
const fakeMarker = "RHIN_FAKE_VER:"

// TestMain doubles as a fake yt-dlp/gallery-dl: a re-exec'd copy of this test
// binary (see fakeBytes) prints its embedded version and exits.
func TestMain(m *testing.M) {
	if os.Getenv("RHIN_TOOL_FAKE") == "1" {
		fmt.Println(fakeVersion())
		os.Exit(0)
	}
	_ = os.Setenv("RHIN_TOOL_FAKE", "1")
	os.Exit(m.Run())
}

func fakeVersion() string {
	if v := os.Getenv("RHIN_FAKE_VERSION"); v != "" {
		return v
	}
	b, err := os.ReadFile(os.Args[0])
	if err != nil {
		return "0.0.0"
	}
	// The appended marker is the last occurrence in the file.
	i := strings.LastIndex(string(b), fakeMarker)
	if i < 0 {
		return "0.0.0"
	}
	rest := string(b[i+len(fakeMarker):])
	if j := strings.IndexByte(rest, '\n'); j >= 0 {
		rest = rest[:j]
	}
	return rest
}

// fakeBytes returns a copy of the test binary with a version marker appended.
func fakeBytes(t *testing.T, version string) []byte {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	return append(data, []byte("\n"+fakeMarker+version+"\n")...)
}

// fakeBin writes an executable fake binary into dir.
func fakeBin(t *testing.T, dir, name, version string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, fakeBytes(t, version), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// binName is the on-disk name exec can run on the current OS.
func binName() string {
	if runtime.GOOS == "windows" {
		return "yt-dlp.exe"
	}
	return "yt-dlp"
}
