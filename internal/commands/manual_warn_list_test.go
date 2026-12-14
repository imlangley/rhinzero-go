package commands

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// warnListSendLister records each native mention send separately from the
// passive fallback so tests can prove one-send list rendering.
type warnListSendLister struct {
	*warnFakeLister
	sends    int
	lastText string
	lastTo   []string
}

func (l *warnListSendLister) SendMentions(ctx context.Context, chat, quotedID, quotedSender, text string, mentions []string) error {
	l.sends++
	l.lastText = text
	l.lastTo = append([]string(nil), mentions...)
	return l.warnFakeLister.SendMentions(ctx, chat, quotedID, quotedSender, text, mentions)
}

// TestManualWarnListIdentityTimeline drives one LID-primary/PN-alt member
// through warn×3 → delwarn → warnlist 2/3 → warn again 3/3 across alias and
// device-suffixed forms. The ledger stays on the roster primary JID and the
// list renders the verified active mention instead of the anonymous fallback.
func TestManualWarnListIdentityTimeline(t *testing.T) {
	h, fake, it := newWarnHarness(t)
	const (
		lid = "150000000000001@lid"
		pn  = "628555666777@s.whatsapp.net"
	)
	fake.members[0] = GroupMemberName{JID: lid, AltJID: pn}
	lister := &warnListSendLister{warnFakeLister: fake}
	h.deps.GroupLister = lister

	if res, _ := h.warnDispatch(t, userJID, "warn", "spam", nil, []string{"628555666777:7@s.whatsapp.net"}); res != dispatch.ResultOK {
		t.Fatalf("warn #1 = %v", res)
	}
	quotedPN := &ingest.QuotedMessage{StanzaID: "q-pn", Participant: pn}
	if res, _ := h.warnDispatch(t, userJID, "warn", "spam", quotedPN, nil); res != dispatch.ResultOK {
		t.Fatalf("warn #2 = %v", res)
	}
	quotedLID := &ingest.QuotedMessage{StanzaID: "q-lid", Participant: "150000000000001:4@lid"}
	if res, _ := h.warnDispatch(t, userJID, "warn", "spam", quotedLID, []string{pn}); res != dispatch.ResultOK {
		t.Fatalf("warn #3 = %v", res)
	}
	if got := warnCount(t, h, lid); got != store.ManualWarnMax {
		t.Fatalf("count after 3 alias warns = %d, want %d", got, store.ManualWarnMax)
	}
	if got := warnCount(t, h, pn); got != 0 {
		t.Fatalf("alias row count = %d, want 0 (must stay one ledger entry)", got)
	}
	if len(it.msgs) != 1 {
		t.Fatalf("3/3 offers = %d, want 1", len(it.msgs))
	}
	body := it.msgs[0].GetInteractiveMessage().GetBody().GetText()
	if !strings.Contains(body, "@150000000000001") {
		t.Fatalf("3/3 body = %q, want primary LID token", body)
	}
	if mentions := it.msgs[0].GetInteractiveMessage().GetContextInfo().GetMentionedJID(); len(mentions) != 1 || mentions[0] != lid {
		t.Fatalf("3/3 MentionedJID = %v, want [%s]", mentions, lid)
	}

	res, msgr := h.warnDispatch(t, userJID, "delwarn", "@628555666777", nil, []string{pn})
	if res != dispatch.ResultOK || len(msgr.replies) == 0 || !strings.Contains(msgr.replies[0], "2/3") {
		t.Fatalf("delwarn = %v replies=%v", res, msgr.replies)
	}
	if strings.Contains(msgr.replies[0], "150000000000001") || strings.Contains(msgr.replies[0], "@") {
		t.Fatalf("delwarn leaked raw LID/mention: %q", msgr.replies[0])
	}
	if got := warnCount(t, h, lid); got != 2 {
		t.Fatalf("count after delwarn = %d, want 2", got)
	}
	if got := warnCount(t, h, pn); got != 0 {
		t.Fatalf("alias row count after delwarn = %d, want 0", got)
	}

	before := lister.sends
	res, msgr = h.warnDispatch(t, userJID, "warnlist", "1", nil, nil)
	if res != dispatch.ResultOK {
		t.Fatalf("warnlist = %v", res)
	}
	if lister.sends != before+1 {
		t.Fatalf("warnlist sends = %d, want exactly 1", lister.sends-before)
	}
	if len(msgr.replies) != 0 {
		t.Fatalf("warnlist also sent passive fallback: %v", msgr.replies)
	}
	if !strings.Contains(lister.lastText, "@150000000000001") || !strings.Contains(lister.lastText, "2/3") {
		t.Fatalf("warnlist text = %q, want active mention token + 2/3", lister.lastText)
	}
	if strings.Contains(lister.lastText, "anggota 1") {
		t.Fatalf("warnlist text = %q, still used anonymous fallback for verified member", lister.lastText)
	}
	if strings.Contains(lister.lastText, "@lid") || strings.Contains(lister.lastText, "@s.whatsapp.net") {
		t.Fatalf("warnlist text leaked a raw JID suffix: %q", lister.lastText)
	}
	if len(lister.lastTo) != 1 || lister.lastTo[0] != lid {
		t.Fatalf("warnlist targets = %v, want verified primary [%s]", lister.lastTo, lid)
	}

	if res, _ := h.warnDispatch(t, userJID, "warn", "", nil, []string{"150000000000001:9@lid"}); res != dispatch.ResultOK {
		t.Fatalf("warn again = %v", res)
	}
	if got := warnCount(t, h, lid); got != store.ManualWarnMax {
		t.Fatalf("count after warn again = %d, want %d", got, store.ManualWarnMax)
	}
	if got := warnCount(t, h, pn); got != 0 {
		t.Fatalf("alias row count after warn again = %d, want 0", got)
	}
	if len(it.msgs) != 2 {
		t.Fatalf("offers after warn again = %d, want 2", len(it.msgs))
	}
}

