package backups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Once a month, at a moment of its own, each destination is checked: restic
// checks the repository's structure and reads part of its data back, a
// different part each month; then a sample of the newest backup is restored
// into a scratch directory and every file read back and compared with what the
// repository says it holds.

// readBackMost is how much of a destination that isn't on the server a check
// reads back at most, which takes a day over a slow line.
const readBackMost = 200 << 30

// checkPart is the part of a destination's data a check reads back, as
// restic's --read-data-subset takes it: a twelfth, so a year reads it all, or
// less of a large one elsewhere. restic tells no more than 256 parts apart.
func checkPart(d *store.Object[DestinationSpec, DestinationStatus], size int64, at time.Time) string {
	parts := int64(12)
	if d.Spec.Type != TypeLocal {
		parts = min(max(parts, (size+readBackMost-1)/readBackMost), 256)
	}
	month := int64(at.Year())*12 + int64(at.Month()) - 1
	return strconv.FormatInt(month%parts+1, 10) + "/" + strconv.FormatInt(parts, 10)
}

// checkArgs are what a check job checks.
type checkArgs struct {
	Destination store.ID `json:"destination"`
	Manual      bool     `json:"manual,omitempty"`
}

func systemActor() *auth.Actor { return auth.System("backups") }

// enqueueCheck starts a destination's check and restore test.
func (m *Module) enqueueCheck(ctx context.Context, svc *modules.Services, d *store.Object[DestinationSpec, DestinationStatus], manual bool, actor *auth.Actor) (*jobs.Job, error) {
	if j, ok := running(ctx, svc.Jobs, jobCheck, d.ID); ok {
		return j, nil
	}
	if actor == nil {
		actor = systemActor()
	}
	return svc.Jobs.Enqueue(ctx, jobCheck, checkArgs{Destination: d.ID, Manual: manual}, jobs.Options{Title: "Check " + d.Spec.Name, Actor: actor, Resource: d.ID})
}

// runCheck checks a destination's repository and test-restores a sample
// of its newest backup.
func (m *Module) runCheck(ctx context.Context, job *jobs.Job, raw json.RawMessage, r jobs.Reporter) (any, error) {
	var args checkArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	svc := m.services()
	if svc == nil {
		return nil, errors.New("the backups module isn't started")
	}
	d, err := Destination.Get(ctx, svc.Store, args.Destination)
	if err != nil {
		return nil, err
	}
	release, err := m.acquire(ctx, r, shared("destination", d.ID))
	if err != nil {
		return nil, err
	}
	defer release()
	started := m.clock()
	part := checkPart(d, factsOr(ctx, m.records(), d.ID, destinationFactsOf(d.Status)).SizeBytes, started)
	found(ctx, m, d.ID, func(f *destinationFacts) { f.CheckTried = started })
	repo, err := m.repoOf(ctx, svc, d.ID, r)
	if err != nil {
		return nil, err
	}
	r.Progress(0, 2, "Checking "+d.Spec.Name+" and reading part "+part+" of its data back")
	check := TestRecord{ID: store.NewID("bktest"), Destination: d.ID, Kind: TestCheck, Started: started, Job: job.ID, Manual: args.Manual}
	res, err := Check.Call(ctx, svc.Agent, CheckInput{Repo: repo, ReadData: part}, agent.CallOptions{Owner: d.ID})
	if err != nil || !res.Passed {
		// A check that is stopped finds something wrong too.
		m.stopping(ctx)
	}
	if stopped := jobs.Stopped(ctx); stopped != nil && !i18n.ErrTimeout.Is(stopped) {
		// It found nothing out, and is still due.
		return nil, stopped
	} else if stopped != nil {
		err = stopped
	}
	// What it found is kept even if it ran out of time.
	record := context.WithoutCancel(ctx)
	if err != nil {
		check.Passed, check.Message = false, m.said(err)
	} else {
		check.Passed, check.Problems = res.Passed, res.Errors
		if !res.Passed && len(res.Errors) > 0 {
			check.Message = res.Errors[0]
		}
	}
	check.Finished = m.clock()
	if err := m.recordTest(record, svc, d, check); err != nil {
		return nil, err
	}
	if stopped := jobs.Stopped(ctx); stopped != nil {
		return nil, stopped
	}
	r.Progress(1, 2, "Restoring a sample of the newest backup")
	test := m.restoreTest(ctx, svc, d, repo, job, args.Manual, r)
	if !test.Passed {
		m.stopping(ctx)
	}
	if stopped := jobs.Stopped(ctx); stopped != nil {
		return nil, stopped
	}
	if err := m.recordTest(ctx, svc, d, test); err != nil {
		return nil, err
	}
	r.Progress(2, 2, "Done")
	if !check.Passed || !test.Passed {
		msg := check.Message
		if check.Passed {
			msg = test.Message
		}
		return nil, ErrRestic.New("action", "pass its check", "destination", d.Spec.Name, "reason", msg)
	}
	return []TestRecord{check, test}, nil
}

