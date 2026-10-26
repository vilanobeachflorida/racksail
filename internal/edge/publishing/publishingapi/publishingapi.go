// Package publishingapi adds to the API the route where the browser comes
// to sign in to a web interface published with the panel's sign-in in
// front. It answers the browser with redirects and short pages rather than
// JSON, so it is a route of its own rather than an operation, signed in as
// the API's routes are: by the panel's session.
package publishingapi

import (
	"net/http"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/edge/publishing"
	"github.com/vilanobeachflorida/racksail/internal/modules"
)

func init() {
	api.RegisterExtension(api.Extension{
		Name: "edge", Reserved: []string{"edge"},
		Routes: map[string]func(svc *modules.Services) http.Handler{
			"GET " + publishing.StartPath: signIn,
		},
	})
}

// signIn is the panel's publishing's, when the panel has it.
func signIn(svc *modules.Services) http.Handler {
	if svc == nil || svc.Publishing == nil {
		return http.NotFoundHandler()
	}
	return svc.Publishing.SignIn()
}
