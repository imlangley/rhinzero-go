package panel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/imlangley/rhinzero-go/internal/botlabel"
	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/credits"
	"github.com/imlangley/rhinzero-go/internal/store"
)

const (
	maxPhotoBytes = 10 << 20
	maxOffHours   = 24 * 30
)

// deps returns the wired bot or the "still starting" answer.
func (s *Server) deps() (*commands.Deps, error) {
	rt := s.runtime.Load()
	if rt == nil || rt.Deps == nil {
		return nil, errStarting
	}
	return rt.Deps, nil
}

func (s *Server) configured() (*commands.Deps, error) {
	d, err := s.deps()
	if err != nil {
		return nil, err
	}
	if d.Config == nil {
		return nil, &apiError{status: 503, code: "no_config", message: "config.json belum dimuat, jadi setelan tidak bisa dibuka."}
	}
	return d, nil
}

// settingFailure turns a refused value into a 400 with its own sentence.
func settingFailure(err error) error {
	var refused *commands.SettingError
	if errors.As(err, &refused) {
		return badRequest(refused.Text)
	}
	return err
}

type ownerView struct {
	ID         string `json:"id"`
	Number     string `json:"number"`
	FromServer bool   `json:"fromServer"`
}

type offlineView struct {
	On     bool   `json:"on"`
	Reason string `json:"reason"`
	Since  int64  `json:"since"`
}

type labelView struct {
	Mode      string `json:"mode"` // text | on | off
	Inherited bool   `json:"inherited"`
	Text      string `json:"text"`
	Shown     string `json:"shown"`
	ExpiresAt int64  `json:"expiresAt"`
}

func (s *Server) settingRoutes(mux *http.ServeMux) {
	s.get(mux, "/settings", func(r *http.Request) (any, error) {
		d, err := s.configured()
		if err != nil {
			return nil, err
		}
		version := d.Config.Version()
		out := map[string]any{"version": version, "settings": d.Settings()}
		owners := []ownerView{}
		for _, o := range d.Owners() {
			owners = append(owners, ownerView{ID: s.auth.seal(o.JID), Number: maskID(o.JID), FromServer: o.FromServer})
		}
		out["owners"] = owners
		offline := offlineView{}
		if o := d.Config.Snapshot().Cfg.Offline; o != nil {
			offline = offlineView{On: true, Reason: o.Reason, Since: o.Time}
		}
		out["offline"] = offline
		if d.BotLabels != nil {
			v, err := d.BotLabels.View(r.Context(), store.BotLabelAbout)
			if err != nil {
				return nil, err
			}
			out["about"] = labelView{Mode: v.Mode, Inherited: v.Inherited, Text: v.Text, Shown: v.Shown, ExpiresAt: v.ExpiresAt}
		}
		return out, nil
	})
	// Config changes are logged by the config observer, with old and new values.
	onConfig := func(pattern, action, confirm string, h func(r *http.Request, d *commands.Deps) error) {
		s.change(mux, pattern, action, confirm, func(r *http.Request) (any, error) {
			d, err := s.configured()
			if err != nil {
				return nil, err
			}
			noteOf(r).stored = true
			if err := h(r, d); err != nil {
				return nil, settingFailure(err)
			}
			return map[string]uint64{"version": d.Config.Version()}, nil
		})
	}
	onConfig("PATCH /settings", "settings", "", func(r *http.Request, d *commands.Deps) error {
		var body struct {
			Version uint64 `json:"version"`
			Key     string `json:"key"`
			Value   string `json:"value"`
		}
		if err := decode(r, &body); err != nil {
			return err
		}
		if body.Version == 0 {
			return badRequest("Nomor versi setelan tidak ada. Muat ulang halaman.")
		}
		noteOf(r).target = body.Key
		return d.ChangeSetting(r.Context(), store.OriginPanel, body.Version, body.Key, body.Value)
	})
	onConfig("POST /offline", "settings", "", func(r *http.Request, d *commands.Deps) error {
		var body struct {
			On     bool   `json:"on"`
			Reason string `json:"reason"`
		}
		if err := decode(r, &body); err != nil {
			return err
		}
		return d.SetOffline(store.OriginPanel, body.On, body.Reason)
	})
	onConfig("POST /owners", "owner.add", "OWNER", func(r *http.Request, d *commands.Deps) error {
		var body struct {
			Number string `json:"number"`
		}
		if err := decode(r, &body); err != nil {
			return err
		}
		return d.ChangeOwner(store.OriginPanel, body.Number, true)
	})
	onConfig("DELETE /owners/{id}", "owner.remove", "OWNER", func(r *http.Request, d *commands.Deps) error {
		jid, ok := s.auth.open(r.PathValue("id"))
		if !ok {
			return notFound("Owner itu tidak ditemukan.")
		}
		noteOf(r).target = jid
		return d.ChangeOwner(store.OriginPanel, jid, false)
	})
	s.change(mux, "POST /bot-photo", "bot.photo", "", func(r *http.Request) (any, error) {
		d, err := s.deps()
		if err != nil {
			return nil, err
		}
		data, err := s.upload(r, maxPhotoBytes)
		if err != nil {
			return nil, err
		}
		return true, settingFailure(d.SetBotPhoto(r.Context(), data))
	})
	s.change(mux, "PATCH /about", "bot.about", "", func(r *http.Request) (any, error) {
		return true, s.changeLabel(r, store.BotLabelAbout, botlabel.MaxAboutRunes)
	})

	s.get(mux, "/commands", s.commandList)
	s.change(mux, "POST /commands/{name}/off", "command.off", "", func(r *http.Request) (any, error) {
		name, err := s.commandName(r)
		if err != nil {
			return nil, err
		}
		var body struct {
			Reason string `json:"reason"`
			Hours  int    `json:"hours"`
			Owner  bool   `json:"owner"`
		}
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		reason, err := reasonOf(body.Reason)
		if err != nil {
			return nil, err
		}
		if body.Hours < 0 || body.Hours > maxOffHours {
			return nil, badRequest("Lamanya paling panjang 30 hari.")
		}
		o := store.CommandOverride{Command: name, Reason: reason, ForOwner: body.Owner}
		if body.Hours > 0 {
			o.ExpiresAt = time.Now().Add(time.Duration(body.Hours) * time.Hour).UnixMilli()
		}
		noteOf(r).target, noteOf(r).stored = name, true
		if err := s.opts.DB.SetCommandOverride(r.Context(), o); err != nil {
			return nil, err
		}
		return true, s.loadOverrides(r.Context())
	})
	s.change(mux, "POST /commands/{name}/on", "command.on", "", func(r *http.Request) (any, error) {
		name, err := s.commandName(r)
		if err != nil {
			return nil, err
		}
		noteOf(r).target, noteOf(r).stored = name, true
		if err := s.opts.DB.DeleteCommandOverride(r.Context(), name); err != nil {
			return nil, err
		}
		return true, s.loadOverrides(r.Context())
	})
}

