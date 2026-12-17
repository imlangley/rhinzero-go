package credits

import "testing"

func TestRhinAPIExplicitCommandCosts(t *testing.T) {
	for name, want := range map[string]int{
		"rhinapi_pick": 0, "kuis": 1, "jawab": 0, "batalkuis": 0,
		"mlbbapi": 1, "gameapi": 1, "mlbb": 1, "kataloggame": 1, "carigambar": 2,
		"stalk": 2, "cekmlbb": 2, "cekinstagram": 2, "cektwitter": 2,
		"cekgithub": 2, "cekyoutube": 2, "cekdiscord": 2, "cekfacebook": 2,
		"cekroblox": 2, "cekfreefire": 2, "cekpinterest": 2,
		"cekthreads": 2, "cekspotify": 2, "cekgenshin": 2, "cekhok": 2,
		"cekcoc": 2, "cek8ballpool": 2, "cekstumbleguys": 2, "cektiktok": 2,
		"cari": 1, "carivideo": 3, "kbbi": 1,
		"apianime": 1, "apikomik": 1, "apifilm": 1, "apidrama": 1,
		"anime": 1, "komik": 1, "film": 1, "drama": 1,
		"threadsdl": 3, "threaddl": 3,
		"cuaca": 1, "gempa": 1, "libur": 1, "krl": 1, "tv": 1,
		"berita": 1, "news": 1, "shalat": 1, "quran": 1, "hadis": 1,
		"kitab": 1, "alkitab": 1, "islami": 1, "islamic": 1,
		"lokasi": 1, "bola": 1, "kripto": 1, "primbon": 1,
		"radio": 1, "random": 1, "qr": 1, "whois": 1, "aksara": 1,
		"ocr": 5, "deskripsikan": 5, "terjemahkan": 5, "translate": 5,
		"deteksi": 5, "deteksaiteks": 5, "subtitleyt": 5,
		"colorize": 8, "unblur": 8, "clay": 8, "zombie": 8, "baby": 8, "editfilter": 8,
		"kompresvideo": 15,
		"canvas":       2, "igqc": 2, "ttqc": 2, "textpro": 2, "photooxy": 2, "ephoto360": 2,
	} {
		t.Run(name, func(t *testing.T) {
			spec := CommandCost(name)
			if spec.Cost != want || spec.ExemptReadOnly != (want == 0) {
				t.Fatalf("%s cost = %+v, want %d", name, spec, want)
			}
			if want == 0 {
				if _, ok := zeroCostCommands[name]; !ok {
					t.Fatal("free command must be explicitly mapped")
				}
			} else if _, ok := commandCosts[name]; !ok {
				t.Fatal("approved price must not rely on the unknown-command default")
			}
		})
	}
}
