package migration

import (
	"context"
	"encoding/json"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// Opener is what the providers of the sources the module comes with open
// to: an importer needs the migration it reads for, with its session to
// the source, which only the migration module has, so opening one through
// the registry names the source rather than reading it.
type Opener struct {
	Source source.Source
}

// Hooks implements modules.HookProvider: the sources the module comes with
// are providers of provide.importer, beside the ones add-ons provide, and
// accounts made by an import previewed first and applied later make it
// one of its migration's imports.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.bind(svc)
	out := []hooks.Registration{{
		Point: hooks.KindPoint(account.Kind.Name(), "create", changeset.StageApplied), Kind: hooks.Observe, Owner: "module:" + ID,
		Deadline: 10 * time.Second, OnObserve: m.accountsApplied,
	}}
	for _, s := range source.All() {
		out = append(out, hooks.Registration{
			Point: hooks.ProvideImporter, Kind: hooks.Provide, Owner: "module:" + ID,
			Provider: &hooks.Provider{
				Name: s.Name, Title: s.Title, Description: s.Description, Settings: source.Settings{},
				Open: func(context.Context, json.RawMessage) (any, error) { return Opener{Source: s}, nil },
			},
		})
	}
	return out
}
