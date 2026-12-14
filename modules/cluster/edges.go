package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The edge of each server serves what runs there: a site's PHP pool or an
// app's port is on its own server, which only that server's edge reaches.
// The panel's own edge is the core's. The edges of joined servers are
// reached through their agents, one link each, which, like the panel's own
// link, starts a server's edge only once it routes something there, has it
// start at boot from then on and answers the questions it asks, such as
// whether a name may have a certificate, with the panel's answers. Their
// own pages wear the look of the panel's edge's, the server's theme.

// edgeLinks are the links to the edges of joined servers, by server.
type edgeLinks struct {
	mu    sync.Mutex
	links map[store.ID]*edge.Link
	// refused are the looks servers' agents wouldn't pass on to their
	// edges, by server.
	refused map[store.ID]refusedLook
}

// refusedLook is a look a joined server's agent refused to pass on to its
// edge, at the release the server ran, as an agent of a release before the
// edge took looks does.
type refusedLook struct {
	look, release string
}

var _ capabilities.ClusterEdges = (*servers)(nil)

// Edge implements capabilities.ClusterEdges.
func (c *servers) Edge(ctx context.Context, server store.ID) (edge.Router, error) {
	if server == "" {
		if svc := c.m.services(); svc != nil && svc.Edge != nil {
			return svc.Edge, nil
		}
		return nil, ErrHubUnavailable.New("reason", "the panel has no edge")
	}
	if _, err := c.m.agentOf(ctx, server); err != nil {
		return nil, err
	}
	return c.m.edgeLink(server), nil
}

// edgeLink returns the link to a joined server's edge, made the first time
// it is asked for.
func (m *Module) edgeLink(server store.ID) *edge.Link {
	m.edges.mu.Lock()
	defer m.edges.mu.Unlock()
	if l := m.edges.links[server]; l != nil {
		return l
	}
	log := slog.Default()
	if svc := m.services(); svc != nil && svc.Log != nil {
		log = svc.Log
	}
	call := func(ctx context.Context) (agent.Client, error) { return m.agentOf(ctx, server) }
	l := edge.NewLink(context.Background(), edge.LinkOptions{
		Client:    edge.NewAdminClient(agentEdge{agent: call}),
		Responder: edge.DefaultAnswers,
		Running: func(ctx context.Context) (bool, error) {
			c, err := call(ctx)
			if err != nil {
				return false, err
			}
			st, err := agent.UnitStatus.Call(ctx, c, agent.UnitStatusInput{Name: system.EdgeUnit}, agent.CallOptions{})
			return st.Active() || st.ActiveState == "activating", err
		},
		Boot: func(ctx context.Context, start bool) error {
			c, err := call(ctx)
			if err != nil {
				return err
			}
			op := agent.DisableUnits
			if start {
				op = agent.EnableUnits
			}
			_, err = op.Call(ctx, c, agent.UnitsInput{Names: []string{system.EdgeUnit}}, agent.CallOptions{})
			return err
		},
		Look: m.panelLook(),
		Log:  log.With("server", string(server)),
	})
	if m.edges.links == nil {
		m.edges.links = map[store.ID]*edge.Link{}
	}
	m.edges.links[server] = l
	return l
}

// panelLook is the look of the pages of the panel's own edge, which the
// core sets as the server's theme changes, or nil while it set none.
func (m *Module) panelLook() *string {
	svc := m.services()
	if svc == nil {
		return nil
	}
	keeper, ok := svc.Edge.(edge.LookKeeper)
	if !ok {
		return nil
	}
	look, set := keeper.KeptLook()
	if !set {
		return nil
	}
	return &look
}

// followLook passes the look of the panel's edge's pages on to the edges
// of the joined servers that are online. A server's link sends it when it
// changes, at once to an edge that runs and with the first route to one
// that doesn't, and tries again with the next change when it can't. An
// agent that refuses it, as one of a release before the edge took looks
// does, isn't asked again with the same look until its server runs
// another release, so it isn't refused again every minute.
func (m *Module) followLook(ctx context.Context) {
	look := m.panelLook()
	if look == nil {
		return
	}
	m.edges.mu.Lock()
	links := maps.Clone(m.edges.links)
	m.edges.mu.Unlock()
	svc := m.services()
	for _, server := range slices.Sorted(maps.Keys(links)) {
		if on, _ := m.online(server); !on {
			continue
		}
		release := ""
		if svc != nil && svc.Store != nil {
			if s, err := Server.Get(ctx, svc.Store, server); err == nil {
				release = s.Status.Version
			}
		}
		m.edges.mu.Lock()
		refused, ok := m.edges.refused[server]
		m.edges.mu.Unlock()
		if ok && refused.look == *look && refused.release == release {
			continue
		}
		err := links[server].SetLook(ctx, *look)
		m.edges.mu.Lock()
		switch {
		case err == nil:
			delete(m.edges.refused, server)
		case agent.ErrInvalidInput.Is(err):
			if m.edges.refused == nil {
				m.edges.refused = map[store.ID]refusedLook{}
			}
			m.edges.refused[server] = refusedLook{look: *look, release: release}
		}
		m.edges.mu.Unlock()
		if err != nil && svc != nil && svc.Log != nil {
			svc.Log.Warn("dressing a server's edge's pages in the server's theme", "server", server, "error", err)
		}
	}
}

