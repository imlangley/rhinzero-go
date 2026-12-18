// rhinapi_errors.go - one honest user-facing failure note for every RhinAPI
// command family. The typed cause stays wrapped for logs/errors.Is while the
// reply names the real failure class (upload, provider down, unsupported,
// rate limit) and the dispatcher keeps the truthful credit/refund sentence.
package commands

import (
	"context"
	"errors"
	"html"
	"strconv"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

// providerFailureNote turns a provider/transport error into a safe FailureNote.
// Usage errors, size errors and already-authored notes are left untouched so
// the dispatcher's existing refund/hint precedence never regresses.
func providerFailureNote(subject string, err error) error {
	if err == nil {
		return nil
	}
	var usage *dispatch.UsageError
	if errors.As(err, &usage) {
		return err
	}
	var note *dispatch.FailureNote
	if errors.As(err, &note) {
		return err
	}
	var size *media.SizeError
	if errors.As(err, &size) {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if strings.TrimSpace(subject) == "" {
		subject = "permintaan"
	}
	message := subject + " gagal: layanan sedang bermasalah, coba lagi nanti."
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "timeout") || strings.Contains(lower, "deadline exceeded") {
		message = subject + " gagal: koneksi ke layanan timeout, coba lagi nanti."
	} else if strings.Contains(lower, "429") || strings.Contains(lower, "too many requests") || strings.Contains(lower, "rate limit") {
		message = subject + " gagal: layanan sedang membatasi permintaan, coba lagi sebentar."
	}
	var apiErr *rhinapi.Error
	if errors.As(err, &apiErr) {
		switch {
		case apiErr.Status == 429 || apiErr.Code == "rate_limited":
			message = subject + " gagal: layanan sedang membatasi permintaan, coba lagi sebentar."
		case apiErr.Code == "unsupported_capability" || apiErr.Code == "unsupported":
			message = subject + " gagal: fitur ini belum didukung layanan."
		case apiErr.Status == 400:
			message = subject + " gagal: permintaan ditolak layanan (parameter atau format tidak didukung)."
		case apiErr.Status == 404 || apiErr.Code == "not_found":
			message = subject + " gagal: data tidak ditemukan di layanan."
		case apiErr.Code == "upstream_invalid":
			message = subject + " gagal: data dari sumber belum tersedia atau tidak sesuai, coba lagi nanti."
		case apiErr.Status >= 500:
			message = subject + " gagal: layanan sedang bermasalah (HTTP " + strconv.Itoa(apiErr.Status) + "), coba lagi nanti."
		case apiErr.Status == 0:
			message = subject + " gagal: layanan tidak bisa dihubungi, coba lagi nanti."
		}
	}
	return &dispatch.FailureNote{Note: message, Err: err, ExplainNoop: true}
}

// rhinapiErrorCodeIs reports whether err wraps a typed RhinAPI error with code.
func rhinapiErrorCodeIs(err error, code string) bool {
	var apiErr *rhinapi.Error
	return errors.As(err, &apiErr) && apiErr.Code == code
}

// uploadFailureNote is the tools.tourl variant: name the upload phase so the
// user does not mistake an upload-host outage for a bad photo/video.
func uploadFailureNote(err error) error {
	if err == nil {
		return nil
	}
	var usage *dispatch.UsageError
	if errors.As(err, &usage) {
		return err
	}
	var note *dispatch.FailureNote
	if errors.As(err, &note) {
		return err
	}
	var size *media.SizeError
	if errors.As(err, &size) {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	message := "upload media gagal: layanan penyimpanan sementara sedang bermasalah, coba lagi nanti."
	var apiErr *rhinapi.Error
	if errors.As(err, &apiErr) && apiErr.Status >= 400 {
		message = "upload media gagal: layanan penyimpanan sementara sedang bermasalah (HTTP " + strconv.Itoa(apiErr.Status) + "), coba lagi nanti."
	}
	return &dispatch.FailureNote{Note: message, Err: err, ExplainNoop: true}
}

// decodeProviderText turns HTML entities from upstream text into display text
// (`&#039;`, `&#x1f50e;`, ...). It never rewrites anything else.
func decodeProviderText(value string) string {
	if value == "" || !strings.Contains(value, "&") {
		return value
	}
	return html.UnescapeString(value)
}
