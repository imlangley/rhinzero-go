package download

import "testing"

// Real download.social payloads report duration as clock strings ("3:33",
// "00:58"); the canonical metadata value is seconds.
func TestAPIClockDurationParsing(t *testing.T) {
	for raw, want := range map[string]float64{
		"3:33":    213,
		"00:58":   58,
		"1:02:03": 3723,
	} {
		if got := apiNumber(raw); got != want {
			t.Errorf("apiNumber(%q) = %v, want %v", raw, got, want)
		}
	}
	data := apiDownloadData{
		Title:    "Synthetic",
		Duration: "3:33",
		Medias:   []apiDownloadMedia{{Type: "audio", Format: "m4a", URL: "https://93.184.216.34/a.m4a"}},
	}
	_, meta, _, err := parseAPIDownload(data, PlatformYouTube, "termai")
	if err != nil {
		t.Fatalf("parseAPIDownload: %v", err)
	}
	if meta.Duration != 213 {
		t.Fatalf("duration = %v, want 213", meta.Duration)
	}
}
