package backups

import (
	"context"
	"errors"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Work that was cut off, as when the server lost its power, leaves behind
// what it would have deleted at its end: snapshots, which keep the space of
// everything changed or deleted since, and the data it had put together or
// brought back.

const (
	// leftAfter is how old what is only there while work goes on is when it
	// was left behind, unless a job that was there before it still goes on.
	leftAfter = 72 * time.Hour
	// unlistedAfter is how long a snapshot people were to restore from is
	// kept when no restore point lists it. The panel's own data may have
	// been put back from before it was taken, and someone may look for what
	// it holds.
	unlistedAfter = 30 * 24 * time.Hour
)

// leftBefore is when what is only there while work goes on was left behind if
// it is older. A job may take weeks, so nothing newer than the oldest one that
// isn't over counts as left behind.
func (m *Module) leftBefore(ctx context.Context, svc *modules.Services, now time.Time) (time.Time, error) {
	before := now.Add(-leftAfter)
	if svc.Jobs == nil {
		return before, nil
	}
	for _, typ := range jobTypes {
		for _, state := range []jobs.State{jobs.StateQueued, jobs.StateRunning} {
			f := jobs.Filter{Type: typ, State: state}
			for {
				list, next, err := svc.Jobs.List(ctx, f)
				if err != nil {
					return time.Time{}, err
				}
				for _, j := range list {
					if j.CreatedAt.Before(before) {
						before = j.CreatedAt
					}
				}
				if f.Cursor = next; next == "" {
					break
				}
			}
		}
	}
	return before, nil
}

// sweep deletes what work that was cut off left behind, on this server and
// on the cluster's others that answer.
func (m *Module) sweep(ctx context.Context, svc *modules.Services, now time.Time) {
	before, err := m.leftBefore(ctx, svc, now)
	if err != nil {
		if svc.Log != nil && ctx.Err() == nil {
			svc.Log.Warn("backups: finding what work that was cut off left behind", "error", err)
		}
		return
	}
	for _, server := range append([]store.ID{""}, joinedServers(ctx, svc)...) {
		var snapshots, dirs int
		client, err := agentOn(ctx, svc, server)
		if err == nil {
			var serr, derr error
			snapshots, serr = m.sweepSnapshots(ctx, svc, client, now, before)
			dirs, derr = sweepDirs(ctx, client, before)
			err = errors.Join(serr, derr)
		}
		if svc.Log == nil || ctx.Err() != nil {
			continue
		}
		if err != nil {
			svc.Log.Warn("backups: deleting what work that was cut off left behind", "server", server, "error", err)
		}
		if snapshots+dirs > 0 {
			svc.Log.Info("backups: deleted what work that was cut off left behind", "server", server, "snapshots", snapshots, "directories", dirs)
		}
	}
}

// sweepSnapshots deletes the snapshots left behind on a server, and says how
// many.
func (m *Module) sweepSnapshots(ctx context.Context, svc *modules.Services, client agent.Client, now, before time.Time) (int, error) {
	taken, err := agent.TakenSnapshots(ctx, client)
	if err != nil {
		return 0, err
	}
	// The snapshots of a label were taken together, for the same work.
	labels := map[string][]agent.TakenSnapshot{}
	for _, s := range taken {
		labels[s.Label] = append(labels[s.Label], s)
	}
	n := 0
	var errs []error
	var dirs []string
	for _, label := range slices.Sorted(maps.Keys(labels)) {
		left, err := m.leftBehind(ctx, svc, client, label, labels[label], now, before)
		if err != nil {
			errs = append(errs, err)
		}
		if !left {
			continue
		}
		for _, s := range labels[label] {
			if _, err := agent.DeleteSubvolume.Call(ctx, client, agent.SubvolumeInput{Path: s.Path}, agent.CallOptions{}); err != nil {
				errs = append(errs, err)
				continue
			}
			n++
			if dir := path.Dir(s.Path); !slices.Contains(dirs, dir) {
				dirs = append(dirs, dir)
			}
		}
	}
	removeEmpty(ctx, client, dirs, "")
	return n, errors.Join(errs...)
}

// leftBehind reports whether the snapshots of a label are the module's and
// were left behind: a backup's once it ended, a copy's that the next one
// doesn't go from, and those for restore points that nothing lists. A
// schedule this panel doesn't know is another server's, which the disk came
// from, and its snapshots stay.
func (m *Module) leftBehind(ctx context.Context, svc *modules.Services, client agent.Client, label string, snaps []agent.TakenSnapshot, now, before time.Time) (bool, error) {
	takenBefore := func(t time.Time) bool {
		return !slices.ContainsFunc(snaps, func(s agent.TakenSnapshot) bool { return s.Taken.IsZero() || !s.Taken.Before(t) })
	}
	unlisted := now.Add(-unlistedAfter)
	// of is what a label names after how it starts: a backup, a schedule
	// or a replication.
	of := func(start, prefix string) store.ID {
		id, _, _ := strings.Cut(strings.TrimPrefix(label, start), "_")
		return store.ID(prefix + "_" + id)
	}
	switch {
	case strings.HasPrefix(label, labelRun):
		rec, err := m.records().Run(ctx, of(labelRun, prefixRun))
		if err != nil && !store.ErrNotFound.Is(err) {
			return false, err
		}
		return err == nil && rec.Outcome != OutcomeRunning || takenBefore(before), nil
	case strings.HasPrefix(label, labelReplica):
		if !takenBefore(before) {
			return false, nil
		}
		id := of(labelReplica, Replication.Info().Prefix)
		f, ok, err := factsOf[replicationFacts](ctx, m.records(), id)
		if err == nil && !ok {
			var rp *store.Object[ReplicationSpec, ReplicationStatus]
			if rp, err = Replication.Get(ctx, svc.Store, id); err == nil {
				f = replicationFactsOf(rp.Status)
			} else if store.ErrNotFound.Is(err) {
				err = nil
			}
		}
		return err == nil && !slices.ContainsFunc(f.Subvolumes, func(st ReplicaState) bool {
			return slices.ContainsFunc(snaps, func(s agent.TakenSnapshot) bool { return s.Path == st.Copy })
		}), err
	case strings.HasPrefix(label, labelSchedule):
		if !takenBefore(unlisted) {
			return false, nil
		}
		id := of(labelSchedule, Schedule.Info().Prefix)
		if _, err := Schedule.Get(ctx, svc.Store, id); store.ErrNotFound.Is(err) {
			return false, nil
		} else if err != nil {
			return false, err
		}
		points, _, err := m.records().Points(ctx, PointFilter{Source: SourceSnapshot, Origin: id, Snapshot: label, Limit: 1})
		return err == nil && len(points) == 0, err
	case strings.HasPrefix(label, labelRequest):
		if !takenBefore(unlisted) {
			return false, nil
		}
		if _, err := m.records().Point(ctx, SourceRequest+":"+label); !ErrNoPoint.Is(err) {
			return false, err
		}
		described, err := pointDescribed(ctx, client, label)
		return err == nil && !described, err
	}
	return false, nil
}

// pointDescribed reports whether a snapshot taken on request has its
// description on a server, from which it is listed as a restore point.
func pointDescribed(ctx context.Context, client agent.Client, label string) (bool, error) {
	st, err := agent.StatPath.Call(ctx, client, agent.PathInput{Path: pointDir(label) + "/point.json"}, agent.CallOptions{})
	if errors.Is(err, system.ErrNotFound) || agent.ErrNotFound.Is(err) {
		return false, nil
	}
	return st.Exists, err
}

// sweepDirs deletes the directories of work that was cut off on a server: what
// a backup had put together, what a restore or a check had brought back, and
// the dumps of a snapshot that never came to be. It says how many.
func sweepDirs(ctx context.Context, client agent.Client, before time.Time) (int, error) {
	n := 0
	var errs []error
	old := func(e system.FileInfo) bool {
		// A restore gives directories the times they had, but not when they
		// last changed.
		last := e.ModTime
		if e.ChangeTime.After(last) {
			last = e.ChangeTime
		}
		return e.IsDir() && last.Before(before)
	}
	each := func(parent string, left func(name string) (bool, error)) {
		list, err := agent.ListDir.Call(ctx, client, agent.PathInput{Path: parent}, agent.CallOptions{})
		if errors.Is(err, system.ErrNotFound) || agent.ErrNotFound.Is(err) {
			return
		}
		if err != nil {
			errs = append(errs, err)
			return
		}
		for _, e := range list.Entries {
			if !old(e) {
				continue
			}
			gone, err := left(path.Base(e.Path))
			// Deleting what came before takes a while, and new work makes
			// the directories it uses again.
			if err == nil && gone {
				var st agent.PathInfo
				if st, err = agent.StatPath.Call(ctx, client, agent.PathInput{Path: e.Path}, agent.CallOptions{}); err == nil && st.Exists && old(st.Info) {
					if _, err = agent.RemovePath.Call(ctx, client, agent.RemovePathInput{Path: e.Path, Recursive: true}, agent.CallOptions{}); err == nil {
						n++
					}
				}
			}
			if err != nil {
				errs = append(errs, err)
			}
		}
	}
	each(StagingDir, func(name string) (bool, error) {
		// What a restore keeps aside of it goes too, the VPN's keys say.
		_, err := ForgetRestored.Call(ctx, client, RestoredInput{Target: StagingDir + "/" + name}, agent.CallOptions{})
		return true, err
	})
	each(PointsDir, func(label string) (bool, error) {
		if !requestLabelPattern.MatchString(label) {
			return false, nil
		}
		described, err := pointDescribed(ctx, client, label)
		return !described, err
	})
	return n, errors.Join(errs...)
}
