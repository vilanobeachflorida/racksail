package sim

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// simEdge answers the part of the edge's admin API that the panel of a
// cluster uses on another server: each owner's routes, kept as they were
// given, the look of the edge's own pages, and no questions, since the
// simulated edge obtains no certificates.
type simEdge struct{ m *Machine }

func (e simEdge) Request(ctx context.Context, method, target string, body []byte) (int, []byte, error) {
	u, err := url.Parse(target)
	if err != nil || !strings.HasPrefix(u.Path, "/") {
		return 0, nil, invalid("edge request %q", target)
	}
	if method == http.MethodGet && u.Path == "/questions" {
		// A long poll: nothing is ever asked, so it waits it out.
		wait := 25 * time.Second
		if d, err := time.ParseDuration(u.Query().Get("wait")); err == nil {
			wait = d
		}
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return 0, nil, ctx.Err()
		case <-t.C:
		}
		return http.StatusOK, []byte("[]"), nil
	}
	m := e.m
	if err := m.lock(ctx); err != nil {
		return 0, nil, err
	}
	defer m.mu.Unlock()
	owner, ownerPath := strings.CutPrefix(u.Path, "/routes/")
	switch {
	case method == http.MethodGet && u.Path == "/routes":
		all := []json.RawMessage{}
		for _, o := range slices.Sorted(maps.Keys(m.edgeRoutes)) {
			all = append(all, m.edgeRoutes[o]...)
		}
		return edgeAnswer(http.StatusOK, all)
	case method == http.MethodPut && ownerPath && owner != "" && !strings.Contains(owner, "/"):
		var routes []map[string]any
		if err := json.Unmarshal(body, &routes); err != nil {
			return edgeAnswer(http.StatusBadRequest, map[string]string{"error": err.Error()})
		}
		if err := m.record("edge", "set-routes", owner); err != nil {
			return 0, nil, err
		}
		if m.edgeRoutes == nil {
			m.edgeRoutes = map[string][]json.RawMessage{}
		}
		kept := make([]json.RawMessage, 0, len(routes))
		for _, r := range routes {
			r["owner"] = owner
			raw, err := json.Marshal(r)
			if err != nil {
				return 0, nil, err
			}
			kept = append(kept, raw)
		}
		if len(kept) == 0 {
			delete(m.edgeRoutes, owner)
		} else {
			m.edgeRoutes[owner] = kept
		}
		return http.StatusNoContent, nil, nil
	case method == http.MethodDelete && ownerPath && owner != "" && !strings.Contains(owner, "/"):
		if err := m.record("edge", "delete-routes", owner); err != nil {
			return 0, nil, err
		}
		delete(m.edgeRoutes, owner)
		return http.StatusNoContent, nil, nil
	case method == http.MethodPut && u.Path == "/look":
		var look struct {
			ErrorTemplate string `json:"errorTemplate"`
		}
		if err := json.Unmarshal(body, &look); err != nil {
			return edgeAnswer(http.StatusBadRequest, map[string]string{"error": err.Error()})
		}
		if err := m.record("edge", "set-look", "look"); err != nil {
			return 0, nil, err
		}
		m.edgeLook = look.ErrorTemplate
		return http.StatusNoContent, nil, nil
	case method == http.MethodPost && u.Path == "/answers":
		return http.StatusNoContent, nil, nil
	case method == http.MethodGet && u.Path == "/health":
		return edgeAnswer(http.StatusOK, map[string]any{})
	case method == http.MethodGet && (u.Path == "/certificates" || u.Path == "/activity"):
		return edgeAnswer(http.StatusOK, []any{})
	case method == http.MethodGet && u.Path == "/traffic":
		return edgeAnswer(http.StatusOK, map[string]any{"owners": []any{}})
	case method == http.MethodPost && strings.HasPrefix(u.Path, "/cache/") && strings.HasSuffix(u.Path, "/purge"):
		return edgeAnswer(http.StatusOK, map[string]int{"purged": 0})
	case method == http.MethodPost && strings.HasPrefix(u.Path, "/access/"):
		return edgeAnswer(http.StatusOK, []any{})
	}
	return edgeAnswer(http.StatusNotFound, map[string]string{"error": "the simulated edge doesn't answer " + method + " " + u.Path})
}

func edgeAnswer(status int, v any) (int, []byte, error) {
	raw, err := json.Marshal(v)
	return status, raw, err
}

// EdgeLook returns the look the panel set for the machine's edge's own
// pages, empty for Racksail's.
func (m *Machine) EdgeLook() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.edgeLook
}

// EdgeRoutes returns the routes the machine's edge serves, by owner, as
// they were given.
func (m *Machine) EdgeRoutes() map[string][]json.RawMessage {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string][]json.RawMessage, len(m.edgeRoutes))
	for owner, routes := range m.edgeRoutes {
		out[owner] = slices.Clone(routes)
	}
	return out
}
