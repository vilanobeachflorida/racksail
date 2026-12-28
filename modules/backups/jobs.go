package backups

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The module's jobs. Backups, checks, restore tests and copies run as jobs
// of their own, so they show their progress and log, can be canceled, and
// run as long as they need to, outside the change sets that start them.
const (
	jobRun           = "backups.run"
	jobSnapshot      = "backups.snapshot"
	jobCheck         = "backups.check"
	jobPrune         = "backups.prune"
	jobReplicate     = "backups.replicate"
	jobRestore       = "backups.restore"
	jobRestoreLong   = "backups.restore_long"
	jobArchive       = "backups.archive"
	jobImport        = "backups.import"
	jobServerRestore = "backups.server_restore"
)

// longestJob is how long the module's jobs that move data may run. Bringing a
// server's disks back over a slow line takes weeks, and so does the first
// backup of them, so it is only there for what hangs.
const longestJob = 60 * 24 * time.Hour

// longestAlone is how long a prune may have a destination for itself, since
// everything else there waits for it.
const longestAlone = 48 * time.Hour

// slotHeld is how long work holds one of the slots there are for work at once.
// What takes longer, such as the first backup of a large disk, goes on beside
// the rest, which would otherwise not run for days.
const slotHeld = 3 * time.Hour

var jobTypes = []string{jobRun, jobSnapshot, jobCheck, jobPrune, jobReplicate, jobRestore, jobRestoreLong, jobArchive, jobImport, jobServerRestore}

// handleJobs registers the module's job types on the panel's queue, once
// per queue. Those that the panel stops under go on at its next start, but for
// what a person makes once and gets an answer to: archives, imports and the
// restore of a whole server.
func (m *Module) handleJobs(svc *modules.Services) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if svc == nil || svc.Jobs == nil || m.queue == svc.Jobs {
		return nil
	}
	types := []jobs.Type{
		{Name: jobRun, Timeout: longestJob, Resume: true, Run: m.runBackup, Ended: m.backupEnded},
		{Name: jobSnapshot, Timeout: 30 * time.Minute, Resume: true, Run: m.runSnapshot},
		{Name: jobCheck, Timeout: longestJob, Resume: true, Run: m.runCheck},
		{Name: jobPrune, Timeout: longestJob, Resume: true, Run: m.runPrune},
		{Name: jobReplicate, Timeout: longestJob, Resume: true, Run: m.runReplicate, Ended: m.replicateEnded},
		{Name: jobRestore, Timeout: longestJob, Resume: true, Run: m.runRestore, Ended: m.restoreEnded},
		{Name: jobRestoreLong, Timeout: longestJob, Resume: true, Workers: 2, Run: m.runRestore, Ended: m.restoreEnded},
		{Name: jobArchive, Timeout: longestJob, Run: m.runArchive, Ended: m.archiveEnded},
		{Name: jobImport, Timeout: longestJob, Run: m.runImport, Ended: m.importEnded},
		{Name: jobServerRestore, Timeout: longestJob, Run: m.runServerRestore, Ended: m.serverRestoreEnded},
	}
	for _, t := range types {
		if err := svc.Jobs.Handle(t); err != nil {
			return err
		}
	}
	m.queue = svc.Jobs
	return nil
}

// lastMoment is how long a job that something went wrong for waits to hear that
// the panel stops.
const lastMoment = 3 * time.Second

// stopping reports whether the panel stops under a job, whose next start goes
// on with it, once something went wrong for the job. When the server shuts
// down, the programs a job runs are stopped together with the panel, and may be
// gone a moment before the job hears of it.
func (m *Module) stopping(ctx context.Context) bool {
	select {
	case <-ctx.Done():
	case <-time.After(m.lastMoment):
	}
	return jobs.ErrInterrupted.Is(jobs.Stopped(ctx))
}

// thing is what work keeps for as long as it goes on, such as a policy or a
// destination.
type thing struct {
	what string
	id   store.ID
}

// use is how work keeps a thing. What shares a destination goes on beside
// everything else that does, such as other backups, restores and checks. A
// prune has it for itself: restic removes nothing while something else uses a
// repository, and lets nothing else use it meanwhile.
type use struct {
	thing
	shared bool
	// job is one that is stopped when work that goes first needs the thing.
	job store.ID
}

func alone(what string, id store.ID) use { return use{thing: thing{what, id}} }

func shared(what string, id store.ID) use { return use{thing: thing{what, id}, shared: true} }

// yielding is a use that ends when work that goes first needs the thing, since
// the job it is for is stopped then.
func (u use) yielding(job store.ID) use {
	u.job = job
	return u
}

// inUse is what the work that goes on now keeps.
type inUse struct {
	// slots are when the work that took one of the slots began.
	slots map[store.ID]time.Time
	// uses count the work that shares each thing; it is aloneUse for what
	// one keeps for itself.
	uses map[thing]int
	// yields are the jobs to stop for the things they keep for themselves.
	yields map[thing]store.ID
	// wanted counts the work that waits to share a thing and goes first,
	// before any that wants it for itself.
	wanted map[thing]int
}

const aloneUse = -1

