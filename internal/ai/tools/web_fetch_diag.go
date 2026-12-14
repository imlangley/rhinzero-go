package tools

// web_fetch_diag.go — typed, sanitized web_fetch failure metadata for the
// ai_tool_call log line and the owner diagnostic ring. Only a fixed class and
// an HTTP status leave the tool: never a URL, body, header or error text.

import (
	"context"
	"errors"
	"fmt"
)

// The fixed fetch classes. A class is set where the failure is known; it is
// never derived from error text, a URL or a response body.
const (
	fetchClassInvalidArgs = "invalid_args"
	fetchClassConfig      = "config"
	fetchClassBlocked     = "blocked"
	fetchClassGatewayHTTP = "gateway_http"
	fetchClassGatewayResp = "gateway_response"
	fetchClassGatewayNet  = "gateway_transport"
	fetchClassDirect      = "direct"
	fetchClassDirectHTTP  = "direct_http"
	fetchClassTimeout     = "timeout"
	fetchClassCanceled    = "canceled"
	fetchClassJikan       = "jikan"
)

// fetchClasses is the sink allowlist; an unknown class is dropped, not stored.
var fetchClasses = map[string]bool{
	fetchClassInvalidArgs: true, fetchClassConfig: true, fetchClassBlocked: true,
	fetchClassGatewayHTTP: true, fetchClassGatewayResp: true, fetchClassGatewayNet: true,
	fetchClassDirect: true, fetchClassDirectHTTP: true, fetchClassTimeout: true,
	fetchClassCanceled: true, fetchClassJikan: true,
}

// fetchFailure tags a web_fetch error with its diagnostic class without
// changing the model-visible message or the errors.Is/As chain.
type fetchFailure struct {
	class  string
	status int
	err    error
}

func (f *fetchFailure) Error() string { return f.err.Error() }
func (f *fetchFailure) Unwrap() error { return f.err }

// fetchFail wraps err; a status outside 100..599 is dropped, never stored.
func fetchFail(class string, status int, err error) error {
	if err == nil {
		return nil
	}
	if status < 100 || status > 599 {
		status = 0
	}
	return &fetchFailure{class: class, status: status, err: err}
}

// fetchFailureFields returns only the OUTERMOST valid class/status, so a
// wrapping timeout is reported as the cause closest to the caller rather than
// the inner gateway fault it replaced.
func fetchFailureFields(err error) (string, int) {
	var f *fetchFailure
	if !errors.As(err, &f) {
		return "", 0
	}
	return SafeFetchMetadata(f.class, f.status)
}

// SafeFetchMetadata is the single sink bound: an unknown class is dropped and a
// status outside 100..599 is never stored.
func SafeFetchMetadata(class string, status int) (string, int) {
	if !fetchClasses[class] {
		return "", 0
	}
	if status < 100 || status > 599 {
		return class, 0
	}
	return class, status
}

// ctxFailureClass names a caller cancellation apart from an elapsed deadline;
// it reads the typed cause, never the message.
func ctxFailureClass(err error) string {
	if errors.Is(err, context.Canceled) {
		return fetchClassCanceled
	}
	return fetchClassTimeout
}

// httpStatusError carries a direct-fetch non-2xx status while keeping the
// message identical, so the origin status is never lost in the wrapper.
type httpStatusError struct {
	code int
}

func (e *httpStatusError) Error() string { return fmt.Sprintf("tools: HTTP %d", e.code) }
