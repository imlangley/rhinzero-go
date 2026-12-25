package panel

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
)

func withConfig(t *testing.T) func(*Options) {
	return func(o *Options) {
		cfg := &config.FileConfig{Owner: []string{ownerJID}, BotName: "Rhin", OwnerName: "Owner"}
		cfg.Cfg.Prefixes = []string{"."}
		o.Config = config.NewManager(filepath.Join(t.TempDir(), "config.json"), cfg)
	}
}

type settingsPage struct {
	Version  uint64
	Settings []commands.Setting
	Owners   []ownerView
	Offline  offlineView
}

func TestEverySettingCanBeReadAndWrittenBack(t *testing.T) {
	c := newPanel(t, withConfig(t)).signIn()
	attachDeps(t, c, nil)
	var page settingsPage
	if code, _ := c.call("GET", "/api/v1/settings", "", &page, nil); code != 200 || len(page.Settings) < 20 {
		t.Fatalf("settings = %d, %d entries", code, len(page.Settings))
	}
	write := func(key, value string, version uint64) (int, string) {
		var got struct{ Version uint64 }
		code, name := c.call("PATCH", "/api/v1/settings", `{"version":`+itoa(version)+`,"key":"`+key+`","value":"`+value+`"}`, &got, nil)
		if code == 200 {
			page.Version = got.Version
		}
		return code, name
	}
	for _, s := range page.Settings {
		// Whatever the page shows as the current value must be accepted back,
		// and every offered choice must be a real one.
		values := []string{s.Value}
		for _, choice := range s.Choices {
			values = append(values, choice.Value)
		}
		if s.Kind == "toggle" {
			values = []string{"on", "off", s.Value}
		}
		if strings.HasPrefix(s.Key, "ephemeral") || s.Key == "botnickname" {
			continue // needs WhatsApp, or is empty here
		}
		for _, v := range values {
			if code, name := write(s.Key, v, page.Version); code != 200 {
				t.Fatalf("%s = %q refused: %d %s", s.Key, v, code, name)
			}
		}
	}
	for key, value := range map[string]string{"public": "maybe", "max_tool_rounds": "9999", "reactsw": "on", "prefix": "%", "menu": "rich", "botname": "", "chid": "https://example.test/x",
		"affinity_homie": "1", "affinity_soulbound": "5", "unknown": "x"} {
		if code, name := write(key, value, page.Version); code != 400 {
			t.Fatalf("%s = %q accepted: %d %s", key, value, code, name)
		}
	}
	// A change from WhatsApp in between must not be overwritten.
	if err := c.s.opts.Config.Update(func(fc *config.FileConfig) error { fc.BotName = "Dari WhatsApp"; return nil }); err != nil {
		t.Fatal(err)
	}
	if code, name := write("botname", "Dari panel", page.Version); code != 409 || name != "changed" {
		t.Fatalf("stale write = %d %s", code, name)
	}
	if got := c.s.opts.Config.Snapshot().BotName; got != "Dari WhatsApp" {
		t.Fatalf("bot name = %q", got)
	}
}

func itoa(n uint64) string {
	if n < 10 {
		return string(rune('0' + n))
	}
	return itoa(n/10) + string(rune('0'+n%10))
}

func TestOwnerListKeepsOneOwner(t *testing.T) {
	c := newPanel(t, withConfig(t)).signIn()
	attachDeps(t, c, nil)
	word := func(r *http.Request) { r.Header.Set(confirmHeader, "OWNER") }
	if code, _ := c.call("POST", "/api/v1/owners", `{"number":"6281200000001"}`, nil, nil); code != 400 {
		t.Fatalf("without the word = %d", code)
	}
	if code, _ := c.call("DELETE", "/api/v1/owners/"+c.s.auth.seal(ownerJID), "", nil, word); code != 400 {
		t.Fatalf("removing the last owner = %d", code)
	}
	if code, _ := c.call("POST", "/api/v1/owners", `{"number":"6281200000001"}`, nil, word); code != 200 {
		t.Fatalf("add = %d", code)
	}
	if code, _ := c.call("POST", "/api/v1/owners", `{"number":"bukan nomor"}`, nil, word); code != 400 {
		t.Fatalf("bad number = %d", code)
	}
	if code, _ := c.call("DELETE", "/api/v1/owners/"+c.s.auth.seal(ownerJID), "", nil, word); code != 200 {
		t.Fatalf("remove = %d", code)
	}
	res := c.request("GET", "/api/v1/settings", "", nil)
	if raw, _ := io.ReadAll(res.Body); strings.Contains(string(raw), "6281200000001") || !strings.Contains(string(raw), "62•••••0001") {
		t.Fatalf("owners = %s", raw)
	}
}

