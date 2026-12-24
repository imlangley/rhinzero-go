package commands

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func TestRhinAPIUploadFailureNamesUploadPhaseWithoutAttribution(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusServiceUnavailable,
			`{"error":{"code":"upstream_unavailable","message":"provider secret","retryable":false,"outcome_unknown":true},"meta":{"request_id":"req-upload"}}`), nil
	}))
	env := ingest.Envelope{ChatJID: "c", Command: "tourl", Media: ingest.MediaInfo{Kind: ingest.MediaImage, MimeType: "image/png"}}
	cc := &dispatch.CommandContext{Envelope: env, Reply: msgr}
	err := u.uploadCmd("termaicdn")(context.Background(), cc)
	if err == nil || !cc.MediaFailed() {
		t.Fatalf("upload err=%v mediaFailed=%v, want honest failure", err, cc.MediaFailed())
	}
	var note *dispatch.FailureNote
	if !errors.As(err, &note) {
		t.Fatalf("err = %v, want FailureNote", err)
	}
	if note.Note != personaUploadNote || strings.Contains(note.Note, "HTTP") {
		t.Fatalf("note = %q, want the persona upload note without HTTP status", note.Note)
	}
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || apiErr.Status != 503 {
		t.Fatalf("typed cause lost: %v", err)
	}
	assertNoProviderAttribution(t, note.Error())
	assertNoProviderAttribution(t, note.Note)
}

func TestRhinAPIPickerNestedFailureUsesChildNote(t *testing.T) {
	child := &dispatch.FailureNote{Note: personaOutageNote, Err: errors.New("maker.image: 503")}
	err := rhinapiPickActionFailure(dispatch.NestedInvocation{Command: "canvas", RawArgs: "kiss"}, child)
	var note *dispatch.FailureNote
	if !errors.As(err, &note) {
		t.Fatalf("err = %v, want FailureNote", err)
	}
	for _, want := range []string{"aksi `canvas kiss` gagal", personaOutageNote} {
		if !strings.Contains(note.Note, want) {
			t.Fatalf("note = %q, want %q", note.Note, want)
		}
	}
	if strings.Contains(note.Note, "rhinapi_pick") {
		t.Fatalf("note still names the internal picker: %q", note.Note)
	}
	assertNoProviderAttribution(t, note.Error())
}

