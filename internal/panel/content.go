package panel

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/store"
)

const (
	wordDelete = "HAPUS"
)

type customView struct {
	ID      string `json:"id"`
	Chat    string `json:"chat"`
	Trigger string `json:"trigger"`
	Kind    string `json:"kind"`
	Text    string `json:"text"`
	At      int64  `json:"at"`
}

type contactView struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Number string `json:"number"`
}

func (s *Server) contentRoutes(mux *http.ServeMux) {
	s.stickerRoutes(mux)
	s.answerRoutes(mux)
	s.menuRoutes(mux)
}

func short(hash string) string { return hash[:min(12, len(hash))] }

// file serves one picture or sound. Its address holds the content's own hash,
// so the browser may keep it.
func (s *Server) file(mux *http.ServeMux, pattern string, h func(*http.Request) (string, []byte, error)) {
	mux.HandleFunc("GET /api/v1"+pattern, func(w http.ResponseWriter, r *http.Request) {
		kind, raw, err := h(r)
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		w.Header().Set("Content-Type", kind)
		w.Header().Set("Cache-Control", "private, max-age=86400")
		_, _ = w.Write(raw)
	})
}

func (s *Server) answerRoutes(mux *http.ServeMux) {
	s.get(mux, "/answers", func(r *http.Request) (any, error) {
		texts, err := s.opts.DB.ListAllCustomResponses(r.Context())
		if err != nil {
			return nil, err
		}
		media, err := s.opts.DB.ListAllCustomMediaCommands(r.Context())
		if err != nil {
			return nil, err
		}
		answers, cmds := []customView{}, []customView{}
		for _, t := range texts {
			answers = append(answers, customView{ID: s.auth.seal(t.ChatJID + "\n" + t.TriggerKey), Chat: s.chatName(t.ChatJID), Trigger: t.TriggerKey,
				Kind: t.LeafKind, Text: commands.ResponseText(t.Payload), At: t.UpdatedAt})
		}
		for _, m := range media {
			cmds = append(cmds, customView{ID: s.auth.seal(m.ChatJID + "\n" + m.MediaHash), Chat: s.chatName(m.ChatJID), Trigger: short(m.MediaHash),
				Kind: "media", Text: strings.TrimSpace(m.Command + " " + m.Args), At: m.UpdatedAt})
		}
		return map[string]any{"answers": answers, "media": cmds}, nil
	})
	s.change(mux, "POST /answers", "answer.add", "", func(r *http.Request) (any, error) {
		d, err := s.deps()
		if err != nil {
			return nil, err
		}
		var body struct {
			Chat    string `json:"chat"`
			Trigger string `json:"trigger"`
			Text    string `json:"text"`
		}
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		chat, ok := s.auth.open(body.Chat)
		if !ok || strings.Contains(chat, "\n") {
			return nil, badRequest("Pilih grupnya dulu.")
		}
		key, err := d.AddTextResponse(r.Context(), chat, body.Trigger, body.Text)
		noteOf(r).target, noteOf(r).after = chat, key
		return true, settingFailure(err)
	})
	remove := func(path, action string, del func(r *http.Request, chat, key string) error) {
		s.change(mux, "DELETE /"+path+"/{id}", action, "", func(r *http.Request) (any, error) {
			raw, _ := s.auth.open(r.PathValue("id"))
			chat, key, ok := strings.Cut(raw, "\n")
			if !ok {
				return nil, notFound("Data itu tidak ada.")
			}
			noteOf(r).target, noteOf(r).before = chat, key
			return true, del(r, chat, key)
		})
	}
	remove("answers", "answer.delete", func(r *http.Request, chat, key string) error {
		return s.opts.DB.DeleteCustomResponse(r.Context(), chat, key)
	})
	remove("media-commands", "mediacommand.delete", func(r *http.Request, chat, key string) error {
		return s.opts.DB.DeleteCustomMediaCommand(r.Context(), chat, key)
	})

	s.get(mux, "/notice-audio", func(r *http.Request) (any, error) {
		out := map[string][]string{}
		for _, name := range []string{store.WelcomeAudioList, store.LeaveAudioList} {
			urls, err := s.opts.DB.ListAudioURLs(r.Context(), name)
			if err != nil {
				return nil, err
			}
			out[name] = urls
		}
		return out, nil
	})
	audio := func(method, action string, run func(r *http.Request, d *commands.Deps, list, link string) error) {
		s.change(mux, method+" /notice-audio", action, "", func(r *http.Request) (any, error) {
			d, err := s.deps()
			if err != nil {
				return nil, err
			}
			var body struct {
				List string `json:"list"`
				URL  string `json:"url"`
			}
			if err := decode(r, &body); err != nil {
				return nil, err
			}
			if !store.ValidAudioList(body.List) {
				return nil, badRequest("Daftar itu tidak ada.")
			}
			noteOf(r).target, noteOf(r).after = body.List, linkHost(body.URL)
			return true, settingFailure(run(r, d, body.List, body.URL))
		})
	}
	audio("POST", "audio.add", func(r *http.Request, d *commands.Deps, list, link string) error {
		return d.AddNoticeAudio(r.Context(), list, link)
	})
	audio("DELETE", "audio.delete", func(r *http.Request, _ *commands.Deps, list, link string) error {
		n, err := s.opts.DB.DeleteAudioURLs(r.Context(), list, link)
		if err == nil && n == 0 {
			return notFound("Audio itu sudah tidak ada.")
		}
		return err
	})

	s.get(mux, "/badwords", func(r *http.Request) (any, error) {
		words, err := s.opts.DB.ListBadwords(r.Context())
		return map[string]any{"words": words, "max": store.MaxBadwords}, err
	})
	words := func(method, action string, run func(r *http.Request, words []string) (int, error)) {
		s.change(mux, method+" /badwords", action, "", func(r *http.Request) (any, error) {
			var body struct {
				Words []string `json:"words"`
			}
			if err := decode(r, &body); err != nil {
				return nil, err
			}
			n, err := run(r, body.Words)
			noteOf(r).after = fmt.Sprintf("%d kata", n)
			switch {
			case errors.Is(err, store.ErrBadwordFull):
				return nil, badRequest(fmt.Sprintf("Paling banyak %d kata. Tidak ada yang ditambahkan.", store.MaxBadwords))
			case errors.Is(err, store.ErrBadwordInvalid):
				return nil, badRequest(fmt.Sprintf("Tidak ada kata yang bisa dipakai. Panjangnya %d sampai %d huruf.", store.MinBadwordRunes, store.MaxBadwordRunes))
			}
			return map[string]int{"changed": n}, err
		})
	}
	words("POST", "badword.add", func(r *http.Request, list []string) (int, error) {
		added, err := s.opts.DB.AddBadwords(r.Context(), list)
		return len(added), err
	})
	words("DELETE", "badword.delete", func(r *http.Request, list []string) (int, error) {
		n, err := s.opts.DB.DeleteBadwords(r.Context(), list)
		return int(n), err
	})
}

func linkHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}

func (s *Server) menuRoutes(mux *http.ServeMux) {
	s.get(mux, "/menu", func(*http.Request) (any, error) {
		d, err := s.configured()
		if err != nil {
			return nil, err
		}
		cfg := d.Config.Snapshot()
		kind, data, _ := d.MenuMedia()
		contacts := []contactView{}
		for _, c := range d.OwnerContacts() {
			contacts = append(contacts, contactView{ID: s.auth.seal("contact\n" + c.Number), Name: c.Name, Number: maskID(c.Number)})
		}
		return map[string]any{"media": kind, "mediaBytes": len(data), "contacts": contacts, "groupLinks": list(cfg.Cfg.GCURLs),
			"voices": commands.ResolveVoices(cfg.TTSVoices), "ownVoices": len(cfg.TTSVoices) > 0, "voice": cfg.Cfg.AIVoice}, nil
	})
	mux.HandleFunc("GET /api/v1/menu/media", func(w http.ResponseWriter, r *http.Request) {
		d, err := s.deps()
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		kind, data, ok := d.MenuMedia()
		if !ok {
			s.writeError(w, r, notFound("Menu memakai gambar bawaan."))
			return
		}
		w.Header().Set("Content-Type", map[string]string{"image": "image/jpeg", "video": "video/mp4"}[kind])
		_, _ = w.Write(data)
	})
	s.change(mux, "POST /menu/media", "menu.media", "", func(r *http.Request) (any, error) {
		d, err := s.deps()
		if err != nil {
			return nil, err
		}
		data, err := s.upload(r, media.MaxMenuVideoBytes)
		if err != nil {
			return nil, err
		}
		return true, settingFailure(d.SetMenuMedia(data))
	})
	s.change(mux, "DELETE /menu/media", "menu.media_reset", "", func(*http.Request) (any, error) {
		d, err := s.deps()
		if err != nil {
			return nil, err
		}
		return true, d.ResetMenuMedia()
	})
	s.change(mux, "POST /menu/contacts", "menu.contact_add", "", func(r *http.Request) (any, error) {
		d, err := s.configured()
		if err != nil {
			return nil, err
		}
		var body commands.OwnerContact
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		noteOf(r).target, noteOf(r).stored = body.Name, true
		return true, settingFailure(d.AddOwnerContact(store.OriginPanel, body.Name, body.Number))
	})
	s.change(mux, "DELETE /menu/contacts/{id}", "menu.contact_delete", "", func(r *http.Request) (any, error) {
		d, err := s.configured()
		if err != nil {
			return nil, err
		}
		raw, _ := s.auth.open(r.PathValue("id"))
		number, ok := strings.CutPrefix(raw, "contact\n")
		if !ok {
			return nil, notFound("Kontak itu tidak ada.")
		}
		noteOf(r).stored = true
		return true, settingFailure(d.RemoveOwnerContact(store.OriginPanel, number))
	})
	for method, add := range map[string]bool{"POST": true, "DELETE": false} {
		s.change(mux, method+" /menu/group-links", "menu.group_link", "", func(r *http.Request) (any, error) {
			d, err := s.configured()
			if err != nil {
				return nil, err
			}
			var body struct {
				URL string `json:"url"`
			}
			if err := decode(r, &body); err != nil {
				return nil, err
			}
			noteOf(r).stored = true
			return true, settingFailure(d.ChangeGroupLinks(store.OriginPanel, body.URL, add))
		})
	}
	s.change(mux, "PUT /menu/voices", "menu.voices", "", func(r *http.Request) (any, error) {
		d, err := s.configured()
		if err != nil {
			return nil, err
		}
		var body struct {
			Voices []string `json:"voices"`
			Voice  string   `json:"voice"`
		}
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		noteOf(r).stored = true
		return true, settingFailure(d.SetVoices(store.OriginPanel, body.Voices, body.Voice))
	})
}
