package panel

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/store"
)

const (
	maxBroadcastMedia = 16 << 20
	draftFresh        = 30 * time.Minute
	broadcastBound    = time.Hour
	runsListed        = 30
)

// mediaDraft is an uploaded file kept on disk until its broadcast is sent.
type mediaDraft struct {
	id, path, mime string
	at             time.Time
}

type runView struct {
	ID         string       `json:"id"`
	Origin     string       `json:"origin"`
	Mode       string       `json:"mode"`
	Kind       string       `json:"kind"`
	Status     string       `json:"status"`
	Total      int          `json:"total"`
	Sent       int          `json:"sent"`
	Failed     int          `json:"failed"`
	Unknown    int          `json:"unknown"`
	CreatedAt  int64        `json:"createdAt"`
	FinishedAt int64        `json:"finishedAt"`
	Targets    []targetView `json:"targets,omitempty"`
}

type targetView struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

func viewRun(r store.BroadcastRun) runView {
	return runView{ID: r.ID, Origin: r.Origin, Mode: r.Mode, Kind: r.Kind, Status: r.Status, Total: r.Total, Sent: r.Sent, Failed: r.Failed,
		Unknown: r.Unknown, CreatedAt: r.CreatedAt, FinishedAt: r.FinishedAt}
}

// BroadcastMoved tells open pages that a broadcast has a new result.
func (s *Server) BroadcastMoved(id string) { s.hub.publish("broadcast", map[string]string{"id": id}) }

