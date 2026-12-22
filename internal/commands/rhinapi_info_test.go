package commands

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

func infoTestRouter(t *testing.T, deps *Deps) *dispatch.Router {
	t.Helper()
	reg := dispatch.NewRegistry()
	if err := deps.RhinAPIPicker.Register(reg); err != nil {
		t.Fatalf("picker register: %v", err)
	}
	if err := RegisterRhinAPIInfoCommands(reg, deps); err != nil {
		t.Fatalf("info register: %v", err)
	}
	return reg.Freeze()
}

func infoTestCall(t *testing.T, ctx context.Context, router *dispatch.Router, name string, args []string, reply *pickerTestMessenger, group bool) error {
	t.Helper()
	route, ok := router.Lookup(name)
	if !ok {
		t.Fatalf("route %s absent", name)
	}
	env := pickerEnvelope("chat@s.whatsapp.net", "sender@s.whatsapp.net")
	env.Command, env.Args, env.IsGroup = name, args, group
	cc := &dispatch.CommandContext{Envelope: env, Reply: reply}
	return route.Spec.Handler(ctx, cc)
}

func TestRhinAPIInfoRoutesSharedPickerFreeMenusAndPaidGempa(t *testing.T) {
	var calls atomic.Int32
	deps := &Deps{RhinAPIPicker: NewRhinAPIPicker(&Deps{})}
	deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return rhinAPIJSONResponse(nil, http.StatusOK, `{"success":true,"code":200,"message":"ok","data":{"items":[{"magnitude":"5.1","location":"Jawa"}]}}`), nil
	}))
	router := infoTestRouter(t, deps)
	for _, name := range []string{"cuaca", "gempa", "libur", "krl", "tv", "berita", "shalat", "quran", "hadis", "islami", "kitab", "lokasi", "bola", "kripto", "primbon", "radio", "random", "whois", "aksara", "qr"} {
		route, ok := router.Lookup(name)
		if !ok {
			t.Errorf("missing route %s", name)
			continue
		}
		if name == "gempa" {
			if len(route.Spec.FreeMenuArgs) != 0 {
				t.Errorf("gempa free args %v", route.Spec.FreeMenuArgs)
			}
		} else if len(route.Spec.FreeMenuArgs) != 1 || route.Spec.FreeMenuArgs[0] != "" {
			t.Errorf("%s free args %v", name, route.Spec.FreeMenuArgs)
		}
	}
	for _, alias := range []struct{ a, canonical string }{{"alkitab", "kitab"}, {"islamic", "islami"}, {"news", "berita"}} {
		r, ok := router.Lookup(alias.a)
		if !ok || r.Spec.Name != alias.canonical {
			t.Errorf("%s alias route=%v ok=%v", alias.a, r, ok)
		}
	}
	for _, name := range []string{"kitab", "lokasi", "kripto", "primbon", "random", "qr"} {
		before := calls.Load()
		err := infoTestCall(t, context.Background(), router, name, nil, &pickerTestMessenger{}, false)
		if err != nil {
			t.Errorf("%s menu err=%v", name, err)
		}
		if calls.Load() != before {
			t.Errorf("%s menu fetched", name)
		}
	}
	before := calls.Load()
	if err := infoTestCall(t, context.Background(), router, "gempa", nil, &pickerTestMessenger{}, false); err != nil {
		t.Fatalf("gempa fetch: %v", err)
	}
	if calls.Load() != before+1 {
		t.Fatalf("gempa requests=%d, want 1", calls.Load()-before)
	}
}

