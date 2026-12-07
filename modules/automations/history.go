package automations

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A deleted workflow's run history stays, for as long as the module's
// settings keep history, so undoing the deletion brings the workflow back
// with its runs. Removing the module without keeping its data drops the
// history of every workflow, deleted ones included.

// workflowDeleted ends a deleted workflow's runs that haven't ended and
// forgets when its schedules fired, which the workflow counts afresh if
// it comes back. Its workflows deleted as the module is removed without
// keeping its data take their runs with them.
func (m *Module) workflowDeleted(ctx context.Context, id store.ID) error {
	rec := m.records()
	if m.beingRemoved(ctx) {
		if err := rec.DeleteRuns(ctx, id); err != nil {
			return err
		}
	} else if err := m.endRuns(ctx, id); err != nil {
		return err
	}
	return rec.DeleteMarks(ctx, markSchedule+string(id)+"/")
}

// endRuns cancels a deleted workflow's runs that haven't ended at once,
// rather than as each comes due, so its history says how they ended.
func (m *Module) endRuns(ctx context.Context, id store.ID) error {
	svc := m.services()
	if svc == nil {
		return nil
	}
	m.work.Lock()
	defer m.work.Unlock()
	open, err := m.records().Open(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, run := range open {
		if run.Workflow == id {
			errs = append(errs, m.finish(ctx, svc, run, nil, RunCanceled, "the workflow was deleted"))
		}
	}
	return errors.Join(errs...)
}

// beingRemoved reports whether the module is being removed: its spec says
// so, while the removal hasn't gone through yet. Workflows deleted once it
// was removed keeping its data keep their history, as any others do.
func (m *Module) beingRemoved(ctx context.Context) bool {
	svc := m.services()
	if svc == nil || svc.Modules == nil {
		return false
	}
	rid, ok := svc.Modules.Resource(ID)
	if !ok {
		return false
	}
	mod, err := modules.Kind.Get(ctx, svc.Store, rid)
	return err == nil && mod.Spec.Removed && !mod.Spec.Enabled && !mod.Status.Uninstalled
}

// Hooks implements modules.HookProvider: removing the module without
// keeping its data drops the run history.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.use(svc)
	return []hooks.Registration{{
		Point: hooks.KindPoint(modules.Kind.Name(), modules.ActionRemove, changeset.StageApplied), Kind: hooks.Observe, Owner: "module:" + ID,
		Label: "Automations",
		OnObserve: func(ctx context.Context, c *hooks.Context) {
			for _, i := range c.Changes {
				if err := m.forgetIfRemoved(ctx, c.ChangeSet.Changes[i]); err != nil {
					m.warn(m.services(), "dropping the run history", err)
				}
			}
		},
	}}
}

// forgetIfRemoved drops every run and mark once a change removed the
// module without keeping its data, the runs of workflows deleted before
// included, unless the module was turned on again since.
func (m *Module) forgetIfRemoved(ctx context.Context, ch changeset.ResourceChange) error {
	svc := m.services()
	if svc == nil || svc.Modules == nil {
		return nil
	}
	if rid, ok := svc.Modules.Resource(ID); !ok || ch.ID != rid || svc.Modules.Enabled(ID) {
		return nil
	}
	var in modules.RemoveInput
	if err := json.Unmarshal(ch.Input, &in); err != nil || in.KeepData {
		return err
	}
	m.work.Lock()
	defer m.work.Unlock()
	return m.records().Clear(ctx)
}