func TestRhinAPIInfoRenderLiveShapesAndNoAttribution(t *testing.T) {
	longPrimbon := strings.Repeat("Ramalan panjang Capricorn. ", 30)
	longTafsir := strings.Repeat("Tafsir lengkap ayat. ", 40)
	cases := []struct {
		name  string
		args  []string
		body  string
		wants []string
		ban   []string
	}{
		{"cuaca", []string{"--adm4", "31.71.01.1001"}, `{"items":[{"title":"Gambir","fields":{"adm4":"31.71.01.1001","kecamatan":"Gambir","kotkab":"Kota Adm. Jakarta Pusat","provinsi":"DKI Jakarta","lat":"-6.17","lon":"106.82","timezone":"Asia/Jakarta","weather_desc":"Hujan Ringan","local_datetime":"2026-12-18 13:00:00","temperature_c":"29","humidity":"81","ws":"4.6","wd":"N"}}]}`,
			[]string{"*Lokasi*: Gambir", "*Provinsi*: DKI Jakarta", "- *18 Desember 2026 · 13.00*: Hujan Ringan, 29°C, kelembapan 81%, angin 4,6 km/jam dari utara"}, []string{"request", "provider:", "Cuaca:"}},
		{"gempa", nil, `{"items":[{"title":"Pusat gempa di Kolaka Timur","date":"2026-12-17T02:48:19+00:00","fields":{"magnitude":"2.8","kedalaman":"10 km","tanggal":"17 Des 2026","jam":"09:48:19 WIB","lintang":"4.07 LS","bujur":"121.81 BT","dirasakan":"II - III Kolaka Timur","potensi":"Gempa ini dirasakan","attribution":"BMKG","datetime":"2026-12-17T02:48:19+00:00"}}]}`,
			[]string{"*Magnitudo*: 2,8", "*Kedalaman*: 10 km", "*Dirasakan*: II - III Kolaka Timur", "*Potensi*: Gempa ini dirasakan", "*Sumber data*: BMKG"}, []string{"attribution", "datetime:"}},
		{"berita", []string{"kompas"}, `{"source":"kompas","items":[{"title":"Judul Berita","url":"https://example.com/news","type":"News","date":"18 Desember 2026","fields":{"published_at":"18 Desember 2026","summary":"Ringkasan berita singkat."}}]}`,
			[]string{"Judul Berita", "18 Desember 2026", "Ringkasan berita singkat.", "https://example.com/news"}, []string{"published_at", "provider:"}},
		{"berita fields only", []string{"cnn"}, `{"source":"cnn","items":[{"title":"Judul Lain","url":"https://example.com/other","fields":{"published_at":"19 Desember 2026","summary":"Isi ringkasan."}}]}`,
			[]string{"Judul Lain", "19 Desember 2026", "Isi ringkasan.", "https://example.com/other"}, []string{"published_at", "summary:", "provider:"}},
		{"berita date type", []string{"kompas"}, `{"source":"kompas","items":[{"title":"Judul Kompas","url":"https://example.com/k","date":"19 Desember 2026","type":"News","fields":{"published_at":"19 Desember 2026"}}]}`,
			[]string{"Judul Kompas", "19 Desember 2026 · Berita", "https://example.com/k"}, []string{"tanggalnya belum disertakan", "ringkasannya belum disertakan", "published_at"}},
		{"tv live", []string{"antv"}, `{"items":[{"title":"Sinema Spesial Horor : Tumbal 97","fields":{"program":"Sinema Spesial Horor : Tumbal 97","time":"00:00WIB"}}]}`,
			[]string{"Sinema Spesial Horor : Tumbal 97", "*Tayang*: 00:00 WIB"}, []string{"program:", "time:", "*Acara*:", "00:00WIB"}},
		{"tv program", []string{"antv"}, `{"items":[{"title":"Jadwal Malam","fields":{"program":"Sinema Spesial","time":"20:00"}}]}`,
			[]string{"Jadwal Malam", "*Acara*: Sinema Spesial", "*Tayang*: 20:00"}, []string{"program:", "time:"}},
		{"shalat schedule", []string{"schedule", "Jakarta", "2026-12-17"}, `{"city":"Jakarta","date":"2026-12-17","items":[{"title":"imsak","text":"04:02"},{"title":"subuh","text":"04:12"}]}`,
			[]string{"*Kota*: Jakarta", "*Imsak*: 04:02", "*Subuh*: 04:12"}, []string{"judul:", "teks:"}},
		{"shalat cities", []string{"cities"}, `{"items":[{"id":"317","title":"Aceh Barat"}]}`,
			[]string{"- Aceh Barat"}, []string{"id:"}},
		{"quran surah", []string{"surah", "1"}, `{"mode":"surah","title":"Al-Fatihah","translation":"Pembukaan","items":[{"number":"1","text":"Bismillah","translation":"Dengan nama Allah"}]}`,
			[]string{"Al-Fatihah", "Pembukaan", "Ayat 1", "Dengan nama Allah"}, []string{"teks:", "terjemahan:"}},
		{"quran tafsir", []string{"tafsir", "1"}, `{"mode":"tafsir","title":"Al-Fatihah","items":[{"number":"1","text":"` + longTafsir + `"}]}`,
			[]string{"Tafsir lengkap ayat.", strings.TrimSpace(longTafsir[:120])}, []string{"..."}},
		{"quran daily", []string{"daily"}, `{"mode":"daily","title":"QS. Al-Ma'arij: 44","text":"خَاشِعَةً اَبْصَارُهُمْ","translation":"Pandangan mereka tertunduk (serta) diliputi kehinaan."}`,
			[]string{"QS. Al-Ma'arij: 44", "خَاشِعَةً اَبْصَارُهُمْ", "Pandangan mereka tertunduk"}, []string{"Efesus", "request", "provider:"}},
		{"kitab", []string{"kejadian"}, `{"items":[{"title":"Kejadian","fields":{"nomor":"1","perjanjian":"Perjanjian Lama","singkatan":"Kej","total_pasal":"50"}}]}`,
			[]string{"Kejadian (Kej) · Perjanjian Lama · 50 pasal"}, []string{"total_pasal:", "nomor:"}},
		{"islami", []string{"doa"}, `{"type":"doa","title":"Doa Keseharian","items":[{"id":"doa-1","title":"Doa Bangun Tidur"}]}`,
			[]string{"Daftar Doa", "- Doa Bangun Tidur"}, []string{"id:"}},
		{"lokasi", []string{"country", "Indonesia"}, `{"mode":"country","items":[{"title":"Malaysia","day":"neighbors"},{"title":"Papua New Guinea","day":"neighbors"}]}`,
			[]string{"*Negara tetangga*: Malaysia, Papua New Guinea"}, []string{"hari:", "neighbors"}},
		{"bola", []string{"live"}, `{"mode":"live","items":[{"title":"Ajax vs Getafe","subtitle":"Conference League","date":"2026-12-17T20:00:00Z","fields":{"score":"1 - 2","status":"RESULT","league":"Conference League","channel":"Johan Cruijff ArenA","home":"Ajax","away":"Getafe"}}]}`,
			[]string{"Ajax vs Getafe", "Skor 1 - 2", "Selesai", "*Stadion*: Johan Cruijff ArenA"}, []string{"away:", "home:", "status:"}},
		{"kripto", []string{"btc"}, `{"items":[{"id":"BTC","title":"Bitcoin","fields":{"pair":"BTCUSDT","price_usd":"45685.65","price_idr":"840268582.08","change_24h_percent":"3.771","high_24h_usd":"46493.32","low_24h_usd":"43762.17"}}]}`,
			[]string{"Bitcoin (BTC)", "US$ 45.685,65", "Rp 840.268.582", "+3,8%", "bukan nasihat investasi"}, []string{"change_24h_percent:", "price_usd:"}},
		{"primbon", []string{"--type", "zodiak", "--date", "2020-01-01"}, `{"type":"zodiak","title":"zodiak","fields":{"zodiak":"` + longPrimbon + `"}}`,
			[]string{"Ramalan panjang Capricorn.", strings.TrimSpace(longPrimbon[:80])}, []string{"request", "provider:"}},
		{"primbon tafsir", []string{"--type", "tafsirmimpi", "--q", "ular"}, `{"title":"ular","text":"Solusi - Menanggulangi akibat dari tafsir mimpi yang buruk","type":"tafsirmimpi","fields":{"keyword":"ular","total":"0"}}`,
			[]string{"ular", "Solusi - Menanggulangi"}, []string{"keyword", "total:", "request", "provider:"}},
		{"radio", []string{"--q", "prambors"}, `{"stations":[{"id":"uuid","name":"Prambors FM","stream_url":"https://radio.example/stream","codec":"AAC","homepage":"https://radio.example","tags":"pop","fields":{"bitrate":"64","codec":"AAC","homepage":"https://radio.example","popularity":"783","source":"otakudesu-community","tags":"pop"}}]}`,
			[]string{"Prambors FM", "https://radio.example/stream", "https://radio.example", "*Kualitas suara*: 64 kbps", "*Popularitas*: 783", "*Genre*: pop"}, []string{"uuid", "otakudesu-community", "source:"}},
		{"whois", []string{"example.com"}, `{"domain":"example.com","registrar":"Registrar","created_at":"1995-08-14","expires_at":"2027-08-13","status":["client delete prohibitedclient transfer prohibited"],"nameservers":["ns1.example.com"]}`,
			[]string{"*Domain*: example.com", "*Status*: client delete prohibited", "*Status*: client transfer prohibited", "*Nameserver*: ns1.example.com"}, []string{"request", "provider:"}},
		{"whois live", []string{"example.com"}, `{"domain":"example.com","registrar":"Registrar","status":["client delete prohibited","client transfer prohibited","client update prohibited"],"nameservers":["elliott.ns.cloudflare.com","hera.ns.cloudflare.com"]}`,
			[]string{"*Status*: client delete prohibited", "*Status*: client transfer prohibited", "*Status*: client update prohibited", "*Nameserver*: elliott.ns.cloudflare.com", "*Nameserver*: hera.ns.cloudflare.com"}, []string{"request", "provider:", "*Status*: client delete prohibitedclient"}},
		{"aksara", []string{"l2j", "aku"}, `{"direction":"latin-jawa","text":"ꦲꦏꦸ"}`,
			[]string{"*Arah*: Latin ke Jawa", "ꦲꦏꦸ"}, []string{"request", "provider:"}},
		{"random meal", []string{"meal"}, `{"source":"meal","title":"Paella","text":"Langkah memasak.","url":"https://example.com/meal","fields":{"idmeal":"53151","strcategory":"Seafood","strcountry":"Spain","strarea":"Spanish","stryoutube":"https://youtube.com/watch?v=x","strtags":"unknown"}}`,
			[]string{"Paella", "*Kategori*: Seafood", "*Negara*: Spain", "*Daerah*: Spanish", "https://example.com/meal", "https://youtube.com/watch?v=x"}, []string{"idmeal", "strcategory:", "request", "provider:"}},
		{"random anime-quote", []string{"anime-quote"}, `{"source":"anime-quote","title":"Fairy Tail","artist":"Makarov","text":"Kutipan"}`,
			[]string{"Fairy Tail", "*Artis*: Makarov", "Kutipan"}, []string{"sumber:", "request", "provider:"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deps := &Deps{RhinAPIPicker: NewRhinAPIPicker(&Deps{})}
			deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				return rhinAPIJSONResponse(r, http.StatusOK, `{"data":`+tc.body+`,"meta":{"request_id":"req-leak","provider":"irengcloud"}}`), nil
			}))
			reply := &pickerTestMessenger{}
			if tc.name == "quran tafsir" {
				// The long tafsir page must be delivered intact.
				if err := infoTestCall(t, context.Background(), infoTestRouter(t, deps), "quran", tc.args, reply, false); err != nil {
					t.Fatalf("handler: %v", err)
				}
			} else if err := infoTestCall(t, context.Background(), infoTestRouter(t, deps), strings.Fields(tc.name)[0], tc.args, reply, false); err != nil {
				t.Fatalf("handler: %v", err)
			}
			joined := reply.result(t, tc.wants)
			for _, banned := range tc.ban {
				if strings.Contains(joined, banned) {
					t.Errorf("reply leaked %q:\n%s", banned, joined)
				}
			}
			// BMKG must be named for earthquakes; nothing else may be.
			if tc.name == "gempa" {
				joined = strings.ReplaceAll(joined, "*Sumber data*: BMKG", "")
			}
			assertNoProviderAttribution(t, joined)
		})
	}
}

