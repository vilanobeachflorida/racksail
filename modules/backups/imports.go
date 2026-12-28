package backups

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// An archive's import is kept from just before its change set is
// submitted, or its preview made, so the job that puts its data in place
// starts once that change set is applied, whichever way it is: at once
// when the import is applied as it is asked for; by a retry of that
// request with its Idempotency-Key, which is answered with the job and
// what was skipped as the first request was, and starts the job the first
// couldn't; once its preview is applied by its ID, as the changes screen
// applies one, which the module follows from the events of applied change
// sets; and, should all of those miss it, as when the panel stopped in
// between, by the scheduler, which starts the job of an import whose
// resources were made. Whichever comes first starts it, once.

// importsKept is how long an import is kept: longer than a retry of the
// request that asked for it is answered, and than its preview can be
// applied.
const importsKept = 2 * changeset.IdempotencyWindow

// importTitle is the title of an import's job.
const importTitle = "Unpack the imported archive and put its data in place"

// importDetail is what of an import the panel database keeps as JSON.
type importDetail struct {
	// Scope is the account the import goes to.
	Scope store.Scope `json:"scope"`
	// Made are the resources the import's changes make, which find it
	// from a change set that made them, such as the preview made anew when
	// the first went stale.
	Made    []store.ID                 `json:"made,omitempty"`
	Skipped []capabilities.SkippedItem `json:"skipped,omitempty"`
	// Args are what its job does, but for the change set it waits for.
	Args importArgs `json:"args"`
	// Actor asked for the import; the job is theirs, unless someone else
	// applies its preview.
	Actor *auth.Actor `json:"actor,omitempty"`
}

// importRecord is an archive's import as the module keeps it.
type importRecord struct {
	ID store.ID
	// ChangeSet is the import's change set once it was submitted, the
	// preview's for a dry run, and the one its job waits for once it
	// started.
	ChangeSet store.ID
	// Job puts the import's data in place, once it started.
	Job     store.ID
	Created time.Time
	importDetail
}

// newImportRecord is the import of an archive planned, from source, which
// actor asked for.
func newImportRecord(plan *importPlan, scope store.Scope, source string, actor *auth.Actor, now time.Time) importRecord {
	imp := importRecord{ID: plan.ID, Created: now.UTC(), importDetail: importDetail{
		Scope: scope, Skipped: plan.Skipped, Args: importArgsOf(plan, source, ""), Actor: actor.Clone(),
	}}
	for _, ch := range plan.Request.Changes {
		if ch.Op == changeset.OpCreate && ch.ID != "" {
			imp.Made = append(imp.Made, ch.ID)
		}
	}
	return imp
}

// startImport starts an import's job, which waits for the change set cs,
// unless it was started already, and answers with the import. The job is
// actor's, or when actor is nil that of whoever asked for the import.
func (m *Module) startImport(ctx context.Context, svc *modules.Services, id, cs store.ID, actor *auth.Actor) (importRecord, error) {
	return m.records().UpdateImport(ctx, id, func(ctx context.Context, imp *importRecord) error {
		if imp.Job != "" {
			return nil
		}
		if actor == nil {
			actor = imp.Actor
		}
		args := imp.Args
		args.ChangeSet = cs
		job, err := svc.Jobs.Enqueue(ctx, jobImport, args, jobs.Options{Title: importTitle, Actor: actor, Scope: imp.Scope})
		if err != nil {
			return err
		}
		imp.ChangeSet, imp.Job = cs, job.ID
		return nil
	})
}