func TestRhinAPIInfoWireRoutesAndProviderMetadata(t *testing.T) {
	cases := []struct {
		name, path string
		params     map[string]string
		data, want string
	}{
		{"cuaca", "/v1/info/weather", map[string]string{"adm4": "31.71.01.1001"}, `{"location":"Jakarta","items":[{"condition":"Cerah","temperature_c":30}]}`, "Cerah"},
		{"gempa", "/v1/info/earthquake", nil, `{"items":[{"magnitude":"5.2","location":"Jawa"}]}`, "5.2"},
		{"libur", "/v1/info/holiday", map[string]string{"date": "2026"}, `{"items":[{"title":"Libur"}]}`, "Libur"},
		{"krl", "/v1/info/krl", map[string]string{"from": "A", "to": "B"}, `{"items":[{"name":"Jadwal","time":"07:00"}]}`, "Jadwal"},
		{"tv", "/v1/info/tv", map[string]string{"channel": "antv"}, `{"items":[{"title":"Program","channel":"antv"}]}`, "Program"},
		{"berita", "/v1/info/news", map[string]string{"source": "kompas"}, `{"items":[{"title":"Headline"}]}`, "Headline"},
		{"shalat", "/v1/info/prayer", map[string]string{"mode": "cities"}, `{"items":[{"name":"Jakarta"}]}`, "Jakarta"},
		{"quran", "/v1/info/quran", map[string]string{"mode": "surah", "number": "1"}, `{"mode":"surah","title":"Al-Fatihah","items":[{"number":"1","text":"Bismillah"}]}`, "Bismillah"},
		{"hadis", "/v1/info/hadith", map[string]string{"mode": "books"}, `{"source":"hadith-provider","items":[{"name":"Kitab asli"}]}`, "Kitab asli"},
		{"islami", "/v1/info/islamic-text", map[string]string{"type": "doa"}, `{"source":"provider","text":"Doa provider"}`, "Doa provider"},
		{"kitab", "/v1/info/scripture", map[string]string{"q": "Yohanes 1:1"}, `{"source":"scripture-provider","text":"Hasil scripture"}`, "Hasil scripture"},
		{"lokasi", "/v1/info/place", map[string]string{"mode": "city", "q": "Jakarta"}, `{"items":[{"name":"Jakarta"}]}`, "Jakarta"},
		{"bola", "/v1/info/football", map[string]string{"mode": "live"}, `{"items":[{"title":"A 1-0 B"}]}`, "A 1-0 B"},
		{"kripto", "/v1/info/crypto", map[string]string{"q": "bitcoin"}, `{"items":[{"title":"BTC"}]}`, "bukan nasihat investasi"},
		{"primbon", "/v1/info/primbon", map[string]string{"type": "zodiak", "date": "1990-01-01"}, `{"type":"zodiak","text":"Capricorn"}`, "Capricorn"},
		{"radio", "/v1/radio/stations", map[string]string{"tag": "news"}, `{"source":"otakudesu-community","stations":[{"name":"Radio","stream_url":"https://radio.example/stream"}]}`, "https://radio.example/stream"},
		{"random", "/v1/random/item", map[string]string{"source": "anime-quote"}, `{"source":"provider","title":"Quote","text":"Teks quote"}`, "Teks quote"},
		{"whois", "/v1/tools/whois", map[string]string{"domain": "example.com"}, `{"domain":"example.com","registrar":"Registrar"}`, "Registrar"},
		{"aksara", "/v1/tools/aksara", map[string]string{"text": "Halo", "direction": "latin-jawa"}, `{"direction":"latin-jawa","text":"Hasil"}`, "Hasil"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			deps := &Deps{RhinAPIPicker: NewRhinAPIPicker(&Deps{})}
			deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				if r.URL.Path != tc.path {
					t.Errorf("path=%q want %q", r.URL.Path, tc.path)
				}
				for k, v := range tc.params {
					if got := r.URL.Query().Get(k); got != v {
						t.Errorf("%s=%q want %q", k, got, v)
					}
				}
				return rhinAPIJSONResponse(nil, http.StatusOK, `{"success":true,"code":200,"message":"ok","data":`+tc.data+`}`), nil
			}))
			reply := &pickerTestMessenger{}
			if err := infoTestCall(t, context.Background(), infoTestRouter(t, deps), tc.name, infoArgs(tc.name), reply, false); err != nil {
				t.Fatalf("handler: %v", err)
			}
			if calls.Load() != 1 {
				t.Fatalf("calls=%d", calls.Load())
			}
			replyText := strings.Join(reply.replies, "\n")
			if !strings.Contains(replyText, tc.want) {
				t.Errorf("reply missing %q: %v", tc.want, reply.replies)
			}
			assertNoProviderAttribution(t, replyText)
		})
	}
}

