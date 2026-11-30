package containers

import (
	"context"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// In a cluster an account's apps and stacks run in its own engine on the
// server the account runs on, and the server's own in the engine of the
// panel's own server: what reads or acts on their containers outside a
// reconcile reaches the agent of the server they run on.

// agentOn is the agent of a server: the panel's own for "", and a joined
// server's through the cluster.
func (s serviceSet) agentOn(ctx context.Context, server store.ID) (agent.Client, error) {
	return capabilities.AgentOf(ctx, s.caps, s.agent, server)
}

// engineServer is the server an owner's engine runs on: the account's for
// an account's own engine, and the panel's own for the server's.
func engineServer(ctx context.Context, rd store.Reader, scope store.Scope) store.ID {
	if scope.Level != store.ScopeAccount {
		return ""
	}
	r, err := rd.Get(ctx, scope.ID)
	if err != nil {
		return ""
	}
	return r.Server
}

// placedEngine is an engine in use with the server it runs on.
type placedEngine struct {
	system.EngineRef
	Server store.ID
}

// placedEngines are the engines apps, stacks and networks run in, with the
// servers they run on.
func placedEngines(ctx context.Context, rd store.Reader) ([]placedEngine, error) {
	seen := map[string]bool{}
	var out []placedEngine
	add := func(scope store.Scope) error {
		e, err := engineOf(ctx, rd, scope)
		if err != nil {
			if store.ErrNotFound.Is(err) {
				return nil
			}
			return err
		}
		p := placedEngine{EngineRef: e, Server: engineServer(ctx, rd, scope)}
		if key := string(p.Server) + "/" + e.String(); !seen[key] {
			seen[key] = true
			out = append(out, p)
		}
		return nil
	}
	for _, kind := range []string{AppKind.Name(), StackKind.Name(), NetworkKind.Name()} {
		q := store.Query{Kind: kind, Limit: store.MaxLimit}
		for {
			page, err := rd.List(ctx, q)
			if err != nil {
				return nil, err
			}
			for _, r := range page.Items {
				if !r.Deleted() {
					if err := add(r.Scope); err != nil {
						return nil, err
					}
				}
			}
			if page.Next == "" {
				break
			}
			q.Cursor = page.Next
		}
	}
	return out, nil
}
