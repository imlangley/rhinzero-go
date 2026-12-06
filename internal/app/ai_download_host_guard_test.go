package app

import (
	"context"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

func TestAIAudioDownloadUnknownHostNeverExecutes(t *testing.T) {
	const raw = "https://attacker.example/audio"
	for _, shape := range []string{"audio", "mp3", "vn"} {
		t.Run(shape, func(t *testing.T) {
			a, _, media, exec := matrixDownloadApp(t, matrixFixture{})
			bridgeWireAction(t, a, bridgeActionCall(t, "action_ytdlp", `{"url":"`+raw+`","type":"`+shape+`","msg":"download"}`))
			event := dmEvent("unapproved-audio-"+shape, passiveChat, passiveUser, ".rhin unduh "+raw)
			if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultOK {
				t.Fatalf("rejected download=%v, want the no-work usage outcome", got)
			}
			if exec.count() != 0 || len(media.sends) != 0 {
				t.Fatalf("unapproved host executed: cli=%d media=%d", exec.count(), len(media.sends))
			}
			rows := passiveLedger(t, a)
			if len(rows) != 2 {
				t.Fatalf("ledger=%+v, want outer and child leases", rows)
			}
			for _, row := range rows {
				if row.Status != "refunded" || row.Refunded != row.Cost {
					t.Fatalf("rejected download charged a lease: %+v", row)
				}
			}
			if got := a.HandleInboundMessage(context.Background(), event); got != dispatch.ResultDuplicate {
				t.Fatalf("redelivery=%v, want duplicate", got)
			}
			if exec.count() != 0 || len(passiveLedger(t, a)) != len(rows) {
				t.Fatal("redelivery retried the rejected download or charged again")
			}
		})
	}
}