func TestRhinAPIInfoWeatherForecastLiveShape(t *testing.T) {
	body := `{"items":[` +
		`{"title":"Gambir","fields":{"adm4":"31.71.01.1001","kecamatan":"Gambir","kotkab":"Kota Adm. Jakarta Pusat","provinsi":"DKI Jakarta","lat":"-6.17","lon":"106.82","timezone":"Asia/Jakarta","weather_desc":"Hujan Ringan","weather":"61","local_datetime":"2026-12-18 13:00:00","temperature_c":"29","humidity":"81","ws":"4.6","wd":"N"}},` +
		`{"title":"Gambir","fields":{"adm4":"31.71.01.1001","kecamatan":"Gambir","kotkab":"Kota Adm. Jakarta Pusat","provinsi":"DKI Jakarta","lat":"-6.17","lon":"106.82","timezone":"Asia/Jakarta","weather_desc":"Berawan","weather":"3","local_datetime":"2026-12-18 16:00:00","temperature_c":"28","humidity":"83","ws":"1","wd":"SW"}}` +
		`]}`
	deps := &Deps{RhinAPIPicker: NewRhinAPIPicker(&Deps{})}
	deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":`+body+`,"meta":{"request_id":"req-w","provider":"irengcloud"}}`), nil
	}))
	reply := &pickerTestMessenger{}
	if err := infoTestCall(t, context.Background(), infoTestRouter(t, deps), "cuaca", []string{"--adm4", "31.71.01.1001"}, reply, false); err != nil {
		t.Fatalf("cuaca: %v", err)
	}
	joined := strings.Join(reply.replies, "\n")
	if got := strings.Count(joined, "*Lokasi*: Gambir"); got != 1 {
		t.Fatalf("location header count = %d, want 1 (not repeated per forecast item):\n%s", got, joined)
	}
	for _, want := range []string{
		"*Provinsi*: DKI Jakarta",
		"- *18 Desember 2026 · 13.00*: Hujan Ringan, 29°C, kelembapan 81%, angin 4,6 km/jam dari utara",
		"- *18 Desember 2026 · 16.00*: Berawan, 28°C, kelembapan 83%, angin 1 km/jam dari barat daya",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("weather reply missing %q:\n%s", want, joined)
		}
	}
	for _, banned := range []string{"Cuaca: 61", "request", "provider:", "irengcloud"} {
		if strings.Contains(joined, banned) {
			t.Errorf("weather reply leaked %q:\n%s", banned, joined)
		}
	}
	assertNoProviderAttribution(t, joined)
}

