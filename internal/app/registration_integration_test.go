package app

import (
	"context"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
)

func TestBootRegistersRecoveredFamilies(t *testing.T) {
	a, _ := e2eApp(t)
	for _, name := range []string{"setplan", "banned", "pin", "pixiv", "pack", "remind", "checklist", "textdoc", "voice", "docask", "getpp", "getppgc", "inviteinfo", "upswgc", "swgroup", "swgc", "setrespon", "listrespon", "setcmd", "mediafire", "spotify", "gitclone", "ytdl", "ytdlpstatus"} {
		if _, ok := a.Router.Lookup(name); !ok {
			t.Errorf("%s missing from boot router", name)
		}
	}
	for _, name := range []string{"upswgc", "swgroup", "swgc"} {
		if route, ok := a.Router.Lookup(name); ok && (!route.Spec.GroupOnly || !route.Spec.AdminOnly || route.Spec.BotAdminRequired) {
			t.Errorf("%s has incorrect group status guards", name)
		}
	}
	if a.packCache == nil || a.pending.pack.Store != a.packCache || a.pending.search == nil {
		t.Fatal("boot did not retain pack/search resources")
	}
}

func TestBannedSenderCannotDispatchOrSpend(t *testing.T) {
	a, reply := e2eApp(t)
	ctx := context.Background()
	const sender = "6281111111111@s.whatsapp.net"
	if _, err := a.Store.ExtendBan(ctx, sender, time.Hour, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	before, err := a.Store.GetProfile(ctx, sender)
	if err != nil {
		t.Fatal(err)
	}
	if result := a.HandleInboundMessage(ctx, dmEvent("BANNED-1", sender, sender, ".about")); result != dispatch.ResultGuardRejected {
		t.Fatalf("banned dispatch = %v, want guard rejection", result)
	}
	if len(reply.texts) != 0 {
		t.Fatalf("banned sender received replies: %v", reply.texts)
	}
	after, err := a.Store.GetProfile(ctx, sender)
	if err != nil {
		t.Fatal(err)
	}
	if before.Credits != after.Credits || before.CommandCount != after.CommandCount {
		t.Fatal("banned command changed balance or usage")
	}
}
