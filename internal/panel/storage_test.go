package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/toolsupdate"
)

func write(t *testing.T, path string, size int, age time.Duration) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
	for p := path; age > 0 && filepath.Base(filepath.Dir(p))[0] != '0'; p = filepath.Dir(p) {
		if err := os.Chtimes(p, time.Now().Add(-age), time.Now().Add(-age)); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(filepath.Base(p), ".") {
			break
		}
	}
}

func confirmed(word string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set(confirmHeader, word) }
}

func TestCleanupDeletesExactlyTheListedItems(t *testing.T) {
	c := newPanel(t, nil).signIn()
	root := c.s.opts.Root
	day := 24 * time.Hour
	for i, name := range []string{"update-1", "update-2", "update-3", "update-4", "update-5"} {
		write(t, filepath.Join(root, ".backups", name, "files.tar.gz"), 100, time.Duration(10-i)*day)
	}
	write(t, filepath.Join(root, ".tmp", "old.mp4"), 10, 2*day)
	write(t, filepath.Join(root, ".tmp", "busy.mp4"), 10, 0)
	write(t, filepath.Join(root, ".auth", "session.sqlite"), 10, 9*day)
	write(t, filepath.Join(root, "misteri", "apa.bin"), 10, 9*day)

	names := func(area string) (items []storedItem, list []string) {
		t.Helper()
		if code, name := c.call("GET", "/api/v1/storage/"+area, "", &items, nil); code != 200 {
			t.Fatalf("list %s = %d %s", area, code, name)
		}
		for _, i := range items {
			list = append(list, i.Name)
		}
		return items, list
	}
	clean := func(area, word string, items []storedItem) (int, string) {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"items": items})
		if err != nil {
			t.Fatal(err)
		}
		return c.call("POST", "/api/v1/storage/"+area+"/clean", string(raw), nil, confirmed(word))
	}
	old, list := names("releases")
	if !slices.Equal(list, []string{"update-2", "update-1"}) {
		t.Fatalf("releases = %v", list)
	}
	if _, list := names("temp"); !slices.Equal(list, []string{"old.mp4"}) {
		t.Fatalf("temp = %v", list)
	}
	if code, name := clean("releases", "", old); code != 400 || name != "confirm_word" {
		t.Fatalf("no word = %d %s", code, name)
	}
	for _, bad := range []storedItem{{Name: "update-5", Bytes: 100}, {Name: "../.auth"}, {Name: "session.sqlite"}, {Name: "update-1", Bytes: 1, At: old[1].At}} {
		if code, name := clean("releases", "HAPUS", []storedItem{old[0], bad}); code != 409 {
			t.Fatalf("%+v = %d %s", bad, code, name)
		}
	}
	if _, list := names("releases"); len(list) != 2 {
		t.Fatalf("a refused cleanup deleted something: %v", list)
	}
	if code, name := clean("releases", "HAPUS", old[:1]); code != 200 {
		t.Fatalf("clean = %d %s", code, name)
	}
	left, err := os.ReadDir(filepath.Join(root, ".backups"))
	if err != nil || len(left) != 4 || left[0].Name() != "update-1" {
		t.Fatalf("left = %v, %v", left, err)
	}
	for _, area := range []string{"session", "data", "tools", "files", "unknown:misteri"} {
		if code, _ := c.call("POST", "/api/v1/storage/"+area+"/clean", `{"items":[{"name":"x"}]}`, nil, confirmed("HAPUS")); code != 404 {
			t.Fatalf("%s can be cleaned: %d", area, code)
		}
	}
	v, err := c.s.countStorage(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range v.Areas {
		if a.Known == (a.Label == "misteri") || (a.Cleanable && !slices.Contains([]string{"releases", "updates", "temp"}, a.ID)) {
			t.Fatalf("area = %+v", a)
		}
	}
}

func TestSharedTempFolderIsNeverCleaned(t *testing.T) {
	c := newPanel(t, func(o *Options) { o.Env.TempRoot = os.TempDir() }).signIn()
	if code, _ := c.call("GET", "/api/v1/storage/temp", "", nil, nil); code != 404 {
		t.Fatalf("shared temp folder = %d", code)
	}
}