func TestRhinAPIInfoIslamiDoaRejectsNumericIDAndListsCategories(t *testing.T) {
	var calls atomic.Int32
	deps := &Deps{RhinAPIPicker: NewRhinAPIPicker(&Deps{})}
	deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if id := r.URL.Query().Get("id"); id != "" {
			t.Errorf("islami list request sent unsupported id=%q", id)
		}
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"type":"doa","title":"Doa Keseharian","items":[{"id":"doa-1","title":"Doa Bangun Tidur"},{"id":"doa-ilmu","title":"Doa Ilmu"}]}}`), nil
	}))
	router := infoTestRouter(t, deps)
	err := infoTestCall(t, context.Background(), router, "islami", []string{"doa", "1"}, &pickerTestMessenger{}, false)
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) || !strings.Contains(usage.Message, "bukan angka") {
		t.Fatalf("islami doa 1 err = %v, want usage hint about numeric id", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("islami doa 1 fetched %d times, want 0", calls.Load())
	}
	reply := &pickerTestMessenger{}
	if err := infoTestCall(t, context.Background(), router, "islami", []string{"doa"}, reply, false); err != nil {
		t.Fatalf("islami doa list: %v", err)
	}
	joined := strings.Join(reply.replies, "\n")
	for _, want := range []string{"Daftar Doa", "Doa Bangun Tidur", "Pilih satu untuk membaca isinya."} {
		if !strings.Contains(joined, want) {
			t.Fatalf("islami doa list missing %q:\n%s", want, joined)
		}
	}
	assertNoProviderAttribution(t, joined)
}

func TestRhinAPIInfoIslamiCategorySelectorAndDetailIDs(t *testing.T) {
	var seen []string
	deps := &Deps{RhinAPIPicker: NewRhinAPIPicker(&Deps{})}
	deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()
		gotType, gotID := q.Get("type"), q.Get("id")
		seen = append(seen, gotType+":"+gotID)
		switch gotType {
		case "khutbah", "tahlil":
			return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"type":"`+gotType+`","title":"`+gotType+` Contoh","text":"Isi `+gotType+`"}}`), nil
		case "wirid":
			if gotID == "hizib" {
				return rhinAPIJSONResponse(r, http.StatusBadGateway, `{"error":{"code":"upstream_invalid","message":"detail wirid upstream kosong"}}`), nil
			}
			if gotID == "hizib503" {
				return rhinAPIJSONResponse(r, http.StatusServiceUnavailable, `{"error":{"code":"upstream_unavailable","message":"circuit open"}}`), nil
			}
			return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"type":"wirid","title":"Daftar Wirid","items":[{"id":"hizib","title":"Hizib"},{"id":"hizib503","title":"Hizib 503"}]}}`), nil
		default:
			if gotID != "" {
				return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"type":"doa","title":"Doa Ilmu","items":[{"id":"1","title":"Doa memohon ilmu","text":"Allahumma inni as'aluka ilman nafi'an"}]}}`), nil
			}
			return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"type":"`+gotType+`","title":"Daftar","items":[{"id":"doa-ilmu","title":"Doa Ilmu"},{"id":"hizib","title":"Hizib"},{"id":"maulid-dibai","title":"Maulid Diba'i"}]}}`), nil
		}
	}))
	router := infoTestRouter(t, deps)

	// Selector resolves against the list, then fetches detail with the
	// canonical category slug and renders the real content.
	reply := &pickerTestMessenger{}
	if err := infoTestCall(t, context.Background(), router, "islami", []string{"doa", "ilmu"}, reply, false); err != nil {
		t.Fatalf("islami doa ilmu: %v", err)
	}
	if len(seen) != 2 || seen[0] != "doa:" || seen[1] != "doa:doa-ilmu" {
		t.Fatalf("islami doa ilmu requests = %v, want list then detail doa:doa-ilmu", seen)
	}
	joined := strings.Join(reply.replies, "\n")
	for _, want := range []string{"Doa Ilmu", "Doa memohon ilmu", "Allahumma inni as'aluka ilman nafi'an"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("islami doa ilmu missing %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "belum didukung layanan") || strings.Contains(joined, "belum tersedia dari sumber") {
		t.Fatalf("islami doa ilmu detail rendered as unavailable:\n%s", joined)
	}
	assertNoProviderAttribution(t, joined)

	// Gateway fail-closed 502 upstream_invalid for empty upstream detail is a
	// typed FailureNote with an honest note, not an HTTP outage or success card.
	seen = nil
	err := infoTestCall(t, context.Background(), router, "islami", []string{"wirid", "hizib"}, &pickerTestMessenger{}, false)
	var note *dispatch.FailureNote
	if !errors.As(err, &note) || !strings.Contains(note.Note, "detail wirid belum bisa diambil") || strings.Contains(note.Note, "HTTP 502") {
		t.Fatalf("islami wirid hizib err = %v, want honest detail-unavailable FailureNote", err)
	}
	if len(seen) != 2 || seen[0] != "wirid:" || seen[1] != "wirid:hizib" {
		t.Fatalf("islami wirid hizib requests = %v, want list then detail wirid:hizib", seen)
	}
	var apiErr *rhinapi.Error
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadGateway || apiErr.Code != "upstream_invalid" {
		t.Fatalf("typed 502 cause lost: %v", err)
	}
	assertNoProviderAttribution(t, note.Note)

	// A circuit-open 503 on the detail request is the same unavailable detail
	// from the user's point of view; never surface a bare HTTP outage note.
	seen = nil
	err = infoTestCall(t, context.Background(), router, "islami", []string{"wirid", "hizib503"}, &pickerTestMessenger{}, false)
	var note503 *dispatch.FailureNote
	if !errors.As(err, &note503) || !strings.Contains(note503.Note, "detail wirid belum bisa diambil") || strings.Contains(note503.Note, "HTTP 503") {
		t.Fatalf("islami wirid hizib503 err = %v, want same honest detail-unavailable FailureNote", err)
	}
	if len(seen) != 2 || seen[0] != "wirid:" || seen[1] != "wirid:hizib503" {
		t.Fatalf("islami wirid hizib503 requests = %v", seen)
	}
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusServiceUnavailable || apiErr.Code != "upstream_unavailable" {
		t.Fatalf("typed 503 cause lost: %v", err)
	}
	assertNoProviderAttribution(t, note503.Note)

	// Unknown category never fetches detail.
	seen = nil
	err = infoTestCall(t, context.Background(), router, "islami", []string{"wirid", "tidak-ada"}, &pickerTestMessenger{}, false)
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) || !strings.Contains(usage.Message, "ga ketemu") {
		t.Fatalf("islami wirid unknown err = %v, want not-found hint", err)
	}
	if len(seen) != 1 || seen[0] != "wirid:" {
		t.Fatalf("unknown selector requests = %v, want list only", seen)
	}

	for _, typ := range []string{"khutbah", "tahlil"} {
		seen = nil
		reply := &pickerTestMessenger{}
		if err := infoTestCall(t, context.Background(), router, "islami", []string{typ, "k1"}, reply, false); err != nil {
			t.Fatalf("islami %s k1: %v", typ, err)
		}
		if len(seen) != 1 || seen[0] != typ+":k1" {
			t.Fatalf("islami %s k1 requests = %v, want detail only", typ, seen)
		}
		if !strings.Contains(strings.Join(reply.replies, "\n"), "Isi "+typ) {
			t.Fatalf("islami %s k1 missing detail body: %v", typ, reply.replies)
		}
	}
}

func TestRhinAPIInfoNewsMissingDateSummaryStatedHonestly(t *testing.T) {
	cases := []struct {
		name, source, body string
		wants, bans        []string
	}{
		{
			"antara no date summary", "antara",
			`{"data":{"source":"antara","items":[{"title":"Judul Antara","url":"https://example.com/a","poster":"https://example.com/p.jpg"}]}}`,
			[]string{"Judul Antara", "https://example.com/a"},
			[]string{"*Ringkasan*:", "*Tanggal*:", "tanggalnya belum disertakan", "ringkasannya belum disertakan"},
		},
		{
			"kompas date only", "kompas",
			`{"data":{"source":"kompas","items":[{"title":"Judul Kompas","url":"https://example.com/k","fields":{"published_at":"19 Desember 2026"}}]}}`,
			[]string{"Judul Kompas", "19 Desember 2026"},
			[]string{"tanggalnya belum disertakan", "ringkasannya belum disertakan", "*Ringkasan*:"},
		},
		{
			"antara article utm stripped", "antara",
			`{"data":{"source":"antara","items":[{"title":"Judul Antara","url":"https://www.antaranews.com/berita/5928353/gulkarmat?utm_source=antaranews&utm_medium=desktop&utm_campaign=editor_picks&id=7","type":"article","date":"19 Desember 2026"}]}}`,
			[]string{"Judul Antara", "https://www.antaranews.com/berita/5928353/gulkarmat?id=7", "19 Desember 2026 · Artikel"},
			[]string{"utm_", "· article", "ringkasannya belum disertakan"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deps := &Deps{RhinAPIPicker: NewRhinAPIPicker(&Deps{})}
			deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				return rhinAPIJSONResponse(r, http.StatusOK, tc.body), nil
			}))
			reply := &pickerTestMessenger{}
			if err := infoTestCall(t, context.Background(), infoTestRouter(t, deps), "berita", []string{tc.source}, reply, false); err != nil {
				t.Fatalf("berita: %v", err)
			}
			joined := reply.result(t, tc.wants)
			if len(reply.native) != 1 || len(reply.replies) != 0 || len(catalogCTALinks(reply.native[0])) != 1 {
				t.Fatal("expected one article with a CTA")
			}
			for _, ban := range tc.bans {
				if strings.Contains(joined, ban) {
					t.Errorf("berita unexpectedly has %q:\n%s", ban, joined)
				}
			}
		})
	}
}

func TestRhinAPIInfoInteractiveLongNewsAndIslamiCategories(t *testing.T) {
	items := make([]string, 0, 14)
	for i := 0; i < 14; i++ {
		items = append(items, `{"title":"Judul berita panjang nomor `+strconv.Itoa(i+1)+` yang tetap utuh","url":"https://example.com/news/`+strconv.Itoa(i+1)+`/`+strings.Repeat("u", 90)+`","fields":{"published_at":"19 Desember 2026"}}`)
	}
	newsBody := `{"data":{"source":"kompas","items":[` + strings.Join(items, ",") + `]}}`
	doaBody := `{"data":{"type":"doa","title":"Doa Keseharian","items":[` +
		`{"id":"doa-1","title":"Doa Baca Al-Quran"},{"id":"doa-2","title":"Doa Haji & Umrah"},{"id":"doa-3","title":"Doa Hamil & Persalinan"},` +
		`{"id":"doa-4","title":"Doa Ilmu"},{"id":"doa-5","title":"Doa Kematian"},{"id":"doa-6","title":"Doa Keseharian"},` +
		`{"id":"doa-7","title":"Doa Keluarga"},{"id":"doa-8","title":"Doa Keselamatan"},{"id":"doa-9","title":"Doa Perjalanan"},` +
		`{"id":"doa-10","title":"Doa Pernikahan & Rumah Tangga"},{"id":"doa-11","title":"Doa Rezeki"},{"id":"doa-12","title":"Doa Shalat"}]}}`
	sender := &pickerTestSender{}
	deps := &Deps{InteractiveSender: sender}
	deps.RhinAPIPicker = NewRhinAPIPicker(deps)
	deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/info/islamic-text" {
			return rhinAPIJSONResponse(r, http.StatusOK, doaBody), nil
		}
		return rhinAPIJSONResponse(r, http.StatusOK, newsBody), nil
	}))
	router := infoTestRouter(t, deps)
	reply := &pickerTestMessenger{}
	if err := infoTestCall(t, context.Background(), router, "berita", []string{"kompas"}, reply, false); err != nil {
		t.Fatalf("berita: %v", err)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("berita interactive sends = %d, want 1", len(sender.sent))
	}
	newsMsg := sender.sent[0].msg
	newsText := nativeBody(t, newsMsg)
	if utf8Len(newsText) > 900 || strings.Contains(newsText, "Halaman 1") {
		t.Fatalf("berita page 1 body len=%d body=%q", utf8Len(newsText), newsText)
	}
	if len(nativeListRowIDs(t, newsMsg)) == 0 {
		t.Fatal("berita page 1 has no interactive page rows")
	}
	if len(pickerListRows(t, newsMsg)) != 14 || strings.Contains(newsText, "Judul berita panjang nomor 1") {
		t.Fatal("expected all 14 headlines in the sheet, not the body")
	}
	if err := infoTestCall(t, context.Background(), router, "islami", []string{"doa"}, reply, false); err != nil {
		t.Fatalf("islami doa: %v", err)
	}
	if len(sender.sent) != 2 {
		t.Fatalf("islami interactive sends = %d, want 2", len(sender.sent))
	}
	doaMsg := sender.sent[1].msg
	doaText := nativeBody(t, doaMsg)
	if utf8Len(doaText) > 900 || !strings.Contains(doaText, "Pilih satu untuk membaca isinya.") {
		t.Fatalf("islami doa body len=%d body=%q", utf8Len(doaText), doaText)
	}
	if rows := nativeListRowIDs(t, doaMsg); len(rows) != 12 {
		t.Fatalf("islami doa category rows = %d, want 12 in one full list", len(rows))
	}
}

func TestRhinAPIProviderFailureNoteUnsupportedIsHonest(t *testing.T) {
	apiErr := &rhinapi.Error{Status: http.StatusBadRequest, Code: "unsupported_capability"}
	err := providerFailureNote(apiErr)
	var note *dispatch.FailureNote
	if !errors.As(err, &note) || note.Note != personaUnsupportedNote {
		t.Fatalf("err = %v, want persona unsupported FailureNote", err)
	}
	var gotErr *rhinapi.Error
	if !errors.As(err, &gotErr) || gotErr.Status != http.StatusBadRequest {
		t.Fatalf("typed cause lost: %v", err)
	}
	assertNoProviderAttribution(t, note.Error())
	assertNoProviderAttribution(t, note.Note)
}

func TestRhinAPIProviderFailureNoteUpstreamInvalidIsHonest(t *testing.T) {
	apiErr := &rhinapi.Error{Status: http.StatusBadGateway, Code: "upstream_invalid"}
	err := providerFailureNote(apiErr)
	var note *dispatch.FailureNote
	if !errors.As(err, &note) || note.Note != personaNoDataNote || strings.Contains(note.Note, "HTTP") {
		t.Fatalf("err = %v, want honest persona upstream_invalid FailureNote", err)
	}
	var gotErr *rhinapi.Error
	if !errors.As(err, &gotErr) || gotErr.Code != "upstream_invalid" {
		t.Fatalf("typed cause lost: %v", err)
	}
	assertNoProviderAttribution(t, note.Error())
	assertNoProviderAttribution(t, note.Note)
}

func TestRhinAPIInfoNewsUnavailableChannelHonest(t *testing.T) {
	deps := &Deps{RhinAPIPicker: NewRhinAPIPicker(&Deps{})}
	deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusNotFound, `{"error":{"code":"not_found","message":"Route not found"}}`), nil
	}))
	err := infoTestCall(t, context.Background(), infoTestRouter(t, deps), "berita", []string{"jkt48"}, &pickerTestMessenger{}, false)
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) || !strings.Contains(usage.Message, "coba kanal lain") {
		t.Fatalf("berita 404 err = %v, want honest channel-unavailable hint", err)
	}
	assertNoProviderAttribution(t, usage.Message)
}

func TestRhinAPIInfoValidationHintsAndPositionalSearch(t *testing.T) {
	deps := &Deps{RhinAPIPicker: NewRhinAPIPicker(&Deps{})}
	var gotQuery string
	deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		gotQuery = r.URL.RawQuery
		return rhinAPIJSONResponse(r, http.StatusOK, `{"data":{"mode":"search","items":[{"title":"hasil"}]}}`), nil
	}))
	router := infoTestRouter(t, deps)
	// Bad flag pattern must show the command usage, never "Specs".
	err := infoTestCall(t, context.Background(), router, "krl", []string{"--from", "bad@station"}, &pickerTestMessenger{}, false)
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) || strings.Contains(usage.Message, "Specs") || !strings.Contains(usage.Message, ".krl") {
		t.Fatalf("krl bad flag err = %v, want .krl format hint", err)
	}
	// Positional search must map q, not --number.
	reply := &pickerTestMessenger{}
	if err := infoTestCall(t, context.Background(), router, "quran", []string{"search", "iman"}, reply, false); err != nil {
		t.Fatalf("quran search: %v", err)
	}
	if !strings.Contains(gotQuery, "mode=search") || !strings.Contains(gotQuery, "q=iman") || strings.Contains(gotQuery, "number=") {
		t.Fatalf("quran search query = %q, want mode=search&q=iman", gotQuery)
	}
	reply = &pickerTestMessenger{}
	if err := infoTestCall(t, context.Background(), router, "hadis", []string{"search", "sabar"}, reply, false); err != nil {
		t.Fatalf("hadis search: %v", err)
	}
	if !strings.Contains(gotQuery, "mode=search") || !strings.Contains(gotQuery, "q=sabar") {
		t.Fatalf("hadis search query = %q, want mode=search&q=sabar", gotQuery)
	}
	err = infoTestCall(t, context.Background(), router, "hadis", []string{"search"}, &pickerTestMessenger{}, false)
	if !errors.As(err, &usage) || !strings.Contains(usage.Message, ".hadis cari <kata kunci>") || strings.Contains(usage.Message, "Specs") {
		t.Fatalf("hadis missing q err = %v, want command format", err)
	}
	// Quoted multi-word station names survive token splitting and reach the
	// gateway without literal quote characters.
	reply = &pickerTestMessenger{}
	if err := infoTestCall(t, context.Background(), router, "krl", []string{"--from", `"Jakarta`, `Kota"`, "--to", "Bogor"}, reply, false); err != nil {
		t.Fatalf("quoted krl: %v", err)
	}
	if !strings.Contains(gotQuery, "from=Jakarta+Kota") || !strings.Contains(gotQuery, "to=Bogor") {
		t.Fatalf("quoted krl query = %q, want from=Jakarta Kota&to=Bogor", gotQuery)
	}
}

func TestRhinAPITranscriptEntitiesAndPlaceholders(t *testing.T) {
	out := renderTranscript("No Title", "Unknown Channel", "", []ytTranscriptLine{
		{Text: "We&#39;re no strangers &#x1f50e;", Start: "18"},
		{Text: "A full commitment&#39;s", Start: "27"},
	})
	for _, want := range []string{"[00:18] We're no strangers 🔎", "[00:27] A full commitment's"} {
		if !strings.Contains(out, want) {
			t.Fatalf("transcript missing %q:\n%s", want, out)
		}
	}
	for _, bad := range []string{"No Title", "Unknown Channel", "&#39;", "&#x1f50e;"} {
		if strings.Contains(out, bad) {
			t.Fatalf("transcript leaked %q:\n%s", bad, out)
		}
	}
}

func TestRhinAPIDetectScoreRoundedAndNoAttribution(t *testing.T) {
	h := newMediaToolsHarness(t)
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusOK,
			`{"data":{"mode":"ai-text","status":"ok","verdict":"human","items":[{"label":"ai","score":11.226555705070496}]},"meta":{"request_id":"req-d","provider":"jere"}}`), nil
	}))
	m := &rhinapiNewMedia{mediaToolsRegistry: h.m}
	cc := h.cc("deteksi", ingest.MediaNone, "halo")
	if err := m.detectTextCmd()(context.Background(), cc); err != nil {
		t.Fatalf("deteksi: %v", err)
	}
	got := h.msgr.replies[len(h.msgr.replies)-1]
	if !strings.Contains(got, "*Skor AI*: 11,23") || strings.Contains(got, "11.226555") || strings.Contains(got, "%") {
		t.Fatalf("detect score not rounded: %s", got)
	}
	assertNoProviderAttribution(t, got)
}

func TestRhinAPIWhatMusicUnknownIsHonest(t *testing.T) {
	if got := whatMusicTitle("Unknown", "Unknown"); got != "" {
		t.Fatalf("whatMusicTitle Unknown = %q, want empty", got)
	}
	h := newMediaToolsHarness(t)
	h.setRhinAPI(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusOK,
			`{"data":{"mode":"whatmusic","title":"Unknown","artist":"Unknown"},"meta":{"request_id":"req-w","provider":"termai"}}`), nil
	}))
	cc := h.cc("whatmusic", ingest.MediaAudio, "")
	err := h.m.whatMusicCmd()(context.Background(), cc)
	var note *dispatch.FailureNote
	if !errors.As(err, &note) || !strings.Contains(note.Note, "belum nangkep lagunya") {
		t.Fatalf("whatmusic unknown err = %v, want honest not-detected note", err)
	}
	if len(h.msgr.replies) != 0 {
		t.Fatalf("whatmusic unknown sent a reply: %v", h.msgr.replies)
	}
	assertNoProviderAttribution(t, note.Error())
}

func TestRhinAPIResearchProfileBioControlAndEntities(t *testing.T) {
	body := `{"data":{"platform":"tiktok","username":"u","bio":"orca enthusiast\nmeg fan &#039;quoted&#039; &#x1f50e;","followers":"10"},"meta":{"request_id":"req-r","provider":"prexzy"}}`
	target, ok := rhinapiStalkTargetByPlatform("tiktok")
	if !ok {
		t.Fatal("tiktok target missing")
	}
	cc, reply := researchContext("u")
	err := rhinapiStalkTargetHandler(researchDeps(researchAPI(t, body, nil), NewRhinAPIPicker(nil)), target)(context.Background(), cc)
	if err != nil {
		t.Fatalf("cektiktok: %v", err)
	}
	joined := strings.Join(reply.replies, "\n")
	for _, want := range []string{"orca enthusiast", "meg fan 'quoted' 🔎", "*Pengikut*: 10"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("profile missing %q:\n%s", want, joined)
		}
	}
	assertNoProviderAttribution(t, joined)
}

func TestRhinAPIResearchOversizedItemDoesNotFailCommand(t *testing.T) {
	longText := strings.Repeat("deskripsi sangat panjang ", 80)
	body := `{"data":{"source":"spotify","items":[{"title":"Lagu","subtitle":"` + longText + `","fields":{"artist":"Artis","license":"CC-BY"}}]},"meta":{"request_id":"req-r","provider":"jere"}}`
	api := researchAPI(t, body, nil)
	cc, reply := researchContext("spotify", "lagu")
	if err := rhinapiCariHandler(researchDeps(api, NewRhinAPIPicker(nil)))(context.Background(), cc); err != nil {
		t.Fatalf("cari: %v", err)
	}
	joined := strings.Join(reply.replies, "\n")
	if !strings.Contains(joined, "Lagu") || !strings.Contains(joined, "Artis") {
		t.Fatalf("oversized item lost primary fields:\n%s", joined)
	}
	assertNoProviderAttribution(t, joined)
}

func TestRhinAPILyricsOmitsAbsentMetadataAndDecodesEntities(t *testing.T) {
	u, _, msgr := newTestUtilDeps(t)
	u.deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusOK,
			`{"data":{"title":"Lagu","artist":"Artis","text":"It&#039;s okay","fields":{}},"meta":{"request_id":"req-l","provider":"jere"}}`), nil
	}))
	cc := &dispatch.CommandContext{Envelope: ingest.Envelope{ChatJID: "c", Command: "lyrics", RawArgs: "Lagu Artis"}, Reply: msgr}
	if err := u.lyricsCmd()(context.Background(), cc); err != nil {
		t.Fatalf("lyrics: %v", err)
	}
	out := msgr.replies[len(msgr.replies)-1]
	for _, banned := range []string{"Durasi:", "URL", "0:00", "&#039;", "request", "jere"} {
		if strings.Contains(out, banned) {
			t.Fatalf("lyrics output leaked %q:\n%s", banned, out)
		}
	}
	if !strings.Contains(out, "It's okay") {
		t.Fatalf("lyrics entity not decoded:\n%s", out)
	}
}

func TestRhinAPICatalogNoRawFieldsAndLongChapterPagination(t *testing.T) {
	h := newCatHarness(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/anime/search" {
			return catOK(`{"items":[{"id":"boruto","title":"Boruto","episode":"Episode 11","type":"popular_manga","url":"https://example.invalid/boruto","fields":{"source":"otakudesu-community","license":"CC-BY"}}]}`), nil
		}
		return catOK(`{"items":[]}`), nil
	})
	if err := h.invoke("anime", "search", "naruto", "--source", "otakudesu"); err != nil {
		t.Fatalf("anime search: %v", err)
	}
	entries := pickerListRows(t, h.messages()[0])
	if len(entries) != 1 || entries[0].Title != "Boruto" {
		t.Fatalf("wrong root: %v", entries)
	}
	if _, err := pickerTap(t, h.router, h.reply, h.env, entries[0].ID); err != nil {
		t.Fatal(err)
	}
	if len(h.rt.snapshot()) != 1 || len(h.messages()) != 2 || len(h.execRaw) != 0 {
		t.Fatal("detail tap must be cached")
	}
	links := catalogCTALinks(h.messages()[1])
	if len(links) != 1 || !strings.Contains(links[0], "https://example.invalid/boruto") {
		t.Fatal("wrong detail CTA")
	}
	body := strings.Join(h.bodies(), "\n")
	for _, want := range []string{"Boruto", "Episode 11", "Popular manga", "*Lisensi*: CC-BY"} {
		if !strings.Contains(body, want) {
			t.Fatalf("catalog missing %q:\n%s", want, body)
		}
	}
	for _, bad := range []string{"otakudesu-community", "source:", "id: boruto", "Eps Episode"} {
		if strings.Contains(body, bad) {
			t.Fatalf("catalog leaked %q:\n%s", bad, body)
		}
	}
	// All 30 destinations are cached. Tapping a row never refetches the chapter.
	pages := make([]string, 0, 30)
	for i := 0; i < 30; i++ {
		pages = append(pages, `"https://example.invalid/page/`+strconv.Itoa(i)+`/`+strings.Repeat("x", 180)+`"`)
	}
	data := `{"id":"c1","title":"Chapter 1","chapter":"1","pages":[` + strings.Join(pages, ",") + `]}`
	h2 := newCatHarness(t, func(*http.Request) (*http.Response, error) { return catOK(data), nil })
	if err := h2.invoke("komik", "chapter", "--id", "manga", "--chapter", "1"); err != nil {
		t.Fatalf("komik chapter: %v", err)
	}
	msgs := h2.messages()
	if len(msgs) != 1 || len(h2.reply.replies) != 0 {
		t.Fatalf("chapter sends=%d text=%d, want one complete native message", len(msgs), len(h2.reply.replies))
	}
	body = nativeBody(t, msgs[0])
	assertNoProviderAttribution(t, body)
	if utf8Len(body) > rhinapiPickMaxBody {
		t.Fatalf("chapter body too long: %d", utf8Len(body))
	}
	if navIDs := pickerQuickIDs(t, msgs[0]); len(navIDs) != 0 {
		t.Fatalf("chapter retained pagination actions: %v", navIDs)
	}
	rows := pickerListRows(t, msgs[0])
	if len(rows) != 30 || strings.Contains(body, "/page/") {
		t.Fatal("expected 30 cached rows without raw URLs")
	}
	for i, row := range rows {
		if _, err := pickerTap(t, h2.router, h2.reply, h2.env, row.ID); err != nil {
			t.Fatal(err)
		}
		links := catalogCTALinks(h2.messages()[i+1])
		if len(links) != 1 || !strings.Contains(links[0], "/page/"+strconv.Itoa(i)+"/") {
			t.Fatalf("wrong chapter destination %d", i)
		}
	}
	if len(h2.rt.snapshot()) != 1 {
		t.Fatalf("chapter full view refetched: %d calls", len(h2.rt.snapshot()))
	}
}

func utf8Len(s string) int {
	n := 0
	for range s {
		n++
	}
	return n
}

func TestRhinAPIMediaTextEffectRejectsNonURLTheme(t *testing.T) {
	h := newMediaToolsHarness(t)
	m := &rhinapiNewMedia{mediaToolsRegistry: h.m}
	cc := h.cc("textpro", ingest.MediaNone, "neon woi")
	err := m.textEffectCmd("textpro", textProUsage)(context.Background(), cc)
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) || !strings.Contains(usage.Message, "<tautan tema>") || !strings.Contains(usage.Message, "halaman efek") {
		t.Fatalf("textpro non-URL theme err = %v, want URL-theme usage", err)
	}
	if len(h.rhinRequests) != 0 {
		t.Fatalf("textpro non-URL theme called RhinAPI: %+v", h.rhinRequests)
	}
}

// TestCommandSourcesNoUserFacingAttributionLint is the lint-style guard across
// every command source file: no user-visible attribution label, request id or
// gateway provider name may be interpolated into a reply.
func TestCommandSourcesNoUserFacingAttributionLint(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	forbiddenLabel := regexp.MustCompile(`(?i)\b(provider|penyedia|sumber|request)\s*:`)
	providerName := regexp.MustCompile(`(?i)\b(jere|vamx|termai|exsala|irengcloud|prexzy|siputzx|otakudesu-community|bmkg|themealdb|cataas|pokeapi|gamerpower|freetogame|sansekai)\b`)
	uiFactForbidden := map[string]bool{"provider": true, "penyedia": true, "sumber": true, "request": true, "request_id": true}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(".", name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "uiFact" && len(call.Args) > 0 {
					if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if v, err := strconv.Unquote(lit.Value); err == nil && uiFactForbidden[strings.ToLower(strings.TrimSpace(v))] {
							t.Errorf("%s:%d user-facing uiFact label %q is forbidden", name, fset.Position(call.Pos()).Line, v)
						}
					}
				}
			}
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING || strings.HasPrefix(lit.Value, "`") {
				return true
			}
			v, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			if forbiddenLabel.MatchString(v) || strings.Contains(strings.ToLower(v), "req-") {
				t.Errorf("%s:%d forbidden attribution/request-id literal: %q", name, fset.Position(lit.Pos()).Line, v)
			}
			if providerName.MatchString(v) {
				t.Errorf("%s:%d provider name in string literal: %q", name, fset.Position(lit.Pos()).Line, v)
			}
			return true
		})
	}
}