// changeLabel saves the About or a group tag through the label service.
func (s *Server) changeLabel(r *http.Request, scope string, maxRunes int) error {
	d, err := s.deps()
	if err != nil {
		return err
	}
	if d.BotLabels == nil {
		return errOffline
	}
	var body struct {
		Mode  string `json:"mode"`
		Text  string `json:"text"`
		Hours int    `json:"hours"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	n := noteOf(r)
	n.target, n.after = scope, body.Mode
	if body.Mode != "text" {
		if !slices.Contains([]string{"on", "off", ""}, body.Mode) || (body.Mode == "" && scope == store.BotLabelAbout) {
			return badRequest("Pilihan itu tidak ada.")
		}
		return s.labelResult(d.BotLabels.SetMode(r.Context(), scope, body.Mode))
	}
	text := strings.Join(strings.Fields(body.Text), " ")
	if text == "" || utf8.RuneCountInString(text) > maxRunes {
		return badRequest(fmt.Sprintf("Tulisannya harus 1 sampai %d huruf.", maxRunes))
	}
	if body.Hours < 0 || body.Hours > maxOffHours {
		return badRequest("Lamanya paling panjang 30 hari.")
	}
	n.after = text
	return s.labelResult(d.BotLabels.SetText(r.Context(), scope, text, time.Duration(body.Hours)*time.Hour))
}

func (s *Server) labelResult(err error) error {
	if err == nil {
		return nil
	}
	s.opts.Logger.Warn("panel_label_failed", "err", err)
	return &apiError{status: 502, code: "whatsapp_refused", message: "Sudah disimpan, tapi WhatsApp belum menerimanya. Bot mencoba lagi sendiri.", unknown: true}
}

func tooBig(limit int64) error {
	return badRequest(fmt.Sprintf("File terlalu besar, paling besar %d MB.", limit>>20))
}

// filePart opens the one file of a multipart form.
func filePart(r *http.Request) (io.Reader, error) {
	form, err := r.MultipartReader()
	if err != nil {
		return nil, badRequest("Pilih file dulu.")
	}
	part, err := form.NextPart()
	if err != nil || part.FormName() != "file" {
		return nil, badRequest("Pilih file dulu.")
	}
	return part, nil
}

// upload reads one file from a multipart form without touching the disk.
func (s *Server) upload(r *http.Request, limit int64) ([]byte, error) {
	part, err := filePart(r)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(part, limit+1))
	if err != nil {
		return nil, badRequest("File tidak sampai utuh. Coba lagi.")
	}
	if int64(len(data)) > limit {
		return nil, tooBig(limit)
	}
	if len(data) == 0 {
		return nil, badRequest("File itu kosong.")
	}
	return data, nil
}

// loadOverrides refreshes the switched-off commands the dispatcher checks.
func (s *Server) loadOverrides(ctx context.Context) error {
	list, err := s.opts.DB.ListCommandOverrides(ctx, time.Now())
	if err != nil {
		return err
	}
	byName := make(map[string]store.CommandOverride, len(list))
	for _, o := range list {
		byName[o.Command] = o
	}
	s.overrides.Store(&byName)
	return nil
}

func (s *Server) override(command string) (store.CommandOverride, bool) {
	byName := s.overrides.Load()
	if byName == nil {
		return store.CommandOverride{}, false
	}
	o, ok := (*byName)[command]
	return o, ok && (o.ExpiresAt == 0 || o.ExpiresAt > time.Now().UnixMilli())
}

// Blocked is the dispatcher's check for a command switched off for everyone.
func (s *Server) Blocked(command string, owner bool) (string, bool) {
	o, off := s.override(command)
	if !off || (owner && !o.ForOwner) {
		return "", false
	}
	return "perintah ini lagi dimatiin sementara: " + o.Reason, true
}

func (s *Server) commandName(r *http.Request) (string, error) {
	d, err := s.deps()
	if err != nil {
		return "", err
	}
	route, ok := d.Router.Lookup(r.PathValue("name"))
	if !ok || route.Spec.Hidden || route.Spec.OwnerOnly {
		return "", notFound("Perintah itu tidak ada di daftar.")
	}
	return route.Name(), nil
}

type commandView struct {
	Name     string                 `json:"name"`
	Aliases  []string               `json:"aliases,omitempty"`
	Category string                 `json:"category"`
	About    string                 `json:"about"`
	Cost     int                    `json:"cost"`
	Who      string                 `json:"who"` // all | admin | owner
	Where    string                 `json:"where,omitempty"`
	Off      *store.CommandOverride `json:"off,omitempty"`
	Runs     int64                  `json:"runs"`
	Failed   int64                  `json:"failed"`
	Average  int64                  `json:"averageMs"`
}

func (s *Server) commandList(r *http.Request) (any, error) {
	d, err := s.deps()
	if err != nil {
		return nil, err
	}
	metrics, err := s.stats.daily(r.Context(), store.MetricCommand, 7)
	if err != nil {
		return nil, err
	}
	totals := map[string]store.DailyMetric{}
	for _, m := range metrics {
		t := totals[m.Name]
		t.Count, t.Failed, t.TotalMS = t.Count+m.Count, t.Failed+m.Failed, t.TotalMS+m.TotalMS
		totals[m.Name] = t
	}
	out := []commandView{}
	for _, route := range d.Router.Routes() {
		spec := route.Spec
		if spec.Hidden {
			continue
		}
		v := commandView{Name: spec.Name, Aliases: spec.Aliases, Category: spec.Category, About: spec.Description, Cost: credits.CommandCost(spec.Name).Cost, Who: "all"}
		switch {
		case spec.OwnerOnly:
			v.Who = "owner"
		case spec.AdminOnly:
			v.Who = "admin"
		}
		switch {
		case spec.GroupOnly:
			v.Where = "group"
		case spec.PrivateOnly:
			v.Where = "private"
		}
		if o, off := s.override(spec.Name); off {
			v.Off = &o
		}
		if t := totals[spec.Name]; t.Count > 0 {
			v.Runs, v.Failed, v.Average = t.Count, t.Failed, t.TotalMS/t.Count
		}
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b commandView) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}
