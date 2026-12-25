package panel

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	sizesFresh  = 10 * time.Minute
	tempMinAge  = 24 * time.Hour
	stagedAge   = time.Hour // a release that is being installed right now
	keepRelease = 3
	backupDir   = "data/backups"
	maxBackups  = 5
	backupLink  = 2 * time.Minute
)

// area is one folder the panel knows. Only the ones with a rule can be
// cleaned; every other folder is shown as unknown and never touched.
type area struct {
	id, dir, label, hint string
	// clean picks what may go from the folder's entries, newest first.
	clean func(entries []storedItem) []storedItem
}

type storedItem struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
	At    int64  `json:"at"` // newest change inside
}

type areaView struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Hint      string `json:"hint"`
	Bytes     int64  `json:"bytes"`
	Files     int    `json:"files"`
	Cleanable bool   `json:"cleanable"`
	Known     bool   `json:"known"`
	Closed    bool   `json:"closed"` // the bot may not read it
}

type storageView struct {
	At    int64      `json:"at"` // 0 while the first count runs
	Free  uint64     `json:"free"`
	Total uint64     `json:"total"`
	Areas []areaView `json:"areas"`
}

func olderThan(age time.Duration) func([]storedItem) []storedItem {
	return func(entries []storedItem) []storedItem {
		limit := time.Now().Add(-age).UnixMilli()
		return slices.DeleteFunc(entries, func(e storedItem) bool { return e.At > limit })
	}
}

// stagedPrograms picks only the program files a release leaves behind: the
// service itself uses other things in that folder to start.
func stagedPrograms(entries []storedItem) []storedItem {
	return olderThan(stagedAge)(slices.DeleteFunc(entries, func(e storedItem) bool {
		return !strings.HasPrefix(e.Name, "rhinzero-") || !strings.HasSuffix(e.Name, ".bin")
	}))
}

func (s *Server) areas() []area {
	temp := area{id: "temp", dir: s.inside(cmp.Or(s.opts.Env.TempRoot, ".tmp")), label: "File sementara", hint: "Hanya yang lebih tua dari 24 jam."}
	if filepath.IsLocal(temp.dir) { // a shared temp folder holds other programs' files
		temp.clean = olderThan(tempMinAge)
	}
	return []area{
		{id: "session", dir: s.inside(cmp.Or(s.opts.Env.AuthDir, ".auth")), label: "Database dan sesi WhatsApp", hint: "Tidak pernah dihapus dari panel."},
		{id: "data", dir: "data", label: "Stiker, chat, dan data bot", hint: "Stiker dihapus lewat halaman Stiker, chat lewat info chat."},
		{id: "releases", dir: ".backups", label: "Cadangan rilis", hint: "Tiga yang terbaru selalu disisakan.",
			clean: func(entries []storedItem) []storedItem { return entries[min(keepRelease, len(entries)):] }},
		{id: "updates", dir: ".updates", label: "Sisa pembaruan", hint: "File program dari rilis yang sudah terpasang.", clean: stagedPrograms},
		temp,
		{id: "tools", dir: ".bin", label: "Program unduhan", hint: "Dipakai untuk mengunduh dan mengolah media."},
		{id: "cookies", dir: ".cookies", label: "Cookie unduhan", hint: "Diatur lewat halaman Unduhan."},
		{id: "persona", dir: "persona", label: "Kepribadian AI", hint: "Bagian dari bot."},
		{id: "assets", dir: "assets", label: "Gambar bawaan", hint: "Bagian dari bot."},
	}
}

// inside names dir relative to the bot's folder, or leaves it as it is.
func (s *Server) inside(dir string) string {
	base, errBase := filepath.Abs(s.opts.Root)
	full, errFull := filepath.Abs(s.path(dir))
	if errBase != nil || errFull != nil {
		return dir
	}
	if rel, err := filepath.Rel(base, full); err == nil && filepath.IsLocal(rel) && rel != "." {
		return rel
	}
	return full
}

func (s *Server) path(dir string) string {
	if filepath.IsAbs(dir) {
		return dir
	}
	return filepath.Join(s.opts.Root, dir)
}

// measure adds up a file or folder without following links.
func measure(ctx context.Context, path string) (it storedItem, files int, err error) {
	it.Name = filepath.Base(path)
	err = filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil // gone meanwhile
		}
		if err != nil {
			return err
		}
		if !d.IsDir() {
			files++
			it.Bytes += info.Size()
		}
		it.At = max(it.At, info.ModTime().UnixMilli())
		return nil
	})
	return it, files, err
}

