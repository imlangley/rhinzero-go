package commands

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func listUserLineContaining(out, needle string) (string, bool) {
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, needle) {
			return line, true
		}
	}
	return "", false
}

type listUserLocalNameStub struct {
	MediaMessenger
	names map[string]string
}

func (s listUserLocalNameStub) LocalDisplayName(_ context.Context, jid string) string {
	return s.names[jid]
}

// TestListUserUnresolvedDistinctLIDsTraceable proves multiple unresolved LIDs
// stay distinguishable and copyable instead of collapsing to "anggota (LID)".
func TestListUserUnresolvedDistinctLIDsTraceable(t *testing.T) {
	h := newOwnerHarness(t)
	ctx := context.Background()
	lids := []string{"150000000000001@lid", "150000000000002@lid"}
	for _, lid := range lids {
		if _, err := h.db.GetOrCreateProfile(ctx, lid, ""); err != nil {
			t.Fatal(err)
		}
	}
	out := h.reply(ownerEnv("listuser"))
	if strings.Contains(out, "anggota (LID)") {
		t.Fatalf("unresolved LID still hidden behind neutral label: %q", out)
	}
	for _, lid := range lids {
		line, ok := listUserLineContaining(out, lid)
		if !ok {
			t.Fatalf("missing raw LID %q in %q", lid, out)
		}
		if !strings.Contains(line, "ID WhatsApp (LID): `"+lid+"`") {
			t.Fatalf("LID line not labelled/copyable: %q", line)
		}
		for _, other := range lids {
			if other != lid && strings.Contains(line, other) {
				t.Fatalf("distinct LIDs collapsed into one line: %q", line)
			}
		}
	}
}

func TestListUserNativeRosterScopeAndCompleteness(t *testing.T) {
	h := newOwnerHarness(t)
	sender := &pickerTestSender{}
	h.deps.InteractiveSender = sender
	h.deps.RhinAPIPicker = NewRhinAPIPicker(h.deps)
	for i := range listPageSize + 3 {
		if _, err := h.db.GetOrCreateProfile(context.Background(), fmt.Sprintf("1500000000%05d@lid", i), ""); err != nil {
			t.Fatal(err)
		}
	}
	cc, err := h.call(ownerEnv("listuser"))
	if err != nil || len(sender.sent) != 1 || len(h.msgr.replies) != 0 {
		t.Fatalf("native owner roster: %v", err)
	}
	rows := pickerListRows(t, sender.sent[0].msg)
	if len(rows) != listPageSize+3 || strings.Contains(nativeBody(t, sender.sent[0].msg), "@lid") {
		t.Fatal("missing roster entries or identities echoed in intro")
	}
	router := pickerRouter(t, h.deps.RhinAPIPicker)
	for _, env := range []ingest.Envelope{pickerEnvelope(cc.Envelope.ChatJID, userJID), pickerEnvelope("other@g.us", cc.Envelope.SenderJID)} {
		_, err := pickerTap(t, router, h.msgr, env, rows[0].ID)
		pickerRequireUsage(t, err, "foreign roster tap")
	}
	if len(h.msgr.replies) != 0 || len(sender.sent) != 1 {
		t.Fatal("foreign tap disclosed a private record")
	}
	for _, row := range rows {
		if strings.Contains(row.ID, "@") || strings.Contains(row.SecTitle, "@") {
			t.Fatal("identity escaped into heading or callback")
		}
		if _, err := pickerTap(t, router, h.msgr, cc.Envelope, row.ID); err != nil {
			t.Fatal(err)
		}
	}
	all := strings.Join(h.msgr.replies, "\n")
	if len(h.msgr.replies) != len(rows) || strings.Count(all, "*Paket*:") != len(rows) {
		t.Fatal("wrong number of complete records")
	}
	for i := range rows {
		if strings.Count(all, fmt.Sprintf("1500000000%05d@lid", i)) != 1 {
			t.Fatal("missing or duplicate opaque identity")
		}
	}
}