func TestBackupIsAWorkingCopyBehindThePassword(t *testing.T) {
	c := newPanel(t, nil).signIn()
	seedUsers(t, c)
	var name string
	if code, e := c.call("POST", "/api/v1/backups", "", &name, nil); code != 200 {
		t.Fatalf("backup = %d %s", code, e)
	}
	db, err := sql.Open("sqlite", filepath.Join(c.s.opts.Root, backupDir, name))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var check string
	var users int
	if err := errors.Join(db.QueryRow(`PRAGMA quick_check`).Scan(&check), db.QueryRow(`SELECT COUNT(*) FROM user_profiles`).Scan(&users)); err != nil || check != "ok" || users != 3 {
		t.Fatalf("copy = %q, %d users, %v", check, users, err)
	}
	var link string
	if code, e := c.call("POST", "/api/v1/backups/"+name+"/open", "", &link, nil); code != 400 || e != "confirm_word" {
		t.Fatalf("open without a word = %d %s", code, e)
	}
	if code, _ := c.call("POST", "/api/v1/backups/"+name+"/open", "", &link, confirmed("UNDUH")); code != 200 {
		t.Fatalf("open = %d", code)
	}
	res := c.request("GET", link, "", nil)
	raw, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != 200 || !strings.HasPrefix(string(raw), "SQLite format 3") {
		t.Fatalf("download = %d, %d bytes, %v", res.StatusCode, len(raw), err)
	}
	mine, soon := "backup "+tokenHash(c.cookie.Value), "99999999999\n"
	for _, bad := range []string{c.s.auth.sealFor(mine, "1\n"+name), c.s.auth.sealFor(mine, soon+"../../app.sqlite"), "x",
		c.s.auth.seal(soon + name), c.s.auth.sealFor("backup other browser", soon+name)} {
		if res := c.request("GET", "/api/v1/backup-files/"+bad, "", nil); res.StatusCode != 404 {
			t.Fatalf("bad ticket = %d", res.StatusCode)
		}
	}
	for _, bad := range []string{"..%2f..%2fapp.sqlite", "app.sqlite"} {
		if code, _ := c.call("DELETE", "/api/v1/backups/"+bad, "", nil, confirmed("HAPUS")); code != 404 {
			t.Fatalf("delete %s = %d", bad, code)
		}
	}
	_ = db.Close() // Windows keeps an open file
	if code, _ := c.call("DELETE", "/api/v1/backups/"+name, "", nil, confirmed("HAPUS")); code != 200 {
		t.Fatalf("delete = %d", code)
	}
}

type fakeTools struct{ err error }

func (f fakeTools) Version(context.Context, string) (string, error) { return "2026.12.01", nil }
func (f fakeTools) Update(_ context.Context, name string) (toolsupdate.Result, error) {
	return toolsupdate.Result{Tool: name, From: "1", To: "2", Updated: f.err == nil}, f.err
}

func TestDownloadPageNeverShowsCookieContent(t *testing.T) {
	c := newPanel(t, nil).signIn()
	attachDeps(t, c, nil)
	upload := func(name, body string) (int, string) {
		form := "--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"c.txt\"\r\n\r\n" + body + "\r\n--b--\r\n"
		return c.call("PUT", "/api/v1/cookies/"+name, form, nil, func(r *http.Request) { r.Header.Set("Content-Type", "multipart/form-data; boundary=b") })
	}
	if code, e := upload("x-cookies.txt", ".x.com\tTRUE\t/\tTRUE\t0\tauth_token\tRAHASIA-COOKIE"); code != 200 {
		t.Fatalf("upload = %d %s", code, e)
	}
	for name, body := range map[string]string{"x-cookies.txt": "bukan cookie", "..%2fconfig.json": ".x.com\tTRUE\t/\tTRUE\t0\ta\tb"} {
		if code, _ := upload(name, body); code == 200 {
			t.Fatalf("%s accepted", name)
		}
	}
	for _, path := range []string{"/api/v1/downloads", "/api/v1/audit", "/api/v1/env", "/api/v1/storage"} {
		raw, err := io.ReadAll(c.request("GET", path, "", nil).Body)
		if err != nil || strings.Contains(string(raw), "RAHASIA") || strings.Contains(string(raw), testPassword) {
			t.Fatalf("%s shows a secret: %v", path, err)
		}
	}
	rt := *c.s.runtime.Load()
	rt.Tools = fakeTools{err: toolsupdate.ErrVersionProbe}
	c.s.Attach(rt)
	if code, e := c.call("POST", "/api/v1/tools/yt-dlp/update", "", nil, nil); code != 502 || e != "update_failed" {
		t.Fatalf("failed update = %d %s", code, e)
	}
	rt.Tools = fakeTools{}
	c.s.Attach(rt)
	if code, _ := c.call("POST", "/api/v1/tools/yt-dlp/update", "", nil, nil); code != 200 {
		t.Fatalf("update = %d", code)
	}
}
