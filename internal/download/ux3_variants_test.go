package download

import "testing"

func TestGalleryKeepsDistinctMediaAndDropsRepeatedURLs(t *testing.T) {
	items := []apiRawItem{{url: "a360", quality: "360p"}, {url: "b720", quality: "720p"}, {url: "c"}, {url: "c"}, {url: "d"}}
	got := selectAPIRawItems(items, ModeUnknown, "", false)
	if len(got) != 4 || got[0].url != "a360" || got[1].url != "b720" || got[2].url != "c" || got[3].url != "d" {
		t.Fatalf("gallery: %+v", got)
	}
}

// One TikTok or Facebook video arrives as several qualities plus its sound.
// The user must get one video, never an album of the same clip.
func TestSingleVideoPostPicksOneBestVideo(t *testing.T) {
	video := func(url, quality string) apiRawItem {
		return apiRawItem{mode: ModeVideo, url: url, quality: quality}
	}
	image, audio := apiRawItem{mode: ModeImage, url: "photo"}, apiRawItem{mode: ModeAudio, url: "sound"}
	tests := []struct {
		name     string
		platform Platform
		items    []apiRawItem
		want     []string
	}{
		{"tiktok qualities", PlatformTikTok, []apiRawItem{video("wm", "watermark"), video("plain", ""), video("hd", "hd"), audio}, []string{"hd"}},
		{"watermark loses", PlatformTikTok, []apiRawItem{video("wm", "watermark"), video("plain", "")}, []string{"plain"}},
		{"facebook qualities", PlatformFacebook, []apiRawItem{video("sd", "sd"), video("hd", "hd")}, []string{"hd"}},
		{"photo post stays whole", PlatformTikTok, []apiRawItem{image, audio}, []string{"photo", "sound"}},
		{"instagram album stays whole", PlatformInstagram, []apiRawItem{video("one", "720p"), video("two", "480p")}, []string{"one", "two"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := selectAPIPostItems(tt.platform, tt.items, ModeUnknown, "", false)
			if len(got) != len(tt.want) {
				t.Fatalf("items = %+v, want %v", got, tt.want)
			}
			for i, url := range tt.want {
				if got[i].url != url {
					t.Errorf("item %d = %q, want %q", i, got[i].url, url)
				}
			}
		})
	}
}