// candidates lists what a cleanup of a may delete now, newest first.
func (s *Server) candidates(ctx context.Context, a area) ([]storedItem, error) {
	dir := s.path(a.dir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return []storedItem{}, nil
	}
	if err != nil {
		return nil, folderFailure(err)
	}
	items := make([]storedItem, 0, len(entries))
	for _, e := range entries {
		it, _, err := measure(ctx, filepath.Join(dir, e.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, folderFailure(err)
		}
		items = append(items, it)
	}
	slices.SortFunc(items, func(a, b storedItem) int {
		return cmp.Or(cmp.Compare(b.At, a.At), strings.Compare(a.Name, b.Name))
	})
	return a.clean(items), nil
}

func folderFailure(err error) error {
	if errors.Is(err, fs.ErrPermission) {
		return &apiError{status: 403, code: "closed_folder", message: "Bot tidak punya izin membuka folder ini. Bersihkan lewat SSH."}
	}
	return err
}

// clean deletes exactly the listed items. One that changed since the list was
// shown stops the whole cleanup before anything is deleted.
func (s *Server) clean(ctx context.Context, a area, wanted []storedItem) (freed int64, err error) {
	have, err := s.candidates(ctx, a)
	if err != nil {
		return 0, err
	}
	for _, w := range wanted {
		if !slices.Contains(have, w) {
			return 0, conflict("changed", "Isi folder sudah berubah. Buka daftarnya lagi.")
		}
	}
	root, err := os.OpenRoot(s.path(a.dir))
	if err != nil {
		return 0, folderFailure(err)
	}
	defer root.Close()
	for _, w := range wanted {
		if err := root.RemoveAll(w.Name); err != nil {
			return freed, folderFailure(fmt.Errorf("panel: clean %s: %w", a.id, err))
		}
		freed += w.Bytes
	}
	return freed, nil
}

// countStorage measures every folder in the bot's directory.
func (s *Server) countStorage(ctx context.Context) (storageView, error) {
	out := storageView{Areas: []areaView{}}
	out.Free, out.Total = diskSpace(s.opts.Root)
	seen := map[string]bool{}
	for _, a := range s.areas() {
		seen[filepath.Clean(a.dir)] = true
		it, files, err := measure(ctx, s.path(a.dir))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		out.Areas = append(out.Areas, areaView{ID: a.id, Label: a.label, Hint: a.hint, Bytes: it.Bytes, Files: files,
			Known: true, Cleanable: a.clean != nil && err == nil, Closed: err != nil})
	}
	entries, err := os.ReadDir(s.opts.Root)
	if err != nil {
		return out, err
	}
	loose := areaView{ID: "files", Label: "File program dan setelan", Hint: "Program bot, config.json, dan .env.", Known: true}
	for _, e := range entries {
		if seen[e.Name()] {
			continue
		}
		it, files, err := measure(ctx, filepath.Join(s.opts.Root, e.Name()))
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		if !e.IsDir() {
			loose.Bytes, loose.Files = loose.Bytes+it.Bytes, loose.Files+files
			continue
		}
		out.Areas = append(out.Areas, areaView{ID: "unknown:" + e.Name(), Label: e.Name(), Hint: "Tidak dikenal, jadi tidak disentuh.", Bytes: it.Bytes, Files: files, Closed: err != nil})
	}
	out.Areas = append(out.Areas, loose)
	slices.SortStableFunc(out.Areas, func(a, b areaView) int { return cmp.Compare(b.Bytes, a.Bytes) })
	out.At = time.Now().UnixMilli()
	return out, nil
}

// storage returns the last count and starts a new one in the background when it
// is old, so opening the page never waits for the disk.
func (s *Server) storage() storageView {
	last := s.sizes.Load()
	if (last == nil || time.Since(time.UnixMilli(last.At)) > sizesFresh) && s.counting.CompareAndSwap(false, true) {
		s.background("storage", sizesFresh, func(ctx context.Context) {
			defer s.counting.Store(false)
			v, err := s.countStorage(ctx)
			if err != nil {
				s.opts.Logger.Warn("panel_storage_count_failed", "err", err)
				return
			}
			s.sizes.Store(&v)
			s.hub.publish("storage", v.At)
		})
	}
	if last == nil {
		free, total := diskSpace(s.opts.Root)
		return storageView{Free: free, Total: total, Areas: []areaView{}}
	}
	return *last
}

func (s *Server) storageRoutes(mux *http.ServeMux) {
	s.get(mux, "/storage", func(*http.Request) (any, error) { return s.storage(), nil })
	for _, a := range s.areas() {
		if a.clean == nil {
			continue
		}
		s.get(mux, "/storage/"+a.id, func(r *http.Request) (any, error) { return s.candidates(r.Context(), a) })
		s.change(mux, "POST /storage/"+a.id+"/clean", "storage.clean", func(r *http.Request) (any, error) {
			var body struct {
				Items []storedItem `json:"items"`
			}
			if err := decode(r, &body); err != nil {
				return nil, err
			}
			if len(body.Items) == 0 {
				return nil, badRequest("Tidak ada yang dipilih.")
			}
			freed, err := s.clean(r.Context(), a, body.Items)
			noteOf(r).target, noteOf(r).after = a.label, fmt.Sprintf("%d item, %d MB", len(body.Items), freed>>20)
			s.sizes.Store(nil)
			return map[string]int64{"freed": freed}, err
		})
	}

	s.get(mux, "/backups", func(r *http.Request) (any, error) {
		items, err := s.backups(r.Context())
		return map[string]any{"items": items, "max": maxBackups}, err
	})
	s.change(mux, "POST /backups", "backup.create", func(r *http.Request) (any, error) {
		if !s.backingUp.TryLock() {
			return nil, conflict("busy", "Cadangan lain sedang dibuat.")
		}
		defer s.backingUp.Unlock()
		items, err := s.backups(r.Context())
		if err != nil {
			return nil, err
		}
		if len(items) >= maxBackups {
			return nil, badRequest(fmt.Sprintf("Sudah ada %d cadangan. Hapus satu dulu.", maxBackups))
		}
		db, err := os.Stat(filepath.Join(s.path(cmp.Or(s.opts.Env.AuthDir, ".auth")), "app-data.sqlite"))
		if free, total := diskSpace(s.opts.Root); err == nil && total > 0 && free < 2*uint64(db.Size()) {
			return nil, badRequest("Sisa disk tidak cukup untuk cadangan baru.")
		}
		name := "app-data-" + time.Now().UTC().Format("20060102-150405") + ".sqlite"
		noteOf(r).target = name
		return name, s.opts.DB.Backup(r.Context(), filepath.Join(s.path(backupDir), name))
	})
	// The copy holds private chats, so a download leaves a record; its address
	// works for two minutes.
	s.change(mux, "POST /backups/{name}/open", "view.backup", func(r *http.Request) (any, error) {
		name, err := s.backup(r)
		if err != nil {
			return nil, err
		}
		until := time.Now().Add(backupLink).Unix()
		return fmt.Sprintf("/api/v1/backup-files/%s", s.auth.sealFor(ticketFor(r), fmt.Sprintf("%d\n%s", until, name))), nil
	})
	mux.HandleFunc("GET /api/v1/backup-files/{ticket}", s.sendBackup)
	s.change(mux, "DELETE /backups/{name}", "backup.delete", func(r *http.Request) (any, error) {
		name, err := s.backup(r)
		if err != nil {
			return nil, err
		}
		return true, os.Remove(filepath.Join(s.path(backupDir), name))
	})
}

func (s *Server) backups(ctx context.Context) ([]storedItem, error) {
	return s.candidates(ctx, area{dir: backupDir, clean: func(e []storedItem) []storedItem { return e }})
}

// backup returns the named copy only if it is in the list.
func (s *Server) backup(r *http.Request) (string, error) {
	items, err := s.backups(r.Context())
	if err != nil {
		return "", err
	}
	name := r.PathValue("name")
	noteOf(r).target = name
	if !slices.ContainsFunc(items, func(i storedItem) bool { return i.Name == name }) {
		return "", notFound("Cadangan itu tidak ada.")
	}
	return name, nil
}

// ticketFor ties a download link to the browser that asked for it.
func ticketFor(r *http.Request) string { return "backup " + sessionOf(r).TokenHash }

func (s *Server) sendBackup(w http.ResponseWriter, r *http.Request) {
	raw, _ := s.auth.openFor(ticketFor(r), r.PathValue("ticket"))
	var until int64
	var name string
	if n, err := fmt.Sscanf(raw, "%d\n%s", &until, &name); n != 2 || err != nil || time.Now().Unix() > until || filepath.Base(name) != name {
		s.writeError(w, r, notFound("Tautan unduhan sudah habis. Ulangi dari halaman Cadangan."))
		return
	}
	f, err := os.Open(filepath.Join(s.path(backupDir), name))
	if err != nil {
		s.writeError(w, r, notFound("Cadangan itu tidak ada."))
		return
	}
	defer f.Close()
	// A phone may need a while for the whole file.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(30 * time.Minute))
	w.Header().Set("Content-Type", "application/vnd.sqlite3")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	http.ServeContent(w, r, "", time.Time{}, f)
}
