package builder

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

type offersInput struct {
	Account store.ID `query:"account" doc:"The account the build would be for, when it is for one; the server's otherwise"`
}

type offersOutput struct {
	Body struct {
		Runtimes []capabilities.RuntimeOffer `json:"runtimes" doc:"Every runtime, its versions and what each can be built with"`
	}
}

type bundleInput struct {
	Hash string `path:"hash" doc:"The recipe hash"`
}

type bundleOutput struct {
	Body capabilities.RuntimeBundle
}

// RegisterAPI adds the availability matrix the build form is made from,
// and the bundle of a recipe hash.
func (m *Module) RegisterAPI(a huma.API, svc *modules.Services) {
	op := huma.Operation{
		OperationID: "listBuilderOffers",
		Method:      http.MethodGet,
		Path:        api.Prefix + "/builder/offers",
		Summary:     "List what can be built",
		Description: "Lists every runtime the builder builds, each version with the Debian release of its build root and whether upstream " +
			"still fixes it, and what each version can be built with: for PHP the extensions it comes with and those a recipe can add, " +
			"with their PECL releases, and the build options. Extensions and options that can't be built for a version say why, such as " +
			"a library its build root lacks.",
		Tags:     []string{"Builder"},
		Security: api.Protected,
	}
	api.Describe(&op, api.Info{Kind: Recipe.Name(), Operation: "offers", Permission: string(api.ReadPermission(Recipe.Name())), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *offersInput) (*offersOutput, error) {
		scope := store.ServerScope()
		if in.Account != "" {
			scope = store.AccountScope(in.Account)
		}
		if err := api.Authorize(ctx, svc.Authorizer, api.ReadPermission(Recipe.Name()), auth.Target{Scope: scope}); err != nil {
			return nil, err
		}
		out := &offersOutput{}
		out.Body.Runtimes = Offers()
		return out, nil
	})

	op = huma.Operation{
		OperationID: "getBuilderBundle",
		Method:      http.MethodGet,
		Path:        api.Prefix + "/builder/bundles/{hash}",
		Summary:     "Find the build of a recipe hash",
		Description: "Says what this server has of the build of a recipe hash: whether it is installed and where, whether it is being built, " +
			"where it came from and which recipes ask for it. Builds are shared by every recipe with the same hash.",
		Tags:     []string{"Builder"},
		Security: api.Protected,
	}
	api.Describe(&op, api.Info{Kind: Recipe.Name(), Operation: "bundle", Permission: string(api.ReadPermission(Recipe.Name())), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *bundleInput) (*bundleOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, api.ReadPermission(Recipe.Name()), auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		b, err := runtimes{m: m}.Bundle(ctx, svc.Store, in.Hash)
		if err != nil {
			return nil, err
		}
		return &bundleOutput{Body: b}, nil
	})
}
