package panel

import (
	"bytes"
	"image"
	"image/png"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/media/pack"
)

func withStickers(t *testing.T) func(*commands.Deps) {
	return func(d *commands.Deps) {
		st, err := pack.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		webp, err := os.ReadFile("../media/sticker/testdata/fixtures-vp8.webp")
		if err != nil {
			t.Fatal(err)
		}
		if err := st.CaptureSound(t.Context(), testGroup, webp, []byte("OggS"), 500, make([]byte, 64)); err != nil {
			t.Fatal(err)
		}
		d.PackStore = st
	}
}

func TestStickerPage(t *testing.T) {
	c := newPanel(t, nil).signIn()
	attachDeps(t, c, withStickers(t))
	var page struct {
		Items  []stickerView
		Total  int
		Counts map[string]int
	}
	read := func(kind string) {
		t.Helper()
		if code, e := c.call("GET", "/api/v1/stickers?kind="+kind, "", &page, nil); code != 200 {
			t.Fatalf("stickers = %d %s", code, e)
		}
	}
	if read("sound"); page.Total != 1 || page.Items[0].Sound == "" || page.Counts["off"] != 0 {
		t.Fatalf("page = %+v", page)
	}
	hash := page.Items[0].Hash
	for path, kind := range map[string]string{"stickers/" + hash: "image/webp", "sticker-sounds/" + page.Items[0].Sound: "audio/ogg"} {
		if res := c.request("GET", "/api/v1/"+path, "", nil); res.StatusCode != 200 || res.Header.Get("Content-Type") != kind {
			t.Fatalf("%s = %d %s", path, res.StatusCode, res.Header.Get("Content-Type"))
		}
	}
	if code, e := c.call("DELETE", "/api/v1/stickers/"+hash, "", nil, confirmed("HAPUS")); code != 409 || e != "still_on" {
		t.Fatalf("delete while on = %d %s", code, e)
	}
	if code, _ := c.call("POST", "/api/v1/stickers/"+hash+"/off", "", nil, nil); code != 200 {
		t.Fatalf("off = %d", code)
	}
	if read("off"); page.Total != 1 {
		t.Fatalf("off page = %+v", page)
	}
	if code, _ := c.call("DELETE", "/api/v1/stickers/"+hash, "", nil, confirmed("HAPUS")); code != 200 {
		t.Fatalf("delete = %d", code)
	}
	if res := c.request("GET", "/api/v1/stickers/"+hash, "", nil); res.StatusCode != 404 {
		t.Fatalf("deleted sticker = %d", res.StatusCode)
	}
	if res := c.request("GET", "/api/v1/stickers/"+url.PathEscape("../pack.json"), "", nil); res.StatusCode != 404 {
		t.Fatalf("outside file = %d", res.StatusCode)
	}
}

