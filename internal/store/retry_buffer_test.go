package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waAdv"
	wmstore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
)

func pairedDevice(t *testing.T, db *DB) (*wmstore.Device, types.JID) {
	t.Helper()
	device, own := db.Whatsmeow().NewDevice(), types.NewJID("6280000000001", types.DefaultUserServer)
	device.ID = &own
	device.Account = &waAdv.ADVSignedDeviceIdentity{
		Details: []byte{1}, AccountSignatureKey: make([]byte, 32), AccountSignature: make([]byte, 64), DeviceSignature: make([]byte, 64),
	}
	if err := device.Save(context.Background()); err != nil {
		t.Fatal(err)
	}
	return device, own
}

func TestRetryBufferKeepsSentMessagesThirtyDays(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	open := func() *DB {
		db, err := Open(ctx, Options{AppDataPath: filepath.Join(dir, "app.sqlite"), WhatsmeowPath: filepath.Join(dir, "wa.sqlite")})
		if err != nil {
			t.Fatal(err)
		}
		return db
	}
	db := open()
	device, own := pairedDevice(t, db)
	chat := types.NewJID("120363000000000001", types.GroupServer)
	buf := db.RetryBuffer(device.EventBuffer, own)
	for id, days := range map[string]int{"new": 0, "week": 8, "old": 31} {
		if err := buf.AddOutgoingEvent(ctx, chat, id, "wa", []byte(id)); err != nil {
			t.Fatal(err)
		}
		if _, err := db.whatsmeowSQL.Exec(`UPDATE whatsmeow_retry_buffer SET timestamp = ? WHERE message_id = ?`,
			time.Now().AddDate(0, 0, -days).UnixMilli(), id); err != nil {
			t.Fatal(err)
		}
	}
	if err := buf.DeleteOldOutgoingEvents(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db = open() // a restart must not lose them
	defer db.Close()
	devices, err := db.Whatsmeow().GetAllDevices(ctx)
	if err != nil || len(devices) != 1 {
		t.Fatalf("devices = %d, %v", len(devices), err)
	}
	for id, want := range map[string]string{"new": "new", "week": "week", "old": ""} {
		_, got, _ := devices[0].EventBuffer.GetOutgoingEvent(ctx, chat, types.EmptyJID, id)
		if string(got) != want {
			t.Errorf("%s = %q, want %q", id, got, want)
		}
	}
}

func TestRetryBufferFailureNeverBlocksASend(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	db, err := Open(ctx, Options{AppDataPath: filepath.Join(dir, "app.sqlite"), WhatsmeowPath: filepath.Join(dir, "wa.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	device, own := pairedDevice(t, db)
	buf := db.RetryBuffer(device.EventBuffer, own)
	_ = db.Close()
	if err := buf.AddOutgoingEvent(ctx, own, "id", "wa", []byte("x")); err != nil {
		t.Fatalf("storage failure reached the send: %v", err)
	}
	if err := buf.DeleteOldOutgoingEvents(ctx); err != nil {
		t.Fatalf("cleanup failure reached the send: %v", err)
	}
}