// importsOf are the imports a change set may have made: the one submitted
// as it, and those that make any of the resources given.
func (m *Module) importsOf(ctx context.Context, cs store.ID, touched []store.ID) ([]importRecord, error) {
	list, err := m.records().Imports(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(list, func(imp importRecord) bool {
		return imp.ChangeSet != cs && !slices.ContainsFunc(imp.Made, func(id store.ID) bool { return slices.Contains(touched, id) })
	}), nil
}

// replayImport answers a retry of an import's request with what the first
// was answered with: its change set, the job, which it starts when the
// first request couldn't, and what was skipped.
func (m *Module) replayImport(ctx context.Context, svc *modules.Services, earlier *changeset.ChangeSet, status int) (*ImportOutput, error) {
	out := &ImportOutput{Status: status}
	out.Body.ChangeSet = earlier
	var made []store.ID
	for _, c := range earlier.Changes {
		if c.Op == changeset.OpCreate {
			made = append(made, c.ID)
		}
	}
	list, err := m.importsOf(ctx, earlier.ID, made)
	if err != nil || len(list) == 0 {
		// An import kept no longer is answered with its change set alone.
		return out, err
	}
	first := list[0]
	if i := slices.IndexFunc(list, func(imp importRecord) bool { return imp.ChangeSet == earlier.ID }); i >= 0 {
		first = list[i]
	}
	actor, _ := api.Actor(ctx)
	imp, err := m.startImport(ctx, svc, first.ID, earlier.ID, actor)
	if err != nil {
		return nil, err
	}
	out.Body.Job, out.Body.Skipped = imp.Job, imp.Skipped
	return out, nil
}

// followImports starts the jobs of imports as their change sets are
// applied, from the events of applied change sets, which name every
// resource they touched, as when a preview is applied by its ID. What a
// busy panel drops the scheduler catches up.
func (m *Module) followImports(bus events.Bus) func() {
	sub := bus.Subscribe(events.Filter{Types: []string{events.ChangeSetApplied.Name}}, 256)
	go func() {
		for e := range sub.C {
			var data events.ChangeSetData
			if e.ChangeSet == "" || json.Unmarshal(e.Data, &data) != nil {
				continue
			}
			if err := m.importApplied(context.Background(), e.ChangeSet, e.Actor, data.Resources); err != nil {
				if svc := m.services(); svc != nil && svc.Log != nil {
					svc.Log.Warn("backups: starting the job of an applied import", "changeSet", e.ChangeSet, "error", err)
				}
			}
		}
	}()
	return sub.Close
}

// importApplied starts the jobs of the imports an applied change set made,
// as actor's.
func (m *Module) importApplied(ctx context.Context, cs store.ID, actor *auth.Actor, touched []store.ID) error {
	svc := m.services()
	if svc == nil || svc.Jobs == nil {
		return nil
	}
	list, err := m.importsOf(ctx, cs, touched)
	if err != nil {
		return err
	}
	var errs []error
	for _, imp := range list {
		if imp.Job != "" {
			continue
		}
		by, err := appliedBy(ctx, svc, imp)
		if err != nil || by == "" {
			errs = append(errs, err)
			continue
		}
		who := actor
		if by != cs {
			// Another change set made the import's resources and this one
			// only touched them since: the job isn't its actor's.
			who = nil
		}
		_, err = m.startImport(ctx, svc, imp.ID, by, who)
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// startAppliedImports starts the job of each import whose change set was
// applied without one, as when the panel stopped before it saw the change
// set's event.
func (m *Module) startAppliedImports(ctx context.Context, svc *modules.Services) error {
	list, err := m.records().Imports(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, imp := range list {
		if imp.Job != "" {
			continue
		}
		by, err := appliedBy(ctx, svc, imp)
		if err != nil || by == "" {
			errs = append(errs, err)
			continue
		}
		_, err = m.startImport(ctx, svc, imp.ID, by, nil)
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// importing are the resources archives' imports make whose data isn't in
// place yet, so nothing starts on the empty places it goes to.
func (m *Module) importing(ctx context.Context, svc *modules.Services) ([]store.ID, error) {
	if svc == nil || svc.Jobs == nil {
		return nil, nil
	}
	list, err := m.records().Imports(ctx)
	if err != nil {
		return nil, err
	}
	var out []store.ID
	for _, imp := range list {
		if len(imp.Made) == 0 {
			continue
		}
		waits, err := importWaits(ctx, svc, imp)
		if err != nil {
			return nil, err
		}
		if waits {
			out = append(out, imp.Made...)
		}
	}
	return out, nil
}

// importWaits reports whether an import's data is still to be put in place:
// its job hasn't ended, or, before that is queued, its change set hasn't
// failed.
func importWaits(ctx context.Context, svc *modules.Services, imp importRecord) (bool, error) {
	if imp.Job != "" {
		job, err := svc.Jobs.Get(ctx, imp.Job)
		if store.ErrNotFound.Is(err) {
			return false, nil
		}
		return err == nil && !job.State.Done(), err
	}
	cs, err := madeBy(ctx, svc, imp)
	if err != nil {
		return false, err
	}
	return cs == nil || cs.State != changeset.StateFailed && cs.State != changeset.StateUndone, nil
}

// importEnded has what an import made reconciled once its job ended, however
// it did: that waited for its data.
func (m *Module) importEnded(ctx context.Context, job *jobs.Job) {
	list, err := m.records().Imports(ctx)
	if err != nil {
		if svc := m.services(); svc != nil && svc.Log != nil {
			svc.Log.Warn("backups: starting what an import made", "job", job.ID, "error", err)
		}
		return
	}
	for _, imp := range list {
		if imp.Job == job.ID {
			for _, id := range imp.Made {
				m.refresh(id, "the import it waited for ended")
			}
		}
	}
}

// appliedBy is the change set that applied an import, the one that made
// the first resource it makes while that is there, or its own when it
// makes none it names; empty until such a change set was applied.
func appliedBy(ctx context.Context, svc *modules.Services, imp importRecord) (store.ID, error) {
	if len(imp.Made) > 0 {
		res, err := svc.Store.Get(ctx, imp.Made[0])
		if store.ErrNotFound.Is(err) || err == nil && res.DeletedAt != nil {
			return "", nil
		}
		if err != nil {
			return "", err
		}
	}
	cs, err := madeBy(ctx, svc, imp)
	if err != nil || cs == nil || cs.DryRun || cs.State != changeset.StateApplied {
		return "", err
	}
	return cs.ID, nil
}

// madeBy is the change set that made the first resource an import makes, or
// the import's own when it makes none it names; nil until one did.
func madeBy(ctx context.Context, svc *modules.Services, imp importRecord) (*changeset.ChangeSet, error) {
	id := imp.ChangeSet
	if len(imp.Made) > 0 {
		history, err := svc.Store.History(ctx, imp.Made[0])
		if store.ErrNotFound.Is(err) || err == nil && len(history) == 0 {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		id = history[0].ChangeSet
	}
	if id == "" {
		return nil, nil
	}
	g, ok := svc.Pipeline.(interface {
		Get(ctx context.Context, id store.ID) (*changeset.ChangeSet, error)
	})
	if !ok {
		return nil, errors.New("the change pipeline can't be asked about change sets here")
	}
	cs, err := g.Get(ctx, id)
	if store.ErrNotFound.Is(err) {
		return nil, nil
	}
	return cs, err
}