// TestManualWarnListPagingMentions proves paged lists send one active-mention
// message per page, only for rows on that page, and clamp an out-of-range page.
func TestManualWarnListPagingMentions(t *testing.T) {
	h, fake, _ := newWarnHarness(t)
	lister := &warnListSendLister{warnFakeLister: fake}
	h.deps.GroupLister = lister

	members := make([]GroupMemberName, 0, 11)
	now := time.Now().UnixMilli()
	for i := 0; i < 11; i++ {
		pn := fmt.Sprintf("6285555%05d@s.whatsapp.net", i)
		lid := fmt.Sprintf("1500000000%05d@lid", i)
		members = append(members, GroupMemberName{JID: lid, AltJID: pn})
		if _, err := h.deps.DB.ManualWarnAdd(context.Background(), warnGroupJIDStr, lid, now+int64(i)); err != nil {
			t.Fatalf("seed warn %d: %v", i, err)
		}
	}
	fake.members = members

	before := lister.sends
	res, msgr := h.warnDispatch(t, userJID, "warnlist", "1", nil, nil)
	if res != dispatch.ResultOK || lister.sends != before+1 || len(msgr.replies) != 0 {
		t.Fatalf("page 1: result=%v sends=%d replies=%v", res, lister.sends-before, msgr.replies)
	}
	if !strings.Contains(lister.lastText, "halaman 1/2") || len(lister.lastTo) != 10 {
		t.Fatalf("page 1: text=%q targets=%v", lister.lastText, lister.lastTo)
	}
	for _, target := range lister.lastTo {
		if target == members[0].JID {
			t.Fatalf("page 1 leaked oldest member %s", target)
		}
		user, _, _ := strings.Cut(target, "@")
		if !strings.Contains(lister.lastText, "@"+user) {
			t.Fatalf("page 1 target %s has no visible token in %q", target, lister.lastText)
		}
	}

	before = lister.sends
	res, msgr = h.warnDispatch(t, userJID, "warnlist", "2", nil, nil)
	if res != dispatch.ResultOK || lister.sends != before+1 || len(msgr.replies) != 0 {
		t.Fatalf("page 2: result=%v sends=%d replies=%v", res, lister.sends-before, msgr.replies)
	}
	if !strings.Contains(lister.lastText, "halaman 2/2") || len(lister.lastTo) != 1 || lister.lastTo[0] != members[0].JID {
		t.Fatalf("page 2: text=%q targets=%v, want [%s]", lister.lastText, lister.lastTo, members[0].JID)
	}

	before = lister.sends
	res, msgr = h.warnDispatch(t, userJID, "warnlist", "99", nil, nil)
	if res != dispatch.ResultOK || lister.sends != before+1 || len(msgr.replies) != 0 {
		t.Fatalf("clamped page: result=%v sends=%d replies=%v", res, lister.sends-before, msgr.replies)
	}
	if !strings.Contains(lister.lastText, "halaman 2/2") || len(lister.lastTo) != 1 || lister.lastTo[0] != members[0].JID {
		t.Fatalf("clamped page: text=%q targets=%v", lister.lastText, lister.lastTo)
	}
}

// TestManualWarnListFallbackWithoutMentions keeps the safe passive label when
// the mention transport is absent or the ledger row is not a verified current
// roster member; neither path may print a raw LID or bare number.
func TestManualWarnListFallbackWithoutMentions(t *testing.T) {
	t.Run("no-transport", func(t *testing.T) {
		h, _, _ := newWarnHarness(t)
		h.deps.GroupLister = nil
		const lid = "150000000000009@lid"
		if _, err := h.deps.DB.ManualWarnAdd(context.Background(), warnGroupJIDStr, lid, time.Now().UnixMilli()); err != nil {
			t.Fatalf("seed warn: %v", err)
		}
		res, msgr := h.warnDispatch(t, userJID, "warnlist", "1", nil, nil)
		if res != dispatch.ResultOK || len(msgr.replies) != 1 {
			t.Fatalf("warnlist = %v replies=%v", res, msgr.replies)
		}
		got := msgr.replies[0]
		if !strings.Contains(got, "anggota 1") || !strings.Contains(got, "1/3") {
			t.Fatalf("fallback list = %q, want safe index + 1/3", got)
		}
		if strings.Contains(got, "150000000000009") || strings.Contains(got, "@") {
			t.Fatalf("fallback list leaked raw LID/mention: %q", got)
		}
	})

	t.Run("unverified-row", func(t *testing.T) {
		h, lister, _ := newWarnHarness(t)
		const unknownLID = "150000000000099@lid"
		if _, err := h.deps.DB.ManualWarnAdd(context.Background(), warnGroupJIDStr, unknownLID, time.Now().UnixMilli()); err != nil {
			t.Fatalf("seed warn: %v", err)
		}
		before := lister.mentionText
		res, msgr := h.warnDispatch(t, userJID, "warnlist", "1", nil, nil)
		if res != dispatch.ResultOK || len(msgr.replies) != 1 {
			t.Fatalf("warnlist = %v replies=%v", res, msgr.replies)
		}
		if lister.mentionText != before {
			t.Fatalf("unverified row triggered a mention send: %q", lister.mentionText)
		}
		got := msgr.replies[0]
		if !strings.Contains(got, "anggota 1") {
			t.Fatalf("unverified fallback = %q, want safe index", got)
		}
		if strings.Contains(got, "150000000000099") || strings.Contains(got, "@") {
			t.Fatalf("unverified fallback leaked raw LID/mention: %q", got)
		}
	})
}
