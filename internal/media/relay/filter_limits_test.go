package relay

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/media"
)

// TestFilterInputCapReportsActualAndLimit proves the 16 MiB still-image guard
// is the shared decode bound and that an over-cap input is refused before any
// decode or ffmpeg spawn, naming both the actual size and the cap.
func TestFilterInputCapReportsActualAndLimit(t *testing.T) {
	if MaxFilterInputBytes != media.MaxDecodeBytes || MaxFilterOutputBytes != media.MaxDecodeBytes {
		t.Fatalf("filter caps = %d/%d, want shared decode guard %d",
			MaxFilterInputBytes, MaxFilterOutputBytes, media.MaxDecodeBytes)
	}
	src := make([]byte, MaxFilterInputBytes+1)
	_, err := NewFilterRunner().ApplyFilter(context.Background(), src, PinkGreenVF)
	if err == nil {
		t.Fatal("over-cap filter input accepted")
	}
	var size *media.SizeError
	if !errors.As(err, &size) || size.Size != uint64(len(src)) || size.Cap != int64(MaxFilterInputBytes) {
		t.Fatalf("filter input err = %v, want typed %d over %d", err, len(src), MaxFilterInputBytes)
	}
	for _, want := range []string{strconv.Itoa(MaxFilterInputBytes + 1), strconv.Itoa(MaxFilterInputBytes)} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("filter input error %q missing %q", err, want)
		}
	}
}
