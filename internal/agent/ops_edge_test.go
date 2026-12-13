package agent

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The panel reaches the routes, the look of the edge's own pages and the
// questions; the look once couldn't be reached, which kept the pages of
// the cluster's other servers' edges in Racksail's look.
func TestEdgeRequestReachesOnlyRoutesTheLookAndQuestions(t *testing.T) {
	owner := string(store.NewID("site"))
	for _, in := range []EdgeRequestInput{
		{Method: http.MethodGet, Path: "/routes"},
		{Method: http.MethodGet, Path: "/questions?wait=25s"},
		{Method: http.MethodPut, Path: "/routes/" + owner, Body: json.RawMessage(`[]`)},
		{Method: http.MethodPut, Path: "/look", Body: json.RawMessage(`{"errorTemplate":""}`)},
		{Method: http.MethodDelete, Path: "/routes/" + owner},
		{Method: http.MethodPost, Path: "/answers", Body: json.RawMessage(`[]`)},
		{Method: http.MethodPost, Path: "/cache/" + owner + "/purge", Body: json.RawMessage(`{}`)},
		{Method: http.MethodPost, Path: "/access/" + owner, Body: json.RawMessage(`{}`)},
	} {
		if err := in.Validate(); err != nil {
			t.Errorf("%s %s: %v", in.Method, in.Path, err)
		}
	}
	for _, in := range []EdgeRequestInput{
		{Method: http.MethodPut, Path: "/settings", Body: json.RawMessage(`{}`)},
		{Method: http.MethodGet, Path: "/certificates/example.com/export"},
		{Method: http.MethodGet, Path: "/routes/" + owner + "/web/certificate"},
		{Method: http.MethodPost, Path: "/certificates/example.com/renew"},
		{Method: http.MethodPut, Path: "/routes/../settings", Body: json.RawMessage(`{}`)},
		{Method: http.MethodPut, Path: "/routes/not-an-id", Body: json.RawMessage(`[]`)},
		{Method: http.MethodGet, Path: "/routes?all=1"},
		{Method: http.MethodGet, Path: "http://elsewhere/routes"},
		{Method: http.MethodPut, Path: "/routes/" + owner, Body: json.RawMessage(`[`)},
		{Method: http.MethodPatch, Path: "/routes/" + owner},
		{Method: http.MethodDelete, Path: "/look"},
		{Method: http.MethodPut, Path: "/look/" + owner, Body: json.RawMessage(`{}`)},
		{Method: http.MethodPut, Path: "/look?all=1", Body: json.RawMessage(`{}`)},
	} {
		if err := in.Validate(); !errors.Is(err, system.ErrInvalid) {
			t.Errorf("%s %s: got %v, want a refusal", in.Method, in.Path, err)
		}
	}
}

func TestEdgeRequestSetsRoutesOnTheServersEdge(t *testing.T) {
	m, c := newLocal(t)
	ctx := t.Context()
	owner := store.NewID("site")
	set := EdgeRequestInput{Method: http.MethodPut, Path: "/routes/" + string(owner), Body: json.RawMessage(`[{"id":"web","hosts":["blog.example.com"]}]`)}
	if out, err := EdgeRequest.Call(ctx, c, set, CallOptions{Check: true}); err != nil || out.Status != http.StatusNoContent {
		t.Fatalf("check: %+v, %v", out, err)
	}
	if len(m.EdgeRoutes()) != 0 {
		t.Fatal("a check set routes")
	}
	if out, err := EdgeRequest.Call(ctx, c, set, CallOptions{}); err != nil || out.Status != http.StatusNoContent {
		t.Fatalf("set: %+v, %v", out, err)
	}
	out, err := EdgeRequest.Call(ctx, c, EdgeRequestInput{Method: http.MethodGet, Path: "/routes"}, CallOptions{})
	if err != nil || out.Status != http.StatusOK {
		t.Fatalf("list: %+v, %v", out, err)
	}
	var routes []struct {
		ID    string `json:"id"`
		Owner string `json:"owner"`
	}
	if err := json.Unmarshal(out.Body, &routes); err != nil || len(routes) != 1 || routes[0].Owner != string(owner) {
		t.Fatalf("routes = %s, %v", out.Body, err)
	}
	if _, err := EdgeRequest.Call(ctx, c, EdgeRequestInput{Method: http.MethodDelete, Path: "/routes/" + string(owner)}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(m.EdgeRoutes()) != 0 {
		t.Fatalf("routes left: %v", m.EdgeRoutes())
	}
	look := EdgeRequestInput{Method: http.MethodPut, Path: "/look", Body: json.RawMessage(`{"errorTemplate":"<p>Server Brand</p>"}`)}
	if out, err := EdgeRequest.Call(ctx, c, look, CallOptions{Check: true}); err != nil || out.Status != http.StatusNoContent || m.EdgeLook() != "" {
		t.Fatalf("check of the look: %+v, %v, and the edge has %q", out, err, m.EdgeLook())
	}
	if out, err := EdgeRequest.Call(ctx, c, look, CallOptions{}); err != nil || out.Status != http.StatusNoContent || m.EdgeLook() != "<p>Server Brand</p>" {
		t.Fatalf("the look: %+v, %v, and the edge has %q", out, err, m.EdgeLook())
	}
}
