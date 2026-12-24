package commands

import (
	"encoding/json"
	"strings"
	"testing"
)

// RhinAPI passes on every field a source sends; replies show the useful ones.
func TestRhinAPIRepliesShowOnlyLabelledFields(t *testing.T) {
	info := func(name, raw string) string {
		var data rhinapiInfoData
		if err := json.Unmarshal([]byte(raw), &data); err != nil {
			t.Fatal(err)
		}
		if name == "random" {
			return infoRandomCaption(data, data.Items[0])
		}
		_, sections := rhinapiInfoSections(rhinapiInfoSpec{name: name}, data, nil)
		return strings.Join(sections, "\n")
	}
	var p catalogPaginator
	var fields catalogFields
	if err := json.Unmarshal([]byte(`{"studio":"MAPPA","genres":["Aksi","Drama"],"synonyms":[{"x":1}],"score":{"a":1},"mal_rank_raw":7,"attribution":"MangaDex","runtime":152,"cast":[{"name":"Christian Bale","character":"Bruce Wayne"},{"name":"Figuran"}]}`), &fields); err != nil {
		t.Fatal(err)
	}
	catalogAppendFields(&p, fields)
	catalog := ""
	for _, seg := range p.segments {
		catalog += seg.text + "\n"
	}
	for _, tc := range []struct {
		name, got  string
		want, deny []string
	}{
		{"catalog", catalog, []string{"MAPPA", "Aksi, Drama", "Sumber data*: MangaDex", "152 menit", "Christian Bale (Bruce Wayne), Figuran"}, []string{"{", "[", "rank"}},
		{"krl", info("krl", `{"items":[{"title":"KA 1234 tujuan Bogor","fields":{"train_id":"1234","destination":"Bogor","platform":"1","departure":"05:10","runs_today":true}}]}`),
			[]string{"KA 1234 tujuan Bogor", "Peron", "Berangkat", "ModaHub", "OpenStreetMap", "ODbL"}, []string{"Kereta", "Runs"}},
		{"quran", info("quran", `{"items":[{"number":"1","translation":"Arti[1]","footnotes":"1) Penjelasan"}]}`), []string{"Penjelasan"}, nil},
		{"gempa", info("gempa", `{"items":[{"title":"Laut","fields":{"magnitude":5,"attribution":"BMKG"}}]}`), []string{"BMKG"}, nil},
		{"random", info("random", `{"source":"meal","items":[{"title":"Nasi","fields":{"ingredients":["1 telur","nasi"],"strMeasure1":"1"}}]}`), []string{"1 telur, nasi"}, []string{"Measure"}},
	} {
		for _, w := range tc.want {
			if !strings.Contains(tc.got, w) {
				t.Errorf("%s lost %q: %s", tc.name, w, tc.got)
			}
		}
		for _, d := range tc.deny {
			if strings.Contains(tc.got, d) {
				t.Errorf("%s shows %q: %s", tc.name, d, tc.got)
			}
		}
	}
}
