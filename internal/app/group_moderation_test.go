package app

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/store"
)

// One message sees one state of the group's settings; the next message sees the
// change.
func TestGroupFeaturesAreReadOncePerMessage(t *testing.T) {
	db, err := store.Open(context.Background(), store.Options{AppDataPath: filepath.Join(t.TempDir(), "app.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	const chat = "120363000000000001@g.us"
	message := withGroupFeatures(context.Background(), db, chat)
	if f, err := groupFeatures(message, db, chat); err != nil || f.Antitoxic {
		t.Fatalf("features = %+v, %v", f, err)
	}
	if err := db.SetGroupFeature(context.Background(), chat, func(f *store.GroupFeatures) { f.Antitoxic = true }); err != nil {
		t.Fatal(err)
	}
	if f, _ := groupFeatures(message, db, chat); f.Antitoxic {
		t.Fatal("same message read the settings twice")
	}
	if f, _ := groupFeatures(withGroupFeatures(context.Background(), db, chat), db, chat); !f.Antitoxic {
		t.Fatal("next message kept the old settings")
	}
}
