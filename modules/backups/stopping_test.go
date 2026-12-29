package backups

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// running is whether a site's program runs on the panel's own server.
func (te *testEnv) running(slug, name string) bool { return te.exists(runningFile(slug, name)) }

// nightly backs up an account and returns the backup.
func (te *testEnv) nightly(t *testing.T, scope store.Scope, dest store.ID) Point {
	t.Helper()
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{Accounts: []store.ID{scope.ID}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	points := te.points(t, PointFilter{Scopes: []store.Scope{scope}, Source: SourceBackup})
	if len(points) != 1 {
		t.Fatalf("the backups are %+v", points)
	}
	return points[0]
}

// awaiting are the resources that wait for a restore, by the capability that
// tells the modules that run them.
func (te *testEnv) awaiting(t *testing.T) map[store.ID]bool {
	t.Helper()
	got, err := restores{m: te.m}.Awaiting(ctx, te.Store)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// A program that has files open where a restore puts its own runs until the
// restore has brought everything back, stops before what is there is kept and
// replaced, and starts again when all is in place. One that has none of them
// open goes on.
func TestARestoreStopsWhatHasItsFilesOpen(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, slug := te.account(t)
	te.runs.turnOn(nil)
	blog := te.site(t, scope, "blog", map[string]string{"index.html": "v1", "data/app.db": "one"})
	te.site(t, scope, "shop", map[string]string{"index.php": "v1"})
	dest := te.destination(t, "disk")
	p := te.nightly(t, scope, dest.ID)
	dir := siteDir(slug, "blog")
	is := func(want string) func(string) bool { return func(got string) bool { return got == want } }
	brought := false
	insteadOf(t, "restore", dest.Spec.Name, func(ctx context.Context, m *sim.Machine, u sim.TransientUnit) (system.Output, error) {
		if brought = true; !te.running(slug, "blog") {
			t.Error("the blog stopped before its files were brought back")
		}
		return simRestic(ctx, m, u)
	})
	last := ""
	for name, tc := range map[string]struct {
		spec     func() RestoreSpec
		snapshot bool
	}{
		"a site from a backup":           {spec: func() RestoreSpec { return RestoreSpec{Point: p.ID, Resources: []RestoreResource{{ID: blog}}} }},
		"some of its files from one":     {spec: func() RestoreSpec { return RestoreSpec{Point: p.ID, Paths: []string{dir + "/data"}} }},
		"one of its files from one":      {spec: func() RestoreSpec { return RestoreSpec{Point: p.ID, Paths: []string{dir + "/data/app.db"}} }},
		"some of its files put back":     {spec: func() RestoreSpec { return RestoreSpec{Point: last, Paths: []string{dir + "/data"}} }, snapshot: true},
		"the folder all sites are below": {spec: func() RestoreSpec { return RestoreSpec{Point: last, Paths: []string{dir}} }, snapshot: true},
	} {
		if last == "" {
			// What a restore replaced is a restore point of its own.
			te.write(t, dir, map[string]string{"data/app.db": "one"})
			last = te.restore(t, scope, RestoreSpec{Point: p.ID, Resources: []RestoreResource{{ID: blog}}, Replace: true}, nil).Status.Snapshot
		}
		te.write(t, dir, map[string]string{"data/app.db": "two"})
		spec := tc.spec()
		spec.Replace, brought = true, false
		te.Machine.ResetCalls()
		if st := te.restore(t, scope, spec, nil).Status; st.State != StateDone || te.read(t, dir+"/data/app.db") != "one" {
			t.Fatalf("%s: %+v, and the file is %q", name, st, te.read(t, dir+"/data/app.db"))
		}
		stopped := te.did("files.remove", is(runningFile(slug, "blog")))
		// The change that asked for the restore has a snapshot of its own.
		kept := te.did("btrfs.snapshot", func(p string) bool { return strings.Contains(p, "/bkreq_") })
		placed := te.did("files.write", is(dir+"/data/app.db"))
		started := te.did("files.write", is(runningFile(slug, "blog")))
		if !(0 <= stopped && stopped < kept && kept < placed && placed < started) {
			t.Errorf("%s: the blog stopped at %d, what was there was kept at %d, its file put back at %d, and it started at %d", name, stopped, kept, placed, started)
		}
		if brought == tc.snapshot || !te.running(slug, "blog") {
			t.Errorf("%s: brought back from a backup: %v, and the blog runs: %v", name, brought, te.running(slug, "blog"))
		}
		if te.did("files.remove", is(runningFile(slug, "shop"))) >= 0 {
			t.Errorf("%s: the shop stopped too", name)
		}
		if left := te.awaiting(t); len(left) > 0 {
			t.Errorf("%s: %v still wait", name, left)
		}
	}
}

// Until a restore has put a program's files in place, nothing starts it: not
// a reconcile that runs meanwhile, nor one that began before the restore
// stopped it, which the restore waits for.
func TestNothingStartsWhatWaitsForItsData(t *testing.T) {
	te := newEnv(t)
	te.runs.turnOn(nil)
	client := &changing{before: map[string]func(context.Context){}}
	dir, restore := te.blogOn(t, client)
	blog := te.points(t, PointFilter{Source: SourceBackup})[0].Resources[0].ID
	running := func() bool {
		st, err := agent.StatPath.Call(ctx, client.Client, agent.PathInput{Path: path.Dir(path.Dir(dir)) + "/running-blog"}, agent.CallOptions{})
		return err == nil && st.Exists
	}
	if !running() {
		t.Fatal("the blog doesn't run before its restore")
	}
	starting, goOn := make(chan struct{}), make(chan struct{})
	reconciled := make(chan error, 1)
	client.before[RestoreData.Name()] = func(context.Context) {
		if starting == nil {
			return
		}
		// The blog's program ended on its own. A reconcile is about to start
		// it again, and goes on once the restore says that it stops it.
		if err := te.machineOf(t, client).Backend().Files.Remove(ctx, runningFile(path.Base(path.Dir(path.Dir(dir))), "blog")); err != nil {
			t.Error(err)
		}
		started := starting
		starting = nil
		client.before[agent.WriteFile.Name()] = func(context.Context) {
			delete(client.before, agent.WriteFile.Name())
			close(started)
			<-goOn
		}
		go func() { reconciled <- te.Runner.Reconcile(ctx, blog, nil) }()
		soon(t, "the reconcile that starts the blog", started)
		go func() {
			for !te.awaitsNow(blog) {
				time.Sleep(time.Millisecond)
			}
			close(goOn)
		}()
	}
	placing := false
	client.before[PlaceData.Name()] = func(context.Context) {
		placing = true
		if err := <-reconciled; err != nil {
			t.Error(err)
		}
		if running() {
			t.Error("the blog runs while its files are put in place")
		}
		if err := te.Runner.Reconcile(ctx, blog, nil); err != nil {
			t.Error(err)
		}
		if running() {
			t.Error("a reconcile started the blog while its files are put in place")
		}
	}
	writeOn(t, client.Client, dir, map[string]string{"index.php": "v2"})
	// A restore of a folder says only as it stops the blog that it does.
	if st := restore(RestoreSpec{Paths: []string{dir}, Replace: true}); st.State != StateDone || !placing || readOn(t, client.Client, dir+"/index.php") != "v1" {
		t.Fatalf("the restore = %+v, and the site is %q", st, readOn(t, client.Client, dir+"/index.php"))
	}
	if !running() {
		t.Error("the blog doesn't run after its restore")
	}
}

// What two restores put the files of back starts once both have, not as soon as
// the first that stopped it is over.
func TestAProgramWaitsForAllItsRestores(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, slug := te.account(t)
	te.runs.turnOn(nil)
	blog := te.site(t, scope, "blog", map[string]string{"index.html": "v1", "data/app.db": "one"})
	p := te.nightly(t, scope, te.destination(t, "disk").ID)
	dir := siteDir(slug, "blog")
	te.write(t, dir, map[string]string{"index.html": "v2", "data/app.db": "two"})

	first, second := store.NewID(Restore.Info().Prefix), store.NewID(Restore.Info().Prefix)
	goOn, err := te.m.hold(ctx, nil, alone("restore", second))
	if err != nil {
		t.Fatal(err)
	}
	done := func(st RestoreStatus) bool { return st.State == StateDone }
	begin := func(id store.ID, spec RestoreSpec) {
		t.Helper()
		if _, err := te.Submit(t, changeset.Request{Title: "Restore", Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: Restore.Name(), ID: id, Scope: scope, Spec: modulestest.JSON(t, spec),
		}}}); err != nil {
			t.Fatal(err)
		}
	}
	begin(second, RestoreSpec{Point: p.ID, Resources: []RestoreResource{{ID: blog}}, Replace: true})
	if !te.running(slug, "blog") {
		t.Error("the blog stopped before a restore put anything in place")
	}
	begin(first, RestoreSpec{Point: p.ID, Paths: []string{dir + "/data"}, Replace: true})
	statusOf(t, te, Restore, first, "the first restore's end", done)
	if got := te.read(t, dir+"/data/app.db"); got != "one" {
		t.Fatalf("after the first restore the database is %q", got)
	}
	if te.running(slug, "blog") {
		t.Error("the blog runs again before its second restore is over")
	}
	goOn()
	statusOf(t, te, Restore, second, "the second restore's end", done)
	eventually(t, "the blog running again", func() bool { return te.running(slug, "blog") })
	if got := te.read(t, dir+"/index.html"); got != "v1" {
		t.Errorf("the page is %q", got)
	}
}

