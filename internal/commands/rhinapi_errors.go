// rhinapi_errors.go - one honest user-facing failure note for every RhinAPI
// command family. The typed cause stays wrapped for logs/errors.Is while the
// reply names the real failure class (upload, provider down, unsupported,
// rate limit) and the dispatcher keeps the truthful credit/refund sentence.
package commands

import (
	"context"
	"errors"
	"html"
	"net/http"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/media"
	"github.com/imlangley/rhinzero-go/internal/rhinapi"
)

// Persona failure lines keep plain-command errors in the same casual voice as
// .rhin; internal causes stay in logs, never in the user-facing note.
const (
	personaOutageNote      = "otak gua lagi ga nyambung, coba lagi bentar ya."
	personaBusyNote        = "lagi rame banget nih, coba lagi bentar ya."
	personaUnsupportedNote = "yang ini belum bisa gua lakuin, maaf ya."
	personaBadInputNote    = "permintaannya ga kebaca nih, coba cek lagi ya."
	personaNotFoundNote    = "gua belum bisa memastikan datanya. cek ejaan atau ID-nya, lalu coba lagi nanti ya."
	personaNoDataNote      = "datanya lagi ga beres nih, coba lagi bentar ya."
	personaUploadNote      = "upload medianya gagal nih, coba lagi bentar ya."
	personaTooLargeNote    = "filenya kegedean buat diproses, coba yang lebih kecil ya."
	personaBadFormatNote   = "format filenya ga didukung, coba file lain ya."
)

// providerFailureNote turns a provider/transport error into the same in-persona
// failure note .rhin uses: no HTTP status, provider name or hidden-detail
// wording reaches the user, while the typed cause stays wrapped for logs and
// errors.Is/As. Usage, size and canceled causes are left untouched so the
// dispatcher precedence never regresses.
func providerFailureNote(err error) error {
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
	message := personaOutageNote
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "429") || strings.Contains(lower, "too many requests") || strings.Contains(lower, "rate limit") {
		message = personaBusyNote
	}
	var apiErr *rhinapi.Error
	if errors.As(err, &apiErr) {
		switch {
		case apiErr.Status == 429 || apiErr.Code == "rate_limited":
			message = personaBusyNote
		case apiErr.Code == "unsupported_capability" || apiErr.Code == "unsupported":
			message = personaUnsupportedNote
		case apiErr.Status == 400:
			message = personaBadInputNote
		case rejectedFileNote(apiErr) != "":
			message = rejectedFileNote(apiErr)
		case apiErr.Status == 404 || apiErr.Code == "not_found":
			message = personaNotFoundNote
		case apiErr.Code == "upstream_invalid":
			message = personaNoDataNote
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
	message := personaUploadNote
	var apiErr *rhinapi.Error
	if errors.As(err, &apiErr) && rejectedFileNote(apiErr) != "" {
		message = rejectedFileNote(apiErr)
	}
	return &dispatch.FailureNote{Note: message, Err: err, ExplainNoop: true}
}

// rejectedFileNote names a file the service refused, where retrying the same
// file cannot help; "" for every other status.
func rejectedFileNote(err *rhinapi.Error) string {
	switch err.Status {
	case http.StatusRequestEntityTooLarge:
		return personaTooLargeNote
	case http.StatusUnsupportedMediaType:
		return personaBadFormatNote
	}
	return ""
}

// decodeProviderText turns HTML entities from upstream text into display text
// (`&#039;`, `&#x1f50e;`, ...). It never rewrites anything else.
func decodeProviderText(value string) string {
	if value == "" || !strings.Contains(value, "&") {
		return value
	}
	return html.UnescapeString(value)
}
