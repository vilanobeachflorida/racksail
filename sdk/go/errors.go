package addon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
)

// Error is a failure the add-on answers with as problem details, which the
// panel shows to whoever made the call. Errors that aren't an *Error answer
// as an internal failure with their message.
type Error struct {
	// Status is the HTTP status of the answer.
	Status int
	// Code is a stable code in the form <add-on>.<snake_case>, such as
	// cloudflare.token_refused; addon.failed when empty.
	Code   string
	Detail string
	Err    error
}

func (e *Error) Error() string { return e.Detail }

// Unwrap returns the error that caused the failure, if any.
func (e *Error) Unwrap() error { return e.Err }

// Failed returns an error for a service the add-on relies on that couldn't
// answer, such as a directory or an outside API that is down.
func Failed(format string, args ...any) error {
	return &Error{Status: http.StatusBadGateway, Code: "addon.failed", Detail: fmt.Sprintf(format, args...)}
}

// Invalid returns an error for settings or input that can't work, such as a
// malformed URL in the provider's settings.
func Invalid(format string, args ...any) error {
	return &Error{Status: http.StatusUnprocessableEntity, Code: "addon.invalid", Detail: fmt.Sprintf(format, args...)}
}

// denial is a validate hook's refusal: not a failure of the hook.
type denial struct{ reason string }

func (d *denial) Error() string { return d.reason }

// Deny refuses the change a validate hook decides on, with a reason the
// person making it is shown. Returning any other error fails the hook,
// which only blocks the change when its failure mode is block.
func Deny(format string, args ...any) error {
	return &denial{reason: fmt.Sprintf(format, args...)}
}

// IsDenial reports whether err is a refusal made with Deny, and returns its
// reason.
func IsDenial(err error) (string, bool) {
	var d *denial
	if errors.As(err, &d) {
		return d.reason, true
	}
	return "", false
}

// problemOf turns an error into problem details.
func problemOf(err error) Problem {
	var e *Error
	if errors.As(err, &e) {
		status, code := e.Status, e.Code
		if status < 400 {
			status = http.StatusInternalServerError
		}
		if code == "" {
			code = "addon.failed"
		}
		return Problem{Title: http.StatusText(status), Status: status, Code: code, Detail: e.Detail}
	}
	return Problem{Title: http.StatusText(http.StatusInternalServerError), Status: http.StatusInternalServerError, Code: "addon.failed", Detail: err.Error()}
}

// writeJSON answers with a JSON body.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// writeProblem answers with problem details.
func writeProblem(w http.ResponseWriter, p Problem) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(p.Status)
	json.NewEncoder(w).Encode(p)
}
