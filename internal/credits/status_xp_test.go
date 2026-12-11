package credits

import (
	"context"
	"database/sql"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/store"
)

func TestStatusFromProfileXPProjection(t *testing.T) {
	p := &store.Profile{JID: "628123450001", XP: 42, PushName: "Budi"}
	st := StatusFromProfile(p, false, nil)
	if st.XP != 42 {
		t.Fatalf("private status XP = %d, want 42", st.XP)
	}
	if got := st.PublicGroupSummary().XP; got != 42 {
		t.Fatalf("group summary XP = %d, want 42 (already public before this field)", got)
	}
	public := st.PublicGroupSummary()
	if public.Plan != "" || public.TopupBalance != 0 || public.TotalRemaining != 0 {
		t.Fatalf("group summary exposed credit fields: %+v", public)
	}
	if got := StatusFromProfile(nil, false, nil).XP; got != 0 {
		t.Fatalf("missing profile XP = %d, want 0", got)
	}
}

func TestPeekStatusCarriesStoredXP(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	jid := "628123450002@s.whatsapp.net"
	canonical := CanonicalUserJID(jid)
	if _, err := db.GetOrCreateProfile(ctx, canonical, "Synthetic"); err != nil {
		t.Fatalf("seed profile: %v", err)
	}
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE user_profiles SET xp = ? WHERE jid = ?`, 77, canonical)
		return err
	}); err != nil {
		t.Fatalf("seed XP: %v", err)
	}
	st, err := NewService(db).PeekStatus(ctx, jid, "Synthetic", false, nil)
	if err != nil {
		t.Fatalf("peek: %v", err)
	}
	if st.XP != 77 {
		t.Fatalf("peek XP = %d, want 77", st.XP)
	}
}