// TestListUserVerifiedMappingShowsFullPN proves a stored PN/LID mapping is used
// when it is unambiguous, while an ambiguous mapping never attributes a PN.
func TestListUserVerifiedMappingShowsFullPN(t *testing.T) {
	h := newOwnerHarness(t)
	ctx := context.Background()
	const pn = "628111000001@s.whatsapp.net"
	const otherPN = "628111000002@s.whatsapp.net"
	const lid = "99900000000001@lid"
	for _, jid := range []string{pn, otherPN, lid} {
		if _, err := h.db.GetOrCreateProfile(ctx, jid, ""); err != nil {
			t.Fatal(err)
		}
	}
	setLID := func(jid string) {
		t.Helper()
		if err := h.db.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE user_profiles SET lid = ? WHERE jid = ?`, lid, jid)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	setLID(pn)
	out := h.reply(ownerEnv("listuser"))
	line, ok := listUserLineContaining(out, lid)
	if !ok {
		t.Fatalf("missing mapped LID line: %q", out)
	}
	if !strings.Contains(line, "628111000001 · ID WhatsApp (LID): `"+lid+"`") {
		t.Fatalf("verified mapping not shown with full PN and raw LID: %q", line)
	}

	// Two PN rows claiming the same LID is ambiguous: fall back to raw LID only.
	setLID(otherPN)
	out = h.reply(ownerEnv("listuser"))
	line, ok = listUserLineContaining(out, lid)
	if !ok {
		t.Fatalf("missing ambiguous LID line: %q", out)
	}
	if strings.Contains(line, "628111000001") || strings.Contains(line, "628111000002") {
		t.Fatalf("ambiguous mapping fabricated a PN: %q", line)
	}
	if !strings.Contains(line, "ID WhatsApp (LID): `"+lid+"`") {
		t.Fatalf("ambiguous mapping lost raw LID traceability: %q", line)
	}
}

// TestListUserNoFalsePNFromLIDDigits proves equal digits in the LID namespace
// never render as the PN profile or derive a phone number.
func TestListUserNoFalsePNFromLIDDigits(t *testing.T) {
	h := newOwnerHarness(t)
	ctx := context.Background()
	const pn = "628111000001@s.whatsapp.net"
	const lid = "628111000001@lid"
	for _, jid := range []string{pn, lid} {
		if _, err := h.db.GetOrCreateProfile(ctx, jid, ""); err != nil {
			t.Fatal(err)
		}
	}
	out := h.reply(ownerEnv("listuser"))
	if strings.Contains(out, "@s.whatsapp.net") {
		t.Fatalf("raw PN JID leaked: %q", out)
	}
	var pnLine, lidLine string
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasSuffix(line, "628111000001"):
			pnLine = line
		case strings.Contains(line, lid):
			lidLine = line
		}
	}
	if pnLine == "" || !strings.Contains(pnLine, "628111000001") {
		t.Fatalf("full PN line missing: %q", out)
	}
	if lidLine == "" {
		t.Fatalf("LID line missing: %q", out)
	}
	if !strings.Contains(lidLine, "ID WhatsApp (LID): `"+lid+"`") {
		t.Fatalf("LID line not labelled with full raw LID: %q", lidLine)
	}
	withoutRawLID := strings.ReplaceAll(lidLine, lid, "")
	if strings.Contains(withoutRawLID, "628111000001") {
		t.Fatalf("LID digits were rendered as a PN: %q", lidLine)
	}
}

// TestListUserPersistedNameOnlyWhenTrustworthy proves a safe persisted name is
// shown beside the raw LID, while phone-like/unsafe names are rejected and a
// local device display name can be used as fallback.
func TestListUserPersistedNameOnlyWhenTrustworthy(t *testing.T) {
	h := newOwnerHarness(t)
	ctx := context.Background()
	const named = "150000000000001@lid"
	const unsafe = "150000000000002@lid"
	if _, err := h.db.GetOrCreateProfile(ctx, named, "Budi"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.GetOrCreateProfile(ctx, unsafe, "628111000001"); err != nil {
		t.Fatal(err)
	}
	out := h.reply(ownerEnv("listuser"))
	namedLine, ok := listUserLineContaining(out, named)
	if !ok || !strings.Contains(namedLine, "Budi · ID WhatsApp (LID): `"+named+"`") {
		t.Fatalf("trustworthy persisted name missing: %q", namedLine)
	}
	unsafeLine, ok := listUserLineContaining(out, unsafe)
	if !ok || !strings.Contains(unsafeLine, "ID WhatsApp (LID): `"+unsafe+"`") ||
		strings.Contains(unsafeLine, "628111000001") {
		t.Fatalf("unsafe persisted name leaked as identity: %q", unsafeLine)
	}

	h2 := newOwnerHarness(t)
	const localNamed = "150000000000003@lid"
	if _, err := h2.db.GetOrCreateProfile(ctx, localNamed, ""); err != nil {
		t.Fatal(err)
	}
	h2.deps.Media = listUserLocalNameStub{names: map[string]string{localNamed: "Siti"}}
	out = h2.reply(ownerEnv("listuser"))
	if line, ok := listUserLineContaining(out, localNamed); !ok ||
		!strings.Contains(line, "Siti · ID WhatsApp (LID): `"+localNamed+"`") {
		t.Fatalf("local display name fallback missing: %q", line)
	}
}

// TestListUserCompleteTooLargeIsExplicit proves an oversized complete listing
// reports too-large instead of sending a cropped page silently; explicit page
// compatibility still works.
func TestListUserCompleteTooLargeIsExplicit(t *testing.T) {
	h := newOwnerHarness(t)
	ctx := context.Background()
	name := strings.Repeat("N", 40)
	for i := 0; i < 300; i++ {
		lid := fmt.Sprintf("1500000000%05d@lid", i)
		if _, err := h.db.GetOrCreateProfile(ctx, lid, name); err != nil {
			t.Fatal(err)
		}
	}
	out := h.reply(ownerEnv("listuser"))
	if !strings.Contains(out, "belum muat") || !strings.Contains(out, "`.listuser afk`") {
		t.Fatalf("oversized complete list not explicit: %q", out)
	}
	if strings.Contains(out, "*Paket*:") {
		t.Fatalf("oversized reply silently cropped a partial list: %q", out)
	}
	page := h.reply(ownerEnv("listuser", "1"))
	if page != out || strings.Contains(page, "halaman") {
		t.Fatal("legacy invocation bypassed the complete-list bound")
	}
}

// TestListUserGroupGuardNoPrivateLeak proves the owner private list still
// rejects group rooms without emitting any per-user data.
func TestListUserGroupGuardNoPrivateLeak(t *testing.T) {
	h := newOwnerHarness(t)
	ctx := context.Background()
	const pn = "628111000001@s.whatsapp.net"
	if _, err := h.db.GetOrCreateProfile(ctx, pn, "Budi"); err != nil {
		t.Fatal(err)
	}
	if err := h.db.SetPlan(ctx, pn, "pro"); err != nil {
		t.Fatal(err)
	}
	h.msgr.replies = nil
	got := h.ownerDispatch(ingest.Envelope{
		MessageID: "listuser-group", ChatJID: "120363000000000001@g.us",
		SenderJID: ownerJID, IsGroup: true, Command: "listuser",
	})
	if got != dispatch.ResultGuardRejected {
		t.Fatalf(".listuser in group = %v, want GuardRejected", got)
	}
	for _, reply := range h.msgr.replies {
		if strings.Contains(reply, "628111000001") || strings.Contains(reply, "Budi") {
			t.Fatalf("group guard leaked private data: %q", reply)
		}
	}
	h.msgr.replies = nil
	if got := h.ownerDispatch(ingest.Envelope{
		MessageID: "listuser-dm", ChatJID: userJID, SenderJID: ownerJID, Command: "listuser",
	}); got != dispatch.ResultOK {
		t.Fatalf(".listuser in DM = %v, want OK", got)
	}
	if len(h.msgr.replies) == 0 || !strings.Contains(h.msgr.replies[len(h.msgr.replies)-1], "628111000001") {
		t.Fatalf("owner DM list missing data: %v", h.msgr.replies)
	}
}

// TestListUserRoleCreditsIntact proves the owner listing still shows plan,
// topup, XP and ban state, and the read changes no profile or ledger row.
func TestListUserRoleCreditsIntact(t *testing.T) {
	h := newOwnerHarness(t)
	ctx := context.Background()
	const pn = "628111000001@s.whatsapp.net"
	if _, err := h.db.GetOrCreateProfile(ctx, pn, "Budi"); err != nil {
		t.Fatal(err)
	}
	if err := h.db.SetPlan(ctx, pn, "pro"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.AddTopupCredit(ctx, pn, 77, "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.db.RecordAITurn(ctx, pn, 9); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.ExtendBan(ctx, pn, time.Hour, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	var txBefore int
	if err := h.db.QueryRow(`SELECT COUNT(*) FROM credit_transactions WHERE jid = ?`, pn).Scan(&txBefore); err != nil {
		t.Fatal(err)
	}
	out := h.reply(ownerEnv("listuser"))
	for _, want := range []string{"*Paket*: Pro", "*Isi ulang*: 77", "*XP*: 9", "· Diblokir"} {
		if !strings.Contains(out, want) {
			t.Fatalf("owner list lost %q: %q", want, out)
		}
	}
	p, err := h.db.GetProfile(ctx, pn)
	if err != nil {
		t.Fatal(err)
	}
	if p.Plan != "pro" || p.Credits != 77 || p.XP != 9 || !p.Banned {
		t.Fatalf("listuser mutated profile: %+v", p)
	}
	var txAfter int
	if err := h.db.QueryRow(`SELECT COUNT(*) FROM credit_transactions WHERE jid = ?`, pn).Scan(&txAfter); err != nil {
		t.Fatal(err)
	}
	if txBefore != txAfter {
		t.Fatalf("listuser wrote ledger rows: before=%d after=%d", txBefore, txAfter)
	}
}

// TestOwnerListsTraceableLIDsInOtherViews covers the other owner list callers
// in owner_cmds.go (affinitylist and listuser afk/banned modes).
func TestOwnerListsTraceableLIDsInOtherViews(t *testing.T) {
	h := newOwnerHarness(t)
	ctx := context.Background()
	const lid = "150000000000001@lid"
	if _, err := h.db.GetOrCreateProfile(ctx, lid, "Budi"); err != nil {
		t.Fatal(err)
	}
	if err := h.db.SetAffinityOverride(ctx, lid, "homie"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := h.db.SetAFK(ctx, lid, "tidur", now.Add(-time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.ExtendBan(ctx, lid, time.Hour, now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"affinitylist", "listuser afk", "listuser banned"} {
		var env ingest.Envelope
		if cmd == "affinitylist" {
			env = ownerEnv("affinitylist")
		} else {
			parts := strings.Fields(cmd)
			env = ownerEnv(parts[0], parts[1:]...)
		}
		out := h.reply(env)
		if !strings.Contains(out, "Budi · ID WhatsApp (LID): `"+lid+"`") {
			t.Fatalf("%q LID not traceable: %q", cmd, out)
		}
		if strings.Contains(out, "anggota (LID)") {
			t.Fatalf("%q still hides LID behind neutral label: %q", cmd, out)
		}
	}
}
