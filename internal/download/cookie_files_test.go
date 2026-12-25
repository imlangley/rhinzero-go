package download

import (
	"errors"
	"io/fs"
	"testing"
)

func TestCookieFilesAreCheckedBeforeTheyReplaceAnything(t *testing.T) {
	root := t.TempDir()
	row := func(domain string) string { return domain + "\tTRUE\t/\tTRUE\t0\tnama\tnilai\n" }
	tests := []struct {
		name, file, body string
		rows             int
		want             error
	}{
		{"right site", "instagram-cookies.txt", "# Netscape HTTP Cookie File\n" + row(".instagram.com") + "#HttpOnly_" + row(".instagram.com"), 2, nil},
		{"other site", "instagram-cookies.txt", row(".x.com"), 0, ErrCookieFile},
		{"look-alike site", "instagram-cookies.txt", row("notinstagram.com"), 0, ErrCookieFile},
		{"not a cookie file", "instagram-cookies.txt", "<html>", 0, ErrCookieFile},
		{"all sites", "cookies.txt", row(".x.com") + row(".reddit.com"), 2, nil},
		{"path outside", "../config.json", row(".x.com"), 0, fs.ErrNotExist},
		{"unknown file", "lain.txt", row(".x.com"), 0, fs.ErrNotExist},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rows, err := SaveCookieFile(root, tt.file, []byte(tt.body))
			if rows != tt.rows || !errors.Is(err, tt.want) {
				t.Fatalf("= %d, %v", rows, err)
			}
		})
	}
	have := map[string]int{}
	for _, f := range CookieFiles(root) {
		if f.Exists {
			have[f.Name] = f.Rows
		}
	}
	if len(have) != 2 || have["instagram-cookies.txt"] != 2 || have["cookies.txt"] != 2 {
		t.Fatalf("files = %v", have)
	}
	if err := DeleteCookieFile(root, "cookies.txt"); err != nil {
		t.Fatal(err)
	}
	if err := DeleteCookieFile(root, "../app.sqlite"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("delete outside = %v", err)
	}
}
