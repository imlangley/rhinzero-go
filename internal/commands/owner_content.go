package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	aitools "github.com/imlangley/rhinzero-go/internal/ai/tools"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// owner_content.go is what the panel changes besides settings: automatic
// answers, the menu media, contacts, group links and voices.

const (
	maxOwnerContacts = 10
	maxVoices        = 60
	maxAnswerRunes   = 4000
)

// AddTextResponse stores an automatic text answer for one chat.
func (dp *Deps) AddTextResponse(ctx context.Context, chat, trigger, text string) (string, error) {
	key := store.NormalizeCustomTrigger(trigger)
	text = strings.TrimSpace(text)
	if key == "" || len(key) > store.MaxCustomTriggerBytes {
		return "", &SettingError{Text: "Kata pemicunya kosong atau terlalu panjang."}
	}
	if n := len([]rune(text)); n == 0 || n > maxAnswerRunes {
		return "", &SettingError{Text: fmt.Sprintf("Isi balasan 1 sampai %d huruf.", maxAnswerRunes)}
	}
	payload, err := proto.Marshal(&waE2E.Message{Conversation: proto.String(text)})
	if err != nil {
		return "", fmt.Errorf("encode answer: %w", err)
	}
	_, err = dp.DB.PutCustomResponse(ctx, chat, key, "text", payload)
	if errors.Is(err, store.ErrCustomCapReached) {
		return "", &SettingError{Text: fmt.Sprintf("Chat itu sudah punya %d balasan otomatis. Hapus satu dulu.", store.MaxCustomResponsesPerChat)}
	}
	return key, err
}

// ResponseText reads the words of a stored text answer.
func ResponseText(payload []byte) string {
	msg, _, err := store.DecodeCustomPayload(payload)
	if err != nil {
		return ""
	}
	if t := msg.GetConversation(); t != "" {
		return t
	}
	return msg.GetExtendedTextMessage().GetText()
}

// AddNoticeAudio adds a public audio link to the welcome or leave list.
func (dp *Deps) AddNoticeAudio(ctx context.Context, list, link string) error {
	link = strings.TrimSpace(link)
	if _, err := aitools.ValidatePublicURL(ctx, link, nil); err != nil {
		return &SettingError{Text: "Tautan audio itu tidak bisa dipakai. Pakai tautan publik https."}
	}
	switch err := dp.DB.AppendAudioURL(ctx, list, link); {
	case errors.Is(err, store.ErrAudioListFull):
		return &SettingError{Text: fmt.Sprintf("Daftarnya sudah penuh, paling banyak %d audio.", store.MaxAudioListEntries)}
	case errors.Is(err, store.ErrAudioURLInvalid), errors.Is(err, store.ErrAudioListInvalid):
		return &SettingError{Text: "Tautan audio itu tidak bisa dipakai. Pakai tautan publik https."}
	default:
		return err
	}
}

// MenuMedia returns the picture or video shown above the menu.
func (dp *Deps) MenuMedia() (kind string, data []byte, ok bool) { return dp.menuMedia() }

// SetMenuMedia replaces it, with the same checks as .setthumb.
func (dp *Deps) SetMenuMedia(data []byte) error {
	kind, err := normalizeMenuMedia(data, ingest.Envelope{})
	if err != nil {
		return &SettingError{Text: fmt.Sprintf("Pilih gambar sampai %d MB atau video MP4 sampai %d MB.", menuImageInputCap>>20, menuVideoCap>>20)}
	}
	return dp.saveMenuMedia(kind, data)
}

// ResetMenuMedia returns to the bundled picture.
func (dp *Deps) ResetMenuMedia() error { return dp.removeMenuMedia() }

// ChangeGroupLinks adds or removes one group invite link.
func (dp *Deps) ChangeGroupLinks(origin, link string, add bool) error {
	link = normalizeGCURL(link)
	if link == "" {
		return &SettingError{Text: "Itu bukan tautan undangan grup WhatsApp."}
	}
	changed, err := dp.changeGroupLinks(origin, add, []string{link}, 0)
	switch {
	case errors.Is(err, errGCURLFull):
		return &SettingError{Text: fmt.Sprintf("Sudah ada %d tautan. Hapus satu dulu.", maxGCURLs)}
	case err == nil && len(changed) == 0 && add:
		return &SettingError{Text: "Tautan itu sudah ada di daftar."}
	case err == nil && len(changed) == 0:
		return &SettingError{Text: "Tautan itu sudah tidak ada di daftar."}
	}
	return err
}

