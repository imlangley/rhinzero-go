package app

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/store"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func openStatusStore(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), store.Options{
		AppDataPath: filepath.Join(t.TempDir(), "app-data.sqlite"),
	})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// TestGroupStatusRecordsVideoThumbnail proves a sent video status is recorded
// with its caption and the prepared JPEG thumbnail (vision-usable), keyed by the
// ACKed status id.
func TestGroupStatusRecordsVideoThumbnail(t *testing.T) {
	db := openStatusStore(t)
	thumb := realStatusJPEG(t)
	leaf := &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
		Mimetype: proto.String("video/mp4"), JPEGThumbnail: thumb,
	}}
	cap := &statusCapture{sendID: "STATUS-VIDEO"}
	w := &waAdapter{db: db}
	spec := commands.GroupStatusSpec{
		MediaKind: "video", Media: []byte("video-bytes"), MimeType: "video/mp4",
		DurationSeconds: 30,
		Caption:         "waspadalah\n\nBroadcast from langg",
	}
	if err := w.sendGroupStatus(context.Background(), statusGroupJID, spec, cap.seams(leaf)); err != nil {
		t.Fatalf("sendGroupStatus: %v", err)
	}
	if len(cap.sent) != 1 {
		t.Fatalf("sends = %d, want one", len(cap.sent))
	}
	rec, ok, err := db.StatusContent(context.Background(), "STATUS-VIDEO")
	if err != nil || !ok {
		t.Fatalf("status content ok=%v err=%v, want recorded", ok, err)
	}
	if rec.MediaKind != "video" || rec.Mime != "image/jpeg" || rec.Caption != spec.Caption {
		t.Fatalf("record = %+v, want video + image/jpeg + caption", rec)
	}
	if !bytes.Equal(rec.Image, thumb) {
		t.Fatal("recorded image is not the prepared thumbnail")
	}
}

// TestGroupStatusRecordsImageBytes proves a sent image status stores the full
// image bytes with their MIME.
func TestGroupStatusRecordsImageBytes(t *testing.T) {
	db := openStatusStore(t)
	png := realStatusPNG(t)
	leaf := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/png")}}
	cap := &statusCapture{sendID: "STATUS-IMAGE"}
	w := &waAdapter{db: db}
	spec := commands.GroupStatusSpec{
		MediaKind: "image", Media: png, MimeType: "image/png", Caption: "foto status",
	}
	if err := w.sendGroupStatus(context.Background(), statusGroupJID, spec, cap.seams(leaf)); err != nil {
		t.Fatalf("sendGroupStatus: %v", err)
	}
	if len(cap.sent) != 1 {
		t.Fatalf("sends = %d, want one", len(cap.sent))
	}
	rec, ok, err := db.StatusContent(context.Background(), "STATUS-IMAGE")
	if err != nil || !ok {
		t.Fatalf("status content ok=%v err=%v, want recorded", ok, err)
	}
	if rec.MediaKind != "image" || rec.Mime != "image/png" || rec.Caption != "foto status" {
		t.Fatalf("record = %+v, want image + image/png + caption", rec)
	}
	if !bytes.Equal(rec.Image, png) {
		t.Fatal("recorded image is not the source bytes")
	}
}

// TestGroupStatusRecordsTextCaption proves a sent text status stores only the
// caption (no image).
func TestGroupStatusRecordsTextCaption(t *testing.T) {
	db := openStatusStore(t)
	leaf := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("halo")}}
	cap := &statusCapture{sendID: "STATUS-TEXT"}
	w := &waAdapter{db: db}
	if err := w.sendGroupStatus(context.Background(), statusGroupJID,
		commands.GroupStatusSpec{Caption: "halo dari status"}, cap.seams(leaf)); err != nil {
		t.Fatalf("sendGroupStatus: %v", err)
	}
	if len(cap.sent) != 1 {
		t.Fatalf("sends = %d, want one", len(cap.sent))
	}
	rec, ok, err := db.StatusContent(context.Background(), "STATUS-TEXT")
	if err != nil || !ok {
		t.Fatalf("status content ok=%v err=%v, want recorded", ok, err)
	}
	if rec.MediaKind != "" || rec.Caption != "halo dari status" || len(rec.Image) != 0 {
		t.Fatalf("record = %+v, want caption only", rec)
	}
}

// TestGroupStatusSendFailureNotRecorded proves an ambiguous/failed send leaves
// no record, so a later reply cannot resolve content that was never delivered.
func TestGroupStatusSendFailureNotRecorded(t *testing.T) {
	db := openStatusStore(t)
	leaf := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("halo")}}
	cap := &statusCapture{sendID: "STATUS-FAIL", sendErr: errors.New("send failed")}
	w := &waAdapter{db: db}
	err := w.sendGroupStatus(context.Background(), statusGroupJID,
		commands.GroupStatusSpec{Caption: "halo"}, cap.seams(leaf))
	if err == nil {
		t.Fatal("want the send error")
	}
	if len(cap.sent) != 1 {
		t.Fatalf("sends = %d, want one attempted send", len(cap.sent))
	}
	if _, ok, lookupErr := db.StatusContent(context.Background(), "STATUS-FAIL"); lookupErr != nil || ok {
		t.Fatalf("failed send recorded ok=%v err=%v, want none", ok, lookupErr)
	}
}
