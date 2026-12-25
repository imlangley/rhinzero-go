package download

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// cookie_files.go lets the owner replace the cookie files. Nothing here
// returns a file's content.

// MaxCookieFile bounds one uploaded cookie file.
const MaxCookieFile = 1 << 20

// ErrCookieFile refuses an upload that is not a cookie export for its site.
var ErrCookieFile = errors.New("download: not a cookie file for this site")

// CookieFile describes one cookie file without its content.
type CookieFile struct {
	Name    string
	Exists  bool
	Rows    int
	Changed time.Time
}

// cookieFileNames is every file the downloaders read.
func cookieFileNames() []string {
	var names []string
	for _, p := range providerCookies {
		names = append(names, p.file)
	}
	return append(names, mergedCookieSources...)
}

// CookieFiles describes every cookie file under root.
func CookieFiles(root string) []CookieFile {
	var out []CookieFile
	for _, name := range cookieFileNames() {
		f := CookieFile{Name: name}
		path := filepath.Join(root, cookiesDirName, name)
		if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && info.Size() <= 8*MaxCookieFile {
			if raw, err := os.ReadFile(path); err == nil {
				f.Exists, f.Changed, f.Rows = true, info.ModTime(), len(cookieRows(string(raw)))
			}
		}
		out = append(out, f)
	}
	return out
}

// cookieRows returns the domain of every Netscape cookie row.
func cookieRows(text string) []string {
	var domains []string
	for _, line := range splitLines(text) {
		line = strings.TrimPrefix(line, "#HttpOnly_")
		if fields := strings.Split(line, "\t"); len(fields) >= 7 && !isCommentLine(line) {
			domains = append(domains, strings.ToLower(strings.TrimPrefix(fields[0], ".")))
		}
	}
	return domains
}

// SaveCookieFile replaces one cookie file and returns its row count.
func SaveCookieFile(root, name string, data []byte) (int, error) {
	if !slices.Contains(cookieFileNames(), name) {
		return 0, fs.ErrNotExist
	}
	domains := cookieRows(string(data))
	if len(domains) == 0 || len(data) > MaxCookieFile {
		return 0, ErrCookieFile
	}
	for _, p := range providerCookies {
		if p.file == name && !slices.ContainsFunc(domains, func(d string) bool { return hostMatches(d, p.suffix) }) {
			return 0, ErrCookieFile
		}
	}
	dir := filepath.Join(root, cookiesDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, fmt.Errorf("download: cookie dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, name+".new-*") // 0600
	if err != nil {
		return 0, fmt.Errorf("download: cookie file: %w", err)
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return 0, fmt.Errorf("download: write cookie file: %w", err)
	}
	if err := os.Rename(tmp.Name(), filepath.Join(dir, name)); err != nil {
		return 0, fmt.Errorf("download: replace cookie file: %w", err)
	}
	return len(domains), nil
}

// DeleteCookieFile removes one cookie file.
func DeleteCookieFile(root, name string) error {
	if !slices.Contains(cookieFileNames(), name) {
		return fs.ErrNotExist
	}
	return os.Remove(filepath.Join(root, cookiesDirName, name))
}
