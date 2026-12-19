package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func decodeProfile(t *testing.T, raw string) rhinapiResearchProfile {
	t.Helper()
	var profile rhinapiResearchProfile
	if err := json.Unmarshal([]byte(raw), &profile); err != nil {
		t.Fatalf("decode profile: %v", err)
	}
	return profile
}

func profilePagesText(t *testing.T, target rhinapiStalkTarget, profile rhinapiResearchProfile) string {
	t.Helper()
	pages, err := rhinapiProfilePages(target, profile)
	if err != nil {
		t.Fatalf("profile pages: %v", err)
	}
	var parts []string
	for _, page := range pages {
		parts = append(parts, page.Body)
	}
	return strings.Join(parts, "\n")
}

func TestRhinAPIProfileMLBBTrimAndTailoring(t *testing.T) {
	profile := decodeProfile(t, `{
		"platform":"mlbb","username":"1334399109","name":"_M7_","avatar_url":"https://cdn.example/avatar.png","bio":"by rhinzu",
		"followers":"44444","following":"33333","level":"88888","region":"ID","server":"15492","verified":"true",
		"fields":{
			"region_display":"ID (Indonesia, Jawa Timur)",
			"account_status":"Verified",
			"rank":{"display":"Grandmaster II","name":"Grandmaster","division":"II","badge_url":"https://cdn.example/badge.png"},
			"highest_rank":{"display":"Mythical Glory (?77)","name":"Mythical Glory","stars":77},
			"collection":{"total_heroes":132,"total_skins":349,"collector":{"tier":"Kolektor Terhormat IV","level":27},"estimated_value":{"diamonds":171595,"rupiah":45472675}},
			"career":{"matches":7769,"wins":3834,"losses":3935,"win_rate":49.35,"mvp":592,"averages":{"kda":2.88,"team_fight":46.7},"multi_kill":{"savage":37},"records":{"max_kills":32}},
			"modes":[{"mode":"Classic","matches":607,"wins":285,"win_rate":47,"mvp":25},{"mode":"Ranked","matches":5085,"win_rate":51.8,"mvp":400},{"mode":"Brawl","matches":2072,"win_rate":44.1,"mvp":10},{"mode":"Magic Chess","matches":20,"win_rate":65,"mvp":1},{"mode":"Mode #17","matches":50,"win_rate":40,"mvp":0}],
			"recent_matches":[{"number":1,"mode":"Ranked","hero":"Helcurt","kda":"11/7/5","result":"WIN","win":true,"duration_display":"15m42s"}],
			"top_heroes":[{"hero":"Layla","role":"Marksman","matches":521,"win_rate":60.65,"image_url":"https://cdn.example/hero.png"}],
			"role_emblems":[{"name":"Marksman","share_pct":32.1,"matches":1827,"win_rate":54.2,"icon_url":"https://cdn.example/icon.png"}],
			"pvp_rank":4047,"rank_points":65,"last_login_display":"29/10/2026, 08.06.47",
			"account_age":{"text":"4 Tahun 13 Hari","days":13,"years":4},
			"credit_score":987654,"likes":123456,"live_popularity":654321,"watchers":777,"total_heroes_played":555,
			"face_path":"secret.jpg","skin_ids":[1,2,3],"source":"internal-label","provider":"internal-label"
		}
	}`)
	target, _ := rhinapiStalkTargetByPlatform("mlbb")
	joined := profilePagesText(t, target, profile)
	for _, want := range []string{
		"STALK MLBB - RINGKASAN", "STALK MLBB - KOLEKSI", "STALK MLBB - STATISTIK", "STALK MLBB - AKTIVITAS", "STALK MLBB - MODE",
		"_M7_", "1334399109", "ID (Indonesia, Jawa Timur)", "server: 15492", "status akun: Verified",
		"peringkat: Grandmaster II", "peringkat tertinggi: Mythical Glory", "peringkat pvp: 4047", "poin peringkat: 65",
		"umur akun: 4 Tahun 13 Hari",
		"Kolektor Terhormat IV", "Rp 45472675", "hero: 132", "skin: 349",
		"7769 match", "WR 49.35%", "mode Classic: 607 main", "mode Ranked: 5085 main", "mode Brawl: 2072 main",
		"Helcurt", "hero teratas 1: Layla", "role Marksman: 32.1%",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("profile reply missing %q:\n%s", want, joined)
		}
	}
	for _, banned := range []string{
		"secret.jpg", "skin_ids", "badge_url", "icon.png", "hero.png", "internal-label",
		"44444", "33333", "88888", "987654", "123456", "654321", "watchers", "total_heroes_played",
		"Magic Chess", "Mode #17", "by rhinzu",
	} {
		if strings.Contains(joined, banned) {
			t.Errorf("profile reply leaked %q:\n%s", banned, joined)
		}
	}
}