// awaitsNow is whether a restore has said that it stops a resource.
func (te *testEnv) awaitsNow(id store.ID) bool {
	list, _, err := te.Queue.List(ctx, jobs.Filter{Type: jobRestore, Limit: 10})
	if err != nil {
		return true
	}
	return slices.ContainsFunc(list, func(j *jobs.Job) bool {
		f, _, err := factsOf[restoreFacts](ctx, te.m.records(), j.Resource)
		return err != nil || slices.Contains(f.Stopped, id)
	})
}

// What a restore stopped runs again however the restore ends, and says so
// itself: one that fails, is canceled or is deleted has what waited for it go
// on. What didn't start when the restore asked it to is tried again.
func TestWhatARestoreStoppedRunsAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		// breaks has something go wrong while the files are put in place,
		// which ends the restore unless it is done.
		breaks func(job context.Context, te *testEnv, m *sim.Machine, restore store.ID, dir string) error
		done   bool
		says   string
	}{
		"it doesn't start at once": {done: true, breaks: func(_ context.Context, _ *testEnv, m *sim.Machine, _ store.ID, dir string) error {
			m.FailNext("files.write", runningFile(path.Base(path.Dir(path.Dir(dir))), "blog"), errors.New("the engine is busy"))
			return nil
		}},
		"it fails": {says: "no space left", breaks: func(_ context.Context, _ *testEnv, m *sim.Machine, _ store.ID, dir string) error {
			m.FailNext("files.chown", dir, errors.New("no space left on the disk"))
			return nil
		}},
		"it is canceled": {says: "canceled", breaks: func(_ context.Context, te *testEnv, _ *sim.Machine, restore store.ID, _ string) error {
			f, _, err := factsOf[restoreFacts](ctx, te.m.records(), restore)
			if err == nil {
				_, err = te.Queue.Cancel(ctx, f.Job)
			}
			return err
		}},
		"it is deleted": {breaks: func(job context.Context, te *testEnv, _ *sim.Machine, restore store.ID, _ string) error {
			go func() {
				_, _ = te.Pipeline.Submit(ctx, changeset.Request{Actor: te.Admin, Title: "Delete it", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Restore.Name(), ID: restore}}})
			}()
			select {
			case <-job.Done():
				return nil
			case <-time.After(30 * time.Second):
				return errors.New("the deleted restore goes on")
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			te := newEnv(t)
			te.runs.turnOn(nil)
			client := &changing{before: map[string]func(context.Context){}}
			dir, _ := te.blogOn(t, client)
			p := te.points(t, PointFilter{Source: SourceBackup})[0]
			m := te.machineOf(t, client)
			slug := path.Base(path.Dir(path.Dir(dir)))
			id := store.NewID(Restore.Info().Prefix)
			broke := make(chan error, 1)
			client.before[PlaceData.Name()] = func(ctx context.Context) {
				if _, err := m.Backend().Files.Stat(ctx, runningFile(slug, "blog")); err == nil {
					t.Error("the blog runs while its files are put in place")
				}
				broke <- tc.breaks(ctx, te, m, id, dir)
			}
			if _, err := te.Submit(t, changeset.Request{Title: "Restore", Changes: []changeset.Change{{
				Op: changeset.OpCreate, Kind: Restore.Name(), ID: id, Scope: p.Scope,
				Spec: modulestest.JSON(t, RestoreSpec{Point: p.ID, Resources: []RestoreResource{{ID: p.Resources[0].ID}}, Replace: true}),
			}}}); err != nil {
				t.Fatal(err)
			}
			if err := <-broke; err != nil {
				t.Fatal(err)
			}
			eventually(t, "the blog running again", func() bool {
				_, err := m.Backend().Files.Stat(ctx, runningFile(slug, "blog"))
				return err == nil && len(te.awaiting(t)) == 0
			})
			if !tc.done && tc.says == "" {
				eventually(t, "the deleted restore being gone", func() bool {
					_, err := Restore.Get(ctx, te.Store, id)
					return store.ErrNotFound.Is(err)
				})
				return
			}
			// The status follows what the job recorded a moment later.
			st := statusOf(t, te, Restore, id, "the restore's end", func(st RestoreStatus) bool { return ended(st.State) })
			if tc.done && (st.State != StateDone || st.Error != "") || !tc.done && (st.State != StateFailed || !strings.Contains(st.Error, tc.says)) {
				t.Errorf("the restore = %+v", st)
			}
		})
	}
}

