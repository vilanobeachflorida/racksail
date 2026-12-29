package storage

import (
	"context"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

type underWay struct{ m *Module }

var _ capabilities.WorkUnderWay = underWay{}

// UnderWay implements capabilities.WorkUnderWay: what the pools' own
// services do now, and burn-in tests.
func (u underWay) UnderWay(ctx context.Context, rd store.Reader) ([]capabilities.Work, error) {
	pools, err := serverPools(ctx, rd)
	if err != nil {
		return nil, err
	}
	var running []*jobs.Job
	if svc := u.m.services(); svc != nil && svc.Jobs != nil {
		if running, _, err = svc.Jobs.List(ctx, jobs.Filter{State: jobs.StateRunning, Limit: store.MaxLimit}); err != nil {
			return nil, err
		}
	}
	var out []capabilities.Work
	for _, p := range pools {
		// Another server of the cluster goes on while this one restarts.
		if p.Server != "" {
			continue
		}
		followed := slices.ContainsFunc(running, func(j *jobs.Job) bool {
			return j.Resource == p.ID && slices.Contains([]string{JobReplace, JobRemove, JobRepair}, j.Type)
		})
		out = append(out, poolWork(p.Spec, p.Status, followed)...)
	}
	for _, j := range running {
		// The job goes on after a restart of the panel. One of the server
		// ends the test it follows.
		if j.Type == JobBurnIn {
			out = append(out, capabilities.Work{Title: j.Title, After: capabilities.WorkEnds, Job: j.ID})
		}
	}
	return out, nil
}

// poolWork is what goes on in a pool now. followed says that a job follows
// a disk's rebuild or removal, or a repair, with the parity's sync that ends
// it: the job goes on when the server is back, and has them do so too.
func poolWork(s PoolSpec, st PoolStatus, followed bool) []capabilities.Work {
	var out []capabilities.Work
	add := func(title, after string) { out = append(out, capabilities.Work{Title: title, After: after}) }
	if p := st.Parity; p != nil && p.Sync == "running" && !followed {
		if st.ParityBuilt {
			add("Bring the parity of the pool "+s.Name+" up to date", capabilities.WorkWaits)
		} else {
			// The pool's reconcile starts it again until it is done once,
			// and SnapRAID goes on from what it saved.
			add("Build the parity of the pool "+s.Name, capabilities.WorkGoesOn)
		}
	}
	if r := st.Rebuild; r != nil && !followed {
		switch r.Action {
		case "resync", "recover", "resilver", "fix":
			add("Rebuild the pool "+s.Name, capabilities.WorkGoesOn)
		case "reshape":
			add("Change the layout of the pool "+s.Name, capabilities.WorkGoesOn)
		case "balance":
			// Btrfs gives up a balance whose program is stopped.
			add("Change the layout of the pool "+s.Name, capabilities.WorkEnds)
		}
	}
	if st.Scrub.Running {
		after := capabilities.WorkWaits
		if s.Type == TypeZFS {
			after = capabilities.WorkGoesOn
		}
		add("Scrub the pool "+s.Name, after)
	}
	if st.Mover == "running" {
		add("Move the new files of the pool "+s.Name+" off its cache", capabilities.WorkWaits)
	}
	return out
}
