package panel

import (
	"bytes"
	"embed"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
)

//go:embed all:dist
var embedded embed.FS

// HasUI reports whether this build carries the real interface. A release
// without it must fail.
func HasUI() bool {
	index, err := embedded.ReadFile("dist/index.html")
	return err == nil && bytes.Contains(index, []byte("/assets/"))
}

const placeholder = `<!doctype html><html lang="id"><meta charset="utf-8"><title>Rhinzero</title><p>Tampilan panel belum ikut dibangun di versi ini.</p></html>`

// assets serves the built files. Any other address gets the page itself, which
// picks the view from the address.
func assets() http.Handler {
	files, err := fs.Sub(embedded, "dist")
	if err != nil {
		panic(err) // the directory is compiled in
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		body, err := fs.ReadFile(files, name)
		if err != nil || strings.HasPrefix(name, ".") {
			if strings.HasPrefix(name, "assets/") {
				http.NotFound(w, r)
				return
			}
			name = "index.html"
			if body, err = fs.ReadFile(files, name); err != nil {
				body = []byte(placeholder)
			}
		}
		if strings.HasPrefix(name, "assets/") {
			// Built names carry a content hash.
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		kind := mime.TypeByExtension(path.Ext(name))
		if path.Ext(name) == ".webmanifest" {
			kind = "application/manifest+json"
		}
		if kind != "" {
			w.Header().Set("Content-Type", kind)
		}
		_, _ = w.Write(body)
	})
}
