package migration

import (
	"context"
	"encoding/json"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// poolKind is the storage module's kind of pools, whose make_writable
// action a pool a migration took in waits with until it finishes.
const poolKind = "storage.pool"

// Opener is what the providers of the sources the module comes with open
// to: an importer needs the migration it reads for, with its session to
// the source, which only the migration module has, so opening one through
// the registry names the source rather than reading it.
type Opener struct {
	Source source.Source
}

// Hooks implements modules.HookProvider: the sources the module comes with
// are providers of provide.importer, beside the ones add-ons provide; a
// pool taken in where it is stays read-only until its migration finishes;
// and a migration deleted lets go of the disks it took in for itself.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.bind(svc)
	out := []hooks.Registration{{
		Point: hooks.KindPoint(KindMigration, "delete", changeset.StagePlan), Kind: hooks.Modify, Owner: "module:" + ID, Label: "Migration",
		Failure: hooks.Block, Deadline: 5 * time.Second, OnModify: m.releaseDeleted,
	}}
	// Without the storage module's pools there is nothing to keep as it
	// came.
	if writable := hooks.KindPoint(poolKind, "make_writable", changeset.StageValidate); svc != nil && svc.Hooks != nil && svc.Hooks.Registry != nil && svc.Hooks.Registry.Known(writable) {
		out = append(out, hooks.Registration{
			Point: writable, Kind: hooks.Validate, Owner: "module:" + ID, Label: "Migration",
			Failure: hooks.Block, Deadline: 5 * time.Second, OnValidate: m.checkWritable,
		})
	}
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

// releaseDeleted adds to a migration's deletion the changes that let go
// of the source's disks the storage module mounted for it alone.
func (m *Module) releaseDeleted(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok || c.ChangeSet == nil {
		return nil
	}
	alloc, err := capabilities.Storage.Get(m.services().Capabilities)
	if err != nil {
		// Without the storage module nothing of the source's was mounted.
		return nil
	}
	for _, i := range c.Changes {
		changes, err := alloc.Release(ctx, rd, c.ChangeSet.Changes[i].ID, false)
		if err != nil {
			return err
		}
		if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
			return err
		}
	}
	return nil
}