// assertNoProviderAttribution is the cross-command rule: users never see
// provider/source attribution, provider names, or request ids in a reply.
func assertNoProviderAttribution(t *testing.T, reply string) {
	t.Helper()
	lower := strings.ToLower(reply)
	for _, banned := range []string{
		"provider:", "penyedia:", "sumber:", "request:", "req-",
		"jere", "vamx", "termai", "exsala", "irengcloud", "prexzy", "siputzx",
		"otakudesu-community", "bmkg", "catbox", "tmpfiles",
	} {
		if strings.Contains(lower, banned) {
			t.Errorf("reply leaked attribution %q: %s", banned, reply)
		}
	}
}

func TestCarigambarOmitsSafetyForUnratedSources(t *testing.T) {
	for _, source := range []string{"bing", "wallpaper"} {
		t.Run(source, func(t *testing.T) {
			h := newCgHarness(t, func(url.Values) (int, string) {
				return http.StatusOK, cgEnvelope(`[` + cgOKItem(t, 1, "g") + `]`)
			})
			if _, err := runCg(t, h, source+" cat"); err != nil {
				t.Fatalf("handler: %v", err)
			}
			if len(h.reqs) != 1 {
				t.Fatalf("gateway requests = %d, want 1", len(h.reqs))
			}
			if h.reqs[0].Has("safety") {
				t.Fatalf("%s request forced safety=%q; unrated source must not send it", source, h.reqs[0].Get("safety"))
			}
			if h.client.imageCalls != 1 {
				t.Fatalf("imageRequests = %d, want 1", h.client.imageCalls)
			}
		})
	}
}

func TestRhinAPIInfoQuranDailyRendersLiveShape(t *testing.T) {
	const live = `{"data":{"mode":"daily","title":"QS. Al-Ma'arij: 44","text":"خَاشِعَةً اَبْصَارُهُمْ","translation":"Pandangan mereka tertunduk (serta) diliputi kehinaan."}}`
	var gotPath string
	deps := &Deps{RhinAPIPicker: NewRhinAPIPicker(&Deps{})}
	deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		gotPath = r.URL.Path + "?" + r.URL.RawQuery
		return rhinAPIJSONResponse(nil, http.StatusOK, live), nil
	}))
	router := infoTestRouter(t, deps)
	reply := &pickerTestMessenger{}
	if err := infoTestCall(t, context.Background(), router, "quran", []string{"daily"}, reply, false); err != nil {
		t.Fatalf("quran daily: %v", err)
	}
	if gotPath != "/v1/info/quran?mode=daily" {
		t.Fatalf("gateway request = %q, want mode=daily", gotPath)
	}
	joined := strings.Join(reply.replies, "\n")
	for _, want := range []string{"QS. Al-Ma'arij: 44", "خَاشِعَةً اَبْصَارُهُمْ", "Pandangan mereka tertunduk"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("daily reply missing %q:\n%s", want, joined)
		}
	}
	if strings.Index(joined, "خَاشِعَةً") > strings.Index(joined, "Pandangan mereka tertunduk") {
		t.Fatalf("daily reply should render the verse before its translation:\n%s", joined)
	}
	assertNoProviderAttribution(t, joined)
	// The menu must offer daily again.
	menu := &pickerTestMessenger{}
	if err := infoTestCall(t, context.Background(), router, "quran", nil, menu, false); err != nil {
		t.Fatalf("quran menu: %v", err)
	}
	if menuText := strings.Join(menu.replies, "\n"); !strings.Contains(menuText, ".quran daily") {
		t.Fatalf("quran menu missing .quran daily:\n%s", menuText)
	}
}

