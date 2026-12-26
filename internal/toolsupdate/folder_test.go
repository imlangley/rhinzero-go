package toolsupdate

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const folderAsset = "yt-dlp_linux.zip"

// folderEntry keeps .exe on Windows so the unpacked fake can run there.
var folderEntry = strings.Replace(binName(), "yt-dlp", "yt-dlp_linux", 1)

type zipItem struct {
	name string
	mode fs.FileMode
	data []byte
}

func zipOf(t *testing.T, items ...zipItem) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, it := range items {
		h := &zip.FileHeader{Name: it.name, Method: zip.Deflate}
		h.SetMode(it.mode)
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(it.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func folderZip(t *testing.T, version string, extra ...zipItem) []byte {
	t.Helper()
	return zipOf(t, append([]zipItem{
		{folderEntry, 0o644, fakeBytes(t, version)},
		{"_internal/lib.so", 0o644, []byte("lib " + version)},
	}, extra...)...)
}

// updateFolder runs one update of the link in binDir against a fresh release.
func updateFolder(t *testing.T, binDir, version string, asset []byte, rename func(string, string) error) (Result, error) {
	t.Helper()
	srv := newRelease(t, releaseOpts{tag: version, asset: asset, assetName: folderAsset, sums: sumsLineFor(folderAsset, asset)})
	tool := testTool(srv, filepath.Join(binDir, binName()))
	tool.Asset, tool.Entry = folderAsset, folderEntry
	u := New(Options{BinDir: binDir, Tools: []Tool{tool}, HTTPClient: srv.Client(), AllowHosts: []string{"127.0.0.1"}, Rename: rename})
	return u.Update(context.Background(), ToolYTDLP)
}

func folders(t *testing.T, binDir string) []string {
	t.Helper()
	got, err := filepath.Glob(filepath.Join(binDir, binName()+".*"))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func installed(t *testing.T, binDir string) string {
	t.Helper()
	v, err := New(Options{BinDir: binDir}).version(context.Background(), filepath.Join(binDir, binName()))
	if err != nil {
		t.Fatalf("the installed program does not run: %v", err)
	}
	return v
}

func needSymlinks(t *testing.T) {
	t.Helper()
	if err := os.Symlink("x", filepath.Join(t.TempDir(), "l")); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
}

func TestFolderInstallReplacesSingleFileThenKeepsOnePrevious(t *testing.T) {
	needSymlinks(t)
	binDir := t.TempDir()
	fakeBin(t, binDir, binName(), "1.0.0")

	// Same version, but still the slow single file: it moves to the folder.
	res, err := updateFolder(t, binDir, "1.0.0", folderZip(t, "1.0.0"), nil)
	if err != nil || !res.Updated || installed(t, binDir) != "1.0.0" {
		t.Fatalf("move to folder: %+v, %v", res, err)
	}
	first := folders(t, binDir)
	if len(first) != 1 {
		t.Fatalf("folders = %v, want one", first)
	}
	if lib := readFile(t, filepath.Join(first[0], "_internal", "lib.so")); string(lib) != "lib 1.0.0" {
		t.Fatalf("library = %q", lib)
	}
	if res, err = updateFolder(t, binDir, "1.0.0", folderZip(t, "1.0.0"), nil); err != nil || res.Reason != "up_to_date" {
		t.Fatalf("second check: %+v, %v", res, err)
	}

	// A download may still run from the folder an update leaves.
	if _, err = updateFolder(t, binDir, "2.0.0", folderZip(t, "2.0.0"), nil); err != nil || installed(t, binDir) != "2.0.0" {
		t.Fatalf("update: %v", err)
	}
	if got := folders(t, binDir); len(got) != 2 {
		t.Fatalf("after one update: %v, want the new and the previous folder", got)
	}
	if _, err = updateFolder(t, binDir, "3.0.0", folderZip(t, "3.0.0"), nil); err != nil || installed(t, binDir) != "3.0.0" {
		t.Fatalf("update: %v", err)
	}
	if got := folders(t, binDir); len(got) != 2 {
		t.Fatalf("after two updates: %v, want two folders", got)
	}
	if _, err := os.Stat(first[0]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the oldest folder is still there: %v", err)
	}
}

func TestFolderInstallFailureKeepsCurrent(t *testing.T) {
	bomb := make([]byte, 1<<20)
	many := make([]zipItem, maxFolderFiles+1)
	for i := range many {
		many[i] = zipItem{name: strings.Repeat("a", i%200+1) + "/" + strings.Repeat("b", i/200+1), mode: 0o644}
	}
	big := make([]zipItem, 0, maxFolderBytes>>20+1)
	for i := range cap(big) {
		big = append(big, zipItem{name: "big/" + strings.Repeat("c", i%200+1) + strings.Repeat("d", i/200), mode: 0o644, data: bomb})
	}
	for name, tc := range map[string]struct {
		asset  []byte
		rename func(string, string) error
		want   error
	}{
		"path outside":   {asset: folderZip(t, "2.0.0", zipItem{"../evil", 0o644, []byte("x")}), want: ErrDownload},
		"absolute path":  {asset: folderZip(t, "2.0.0", zipItem{"/etc/evil", 0o644, []byte("x")}), want: ErrDownload},
		"symlink":        {asset: folderZip(t, "2.0.0", zipItem{"_internal/l", fs.ModeSymlink | 0o777, []byte("/etc")}), want: ErrDownload},
		"too many files": {asset: folderZip(t, "2.0.0", many...), want: ErrDownload},
		"too big":        {asset: folderZip(t, "2.0.0", big...), want: ErrDownload},
		"not a zip":      {asset: []byte("nope"), want: ErrDownload},
		"wrong version":  {asset: folderZip(t, "9.9.9"), want: ErrSmokeTest},
		"no program":     {asset: zipOf(t, zipItem{"other", 0o644, []byte("x")}), want: ErrSmokeTest},
		"rename fails": {asset: folderZip(t, "2.0.0"), want: ErrRotation,
			rename: func(string, string) error { return errors.New("simulated rename failure") }},
	} {
		t.Run(name, func(t *testing.T) {
			binDir := t.TempDir()
			fakeBin(t, binDir, binName(), "1.0.0")
			if _, err := updateFolder(t, binDir, "2.0.0", tc.asset, tc.rename); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if got := installed(t, binDir); got != "1.0.0" {
				t.Fatalf("the current program became %q", got)
			}
			if left := folders(t, binDir); len(left) != 0 {
				t.Fatalf("left behind: %v", left)
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(binDir), "evil")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("a file escaped the folder")
			}
		})
	}
}