func TestSwitchedOffCommandIsBlockedUntilItExpires(t *testing.T) {
	c := newPanel(t, nil).signIn()
	reg := dispatch.NewRegistry()
	run := func(context.Context, *dispatch.CommandContext) error { return nil }
	for _, spec := range []dispatch.RouteSpec{{Name: "hd", Category: "media", Description: "x", Handler: run}, {Name: "setplan", Category: "owner", Description: "x", OwnerOnly: true, Handler: run}} {
		if err := reg.Register(spec); err != nil {
			t.Fatal(err)
		}
	}
	c.s.Attach(Runtime{Deps: &commands.Deps{DB: c.s.opts.DB, Router: reg.Freeze()}})
	if code, _ := c.call("POST", "/api/v1/commands/setplan/off", `{"reason":"x"}`, nil, nil); code != 404 {
		t.Fatalf("owner command = %d", code)
	}
	if code, _ := c.call("POST", "/api/v1/commands/hd/off", `{"reason":"penyedia rusak","hours":2}`, nil, nil); code != 200 {
		t.Fatalf("off = %d", code)
	}
	if msg, off := c.s.Blocked("hd", false); !off || !strings.Contains(msg, "penyedia rusak") {
		t.Fatalf("blocked = %q, %v", msg, off)
	}
	if _, off := c.s.Blocked("hd", true); off {
		t.Fatal("the owner is stopped without asking for it")
	}
	if code, _ := c.call("POST", "/api/v1/commands/hd/off", `{"reason":"penyedia rusak","hours":2,"owner":true}`, nil, nil); code != 200 {
		t.Fatalf("off for the owner = %d", code)
	}
	if _, off := c.s.Blocked("hd", true); !off {
		t.Fatal("the owner still passes")
	}
	// A restart keeps it, and it ends by itself.
	c.s.overrides.Store(nil)
	if err := c.s.loadOverrides(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, off := c.s.Blocked("hd", false); !off {
		t.Fatal("override lost after a reload")
	}
	(*c.s.overrides.Load())["hd"] = store.CommandOverride{Command: "hd", ExpiresAt: time.Now().Add(-time.Second).UnixMilli()}
	if _, off := c.s.Blocked("hd", false); off {
		t.Fatal("expired override still blocks")
	}
	var list []commandView
	if c.call("GET", "/api/v1/commands", "", &list, nil); len(list) != 2 || list[0].Name != "hd" || list[1].Who != "owner" {
		t.Fatalf("commands = %+v", list)
	}
	if code, _ := c.call("POST", "/api/v1/commands/hd/on", "", nil, nil); code != 200 {
		t.Fatalf("on = %d", code)
	}
	if _, off := c.s.Blocked("hd", false); off {
		t.Fatal("still blocked")
	}
}

func TestAIResetGoesThroughTheBarrier(t *testing.T) {
	c := newPanel(t, nil).signIn()
	var reset []string
	attachDeps(t, c, func(d *commands.Deps) {
		d.RunAIReset = func(_ context.Context, chat string) error { reset = append(reset, chat); return nil }
	})
	for _, chat := range []string{testJID, ownerJID, "1@g.us"} {
		if err := c.s.opts.DB.AppendAIMessage(t.Context(), chat, testJID, "user", "halo rahasia", 2); err != nil {
			t.Fatal(err)
		}
	}
	res := c.request("GET", "/api/v1/ai/chats", "", nil)
	if raw, _ := io.ReadAll(res.Body); strings.Contains(string(raw), "rahasia") || !strings.Contains(string(raw), `"total":2`) {
		t.Fatalf("chats = %s", raw)
	}
	if code, _ := c.call("DELETE", "/api/v1/ai/chats/"+c.s.auth.seal("1@g.us"), "", nil, nil); code != 200 || len(reset) != 1 || reset[0] != "1@g.us" {
		t.Fatalf("one = %d, %v", code, reset)
	}
	if code, _ := c.call("POST", "/api/v1/ai/reset", `{"kind":"private"}`, nil, nil); code != 400 || len(reset) != 1 {
		t.Fatalf("all without the word = %d, %v", code, reset)
	}
	word := func(r *http.Request) { r.Header.Set(confirmHeader, "RESET") }
	if code, _ := c.call("POST", "/api/v1/ai/reset", `{"kind":"private"}`, nil, word); code != 200 || len(reset) != 3 {
		t.Fatalf("all = %d, %v", code, reset)
	}
}