// closeEdges stops answering the questions of the joined servers' edges,
// as the module stops or a server goes; their routes stay.
func (m *Module) closeEdges(servers ...store.ID) {
	m.edges.mu.Lock()
	var closing []*edge.Link
	for id, l := range m.edges.links {
		if len(servers) == 0 || slices.Contains(servers, id) {
			closing = append(closing, l)
			delete(m.edges.links, id)
			delete(m.edges.refused, id)
		}
	}
	m.edges.mu.Unlock()
	for _, l := range closing {
		l.Close()
	}
}

// dropRoutes takes resources' routes off the edge of a server they no
// longer run on, once they moved away from it.
func (m *Module) dropRoutes(ctx context.Context, server store.ID, owners []store.ID) {
	svc := m.services()
	router, err := (&servers{m: m}).Edge(ctx, server)
	if err != nil || router == nil {
		if svc != nil && svc.Log != nil && err != nil {
			svc.Log.Warn("taking moved resources' routes off a server's edge", "server", server, "error", err)
		}
		return
	}
	for _, owner := range owners {
		if err := router.DeleteRoutes(ctx, owner); err != nil && svc != nil && svc.Log != nil {
			svc.Log.Warn("taking a moved resource's routes off a server's edge", "server", server, "resource", owner, "error", err)
		}
	}
}

// pruneEdges takes off the joined servers' edges the routes of what no
// longer runs there, such as a site removed while its server didn't
// answer. An unfinished move's old copy keeps its routes on the server it
// moves from until the move finishes.
func (m *Module) pruneEdges(ctx context.Context) {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return
	}
	m.edges.mu.Lock()
	links := maps.Clone(m.edges.links)
	m.edges.mu.Unlock()
	if len(links) == 0 {
		return
	}
	moving := map[store.ID]store.ID{}
	if moves, _, err := Move.List(ctx, svc.Store, store.Query{Limit: store.MaxLimit}); err == nil {
		for _, mv := range moves {
			if mv.Deleted() || mv.Status.Stage == StageFinished {
				continue
			}
			for _, rid := range mv.Status.Resources {
				moving[rid] = mv.Status.From
			}
		}
	} else {
		return
	}
	for server, l := range links {
		if on, _ := m.online(server); !on {
			continue
		}
		routes, err := l.Routes(ctx)
		if err != nil {
			continue
		}
		var stale []store.ID
		for _, r := range routes {
			owner := r.Owner
			if owner == edge.PanelOwner || slices.Contains(stale, owner) {
				continue
			}
			if from, ok := moving[owner]; ok && from == server {
				continue
			}
			res, err := svc.Store.Get(ctx, owner)
			switch {
			case errors.Is(err, store.ErrNotFound):
			case err != nil:
				continue
			case res.Server == server:
				continue
			}
			stale = append(stale, owner)
		}
		for _, owner := range stale {
			if err := l.DeleteRoutes(ctx, owner); err != nil {
				if svc.Log != nil {
					svc.Log.Warn("taking stale routes off a server's edge", "server", server, "owner", owner, "error", err)
				}
			}
		}
	}
}

// agentEdge carries the requests of an edge's admin client to the edge of
// a joined server, through that server's agent.
type agentEdge struct {
	agent func(ctx context.Context) (agent.Client, error)
}

func (t agentEdge) RoundTrip(req *http.Request) (*http.Response, error) {
	var body json.RawMessage
	if req.Body != nil {
		raw, err := io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil {
			return nil, err
		}
		if len(raw) > 0 {
			body = raw
		}
	}
	ctx := req.Context()
	c, err := t.agent(ctx)
	if err != nil {
		return nil, err
	}
	out, err := agent.EdgeRequest.Call(ctx, c, agent.EdgeRequestInput{Method: req.Method, Path: req.URL.RequestURI(), Body: body}, agent.CallOptions{})
	if err != nil {
		return nil, err
	}
	return &http.Response{
		Status: strconv.Itoa(out.Status) + " " + http.StatusText(out.Status), StatusCode: out.Status,
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header:        http.Header{"Content-Type": {"application/json"}},
		Body:          io.NopCloser(bytes.NewReader(out.Body)),
		ContentLength: int64(len(out.Body)),
		Request:       req,
	}, nil
}
