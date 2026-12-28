package backups

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A program such as an app's or a site's keeps the files of its data open. It
// would go on with those after a restore put others in their place, and write
// what it holds of them over what came back. So a restore stops what has files
// open where it puts its own, or works with a database it loads, once it has
// everything it needs, and starts it again when all is in place, whatever
// comes of the restore. Until the restore has
// ended, nothing else starts it either, nor what the restore was asked to put
// the data of back, such as an app made anew for it: they wait for their
// data, which restores tells the modules that run them.

// stopTimeout is how long each thing a restore stops may take to stop, and to
// start again.
const stopTimeout = 5 * time.Minute

// restores is the backups.restores capability.
type restores struct{ m *Module }

// Awaiting implements capabilities.DataRestores.
func (r restores) Awaiting(ctx context.Context, rd store.Reader) (map[store.ID]bool, error) {
	return r.m.awaiting(ctx, rd, "")
}

// awaiting are the resources that wait for a restore other than the one called
// but, for the data of a server that was restored, or for an archive's import.
func (m *Module) awaiting(ctx context.Context, rd store.Reader, but store.ID) (map[store.ID]bool, error) {
	o, err := m.outstanding(ctx, rd, but)
	if err != nil {
		return nil, err
	}
	out, err := m.waitsFor(ctx, m.services(), rd, o)
	if err != nil {
		return nil, err
	}
	list, err := listAll(ctx, rd, Restore.Name(), nil)
	if err != nil {
		return nil, err
	}
	for _, res := range list {
		obj, err := Restore.Decode(res)
		if err != nil {
			return nil, err
		}
		if obj.Status.State == StateDone || obj.ID == but {
			continue
		}
		// One that failed may be tried again, which its facts say first.
		f, ok, err := factsOf[restoreFacts](ctx, m.records(), obj.ID)
		if err != nil {
			return nil, err
		}
		// One that was deleted while it ran is stopped before its facts go.
		if ok && ended(f.State) || !ok && (obj.Deleted() || ended(obj.Status.State)) {
			continue
		}
		for _, id := range awaitedBy(obj, f) {
			out[id] = true
		}
	}
	made, err := m.importing(ctx, m.services())
	if err != nil {
		return nil, err
	}
	for _, id := range made {
		out[id] = true
	}
	return out, nil
}

// ended reports whether a restore in a state is over.
func ended(state string) bool { return state == StateDone || state == StateFailed }

// awaitedBy are the resources that wait for a restore: those it stopped, and
// those it puts the data of back and hasn't yet.
func awaitedBy(obj *store.Object[RestoreSpec, RestoreStatus], f restoreFacts) []store.ID {
	out := slices.Clone(f.Stopped)
	for _, rr := range obj.Spec.Resources {
		if slices.Contains(f.Back, nameOf(rr)) {
			continue
		}
		if rr.Into != "" {
			out = append(out, rr.Into)
		} else {
			out = append(out, rr.ID)
		}
	}
	return dedupeIDs(out)
}

// letGo has what waited for a restore that ended reconciled, which starts
// what still doesn't run, and says in its status how it is.
func (m *Module) letGo(ctx context.Context, id store.ID) {
	svc := m.services()
	if svc == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	obj, err := Restore.Get(ctx, svc.Store, id)
	if err != nil {
		return
	}
	f, _, _ := factsOf[restoreFacts](ctx, m.records(), id)
	f.Back = nil
	m.refreshAll(awaitedBy(obj, f))
}

// refreshAll has what waited for a restore reconciled.
func (m *Module) refreshAll(ids []store.ID) {
	for _, id := range ids {
		m.refresh(id, "the restore it waited for ended")
	}
}

// holder is a resource whose program may have files open where a restore
// puts its own.
type holder struct {
	Resource *store.Resource
	Backup   capabilities.Backup
	// files is whether the restore puts files where it may have some open,
	// rather than only loading what it works with, such as its database.
	files bool
	// stopped is whether it was asked to stop, rather than being stopped
	// already.
	stopped bool
}

