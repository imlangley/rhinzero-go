package app

import (
	"context"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/wa/ingest"
)

func TestAIParityActionURLProvenance(t *testing.T) {
	for _, tc := range []struct {
		name, source, requested string
		want                    bool
	}{
		{"host case", "https://YouTu.be/AbC", "https://youtu.be/AbC", true},
		{"trailing slash fragment", "https://youtu.be/AbC/#part", "https://youtu.be/AbC", true},
		{"share tracking", "https://youtu.be/AbC?si=share-token&utm_source=chat", "https://youtu.be/AbC", true},
		{"query order", "https://youtube.com/watch?v=AbC&t=2", "https://youtube.com/watch?t=2&v=AbC", true},
		{"different video", "https://youtube.com/watch?v=AbC", "https://youtube.com/watch?v=Other", false},
		{"lost video query", "https://youtube.com/watch?v=AbC", "https://youtube.com/watch", false},
		{"case-sensitive path", "https://youtu.be/AbC", "https://youtu.be/abc", false},
		{"case-sensitive query", "https://youtube.com/watch?v=AbC", "https://youtube.com/watch?v=abc", false},
		{"www distinct", "https://www.example.com/doc", "https://example.com/doc", false},
		{"port distinct", "https://example.com:8443/doc", "https://example.com/doc", false},
		{"credential injection", "https://example.com/doc", "https://secret@example.com/doc", false},
		{"changed scheme", "https://example.com/doc", "http://example.com/doc", false},
		{"unknown resource query", "https://example.com/doc?token=Foo", "https://example.com/doc", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := ingest.Envelope{URLs: []string{tc.source}}
			if got := aiURLInSource(env, tc.requested); got != tc.want {
				t.Fatalf("source match=%v want=%v", got, tc.want)
			}
		})
	}
	env := ingest.Envelope{Quoted: &ingest.QuotedMessage{Text: "lihat youtu.be/AbC?si=share"}}
	if !aiURLInSource(env, "https://youtu.be/AbC") {
		t.Fatal("bare quoted source not recognized")
	}
}

func TestAIParityActionURLRuntime(t *testing.T) {
	fx := matrixFixtures(t)
	for _, tc := range []struct {
		name, source, requested string
		allowed                 bool
	}{
		{"share link", "https://YouTu.be/AbC?si=share", "https://youtu.be/AbC", true},
		{"different video denied", "https://youtube.com/watch?v=AbC", "https://youtube.com/watch?v=Other", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, replies, media, runner := matrixDownloadApp(t, fx)
			p := bridgeWireAction(t, a, bridgeActionCall(t, "action_yt", `{"url":"`+tc.requested+`"}`))
			event := dmEvent("url-provenance", passiveChat, passiveUser, ".rhin download "+tc.source)
			bridgeDispatch(t, a, event)
			rows := passiveLedger(t, a)
			if tc.allowed {
				if runner.count() != 1 || media.countKind("video") != 1 || len(replies.texts) != 0 || len(rows) != 2 || rows[1].Command != "yt" || rows[1].Cost != 5 || rows[1].Status != "committed" {
					t.Fatalf("allowed URL effect/ledger mismatch: CLI=%d sends=%d rows=%+v", runner.count(), media.countKind("video"), rows)
				}
			} else if runner.count() != 0 || media.countKind("video") != 0 || len(replies.texts) != 1 || len(rows) != 1 || rows[0].Status != "refunded" || rows[0].Refunded != 1 {
				t.Fatalf("forged resource reached effect: CLI=%d sends=%d rows=%+v", runner.count(), media.countKind("video"), rows)
			}
			calls, sends := runner.count(), media.countKind("video")
			if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultDuplicate || runner.count() != calls || media.countKind("video") != sends || len(p.reqs) != 1 {
				t.Fatal("URL action replayed")
			}
		})
	}
}
