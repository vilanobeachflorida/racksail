package ai

import (
	"context"
	"encoding/json"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Hooks implements modules.HookProvider: the first model downloaded is the
// one the local service answers with, the model it answers with stays until
// the service uses another one, or none, and assistant terminals belong to
// their people.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.use(svc)
	return append(m.terminalHooks(svc), []hooks.Registration{{
		Point: hooks.KindPoint(Model.Name(), "create", changeset.StagePlan), Kind: hooks.Modify, Owner: "module:ai",
		// Without it the model is still downloaded, for the person to use.
		Failure: hooks.Allow, Deadline: 5 * time.Second, Label: "Assistant",
		OnModify: m.useFirstModel,
	}, {
		Point: hooks.KindPoint(Model.Name(), "delete", changeset.StageValidate), Kind: hooks.Validate, Owner: "module:ai",
		Failure: hooks.Block, Deadline: 5 * time.Second, Label: "Assistant",
		OnValidate: m.validateModelDelete,
	}}...)
}

// useFirstModel has the local model service answer with a model added
// while it answers with none, as it does before the first model: whoever
// downloads one, as the setup wizard does, means the assistant to answer
// with it, and would otherwise find it downloaded and unused. The change
// shows in the preview with the download. A model added beside one in use
// leaves the service alone, and so does a change set that sets the service
// up itself, or someone who may not.
func (m *Module) useFirstModel(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	var model store.ID
	for _, i := range c.Changes {
		if ch := c.ChangeSet.Changes[i]; ch.Op == changeset.OpCreate && ch.ID != "" {
			model = ch.ID
			break
		}
	}
	if model == "" {
		return nil
	}
	for _, ch := range c.ChangeSet.Changes {
		if ch.Kind == Local.Name() {
			return nil
		}
	}
	local, err := singleLocal(ctx, rd)
	if err != nil {
		return err
	}
	op := "create"
	if local != nil {
		if local.Deleted() {
			return nil
		}
		if local.Spec.Model != "" {
			if in, err := Model.Get(ctx, rd, local.Spec.Model); err == nil && !in.Deleted() {
				return nil
			}
		}
		op = "update"
	}
	if !mayLocal(ctx, c.Actor, op) {
		return nil
	}
	if local == nil {
		spec, err := json.Marshal(LocalSpec{Model: model})
		if err != nil {
			return err
		}
		return capabilities.Contribute(c.ChangeSet, []changeset.Change{{
			Op: changeset.OpCreate, Kind: Local.Name(), Scope: store.ServerScope(), Spec: spec,
		}})
	}
	next := local.Spec
	next.Model = model
	spec, err := json.Marshal(next)
	if err != nil {
		return err
	}
	return capabilities.Contribute(c.ChangeSet, []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Local.Name(), ID: local.ID, Scope: local.Scope, Revision: local.Revision, Spec: spec,
	}})
}

// mayLocal reports whether an actor may do op to the local model service,
// which what a hook adds for them must be: the change set would otherwise
// be refused whole.
func mayLocal(ctx context.Context, actor *auth.Actor, op string) bool {
	az, ok := auth.AuthorizerFrom(ctx)
	if !ok || actor == nil {
		return actor != nil && actor.Type == auth.ActorSystem
	}
	return az.Authorize(ctx, actor, auth.KindPermission(Local.Name(), op), auth.Target{Scope: store.ServerScope()}) == nil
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
