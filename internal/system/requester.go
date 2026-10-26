package system

import (
	"fmt"
	"net/http"
)

// Requester is implemented by package adapters that make HTTP requests
// with headers of the caller's and hand back the whole response, for
// operations that speak a protocol over HTTPS rather than download one
// file: an OCI registry answers 401 with the token service to ask, and
// wants the token back in a header.
type Requester interface {
	// Do sends a GET or HEAD request whose URL passes CheckFetchURL and
	// returns the response whatever its status, following redirects. The
	// caller closes the body.
	Do(req *http.Request) (*http.Response, error)
}

// CheckRequest accepts what a Requester sends: GET and HEAD requests to
// URLs Fetch would download from.
func CheckRequest(req *http.Request) error {
	if req == nil || req.URL == nil {
		return fmt.Errorf("no request: %w", ErrInvalid)
	}
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		return fmt.Errorf("%s requests aren't made for operations: %w", req.Method, ErrInvalid)
	}
	return CheckFetchURL(req.URL.String())
}