// OwnerContact is one card .owner sends.
type OwnerContact struct {
	Name   string `json:"name"`
	Number string `json:"number"`
}

// OwnerContacts lists the contacts set in config.json; .owner falls back to the
// owners when there are none.
func (dp *Deps) OwnerContacts() []OwnerContact {
	var out []OwnerContact
	for _, raw := range dp.Config.Snapshot().Cfg.Menu.OwnerContacts {
		if c, ok := parseOwnerContact(raw); ok {
			out = append(out, OwnerContact{Name: c.DisplayName, Number: c.Number})
		}
	}
	return out
}

// AddOwnerContact adds one card to .owner.
func (dp *Deps) AddOwnerContact(origin, name, number string) error {
	name, number = strings.TrimSpace(name), strings.TrimSpace(number)
	digits := digitsOnly(number)
	if n := len([]rune(name)); n == 0 || n > maxNameRunes {
		return &SettingError{Text: fmt.Sprintf("Nama kontak 1 sampai %d huruf.", maxNameRunes)}
	}
	if len(digits) < 8 || len(digits) > 15 || digits[0] == '0' {
		return &SettingError{Text: "Tulis nomor lengkap dengan kode negara, misalnya 62."}
	}
	raw, err := json.Marshal(map[string]string{"number": digits, "displayName": name})
	if err != nil {
		return fmt.Errorf("encode contact: %w", err)
	}
	return dp.Config.UpdateFrom(origin, 0, func(fc *config.FileConfig) error {
		if len(fc.Cfg.Menu.OwnerContacts) >= maxOwnerContacts {
			return &SettingError{Text: fmt.Sprintf("Paling banyak %d kontak.", maxOwnerContacts)}
		}
		fc.Cfg.Menu.OwnerContacts = append(slices.Clone(fc.Cfg.Menu.OwnerContacts), raw)
		return nil
	})
}

// RemoveOwnerContact removes the card with this number.
func (dp *Deps) RemoveOwnerContact(origin, number string) error {
	return dp.Config.UpdateFrom(origin, 0, func(fc *config.FileConfig) error {
		kept := slices.DeleteFunc(slices.Clone(fc.Cfg.Menu.OwnerContacts), func(raw json.RawMessage) bool {
			c, ok := parseOwnerContact(raw)
			return ok && c.Number == number
		})
		if len(kept) == len(fc.Cfg.Menu.OwnerContacts) {
			return &SettingError{Text: "Kontak itu sudah tidak ada."}
		}
		fc.Cfg.Menu.OwnerContacts = kept
		return nil
	})
}

// SetVoices replaces the voice list and the voice the AI uses. An empty list
// returns to the bundled one.
func (dp *Deps) SetVoices(origin string, voices []string, chosen string) error {
	var list []string
	for _, v := range voices {
		if v = strings.TrimSpace(v); v == "" || slices.Contains(list, v) {
			continue
		}
		if len([]rune(v)) > maxNameRunes || strings.ContainsAny(v, " \t\n") {
			return &SettingError{Text: "Nama suara tidak boleh memakai spasi atau terlalu panjang."}
		}
		list = append(list, v)
	}
	if len(list) > maxVoices {
		return &SettingError{Text: fmt.Sprintf("Paling banyak %d suara.", maxVoices)}
	}
	chosen = strings.TrimSpace(chosen)
	if chosen != "" && !slices.ContainsFunc(ResolveVoices(list), func(v string) bool { return strings.EqualFold(v, chosen) }) {
		return &SettingError{Text: "Suara bawaan harus ada di daftar suara."}
	}
	return dp.Config.UpdateFrom(origin, 0, func(fc *config.FileConfig) error {
		fc.TTSVoices, fc.Cfg.AIVoice = list, chosen
		return nil
	})
}
