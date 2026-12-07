// moderation_admin_fetch_test.go — the live group-metadata round-trip is paid
// only when this frame's admin facts could change the moderation outcome.
package app

import (
	"context"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/groups"
	"github.com/imlangley/rhinzero-go/internal/store"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

// countingInspector counts IsGroupAdmin round-trips and delegates the answer.
type countingInspector struct {
	dispatch.GroupInspector
	calls int
}

func (c *countingInspector) IsGroupAdmin(ctx context.Context, groupJID, userJID string) (bool, bool, error) {
	c.calls++
	return c.GroupInspector.IsGroupAdmin(ctx, groupJID, userJID)
}

// TestModerationSkipsIrrelevantAdminFetch proves a plain text frame in a group
// that only armed antiimg pays no GetGroupInfo round-trip, while the same group
// still fetches and enforces for an actual image.
func TestModerationSkipsIrrelevantAdminFetch(t *testing.T) {
	a, fake := moderationTestApp(t)
	ctx := context.Background()
	chat := "6282223334444@g.us"
	sender := "6281111111111@s.whatsapp.net"

	if err := a.Store.SetGroupFeature(ctx, chat, func(f *store.GroupFeatures) { f.AntiIMG = true }); err != nil {
		t.Fatal(err)
	}
	counter := &countingInspector{GroupInspector: fake}
	a.pending.dispatcher.Groups = counter

	// Plain text cannot trip antiimg: no metadata read, frame flows on.
	if result, handled := a.moderateGroup(ctx, groupEnvelope(chat, sender, "AF1", "halo semua"), nil); handled || result != dispatch.ResultOK {
		t.Fatalf("plain text = (%v, %v), want (OK, false)", result, handled)
	}
	if counter.calls != 0 {
		t.Fatalf("plain text paid %d admin round-trips, want 0", counter.calls)
	}

	// The same group's image still needs the live bot-admin flag and deletes.
	img := groupEnvelope(chat, sender, "AF2", "foto")
	img.Media.Kind = ingest.MediaImage
	if result, handled := a.moderateGroup(ctx, img, nil); !handled || result != dispatch.ResultOK {
		t.Fatalf("antiimg frame = (%v, %v), want (OK, true)", result, handled)
	}
	if counter.calls != 1 {
		t.Fatalf("antiimg frame admin round-trips = %d, want 1", counter.calls)
	}
	if len(fake.revoked) != 1 || fake.revoked[0] != [3]string{chat, sender, "AF2"} {
		t.Fatalf("antiimg delete = %v", fake.revoked)
	}
}

// TestNeedsLiveGroupAdminNeverHidesAVerdict proves the optimistic probe is a
// safe superset: whenever it says "no live admin facts needed", no combination
// of real sender/bot admin flags can produce an enforcement action. Antidelete
// always fetches (its retention excludes admins).
func TestNeedsLiveGroupAdminNeverHidesAVerdict(t *testing.T) {
	link := "https://example.com/x"
	member := "6281111111111@s.whatsapp.net"
	fiveMentions := []string{
		"1@s.whatsapp.net", "2@s.whatsapp.net", "3@s.whatsapp.net",
		"4@s.whatsapp.net", "5@s.whatsapp.net",
	}

	frames := []struct {
		name string
		env  ingest.Envelope
	}{
		{"text", ingest.Envelope{SenderJID: member, RawText: "halo semua"}},
		{"link", ingest.Envelope{SenderJID: member, RawText: link, URLs: []string{link}}},
		{"toxic", ingest.Envelope{SenderJID: member, RawText: "dasar budot"}},
		{"image", ingest.Envelope{SenderJID: member, Media: ingest.MediaInfo{Kind: ingest.MediaImage}}},
		{"video", ingest.Envelope{SenderJID: member, Media: ingest.MediaInfo{Kind: ingest.MediaVideo}}},
		{"sticker", ingest.Envelope{SenderJID: member, Media: ingest.MediaInfo{Kind: ingest.MediaSticker}}},
		{"voice", ingest.Envelope{SenderJID: member, Media: ingest.MediaInfo{Kind: ingest.MediaVoiceNote}}},
		{"document", ingest.Envelope{SenderJID: member, Media: ingest.MediaInfo{Kind: ingest.MediaDocument}}},
		{"bot sender", ingest.Envelope{SenderJID: "13105551234@lid", RawText: "halo"}},
		{"tagall", ingest.Envelope{SenderJID: member, RawText: "@1 @2 @3 @4 @5", MentionedJIDs: fiveMentions}},
		{"status mention", ingest.Envelope{SenderJID: member, IsGroupStatusMention: true}},
	}
	features := []struct {
		name string
		f    store.GroupFeatures
	}{
		{"none", store.GroupFeatures{}},
		{"mute", store.GroupFeatures{Mute: true}},
		{"onlyadmin", store.GroupFeatures{OnlyAdmin: true}},
		{"antibot", store.GroupFeatures{Antibot: true}},
		{"antitoxic", store.GroupFeatures{Antitoxic: true, Badwords: []string{"budot"}}},
		{"antiimg", store.GroupFeatures{AntiIMG: true}},
		{"antivid", store.GroupFeatures{AntiVID: true}},
		{"antistk", store.GroupFeatures{AntiStk: true}},
		{"antiaud", store.GroupFeatures{AntiAud: true}},
		{"antidoc", store.GroupFeatures{AntiDoc: true}},
		{"antitagall", store.GroupFeatures{Antitagall: true}},
		{"antitagsw", store.GroupFeatures{Antitagsw: true}},
		{"antidelete", store.GroupFeatures{Antidelete: true}},
		{"all", store.GroupFeatures{
			Mute: true, OnlyAdmin: true, Antibot: true, Antitoxic: true,
			AntiIMG: true, Antitagall: true, Antitagsw: true,
			Links: []string{"example.com"},
		}},
	}
	modes := []string{"", groups.AntilinkDelete, groups.AntilinkKick}

	for _, fc := range features {
		for _, mode := range modes {
			for _, fr := range frames {
				gate := groupGate{AntilinkMode: mode}
				need := needsLiveGroupAdmin(fc.f, fr.env, gate)
				if fc.f.Antidelete && !need {
					t.Fatalf("%s/%q/%s: antidelete must always fetch the live admin flag", fc.name, mode, fr.name)
				}
				if need {
					continue
				}
				for _, senderAdmin := range []bool{false, true} {
					for _, botAdmin := range []bool{false, true} {
						g := gate
						g.SenderIsAdmin, g.BotIsAdmin = senderAdmin, botAdmin
						if v := EvaluateGroupFeatures(fc.f, fr.env, g); v.Action != groups.ActionNone {
							t.Fatalf("%s/%q/%s: probe skipped the fetch but senderAdmin=%v botAdmin=%v yields %s (%s)",
								fc.name, mode, fr.name, senderAdmin, botAdmin, v.Action, v.Reason)
						}
					}
				}
			}
		}
	}
}

// TestModerationAntideleteStillFetchesAdmin proves antidelete retention keeps
// paying the live read: its owner/admin exclusion needs the sender's flag even
// when no delete/kick feature is armed.
func TestModerationAntideleteStillFetchesAdmin(t *testing.T) {
	a, fake := moderationTestApp(t)
	ctx := context.Background()
	chat := "6282223334444@g.us"
	sender := "6281111111111@s.whatsapp.net"

	if err := a.Store.SetGroupFeature(ctx, chat, func(f *store.GroupFeatures) { f.Antidelete = true }); err != nil {
		t.Fatal(err)
	}
	counter := &countingInspector{GroupInspector: fake}
	a.pending.dispatcher.Groups = counter

	if result, handled := a.moderateGroup(ctx, groupEnvelope(chat, sender, "AF3", "halo"), nil); handled || result != dispatch.ResultOK {
		t.Fatalf("antidelete plain text = (%v, %v), want (OK, false)", result, handled)
	}
	if counter.calls != 1 {
		t.Fatalf("antidelete admin round-trips = %d, want 1 (retention excludes admins)", counter.calls)
	}
}
