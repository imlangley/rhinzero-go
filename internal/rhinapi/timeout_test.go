package rhinapi

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestRhinAPIClientVideoTimeoutKeepsCallerBudget(t *testing.T) {
	for _, tc := range []struct {
		name    string
		route   string
		httpCap time.Duration
		ctxCap  time.Duration
		want    time.Duration
		style   string
	}{
		{"ordinary", "/v1/ai/tts", 0, 0, 75 * time.Second, ""},
		{"video enhance", "/v1/ai/video-enhance", 0, 0, 12 * time.Minute, ""},
		{"video compress", "/v1/ai/video-compress", 0, 0, 5 * time.Minute, ""},
		{"image enhance", "/v1/ai/image-edit", 0, 0, 190 * time.Second, "enhance"},
		{"image edit", "/v1/ai/image-edit", 0, 0, 190 * time.Second, "edit"},
		{"image removebg", "/v1/ai/image-edit", 0, 0, 190 * time.Second, "removebg"},
		{"image generation", "/v1/ai/image", 0, 0, 75 * time.Second, "auto"},
		{"explicit http timeout", "/v1/ai/video-enhance", 3 * time.Second, 0, 3 * time.Second, ""},
		{"shorter caller", "/v1/ai/video-enhance", 0, 10 * time.Second, 10 * time.Second, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &http.Client{Timeout: tc.httpCap, Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				deadline, ok := r.Context().Deadline()
				left := time.Until(deadline)
				if !ok || left > tc.want || left < tc.want-time.Second {
					t.Errorf("request deadline left=%v present=%t, want %v", left, ok, tc.want)
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"video/mp4"}}, Body: io.NopCloser(strings.NewReader("fixture"))}, nil
			})}
			c, err := New("https://rhinapi.test", "", h)
			if err != nil {
				t.Fatal(err)
			}
			originalTimeout := c.http.Timeout
			ctx := context.Background()
			if tc.ctxCap > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.ctxCap)
				defer cancel()
			}
			params := url.Values{"style": {tc.style}}
			if _, _, err := c.PostBinary(ctx, tc.route, params, []byte("input"), 32, 32); err != nil {
				t.Fatal(err)
			}
			if h.Timeout != tc.httpCap || c.http.Timeout != originalTimeout {
				t.Fatal("request mutated a shared client timeout")
			}
		})
	}
}
