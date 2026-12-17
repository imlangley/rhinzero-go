package rhinapi

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestRhinAPIClientProcessingTimeMetadata(t *testing.T) {
	for _, value := range []string{"1.23s", "", "1s\r\nX-Evil: 1", "1s\x00", "⏱", strings.Repeat("9", 65), " 1s"} {
		c, err := New("https://rhinapi.test", "", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{
				"Content-Type": {"image/png"}, "X-Rhin-Processing-Time": {value},
			}, Body: io.NopCloser(strings.NewReader("fixture"))}, nil
		})})
		if err != nil {
			t.Fatal(err)
		}
		_, meta, err := c.GetBinary(context.Background(), "/v1/ai/image-edit", nil, 32)
		if err != nil {
			t.Fatal(err)
		}
		want := ""
		if value == "1.23s" {
			want = value
		}
		if meta.ProcessingTime != want || meta.LatencyMS != 0 {
			t.Fatalf("value=%q metadata=%+v, want processing=%q and no invented latency", value, meta, want)
		}
	}
}
