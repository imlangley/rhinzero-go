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

// TestEpochMSEnv pins the WA_PROCESS_AFTER_MS parsing contract (0 = disabled).
func TestEpochMSEnv(t *testing.T) {
	if got := LoadEnv(lookupFrom(nil)).ProcessAfterMS; got != 0 {
		t.Fatalf("unset = %d, want 0", got)
	}
	if got := LoadEnv(lookupFrom(map[string]string{"WA_PROCESS_AFTER_MS": " 1764208819000 "})).ProcessAfterMS; got != 1764208819000 {
		t.Fatalf("parsed = %d", got)
	}
	for _, raw := range []string{"", "0", "-1", "nope"} {
		if got := LoadEnv(lookupFrom(map[string]string{"WA_PROCESS_AFTER_MS": raw})).ProcessAfterMS; got != 0 {
			t.Fatalf("%q = %d, want 0", raw, got)
		}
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

func TestToolAutoUpdateEnvironment(t *testing.T) {
	def := LoadEnv(lookupFrom(nil))
	if !def.YTDLPAutoUpdate || !def.GalleryDLAutoUpdate {
		t.Fatal("auto-update must default on")
	}
	if def.YTDLPAutoUpdateHours != 24 || def.GalleryDLAutoUpdateHours != 24 {
		t.Fatalf("hours default ignored: %+v", def)
	}
	if def.YTDLPAutoUpdateInitialSeconds != 120 || def.GalleryDLAutoUpdateInitialSeconds != 180 {
		t.Fatalf("initial delay default ignored: %+v", def)
	}
	if def.ToolBinDir != "/opt/rhinzero-go/.bin" {
		t.Fatalf("managed bin dir default: %q", def.ToolBinDir)
	}
	// Only the exact value "false" disables; other values (including whitespace
	// or different case) leave it enabled, matching the raw v1 comparison.
	for _, raw := range []string{"0", "true", "no", "off", "", " false ", "FALSE", "False"} {
		e := LoadEnv(lookupFrom(map[string]string{"YTDLP_AUTO_UPDATE": raw, "GALLERY_DL_AUTO_UPDATE": raw}))
		if !e.YTDLPAutoUpdate || !e.GalleryDLAutoUpdate {
			t.Errorf("%q must not disable auto-update", raw)
		}
	}
	off := LoadEnv(lookupFrom(map[string]string{
		"YTDLP_AUTO_UPDATE": "false", "GALLERY_DL_AUTO_UPDATE": "false",
		"YTDLP_AUTO_UPDATE_HOURS": "6", "GALLERY_DL_AUTO_UPDATE_HOURS": "12",
		"YTDLP_AUTO_UPDATE_INITIAL_SECONDS": "30", "GALLERY_DL_AUTO_UPDATE_INITIAL_SECONDS": "45",
		"RHIN_TOOL_BIN_DIR": " /srv/bin ",
	}))
	if off.YTDLPAutoUpdate || off.GalleryDLAutoUpdate {
		t.Fatal(`exact "false" must disable auto-update`)
	}
	if off.YTDLPAutoUpdateHours != 6 || off.GalleryDLAutoUpdateHours != 12 {
		t.Fatalf("hours override ignored: %+v", off)
	}
	if off.YTDLPAutoUpdateInitialSeconds != 30 || off.GalleryDLAutoUpdateInitialSeconds != 45 {
		t.Fatalf("initial override ignored: %+v", off)
	}
	if off.ToolBinDir != "/srv/bin" {
		t.Fatalf("managed bin dir override ignored: %q", off.ToolBinDir)
	}
}

// TestWebFetchURLsMaxEnv pins WEB_FETCH_URLS_MAX (v1 FETCH_URLS_MAX):
// default 5, clamped into 1..8, garbage falls back to the default.
func TestWebFetchURLsMaxEnv(t *testing.T) {
	if got := LoadEnv(lookupFrom(nil)).FetchURLsMax; got != 5 {
		t.Fatalf("unset = %d, want 5", got)
	}
	cases := map[string]int{"1": 1, "8": 8, "0": 1, "9": 8, "nope": 5}
	for raw, want := range cases {
		if got := LoadEnv(lookupFrom(map[string]string{"WEB_FETCH_URLS_MAX": raw})).FetchURLsMax; got != want {
			t.Fatalf("%q = %d, want %d", raw, got, want)
		}
	}
}
