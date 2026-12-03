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
	wastore "go.mau.fi/whatsmeow/store"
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

// TestLocalDisplayNameContactTableScan covers the contact-table read itself:
// names stored under only one side of a store-paired identity, rows whose key
// is device-suffixed or legacy @c.us (exact GetContact misses those), and the
// columns that must never become a display name.
func TestLocalDisplayNameContactTableScan(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	container, err := store.OpenWhatsmeowContainer(ctx, filepath.Join(dir, "wa.sqlite"), nil)
	if err != nil {
		t.Fatalf("whatsmeow container: %v", err)
	}
	defer container.Close()
	device := container.NewDevice()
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
	db, err := store.Open(ctx, store.Options{AppDataPath: filepath.Join(dir, "app.sqlite")})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	defer db.Close()
	w := &waAdapter{client: &whatsmeow.Client{Store: device}, db: db}
	putName := func(jid types.JID, name string) {
		t.Helper()
		if _, _, err := device.Contacts.PutPushName(ctx, jid, name); err != nil {
			t.Fatalf("push name %s: %v", jid, err)
		}
	}

	// Push name stored only on the LID row: the paired phone lookup must reach
	// it without reinterpreting the LID digits.
	lid := types.NewJID("900001", types.HiddenUserServer)
	pn := types.NewJID("628900001", types.DefaultUserServer)
	if err := device.LIDs.PutLIDMapping(ctx, lid, pn); err != nil {
		t.Fatalf("lid mapping: %v", err)
	}
	putName(lid, "Miya")
	if got := w.LocalDisplayName(ctx, pn.String()); got != "Miya" {
		t.Fatalf("PN -> paired LID row = %q, want Miya", got)
	}
	if got := w.LocalDisplayName(ctx, lid.String()); got != "Miya" {
		t.Fatalf("LID row = %q, want Miya", got)
	}

	// Push name stored only on the phone row: the raw LID must reach it.
	lid2 := types.NewJID("900002", types.HiddenUserServer)
	pn2 := types.NewJID("628900002", types.DefaultUserServer)
	if err := device.LIDs.PutLIDMapping(ctx, lid2, pn2); err != nil {
		t.Fatalf("lid mapping: %v", err)
	}
	putName(pn2, "Mayo")
	if got := w.LocalDisplayName(ctx, lid2.String()); got != "Mayo" {
		t.Fatalf("LID -> paired PN row = %q, want Mayo", got)
	}

	// Device-suffixed and legacy @c.us rows: exact GetContact on the non-AD JID
	// misses them, the table scan must not.
	putName(types.JID{User: "628900003", Server: types.DefaultUserServer, Device: 12}, "Raka")
	if got := w.LocalDisplayName(ctx, "628900003@s.whatsapp.net"); got != "Raka" {
		t.Fatalf("device-suffixed row = %q, want Raka", got)
	}
	putName(types.NewJID("628900004", types.LegacyUserServer), "Siti")
	if got := w.LocalDisplayName(ctx, "628900004@s.whatsapp.net"); got != "Siti" {
		t.Fatalf("legacy c.us row = %q, want Siti", got)
	}

	// When a stale device-suffixed row and the live canonical row both exist,
	// the canonical row wins regardless of map order.
	stalePN := types.NewJID("628900005", types.DefaultUserServer)
	putName(types.JID{User: "628900005", Server: types.DefaultUserServer, Device: 3}, "Old Name")
	putName(stalePN, "New Name")
	if got := w.LocalDisplayName(ctx, stalePN.String()); got != "New Name" {
		t.Fatalf("canonical row lost to stale AD row: %q", got)
	}

	// first/full name and redacted phone are never a display name.
	named := types.NewJID("628900006", types.DefaultUserServer)
	if err := device.Contacts.PutContactName(ctx, named, "FirstOnly", "FullOnly"); err != nil {
		t.Fatalf("contact name: %v", err)
	}
	if err := device.Contacts.PutManyRedactedPhones(ctx, []wastore.RedactedPhoneEntry{
		{JID: named, RedactedPhone: "628900006"},
	}); err != nil {
		t.Fatalf("redacted phone: %v", err)
	}
	if got := w.LocalDisplayName(ctx, named.String()); got != "" {
		t.Fatalf("non-push columns leaked: %q", got)
	}

	// A different contact's name is never borrowed.
	if got := w.LocalDisplayName(ctx, "628900099@s.whatsapp.net"); got != "" {
		t.Fatalf("borrowed name = %q, want blank", got)
	}

	// Equal digits across namespaces without a store pairing stay separate.
	digitLID := types.NewJID("628900007", types.HiddenUserServer)
	putName(digitLID, "Budi LID")
	if got := w.LocalDisplayName(ctx, "628900007@s.whatsapp.net"); got != "" {
		t.Fatalf("unpaired same digits matched: %q", got)
	}
	if got := w.LocalDisplayName(ctx, digitLID.String()); got != "Budi LID" {
		t.Fatalf("LID row after digit check = %q, want Budi LID", got)
	}
}