// free reports whether nothing else keeps what the uses are of, or goes first.
func (n *inUse) free(uses []use) bool {
	return !slices.ContainsFunc(uses, func(u use) bool {
		if u.shared {
			return n.uses[u.thing] == aloneUse
		}
		return n.uses[u.thing] != 0 || n.wanted[u.thing] != 0
	})
}

// want has work that waits for what the uses share go before any that wants it
// for itself, until enough is called. It returns the jobs to stop for it.
func (n *inUse) want(uses []use) (stop []store.ID, enough func()) {
	if n.wanted == nil {
		n.wanted = map[thing]int{}
	}
	for _, u := range uses {
		if !u.shared {
			continue
		}
		n.wanted[u.thing]++
		if job := n.yields[u.thing]; job != "" {
			stop = append(stop, job)
		}
	}
	return stop, func() {
		for _, u := range uses {
			if !u.shared {
				continue
			}
			if n.wanted[u.thing]--; n.wanted[u.thing] == 0 {
				delete(n.wanted, u.thing)
			}
		}
	}
}

// slotsTaken counts the slots that work which hasn't gone on for long holds.
func (n *inUse) slotsTaken(now time.Time) int {
	taken := 0
	for _, began := range n.slots {
		if now.Sub(began) < slotHeld {
			taken++
		}
	}
	return taken
}

// take keeps what the uses are of, and a slot if one is asked for, until what
// it returns is called.
func (n *inUse) take(uses []use, slotted bool, now time.Time) (release func()) {
	if n.slots == nil {
		n.slots, n.uses, n.yields = map[store.ID]time.Time{}, map[thing]int{}, map[thing]store.ID{}
	}
	slot := store.NewID("bkslot")
	if slotted {
		n.slots[slot] = now
	}
	for _, u := range uses {
		if u.shared {
			n.uses[u.thing]++
			continue
		}
		n.uses[u.thing] = aloneUse
		if u.job != "" {
			n.yields[u.thing] = u.job
		}
	}
	return func() {
		delete(n.slots, slot)
		for _, u := range uses {
			if n.uses[u.thing]--; !u.shared || n.uses[u.thing] == 0 {
				delete(n.uses, u.thing)
				delete(n.yields, u.thing)
			}
		}
	}
}

// acquire waits for one of the slots the module's settings allow for work at
// once, and until nothing else keeps what the work uses, such as a
// destination. release gives both back.
func (m *Module) acquire(ctx context.Context, r jobs.Reporter, uses ...use) (release func(), err error) {
	return m.wait(ctx, r, true, uses)
}

// hold waits only until nothing else keeps what the work uses, taking no
// slot: for work someone waits for, such as a restore. It goes before backups
// and checks rather than after them, and a prune that has what it needs is
// stopped, since it could take hours over a slow line.
func (m *Module) hold(ctx context.Context, r jobs.Reporter, uses ...use) (release func(), err error) {
	m.mu.Lock()
	stop, enough := m.inUse.want(uses)
	m.mu.Unlock()
	defer m.locked(enough)()
	if svc := m.services(); svc != nil && svc.Jobs != nil {
		for _, id := range stop {
			if stopped, err := svc.Jobs.Cancel(ctx, id); err == nil && stopped && r != nil {
				r.Log(slog.LevelInfo, "Stopped giving back space at the destination, which is tried again tomorrow")
			}
		}
	}
	return m.wait(ctx, r, false, uses)
}

// locked is fn with the module's lock held.
func (m *Module) locked(fn func()) func() {
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		fn()
	}
}

func (m *Module) wait(ctx context.Context, r jobs.Reporter, slotted bool, uses []use) (release func(), err error) {
	limit := m.settingsOf(ctx).Concurrency
	waiting := false
	for {
		now := m.clock()
		m.mu.Lock()
		if m.inUse.free(uses) && (!slotted || m.inUse.slotsTaken(now) < limit) {
			release := m.inUse.take(uses, slotted, now)
			m.mu.Unlock()
			return m.locked(release), nil
		}
		m.mu.Unlock()
		if !waiting && r != nil {
			r.Log(slog.LevelInfo, "Waiting for other work on backups to end first")
			waiting = true
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// others reports whether other work shares a thing with the work that asks.
func (m *Module) others(u use) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.inUse.uses[u.thing] > 1
}

// jobOver is a job once it is over and what it was for was told how it ended,
// which the queue does right after it recorded the end. It is nil while the
// job goes on, and when the queue doesn't know it any more, as gone says.
func jobOver(ctx context.Context, q jobs.Queue, id store.ID) (job *jobs.Job, gone bool, err error) {
	job, err = q.Get(ctx, id)
	switch {
	case i18n.ErrNotFound.Is(err):
		return nil, true, nil
	case err != nil || !job.State.Done():
		return nil, false, err
	}
	job, err = q.Wait(ctx, id)
	return job, false, err
}

// running reports whether a job of a type works on a resource now, or
// waits to.
func running(ctx context.Context, q jobs.Queue, typ string, resource store.ID) (*jobs.Job, bool) {
	if q == nil {
		return nil, false
	}
	for _, state := range []jobs.State{jobs.StateQueued, jobs.StateRunning} {
		list, _, err := q.List(ctx, jobs.Filter{Type: typ, State: state, Resource: resource, Limit: 1})
		if err == nil && len(list) > 0 {
			return list[0], true
		}
	}
	return nil, false
}