func TestRhinAPIProfileGitHubSocialTikTokTailoring(t *testing.T) {
	githubTarget, _ := rhinapiStalkTargetByPlatform("github")
	github := decodeProfile(t, `{
		"platform":"github","username":"golang","name":"Go","followers":"13182","following":"0",
		"fields":{
			"url":"https://github.com/golang","public_repos":62,"public_gists":0,
			"blog":"https://go.dev","website":"https://go.dev",
			"created_at":"05/01/2013 18:00:52","updated_at":"10/16/2025 16:15:40",
			"repositories":[{"name":"go","language":"Go","stars":0,"forks":19,"description":"The Go programming language","url":"https://github.com/golang/go"}],
			"stats":{"public_repos":62,"followers":13182,"following":0,"public_gists":0},
			"profile":{"bio":"dup-bio","stats":{"public_repos":62}},
			"urls":{"profile":"https://github.com/golang"},"face_id":9
		}
	}`)
	gh := profilePagesText(t, githubTarget, github)
	for _, want := range []string{
		"STALK GITHUB - RINGKASAN", "STALK GITHUB - AKTIVITAS",
		"pengikut: 13182", "mengikuti: 0", "repo publik: 62", "gist publik: 0",
		"tautan: https://go.dev", "dibuat: 05/01/2013 18:00:52",
		"repo 1:", "Go", "The Go programming language",
	} {
		if !strings.Contains(gh, want) {
			t.Errorf("github reply missing %q:\n%s", want, gh)
		}
	}
	if strings.Count(gh, "13182") != 1 || strings.Count(gh, "repo publik: 62") != 1 {
		t.Errorf("github stats duplicated:\n%s", gh)
	}
	for _, banned := range []string{"dup-bio", "urls", "api.github.com", "face_id", "followers:", "public_repos"} {
		if strings.Contains(gh, banned) {
			t.Errorf("github reply leaked %q:\n%s", banned, gh)
		}
	}

	igTarget, _ := rhinapiStalkTargetByPlatform("instagram")
	ig := decodeProfile(t, `{
		"platform":"instagram","username":"instagram","name":"Instagram","bio":"Discover what's new on Instagram",
		"avatar_url":"https://signed.example/avatar?token=secret","followers":"680000000","following":"1","verified":"true",
		"fields":{
			"analytics":{"avg_comments":0,"avg_likes":0,"engagement_rate":"0.00%"},
			"category":"mega influencer","posts":12,"profile_picture_url":"https://signed.example/avatar?token=secret",
			"statistics":{"posts":12}
		}
	}`)
	igText := profilePagesText(t, igTarget, ig)
	for _, want := range []string{
		"STALK INSTAGRAM - RINGKASAN", "STALK INSTAGRAM - STATISTIK",
		"Instagram", "instagram", "Discover what's new on Instagram", "kategori: mega influencer",
		"pengikut: 680000000", "mengikuti: 1", "postingan: 12", "verifikasi: true",
		"rata-rata suka: 0", "rata-rata komentar: 0", "tingkat interaksi: 0.00%",
	} {
		if !strings.Contains(igText, want) {
			t.Errorf("instagram reply missing %q:\n%s", want, igText)
		}
	}
	for _, banned := range []string{"signed.example", "token=secret", "profile_picture_url", "statistics"} {
		if strings.Contains(igText, banned) {
			t.Errorf("instagram reply leaked %q:\n%s", banned, igText)
		}
	}

	ttTarget, _ := rhinapiStalkTargetByPlatform("tiktok")
	tiktok := decodeProfile(t, `{
		"platform":"tiktok","username":"tiktok","name":"TikTok","bio":"Make Your Day",
		"avatar_url":"https://signed.example/avatar?token=secret","followers":"98038352","following":"2","verified":"true",
		"fields":{
			"commerce":{"category":"Others","commerce_user":true},"created":"02/28/2015 17:22:29","digg":5,
			"display_name":"TikTok","following_visibility":"public","friends":2,"handle":"tiktok","id":"123",
			"is_private":false,"likes":472963505,"open_favorite":false,"posts":1654,
			"recent_videos":[{"caption":"Video satu tentang aplikasi","url":"https://www.tiktok.com/@tiktok/video/1","views":"40K"},{"caption":"Video dua","url":"https://www.tiktok.com/@tiktok/video/2","views":"12K"},{"caption":"Video tiga","url":"https://www.tiktok.com/@tiktok/video/3","views":"5K"},{"caption":"Video empat","url":"https://www.tiktok.com/@tiktok/video/4","views":"1K"}],
			"sec_uid":"SECRETSEC","share":{"desc":"share secret desc","title":"share title"},
			"stats":{"digg":5,"followers":98051818,"following":2,"friends":2,"likes":473024786,"videos":1528},
			"tt_seller":{"a":1},"url":"https://www.tiktok.com/@tiktok",
			"user":{"signature":"raw-map-bio","avatar":"https://signed.example/x"},"user_id":"abc","videos_blocked":0
		}
	}`)
	tt := profilePagesText(t, ttTarget, tiktok)
	for _, want := range []string{
		"STALK TIKTOK - RINGKASAN", "STALK TIKTOK - MEDIA",
		"pengikut: 98038352", "mengikuti: 2", "suka: 472963505", "postingan: 1654", "teman: 2",
		"dibuat: 02/28/2015 17:22:29", "terverifikasi: ya",
		"video 1: Video satu", "video 2: Video dua", "video 3: Video tiga",
	} {
		if !strings.Contains(tt, want) {
			t.Errorf("tiktok reply missing %q:\n%s", want, tt)
		}
	}
	for _, banned := range []string{
		"Video empat", "SECRETSEC", "share secret desc", "following_visibility", "raw-map-bio",
		"signed.example", "digg", "sec_uid", "user_id", "tt_seller", "videos_blocked", "473024786",
	} {
		if strings.Contains(tt, banned) {
			t.Errorf("tiktok reply leaked %q:\n%s", banned, tt)
		}
	}
}

