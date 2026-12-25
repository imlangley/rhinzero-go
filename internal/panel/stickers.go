package panel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"io/fs"
	"net/http"
	"slices"
	"sync/atomic"
	"time"

	"github.com/HugoSmits86/nativewebp"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/media/ffmpeg"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
	"golang.org/x/image/draw"
)

const (
	stickerPage     = 60
	smallSide       = 128
	maxStickerFile  = 16 << 20
	maxStickerBulk  = 200
	maxAddedSticker = 1 << 20 // what WhatsApp still takes as a sticker
	twinBound       = 10 * time.Minute
	printSide       = 16
	twinCell        = 20 // of 255, the most one cell may differ
)

type stickerView struct {
	Hash     string `json:"hash"`
	Sound    string `json:"sound"`
	Animated bool   `json:"animated"`
	Legacy   bool   `json:"legacy"`
	Off      bool   `json:"off"`
	Locked   bool   `json:"locked"`
	Bytes    int64  `json:"bytes"`
	AddedAt  int64  `json:"addedAt"`
}

// stickerKinds are the filters of the sticker page.
var stickerKinds = map[string]func(pack.Item) bool{
	"":         func(pack.Item) bool { return true },
	"still":    func(i pack.Item) bool { return !i.Animated },
	"animated": func(i pack.Item) bool { return i.Animated },
	"sound":    func(i pack.Item) bool { return i.Sound != "" },
	"legacy":   func(i pack.Item) bool { return i.Legacy },
	"off":      func(i pack.Item) bool { return i.Off },
}

func (s *Server) stickers() (*commands.Deps, *pack.Store, error) {
	d, err := s.deps()
	if err != nil {
		return nil, nil, err
	}
	if d.PackStore == nil {
		return nil, nil, &apiError{status: 503, code: "no_stickers", message: "Tempat stiker tidak bisa dibuka."}
	}
	return d, d.PackStore, nil
}

func stickerFailure(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return notFound("Stiker itu sudah tidak ada.")
	}
	return err
}

func (s *Server) stickerRoutes(mux *http.ServeMux) {
	s.get(mux, "/stickers", func(r *http.Request) (any, error) {
		_, store, err := s.stickers()
		if err != nil {
			return nil, err
		}
		keep, ok := stickerKinds[r.URL.Query().Get("kind")]
		if !ok {
			return nil, badRequest("Saringan itu tidak ada.")
		}
		items, err := store.Items(r.Context())
		if err != nil {
			return nil, err
		}
		meta, err := store.Meta(r.Context())
		if err != nil {
			return nil, err
		}
		var bytes int64
		counts := map[string]int{}
		for _, i := range items {
			bytes += i.Bytes
			for kind, match := range stickerKinds {
				if match(i) {
					counts[kind]++
				}
			}
		}
		items = slices.DeleteFunc(items, func(i pack.Item) bool { return !keep(i) })
		page := intParam(r, "page", 0, 10_000)
		list := []stickerView{}
		for _, i := range items[min(page*stickerPage, len(items)):min((page+1)*stickerPage, len(items))] {
			list = append(list, stickerView(i))
		}
		return map[string]any{"items": list, "total": len(items), "pageSize": stickerPage, "counts": counts, "bytes": bytes,
			"name": meta.Name, "publisher": meta.Publisher}, nil
	})
	// Everything behind one filter, to choose it all at once.
	s.get(mux, "/sticker-choices", func(r *http.Request) (any, error) {
		_, store, err := s.stickers()
		if err != nil {
			return nil, err
		}
		keep, ok := stickerKinds[r.URL.Query().Get("kind")]
		if !ok {
			return nil, badRequest("Saringan itu tidak ada.")
		}
		items, err := store.Items(r.Context())
		if err != nil {
			return nil, err
		}
		off := map[string]bool{}
		for _, i := range items {
			if v := stickerView(i); keep(i) && !v.Locked {
				off[v.Hash] = v.Off
			}
		}
		return off, nil
	})
	s.file(mux, "/stickers/{hash}", func(r *http.Request) (string, []byte, error) {
		_, store, err := s.stickers()
		if err != nil {
			return "", nil, err
		}
		raw, err := store.Raw(r.PathValue("hash"))
		return "image/webp", raw, stickerFailure(err)
	})
	s.file(mux, "/sticker-sounds/{key}", func(r *http.Request) (string, []byte, error) {
		_, store, err := s.stickers()
		if err != nil {
			return "", nil, err
		}
		raw, err := store.RawSound(r.PathValue("key"))
		return "audio/ogg", raw, stickerFailure(err)
	})
	// A small still picture for the grid: the originals can be a megabyte each.
	s.file(mux, "/stickers/{hash}/small", func(r *http.Request) (string, []byte, error) {
		_, store, err := s.stickers()
		if err != nil {
			return "", nil, err
		}
		raw, err := s.smallSticker(store, r.PathValue("hash"))
		return "image/webp", raw, stickerFailure(err)
	})
	s.get(mux, "/sticker-twins", s.stickerTwins)
	s.change(mux, "POST /stickers", "sticker.add", s.addSticker)
	for path, off := range map[string]bool{"off": true, "on": false} {
		s.change(mux, "POST /sticker-bulk/"+path, "sticker.bulk_"+path, func(r *http.Request) (any, error) {
			return s.eachSticker(r, func(ctx context.Context, store *pack.Store, hash string) error { return store.SetOff(ctx, hash, off) })
		})
	}
	s.change(mux, "POST /sticker-bulk/delete", "sticker.bulk_delete", func(r *http.Request) (any, error) {
		return s.eachSticker(r, func(ctx context.Context, store *pack.Store, hash string) error {
			// Deleting needs "off" first; the owner chose to delete, so both happen here.
			if err := store.SetOff(ctx, hash, true); err != nil {
				return err
			}
			return store.Delete(ctx, hash)
		})
	})
	for path, off := range map[string]bool{"off": true, "on": false} {
		s.change(mux, "POST /stickers/{hash}/"+path, "sticker."+path, func(r *http.Request) (any, error) {
			_, store, err := s.stickers()
			if err != nil {
				return nil, err
			}
			hash := r.PathValue("hash")
			noteOf(r).target = short(hash)
			return true, stickerFailure(store.SetOff(r.Context(), hash, off))
		})
	}
	s.change(mux, "DELETE /stickers/{hash}", "sticker.delete", func(r *http.Request) (any, error) {
		_, store, err := s.stickers()
		if err != nil {
			return nil, err
		}
		hash := r.PathValue("hash")
		noteOf(r).target = short(hash)
		if err := store.Delete(r.Context(), hash); errors.Is(err, pack.ErrStillOn) {
			return nil, conflict("still_on", "Matikan stikernya dulu, baru bisa dihapus.")
		} else if err != nil {
			return nil, stickerFailure(err)
		}
		return true, nil
	})
	s.change(mux, "PUT /sticker-pack", "sticker.pack", func(r *http.Request) (any, error) {
		_, store, err := s.stickers()
		if err != nil {
			return nil, err
		}
		var body struct {
			Name      string `json:"name"`
			Publisher string `json:"publisher"`
		}
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		if len(body.Name) > pack.MaxPackMetaLen || len(body.Publisher) > pack.MaxPackMetaLen {
			return nil, badRequest(fmt.Sprintf("Nama dan penerbit paling panjang %d huruf.", pack.MaxPackMetaLen))
		}
		was, err := store.Meta(r.Context())
		if err != nil {
			return nil, err
		}
		n := noteOf(r)
		n.before, n.after = was.Name+" / "+was.Publisher, body.Name+" / "+body.Publisher
		return true, store.SetMeta(r.Context(), pack.PackMeta{Name: body.Name, Publisher: body.Publisher})
	})
}

