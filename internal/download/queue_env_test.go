package download

import (
	"context"
	"testing"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
)

// TestGalleryQueueDefaultsFromEnv locks in the v1 gallery defaults used by the
// app's queue construction (3 workers, 50 pending slots).
func TestGalleryQueueDefaultsFromEnv(t *testing.T) {
	env := config.LoadEnv(func(string) (string, bool) { return "", false })
	if env.GalleryDLConcurrency != 3 || env.GalleryDLMaxQueue != 50 {
		t.Fatalf("gallery env defaults = %d/%d, want 3/50", env.GalleryDLConcurrency, env.GalleryDLMaxQueue)
	}
	q := NewQueue("gallery-dl", env.GalleryDLConcurrency, env.GalleryDLMaxQueue)
	defer q.Close()
	if st := q.Status(); st.Max != 50 {
		t.Fatalf("gallery Status().Max = %d, want 50", st.Max)
	}
	release := make(chan struct{})
	defer close(release)
	started := make(chan struct{}, 3)
	for range 3 {
		if err := q.Submit(context.Background(), "https://example.com/g", func(context.Context) error {
			started <- struct{}{}
			<-release
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("gallery queue did not start 3 jobs concurrently")
		}
	}
}
