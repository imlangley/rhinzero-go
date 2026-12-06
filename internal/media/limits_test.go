package media

import (
	"context"
	"errors"
	"testing"
)

func TestDownloadRAMAdmission(t *testing.T) {
	release, err := AcquireDownloadRAM(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := AcquireDownloadRAM(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled admission = %v", err)
	}
	if len(downloadRAM) != 1 {
		t.Fatal("canceled admission changed occupied slot")
	}
	ctx, cancel = context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := AcquireDownloadRAM(ctx)
		done <- err
	}()
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting admission = %v", err)
	}
	release()
	release, err = AcquireDownloadRAM(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	release()
}
