package commands

import (
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

func TestRegisterAllIncludesIndependentFamilies(t *testing.T) {
	reg := dispatch.NewRegistry()
	if err := RegisterAll(reg, &Deps{}); err != nil {
		t.Fatal(err)
	}
	router := reg.Freeze()
	for alias, canonical := range map[string]string{
		"help": "menu", "guide": "menu", "panduan": "menu", "cara": "menu",
		"aff": "affinity", "cekaffinity": "affinity",
	} {
		route, ok := router.Lookup(alias)
		if !ok || route.Spec.Name != canonical {
			t.Errorf("alias %q route = %+v, want canonical %q", alias, route.Spec, canonical)
		}
	}
	// A route that exists but is never wired reads to the user as "no reply".
	for _, name := range []string{"remind", "checklist", "toimg", "togif", "tomp3", "textdoc", "docinfo", "pdftext", "docask", "voice", "tts", "vn", "prabowo", "getpp", "getppgc", "inviteinfo", "upswgc", "swgroup", "swgc", "mediafire", "spotify", "spdl", "gitclone", "ytdl", "ytdlpstatus", "remini", "hd", "enhance", "transcribe", "broadcast", "bc", "update", "offline", "stats"} {
		if _, ok := router.Lookup(name); !ok {
			t.Errorf("%s missing from RegisterAll", name)
		}
	}
	for _, name := range []string{"upswgc", "swgroup", "swgc"} {
		if route, ok := router.Lookup(name); ok && (!route.Spec.GroupOnly || !route.Spec.AdminOnly || route.Spec.BotAdminRequired) {
			t.Errorf("%s has incorrect group status guards", name)
		}
	}
}