// One that a person stopped stays stopped: before the restore, and while it
// runs.
func TestARestoreStartsNothingAPersonStopped(t *testing.T) {
	te := newEnv(t)
	te.runs.turnOn(nil)
	client := &changing{before: map[string]func(context.Context){}}
	dir, restore := te.blogOn(t, client)
	m, slug := te.machineOf(t, client), path.Base(path.Dir(path.Dir(dir)))
	running := func() bool {
		_, err := m.Backend().Files.Stat(ctx, runningFile(slug, "blog"))
		return err == nil
	}
	client.before[PlaceData.Name()] = func(context.Context) { te.runs.stop("blog") }
	if st := restore(RestoreSpec{Replace: true}); st.State != StateDone || running() {
		t.Errorf("stopped while the restore ran, the blog runs: %v (%+v)", running(), st)
	}
	m.ResetCalls()
	if st := restore(RestoreSpec{Replace: true}); st.State != StateDone || running() {
		t.Errorf("stopped before the restore, the blog runs: %v (%+v)", running(), st)
	}
	if slices.ContainsFunc(m.Calls(), func(c sim.Call) bool { return c.Op == "write" && c.Target == runningFile(slug, "blog") }) {
		t.Error("the restore started the blog for a moment")
	}
}

// What can't be stopped would write over what the restore puts back, so the
// restore fails before it touches anything, and what it stopped until then
// goes on.
func TestARestoreFailsWhenSomethingCantStop(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, slug := te.account(t)
	te.runs.turnOn(nil)
	blog := te.site(t, scope, "blog", map[string]string{"index.html": "v1"})
	shop := te.site(t, scope, "shop", map[string]string{"index.html": "v1"})
	p := te.nightly(t, scope, te.destination(t, "disk").ID)
	spec := RestoreSpec{Point: p.ID, Resources: []RestoreResource{{ID: blog}, {ID: shop}}, Replace: true}
	first := te.restore(t, scope, spec, nil).Status
	for from, spec := range map[string]RestoreSpec{
		"a backup":   spec,
		"a snapshot": {Point: first.Snapshot, Paths: []string{siteDir(slug, "blog"), siteDir(slug, "shop")}, Replace: true},
	} {
		for _, name := range []string{"blog", "shop"} {
			te.write(t, siteDir(slug, name), map[string]string{"index.html": "v2"})
		}
		te.Machine.FailNext("files.remove", runningFile(slug, "shop"), errors.New("the engine doesn't answer"))
		st := te.restore(t, scope, spec, nil).Status
		if st.State != StateFailed || !strings.Contains(st.Error, "Site shop couldn't be stopped, so nothing was put in the place of its files") || st.Snapshot != "" {
			t.Errorf("from %s: the restore = %+v", from, st)
		}
		for _, name := range []string{"blog", "shop"} {
			if got := te.read(t, siteDir(slug, name)+"/index.html"); got != "v2" || !te.running(slug, name) {
				t.Errorf("from %s: %s is %q and runs: %v", from, name, got, te.running(slug, name))
			}
		}
		if n := len(te.names(t, StagingDir)); n > 0 {
			t.Errorf("from %s: the restore left %v", from, te.names(t, StagingDir))
		}
	}
}

