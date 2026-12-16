// Package stickapi adds to the API what a server that runs from a USB stick
// needs besides its kind's generated operations: the pools its own data
// could go on, the login of whoever administers it, and the encrypted
// copies of the panel's settings.
package stickapi

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/stick"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

func init() {
	api.RegisterExtension(api.Extension{Name: "usb-stick", Operations: register})
	api.RegisterExtension(api.Extension{Name: "usb-stick-copies", Operations: registerCopies})
}

const base = api.Prefix + "/core/usb-stick"

var (
	tags = []string{"USB stick"}
	// PermRead and PermUpdate are the kind's own.
	PermRead   = api.ReadPermission(stick.Kind.Name())
	PermUpdate = auth.KindPermission(stick.Kind.Name(), "update")
)

// service returns the panel's service once the caller may use it so.
func service(ctx context.Context, svc *modules.Services, perm auth.Permission) (*stick.Service, error) {
	if svc == nil || svc.Stick == nil {
		return nil, i18n.ErrUnavailable.New("what", "The USB stick")
	}
	return svc.Stick, api.Authorize(ctx, svc.Authorizer, perm, auth.Target{Scope: store.ServerScope()})
}

type poolsOutput struct {
	Body struct {
		Pools []stick.PoolChoice `json:"pools" doc:"The server's pools, with what speaks against each"`
	}
}

type sparesOutput struct {
	Body struct {
		Sticks []stick.SpareChoice `json:"sticks" doc:"The USB sticks that are plugged in, without the one the server runs from"`
	}
}

type loginInput struct {
	api.KeyedParams
	Body stick.ServerLogin
}

func register(a huma.API, svc *modules.Services) {
	op := huma.Operation{
		OperationID: "listUSBStickPools", Method: http.MethodGet, Path: base + "/pools", Tags: tags, Security: api.Protected,
		Summary: "List the pools the server could keep its data on",
		Description: "On a server that runs from a USB stick, lists its pools as places for the server's own data, which is everything it has to remember: " +
			"whether each can have it, why not, and whether it has hard disks that the data would keep awake. The use_pool action moves the data.",
	}
	api.Describe(&op, api.Info{Kind: stick.Kind.Name(), Operation: "pools", Permission: string(PermRead), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, _ *struct{}) (*poolsOutput, error) {
		s, err := service(ctx, svc, PermRead)
		if err != nil {
			return nil, err
		}
		out := &poolsOutput{}
		out.Body.Pools, err = s.Pools(ctx)
		return out, err
	})

	op = huma.Operation{
		OperationID: "listUSBStickSpares", Method: http.MethodGet, Path: base + "/spares", Tags: tags, Security: api.Protected,
		Summary: "List the USB sticks that could become a spare one",
		Description: "On a server that runs from a USB stick, lists the others that are plugged in: whether each can become a spare stick for this server, why not, and " +
			"what is on it, which goes. The make_spare action makes one.",
	}
	api.Describe(&op, api.Info{Kind: stick.Kind.Name(), Operation: "spares", Permission: string(PermRead), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, _ *struct{}) (*sparesOutput, error) {
		s, err := service(ctx, svc, PermRead)
		if err != nil {
			return nil, err
		}
		out := &sparesOutput{}
		out.Body.Sticks, err = s.Spares(ctx)
		return out, err
	})

	op = huma.Operation{
		OperationID: "setUSBStickLogin", Method: http.MethodPut, Path: base + "/login", Tags: tags, Security: api.Protected,
		Summary: "Set the login that administers the server",
		Description: "On a server that runs from a USB stick, makes the login that administers it over SSH and at its screen, as the installer makes one on a " +
			"server with a system disk, or gives that login another password and other SSH keys. The stick keeps it, so it works when the pool with the " +
			"server's data is missing too. It isn't one of the panel's users.",
		DefaultStatus: http.StatusNoContent,
	}
	api.Describe(&op, api.Info{Kind: stick.Kind.Name(), Operation: "set_login", Permission: string(PermUpdate), Risk: store.RiskHigh, StepUp: true})
	huma.Register(a, op, func(ctx context.Context, in *loginInput) (*struct{}, error) {
		s, err := service(ctx, svc, PermUpdate)
		if err != nil {
			return nil, err
		}
		actor, err := api.Actor(ctx)
		if err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "setUSBStickLogin", in.KeyedParams, func() (*struct{}, error) {
			return &struct{}{}, s.SetLogin(ctx, actor, in.Body, in.DryRun)
		})
	})
}
