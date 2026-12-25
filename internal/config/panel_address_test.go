package config

import "testing"

func TestPanelAddressAcceptsWhatTheBrowserShows(t *testing.T) {
	for raw, want := range map[string]struct {
		host string
		port int
	}{
		"100.64.0.9":               {"100.64.0.9", 8081},
		"100.64.0.9:9000\n":        {"100.64.0.9", 9000},
		"http://100.64.0.9:8081/":  {"100.64.0.9", 8081},
		"HTTPS://Bot.Example.net/": {"bot.example.net", 8081},
		"bot.example.net:8443":     {"bot.example.net:8443", 8081},
		"100.64.0.9:99999":         {"100.64.0.9:99999", 8081},
		"":                         {"", 8081},
	} {
		env := LoadEnv(func(k string) (string, bool) { return raw, k == "PANEL_HOST" })
		if env.PanelHost != want.host || env.PanelPort != want.port {
			t.Errorf("%q = %q port %d, want %q port %d", raw, env.PanelHost, env.PanelPort, want.host, want.port)
		}
	}
}
