package backups

import (
	"context"
	"log/slog"
	"strings"
	"time"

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
	jobArchive       = "backups.archive"
	jobImport        = "backups.import"
	jobServerRestore = "backups.server_restore"
)

// longestJob is how long the longest of the module's jobs may run.
const longestJob = 48 * time.Hour

var jobTypes = []string{jobRun, jobSnapshot, jobCheck, jobPrune, jobReplicate, jobRestore, jobArchive, jobImport, jobServerRestore}

// handleJobs registers the module's job types on the panel's queue, once
// per queue.
func (m *Module) handleJobs(svc *modules.Services) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if svc == nil || svc.Jobs == nil || m.queue == svc.Jobs {
		return nil
	}
	types := []jobs.Type{
		{Name: jobRun, Timeout: 24 * time.Hour, Run: m.runBackup, Ended: m.backupEnded},
		{Name: jobSnapshot, Timeout: 30 * time.Minute, Run: m.runSnapshot},
		{Name: jobCheck, Timeout: 24 * time.Hour, Run: m.runCheck},
		{Name: jobPrune, Timeout: 24 * time.Hour, Run: m.runPrune},
		{Name: jobReplicate, Timeout: 24 * time.Hour, Run: m.runReplicate, Ended: m.replicateEnded},
		{Name: jobRestore, Timeout: longestJob, Run: m.runRestore, Ended: m.restoreEnded},
		{Name: jobArchive, Timeout: 24 * time.Hour, Run: m.runArchive, Ended: m.archiveEnded},
		{Name: jobImport, Timeout: 24 * time.Hour, Run: m.runImport},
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

// acquire waits for one of the slots the module's settings allow for
// work at once, and for the keys, such as a destination, to be free of
// other work. release gives both back.
func (m *Module) acquire(ctx context.Context, r jobs.Reporter, keys ...string) (release func(), err error) {
	return m.wait(ctx, r, true, keys)
}

// hold waits only for the keys to be free, taking no slot: for work
// someone waits for, such as a restore, which goes before backups and
// checks rather than after them.
func (m *Module) hold(ctx context.Context, r jobs.Reporter, keys ...string) (release func(), err error) {
	return m.wait(ctx, r, false, keys)
}

func (m *Module) wait(ctx context.Context, r jobs.Reporter, slotted bool, keys []string) (release func(), err error) {
	limit := m.settingsOf(ctx).Concurrency
	waiting := false
	for {
		m.mu.Lock()
		running := 0
		for k, busy := range m.busy {
			if busy && strings.HasPrefix(k, "slot:") {
				running++
			}
		}
		free := !slotted || running < limit
		for _, k := range keys {
			if m.busy[k] {
				free = false
			}
		}
		if free {
			slot := ""
			if slotted {
				slot = "slot:" + string(store.NewID("bkslot"))
				m.busy[slot] = true
			}
			for _, k := range keys {
				m.busy[k] = true
			}
			m.mu.Unlock()
			return func() {
				m.mu.Lock()
				defer m.mu.Unlock()
				if slot != "" {
					delete(m.busy, slot)
				}
				for _, k := range keys {
					delete(m.busy, k)
				}
			}, nil
		}
		m.mu.Unlock()
		if !waiting && r != nil {
			r.Log(slog.LevelInfo, "Waiting for other backups to end first")
			waiting = true
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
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