// A restore test asks for each file of its sample by name. So many small
// ones, such as mail, are a sample long before they make up the megabytes
// the settings allow, and each of the backup's directories gives some.
const (
	testSampleFiles = 2000
	testSampleShare = 50
)

// restoreTest restores a sample of a destination's newest backup into a
// scratch directory, reads every file back and compares it.
func (m *Module) restoreTest(ctx context.Context, svc *modules.Services, d *store.Object[DestinationSpec, DestinationStatus], repo Repo, job *jobs.Job, manual bool, r jobs.Reporter) (test TestRecord) {
	test = TestRecord{ID: store.NewID("bktest"), Destination: d.ID, Kind: TestRestore, Started: m.clock(), Job: job.ID, Manual: manual}
	// The result says when the test ended, however it ended.
	defer func() { test.Finished = m.clock() }()
	points, _, err := m.records().Points(ctx, PointFilter{Destination: d.ID, Limit: 1})
	if err != nil || len(points) == 0 {
		test.Passed, test.Message = true, "There is no backup to test yet."
		if err != nil {
			test.Passed, test.Message = false, m.said(err)
		}
		return test
	}
	p := points[0]
	test.Point = p.ID
	budget := int64(m.settingsOf(ctx).TestSampleMB) << 20
	var include []string
	var want int64
	expected := map[string]int64{}
	dirs := p.AllPaths()
	for i, dir := range dirs {
		// What is left goes to the directories that are left.
		left := testSampleFiles - len(include)
		if want >= budget || left == 0 {
			break
		}
		share := min(left, max(left/(len(dirs)-i), testSampleShare))
		list, err := ListFiles.Call(ctx, svc.Agent, FilesInput{Repo: repo, Snapshot: p.Snapshot, Dir: dir, Recursive: true, Limit: 5000}, agent.CallOptions{Owner: d.ID})
		if err != nil {
			test.Problems = appendProblem(test.Problems, dir+": "+m.said(err))
			continue
		}
		for _, e := range list.Entries {
			// A file whose name isn't text can only be restored with the
			// directory it is in.
			if e.Type != "file" || want+e.Size > budget || !nameable(e.Path) {
				continue
			}
			if share == 0 {
				break
			}
			share--
			include = append(include, e.Path)
			expected[e.Path] = e.Size
			want += e.Size
		}
	}
	if len(include) == 0 {
		test.Passed = len(test.Problems) == 0
		test.Message = firstNonEmpty(strings.Join(test.Problems, "; "), "The newest backup holds no files to test.")
		return test
	}
	scratch := StagingDir + "/test-" + idPart(test.ID)
	defer func() {
		_, _ = agent.RemovePath.Call(context.WithoutCancel(ctx), svc.Agent, agent.RemovePathInput{Path: scratch, Recursive: true}, agent.CallOptions{})
	}()
	res, err := RestoreFiles.Call(ctx, svc.Agent, RestoreInput{Repo: repo, Snapshot: p.Snapshot, Include: include, Target: scratch, Verify: true}, agent.CallOptions{Owner: d.ID})
	if err != nil {
		test.Passed, test.Message = false, m.said(err)
		return test
	}
	test.Files, test.Bytes = res.Summary.FilesRestored, res.Summary.BytesRestored
	var names []string
	for _, p := range include {
		names = append(names, strings.TrimPrefix(p, "/"))
	}
	sums, err := HashFiles.Call(ctx, svc.Agent, HashInput{Dir: scratch, Names: names}, agent.CallOptions{Owner: d.ID})
	if err != nil {
		test.Passed, test.Message = false, "A restored file couldn't be read back: "+m.said(err)
		return test
	}
	for _, s := range sums.Files {
		if size := expected["/"+s.Name]; size != s.Size {
			test.Problems = appendProblem(test.Problems, fmt.Sprintf("/%s came back with %d bytes, not %d", s.Name, s.Size, size))
		}
	}
	test.Passed = len(test.Problems) == 0
	if !test.Passed {
		test.Message = test.Problems[0]
	}
	r.Log(slog.LevelInfo, "Restored a sample", "files", test.Files, "bytes", test.Bytes)
	return test
}