// holders are the resources on a server whose programs may have files open
// that a restore puts back or replaces, or work with a database it loads. One
// whose folders can't be told holds no restore of others up.
func (m *Module) holders(ctx context.Context, svc *modules.Services, server store.ID, w *serverRestore, replace bool, r jobs.Reporter) ([]holder, error) {
	data, err := capabilities.Data.Get(svc.Capabilities)
	if err != nil {
		return nil, err
	}
	var into []string
	for _, pl := range w.places {
		into = append(into, pl.To)
	}
	loaded := map[store.ID]bool{}
	for _, l := range w.loads {
		loaded[l.Resource.ID] = true
	}
	var out []holder
	for _, kind := range data.Kinds() {
		b, ok := data.Backup(kind)
		if !ok || b.Stop == nil || moduleOff(svc, kind) {
			continue
		}
		list, err := listAll(ctx, svc.Store, kind, nil)
		if err != nil {
			return nil, err
		}
		for _, res := range list {
			if res.Deleted() || res.Server != server {
				continue
			}
			dirs, err := opens(ctx, b, res, replace)
			if err != nil {
				r.Log(slog.LevelWarn, "Can't tell which files it has open, so it isn't stopped", "what", resourceWhat(svc, res), "error", m.said(err))
				continue
			}
			files := slices.ContainsFunc(dirs, func(dir string) bool {
				return underAny(dir, into) || slices.ContainsFunc(into, func(p string) bool { return underAny(p, []string{dir}) })
			})
			if files || needsAny(ctx, b, res, loaded) {
				out = append(out, holder{Resource: res, Backup: b, files: files})
			}
		}
	}
	return out, nil
}

// needsAny reports whether a resource's program works with the data of any of
// some others. One that can't tell doesn't.
func needsAny(ctx context.Context, b capabilities.Backup, res *store.Resource, of map[store.ID]bool) bool {
	if b.Needs == nil || len(of) == 0 {
		return false
	}
	ids, err := b.Needs(ctx, res)
	return err == nil && slices.ContainsFunc(ids, func(id store.ID) bool { return of[id] })
}

// opens are the directories a resource's program may have files open in that
// a restore puts back, or replaces.
func opens(ctx context.Context, b capabilities.Backup, res *store.Resource, replace bool) ([]string, error) {
	var dirs []string
	if b.Paths != nil {
		own, err := b.Paths(ctx, res)
		if err != nil {
			return nil, err
		}
		dirs = append(dirs, own...)
	}
	// What is only missing comes back beside what a program has open
	// elsewhere, and is nothing it holds.
	if replace && b.Uses != nil {
		uses, err := b.Uses(ctx, res)
		if err != nil {
			return nil, err
		}
		dirs = append(dirs, uses...)
	}
	return dirs, nil
}

// moduleOff reports whether the module that keeps a kind is off, so nothing
// of its kind runs.
func moduleOff(svc *modules.Services, kind string) bool {
	if svc.Modules == nil {
		return false
	}
	id, ok := svc.Modules.ModuleOf(kind)
	return ok && svc.Modules.State(id) == modules.StateOff
}

// stopHolders stops what may have files open that a restore puts back or
// replaces on a server, for startHolders to start again. What can't be
// stopped fails the restore, before it touched anything.
func (m *Module) stopHolders(ctx context.Context, svc *modules.Services, client agent.Client, server, restore store.ID, w *serverRestore, replace bool, r jobs.Reporter) ([]holder, error) {
	held, err := m.holders(ctx, svc, server, w, replace, r)
	if err != nil || len(held) == 0 {
		return nil, err
	}
	// It is kept what the restore stops before it does, so nothing starts it
	// meanwhile, also once the panel was restarted under the restore. A
	// reconcile that didn't know yet is waited for.
	if err := updateFacts(ctx, m.records(), restore, func(f *restoreFacts) {
		for _, h := range held {
			f.Stopped = append(f.Stopped, h.Resource.ID)
		}
		f.Stopped = dedupeIDs(f.Stopped)
	}); err != nil {
		return nil, err
	}
	for i, h := range held {
		what := resourceWhat(svc, h.Resource)
		if held[i].stopped, err = m.stopHolder(ctx, svc, client, h, func() {
			r.Log(slog.LevelInfo, "Stopping it while its files are put back", "what", what)
		}); err != nil {
			if ctx.Err() != nil {
				return held, ctx.Err()
			}
			return held, ErrNotStopped.Wrap(err, "what", what, "reason", strings.TrimRight(m.said(err), "."))
		}
	}
	return held, nil
}

