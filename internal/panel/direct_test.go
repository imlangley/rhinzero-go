package panel

import (
	"net/http"
	"testing"
)

// Opened at http://ip:port there is no Tailscale Serve to vouch for anyone:
// only the tailnet, the exact address and the password count.
func TestPanelAtATailscaleIP(t *testing.T) {
	const host = "100.100.1.2:8081"
	c := newPanel(t, func(o *Options) {
		o.Env.PanelHost, o.Env.PanelPort, o.Env.PanelAllowedUsers = "100.100.1.2", 8081, nil
	})
	from := func(addr string, more func(*http.Request)) func(*http.Request) {
		return func(r *http.Request) {
			r.Host, r.RemoteAddr = host, addr
			r.Header.Del("Sec-Fetch-Site") // browsers leave it out over http
			r.Header.Set("Origin", "http://"+host)
			if more != nil {
				more(r)
			}
		}
	}
	phone := from("100.90.0.5:4000", nil)
	if code, _ := c.call("GET", "/api/v1/overview", "", nil, phone); code != 401 {
		t.Fatalf("without the password = %d", code)
	}
	res := c.request("POST", "/api/v1/session", `{"password":"`+testPassword+`"}`, phone)
	if res.StatusCode != 200 || len(res.Cookies()) != 1 || res.Header.Get("Strict-Transport-Security") != "" {
		t.Fatalf("sign in = %d %v", res.StatusCode, res.Header)
	}
	c.cookie = res.Cookies()[0]
	if k := c.cookie; k.Secure || !k.HttpOnly || k.SameSite != http.SameSiteStrictMode || k.Name != plainCookie {
		t.Fatalf("cookie = %+v", k)
	}
	for _, tt := range []struct {
		name, method, path string
		edit               func(*http.Request)
		want               int
	}{
		{"signed in", "GET", "/overview", phone, 200},
		{"outside the tailnet", "GET", "/overview", from("203.0.113.9:4000", nil), 403},
		{"outside with a made-up account", "GET", "/overview", from("203.0.113.9:4000", func(r *http.Request) { r.Header.Set(userHeader, testUser) }), 403},
		{"other host", "GET", "/overview", from("100.90.0.5:4000", func(r *http.Request) { r.Host = "evil.example:8081" }), 421},
		{"other site", "DELETE", "/sessions/all", from("100.90.0.5:4000", func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") }), 403},
		{"other port of the server", "DELETE", "/sessions/all", from("100.90.0.5:4000", func(r *http.Request) { r.Header.Set("Origin", "http://100.100.1.2:9000") }), 403},
		{"a change", "DELETE", "/sessions/all", phone, 200},
	} {
		if code, e := c.call(tt.method, "/api/v1"+tt.path, "", nil, tt.edit); code != tt.want {
			t.Errorf("%s = %d %s, want %d", tt.name, code, e, tt.want)
		}
	}
}