// recordTest keeps a check's or test's result, in the destination's
// status too, and says how it went.
func (m *Module) recordTest(ctx context.Context, svc *modules.Services, d *store.Object[DestinationSpec, DestinationStatus], t TestRecord) error {
	if err := m.records().PutTest(ctx, t); err != nil {
		return err
	}
	sum := &TestSummary{At: t.Started, Passed: t.Passed, Message: t.Message}
	found(ctx, m, d.ID, func(f *destinationFacts) {
		if t.Kind == TestCheck {
			f.Check = sum
		} else {
			f.Test = sum
		}
	})
	e := events.Event{Subject: d.ID, Kind: Destination.Name(), Scope: d.Scope, Severity: events.SeverityInfo}
	switch {
	case t.Kind == TestCheck && t.Passed:
		e.Type, e.Message = EventCheckPassed, "The check of "+d.Spec.Name+" found nothing wrong."
	case t.Kind == TestCheck:
		e.Type, e.Severity, e.Message = EventCheckFailed, events.SeverityError, "The check of "+d.Spec.Name+" found something wrong: "+t.Message
	case t.Passed:
		e.Type, e.Message = EventTestPassed, "The restore test of "+d.Spec.Name+" restored what it should have."
	default:
		e.Type, e.Severity, e.Message = EventTestFailed, events.SeverityError, "The restore test of "+d.Spec.Name+" failed: "+t.Message
	}
	publish(ctx, svc, e, TestEvent{Test: t.ID, Destination: d.Spec.Name, Kind: t.Kind, Message: t.Message})
	return nil
}

// pruneArgs are what a prune job prunes.
type pruneArgs struct {
	Destination store.ID `json:"destination"`
}

// enqueuePrune starts giving back a destination's space.
func (m *Module) enqueuePrune(ctx context.Context, svc *modules.Services, d *store.Object[DestinationSpec, DestinationStatus], actor *auth.Actor) (*jobs.Job, error) {
	if j, ok := running(ctx, svc.Jobs, jobPrune, d.ID); ok {
		return j, nil
	}
	if actor == nil {
		actor = systemActor()
	}
	return svc.Jobs.Enqueue(ctx, jobPrune, pruneArgs{Destination: d.ID}, jobs.Options{Title: "Give back space at " + d.Spec.Name, Actor: actor, Resource: d.ID})
}

