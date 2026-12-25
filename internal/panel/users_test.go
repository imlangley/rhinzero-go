package panel

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
)

const (
	ownerJID = "6281200000009@s.whatsapp.net"
	lidJID   = "99887766554433@lid"
)

func attachDeps(t *testing.T, c *client, change func(*commands.Deps)) *commands.Deps {
	t.Helper()
	reg := dispatch.NewRegistry()
	deps := &commands.Deps{DB: c.s.opts.DB, Config: c.s.opts.Config, OwnerCheck: func(jid, _ string) bool { return jid == ownerJID }}
	if change != nil {
		change(deps)
	}
	deps.Router = reg.Freeze()
	c.s.Attach(Runtime{Deps: deps})
	return deps
}

func seedUsers(t *testing.T, c *client) {
	t.Helper()
	db := c.s.opts.DB
	for jid, name := range map[string]string{testJID: "Budi 100%", ownerJID: "Sang Owner", lidJID: ""} {
		if _, err := db.GetOrCreateProfile(t.Context(), jid, name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.AddTopupCredit(t.Context(), testJID, 100, "seed"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertUserFacts(t.Context(), testJID, testJID, []store.UserFact{{Key: "hobi", Value: "<b>mancing</b>"}}); err != nil {
		t.Fatal(err)
	}
	if err := db.AppendAIMessage(t.Context(), testJID, testJID, "user", "isi rahasia", 3); err != nil {
		t.Fatal(err)
	}
}

func TestUserListFindsAndMasks(t *testing.T) {
	c := newPanel(t, nil).signIn()
	attachDeps(t, c, nil)
	seedUsers(t, c)
	type page struct {
		List  []userView
		Total int64
	}
	for query, want := range map[string]int64{"": 3, "?q=budi": 1, "?q=100%25": 1, "?q=%25": 1, "?q=081200000001": 1, "?q=0000": 2, "?q=nobody": 0,
		"?plan=pro": 0, "?show=banned": 0, "?show=idle": 3, "?sort=credits": 3, "?sort=x;DROP": 3} {
		var p page
		if code, _ := c.call("GET", "/api/v1/users"+query, "", &p, nil); code != 200 || p.Total != want || int64(len(p.List)) != want {
			t.Fatalf("%q = %d, total %d, want %d", query, code, p.Total, want)
		}
	}
	res := c.request("GET", "/api/v1/users", "", nil)
	raw, _ := io.ReadAll(res.Body)
	if strings.Contains(string(raw), "6281200000001") || !strings.Contains(string(raw), "62•••••0001") || !strings.Contains(string(raw), "LID 99887766554433") {
		t.Fatalf("list = %s", raw)
	}
}

func TestUserChangesMatchOwnerCommands(t *testing.T) {
	c := newPanel(t, nil).signIn()
	attachDeps(t, c, nil)
	seedUsers(t, c)
	db, id := c.s.opts.DB, c.s.auth.seal(testJID)
	owner := c.s.auth.seal(ownerJID)
	word := func(r *http.Request) { r.Header.Set(confirmHeader, "HAPUS") }
	tests := []struct {
		method, path, body string
		edit               func(*http.Request)
		want               int
	}{
		{"PATCH", "/users/" + id, `{"plan":"pro"}`, nil, 200},
		{"PATCH", "/users/" + id, `{"plan":"owner"}`, nil, 400},
		{"PATCH", "/users/" + id, `{"plan":"gold"}`, nil, 400},
		{"PATCH", "/users/" + id, `{"plan":"pro","affinity":"homie"}`, nil, 400},
		{"PATCH", "/users/" + id, `{"credits":5}`, nil, 400},
		{"PATCH", "/users/" + id, `{"affinity":"homie"}`, nil, 200},
		{"PATCH", "/users/" + id, `{"affinity":"soulbound"}`, nil, 400},
		{"PATCH", "/users/" + id, `{"affinity":""}`, nil, 200},
		{"POST", "/users/" + id + "/credits", `{"amount":50,"reason":"hadiah"}`, nil, 200},
		{"POST", "/users/" + id + "/credits", `{"amount":-30,"reason":"salah isi"}`, nil, 200},
		{"POST", "/users/" + id + "/credits", `{"amount":-500,"reason":"salah isi"}`, nil, 400},
		{"POST", "/users/" + id + "/credits", `{"amount":10,"reason":"  "}`, nil, 400},
		{"POST", "/users/" + id + "/credits", `{"amount":1000000001,"reason":"x"}`, nil, 400},
		{"POST", "/users/" + id + "/reset-window", ``, nil, 200},
		{"POST", "/users/" + id + "/reset-rate", ``, nil, 200},
		{"POST", "/users/" + id + "/ban", `{"hours":24}`, nil, 200},
		{"POST", "/users/" + id + "/ban", `{"hours":0}`, nil, 400},
		{"POST", "/users/" + owner + "/ban", `{"hours":1}`, nil, 400},
		{"DELETE", "/users/" + id + "/facts", ``, nil, 400},
		{"DELETE", "/users/" + id + "/facts", ``, word, 200},
		{"PATCH", "/users/" + c.s.auth.seal("1@g.us"), `{"plan":"pro"}`, nil, 404},
		{"PATCH", "/users/6281200000001", `{"plan":"pro"}`, nil, 404},
	}
	for _, tt := range tests {
		if got, code := c.call(tt.method, "/api/v1"+tt.path, tt.body, nil, tt.edit); got != tt.want {
			t.Fatalf("%s %s %s = %d %q, want %d", tt.method, tt.path, tt.body, got, code, tt.want)
		}
	}
	p, err := db.GetProfile(t.Context(), testJID)
	if err != nil || p.Plan != "pro" || p.Credits != 120 || p.AffinityOverride.Valid || p.BanDeadline(time.Now()) == 0 {
		t.Fatalf("profile = %+v, %v", p, err)
	}
	if facts, _ := db.ListFactsOf(t.Context(), testJID); len(facts) != 0 {
		t.Fatalf("facts = %+v", facts)
	}
	list, err := db.ListAudit(t.Context(), store.AuditQuery{Origin: store.OriginPanel, Target: testJID, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	ok, failed := 0, 0
	for _, e := range list {
		if e.Result == store.AuditOK {
			ok++
		} else {
			failed++
		}
	}
	// One line per successful change, and refused ones are visible too.
	if ok != 9 || failed != 9 {
		t.Fatalf("audit ok = %d, failed = %d", ok, failed)
	}
}

func TestPrivateContentIsLoggedBeforeItIsShown(t *testing.T) {
	c := newPanel(t, nil).signIn()
	attachDeps(t, c, nil)
	seedUsers(t, c)
	id := c.s.auth.seal(testJID)
	for path, want := range map[string]struct{ text, action string }{
		"/users/" + id + "/facts":     {"mancing", "view.memory"},
		"/users/" + id + "/reminders": {"[]", "view.reminders"},
		"/users/" + id + "/number":    {"6281200000001", "view.number"},
		"/chats/" + id + "/messages":  {"isi rahasia", "view.ai_chat"},
	} {
		res := c.request("GET", "/api/v1"+path, "", nil)
		raw, _ := io.ReadAll(res.Body)
		if res.StatusCode != 200 || !strings.Contains(string(raw), want.text) || res.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s = %d %s", path, res.StatusCode, raw)
		}
		if strings.Contains(string(raw), "<b>") {
			t.Fatalf("%s sends raw markup: %s", path, raw)
		}
		list, _ := c.s.opts.DB.ListAudit(t.Context(), store.AuditQuery{Action: want.action})
		if len(list) != 1 || list[0].Target != testJID || strings.Contains(list[0].After, want.text) {
			t.Fatalf("%s audit = %+v", want.action, list)
		}
	}
	// The user page itself holds counts only.
	res := c.request("GET", "/api/v1/users/"+id, "", nil)
	if raw, _ := io.ReadAll(res.Body); strings.Contains(string(raw), "mancing") || !strings.Contains(string(raw), `"facts":1`) {
		t.Fatalf("detail = %s", raw)
	}
}

func TestTransactionExportIsSafeInASpreadsheet(t *testing.T) {
	c := newPanel(t, nil).signIn()
	db := c.s.opts.DB
	if _, err := db.GetOrCreateProfile(t.Context(), testJID, `=HYPERLINK("x")`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddTopupCredit(t.Context(), testJID, 7, "seed"); err != nil {
		t.Fatal(err)
	}
	res := c.request("GET", "/api/v1/transactions.csv?days=7", "", nil)
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 || !strings.Contains(string(raw), `'=HYPERLINK`) || strings.Contains(string(raw), "6281200000001") {
		t.Fatalf("csv = %d %s", res.StatusCode, raw)
	}
	var list []transactionView
	if c.call("GET", "/api/v1/transactions?user="+c.s.auth.seal(testJID), "", &list, nil); len(list) != 1 || list[0].Command != "addcredit" {
		t.Fatalf("transactions = %+v", list)
	}
}
