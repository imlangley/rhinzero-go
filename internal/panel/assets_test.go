package panel

import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"testing"
)

// CI sets PANEL_REQUIRE_UI after it built web/; a plain checkout has no page.
func TestBuildCarriesThePanel(t *testing.T) {
	if !HasUI() {
		if os.Getenv("PANEL_REQUIRE_UI") != "" {
			t.Fatal("the placeholder page is what got embedded; run npm run build in web/")
		}
		t.Skip("web/ is not built here")
	}
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		assets().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}
	page := get("/sistem/log").Body.String() // any address gets the page
	file := regexp.MustCompile(`/assets/[^"]+\.js`).FindString(page)
	if file == "" || get(file).Code != http.StatusOK {
		t.Fatalf("script %q does not load", file)
	}
}
