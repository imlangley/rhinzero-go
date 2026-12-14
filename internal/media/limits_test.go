package media

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestMediaLimits(t *testing.T) {
	if MaxInlineImageAudioBytes != 100_000_000 || MaxInlineVideoBytes != 100_000_000 || MaxDocumentBytes != 2_000_000_000 || MaxStatusVideoSeconds != 90 {
		t.Fatal("chat limits drifted")
	}
	for _, limit := range []int64{3, StreamThresholdBytes + 1} {
		for _, delta := range []int64{0, 1} {
			src := strings.NewReader(strings.Repeat("x", int(limit+delta)))
			b, err := ReadBounded(context.Background(), src, limit)
			if delta == 0 && (err != nil || int64(len(b)) != limit) {
				t.Fatalf("read %d: %d %v", limit, len(b), err)
			}
			var size *SizeError
			if delta > 0 && (b != nil || !errors.As(err, &size) || size.Size != uint64(limit+1) || size.Cap != limit || !size.Minimum) {
				t.Fatalf("overflow %d: %v", limit, err)
			}
		}
	}
}

func TestMediaPayloadNested(t *testing.T) {
	ctx, release, err := AcquirePayload(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	inner, err := AcquireDownloadRAM(ctx)
	if err != nil {
		t.Fatal(err)
	}
	inner()
	if len(downloadRAM) != 1 {
		t.Fatal("nested release relinquished parent admission")
	}
}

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
