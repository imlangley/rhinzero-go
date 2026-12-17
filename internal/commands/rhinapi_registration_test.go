package commands

import (
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

func TestRegisterAllRhinAPIRoutesOnce(t *testing.T) {
	reg := dispatch.NewRegistry()
	if err := RegisterAll(reg, &Deps{}); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	router := reg.Freeze()
	for _, name := range []string{
		"stalk", "cari", "carivideo", "kbbi",
		"anime", "komik", "film", "drama", "apianime", "apikomik", "apifilm", "apidrama",
		"cuaca", "gempa", "libur", "krl", "tv", "berita", "shalat", "quran", "hadis", "kitab", "alkitab", "islami", "islamic", "lokasi", "bola", "kripto", "primbon", "radio", "random", "qr", "whois", "aksara",
		"ocr", "deskripsikan", "terjemahkan", "translate", "deteksi", "deteksaiteks", "colorize", "unblur", "clay", "zombie", "baby", "editfilter", "kompresvideo", "subtitleyt", "canvas", "igqc", "ttqc", "textpro", "photooxy", "ephoto360",
		"kuis", "jawab", "batalkuis", "mlbb", "kataloggame", "mlbbapi", "gameapi",
	} {
		if _, ok := router.Lookup(name); !ok {
			t.Errorf("route %q not registered", name)
		}
	}
	for _, target := range rhinapiStalkTargets {
		if _, ok := router.Lookup(target.command); !ok {
			t.Errorf("stalk command %q not registered", target.command)
		}
	}
	if _, ok := router.Lookup("samp"); ok {
		t.Fatal("SAMP must not be registered")
	}
	catalogNames := make(map[string]bool)
	for _, category := range router.Categories() {
		for _, command := range category.Commands {
			catalogNames[command.Name] = true
		}
	}
	for _, name := range []string{
		"carivideo", "anime", "komik", "film", "drama", "mlbb", "kataloggame", "deteksi",
		"cektiktok", "cekmlbb", "cekstumbleguys", "cuaca", "ocr", "baby", "canvas",
	} {
		if !catalogNames[name] {
			t.Errorf("route %q missing from menu catalog", name)
		}
		found := 0
		for _, route := range router.Routes() {
			if route.Spec.Name == name {
				found++
			}
		}
		if found != 1 {
			t.Errorf("canonical route %q registered %d times", name, found)
		}
	}
	for _, name := range []string{"stalk", "apianime", "mlbbapi", "gameapi", "deteksaiteks"} {
		if catalogNames[name] {
			t.Errorf("legacy/alias route %q must stay out of the menu catalog", name)
		}
	}
}
