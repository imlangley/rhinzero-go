package commands

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

func TestRhinAPIWeatherLocationArguments(t *testing.T) {
	spec := rhinapiInfoSpec{
		name: "cuaca",
		flags: []rhinapiInfoFlag{
			{name: "adm4", maxLen: 16, pattern: `^[0-9]{2}(\.[0-9]{2}){1,2}(\.[0-9]{4})?$`},
			{name: "q", maxLen: 100},
		},
		positional: func(map[string]string) []string { return []string{"q"} },
	}
	for _, tc := range []struct {
		name string
		args []string
		want map[string]string
	}{
		{"one-word city", []string{"Yogyakarta"}, map[string]string{"q": "Yogyakarta"}},
		{"multi-word city and province", []string{"Daerah", "Istimewa", "Yogyakarta"}, map[string]string{"q": "Daerah Istimewa Yogyakarta"}},
		{"multi-word returned district plus query", []string{"Jakarta", "Selatan"}, map[string]string{"q": "Jakarta Selatan"}},
		{"valid ADM4 short code", []string{"31.71.01"}, map[string]string{"adm4": "31.71.01"}},
		{"positional adm4", []string{"31.71.01.1001"}, map[string]string{"adm4": "31.71.01.1001"}},
		{"explicit q", []string{"--q", "Kota", "Bandung"}, map[string]string{"q": "Kota Bandung"}},
		{"explicit adm4", []string{"--adm4", "31.71.01.1001"}, map[string]string{"adm4": "31.71.01.1001"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := rhinapiInfoParseFlags(".", tc.args, spec, false)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("flags=%v, want %v", got, tc.want)
			}
			for key, want := range tc.want {
				if got[key] != want {
					t.Errorf("%s=%q, want %q", key, got[key], want)
				}
			}
		})
	}
	for _, args := range [][]string{
		{"Yogyakarta", "--q", "Bandung"},
		{"Yogyakarta", "--adm4", "31.71.01.1001"},
		{"--q", "Bandung", "--adm4", "31.71.01.1001"},
		{"--adm4", "31.71.01.1001", "--adm4", "31.72.01"},
		{"--q", "Bandung", "--q", "Yogyakarta"},
	} {
		if _, err := rhinapiInfoParseFlags(".", args, spec, false); err == nil {
			t.Errorf("args %q accepted, want UsageError", args)
		}
	}
}

func TestRhinAPIWeatherLocationMatching(t *testing.T) {
	data := rhinapiInfoData{Items: []rhinapiInfoItem{{Fields: rhinapiInfoFields{
		"desa": "Gambir", "kecamatan": "Gambir", "kotkab": "Kota Adm. Jakarta Pusat", "provinsi": "DKI Jakarta",
	}}}}
	for _, query := range []string{"Gambir", "Jakarta Pusat", "DKI Jakarta", "Jakarta"} {
		if rhinapiInfoWeatherMismatch(query, data) {
			t.Errorf("matching administrative level %q was rejected", query)
		}
	}
	if !rhinapiInfoWeatherMismatch("Surabaya, Jawa Timur", rhinapiInfoData{Items: []rhinapiInfoItem{{Fields: rhinapiInfoFields{
		"kotkab": "Malang", "provinsi": "Jawa Timur",
	}}}}) {
		t.Fatal("province-only overlap accepted a different city")
	}
	if !rhinapiInfoWeatherMismatch("Solo", rhinapiInfoData{City: "Solok"}) {
		t.Fatal("substring city match accepted Solok for Solo")
	}
	for _, query := range []string{"Kota Surabaya, Jawa Timur", "Surabaya Jawa Timur"} {
		if rhinapiInfoWeatherMismatch(query, rhinapiInfoData{Items: []rhinapiInfoItem{{Fields: rhinapiInfoFields{
			"kotkab": "Kota Surabaya", "provinsi": "Jawa Timur",
		}}}}) {
			t.Errorf("matching city and province %q rejected", query)
		}
		if !rhinapiInfoWeatherMismatch(query, rhinapiInfoData{Items: []rhinapiInfoItem{{Fields: rhinapiInfoFields{
			"kotkab": "Malang", "provinsi": "Jawa Timur",
		}}}}) {
			t.Errorf("shared province accepted wrong city for %q", query)
		}
	}
	if !rhinapiInfoWeatherMismatch("Surabaya Jawa Timur", rhinapiInfoData{Items: []rhinapiInfoItem{
		{Fields: rhinapiInfoFields{"kotkab": "Surabaya", "provinsi": "Jawa Barat"}},
		{Fields: rhinapiInfoFields{"kotkab": "Malang", "provinsi": "Jawa Timur"}},
	}}) {
		t.Fatal("location components from different records were combined")
	}
	if rhinapiInfoWeatherMismatch("Yogyakarta", rhinapiInfoData{Items: []rhinapiInfoItem{{Title: "Cuaca", Time: "Yogyakarta"}}}) {
		t.Fatal("generic title or forecast time counted as known location")
	}
}