func TestRhinAPIProfileFlattenedLiveShapes(t *testing.T) {
	mlbbTarget, _ := rhinapiStalkTargetByPlatform("mlbb")
	mlbb := decodeProfile(t, `{
		"platform":"mlbb","username":"1334399109","name":"_M7_","verified":"true","server":"15492",
		"region":"ID (Indonesia, Jawa Timur)",
		"fields":{"region_code":"ID","account_status":"Verified"}
	}`)
	mlbbText := profilePagesText(t, mlbbTarget, mlbb)
	for _, want := range []string{"wilayah: ID (Indonesia, Jawa Timur)", "server: 15492", "status akun: Verified"} {
		if !strings.Contains(mlbbText, want) {
			t.Errorf("mlbb live shape missing %q:\n%s", want, mlbbText)
		}
	}
	for _, banned := range []string{"region_code", "ID (Indonesia, Jawa Timur) (Indonesia"} {
		if strings.Contains(mlbbText, banned) {
			t.Errorf("mlbb live shape leaked %q:\n%s", banned, mlbbText)
		}
	}

	githubTarget, _ := rhinapiStalkTargetByPlatform("github")
	github := decodeProfile(t, `{
		"platform":"github","username":"torvalds","name":"Linus Torvalds","bio":"Linux",
		"followers":"200000","following":"0",
		"fields":{
			"api_url":"https://api.github.com/users/torvalds","url":"https://github.com/torvalds",
			"public_repos":10,"public_gists":2,"blog":"https://example.com","created_at":"2010-01-01","updated_at":"2026-01-01",
			"repositories":[{"name":"linux","description":"kernel","forks":100,"language":"C","stars":200,"url":"https://github.com/torvalds/linux"}]
		}
	}`)
	gh := profilePagesText(t, githubTarget, github)
	for _, want := range []string{
		"pengikut: 200000", "mengikuti: 0", "repo publik: 10", "gist publik: 2", "tautan: https://example.com",
		"dibuat: 2010-01-01", "diperbarui: 2026-01-01",
		"repo 1: linux · C · ★ 200 · fork 100 · kernel",
	} {
		if !strings.Contains(gh, want) {
			t.Errorf("github flattened live shape missing %q:\n%s", want, gh)
		}
	}
	for _, banned := range []string{"api_url", "api.github.com", "public_repos", "public_gists"} {
		if strings.Contains(gh, banned) {
			t.Errorf("github flattened live shape leaked %q:\n%s", banned, gh)
		}
	}

	igTarget, _ := rhinapiStalkTargetByPlatform("instagram")
	ig := decodeProfile(t, `{
		"platform":"instagram","username":"natgeo","name":"National Geographic","bio":"Bio",
		"avatar_url":"https://cdn.example/avatar.jpg","followers":"1000","following":"5","verified":"true",
		"fields":{
			"analytics":{"avg_likes":10,"avg_comments":2,"engagement_rate":"0.5%"},
			"category":"mega influencer","posts":12,"profile_picture_url":"https://cdn.example/pic.jpg"
		}
	}`)
	igText := profilePagesText(t, igTarget, ig)
	for _, want := range []string{"kategori: mega influencer", "pengikut: 1000", "postingan: 12", "rata-rata suka: 10", "tingkat interaksi: 0.5%"} {
		if !strings.Contains(igText, want) {
			t.Errorf("instagram flattened live shape missing %q:\n%s", want, igText)
		}
	}
	candidates := rhinapiProfilePhotoCandidates(ig)
	if len(candidates) != 2 || candidates[0] != "https://cdn.example/avatar.jpg" || candidates[1] != "https://cdn.example/pic.jpg" {
		t.Errorf("instagram photo candidates = %v", candidates)
	}
}

