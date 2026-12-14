package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// EdgeRequestInput is one request to the edge's admin API.
type EdgeRequestInput struct {
	Method string `json:"method" enum:"GET,PUT,POST,DELETE" doc:"The request's method"`
	// Path is the admin API's path with its query, such as
	// /routes/site_01h... or /questions?wait=25s.
	Path string          `json:"path" doc:"The admin API's path, with its query" example:"/routes"`
	Body json.RawMessage `json:"body,omitempty" doc:"The request's JSON body"`
}

// EdgeAnswer is what the edge answered.
type EdgeAnswer struct {
	Status int             `json:"status" doc:"The answer's HTTP status"`
	Body   json.RawMessage `json:"body,omitempty" doc:"The answer's JSON body"`
}

// Validate implements Input. Only the parts of the admin API that serve
// routes, dress the edge's own pages and answer the edge's questions may
// be reached: the edge's settings and the certificates and keys it keeps
// can't be.
func (in EdgeRequestInput) Validate() error {
	u, err := url.Parse(in.Path)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Fragment != "" || !strings.HasPrefix(u.Path, "/") {
		return fmt.Errorf("edge path %q: %w", in.Path, system.ErrInvalid)
	}
	if len(in.Body) > 0 && !json.Valid(in.Body) {
		return fmt.Errorf("the body of %s %s isn't JSON: %w", in.Method, u.Path, system.ErrInvalid)
	}
	if u.RawQuery != "" && !(in.Method == http.MethodGet && u.Path == "/questions") {
		return fmt.Errorf("edge path %q takes no query: %w", in.Path, system.ErrInvalid)
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	owner := func(i int) bool { return len(parts) > i && store.ID(parts[i]).Valid() }
	ok := false
	switch in.Method {
	case http.MethodGet:
		ok = len(parts) == 1 && (parts[0] == "health" || parts[0] == "routes" || parts[0] == "questions" ||
			parts[0] == "certificates" || parts[0] == "traffic" || parts[0] == "activity")
	case http.MethodPut, http.MethodDelete:
		ok = (len(parts) == 2 && parts[0] == "routes" && owner(1)) ||
			(in.Method == http.MethodPut && len(parts) == 1 && parts[0] == "look")
	case http.MethodPost:
		ok = (len(parts) == 1 && parts[0] == "answers") ||
			(len(parts) == 3 && parts[0] == "cache" && owner(1) && parts[2] == "purge") ||
			(len(parts) == 2 && parts[0] == "access" && owner(1))
	}
	if !ok {
		return fmt.Errorf("the agent doesn't pass %s %s on to the edge: %w", in.Method, u.Path, system.ErrInvalid)
	}
	return nil
}

// EdgeRequest passes one request to the server's edge, which serves the
// sites and apps that run on it.
var EdgeRequest = Register(Def[EdgeRequestInput, EdgeAnswer]{
	Name:    "EdgeRequest",
	Summary: "Send a request to the edge",
	Description: "Sends one request to the admin API of the server's edge, on its socket, and returns the answer unchanged; " +
		"systemd starts the edge on the first request. The panel of a cluster sets the routes of what runs on another server " +
		"on that server's edge this way, dresses the edge's own pages in the server's theme and answers the questions the edge asks. " +
		"Only the routing table, the look of the edge's own pages, the questions and answers, the cache, the access logs and " +
		"what the edge reports may be reached, never its settings or the keys it keeps. The edge checks every route and look it is given.",
	Sensitive: true,
	Effects: func(in EdgeRequestInput) []system.Effect {
		if in.Method != http.MethodPut && in.Method != http.MethodDelete {
			return nil
		}
		action := "write"
		if in.Method == http.MethodDelete {
			action = "delete"
		}
		return []system.Effect{{Type: system.EffectService, Action: action, Target: "racksail-edge " + in.Path}}
	},
	Run: func(ctx context.Context, env *Env, in EdgeRequestInput) (EdgeAnswer, error) {
		if env.Check && in.Method != http.MethodGet {
			return EdgeAnswer{Status: http.StatusNoContent}, nil
		}
		var body []byte
		if len(in.Body) > 0 {
			body = in.Body
		}
		status, answer, err := env.System.Edge.Request(ctx, in.Method, in.Path, body)
		if err != nil {
			return EdgeAnswer{}, err
		}
		out := EdgeAnswer{Status: status}
		if len(answer) > 0 && json.Valid(answer) {
			out.Body = answer
		}
		return out, nil
	},
})
