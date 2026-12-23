package commands

import (
	"bytes"
	"fmt"
	"image/jpeg"
	"strings"
	"testing"
)

func TestUIPercentNeverRescalesProviderPercentages(t *testing.T) {
	for raw, want := range map[string]string{
		"0.5": "0,5%", "0.29%": "0,3%", "49.35": "49,4%", "47": "47%", "0": "0%", "1": "1%", "793.66%": "793,7%", "": "",
	} {
		if got := uiPercent(raw); got != want {
			t.Errorf("uiPercent(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestResultCardChunksBalancesTrailingLines(t *testing.T) {
	for _, tc := range []struct{ lines, max, chunks, shortest int }{
		{8, 8, 1, 8}, {9, 8, 2, 4}, {6, 5, 2, 3}, {17, 8, 3, 5},
	} {
		rows := make([]string, tc.lines)
		for i := range rows {
			rows[i] = fmt.Sprintf("Label %d: nilai", i+1)
		}
		chunks := resultCardChunksMax(strings.Join(rows, "\n"), tc.max)
		if len(chunks) != tc.chunks {
			t.Fatalf("%d lines = %d chunks, want %d", tc.lines, len(chunks), tc.chunks)
		}
		total := 0
		for _, chunk := range chunks {
			n := strings.Count(chunk, "\n") + 1
			total += n
			if n < tc.shortest || n > tc.max {
				t.Errorf("%d lines: chunk has %d lines, want %d..%d", tc.lines, n, tc.shortest, tc.max)
			}
		}
		if total != tc.lines {
			t.Errorf("chunks kept %d of %d lines", total, tc.lines)
		}
	}
}

func TestMLBBCardsAreReadableAndComplete(t *testing.T) {
	target, _ := rhinapiStalkTargetByPlatform("mlbb")
	heroes := make([]string, 0, 9)
	for i := 1; i <= 9; i++ {
		heroes = append(heroes, fmt.Sprintf(`{"hero":"Hero%d","role":"Tank","matches":%d,"win_rate":0.5}`, i, 1000*i))
	}
	profile := decodeProfile(t, `{"platform":"mlbb","username":"1334399109","name":"_M7_","server":"15492","verified":"true","fields":{
		"region_display":"ID (Indonesia, Jawa Timur)","account_status":"Verified","rank":{"display":"Grandmaster II"},
		"highest_rank":{"display":"Mythical Glory (★77)","name":"Mythical Glory","stars":77},"pvp_rank":4047,"rank_points":65,
		"last_login_display":"29/10/2026, 08.06.47","account_age":{"text":"4 Tahun 13 Hari"},
		"collection":{"total_heroes":132,"total_skins":349,"estimated_value":{"diamonds":171595,"rupiah":45472675}},
		"career":{"matches":7769,"wins":3834,"losses":3935,"win_rate":49.35,"mvp":592,"averages":{"kda":2.88,"team_fight":46.7},"multi_kill":{"savage":37},"records":{"max_kills":32}},
		"modes":[{"mode":"Classic","matches":607,"win_rate":47,"mvp":25}],
		"recent_matches":[{"mode":"Ranked","hero":"Helcurt","kda":"11/7/5","result":"WIN","duration_display":"15m42s"}],
		"top_heroes":[`+strings.Join(heroes, ",")+`]}}`)
	cards, _ := rhinapiProfileBuildCards(target, profile)
	if len(cards) < 2 || len(cards) > rhinapiCardMaxCards {
		t.Fatalf("cards = %d, want a carousel", len(cards))
	}
	var all strings.Builder
	for _, card := range cards {
		if strings.TrimSpace(card.Body) == "" || strings.Contains(card.Title, "/") {
			t.Errorf("card %q is empty or has a page counter title", card.Title)
		}
		for line := range strings.SplitSeq(card.Body, "\n") {
			if !strings.HasPrefix(line, "- *") {
				t.Errorf("card %q line is not a native fact: %q", card.Title, line)
			}
		}
		all.WriteString("*" + card.Title + "*\n" + card.Body + "\n")
	}
	joined := all.String()
	for _, want := range []string{
		"*ID akun*: 1334399109", "*Peringkat tertinggi*: Mythical Glory (77 bintang)", "*Peringkat PvP*: 4.047",
		"*Terakhir login*: 29 Oktober 2026 · 08.06 WIB", "*Umur akun*: 4 tahun 13 hari",
		"*Nilai koleksi*: Rp45.472.675 (171.595 diamond)", "*Menang*: 3.834", "*Rasio kemenangan*: 49,4%",
		"*Classic*: 607 pertandingan · rasio menang 47% · 25 MVP",
		"*Helcurt*: Menang · Ranked · KDA 11/7/5 · 15 menit 42 detik",
		"*Hero1*: Tank · 1.000 pertandingan · rasio menang 0,5%", "*Hero5*",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q:\n%s", want, joined)
		}
	}
	for _, banned := range []string{"WIN", "?77", "★", "*Verifikasi*", "Hero6", "50%"} {
		if strings.Contains(joined, banned) {
			t.Errorf("unexpected %q:\n%s", banned, joined)
		}
	}
}

func TestProfileCardsAvoidLonelyFieldsAndDuplicateMediaTitles(t *testing.T) {
	ig, _ := rhinapiStalkTargetByPlatform("instagram")
	cards, _ := rhinapiProfileBuildCards(ig, decodeProfile(t, `{"platform":"instagram","username":"a","name":"A","followers":"10","following":"0","fields":{"is_business":true,"posts":3}}`))
	if len(cards) != 1 || !strings.Contains(cards[0].Body, "*Akun bisnis*: Ya") || strings.Contains(cards[0].Body, "Mengikuti") {
		t.Fatalf("lonely account field or unknown zero kept: %+v", cards)
	}

	gh, _ := rhinapiStalkTargetByPlatform("github")
	badges := make([]string, 14)
	for i := range badges {
		badges[i] = fmt.Sprintf(`{"name":"achievement: Badge%d","image_url":"https://cdn.example/%d.png"}`, i, i)
	}
	cards, _ = rhinapiProfileBuildCards(gh, decodeProfile(t, `{"platform":"github","username":"a","name":"A","fields":{"achievements":[{"name":"Achievement:","image_url":"https://cdn.example/x.png"},`+strings.Join(badges, ",")+`]}}`))
	if len(cards) != rhinapiCardMaxCards {
		t.Fatalf("extra media broke the carousel bound: %d cards", len(cards))
	}
	for _, card := range cards {
		if card.mediaOnly && (card.Body != "" || card.Title == "Pencapaian:" || strings.Contains(card.Title, "achievement:")) {
			t.Errorf("bad media card title/body: %q / %q", card.Title, card.Body)
		}
	}
}

func TestTikTokVideoCardsAreNumberedWithoutGaps(t *testing.T) {
	target, _ := rhinapiStalkTargetByPlatform("tiktok")
	cards, _ := rhinapiProfileBuildCards(target, decodeProfile(t, `{"platform":"tiktok","username":"a","name":"A","fields":{"recent_videos":[{},{"caption":"x","views":"1K"},{},{"caption":"y"}]}}`))
	if len(cards) != 3 || cards[1].Title != "Video 1" || cards[2].Title != "Video 2" {
		t.Fatalf("video titles have gaps: %+v", cards)
	}
}

func TestCardPanelHighlightsAndUnsupportedGlyphs(t *testing.T) {
	body := "- *ID akun*: 1334399109\n- *Hero*: 132\n- *Kolektor*: Kolektor Terhormat IV\n- *Skin*: 349\n- *Rasio kemenangan*: 49,4%\n- *MVP*: 592"
	got := rhinapiCardHighlights(body)
	if len(got) != 3 || got[0] != [2]string{"Hero", "132"} || got[1] != [2]string{"Skin", "349"} || got[2] != [2]string{"Rasio kemenangan", "49,4%"} {
		t.Fatalf("highlights = %v", got)
	}
	if _, drawn, err := rhinapiCardPanelJPEG("Berita", "日本 🔥", nil, ""); err != nil || drawn {
		t.Fatalf("undrawable title drawn=%v err=%v, want title kept for the body", drawn, err)
	}
	long := strings.Repeat("- *Fakta*: penting sekali\n", 60)
	data, drawn, err := rhinapiCardPanelJPEG("Profil", "Ringkasan", nil, long)
	if err != nil || !drawn {
		t.Fatalf("long facts must never refuse the panel: drawn=%v err=%v", drawn, err)
	}
	if _, err := jpeg.Decode(bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
}