// Which programs stop goes by where the restore puts files, and whether it
// replaces any: one that writes to a folder that isn't its own has nothing
// open there that is only put back when it's missing.
func TestWhichProgramsARestoreStops(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, slug := te.account(t)
	blog := siteDir(slug, "blog")
	te.runs.turnOn(map[string][]string{"sorter": {blog + "/uploads"}})
	for _, name := range []string{"blog", "sorter", "shop"} {
		te.site(t, scope, name, map[string]string{"index.html": name, "uploads/a.jpg": name})
	}
	p := te.nightly(t, scope, te.destination(t, "disk").ID)
	id := func(name string) store.ID {
		i := slices.IndexFunc(p.Resources, func(r PointResource) bool { return slices.Contains(r.Paths, siteDir(slug, name)) })
		if i < 0 {
			t.Fatalf("the backup is without %s: %+v", name, p.Resources)
		}
		return p.Resources[i].ID
	}
	for what, tc := range map[string]struct {
		spec RestoreSpec
		want []string
	}{
		"a site":                     {RestoreSpec{Resources: []RestoreResource{{ID: id("blog")}}, Replace: true}, []string{"blog", "sorter"}},
		"what is missing of it":      {RestoreSpec{Resources: []RestoreResource{{ID: id("blog")}}}, []string{"blog"}},
		"what another writes to":     {RestoreSpec{Paths: []string{blog + "/uploads/a.jpg"}, Replace: true}, []string{"blog", "sorter"}},
		"what no other writes to":    {RestoreSpec{Paths: []string{blog + "/index.html"}, Replace: true}, []string{"blog"}},
		"some of it, elsewhere":      {RestoreSpec{Paths: []string{blog}, To: accountHome(slug) + "/earlier", Replace: true}, nil},
		"one that others write into": {RestoreSpec{Resources: []RestoreResource{{ID: id("shop")}}, Replace: true}, []string{"shop"}},
	} {
		tc.spec.Point = p.ID
		te.Machine.ResetCalls()
		if st := te.restore(t, scope, tc.spec, nil).Status; st.State != StateDone {
			t.Fatalf("restoring %s = %+v", what, st)
		}
		var stopped []string
		for _, name := range []string{"blog", "shop", "sorter"} {
			if te.did("files.remove", func(p string) bool { return p == runningFile(slug, name) }) >= 0 {
				stopped = append(stopped, name)
			}
			if !te.running(slug, name) {
				t.Errorf("after restoring %s, %s doesn't run", what, name)
			}
		}
		if !slices.Equal(stopped, tc.want) {
			t.Errorf("restoring %s stopped %v, want %v", what, stopped, tc.want)
		}
	}
}

