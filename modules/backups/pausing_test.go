package backups

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// allGoOn checks that none of an account's sites is still paused.
func (te *testEnv) allGoOn(t *testing.T, slug string, sites ...string) {
	t.Helper()
	for _, name := range sites {
		if te.exists(siteDir(slug, name) + "/" + pausedFile) {
			t.Errorf("%s is still paused", name)
		}
	}
}

// did is where in what the machine did, since it was asked to forget it, the
// first call of an operation on a target is.
func (te *testEnv) did(op string, target func(string) bool) int {
	return slices.IndexFunc(te.Machine.Calls(), func(c sim.Call) bool { return c.Area+"."+c.Op == op && target(c.Target) })
}

// What writes to files is paused while they are snapshotted, so the backup
// holds them as they were then, and for no longer: dumps, which may take
// hours, are written before.
func TestBackupsPauseForTheSnapshotsOnly(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, slug := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	te.site(t, scope, "shop", map[string]string{"index.php": "hello"})
	te.database(t, scope, "shop")
	dest := te.destination(t, "disk")
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{Accounts: []store.ID{scope.ID}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	te.pauses.turnOn(nil)
	te.Machine.ResetCalls()
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	te.allGoOn(t, slug, "blog", "shop")
	is := func(want string) func(string) bool { return func(got string) bool { return got == want } }
	dumped := te.did("files.write", func(p string) bool { return strings.HasSuffix(p, "/dump.sql") })
	paused := te.did("files.write", is(siteDir(slug, "blog")+"/"+pausedFile))
	taken := te.did("btrfs.snapshot", func(string) bool { return true })
	wentOn := te.did("files.remove", is(siteDir(slug, "blog")+"/"+pausedFile))
	if !(0 <= dumped && dumped < paused && paused < taken && taken < wentOn) {
		t.Errorf("the dump was written at %d, the site paused at %d, its snapshot taken at %d, and it went on at %d", dumped, paused, taken, wentOn)
	}
	points := te.points(t, PointFilter{Source: SourceBackup})
	if len(points) != 1 {
		t.Fatalf("the backups are %+v", points)
	}
	repo, err := te.m.repoOf(ctx, te.Services, dest.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"blog", "shop"} {
		list, err := ListFiles.Call(ctx, te.Agent, FilesInput{Repo: repo, Snapshot: points[0].Snapshot, Dir: siteDir(slug, name), Limit: 100}, agent.CallOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(list.Entries, func(e FileEntry) bool { return path.Base(e.Path) == pausedFile }) {
			t.Errorf("the backup holds %s from when it wasn't paused: %+v", name, list.Entries)
		}
	}
}

// Whatever goes wrong while things are paused, they go on: one that can't be
// paused, snapshots that can't be taken, and a backup that is stopped then.
func TestWhatABackupPausedGoesOn(t *testing.T) {
	sites := []string{"blog", "forum", "shop"}
	for name, tc := range map[string]struct {
		breaks func(te *testEnv, slug string)
		stop   bool
		want   string
	}{
		"one can't be paused": {want: OutcomeSucceeded, breaks: func(te *testEnv, slug string) {
			te.Machine.FailNext("files.write", siteDir(slug, "forum")+"/"+pausedFile, errors.New("no such container"))
		}},
		"one doesn't go on at first": {want: OutcomeSucceeded, breaks: func(te *testEnv, slug string) {
			te.Machine.FailNext("files.remove", siteDir(slug, "shop")+"/"+pausedFile, errors.New("the engine doesn't answer"))
		}},
		"the backup is stopped": {want: OutcomeFailed, stop: true},
	} {
		t.Run(name, func(t *testing.T) {
			te := newEnv(t)
			te.key(t)
			scope, slug := te.account(t)
			for _, s := range sites {
				te.site(t, scope, s, map[string]string{"index.html": s})
			}
			dest := te.destination(t, "disk")
			pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{Accounts: []store.ID{scope.ID}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
			if tc.breaks != nil {
				tc.breaks(te, slug)
			}
			var asked []string
			te.pauses.turnOn(func(ctx context.Context, name string) {
				if asked = append(asked, name); !tc.stop || len(asked) < len(sites) {
					return
				}
				// Two are paused when the backup is stopped.
				for _, j := range te.jobsOf(t, jobRun, pol.ID) {
					if _, err := te.Queue.Cancel(context.Background(), j.ID); err != nil {
						t.Error(err)
					}
				}
				soon(t, "the backup's end", ctx.Done())
			})
			rec := te.run(t, pol)
			if rec.Outcome != tc.want || len(asked) != len(sites) {
				t.Errorf("the backup = %s: %s, and %v were asked to pause", rec.Outcome, rec.Message, asked)
			}
			// One that didn't go on is reconciled, which starts it again.
			eventually(t, "all of them going on", func() bool {
				return !slices.ContainsFunc(sites, func(s string) bool { return te.exists(siteDir(slug, s) + "/" + pausedFile) })
			})
		})
	}
}

// A snapshot asked for before a change, and an archive, let what they paused
// go on also when they fail.
func TestWhatOtherSnapshotsPausedGoesOn(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, slug := te.account(t)
	site := te.site(t, scope, "shop", map[string]string{"index.php": "v1"})
	te.pauses.turnOn(nil)
	res, err := te.Store.Get(ctx, site)
	if err != nil {
		t.Fatal(err)
	}
	snaps, err := capabilities.Snapshots.Get(te.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	steps, err := snaps.Before(ctx, te.Store, capabilities.SnapshotRequest{Resource: res, Reason: "Before updating to 2.0"})
	if err != nil {
		t.Fatal(err)
	}
	// The update that would follow doesn't run without its snapshot.
	steps = append(steps, agent.WriteFile.Step(agent.WriteFileInput{Path: siteDir(slug, "shop") + "/index.php", Content: []byte("v2"), Mode: 0o644}))
	i := slices.IndexFunc(steps, func(s agent.Step) bool { return s.Op == TakeSnapshot.Name() })
	if i < 0 {
		t.Fatalf("no step takes the snapshot: %+v", steps)
	}
	te.Machine.FailNext("files.write", pointDir(steps[i].Input.(TakeSnapshotInput).Label)+"/point.json", errors.New("the disk is full"))
	if _, err := agent.Execute(ctx, te.Agent, steps, agent.CallOptions{}, nil); err == nil {
		t.Error("the snapshot worked on a full disk")
	}
	te.allGoOn(t, slug, "shop")
	if got := te.read(t, siteDir(slug, "shop")+"/index.php"); got != "v1" {
		t.Errorf("the update went on without its snapshot: %q", got)
	}

	export, err := te.archive.Export(ctx, te.Store, res, "/srv/racksail/archives")
	if err != nil {
		t.Fatal(err)
	}
	data := "/srv/racksail/archives/shop.tar"
	export.Steps = []agent.Step{agent.WriteFile.Step(agent.WriteFileInput{Path: data, Mode: 0o600})}
	te.archive.Exported(site, export)
	te.Machine.FailNext("files.write", data, errors.New("the disk is full"))
	id := store.NewID(Archive.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Archive acme", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Archive.Name(), ID: id, Scope: scope, Spec: modulestest.JSON(t, ArchiveSpec{Secrets: SecretsOmit}),
	}}})
	statusOf(t, te, Archive, id, "the archive's failure in its status", func(st ArchiveStatus) bool { return st.State == StateFailed })
	te.allGoOn(t, slug, "shop")
}

// Databases are dumped after the rest, so that little time passes between
// their dumps and the snapshots of the files they name.
func TestDatabasesAreDumpedLast(t *testing.T) {
	steps := func(context.Context, *store.Resource, string) ([]agent.Step, error) { return nil, nil }
	w := scopeWork{Resources: []workResource{
		{Title: "app"},
		{Title: "a database", Backup: capabilities.Backup{Dump: steps, DumpLast: true}},
		{Title: "another database", Backup: capabilities.Backup{Dump: steps, DumpLast: true}},
		{Title: "a machine", Backup: capabilities.Backup{Dump: steps}},
		{Title: "a mailbox", Backup: capabilities.Backup{Dump: steps}},
	}}
	var got []string
	for _, r := range w.dumped() {
		got = append(got, r.Title)
	}
	if want := []string{"a machine", "a mailbox", "a database", "another database"}; !slices.Equal(got, want) {
		t.Errorf("a backup dumps %v, want %v", got, want)
	}
	if w.Resources[1].Title != "a database" {
		t.Error("ordering the dumps changed the order of the work")
	}
}