// smallSticker is the grid picture of a sticker.
func (s *Server) smallSticker(store *pack.Store, hash string) ([]byte, error) {
	raw, err := store.Raw(hash)
	if err != nil {
		return nil, err
	}
	// Decoding holds a full canvas, so a few at a time is enough.
	s.drawing <- struct{}{}
	defer func() { <-s.drawing }()
	img, err := ffmpeg.StickerPreview(raw)
	if err != nil {
		return raw, nil //nolint:nilerr // the browser may still know how to show it
	}
	var buf bytes.Buffer
	if err := nativewebp.Encode(&buf, fit(img, smallSide), nil); err != nil {
		return nil, fmt.Errorf("panel: small sticker: %w", err)
	}
	return buf.Bytes(), nil
}

// fit scales a picture down into a square of side pixels.
func fit(img image.Image, side int) *image.NRGBA {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if big := max(w, h); big > side {
		w, h = max(1, w*side/big), max(1, h*side/big)
	}
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.ApproxBiLinear.Scale(out, out.Bounds(), img, b, draw.Src, nil)
	return out
}

// eachSticker runs one change on every chosen sticker and counts the rest.
func (s *Server) eachSticker(r *http.Request, do func(ctx context.Context, store *pack.Store, hash string) error) (any, error) {
	_, store, err := s.stickers()
	if err != nil {
		return nil, err
	}
	var body struct {
		Hashes []string `json:"hashes"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	if len(body.Hashes) == 0 || len(body.Hashes) > maxStickerBulk {
		return nil, badRequest(fmt.Sprintf("Pilih 1 sampai %d stiker.", maxStickerBulk))
	}
	done := []string{}
	for _, hash := range body.Hashes {
		if err := do(r.Context(), store, hash); err == nil {
			done = append(done, hash)
		} else if !errors.Is(err, fs.ErrNotExist) {
			noteOf(r).after = fmt.Sprintf("%d stiker", len(done))
			return nil, err
		}
	}
	noteOf(r).after = fmt.Sprintf("%d stiker", len(done))
	return map[string]any{"done": done}, nil
}

// addSticker converts an uploaded file and puts it in the shared pool.
func (s *Server) addSticker(r *http.Request) (any, error) {
	d, store, err := s.stickers()
	if err != nil {
		return nil, err
	}
	data, err := s.upload(r, maxStickerFile)
	if err != nil {
		return nil, err
	}
	ctx, release, err := media.AcquirePayload(r.Context())
	if err != nil {
		return nil, fmt.Errorf("panel: media slot: %w", err)
	}
	defer release()
	webp, err := d.MakeSticker(ctx, data)
	if err = settingFailure(err); asAPIError(err) != nil {
		return nil, err
	}
	if err != nil {
		s.opts.Logger.Warn("panel_sticker_convert_failed", "err", err)
		return nil, badRequest("File itu tidak bisa dijadikan stiker.")
	}
	if len(webp) > maxAddedSticker {
		return nil, badRequest("Hasil stikernya terlalu besar. Pakai gambar atau video yang lebih pendek.")
	}
	sum := sha256.Sum256(webp)
	hash := hex.EncodeToString(sum[:])
	if err := store.Capture(ctx, "panel", webp); err != nil {
		return nil, err
	}
	noteOf(r).target = short(hash)
	if _, err := store.Raw(hash); err != nil {
		return nil, conflict("switched_off", "Stiker ini pernah dihapus atau dimatikan, jadi tidak dimasukkan lagi.")
	}
	return map[string]string{"hash": hash}, nil
}

// stickerPrint is a tiny copy of a sticker with its transparency.
// shortcut: 1 KB per sticker stays in memory, fine up to some ten thousand.
type stickerPrint struct {
	pix [printSide * printSide * 4]uint8
	ok  bool
}

func printOf(img image.Image) stickerPrint {
	small := image.NewRGBA(image.Rect(0, 0, printSide, printSide))
	draw.BiLinear.Scale(small, small.Bounds(), img, img.Bounds(), draw.Src, nil)
	p := stickerPrint{ok: true}
	copy(p.pix[:], small.Pix)
	return p
}

// like is strict on every cell: text stickers differ only in a few of them.
func (p *stickerPrint) like(q *stickerPrint) bool {
	if !p.ok || !q.ok {
		return false
	}
	for i, v := range p.pix {
		if d := int(v) - int(q.pix[i]); d > twinCell || d < -twinCell {
			return false
		}
	}
	return true
}

// twinSearch is the progress of the running or last search.
type twinSearch struct {
	done, total atomic.Int64
	prints      map[string]*stickerPrint // read by one search at a time
}

type twinView struct {
	Done   int64           `json:"done"`
	Total  int64           `json:"total"`
	Ready  bool            `json:"ready"`
	Groups [][]stickerView `json:"groups"`
}

// stickerTwins looks for stickers that show the same picture. Every sticker is
// decoded once, in the background; asking again returns the progress.
func (s *Server) stickerTwins(r *http.Request) (any, error) {
	_, store, err := s.stickers()
	if err != nil {
		return nil, err
	}
	items, err := store.Items(r.Context())
	if err != nil {
		return nil, err
	}
	if !s.looking.TryLock() {
		return twinView{Done: s.twins.done.Load(), Total: s.twins.total.Load(), Groups: [][]stickerView{}}, nil
	}
	missing := slices.DeleteFunc(slices.Clone(items), func(i pack.Item) bool { _, ok := s.twins.prints[i.Hash]; return ok })
	if len(missing) == 0 {
		defer s.looking.Unlock()
		return twinView{Ready: true, Done: int64(len(items)), Total: int64(len(items)), Groups: twinGroups(items, s.twins.prints)}, nil
	}
	s.twins.total.Store(int64(len(items)))
	s.twins.done.Store(int64(len(items) - len(missing)))
	s.background("twins", twinBound, func(ctx context.Context) {
		defer s.looking.Unlock()
		if s.twins.prints == nil {
			s.twins.prints = map[string]*stickerPrint{}
		}
		for _, i := range missing {
			if ctx.Err() != nil {
				return
			}
			var p stickerPrint // a sticker that cannot be read is like nothing
			if raw, err := store.Raw(i.Hash); err == nil {
				if img, err := ffmpeg.StickerPreview(raw); err == nil {
					p = printOf(img)
				}
			}
			s.twins.prints[i.Hash] = &p
			s.twins.done.Add(1)
		}
	})
	return twinView{Done: int64(len(items) - len(missing)), Total: int64(len(items)), Groups: [][]stickerView{}}, nil
}

// twinGroups puts each sticker with the first one it looks like.
// shortcut: compares every pair, fine up to some ten thousand stickers.
func twinGroups(items []pack.Item, prints map[string]*stickerPrint) [][]stickerView {
	out := [][]stickerView{}
	used := make([]bool, len(items))
	for i, a := range items {
		if used[i] {
			continue
		}
		group := []stickerView{stickerView(a)}
		for j := i + 1; j < len(items); j++ {
			if b := items[j]; !used[j] && a.Animated == b.Animated && prints[a.Hash].like(prints[b.Hash]) {
				used[j] = true
				group = append(group, stickerView(b))
			}
		}
		if len(group) > 1 {
			out = append(out, group)
		}
	}
	return out
}