// A program doesn't write to a database while a restore loads it: what works
// with one stops for that as well, also when none of its files come back.
func TestARestoreStopsWhatNeedsItsDatabase(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, slug := te.account(t)
	te.runs.turnOn(nil)
	orders := te.database(t, scope, "orders")
	te.site(t, scope, "shop", map[string]string{"index.php": "shop"})
	te.site(t, scope, "blog", map[string]string{"index.php": "blog"})
	te.runs.needsData(map[string][]store.ID{"shop": {orders}})
	te.runs.setRight(func(name string) error {
		t.Errorf("%s was told that its files are back, of which none were restored", name)
		return nil
	})
	p := te.nightly(t, scope, te.destination(t, "disk").ID)
	loaded := false
	te.loads.turnOn(func(context.Context, string) {
		if loaded = true; te.running(slug, "shop") || !te.running(slug, "blog") {
			t.Errorf("while its database is loaded the shop runs: %v, and the blog, which has none: %v", te.running(slug, "shop"), te.running(slug, "blog"))
		}
	})
	if st := te.restore(t, scope, RestoreSpec{Point: p.ID, Resources: []RestoreResource{{ID: orders}}, Replace: true}, nil).Status; st.State != StateDone || !loaded {
		t.Fatalf("the restore = %+v, and loaded the database: %v", st, loaded)
	}
	if !te.running(slug, "shop") {
		t.Error("the shop doesn't run after the restore")
	}
}

