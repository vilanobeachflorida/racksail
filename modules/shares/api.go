package shares

import (
	"context"
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

var tags = []string{"Shares"}

// Pool is a storage pool a new share can keep its data in, as those who
// make shares see it.
type Pool struct {
	ID        store.ID `json:"id" doc:"The pool's ID"`
	Name      string   `json:"name" doc:"The pool's name" example:"tank"`
	Type      string   `json:"type" enum:"btrfs,zfs,mdadm,parity" doc:"How the pool keeps its data"`
	SizeBytes int64    `json:"sizeBytes" doc:"The pool's usable size, in bytes"`
	FreeBytes int64    `json:"freeBytes" doc:"The space left in it, in bytes"`
	Default   bool     `json:"default,omitempty" doc:"Whether shares go in it when they name no pool"`
	// Snapshots and Quotas say what a share in it can have.
	Snapshots bool `json:"snapshots" doc:"Whether shares in it can take snapshots, which Windows shows as previous versions"`
	Quotas    bool `json:"quotas" doc:"Whether shares in it can have a quota"`
	Healthy   bool `json:"healthy" doc:"Whether the pool and its disks are healthy"`
	// ReadOnly pools take no new volumes, so a share made in one is made
	// of a folder already there, and is read-only too.
	ReadOnly bool `json:"readOnly,omitempty" doc:"Whether the pool is read-only, so a share can be made in it only of a folder already there, and stays read-only until the pool is writable"`
}

type sharePoolsInput struct {
	Account store.ID `query:"account" doc:"The account the share is for; the server's own shares when left out"`
}

type sharePoolsOutput struct {
	Body struct {
		Pools []Pool `json:"pools" doc:"The pools, the default first"`
		// Available is false while nothing provides storage pools, as when
		// the storage module has none to offer.
		Available bool `json:"available" doc:"Whether the storage module offers pools at all"`
	}
}

// RegisterAPI implements modules.APIProvider.
func (m *Module) RegisterAPI(a huma.API, svc *modules.Services) {
	m.use(svc)
	op := huma.Operation{
		OperationID: "listSharesPools", Method: http.MethodGet, Path: api.Prefix + "/shares/pools", Tags: tags, Security: api.Protected,
		Summary: "List the pools new shares can go in",
		Description: "Lists the storage pools a new share can keep its data in, the default one first, with the space left in each and " +
			"whether shares in it can have quotas and snapshots. Anyone who may make shares for the account or the server may list them.",
	}
	permission := auth.KindPermission(Share.Name(), "create")
	api.Describe(&op, api.Info{Kind: Share.Name(), Operation: "pools", Permission: string(permission), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *sharePoolsInput) (*sharePoolsOutput, error) {
		scope := store.ServerScope()
		if in.Account != "" {
			scope = store.AccountScope(in.Account)
		}
		if err := api.Authorize(ctx, svc.Authorizer, permission, auth.Target{Scope: scope}); err != nil {
			return nil, err
		}
		out := &sharePoolsOutput{}
		out.Body.Pools = []Pool{}
		storage, err := capabilities.Storage.Get(svc.Capabilities)
		if err != nil {
			if unavailable(err) {
				return out, nil
			}
			return nil, err
		}
		pools, err := storage.Pools(ctx, svc.Store)
		if err != nil {
			return nil, err
		}
		out.Body.Available = true
		for _, p := range pools {
			out.Body.Pools = append(out.Body.Pools, Pool{
				ID: p.ID, Name: p.Name, Type: p.Type, SizeBytes: p.SizeBytes, FreeBytes: p.FreeBytes, Default: p.Default,
				Snapshots: p.Snapshots, Quotas: p.Quotas, Healthy: p.Healthy, ReadOnly: p.ReadOnly,
			})
		}
		slices.SortStableFunc(out.Body.Pools, func(a, b Pool) int {
			switch {
			case a.Default == b.Default:
				return 0
			case a.Default:
				return -1
			}
			return 1
		})
		return out, nil
	})
}