func TestCatalogScheduleEmptyNamesFullCommand(t *testing.T) {
	h := newCatHarness(t, func(*http.Request) (*http.Response, error) {
		return catOK(`{"items":[]}`), nil
	})
	err := h.invoke("anime", "schedule", "--day", "senin")
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("err = %v, want UsageError", err)
	}
	if !strings.Contains(usage.Message, ".anime schedule") || strings.Contains(usage.Message, " .schedule") {
		t.Fatalf("schedule empty message = %q, want full .anime schedule command", usage.Message)
	}
}

func TestEmojiMixHiddenFromMenu(t *testing.T) {
	reg := dispatch.NewRegistry()
	deps := &Deps{}
	if err := registerUtilCommands(reg, deps); err != nil {
		t.Fatalf("register: %v", err)
	}
	route, ok := reg.Freeze().Lookup("emojimix")
	if !ok || !route.Spec.Hidden {
		t.Fatalf("emojimix route = %+v ok=%v, want hidden (not active in menu)", route, ok)
	}
}

// A rejected file is the user's input, not an outage: 413 and 415 say so.
func TestRejectedFileNotesAreNotOutageNotes(t *testing.T) {
	for status, want := range map[int]string{
		http.StatusRequestEntityTooLarge: personaTooLargeNote,
		http.StatusUnsupportedMediaType:  personaBadFormatNote,
	} {
		cause := &rhinapi.Error{Status: status}
		for name, got := range map[string]error{"provider": providerFailureNote(cause), "upload": uploadFailureNote(cause)} {
			var note *dispatch.FailureNote
			if !errors.As(got, &note) || note.Note != want {
				t.Errorf("%s %d: note = %v, want %q", name, status, got, want)
			}
		}
	}
}