func TestRhinAPIProfileBuildPagesBoundedAndJumps(t *testing.T) {
	rows := make([]string, 30)
	for i := range rows {
		rows[i] = fmt.Sprintf("baris %d: %s", i+1, strings.Repeat("x", 200))
	}
	sections := []rhinapiProfileSection{{Title: "Aktivitas", Rows: rows}}
	pages, err := rhinapiProfileBuildPages("STALK TEST", sections)
	if err != nil {
		t.Fatalf("build pages: %v", err)
	}
	if len(pages) < 2 {
		t.Fatalf("pages = %d, want multiple bounded pages", len(pages))
	}
	for i, page := range pages {
		if n := utf8.RuneCountInString(page.Body); n > rhinapiProfileMaxBody {
			t.Fatalf("page %d body = %d runes, want <= %d", i+1, n, rhinapiProfileMaxBody)
		}
		for _, choice := range page.Choices {
			if choice.Jump < 1 || choice.Jump > len(pages) || choice.Jump == i+1 {
				t.Fatalf("page %d bad jump %d of %d", i+1, choice.Jump, len(pages))
			}
		}
	}
}

type profileFakeMedia struct {
	captions []string
	images   [][]byte
	err      error
}

func (m *profileFakeMedia) SendImage(_ context.Context, _, _, caption string, img []byte) error {
	if m.err != nil {
		return m.err
	}
	m.captions = append(m.captions, caption)
	m.images = append(m.images, img)
	return nil
}
func (m *profileFakeMedia) SendSticker(context.Context, string, string, []byte) error { return nil }
func (m *profileFakeMedia) SendVideo(context.Context, string, string, string, []byte) error {
	return nil
}
func (m *profileFakeMedia) SendAudio(context.Context, string, string, []byte, bool) error {
	return nil
}

func profileMediaDeps(t *testing.T, body string, media MediaMessenger, imageErr error) (*Deps, *pickerTestSender, *pickerTestMessenger) {
	t.Helper()
	sender := &pickerTestSender{}
	base := &Deps{InteractiveSender: sender}
	picker := NewRhinAPIPicker(base)
	deps := &Deps{
		RhinAPI:           researchAPI(t, body, nil),
		RhinAPIPicker:     picker,
		InteractiveSender: sender,
		Media:             media,
		ProviderLookup: func(context.Context, string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		},
	}
	deps.ProviderHTTPClient = &http.Client{Transport: researchTransport(func(*http.Request) (*http.Response, error) {
		if imageErr != nil {
			return nil, imageErr
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"image/png"}},
			Body:       io.NopCloser(bytes.NewReader(toolPNG())),
		}, nil
	})}
	return deps, sender, &pickerTestMessenger{}
}

type profileCarouselMedia struct {
	*profileFakeMedia
	leaves int
}

