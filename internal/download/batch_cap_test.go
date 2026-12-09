package download

// batch_cap_test.go — one API materialize must not stage more than the batch
// byte budget, even when the provider hands back several near-cap items.

import (
	"context"
	"errors"
	"os"
	"testing"
)

func TestMaterializeOneRejectsPastBatchCapBeforeWrite(t *testing.T) {
	dir := t.TempDir()
	body := apiJPEG(t)
	url := "https://cdn.example/a.jpg"
	c := apiClient(t, map[string][]byte{url: body}, nil)
	_, _, err := c.materializeOne(context.Background(), PlatformTikTok,
		apiRawItem{url: url, mode: ModeImage}, url, 1, dir, int64(len(body)-1))
	if !errors.Is(err, ErrAPIMediaRejected) {
		t.Fatalf("err = %v, want ErrAPIMediaRejected", err)
	}
	entries, readErr := os.ReadDir(dir)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("staged %d files past the batch cap", len(entries))
	}
}

func TestMaterializeOneRejectsZeroRemainingBudget(t *testing.T) {
	dir := t.TempDir()
	url := "https://cdn.example/a.jpg"
	c := apiClient(t, map[string][]byte{url: apiJPEG(t)}, nil)
	_, _, err := c.materializeOne(context.Background(), PlatformTikTok,
		apiRawItem{url: url, mode: ModeImage}, url, 1, dir, 0)
	if !errors.Is(err, ErrAPIMediaRejected) {
		t.Fatalf("err = %v, want ErrAPIMediaRejected", err)
	}
}
