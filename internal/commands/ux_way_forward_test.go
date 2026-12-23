package commands

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// The audio list shows numbered buttons, so a number must be enough to delete.
func TestDeleteStoredAudioByNumber(t *testing.T) {
	ctx := context.Background()
	h := newAudioDataHarness(t)
	urls := []string{"https://cdn.example/a.mp3", "https://cdn.example/b.mp3", "https://cdn.example/c.mp3"}
	for _, url := range urls {
		if err := h.db.AppendAudioURL(ctx, store.WelcomeAudioList, url); err != nil {
			t.Fatal(err)
		}
	}
	list := func() []string {
		got, err := h.db.ListAudioURLs(ctx, store.WelcomeAudioList)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, bad := range []string{"0", "4", "-1"} {
		h.dispatch(audioCmdEnv("deldata", "audio welcome "+bad, nil))
		if got := list(); !reflect.DeepEqual(got, urls) {
			t.Fatalf("nomor %s changed the list: %v", bad, got)
		}
	}
	h.msgr.replies = nil
	if result := h.dispatch(audioCmdEnv("deldata", "audio welcome 2", nil)); result != dispatch.ResultOK {
		t.Fatalf("delete by number = %v", result)
	}
	if got := list(); !reflect.DeepEqual(got, []string{urls[0], urls[2]}) {
		t.Fatalf("after delete 2 = %v", got)
	}
	if reply := strings.Join(h.msgr.replies, "\n"); strings.Contains(reply, "https://") || !strings.Contains(reply, "udah gua hapus") {
		t.Fatalf("delete reply = %q", reply)
	}
}

func TestDeleteGroupInviteByNumber(t *testing.T) {
	h := newExtraHarness(t)
	links := []string{"https://chat.whatsapp.com/AAA111", "https://chat.whatsapp.com/BBB222"}
	if err := h.deps.Config.Update(func(fc *config.FileConfig) error {
		fc.Cfg.GCURLs = append([]string(nil), links...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"3", "0", "-1", "abc"} {
		_, err := h.call(ingest.Envelope{ChatJID: "c", Command: "dellinkgc", Args: []string{bad}})
		if hint := requireUsage(t, err); !strings.Contains(hint.Message, "listlinkgc") {
			t.Errorf("dellinkgc %s gives no way forward: %q", bad, hint.Message)
		}
	}
	h.reply(ingest.Envelope{ChatJID: "c", Command: "dellinkgc", Args: []string{"1"}})
	if got := h.deps.Config.Snapshot().Cfg.GCURLs; !reflect.DeepEqual(got, links[1:]) {
		t.Fatalf("after delete 1 = %v", got)
	}
}

func TestPackHeadingsDescribeContents(t *testing.T) {
	tests := []struct {
		total, animated int
		want            string
	}{
		{3, 0, "Semua stiker diam"},
		{3, 3, "Semua stiker animasi"},
		{5, 2, "2 animasi dan 3 diam"},
	}
	for _, tt := range tests {
		if got := packContents(pack.PackInfo{Total: tt.total, Animated: tt.animated}); got != tt.want {
			t.Errorf("packContents(%d, %d) = %q, want %q", tt.total, tt.animated, got, tt.want)
		}
	}
}

// Picker headings carry the row's own fact. Without buttons, the text version
// must still show the command or link, otherwise nothing can be opened.
func TestPickerHeadingsAndTextFallbackGiveAWayForward(t *testing.T) {
	pages := []RhinAPIPage{{Body: "Pilih satu.", Choices: []RhinAPIChoice{
		{Title: "Naruto", Description: "220 episode, tamat", Command: "anime", RawArgs: "detail --id 1"},
		{Title: "Bleach", Command: "anime", RawArgs: "detail --id 2"},
	}}}
	sender := &pickerTestSender{}
	p := NewRhinAPIPicker(&Deps{InteractiveSender: sender})
	if err := p.Show(context.Background(), pickerCC("1@s.whatsapp.net", "1@s.whatsapp.net", &pickerTestMessenger{}), "Hasil", pages); err != nil {
		t.Fatal(err)
	}
	rows := pickerListRows(t, sender.sent[0].msg)
	if len(rows) != 2 || rows[0].SecTitle != "220 episode, tamat" || rows[0].Description != "" || rows[1].SecTitle != "Pilihan 2" {
		t.Fatalf("rows = %+v", rows)
	}

	msgr := &pickerTestMessenger{}
	p = NewRhinAPIPicker(&Deps{})
	if err := p.Show(context.Background(), pickerCC("1@s.whatsapp.net", "1@s.whatsapp.net", msgr), "Hasil", pages); err != nil {
		t.Fatal(err)
	}
	text := strings.Join(msgr.replies, "\n")
	for _, want := range []string{"Naruto", "Bleach", "anime detail --id 1", "anime detail --id 2"} {
		if !strings.Contains(text, want) {
			t.Errorf("text fallback missing %q: %q", want, text)
		}
	}
}

func TestRadioCardsKeepStreamAndSite(t *testing.T) {
	var data rhinapiInfoData
	for i := 1; i <= 2; i++ {
		data.Stations = append(data.Stations, rhinapiInfoItem{
			Name:      fmt.Sprintf("Radio %d", i),
			StreamURL: fmt.Sprintf("https://stream.example.com/%d", i),
			Homepage:  fmt.Sprintf("https://radio.example.com/%d", i),
		})
	}
	_, _, cards, ok := infoRadioCarouselCards(data)
	if !ok || len(cards) != 2 {
		t.Fatalf("cards = %+v", cards)
	}
	for _, card := range cards {
		if card.CTALabel != "Putar Radio" || len(card.MoreCTAs) != 1 || card.MoreCTAs[0].Text != "Buka Situs" {
			t.Errorf("card links = %q %+v", card.CTALabel, card.MoreCTAs)
		}
	}
}

func TestCatalogEpisodeNumberMatchesWholeNumbers(t *testing.T) {
	for _, tt := range []struct {
		title, number string
		want          bool
	}{{"Episode 1", "1", true}, {"Bagian 12", "1", false}, {"Episode 12", "12", true}, {"Ova 2nd", "2", false}} {
		if got := catalogHasNumber(tt.title, tt.number); got != tt.want {
			t.Errorf("catalogHasNumber(%q, %q) = %v", tt.title, tt.number, got)
		}
	}
}