func (m *profileCarouselMedia) PrepareMediaLeaf(_ context.Context, kind string, data []byte) (*waE2E.Message, error) {
	if kind != "image" || len(data) == 0 {
		return nil, errors.New("bad image leaf input")
	}
	m.leaves++
	return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{URL: proto.String(fmt.Sprintf("https://cdn/card-%d.png", m.leaves))}}, nil
}

func TestRhinAPIProfileMediaCarouselUsesExistingCarousel(t *testing.T) {
	body := `{"data":{"platform":"github","username":"imlangley","name":"Langley","bio":"bio",` +
		`"avatar_url":"https://cdn.example/avatar.png","followers":"10","following":"2",` +
		`"fields":{"public_repos":4,"public_gists":0,"banner_url":"https://cdn.example/banner.png",` +
		`"created_at":"2020-11-12T15:10:35Z","updated_at":"2026-11-25T07:04:54Z",` +
		`"rank":{"display":"Epic I","badge_url":"https://cdn.example/rank-badge.png"},` +
		`"highest_rank":{"display":"Mythical Glory","icon_url":"https://cdn.example/highest-icon.png"},` +
		`"achievements":[{"name":"Achievement: Quickdraw","image_url":"https://cdn.example/ach.png"}]}},"meta":{"provider":"unit-test"}}`
	media := &profileCarouselMedia{profileFakeMedia: &profileFakeMedia{}}
	sender := &pickerTestSender{}
	deps := &Deps{
		RhinAPIPicker:     NewRhinAPIPicker(&Deps{InteractiveSender: sender}),
		InteractiveSender: sender,
		Media:             media,
		ProviderLookup: func(context.Context, string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		},
	}
	deps.RhinAPI = researchAPI(t, body, nil)
	deps.ProviderHTTPClient = &http.Client{Transport: researchTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"image/png"}},
			Body:       io.NopCloser(bytes.NewReader(toolPNG())),
		}, nil
	})}
	cc, reply := researchContext("imlangley")
	cc.Reply = reply
	target, _ := rhinapiStalkTargetByPlatform("github")
	if err := rhinapiStalkTargetHandler(deps, target)(context.Background(), cc); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("interactive sends = %d, want only the carousel", len(sender.sent))
	}
	carousel := sender.sent[0].msg.GetInteractiveMessage().GetCarouselMessage()
	if carousel == nil {
		t.Fatalf("sent message is not a carousel")
	}
	if len(carousel.GetCards()) != 5 {
		t.Fatalf("carousel cards = %d, leaves=%d, want 5 (foto, banner, rank badge/icon, achievement)", len(carousel.GetCards()), media.leaves)
	}
	labels := make([]string, 0, len(carousel.GetCards()))
	for _, card := range carousel.GetCards() {
		if card.GetHeader().GetImageMessage() == nil {
			t.Fatalf("card missing image header: %v", card)
		}
		labels = append(labels, card.GetBody().GetText())
	}
	joined := strings.Join(labels, " | ")
	for _, want := range []string{"*RINGKASAN*", "nama: Langley", "Banner", "Lencana peringkat", "Ikon peringkat tertinggi", "Pencapaian: Quickdraw"} {
		if !strings.Contains(joined, want) {
			t.Errorf("carousel card text %q missing %q", joined, want)
		}
	}
	for _, want := range []string{"diperbarui: 2026-11-25T07:04:54Z", "dibuat: 2020-11-12T15:10:35Z"} {
		if !strings.Contains(joined, want) {
			t.Errorf("carousel summary card missing %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "STALK GITHUB - AKUN") || strings.Contains(joined, "Akun") {
		t.Errorf("near-empty Akun page still rendered: %q", joined)
	}
	if len(media.images) != 0 || len(reply.replies) != 0 {
		t.Fatalf("carousel path fell back to image/text: images=%d text=%d", len(media.images), len(reply.replies))
	}
	outer := sender.sent[0].msg.GetInteractiveMessage().GetBody().GetText()
	assertNoProviderAttribution(t, outer+" "+joined)
}

func TestRhinAPIProfileMediaFirstAndTextFallback(t *testing.T) {
	body := `{"data":{"platform":"mlbb","username":"1334399109","name":"_M7_","avatar_url":"https://cdn.example/avatar.png","region":"ID","server":"15492","fields":{` +
		`"url":"https://example.com/u/1334399109",` +
		`"region_display":"ID (Indonesia, Jawa Timur)","account_status":"Verified",` +
		`"rank":{"display":"Grandmaster II"},"highest_rank":{"display":"Mythical Glory","stars":77},` +
		`"collection":{"total_heroes":132,"total_skins":349},"career":{"matches":7769,"win_rate":49.35}}},` +
		`"meta":{"provider":"jere"}}`
	target, _ := rhinapiStalkTargetByPlatform("mlbb")

	t.Run("section cards with avatar and CTA", func(t *testing.T) {
		media := &profileCarouselMedia{profileFakeMedia: &profileFakeMedia{}}
		deps, sender, reply := profileMediaDeps(t, body, media, nil)
		cc, _ := researchContext("1334399109", "15492")
		cc.Reply = reply
		if err := rhinapiStalkTargetHandler(deps, target)(context.Background(), cc); err != nil {
			t.Fatalf("handler: %v", err)
		}
		if len(sender.sent) != 1 {
			t.Fatalf("interactive sends = %d, want one carousel", len(sender.sent))
		}
		carousel := sender.sent[0].msg.GetInteractiveMessage().GetCarouselMessage()
		if carousel == nil {
			t.Fatal("sent message is not a carousel")
		}
		cards := carousel.GetCards()
		if len(cards) != 3 {
			t.Fatalf("cards = %d, want Ringkasan/Koleksi/Statistik", len(cards))
		}
		if cards[0].GetHeader().GetImageMessage() == nil {
			t.Fatal("summary card missing profile image")
		}
		first := cards[0].GetBody().GetText()
		for _, want := range []string{"*RINGKASAN*", "_M7_", "ID (Indonesia, Jawa Timur)", "Grandmaster II"} {
			if !strings.Contains(first, want) {
				t.Errorf("summary card missing %q:\n%s", want, first)
			}
		}
		if cards[1].GetHeader().GetImageMessage() == nil || !strings.Contains(cards[1].GetBody().GetText(), "hero: 132") {
			t.Errorf("generated Koleksi header/body = %v / %q", cards[1].GetHeader(), cards[1].GetBody().GetText())
		}
		if cards[2].GetHeader().GetImageMessage() == nil || !strings.Contains(cards[2].GetBody().GetText(), "7769 match") {
			t.Errorf("generated Statistik header/body = %v / %q", cards[2].GetHeader(), cards[2].GetBody().GetText())
		}
		buttons := cards[0].GetNativeFlowMessage().GetButtons()
		if len(buttons) != 1 || buttons[0].GetName() != "cta_url" || !strings.Contains(buttons[0].GetButtonParamsJSON(), `https://example.com/u/1334399109`) {
			t.Fatalf("summary card CTA buttons = %v", buttons)
		}
		for _, card := range cards {
			if strings.Contains(card.GetBody().GetText(), "https://") {
				t.Fatalf("card body still prints raw URL: %q", card.GetBody().GetText())
			}
		}
		if len(media.images) != 0 || len(reply.replies) != 0 {
			t.Fatalf("carousel path fell back to image/text: images=%d text=%d", len(media.images), len(reply.replies))
		}
		assertNoProviderAttribution(t, first)
	})

	t.Run("image fetch failure uses generated banner", func(t *testing.T) {
		media := &profileCarouselMedia{profileFakeMedia: &profileFakeMedia{}}
		deps, sender, reply := profileMediaDeps(t, body, media, errors.New("avatar fetch down"))
		cc, _ := researchContext("1334399109", "15492")
		cc.Reply = reply
		if err := rhinapiStalkTargetHandler(deps, target)(context.Background(), cc); err != nil {
			t.Fatalf("handler: %v", err)
		}
		if len(sender.sent) != 1 {
			t.Fatalf("interactive sends = %d, want one carousel with generated headers", len(sender.sent))
		}
		cards := sender.sent[0].msg.GetInteractiveMessage().GetCarouselMessage().GetCards()
		if len(cards) != 3 || cards[0].GetHeader().GetImageMessage() == nil {
			t.Fatalf("cards=%d firstImage=%v, want 3 media-header cards", len(cards), cards[0].GetHeader().GetImageMessage())
		}
		if got := cards[0].GetHeader().GetTitle(); got != "" {
			t.Fatalf("generated summary card title header = %q, want image header", got)
		}
		bodyText := cards[0].GetBody().GetText()
		if !strings.Contains(bodyText, "ID (Indonesia, Jawa Timur)") {
			t.Fatalf("summary body = %q", bodyText)
		}
		if strings.Contains(bodyText, "*RINGKASAN*") {
			t.Fatalf("generated header body duplicates baked title: %q", bodyText)
		}
		if media.leaves != 3 {
			t.Fatalf("generated leaves = %d, want 3 section banners", media.leaves)
		}
	})

	t.Run("no interactive sender falls back to one complete text", func(t *testing.T) {
		media := &profileCarouselMedia{profileFakeMedia: &profileFakeMedia{}}
		deps, sender, reply := profileMediaDeps(t, body, media, nil)
		deps.InteractiveSender = nil
		cc, _ := researchContext("1334399109", "15492")
		cc.Reply = reply
		if err := rhinapiStalkTargetHandler(deps, target)(context.Background(), cc); err != nil {
			t.Fatalf("handler: %v", err)
		}
		if len(sender.sent) != 0 {
			t.Fatalf("picker/interactive sends = %d, want 0", len(sender.sent))
		}
		if len(reply.replies) != 1 {
			t.Fatalf("text replies = %d, want one complete message", len(reply.replies))
		}
		joined := reply.replies[0]
		for _, want := range []string{"STALK MLBB - RINGKASAN", "STALK MLBB - KOLEKSI", "STALK MLBB - STATISTIK", "tautan: https://example.com/u/1334399109", "Grandmaster II"} {
			if !strings.Contains(joined, want) {
				t.Errorf("fallback missing %q:\n%s", want, joined)
			}
		}
	})

	t.Run("send failure never replays", func(t *testing.T) {
		sendErr := errors.New("send ambiguous")
		media := &profileCarouselMedia{profileFakeMedia: &profileFakeMedia{}}
		deps, sender, reply := profileMediaDeps(t, body, media, nil)
		sender.err = sendErr
		cc, _ := researchContext("1334399109", "15492")
		cc.Reply = reply
		err := rhinapiStalkTargetHandler(deps, target)(context.Background(), cc)
		if !errors.Is(err, sendErr) {
			t.Fatalf("handler err = %v, want wrapped send error", err)
		}
		if len(sender.sent) != 1 || len(reply.replies) != 0 {
			t.Fatalf("ambiguous send replayed: interactive=%d text=%d", len(sender.sent), len(reply.replies))
		}
		if !cc.NoRetry() {
			t.Fatal("ambiguous send did not mark no-retry")
		}
	})
}

func TestRhinAPIProfileCardsAllPlatformsCTAAndNoRawURLs(t *testing.T) {
	for _, target := range rhinapiStalkTargets {
		t.Run(target.platform, func(t *testing.T) {
			link := "https://example.com/profile/" + target.platform
			profile := rhinapiResearchProfile{
				Platform: target.platform,
				Username: "user",
				Name:     "User",
				Fields: map[string]any{
					"url": link,
				},
			}
			cards, sections := rhinapiProfileBuildCards(target, profile)
			if len(sections) == 0 || len(cards) == 0 {
				t.Fatalf("platform produced no cards")
			}
			joined := ""
			for _, card := range cards {
				joined += card.Title + "\n" + card.Body + "\n"
				if strings.Contains(card.Body, "http://") || strings.Contains(card.Body, "https://") {
					t.Errorf("card body leaks raw URL: %q", card.Body)
				}
			}
			if cards[0].CTAURL != link || cards[0].CTALabel != "Buka profil" {
				t.Errorf("summary CTA = %q/%q, want profile link", cards[0].CTAURL, cards[0].CTALabel)
			}
			for _, want := range []string{"RINGKASAN", "User", "user"} {
				if !strings.Contains(joined, want) {
					t.Errorf("cards missing %q:\n%s", want, joined)
				}
			}
		})
	}
}

func TestRhinAPIProfileSourceLinksBecomeCTAs(t *testing.T) {
	igTarget, _ := rhinapiStalkTargetByPlatform("instagram")
	ig := decodeProfile(t, `{
		"platform":"instagram","username":"natgeo","name":"National Geographic",
		"fields":{
			"url":"https://www.instagram.com/natgeo/",
			"external_url":"https://www.nationalgeographic.com/",
			"is_business":true
		}
	}`)
	igCards, _ := rhinapiProfileBuildCards(igTarget, ig)
	if len(igCards) < 2 {
		t.Fatalf("instagram cards = %d, want summary + akun", len(igCards))
	}
	if igCards[0].CTAURL != "https://www.instagram.com/natgeo/" || igCards[0].CTALabel != "Buka profil" {
		t.Errorf("instagram summary CTA = %q/%q", igCards[0].CTAURL, igCards[0].CTALabel)
	}
	if igCards[1].Title != "AKUN" || igCards[1].CTAURL != "https://www.nationalgeographic.com/" || igCards[1].CTALabel != "Buka tautan" {
		t.Errorf("instagram account CTA = %#v", igCards[1])
	}
	for _, card := range igCards {
		if strings.Contains(card.Body, "natgeo.com") || strings.Contains(card.Body, "instagram.com") {
			t.Errorf("instagram body leaked URL: %q", card.Body)
		}
	}

	ghTarget, _ := rhinapiStalkTargetByPlatform("github")
	gh := decodeProfile(t, `{
		"platform":"github","username":"golang","name":"Go",
		"fields":{
			"url":"https://github.com/golang",
			"blog":"https://go.dev",
			"repositories":[{"name":"go","description":"The Go programming language","url":"https://github.com/golang/go"}]
		}
	}`)
	ghCards, _ := rhinapiProfileBuildCards(ghTarget, gh)
	if ghCards[0].CTAURL != "https://go.dev" || ghCards[0].CTALabel != "Buka situs" {
		t.Errorf("github summary CTA = %q/%q", ghCards[0].CTAURL, ghCards[0].CTALabel)
	}
	for _, card := range ghCards {
		if strings.Contains(card.Body, "go.dev") || strings.Contains(card.Body, "github.com") {
			t.Errorf("github card body leaked URL: %q", card.Body)
		}
	}

	pinTarget, _ := rhinapiStalkTargetByPlatform("pinterest")
	pin := decodeProfile(t, `{
		"platform":"pinterest","username":"user","name":"User",
		"fields":{"url":"https://www.pinterest.com/user/","external_url":"https://example.com/site","boards":2}
	}`)
	pinCards, _ := rhinapiProfileBuildCards(pinTarget, pin)
	if pinCards[0].CTAURL != "https://example.com/site" || pinCards[0].CTALabel != "Buka situs" {
		t.Errorf("pinterest summary CTA = %q/%q", pinCards[0].CTAURL, pinCards[0].CTALabel)
	}

	ttTarget, _ := rhinapiStalkTargetByPlatform("tiktok")
	tt := decodeProfile(t, `{
		"platform":"tiktok","username":"tiktok","name":"TikTok",
		"fields":{
			"url":"https://www.tiktok.com/@tiktok",
			"recent_videos":[{"caption":"Video satu","url":"https://www.tiktok.com/@tiktok/video/1","views":"40K"}]
		}
	}`)
	ttCards, _ := rhinapiProfileBuildCards(ttTarget, tt)
	if ttCards[0].CTAURL != "https://www.tiktok.com/@tiktok" || ttCards[0].CTALabel != "Buka profil" {
		t.Errorf("tiktok summary CTA = %q/%q", ttCards[0].CTAURL, ttCards[0].CTALabel)
	}
	if len(ttCards) < 2 || ttCards[1].Title != "MEDIA" || ttCards[1].CTAURL != "https://www.tiktok.com/@tiktok/video/1" || ttCards[1].CTALabel != "Buka video" {
		t.Errorf("tiktok media CTA = %#v", ttCards)
	}
}

func TestRhinAPIProfileCardChunksBoundedWithoutTruncation(t *testing.T) {
	rows := make([]string, 12)
	for i := range rows {
		rows[i] = fmt.Sprintf("baris %d: %s", i+1, strings.Repeat("x", 180))
	}
	chunks := rhinapiProfileCardChunks(rows)
	if len(chunks) < 2 {
		t.Fatalf("chunks = %d, want multiple bounded cards", len(chunks))
	}
	joined := strings.Join(chunks, "\n")
	for i, chunk := range chunks {
		if n := utf8.RuneCountInString(chunk); n > rhinapiCardMaxBody {
			t.Fatalf("chunk %d = %d runes, want <= %d", i+1, n, rhinapiCardMaxBody)
		}
	}
	for i := range rows {
		if !strings.Contains(joined, fmt.Sprintf("baris %d:", i+1)) {
			t.Errorf("chunking dropped row %d", i+1)
		}
	}
}