func (s *Server) broadcastRoutes(mux *http.ServeMux) {
	s.get(mux, "/broadcasts", func(r *http.Request) (any, error) {
		d, err := s.deps()
		if err != nil {
			return nil, err
		}
		runs, err := s.opts.DB.ListBroadcastRuns(r.Context(), runsListed)
		if err != nil {
			return nil, err
		}
		out := []runView{}
		for _, run := range runs {
			out = append(out, viewRun(run))
		}
		used, limit := d.BroadcastQuota()
		return map[string]any{"runs": out, "used": used, "limit": limit, "running": list(d.BroadcastRunning())}, nil
	})
	s.get(mux, "/broadcasts/{id}", func(r *http.Request) (any, error) {
		run, targets, err := s.opts.DB.GetBroadcastRun(r.Context(), r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		v := viewRun(run)
		for _, t := range targets {
			v.Targets = append(v.Targets, targetView{Name: cmp.Or(t.Subject, maskID(t.JID)), Status: t.Status})
		}
		return v, nil
	})
	s.change(mux, "POST /broadcast-media", "broadcast.media", "", func(r *http.Request) (any, error) {
		draft, size, err := s.keepDraft(r)
		if err != nil {
			return nil, err
		}
		noteOf(r).after = fmt.Sprintf("%s, %d KB", draft.mime, size>>10)
		return map[string]any{"id": draft.id, "mime": draft.mime, "bytes": size}, nil
	})
	s.change(mux, "POST /broadcasts/preview", "broadcast.preview", "", func(r *http.Request) (any, error) {
		b, _, err := s.planBroadcast(r)
		if err != nil {
			return nil, err
		}
		owner := s.firstOwner()
		if owner == "" {
			return nil, badRequest("Belum ada nomor owner untuk menerima contoh.")
		}
		if err := b.Preview(r.Context(), owner); asAPIError(err) != nil {
			return nil, err
		} else if err != nil {
			s.opts.Logger.Warn("panel_broadcast_preview_failed", "err", err)
			return nil, &apiError{status: 502, code: "whatsapp_refused", message: "Contoh tidak terkirim. Rinciannya ada di Log."}
		}
		return true, nil
	})
	for _, route := range []struct{ path, word string }{{"/broadcasts", ""}, {"/broadcasts/large", "KIRIM"}} {
		s.change(mux, "POST "+route.path, "broadcast.send", route.word, func(r *http.Request) (any, error) {
			b, media, err := s.planBroadcast(r)
			if err != nil {
				return nil, err
			}
			if b.Large() && route.word == "" {
				return nil, badRequest("Tujuannya lebih dari 50 grup, jadi perlu ketik KIRIM.")
			}
			d, err := s.deps()
			if err != nil {
				return nil, err
			}
			if !s.sending.CompareAndSwap(false, true) {
				return nil, conflict("busy", "Siaran lain masih berjalan. Tunggu selesai atau hentikan dulu.")
			}
			if len(d.BroadcastRunning()) > 0 {
				s.sending.Store(false)
				return nil, conflict("busy", "Siaran dari WhatsApp masih berjalan. Tunggu selesai atau hentikan dulu.")
			}
			id, err := b.Prepare(r.Context())
			if err != nil {
				s.sending.Store(false)
				return nil, settingFailure(err)
			}
			noteOf(r).target, noteOf(r).after = id, fmt.Sprintf("%d grup", b.Targets())
			s.background("broadcast", broadcastBound, func(ctx context.Context) {
				defer s.sending.Store(false)
				defer s.dropDraft(media)
				if err := b.Send(ctx); err != nil {
					s.opts.Logger.Error("panel_broadcast_failed", "err", err)
				}
			})
			return map[string]string{"id": id}, nil
		})
	}
	s.change(mux, "POST /broadcasts/{id}/stop", "broadcast.stop", "", func(r *http.Request) (any, error) {
		d, err := s.deps()
		if err != nil {
			return nil, err
		}
		id := r.PathValue("id")
		noteOf(r).target = id
		if !d.StopBroadcast(id) {
			return nil, notFound("Siaran itu sudah selesai.")
		}
		return true, nil
	})
}

// planBroadcast reads the form and checks it against the live groups. It also
// returns the id of the attached file, if any.
func (s *Server) planBroadcast(r *http.Request) (*commands.Broadcast, string, error) {
	d, err := s.deps()
	if err != nil {
		return nil, "", err
	}
	var body struct {
		Status  bool     `json:"status"`
		Text    string   `json:"text"`
		Media   string   `json:"media"`
		Targets []string `json:"targets"`
	}
	if err := decode(r, &body); err != nil {
		return nil, "", err
	}
	req := commands.BroadcastRequest{Status: body.Status, Text: body.Text}
	for _, id := range body.Targets {
		jid, ok := s.auth.open(id)
		if !ok {
			return nil, "", badRequest("Salah satu grup tidak dikenal. Muat ulang halaman.")
		}
		req.Targets = append(req.Targets, jid)
	}
	if body.Media != "" {
		s.draftMu.Lock()
		draft := s.draft
		s.draftMu.Unlock()
		if draft == nil || draft.id != body.Media || time.Since(draft.at) > draftFresh {
			return nil, "", badRequest("Medianya sudah tidak tersimpan. Pilih lagi filenya.")
		}
		if req.Media, err = os.ReadFile(draft.path); err != nil {
			return nil, "", fmt.Errorf("panel: broadcast media: %w", err)
		}
		req.Mime = draft.mime
	}
	b, err := d.PlanBroadcast(r.Context(), req)
	return b, body.Media, settingFailure(err)
}

// keepDraft streams the uploaded file to the temp folder, replacing the last.
func (s *Server) keepDraft(r *http.Request) (*mediaDraft, int64, error) {
	part, err := filePart(r)
	if err != nil {
		return nil, 0, err
	}
	dir := s.path(cmp.Or(s.opts.Env.TempRoot, ".tmp"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, 0, fmt.Errorf("panel: temp folder: %w", err)
	}
	f, err := os.CreateTemp(dir, "rhin-panel-*")
	if err != nil {
		return nil, 0, fmt.Errorf("panel: temp file: %w", err)
	}
	size, err := io.Copy(f, io.LimitReader(part, maxBroadcastMedia+1))
	head := make([]byte, 512)
	n, _ := f.ReadAt(head, 0)
	err = errors.Join(err, f.Close())
	kind := broadcastMime(head[:n])
	if err == nil && (size > maxBroadcastMedia || kind == "") {
		err = badRequest("Pilih gambar JPG atau PNG, atau video MP4.")
		if size > maxBroadcastMedia {
			err = tooBig(maxBroadcastMedia)
		}
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return nil, 0, err
	}
	draft := &mediaDraft{id: s.auth.seal("draft\n" + f.Name()), path: f.Name(), mime: kind, at: time.Now()}
	s.dropDraft("")
	s.draftMu.Lock()
	s.draft = draft
	s.draftMu.Unlock()
	return draft, size, nil
}

func broadcastMime(head []byte) string {
	kind := http.DetectContentType(head)
	if slices.Contains([]string{"image/jpeg", "image/png", "video/mp4"}, kind) {
		return kind
	}
	if len(head) > 12 && string(head[4:8]) == "ftyp" && !strings.HasPrefix(string(head[8:12]), "qt") {
		return "video/mp4"
	}
	return ""
}

// dropDraft deletes the waiting file; id "" means whichever it is.
func (s *Server) dropDraft(id string) {
	s.draftMu.Lock()
	defer s.draftMu.Unlock()
	if s.draft == nil || (id != "" && s.draft.id != id) {
		return
	}
	if err := os.Remove(s.draft.path); err != nil {
		s.opts.Logger.Warn("panel_draft_remove_failed", "err", err)
	}
	s.draft = nil
}

// firstOwner is the chat a preview goes to.
func (s *Server) firstOwner() string {
	owners := slices.Clone(s.opts.Env.BotOwnerNumbers)
	if s.opts.Config != nil {
		owners = append(owners, s.opts.Config.Snapshot().Owner...)
	}
	for _, o := range owners {
		if digits := credits.NormalizePhoneDigits(o); digits != "" {
			return digits + "@s.whatsapp.net"
		}
	}
	return ""
}
