package backups

import (
	"context"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

var (
	_ modules.TransitionPlanner       = (*Module)(nil)
	_ modules.ServerTransitionPlanner = (*Module)(nil)
)

// PlanTransition implements modules.TransitionPlanner. Turning the module
// off stops its scheduler, which Stop does, and keeps everything. Removing
// it deletes restic's cache and what backups put together while they ran;
// without its data it also deletes the snapshots it took, on a schedule
// and on request, with what describes them and the archives it made.
// Repositories stay where they are, at their destinations and on this
// server's disks alike: they are the backups, which may be all that is
// left of something. It plans for the server the request names, the
// panel's own when it names none.
func (m *Module) PlanTransition(ctx context.Context, req modules.TransitionRequest) (reconcile.Plan, error) {
	if !req.Remove {
		return reconcile.Plan{}, nil
	}
	var plan reconcile.Plan
	remove := func(title, p string) {
		plan.Steps = append(plan.Steps, agent.RemovePath.Titled(title, agent.RemovePathInput{Path: p, Recursive: true}))
	}
	remove("Delete restic's cache", CacheDir)
	remove("Delete what backups and restores put together", StagingDir)
	plan.Steps = append(plan.Steps, RemoveRunFiles.Titled("Delete what runs of restic kept while they ran", agent.Empty{}))
	if req.KeepData {
		return plan, nil
	}
	var seen []string
	for _, source := range []string{SourceSnapshot, SourceRequest} {
		f := PointFilter{Source: source, Limit: maxPage}
		for {
			points, next, err := m.records().Points(ctx, f)
			if err != nil {
				return plan, err
			}
			for _, p := range points {
				for _, mt := range p.Mounts {
					if store.ID(mt.Server) != req.Server || !ownSnapshot(mt.Path) || slices.Contains(seen, mt.Path) {
						continue
					}
					seen = append(seen, mt.Path)
					plan.Steps = append(plan.Steps, agent.DeleteSubvolume.Titled("Delete the snapshot of "+mt.Source, agent.SubvolumeInput{Path: mt.Path}))
				}
			}
			if next == "" {
				break
			}
			f.Cursor = next
		}
	}
	remove("Delete what describes the snapshots taken on request", PointsDir)
	remove("Delete the account archives", ArchivesDir)
	remove("Delete the backups' own directory", WorkDir)
	return plan, nil
}

// PlanServerTransition implements modules.ServerTransitionPlanner: on
// another server of a cluster, where backups, snapshots, restores and
// archives of what runs there ran, removing the module deletes what they
// left there as on the panel's own server.
func (m *Module) PlanServerTransition(ctx context.Context, req modules.TransitionRequest) (reconcile.Plan, error) {
	return m.PlanTransition(ctx, req)
}

// ownSnapshot reports whether a snapshot is one the module took itself,
// by its label, rather than one a change set took, which the change
// pipeline deletes.
func ownSnapshot(p string) bool {
	i := strings.Index(p, agent.SnapshotDir+"/")
	if i < 0 {
		return false
	}
	label, _, _ := strings.Cut(p[i+len(agent.SnapshotDir)+1:], "/")
	for _, prefix := range []string{labelRun, labelSchedule, labelRequest, labelReplica} {
		if strings.HasPrefix(label, prefix) {
			return true
		}
	}
	return false
}
