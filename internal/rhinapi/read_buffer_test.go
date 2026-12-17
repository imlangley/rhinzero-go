package rhinapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
)

func TestReadBoundedContentLengthAndOverflow(t *testing.T) {
	payload := []byte{0x00, 0x01, 's', 'y', 'n', 0xff}
	cases := []struct {
		name          string
		contentLength int64
		maxBytes      int64
		want          []byte
		wantTooLarge  bool
	}{
		{"truthful_length", int64(len(payload)), 64, payload, false},
		{"truthful_exact_max", int64(len(payload)), int64(len(payload)), payload, false},
		{"unknown_negative_length", -1, 64, payload, false},
		{"unknown_zero_length", 0, 64, payload, false},
		{"falsely_small_length", 2, 64, payload, false},
		{"falsely_large_length", 1 << 40, 64, payload, false},
		{"falsely_large_over_eager_cap", 1 << 40, 1 << 20, payload, false},
		{"overflow_truthful", int64(len(payload)), int64(len(payload)) - 1, nil, true},
		{"overflow_unknown", -1, int64(len(payload)) - 1, nil, true},
		{"overflow_falsely_small", 2, int64(len(payload)) - 1, nil, true},
		{"overflow_falsely_large", 1 << 40, int64(len(payload)) - 1, nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, tooLarge, err := readBounded(bytes.NewReader(payload), tc.maxBytes, tc.contentLength)
			if err != nil {
				t.Fatalf("readBounded err = %v, want nil", err)
			}
			if tooLarge != tc.wantTooLarge {
				t.Fatalf("tooLarge = %t, want %t", tooLarge, tc.wantTooLarge)
			}
			if tc.wantTooLarge {
				if got != nil {
					t.Fatalf("overflow returned %d bytes, want nil", len(got))
				}
				return
			}
			if !bytes.Equal(got, tc.want) {
				t.Fatalf("bytes = %x, want %x", got, tc.want)
			}
		})
	}
}

func TestReadBoundedPreservesReadError(t *testing.T) {
	payload := []byte{0x00, 0x01, 's', 'y', 'n', 0xff}
	cases := []struct {
		name string
		err  error
	}{
		{"truncated", io.ErrUnexpectedEOF},
		{"read_error", errors.New("synthetic read failure")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, tooLarge, err := readBounded(
				&failingReader{data: append([]byte(nil), payload...), err: tc.err},
				64, int64(len(payload))+4,
			)
			if !errors.Is(err, tc.err) {
				t.Fatalf("err = %v, want cause %v", err, tc.err)
			}
			if tooLarge || got != nil {
				t.Fatalf("error path returned tooLarge=%t data=%x, want false/nil", tooLarge, got)
			}
		})
	}
}

func TestRhinAPIClientReadBufferContentLength(t *testing.T) {
	payload := []byte{0x00, 0x01, 's', 'y', 'n', 0xff}
	cases := []struct {
		name          string
		contentLength int64
		maxBytes      int64
		wantTooLarge  bool
	}{
		{"truthful", int64(len(payload)), 64, false},
		{"unknown_negative", -1, 64, false},
		{"unknown_zero", 0, 64, false},
		{"falsely_small", 2, 64, false},
		{"falsely_large", 1 << 40, 64, false},
		{"overflow_truthful", int64(len(payload)), int64(len(payload)) - 1, true},
		{"overflow_falsely_small", 2, int64(len(payload)) - 1, true},
		{"overflow_falsely_large", 1 << 40, int64(len(payload)) - 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, err := New("https://rhinapi.test", "", &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        http.Header{"Content-Type": {"application/octet-stream"}},
					Body:          io.NopCloser(bytes.NewReader(payload)),
					ContentLength: tc.contentLength,
					Request:       r,
				}, nil
			})})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			media, _, err := client.GetBinary(context.Background(), "/v1/ai/image", nil, tc.maxBytes)
			if tc.wantTooLarge {
				var apiErr *Error
				if !errors.As(err, &apiErr) || apiErr.Code != "response_too_large" {
					t.Fatalf("err = %v, want response_too_large", err)
				}
				if len(media.Data) != 0 {
					t.Fatalf("overflow returned %d bytes, want empty media", len(media.Data))
				}
				return
			}
			if err != nil {
				t.Fatalf("GetBinary err = %v, want nil", err)
			}
			if media.ContentType != "application/octet-stream" || !bytes.Equal(media.Data, payload) {
				t.Fatalf("media = (%x, %q), want payload %x", media.Data, media.ContentType, payload)
			}
		})
	}
}