// What goes by a program's files is set right once they are back and before it
// starts on them. That it can't be keeps nothing from having been restored.
func TestWhatGoesByRestoredFilesIsSetRight(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, slug := te.account(t)
	te.runs.turnOn(nil)
	blog := te.site(t, scope, "blog", map[string]string{"index.html": "v1"})
	te.site(t, scope, "shop", map[string]string{"index.html": "v1"})
	p := te.nightly(t, scope, te.destination(t, "disk").ID)
	index := siteDir(slug, "blog") + "/index.html"
	te.write(t, siteDir(slug, "blog"), map[string]string{"index.html": "v2"})
	var told []string
	te.runs.setRight(func(name string) error {
		told = append(told, name)
		if te.read(t, index) != "v1" || te.running(slug, "blog") {
			t.Errorf("%s was to be set right with %q in place, running: %v", name, te.read(t, index), te.running(slug, "blog"))
		}
		return errors.New("no luck")
	})
	st := te.restore(t, scope, RestoreSpec{Point: p.ID, Resources: []RestoreResource{{ID: blog}}, Replace: true}, nil).Status
	if st.State != StateDone || !slices.Equal(told, []string{"blog"}) || !te.running(slug, "blog") {
		t.Errorf("the restore = %+v, and set %q right; the blog runs: %v", st, told, te.running(slug, "blog"))
	}
	if lines, err := te.Queue.Logs(ctx, st.Job); err != nil || !slices.ContainsFunc(lines, func(l jobs.LogLine) bool { return strings.Contains(l.Message, "could be set right") }) {
		t.Errorf("the restore's log says %+v, %v", lines, err)
	}
}

