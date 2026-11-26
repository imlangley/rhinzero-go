package xterm

import "testing"

func TestResolvePrecedence(t *testing.T) {
	// env beats config per field; defaults when both are empty.
	cases := []struct {
		name             string
		envURL, envKey   string
		cfgURL, cfgKey   string
		wantURL, wantKey string
	}{
		{name: "defaults", wantURL: DefaultURL, wantKey: DefaultKey},
		{name: "env-only", envURL: "https://env.test/", envKey: "envk", wantURL: "https://env.test", wantKey: "envk"},
		{name: "config only", cfgURL: "https://cfg.test", cfgKey: "cfgk", wantURL: "https://cfg.test", wantKey: "cfgk"},
		{name: "env wins per field", envURL: "https://env.test", cfgURL: "https://cfg.test", cfgKey: "cfgk", wantURL: "https://env.test", wantKey: "cfgk"},
		{name: "empty env key falls to config", cfgKey: "cfgk", wantURL: DefaultURL, wantKey: "cfgk"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u, k := Resolve(tc.envURL, tc.envKey, tc.cfgURL, tc.cfgKey)
			if u != tc.wantURL || k != tc.wantKey {
				t.Fatalf("Resolve = (%q,%q), want (%q,%q)", u, k, tc.wantURL, tc.wantKey)
			}
		})
	}
}
