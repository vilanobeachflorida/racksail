package ai

import (
	"context"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Hooks implements modules.HookProvider: the model the local service
// answers with stays until the service uses another one, or none.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.use(svc)
	return []hooks.Registration{{
		Point: hooks.KindPoint(Model.Name(), "delete", changeset.StageValidate), Kind: hooks.Validate, Owner: "module:ai",
		Failure: hooks.Block, Deadline: 5 * time.Second, Label: "Assistant",
		OnValidate: m.validateModelDelete,
	}}
}

// validateModelDelete refuses to delete the local service's model, whose
// file the service would no longer find, unless the same change set moves
// the service to another model or removes it.
func (m *Module) validateModelDelete(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	local, err := singleLocal(ctx, rd)
	if err != nil || local == nil || local.Deleted() || local.Spec.Model != ch.ID {
		return err
	}
	name := string(ch.ID)
	if model, err := Model.Get(ctx, rd, ch.ID); err == nil {
		name = titleOf(model.Spec)
	}
	return ErrModelInUse.New("model", name)
}
