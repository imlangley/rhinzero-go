package commands

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRhinAPIProfileFieldsRenderLiveShapes(t *testing.T) {
	mlbbBody := `{"data":{"platform":"mlbb","username":"34032190","name":"Player Satu","region":"ID","server":"2048","fields":{` +
		`"rank":{"display":"Grandmaster II","name":"Grandmaster","division":"II","badge_url":"https://cdn.example/badge.png"},` +
		`"highest_rank":{"display":"Mythical Glory (\u260577)","name":"Mythical Glory","stars":77},` +
		`"collection":{"total_heroes":132,"total_skins":349,"collector":{"tier":"Kolektor Terhormat IV","level":27},"estimated_value":{"diamonds":171595,"rupiah":45472675}},` +
		`"career":{"matches":7769,"wins":3834,"losses":3935,"win_rate":49.35,"mvp":592,"averages":{"kda":2.88,"team_fight":46.7},"multi_kill":{"savage":37},"records":{"max_kills":32}},` +
		`"modes":[{"mode":"Classic","matches":607,"wins":285,"win_rate":47,"mvp":25}],` +
		`"recent_matches":[{"number":1,"mode":"Ranked","hero":"Helcurt","kda":"11/7/5","result":"WIN","win":true,"duration_display":"15m42s"}],` +
		`"top_heroes":[{"hero":"Layla","role":"Marksman","matches":521,"win_rate":60.65,"image_url":"https://cdn.example/hero.png"}],` +
		`"role_emblems":[{"name":"Marksman","share_pct":32.1,"matches":1827,"win_rate":54.2,"icon_url":"https://cdn.example/icon.png"}],` +
		`"account_age":{"text":"4 Tahun 13 Hari","days":13},` +
		`"face_path":"dist/face/secret.jpg","skin_ids":[1,2,3],"mcl":{"season":["1","2"]},` +
		`"source":"internal-label","provider":"internal-label"}},"meta":{"provider":"jere","request_id":"req-secret"}}`
	target, _ := rhinapiStalkTargetByPlatform("mlbb")
	deps := researchDeps(researchAPI(t, mlbbBody, nil), NewRhinAPIPicker(nil))
	cc, reply := researchContext("34032190", "2048")
	if err := rhinapiStalkTargetHandler(deps, target)(context.Background(), cc); err != nil {
		t.Fatalf("cekmlbb: %v", err)
	}
	joined := strings.Join(reply.replies, "\n")
	for _, want := range []string{
		"Grandmaster II", "Mythical Glory", "Kolektor Terhormat IV", "Rp 45472675",
		"7769 match", "WR 49.35%", "mode Classic: 607 main", "Helcurt",
		"hero teratas 1: Layla", "role Marksman: 32.1%", "umur akun: 4 Tahun 13 Hari",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("profile fields reply missing %q:\n%s", want, joined)
		}
	}
	for _, banned := range []string{"secret.jpg", "skin_ids", "badge_url", "icon.png", "hero.png", "internal-label", "jere", "req-secret"} {
		if strings.Contains(joined, banned) {
			t.Errorf("profile fields reply leaked %q:\n%s", banned, joined)
		}
	}
	assertNoProviderAttribution(t, joined)

	githubBody := `{"data":{"platform":"github","username":"golang","name":"Go","followers":13182,"following":0,"fields":{` +
		`"url":"https://github.com/golang","public_repos":62,"blog":"https://go.dev",` +
		`"repositories":[{"name":"go","language":"Go","stars":0,"forks":19,"description":"The Go programming language","url":"https://github.com/golang/go"}],` +
		`"stats":{"public_repos":62},"profile":{"bio":"dup"},"face_id":9}},"meta":{"provider":"vamx"}}`
	ghTarget, _ := rhinapiStalkTargetByPlatform("github")
	ghDeps := researchDeps(researchAPI(t, githubBody, nil), NewRhinAPIPicker(nil))
	ghCC, ghReply := researchContext("golang")
	if err := rhinapiStalkTargetHandler(ghDeps, ghTarget)(context.Background(), ghCC); err != nil {
		t.Fatalf("cekgithub: %v", err)
	}
	ghJoined := strings.Join(ghReply.replies, "\n")
	for _, want := range []string{"repo publik: 62", "repositori 1:", "bahasa: Go", "The Go programming language"} {
		if !strings.Contains(ghJoined, want) {
			t.Errorf("github reply missing %q:\n%s", want, ghJoined)
		}
	}
	if strings.Contains(ghJoined, "dup") || strings.Contains(ghJoined, "face_id") {
		t.Errorf("github reply leaked skipped field:\n%s", ghJoined)
	}
	assertNoProviderAttribution(t, ghJoined)
}

func TestRhinAPIProfileFieldsPaginateWithinBodyBound(t *testing.T) {
	fields := make(map[string]any, 40)
	for i := 0; i < 40; i++ {
		fields[fmt.Sprintf("custom_%d", i)] = strings.Repeat("x", 260)
	}
	profile := rhinapiResearchProfile{Platform: "mlbb", Username: "123", Fields: fields}
	target, _ := rhinapiStalkTargetByPlatform("mlbb")
	pages, err := rhinapiResearchProfilePages(target, profile, "")
	if err != nil {
		t.Fatalf("profile pages: %v", err)
	}
	if len(pages) < 2 {
		t.Fatalf("pages = %d, want multiple bounded pages", len(pages))
	}
	for i, page := range pages {
		if n := utf8.RuneCountInString(page.Body); n > rhinapiResearchMaxBodyRunes {
			t.Fatalf("page %d body = %d runes, want <= %d", i+1, n, rhinapiResearchMaxBodyRunes)
		}
	}
}
