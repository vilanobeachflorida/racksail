package web

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A restore of a site's files, and the import of an archive that brings
// them, put them in place while the site is there already. Until they are,
// the site is set up and nothing of it starts, deploys or goes live: it would
// run on files that are about to be replaced, or fetch new ones where the old
// ones are about to be.

// awaitsData reports whether a site waits for its files to be put in place,
// which has it reconciled once they are.
func (m *Module) awaitsData(ctx context.Context, rd store.Reader, id store.ID) (bool, error) {
	return capabilities.AwaitsData(ctx, m.caps(), rd, id)
}

// mayRun refuses what runs or replaces the files of a site that waits for
// them.
func (m *Module) mayRun(ctx context.Context, rd store.Reader, id store.ID, name string) error {
	if waits, err := m.awaitsData(ctx, rd, id); err != nil || !waits {
		return err
	}
	return ErrAwaitsData.New("name", name)
}

// starts reports whether steps start a unit.
func starts(steps []agent.Step, unit string) bool {
	return slices.ContainsFunc(steps, func(step agent.Step) bool {
		if step.Op != agent.StartUnit.Name() {
			return false
		}
		var in agent.UnitInput
		b, err := json.Marshal(step.Input)
		return err == nil && json.Unmarshal(b, &in) == nil && in.Name == unit
	})
}

// siteControl is what stops or starts a site around a restore.
func siteControl(r *store.Resource, steps func(*store.Object[SiteSpec, SiteStatus]) []agent.Step) ([]agent.Step, error) {
	s, err := Site.Decode(r)
	if err != nil {
		return nil, err
	}
	return steps(s), nil
}

// ownUnits are the units of a site alone, without those of its account's
// Apache, which serves the account's other sites too.
func ownUnits(s *store.Object[SiteSpec, SiteStatus]) []string {
	base := baseOfDir(s.Status.Dir)
	return slices.DeleteFunc(slices.Clone(s.Status.Units), func(u string) bool { return base == "" || !strings.HasPrefix(u, base) })
}

// stopSteps stop what runs of a site: first what would start it again, then
// what hands it its visitors, then its processes, down to a job that runs.
func stopSteps(s *store.Object[SiteSpec, SiteStatus]) []agent.Step {
	base := baseOfDir(s.Status.Dir)
	order := func(u string) int {
		switch {
		case strings.HasSuffix(u, ".timer"):
			return 0
		case strings.HasSuffix(u, ".socket"):
			return 1
		case roleOf(base, u) == roleProxy:
			return 2
		}
		return 3
	}
	units := ownUnits(s)
	slices.SortStableFunc(units, func(a, b string) int { return cmp.Compare(order(a), order(b)) })
	var steps []agent.Step
	for _, u := range units {
		steps = append(steps, agent.StopUnit.Step(agent.UnitInput{Name: u}))
	}
	return steps
}

// startSteps start what a site has running all the time, and what wakes the
// rest: its first visitor finds it on the files that are there now. The PHP of
// a site behind the account's Apache starts with that one alone, so it is only
// started again if Apache runs, and stops by itself otherwise.
func startSteps(s *store.Object[SiteSpec, SiteStatus]) []agent.Step {
	if s.Spec.Suspended != nil {
		return nil
	}
	base := baseOfDir(s.Status.Dir)
	var steps []agent.Step
	for _, u := range ownUnits(s) {
		in := agent.UnitInput{Name: u}
		switch role := roleOf(base, u); {
		case strings.HasSuffix(u, ".timer"), strings.HasSuffix(u, ".socket"), role == roleWorker, role == roleWeb && s.Spec.AlwaysOn && s.Spec.Stack != StackApache:
			steps = append(steps, agent.StartUnit.Step(in))
		case role == roleWeb && s.Spec.Stack == StackApache:
			steps = append(steps, agent.RestartUnit.Step(in))
		}
	}
	return steps
}

// filesBack sets right what goes by a site's files once a restore has put them
// back: the edge is let in to them as they are on this server, and the release
// that was live when they were kept is live.
func (m *Module) filesBack(ctx context.Context, r *store.Resource) error {
	s, err := Site.Decode(r)
	if err != nil || s.Spec.Stack == StackIncus {
		return err
	}
	svc := m.svc()
	client, err := m.agentOf(ctx, svc, s.Server)
	if err != nil {
		return err
	}
	site := SiteDir{Account: accountOfDir(s.Status.Dir), Name: s.Spec.Name}
	_, err = EnsureEdgeAccess.Call(ctx, client, EdgeAccessInput{Site: site, Again: true}, agent.CallOptions{Owner: s.ID})
	return errors.Join(err, m.liveAgain(ctx, svc, client, s, site))
}

// liveAgain has a site go on with the release that is live in the files a
// restore put back. Its settings name the one that was live before, which the
// site's next reconcile would go back to.
func (m *Module) liveAgain(ctx context.Context, svc *modules.Services, client agent.Client, s *store.Object[SiteSpec, SiteStatus], site SiteDir) error {
	if !released(s.Spec) {
		return nil
	}
	list, err := ListReleases.Call(ctx, client, ListReleasesInput{Site: site}, agent.CallOptions{})
	if err != nil {
		return err
	}
	if !readyRelease(list.Releases, list.Live) || releaseFor(s.Spec, list.Releases) == list.Live {
		return nil
	}
	spec := s.Spec
	spec.Release = list.Live
	cs, err := svc.Pipeline.Submit(ctx, changeset.Request{
		Actor: recordsActor(), Title: "Go on with release " + list.Live + " of " + siteTitle(s.Spec) + ", which was live in what was restored",
		Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Site.Name(), ID: s.ID, Spec: mustJSON(spec)}},
	})
	if err != nil {
		return err
	}
	// The site is reconciled again once the restore is over, which has to
	// find the release in its settings.
	job, err := svc.Jobs.Wait(ctx, cs.Job)
	if err != nil {
		return err
	}
	if job.Error != nil {
		return fmt.Errorf("release %s of %s: %s", list.Live, siteTitle(s.Spec), job.Error.Message)
	}
	return nil
}
