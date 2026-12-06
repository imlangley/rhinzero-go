// welcome_type_test.go — focused command-layer contract for v1 welcome/leave
// types (helpers/Events/group.js:1321-1393, owner.js:968-1052). Real temp
// store + frozen router; no WhatsApp socket, no dispatcher credit path.
package commands

import (
	"context"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/store"
)

func welcomeFeatures(t *testing.T, h *giHarness) store.GroupFeatures {
	t.Helper()
	f, err := h.db.GetGroupFeatures(context.Background(), groupJID)
	if err != nil {
		t.Fatalf("group features: %v", err)
	}
	return f
}

// TestSetWelcomeTypeRoutesKeepV1Guards pins the same group/admin gate as v1's
// setwelcome/setleave registration.
func TestSetWelcomeTypeRoutesKeepV1Guards(t *testing.T) {
	h := newGIHarness(t)
	for _, name := range []string{"setwelcome", "setleave"} {
		route, ok := h.router.Lookup(name)
		if !ok {
			t.Fatalf("%s not registered", name)
		}
		if !route.Spec.GroupOnly || !route.Spec.AdminOnly || route.Spec.BotAdminRequired {
			t.Fatalf("%s guards = group=%v admin=%v botAdmin=%v, want group+admin only",
				name, route.Spec.GroupOnly, route.Spec.AdminOnly, route.Spec.BotAdminRequired)
		}
	}
}

// TestSetWelcomeTypeAndTextPersist proves both halves of v1's write: type in
// the features document and optional text in the settings row.
func TestSetWelcomeTypeAndTextPersist(t *testing.T) {
	h := newGIHarness(t)
	if out := h.reply("setwelcome", "text Hai <members>"); !strings.Contains(out, "Template tersimpan") {
		t.Fatalf("text reply = %q", out)
	}
	if f := welcomeFeatures(t, h); f.WelcomeType != "text" {
		t.Fatalf("welcome type = %q, want text", f.WelcomeType)
	}
	if gs := gapSettings(t, h); gs.WelcomeText != "Hai <members>" || !gs.WelcomeEnabled {
		t.Fatalf("welcome settings = %+v", gs)
	}

	// A later type change does not erase the custom text (v1 panelActions.js:262).
	if out := h.reply("setwelcome", "image"); !strings.Contains(out, "Renderer tersedia") {
		t.Fatalf("type-only rich reply = %q", out)
	}
	f := welcomeFeatures(t, h)
	if f.WelcomeType != "image" {
		t.Fatalf("welcome type after type-only set = %q", f.WelcomeType)
	}
	if gs := gapSettings(t, h); gs.WelcomeText != "Hai <members>" {
		t.Fatalf("type-only set clobbered WelcomeText: %q", gs.WelcomeText)
	}
}

// TestSetLeaveTypeOnlyDoesNotEnableLeave mirrors v1: `.setleave` writes ltype
// and optional ltxt, but does not invent a leave permission.
func TestSetLeaveTypeOnlyDoesNotEnableLeave(t *testing.T) {
	h := newGIHarness(t)
	out := h.reply("setleave", "order")
	if !strings.Contains(out, "order") || !strings.Contains(out, "owner PN terkonfigurasi") {
		t.Fatalf("setleave reply = %q", out)
	}
	f := welcomeFeatures(t, h)
	if f.LeaveType != "order" {
		t.Fatalf("leave type = %q, want order", f.LeaveType)
	}
	if f.WelcomeType != "" {
		t.Fatalf("setleave mutated wtype: %q", f.WelcomeType)
	}
	if f.Leave != nil {
		t.Fatalf("setleave invented a leave flag: %v", *f.Leave)
	}
	if gs := gapSettings(t, h); gs.LeaveText != "" {
		t.Fatalf("type-only setleave wrote text: %q", gs.LeaveText)
	}
}

// TestSetWelcomeInvalidTypeNoMutation keeps v1's case-sensitive whitelist and
// its fail-closed no-write behavior.
func TestSetWelcomeInvalidTypeNoMutation(t *testing.T) {
	h := newGIHarness(t)
	before := welcomeFeatures(t, h)
	for _, args := range []string{"TEXT halo", "video halo", "text halo <bogus>"} {
		if _, err := h.call("setwelcome", args); err == nil || !strings.Contains(err.Error(), "tersedia") && !strings.Contains(err.Error(), "tidak valid") {
			t.Fatalf("setwelcome %q err = %v, want UsageError", args, err)
		}
		if after := welcomeFeatures(t, h); after.WelcomeType != before.WelcomeType || after.LeaveType != before.LeaveType {
			t.Fatalf("invalid %q mutated features: before=%+v after=%+v", args, before, after)
		}
	}
}
