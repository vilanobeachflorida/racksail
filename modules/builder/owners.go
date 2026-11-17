package builder

import (
	"context"
	"fmt"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A recipe made for an owner through builder.runtimes goes with it: the
// owner's module releases it in the change that removes the owner. One
// whose owner went while the builder was off, when nothing could release
// it, goes once the builder is on again, and every hour after.

// orphans lists the recipes made for owners that are gone.
func orphans(ctx context.Context, rd store.Reader) ([]*store.Object[RecipeSpec, RecipeStatus], error) {
	var out []*store.Object[RecipeSpec, RecipeStatus]
	err := eachRecipe(ctx, rd, func(o *store.Object[RecipeSpec, RecipeStatus]) {
		owner := store.ID(o.Labels[capabilities.OwnerLabel])
		if owner == "" || o.Deleted() {
			return
		}
		r, err := rd.Get(ctx, owner)
		if store.ErrNotFound.Is(err) || err == nil && r.Deleted() {
			out = append(out, o)
		}
	})
	return out, err
}

// releaseOrphans deletes the recipes made for owners that are gone, in a
// change set of its own.
func (m *Module) releaseOrphans(ctx context.Context) error {
	svc := m.services()
	if svc == nil || svc.Store == nil || svc.Pipeline == nil {
		return nil
	}
	gone, err := orphans(ctx, svc.Store)
	if err != nil || len(gone) == 0 {
		return err
	}
	var changes []changeset.Change
	for _, o := range gone {
		changes = append(changes, changeset.Change{Op: changeset.OpDelete, Kind: Recipe.Name(), ID: o.ID})
	}
	title := "Remove the recipe made for a resource that is gone"
	if len(changes) > 1 {
		title = fmt.Sprintf("Remove %d recipes made for resources that are gone", len(changes))
	}
	_, err = svc.Pipeline.Submit(ctx, changeset.Request{Actor: auth.System("builder"), Title: title, Changes: changes})
	return err
}
