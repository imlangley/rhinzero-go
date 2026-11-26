package config

import "testing"

// TestTermaiAliasEnvironment proves the v1 TERMAI_* aliases resolve when the
// XTERM_* names are absent, and that XTERM_* wins when both are set
// (v1 xtermApi.js:12-20).
func TestTermaiAliasEnvironment(t *testing.T) {
	alias := LoadEnv(lookupFrom(map[string]string{
		"TERMAI_API_URL": "https://termai.example", "TERMAI_API_KEY": "termai-key",
	}))
	if alias.XTermAPIURL != "https://termai.example" || alias.XTermAPIKey != "termai-key" {
		t.Fatal("TERMAI_* alias not applied")
	}
	both := LoadEnv(lookupFrom(map[string]string{
		"XTERM_API_URL": "https://xterm.example", "XTERM_API_KEY": "xterm-key",
		"TERMAI_API_URL": "https://termai.example", "TERMAI_API_KEY": "termai-key",
	}))
	if both.XTermAPIURL != "https://xterm.example" || both.XTermAPIKey != "xterm-key" {
		t.Fatal("XTERM_* must win over TERMAI_*")
	}
}

func TestLegacyProviderAndCookieEnvironment(t *testing.T) {
	env := LoadEnv(lookupFrom(map[string]string{
		"XTERM_API_URL": " https://relay.example/ ", "XTERM_API_KEY": "fixture-key",
		"YTDLP_COOKIES": " .cookies/custom.txt ", "GALLERY_DL_COOKIES": " .cookies/gallery.txt ",
	}))
	if env.XTermAPIURL != "https://relay.example/" || env.XTermAPIKey != "fixture-key" || env.YTDLPCookies != ".cookies/custom.txt" || env.GalleryDLCookies != ".cookies/gallery.txt" {
		t.Fatal("provider/cookie environment contract not parsed")
	}
}

func TestDownloaderQueueEnvironment(t *testing.T) {
	def := LoadEnv(lookupFrom(nil))
	if def.YTDLPConcurrency != 2 || def.YTDLPMaxQueue != 50 || def.GalleryDLConcurrency != 3 || def.GalleryDLMaxQueue != 50 {
		t.Fatalf("v1 defaults ignored: %+v", def)
	}
	if def.YTDLPPriority {
		t.Fatal("priority lane must be opt-in")
	}
	custom := LoadEnv(lookupFrom(map[string]string{
		"YTDLP_CONCURRENCY": "4", "YTDLP_MAX_QUEUE": "17",
		"GALLERY_DL_CONCURRENCY": "5", "GALLERY_DL_MAX_QUEUE": "23",
		"YTDLP_PRIVATE_PRIORITY": "1",
	}))
	if custom.YTDLPConcurrency != 4 || custom.YTDLPMaxQueue != 17 || custom.GalleryDLConcurrency != 5 || custom.GalleryDLMaxQueue != 23 || !custom.YTDLPPriority {
		t.Fatalf("overrides ignored: %+v", custom)
	}
	for _, raw := range []string{"0", "true", "yes", "garbage"} {
		if LoadEnv(lookupFrom(map[string]string{"YTDLP_PRIVATE_PRIORITY": raw})).YTDLPPriority {
			t.Errorf("YTDLP_PRIVATE_PRIORITY=%q must not enable the lane", raw)
		}
	}
	// gb and its neighbours trim values before parsing; keep that convention
	// while v1 only accepts the exact value 1.
	if !LoadEnv(lookupFrom(map[string]string{"YTDLP_PRIVATE_PRIORITY": " 1 "})).YTDLPPriority {
		t.Fatal(`YTDLP_PRIVATE_PRIORITY=" 1 " must enable the lane`)
	}
}