// Data that goes into something with no folder for it isn't back.
func TestARestoreIntoWhatHasNoFolderSaysSo(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, _ := te.account(t)
	blog := te.site(t, scope, "blog", map[string]string{"index.html": "v1"})
	p := te.nightly(t, scope, te.destination(t, "disk").ID)
	other := te.site(t, scope, homelessSite, nil)
	st := te.restore(t, scope, RestoreSpec{Point: p.ID, Resources: []RestoreResource{{ID: blog, Into: other}}, Replace: true}, nil).Status
	if want := "The restore can't go there: Site homeless has no folder for it."; st.State != StateFailed || st.Error != want {
		t.Errorf("the restore = %+v, want %q", st, want)
	}
}

// What a restore is to put the data of back waits from the moment the
// restore is asked for until it is over, however it ends, also when it never
// ran. A restore of paths has nothing wait before it stops it.
func TestWhatAwaitsARestore(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, slug := te.account(t)
	te.runs.turnOn(nil)
	blog := te.site(t, scope, "blog", map[string]string{"index.html": "v1"})
	shop := te.site(t, scope, "shop", map[string]string{"index.html": "v1"})
	p := te.nightly(t, scope, te.destination(t, "disk").ID)
	wait := func(spec RestoreSpec) (store.ID, func()) {
		t.Helper()
		id := store.NewID(Restore.Info().Prefix)
		held, err := te.m.hold(ctx, nil, alone("restore", id))
		if err != nil {
			t.Fatal(err)
		}
		spec.Point = p.ID
		if _, err := te.Submit(t, changeset.Request{Title: "Restore", Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: Restore.Name(), ID: id, Scope: scope, Spec: modulestest.JSON(t, spec),
		}}}); err != nil {
			t.Fatal(err)
		}
		return id, held
	}
	is := func(when string, want ...store.ID) {
		t.Helper()
		got := te.awaiting(t)
		if len(got) != len(want) || slices.ContainsFunc(want, func(id store.ID) bool { return !got[id] }) {
			t.Errorf("%s, %v wait, not %v", when, got, want)
		}
	}
	gone := store.NewID(siteKind.Info().Prefix)
	is("before any restore")
	first, goOn := wait(RestoreSpec{Resources: []RestoreResource{{ID: gone, Into: blog}, {ID: shop}}})
	is("while a restore of the sites waits its turn", blog, shop)
	other, otherGoesOn := wait(RestoreSpec{Paths: []string{siteDir(slug, "blog")}, Replace: true})
	is("while one of a folder waits its turn too", blog, shop)
	if err := updateFacts(ctx, te.m.records(), other, func(f *restoreFacts) { f.State, f.Stopped = StateRunning, []store.ID{shop} }); err != nil {
		t.Fatal(err)
	}
	// Someone deletes the first, whose program was stopped, and which never
	// ran.
	if err := te.Machine.Backend().Files.Remove(ctx, runningFile(slug, "blog")); err != nil {
		t.Fatal(err)
	}
	if _, err := te.Submit(t, changeset.Request{Title: "Delete it", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Restore.Name(), ID: first}}}); err != nil {
		t.Fatal(err)
	}
	goOn()
	eventually(t, "the blog going on without the restore", func() bool { return te.running(slug, "blog") })
	is("once the first restore is deleted", shop)
	if err := updateFacts(ctx, te.m.records(), other, func(f *restoreFacts) { f.State, f.Stopped = StatePending, nil }); err != nil {
		t.Fatal(err)
	}
	otherGoesOn()
	statusOf(t, te, Restore, other, "the other restore's end", func(st RestoreStatus) bool { return st.State == StateDone })
	is("once both are over")
}