func TestRhinAPIWeatherQueryAndWrongLocation(t *testing.T) {
	for _, tc := range []struct {
		name, query, body string
		wantErr           bool
	}{
		{"wrong current Yogyakarta result", "Yogyakarta", `{"data":{"location":"Gambir","city":"Gambir","items":[{"fields":{"desa":"Gambir","kecamatan":"Gambir","kotkab":"Kota Adm. Jakarta Pusat","provinsi":"DKI Jakarta","weather_desc":"Hujan"}}]}}`, true},
		{"requested city returned", "Yogyakarta", `{"data":{"city":"Yogyakarta","items":[{"fields":{"provinsi":"DI Yogyakarta"}}]}}`, false},
		{"root hierarchy and alias", "jogja", `{"data":{"fields":{"kotkab":"Kota Yogyakarta","provinsi":"DI Yogyakarta"},"items":[{"fields":{"desa":"Gondokusuman","weather_desc":"Cerah"}}]}}`, false},
		{"partial village", "yogyakarta", `{"data":{"items":[{"fields":{"desa":"Gondokusuman","weather_desc":"Cerah"}}]}}`, false},
		{"known different city returned", "Yogyakarta", `{"data":{"items":[{"fields":{"desa":"Gambir","kecamatan":"Gambir","kotkab":"Kota Adm. Jakarta Pusat","provinsi":"DKI Jakarta","weather_desc":"Hujan"}}]}}`, true},
		{"unknown location label preserved", "Yogyakarta", `{"data":{"items":[{"title":"Cuaca","fields":{"weather_desc":"Cerah"}}]}}`, false},
		{"spaced spelling", "pare pare", `{"data":{"items":[{"fields":{"kotkab":"Kota Parepare","weather_desc":"Cerah"}}]}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotQ string
			deps := &Deps{RhinAPIPicker: NewRhinAPIPicker(&Deps{})}
			deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				gotQ = r.URL.Query().Get("q")
				return rhinAPIJSONResponse(r, http.StatusOK, tc.body), nil
			}))
			reply := &pickerTestMessenger{}
			err := infoTestCall(t, context.Background(), infoTestRouter(t, deps), "cuaca", strings.Fields(tc.query), reply, false)
			if gotQ != tc.query {
				t.Fatalf("provider q=%q, want original %q", gotQ, tc.query)
			}
			var usage *dispatch.UsageError
			switch {
			case tc.wantErr:
				if !errors.As(err, &usage) || !strings.Contains(usage.Message, "daerah lain") {
					t.Fatalf("wrong location err=%v replies=%q", err, reply.replies)
				}
				if len(reply.replies) != 0 || len(reply.native) != 0 || strings.Contains(strings.ToLower(usage.Message), strings.ToLower(tc.query)) {
					t.Fatalf("wrong provider result was rendered: %q", reply.replies)
				}
			case err != nil:
				t.Fatalf("handler: %v", err)
			case tc.name == "root hierarchy and alias":
				reply.result(t, []string{"Kota Yogyakarta", "DI Yogyakarta", "Cerah"})
			case tc.name == "partial village":
				reply.result(t, []string{"Gondokusuman", "Cerah"})
			}
		})
	}
}

// The gateway answers 404 for names that are not a city or regency.
func TestRhinAPIWeatherUnknownRegion(t *testing.T) {
	deps := &Deps{RhinAPIPicker: NewRhinAPIPicker(&Deps{})}
	deps.RhinAPI = newRhinAPITestClient(t, rhinAPIRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return rhinAPIJSONResponse(r, http.StatusNotFound, `{"error":{"code":"not_found","message":"daerah tidak dikenal","retryable":false},"meta":{"request_id":"x"}}`), nil
	}))
	err := infoTestCall(t, context.Background(), infoTestRouter(t, deps), "cuaca", []string{"kuta"}, &pickerTestMessenger{}, false)
	var usage *dispatch.UsageError
	if !errors.As(err, &usage) || !strings.Contains(usage.Message, "kota atau kabupaten") {
		t.Fatalf("unknown region err=%v", err)
	}
}