// runPrune forgets what each policy that uses a destination no longer
// keeps there, removes the data no backup uses, and measures the
// repository.
func (m *Module) runPrune(ctx context.Context, job *jobs.Job, raw json.RawMessage, r jobs.Reporter) (any, error) {
	var args pruneArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	svc := m.services()
	if svc == nil {
		return nil, errors.New("the backups module isn't started")
	}
	d, err := Destination.Get(ctx, svc.Store, args.Destination)
	if err != nil {
		return nil, err
	}
	release, err := m.acquire(ctx, r, alone("destination", d.ID).yielding(job.ID))
	if err != nil {
		return nil, err
	}
	defer release()
	// How long it waited for that doesn't count.
	ctx, stop := context.WithTimeoutCause(ctx, longestAlone, i18n.ErrTimeout.Wrap(context.DeadlineExceeded, "what", job.Title))
	defer stop()
	started := m.clock()
	found(ctx, m, d.ID, func(f *destinationFacts) { f.PruneTried = started })
	repo, err := m.repoOf(ctx, svc, d.ID, r)
	if err == nil {
		// Forgetting without some of the backups there, or giving their space
		// back without some of the files, could only do harm.
		err = m.opens(ctx, svc.Agent, d, repo, r)
	}
	if err != nil {
		return nil, err
	}
	policies, _, err := Policy.List(ctx, svc.Store, store.Query{Index: map[string]string{"destination": string(d.ID)}, Limit: store.MaxLimit})
	if err != nil {
		return nil, err
	}
	removed := 0
	for i, pol := range policies {
		if pol.Deleted() {
			continue
		}
		r.Progress(int64(i), int64(len(policies)+2), "Forgetting what "+pol.Spec.Name+" no longer keeps")
		var groups []ForgetGroup
		if data, err := capabilities.Data.Get(svc.Capabilities); err == nil {
			work, keep, err := m.planAll(ctx, svc, pol, data)
			if err == nil {
				groups = forgetGroups(pol.ID, work, pol.Spec.Keep, keep)
			}
		}
		if len(groups) == 0 {
			groups = []ForgetGroup{{Tags: []string{"racksail", tag("policy", string(pol.ID))}, Keep: pol.Spec.Keep}}
		}
		res, err := Forget.Call(ctx, svc.Agent, ForgetInput{Repo: repo, Groups: groups}, agent.CallOptions{Owner: d.ID})
		if err != nil {
			return nil, err
		}
		var gone []string
		for _, id := range res.Removed {
			gone = append(gone, backupPointID(d.ID, id))
		}
		removed += len(gone)
		if err := m.records().DeletePoints(ctx, gone); err != nil {
			return nil, err
		}
	}
	r.Progress(int64(len(policies)), int64(len(policies)+2), "Giving back the space of forgotten backups")
	if _, err := Prune.Call(ctx, svc.Agent, RepoInput{Repo: repo}, agent.CallOptions{Owner: d.ID}); err != nil {
		return nil, err
	}
	stats, err := RepositoryStats.Call(ctx, svc.Agent, RepoInput{Repo: repo}, agent.CallOptions{Owner: d.ID})
	now := m.clock()
	found(ctx, m, d.ID, func(f *destinationFacts) {
		f.LastPrune = now
		if err == nil {
			f.SizeBytes, f.Snapshots, f.MeasuredAt = stats.SizeBytes, stats.Snapshots, now
		}
	})
	r.Progress(int64(len(policies)+2), int64(len(policies)+2), "Done")
	return map[string]int{"forgotten": removed}, nil
}

// planAll is what a policy backs up at every frequency, with the
// retention of the accounts their plans keep apart.
func (m *Module) planAll(ctx context.Context, svc *modules.Services, pol *store.Object[PolicySpec, PolicyStatus], data capabilities.DataContributions) ([]scopeWork, map[store.Scope]Retention, error) {
	var all []scopeWork
	keep := map[store.Scope]Retention{}
	for _, f := range m.frequencies(ctx, svc, pol) {
		work, k, err := m.planRun(ctx, svc, pol, f, data)
		if err != nil {
			return nil, nil, err
		}
		all = append(all, work...)
		for s, r := range k {
			keep[s] = r
		}
	}
	return all, keep, nil
}