func TestRhinAPIInfoFlagsJoinFreeText(t *testing.T) {
	cases := []struct {
		name string
		args []string
		key  string
		want string
	}{
		{"cuaca", []string{"--q", "Jakarta", "Selatan"}, "q", "Jakarta Selatan"},
		{"Yogyakarta positional", []string{"Yogyakarta"}, "q", "Yogyakarta"},
		{"multi-word positional", []string{"Kota", "Jakarta", "Selatan"}, "q", "Kota Jakarta Selatan"},
		{"quran", []string{"--mode", "search", "--q", "hati", "tenang"}, "q", "hati tenang"},
		{"primbon", []string{"--type", "artinama", "--name", "Budi", "Santoso"}, "name", "Budi Santoso"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			deps := &Deps{RhinAPIPicker: NewRhinAPIPicker(&Deps{})}
			deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				got = r.URL.Query().Get(tc.key)
				return rhinAPIJSONResponse(nil, http.StatusOK, `{"data":{"items":[{"title":"ok"}]}}`), nil
			}))
			command := tc.name
			if command == "Yogyakarta positional" || command == "multi-word positional" {
				command = "cuaca"
			}
			if err := infoTestCall(t, context.Background(), infoTestRouter(t, deps), command, tc.args, &pickerTestMessenger{}, false); err != nil {
				t.Fatalf("handler: %v", err)
			}
			if got != tc.want {
				t.Fatalf("%s = %q, want %q", tc.key, got, tc.want)
			}
		})
	}
}

func infoArgs(name string) []string {
	switch name {
	case "cuaca":
		return []string{"--adm4", "31.71.01.1001"}
	case "gempa":
		return nil
	case "libur":
		return []string{"2026"}
	case "krl":
		return []string{"--from", "A", "--to", "B"}
	case "tv":
		return []string{"antv"}
	case "berita":
		return []string{"kompas"}
	case "shalat":
		return []string{"cities"}
	case "quran":
		return []string{"surah", "1"}
	case "hadis":
		return []string{"books"}
	case "islami":
		return []string{"doa"}
	case "kitab":
		return []string{"--q", "Yohanes 1:1"}
	case "lokasi":
		return []string{"city", "Jakarta"}
	case "bola":
		return []string{"live"}
	case "kripto":
		return []string{"bitcoin"}
	case "primbon":
		return []string{"--type", "zodiak", "--date", "1990-01-01"}
	case "radio":
		return []string{"--tag", "news"}
	case "random":
		return []string{"anime-quote"}
	case "whois":
		return []string{"example.com"}
	case "aksara":
		return []string{"l2j", "Halo"}
	}
	return nil
}

func TestRhinAPIInfoSharedPickerFullListCachedDetailNoRefetch(t *testing.T) {
	var calls atomic.Int32
	deps := &Deps{}
	deps.RhinAPIPicker = NewRhinAPIPicker(deps)
	deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		items := make([]string, 25)
		for i := range items {
			items[i] = `{"title":"Berita ` + string(rune('A'+i)) + `"}`
		}
		return rhinAPIJSONResponse(nil, http.StatusOK, `{"success":true,"code":200,"message":"ok","data":{"items":[`+strings.Join(items, ",")+`]}}`), nil
	}))
	sender := &pickerTestSender{}
	deps.InteractiveSender = sender
	router := infoTestRouter(t, deps)
	route, _ := router.Lookup("berita")
	env := pickerEnvelope("chat@s.whatsapp.net", "sender@s.whatsapp.net")
	env.Command, env.Args = "berita", []string{"kompas"}
	reply := &pickerTestMessenger{}
	cc := &dispatch.CommandContext{Envelope: env, Reply: reply}
	if err := route.Spec.Handler(context.Background(), cc); err != nil {
		t.Fatalf("berita: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("initial calls=%d", calls.Load())
	}
	if len(sender.sent) != 1 {
		t.Fatalf("interactive sends = %d, want one full list", len(sender.sent))
	}
	rows := nativeListRowIDs(t, sender.sent[0].msg)
	if len(rows) != 25 {
		t.Fatalf("news full list rows = %d, want 25 in one list", len(rows))
	}
	if quick := pickerQuickIDs(t, sender.sent[0].msg); len(quick) != 0 {
		t.Fatalf("news full list quick replies = %v, want no nav", quick)
	}
	before := calls.Load()
	if _, err := pickerTap(t, router, reply, env, rows[0]); err != nil {
		t.Fatalf("cached detail tap: %v", err)
	}
	if calls.Load() != before {
		t.Fatalf("cached detail refetched: %d -> %d", before, calls.Load())
	}
	// A detail without actions/CTAs is body-only: one complete text card, no
	// second interactive message and no refetch.
	if len(reply.replies) == 0 || !strings.Contains(reply.replies[len(reply.replies)-1], "Berita A") {
		t.Fatalf("cached article detail missing: sends=%d replies=%q", len(sender.sent), reply.replies)
	}
}
