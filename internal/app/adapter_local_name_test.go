package app

// adapter_local_name_test.go — the .qc quoted-speaker name source: whatsmeow's
// local contact push names plus its verified LID/PN pairing, then the stored
// profile. Local-only, one exact JID, no digit derivation.

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/store"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/types"
)

func TestLocalDisplayNameReadsLocalContactAndPairing(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	container, err := store.OpenWhatsmeowContainer(ctx, filepath.Join(dir, "wa.sqlite"), nil)
	if err != nil {
		t.Fatalf("whatsmeow container: %v", err)
	}
	defer container.Close()
	// GetFirstDevice on an empty container returns an UNINITIALIZED device (nil
	// Contacts/LIDs). Persist a real headless device first so the fixture has
	// the same stores as a paired session; the adv fields satisfy the schema's
	// length checks.
	device := container.NewDevice()
	// An uninitialized/unpaired device has nil Contacts/LIDs: the adapter must
	// return blank, never panic.
	if got := (&waAdapter{client: &whatsmeow.Client{Store: device}}).LocalDisplayName(ctx, "998877@lid"); got != "" {
		t.Fatalf("unpaired device name = %q, want blank", got)
	}
	botID := types.NewJID("628000000000", types.DefaultUserServer)
	device.ID = &botID
	device.Account = &waAdv.ADVSignedDeviceIdentity{
		Details:             []byte{},
		AccountSignature:    make([]byte, 64),
		AccountSignatureKey: make([]byte, 32),
		DeviceSignature:     make([]byte, 64),
	}
	if err := container.PutDevice(ctx, device); err != nil {
		t.Fatalf("persist device: %v", err)
	}
	device, err = container.GetFirstDevice(ctx)
	if err != nil {
		t.Fatalf("device: %v", err)
	}
	if device.LIDs == nil || device.Contacts == nil {
		t.Fatal("persisted device fixture is not initialized")
	}

	db, err := store.Open(ctx, store.Options{AppDataPath: filepath.Join(dir, "app.sqlite")})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	defer db.Close()
	w := &waAdapter{client: &whatsmeow.Client{Store: device}, db: db}

	// Contact push name stored on the phone form only: the verified LID pair
	// must resolve it without treating the LID digits as a phone number.
	lid := types.NewJID("998877", types.HiddenUserServer)
	pn := types.NewJID("628998877", types.DefaultUserServer)
	if err := device.LIDs.PutLIDMapping(ctx, lid, pn); err != nil {
		t.Fatalf("lid mapping: %v", err)
	}
	if _, _, err := device.Contacts.PutPushName(ctx, pn, "Dimas"); err != nil {
		t.Fatalf("push name: %v", err)
	}
	if got := w.LocalDisplayName(ctx, lid.String()); got != "Dimas" {
		t.Fatalf("LID lookup = %q, want Dimas", got)
	}
	if got := w.LocalDisplayName(ctx, pn.String()); got != "Dimas" {
		t.Fatalf("PN lookup = %q, want Dimas", got)
	}

	// No contact row: the paired phone form's stored profile is the fallback.
	otherLID := types.NewJID("887766", types.HiddenUserServer)
	otherPN := types.NewJID("628887766", types.DefaultUserServer)
	if err := device.LIDs.PutLIDMapping(ctx, otherLID, otherPN); err != nil {
		t.Fatalf("lid mapping: %v", err)
	}
	if _, err := db.GetOrCreateProfile(ctx, otherPN.String(), "Siti"); err != nil {
		t.Fatalf("profile: %v", err)
	}
	if got := w.LocalDisplayName(ctx, otherLID.String()); got != "Siti" {
		t.Fatalf("profile fallback = %q, want Siti", got)
	}

	// Unknown identity stays blank; the caller omits the name row.
	if got := w.LocalDisplayName(ctx, "555@lid"); got != "" {
		t.Fatalf("unknown name = %q, want blank", got)
	}
}
