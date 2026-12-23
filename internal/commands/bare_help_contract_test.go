package commands

import (
	"regexp"
	"strings"
	"testing"
)

var rawHelp = regexp.MustCompile(`reply/|<url>|format: |cara pake|<cmd|--(q|from|to|city|date|mode|number|type|station|name)\b`)

// Fixed pickers explain every row: no numbered placeholder headings, no raw
// option tokens, no repeated row.
func TestFixedChoicesAllHaveNameAndPurpose(t *testing.T) {
	tables := map[string]struct {
		labels map[string]choiceLabel
		tokens []string
	}{
		"kuis":        {quizTypeLabels, rhinapiQuizTypes},
		"canvas":      {canvasStyleLabels, canvasStyles},
		"cari":        {catalogSourceLabels, rhinapiResearchCatalogSources},
		"carivideo":   {catalogSourceLabels, rhinapiResearchVideoSources},
		"mlbb":        {gameDataLabels, gameDataMLBBModes},
		"kataloggame": {gameDataLabels, gameDataCatalogSources},
		"aipreset":    {imageStyleLabels, distinctStyles(dynamicPresetAliases())},
		"aiedit":      {imageStyleLabels, distinctStyles(dynamicEditAliases())},
	}
	for name, table := range tables {
		titles := map[string]string{}
		for _, token := range table.tokens {
			label, ok := table.labels[token]
			if !ok || label.title == "" || label.purpose == "" {
				t.Errorf("%s %q has no name or purpose", name, token)
				continue
			}
			if other, dup := titles[label.title]; dup {
				t.Errorf("%s %q and %q share the title %q", name, token, other, label.title)
			}
			titles[label.title] = token
		}
	}
}

func TestInfoHelpIsTypedCommandsWithoutRawOptions(t *testing.T) {
	for _, spec := range rhinapiInfoSpecs() {
		if len(spec.menu) == 0 {
			continue
		}
		help := infoHelp(".", spec)
		if !strings.Contains(help, "*Cara Pakai*") || rawHelp.MatchString(help) {
			t.Errorf("%s help = %q", spec.name, help)
		}
	}
	known := map[string]bool{}
	for _, spec := range rhinapiInfoSpecs() {
		known[spec.name] = true
	}
	for name := range infoOptions {
		if !known[name] {
			t.Errorf("options for unknown command %q", name)
		}
	}
}

// Every documented example and every tappable option must pass the command's own
// validation, so nothing offered is rejected when used.
func TestInfoExamplesAndOptionsAreAccepted(t *testing.T) {
	values := strings.NewReplacer(
		"<doa|wirid|khutbah|maulid|tahlil> [kategori]", "doa ilmu", "<kanal> [kata kunci]", "kompas banjir",
		"<stasiun asal>", "bogor", "<stasiun tujuan>", "depok", "<tanggal lahir>", "31-01-2000",
		"<tanggal>", "23-12-2026", "<nomor>", "12", "<kitab>", "bukhari", "<domain>", "contoh.com",
		"<nama pasangan>", "Sari", "<kota>", "bandung",
	)
	placeholder := regexp.MustCompile(`<[^>]+>`)
	for _, spec := range rhinapiInfoSpecs() {
		check := func(raw string) {
			t.Helper()
			if _, err := rhinapiInfoParseFlags(".", strings.Fields(raw), spec, false); err != nil {
				t.Errorf(".%s %s rejected: %v", spec.name, raw, err)
			}
		}
		for _, line := range spec.menu {
			if raw, ok := strings.CutPrefix(line, "{c}"+spec.name+" "); ok {
				check(placeholder.ReplaceAllString(values.Replace(raw), "contoh"))
			}
		}
		for _, option := range infoOptions[spec.name] {
			if option.Command != spec.name {
				t.Errorf("%s option runs %q", spec.name, option.Command)
			}
			check(option.RawArgs)
		}
	}
}

func TestInfoNaturalArgsMapToServiceParameters(t *testing.T) {
	spec := map[string]rhinapiInfoSpec{}
	for _, s := range rhinapiInfoSpecs() {
		spec[s.name] = s
	}
	for _, tc := range []struct {
		name, raw string
		want      map[string]string
	}{
		{"krl", "tanah abang ke depok", map[string]string{"from": "tanah abang", "to": "depok"}},
		{"krl", "bogor", map[string]string{"station": "bogor"}},
		{"shalat", "bandung barat 1-2-2026", map[string]string{"mode": "schedule", "city": "bandung barat", "date": "2026-02-01"}},
		{"libur", "16-12-2026", map[string]string{"date": "2026-12-16"}},
		{"radio", "musik", map[string]string{"tag": "music"}},
		{"primbon", "ramalanjodoh Budi dan Sari", map[string]string{"type": "ramalanjodoh", "name": "Budi", "partner": "Sari"}},
	} {
		flags, err := rhinapiInfoParseFlags(".", strings.Fields(tc.raw), spec[tc.name], false)
		if err != nil {
			t.Errorf("%s %s: %v", tc.name, tc.raw, err)
			continue
		}
		for key, want := range tc.want {
			if flags[key] != want {
				t.Errorf("%s %s: %s = %q, want %q (%v)", tc.name, tc.raw, key, flags[key], want, flags)
			}
		}
	}
	if _, err := rhinapiInfoParseFlags(".", []string{"31-02-2026"}, spec["libur"], false); err == nil {
		t.Error("an impossible calendar date was accepted")
	}
}

// The feature list runs the same guarded command and shows the current state.
func TestGroupFeatureListRowsCoverEveryFeature(t *testing.T) {
	h := newGIHarness(t)
	sender := &pickerTestSender{}
	h.deps.InteractiveSender = sender
	h.deps.RhinAPIPicker = NewRhinAPIPicker(h.deps)
	_, err := h.call("on", "")
	if !asUsage(err) || len(sender.sent) != 1 {
		t.Fatalf("on list err=%v sends=%d", err, len(sender.sent))
	}
	params := sender.sent[0].msg.String()
	for _, label := range groupFeatureLabels {
		if !strings.Contains(params, label.title) || !strings.Contains(params, label.purpose) {
			t.Errorf("feature list lost %q", label.title)
		}
	}
	if rows := nativeListRowIDs(t, sender.sent[0].msg); len(rows) != len(groupFeatureLabels) {
		t.Fatalf("rows=%d, want %d", len(rows), len(groupFeatureLabels))
	}
}