func TestAnswersWordsAndMenu(t *testing.T) {
	c := newPanel(t, withConfig(t)).signIn()
	d := attachDeps(t, c, func(d *commands.Deps) { d.Env = &config.Env{AuthDir: t.TempDir()} })
	id := c.s.auth.seal(testGroup)
	post := func(method, path, body string, want int) {
		t.Helper()
		if code, e := c.call(method, "/api/v1"+path, body, nil, nil); code != want {
			t.Fatalf("%s %s %s = %d %s, want %d", method, path, body, code, e, want)
		}
	}
	post("POST", "/answers", `{"chat":"`+id+`","trigger":" Halo Bot ","text":"<b>hai</b>"}`, 200)
	post("POST", "/answers", `{"chat":"`+id+`","trigger":"","text":"hai"}`, 400)
	post("POST", "/answers", `{"chat":"`+testGroup+`","trigger":"a","text":"hai"}`, 400)
	if msg, ok, err := d.DB.TryCustomResponse(t.Context(), testGroup, "halo bot"); err != nil || !ok || msg.GetConversation() != "<b>hai</b>" {
		t.Fatalf("the bot does not answer: %v %v %v", msg, ok, err)
	}
	var answers struct{ Answers, Media []customView }
	if c.call("GET", "/api/v1/answers", "", &answers, nil); len(answers.Answers) != 1 || answers.Answers[0].Text != "<b>hai</b>" {
		t.Fatalf("answers = %+v", answers)
	}
	post("DELETE", "/answers/"+answers.Answers[0].ID, "", 200)
	post("DELETE", "/answers/"+id, "", 404) // a sealed chat is not a sealed answer

	post("POST", "/badwords", `{"words":["kasar","x","kasar"]}`, 200)
	if words, err := d.DB.ListBadwords(t.Context()); err != nil || !slices.Equal(words, []string{"kasar"}) {
		t.Fatalf("words = %v, %v", words, err)
	}
	post("POST", "/badwords", `{"words":["x"]}`, 400)
	post("DELETE", "/badwords", `{"words":["kasar"]}`, 200)
	for _, link := range []string{"http://127.0.0.1/a.mp3", "file:///etc/passwd", "bukan tautan"} {
		post("POST", "/notice-audio", `{"list":"welcome","url":"`+link+`"}`, 400)
	}
	post("POST", "/notice-audio", `{"list":"lain","url":"https://example.com/a.mp3"}`, 400)

	invite := "https://chat.whatsapp.com/AbCdEfGhIjKlMnOpQrStUv"
	post("POST", "/menu/group-links", `{"url":"`+invite+`"}`, 200)
	post("POST", "/menu/group-links", `{"url":"`+invite+`"}`, 400)
	post("POST", "/menu/group-links", `{"url":"https://example.com"}`, 400)
	post("POST", "/menu/contacts", `{"name":"Admin","number":"+62 800-0000-1234"}`, 200)
	post("POST", "/menu/contacts", `{"name":"Admin","number":"0800"}`, 400)
	post("PUT", "/menu/voices", `{"voices":["bella","adam"],"voice":"tidak ada"}`, 400)
	post("PUT", "/menu/voices", `{"voices":["bella","adam"],"voice":"adam"}`, 200)
	var menu struct {
		Contacts   []contactView
		GroupLinks []string
		Voices     []string
		Media      string
	}
	raw := c.request("GET", "/api/v1/menu", "", nil)
	if c.call("GET", "/api/v1/menu", "", &menu, nil); raw.StatusCode != 200 || len(menu.Contacts) != 1 || strings.Contains(menu.Contacts[0].Number, "80000") ||
		!slices.Equal(menu.GroupLinks, []string{invite}) || len(menu.Voices) != 2 || menu.Media != "" {
		t.Fatalf("menu = %+v", menu)
	}
	post("DELETE", "/menu/contacts/"+menu.Contacts[0].ID, "", 200)
	post("DELETE", "/menu/group-links", `{"url":"`+invite+`"}`, 200)

	var pic bytes.Buffer
	if err := png.Encode(&pic, image.NewRGBA(image.Rect(0, 0, 32, 32))); err != nil {
		t.Fatal(err)
	}
	upload := func(body string) int {
		form := "--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"x\"\r\n\r\n" + body + "\r\n--b--\r\n"
		code, _ := c.call("POST", "/api/v1/menu/media", form, nil, func(r *http.Request) { r.Header.Set("Content-Type", "multipart/form-data; boundary=b") })
		return code
	}
	if code := upload("bukan gambar"); code != 400 {
		t.Fatalf("text as picture = %d", code)
	}
	if code := upload(pic.String()); code != 200 {
		t.Fatalf("picture = %d", code)
	}
	if kind, _, ok := d.MenuMedia(); !ok || kind != "image" {
		t.Fatalf("menu media = %q %v", kind, ok)
	}
	post("DELETE", "/menu/media", "", 200)
	if res := c.request("GET", "/api/v1/menu/media", "", nil); res.StatusCode != 404 {
		t.Fatalf("media after reset = %d", res.StatusCode)
	}
}