// A restore whose job ended without a word, as when the server lost power,
// fails once it is looked at, and what it had stopped goes on.
func TestARestoreThatWasCutOffLetsGo(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, slug := te.account(t)
	te.runs.turnOn(nil)
	blog := te.site(t, scope, "blog", map[string]string{"index.html": "v1"})
	p := te.nightly(t, scope, te.destination(t, "disk").ID)
	r := te.restore(t, scope, RestoreSpec{Point: p.ID, Paths: []string{siteDir(slug, "blog")}, Replace: true}, nil)
	te.Settle(t)
	// As it was when the power went.
	if err := updateFacts(ctx, te.m.records(), r.ID, func(f *restoreFacts) {
		f.State, f.Finished, f.Stopped = StateRunning, f.Started.Add(-1), []store.ID{blog}
	}); err != nil {
		t.Fatal(err)
	}
	was := r.Status
	was.State = StateRunning
	if err := store.SetStatus(ctx, te.Store, r.ID, was); err != nil {
		t.Fatal(err)
	}
	// A restore stops something once no reconcile of it runs any more.
	if err := te.Runner.Idle(ctx, blog); err != nil {
		t.Fatal(err)
	}
	if err := te.Machine.Backend().Files.Remove(ctx, runningFile(slug, "blog")); err != nil {
		t.Fatal(err)
	}
	if err := te.Runner.Reconcile(ctx, blog, nil); err != nil {
		t.Fatal(err)
	}
	if te.running(slug, "blog") {
		t.Error("the blog runs though its restore was cut off halfway")
	}
	if err := te.Runner.Reconcile(ctx, r.ID, nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the blog going on", func() bool { return te.running(slug, "blog") })
	st := statusOf(t, te, Restore, r.ID, "the restore's failure", func(st RestoreStatus) bool { return st.State == StateFailed })
	if st.Error == "" {
		t.Errorf("the restore = %+v", st)
	}
}

// Restoring a whole account makes the sites that are gone again, whose
// programs would set themselves up anew on empty folders. They start once
// their files are there.
func TestWhatIsMadeAgainStartsWithItsData(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, slug := te.account(t)
	te.runs.turnOn(nil)
	blog := te.site(t, scope, "blog", map[string]string{"index.html": "v1"})
	p := te.nightly(t, scope, te.destination(t, "disk").ID)
	te.MustApply(t, changeset.Request{Title: "Delete the blog", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: siteKind.Name(), ID: blog}}})
	if te.running(slug, "blog") || te.exists(siteDir(slug, "blog")) {
		t.Fatal("the deleted blog is still there")
	}
	te.Machine.ResetCalls()
	id, again := store.NewID(Restore.Info().Prefix), store.NewID(siteKind.Info().Prefix)
	if _, err := te.Submit(t, changeset.Request{Title: "Restore the account", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: siteKind.Name(), ID: again, Scope: scope, Spec: modulestest.JSON(t, siteSpec{Name: "blog"})},
		{Op: changeset.OpCreate, Kind: Restore.Name(), ID: id, Scope: scope, Spec: modulestest.JSON(t, RestoreSpec{Point: p.ID, Resources: []RestoreResource{{ID: blog, Into: again}}})},
	}}); err != nil {
		t.Fatal(err)
	}
	st := statusOf(t, te, Restore, id, "the restore's end", func(st RestoreStatus) bool { return ended(st.State) })
	eventually(t, "the blog running", func() bool { return te.running(slug, "blog") })
	started := te.did("files.write", func(p string) bool { return p == runningFile(slug, "blog") })
	placed := te.did("files.write", func(p string) bool { return p == siteDir(slug, "blog")+"/index.html" })
	if st.State != StateDone || te.read(t, siteDir(slug, "blog")+"/index.html") != "v1" || placed < 0 || started < placed {
		t.Errorf("the restore = %+v; the site's file was put back at %d and the site started at %d", st, placed, started)
	}
}

// A failure to stop says what failed in the words of what refused.
func TestNotStoppedSaysWhy(t *testing.T) {
	err := i18n.From(ErrNotStopped.Wrap(errors.New("x"), "what", "App wiki", "reason", "Docker Engine isn't running"))
	if want := "App wiki couldn't be stopped, so nothing was put in the place of its files: Docker Engine isn't running."; err.Message != want {
		t.Errorf("it says %q", err.Message)
	}
}