// stopHolder stops a resource's program, once no reconcile of it runs any
// more, and reports whether it was asked to stop: one a person stopped isn't.
func (m *Module) stopHolder(ctx context.Context, svc *modules.Services, client agent.Client, h holder, stopping func()) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()
	if svc.Modules != nil {
		if err := svc.Modules.Idle(ctx, h.Resource.ID); err != nil {
			return false, err
		}
	}
	steps, err := h.Backup.Stop(ctx, h.Resource)
	if err != nil || len(steps) == 0 {
		return false, err
	}
	stopping()
	for _, step := range steps {
		if _, err := agent.Execute(ctx, client, []agent.Step{step}, agent.CallOptions{Owner: h.Resource.ID}, nil); err != nil && !isGone(err) {
			return true, err
		}
	}
	return true, nil
}

// setRight has what goes by the files a restore put in place set right, for
// each it stopped that keeps some there, before they start on them.
func (m *Module) setRight(ctx context.Context, svc *modules.Services, held []holder, r jobs.Reporter) {
	for _, h := range held {
		if h.Backup.Restored == nil || !h.files || ctx.Err() != nil {
			continue
		}
		res, err := svc.Store.Get(ctx, h.Resource.ID)
		if store.ErrNotFound.Is(err) || err == nil && res.Deleted() {
			continue
		}
		if err == nil {
			err = h.Backup.Restored(ctx, res)
		}
		if err != nil {
			r.Log(slog.LevelWarn, "Its files are back, but not everything that goes by them could be set right", "what", resourceWhat(svc, h.Resource), "error", m.said(err))
		}
	}
}

// isGone reports whether what a step was about isn't there.
func isGone(err error) bool { return errors.Is(err, system.ErrNotFound) || agent.ErrNotFound.Is(err) }

// startHolders starts again what stopHolders stopped, the last first, unless
// it was stopped by a person or removed meanwhile, or waits for another restore
// too. What doesn't start is left to its reconcile, which the restore's end
// asks for and which says why.
func (m *Module) startHolders(ctx context.Context, svc *modules.Services, client agent.Client, restore store.ID, held []holder, r jobs.Reporter) {
	if len(held) == 0 {
		return
	}
	ctx = context.WithoutCancel(ctx)
	waits, err := m.awaiting(ctx, svc.Store, restore)
	if err != nil {
		r.Log(slog.LevelWarn, "Can't tell what else what was stopped waits for, so it starts once the restore is over", "error", m.said(err))
		return
	}
	for _, h := range slices.Backward(held) {
		if !h.stopped || waits[h.Resource.ID] {
			continue
		}
		if err := startHolder(ctx, svc, client, h); err != nil && !isGone(err) {
			r.Log(slog.LevelWarn, "Couldn't start it again after its files were put back, which is tried again once the restore is over",
				"what", resourceWhat(svc, h.Resource), "error", m.said(err))
		}
	}
}

// startHolder starts a resource's program, going by its settings as they are
// now.
func startHolder(ctx context.Context, svc *modules.Services, client agent.Client, h holder) error {
	ctx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()
	res, err := svc.Store.Get(ctx, h.Resource.ID)
	if store.ErrNotFound.Is(err) || err == nil && (res.Deleted() || h.Backup.Start == nil) {
		return nil
	}
	if err != nil {
		return err
	}
	steps, err := h.Backup.Start(ctx, res)
	if err != nil {
		return err
	}
	_, err = agent.Execute(ctx, client, agent.Always(steps), agent.CallOptions{Owner: h.Resource.ID}, nil)
	return err
}
