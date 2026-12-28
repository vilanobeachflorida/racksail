package backups

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// titles are what resources of a restore point are called.
func titles(p Point) []string {
	var out []string
	for _, r := range p.Resources {
		out = append(out, r.Title)
	}
	slices.Sort(out)
	return out
}

// noDump has the next dump of a database fail.
func (te *testEnv) noDump(scope store.Scope, db store.ID) {
	te.Machine.FailNext("files.write", dumpDir(scope, db)+"/dump.sql", errors.New("access denied"))
}

// What can't be read when a backup is made costs an account that and no
// more: a database that isn't dumped, and a site whose folder nobody knows.
// The backup and its restore point say what they go without.
func TestBackupsGoOnWithoutWhatCantBeRead(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, slug := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	lost := te.site(t, scope, unknownSite, nil)
	shop, forum := te.database(t, scope, "shop"), te.database(t, scope, "forum")
	other, _ := te.account(t)
	te.site(t, other, "blog", map[string]string{"index.html": "hello"})
	dest := te.destination(t, "disk")
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{Accounts: []store.ID{scope.ID, other.ID}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	te.noDump(scope, shop)
	rec := te.run(t, pol)
	if rec.Outcome != OutcomePartial || len(rec.Destinations) != 1 || rec.Destinations[0].Snapshots != 2 {
		t.Fatalf("the backup = %+v", rec)
	}
	problems := strings.Join(rec.Destinations[0].Problems, "\n")
	for _, want := range []string{slug + ": without Database shop: ", slug + ": without Site " + unknownSite + ": "} {
		if !strings.Contains(problems, want) {
			t.Errorf("the backup doesn't say %q: %s", want, problems)
		}
	}
	points := te.points(t, PointFilter{Source: SourceBackup, Scopes: []store.Scope{scope}})
	if len(points) != 1 {
		t.Fatalf("the account's backups are %+v", points)
	}
	p := points[0]
	if got := titles(p); !slices.Equal(got, []string{"blog", "forum"}) || !p.Manifest {
		t.Errorf("the backup holds %v, and the settings: %v", got, p.Manifest)
	}
	var lacks []store.ID
	for _, l := range p.Lacks {
		lacks = append(lacks, l.Resource)
	}
	if want := []store.ID{lost, shop}; !slices.Equal(lacks, want) {
		t.Errorf("the backup says it lacks %+v, not %v", p.Lacks, want)
	}
	if other := te.points(t, PointFilter{Source: SourceBackup, Scopes: []store.Scope{other}}); len(other) != 1 || len(other[0].Lacks) > 0 {
		t.Errorf("the other account's backups are %+v", other)
	}
	if te.exists(stagingOf(scope)) {
		t.Error("the staging is still there")
	}
	// What it does hold comes back.
	r := te.restore(t, scope, RestoreSpec{Point: p.ID, Resources: []RestoreResource{{ID: forum}}, Replace: true}, nil)
	if r.Status.State != StateDone || !te.exists(loadedFrom(slug, "forum")) {
		t.Errorf("restoring the other database = %+v", r.Status)
	}
}

// A backup of nothing but what can't be read fails, rather than having had
// nothing to do.
func TestBackupsOfNothingButWhatCantBeReadFail(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	te.m.panelState = brokenPanel{}
	dest := te.destination(t, "disk")
	pol := te.policy(t, PolicySpec{Name: "server", Target: Target{Server: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeFailed || !strings.Contains(rec.Message, "server: without the panel's state: ") {
		t.Errorf("the backup = %s: %s", rec.Outcome, rec.Message)
	}
}

// brokenPanel is a panel whose state can't be copied.
type brokenPanel struct{ statePanel }

func (brokenPanel) Save(_ context.Context, w io.Writer) error {
	if _, err := io.WriteString(w, "half of the state"); err != nil {
		return err
	}
	return errors.New("database disk image is malformed")
}

// A backup of the server without the panel's state holds the rest, and isn't
// one a server can be restored from.
func TestBackupsWithoutThePanelsState(t *testing.T) {
	te := newEnv(t)
	key := te.key(t)
	te.m.panelState = brokenPanel{}
	te.write(t, "/srv/racksail/shared", map[string]string{"notes.txt": "the server's own"})
	te.destination(t, "offsite")
	dest := te.destination(t, "disk")
	pol := te.policy(t, PolicySpec{Name: "server", Target: Target{Server: true, Paths: []string{"/srv/racksail/shared"}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	src := ServerSource{Destination: DestinationSpec{Name: "disk", Type: TypeLocal}, Key: key}
	if rec := te.run(t, pol); rec.Outcome != OutcomePartial {
		t.Fatalf("the backup = %+v", rec)
	}
	points := te.points(t, PointFilter{Source: SourceBackup})
	if len(points) != 1 || points[0].Panel || len(points[0].Lacks) != 1 || !slices.Contains(points[0].Paths, "/srv/racksail/shared") {
		t.Fatalf("the backups are %+v", points)
	}
	if backups, _, err := te.m.serverBackups(ctx, te.Services, src); err != nil || len(backups) != 0 {
		t.Errorf("a server can be restored from %+v, %v", backups, err)
	}
	te.m.panelState = statePanel{db: "the panel's database"}
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	if backups, _, err := te.m.serverBackups(ctx, te.Services, src); err != nil || len(backups) != 1 {
		t.Errorf("a server can be restored from %+v, %v", backups, err)
	}
}

// age makes the backups at a destination a day older.
func (te *testEnv) age(t *testing.T, dest store.ID) {
	t.Helper()
	repo, err := te.m.repoOf(ctx, te.Services, dest, nil)
	if err != nil {
		t.Fatal(err)
	}
	files := te.Machine.Backend().Files
	entries, err := files.ReadDir(ctx, repo.LocalDir()+"/snapshots")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		var s simSnapshot
		if err := json.Unmarshal([]byte(te.read(t, e.Path)), &s); err != nil {
			t.Fatal(err)
		}
		s.Time = s.Time.Add(-24 * time.Hour)
		if err := files.WriteFile(ctx, e.Path, mustJSON(s), 0o600, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
}

// Backups that lack something never have one that holds everything
// forgotten, however many of them there are, and go once as many of the
// others came after them as are kept.
func TestIncompleteBackupsPushNoneOut(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, _ := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	db := te.database(t, scope, "shop")
	dest := te.destination(t, "disk")
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{Accounts: []store.ID{scope.ID}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}, Keep: Retention{Daily: 2}})
	kept := func() string {
		var out []string
		for _, p := range te.points(t, PointFilter{Source: SourceBackup}) {
			if len(p.Lacks) > 0 {
				out = append(out, "some")
			} else {
				out = append(out, "all")
			}
		}
		return strings.Join(out, " ")
	}
	// The backups that are kept, newest first, after each night.
	for i, night := range []struct {
		fails bool
		want  string
	}{
		{false, "all"},
		{true, "some all"},
		{true, "some some all"},
		{true, "some some all"},
		{false, "all some all"},
		{false, "all all"},
		{true, "some all all"},
		{false, "all some all"},
	} {
		te.age(t, dest.ID)
		if night.fails {
			te.noDump(scope, db)
		}
		te.run(t, pol)
		te.advance(24 * time.Hour)
		if got := kept(); got != night.want {
			t.Errorf("after night %d, the backups kept are %q, not %q", i+1, got, night.want)
		}
	}
}

// A restored server gets the data of each resource from the newest backup
// that holds it whole.
func TestSourcesOfARestoredServer(t *testing.T) {
	res := func(id, dumps string, paths ...string) PointResource {
		return PointResource{ID: store.ID(id), Dumps: dumps, Paths: paths}
	}
	const home = "/srv/racksail/accounts/ann"
	for name, tc := range map[string]struct {
		points []Point
		dirs   []string
		want   []source
	}{
		"nothing there": {},
		"all of it": {
			points: []Point{{ID: "2", Resources: []PointResource{res("site", "", home+"/sites/blog"), res("db", "/dumps/db"), res("gone", "/dumps/gone")}}, {ID: "1", Resources: []PointResource{res("db", "/dumps/db")}}},
			want:   []source{{Point: "2", Resources: []store.ID{"site", "db"}}},
		},
		"a dump that failed": {
			points: []Point{
				{ID: "3", Resources: []PointResource{res("site", "", home+"/sites/blog"), res("mail", "", "/var/mail/ann")}, Lacks: []Lack{{Resource: "db"}, {Resource: "mail"}, {What: "the settings of its resources"}}},
				{ID: "2", Resources: []PointResource{res("site", "", home+"/sites/blog"), res("mail", "", "/var/mail/ann")}, Lacks: []Lack{{Resource: "db"}, {Resource: "mail"}}},
				{ID: "1", Resources: []PointResource{res("site", "", home+"/sites/blog"), res("db", "/dumps/db")}},
			},
			want: []source{{Point: "3", Resources: []store.ID{"site", "mail"}}, {Point: "1", Resources: []store.ID{"db"}}},
		},
		"a backup of one database after that of everything": {
			points: []Point{
				{ID: "2", Resources: []PointResource{res("db", "/dumps/db")}},
				{ID: "1", Resources: []PointResource{res("site", "", home+"/sites/blog"), res("db", "/dumps/db")}},
			},
			want: []source{{Point: "2", Resources: []store.ID{"db"}}, {Point: "1", Resources: []store.ID{"site"}}},
		},
		"folders in folders of another backup": {
			points: []Point{
				{ID: "2", Resources: []PointResource{res("site", "", home+"/sites/blog"), res("db", "/dumps/db")}},
				{ID: "1", Resources: []PointResource{res("designer", "", home), res("site", "", home+"/sites/blog"), res("writer", "", home+"/sites/blog/posts")}},
			},
			want: []source{{Point: "2", Resources: []store.ID{"db"}}, {Point: "1", Resources: []store.ID{"designer"}, With: map[string][]string{"designer": {"site", "writer"}}}},
		},
		"a folder that wasn't there": {
			points: []Point{
				{ID: "3", Paths: []string{"/srv/racksail/shared"}, Lacks: []Lack{{Path: tank + "/media"}}},
				{ID: "2", Paths: []string{"/srv/racksail/shared"}, Lacks: []Lack{{Path: tank + "/media"}}},
				{ID: "1", Paths: []string{"/srv/racksail/shared", tank + "/media"}},
			},
			dirs: []string{"/srv/racksail/shared", tank + "/media"},
			want: []source{{Point: "3", Paths: []string{"/srv/racksail/shared"}}, {Point: "1", Paths: []string{tank + "/media"}}},
		},
		"a folder of another policy": {
			points: []Point{
				{ID: "2", Resources: []PointResource{res("dns", "/dumps/dns")}},
				{ID: "1", Paths: []string{tank}},
			},
			dirs: []string{tank + "/media", "/srv/racksail/new"},
			want: []source{{Point: "2", Resources: []store.ID{"dns"}}, {Point: "1", Paths: []string{tank + "/media"}}},
		},
		"a folder that a backup has only some of": {
			points: []Point{
				{ID: "2", Paths: []string{tank}, Lacks: []Lack{{Path: tank + "/films"}}},
				{ID: "1", Paths: []string{tank}},
			},
			dirs: []string{tank},
			want: []source{{Point: "1", Paths: []string{tank}}},
		},
		"folders in one another": {
			points: []Point{{ID: "1", Paths: []string{tank, tank + "/media"}, Resources: []PointResource{res("share", "", tank+"/media/films")}}},
			dirs:   []string{tank + "/media", tank},
			want:   []source{{Point: "1", Resources: []store.ID{"share"}, Paths: []string{tank}, With: map[string][]string{tank: {tank + "/media"}}}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			got := sourcesOf(tc.points, func(id store.ID) bool { return id != "gone" }, tc.dirs)
			if !slices.EqualFunc(got, tc.want, func(a, b source) bool {
				return a.Point == b.Point && slices.Equal(a.Resources, b.Resources) && slices.Equal(a.Paths, b.Paths) &&
					maps.EqualFunc(a.With, b.With, func(a, b []string) bool { return slices.Equal(a, b) })
			}) {
				t.Errorf("the sources are %+v, not %+v", got, tc.want)
			}
		})
	}
}

// What the last backup before a server was lost went without comes back
// from the one before.
func TestServerRestoreTakesWhatIsMissingFromBefore(t *testing.T) {
	te := newEnv(t)
	te.m.panelState = statePanel{db: "the old panel's database"}
	key := te.key(t)
	dest := te.destination(t, "offsite")
	scope, slug := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "the day before"})
	db := te.database(t, scope, "shop")
	pol := te.policy(t, PolicySpec{Name: "everything", Target: Target{Server: true, AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	te.age(t, dest.ID)
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	before := te.points(t, PointFilter{Source: SourceBackup, Scopes: []store.Scope{scope}})[0]
	te.advance(24 * time.Hour)
	te.age(t, dest.ID)
	te.write(t, siteDir(slug, "blog"), map[string]string{"index.html": "the last day"})
	te.noDump(scope, db)
	if rec := te.run(t, pol); rec.Outcome != OutcomePartial {
		t.Fatalf("the backup = %+v", rec)
	}
	te.advance(time.Since(te.clock()) + time.Hour)
	te.write(t, siteDir(slug, "blog"), map[string]string{"index.html": "lost"})

	src := ServerSource{Destination: DestinationSpec{Name: "offsite", Type: TypeLocal}, Key: key}
	backups, _, err := te.m.serverBackups(ctx, te.Services, src)
	if err != nil || len(backups) != 2 {
		t.Fatalf("server backups = %+v, %v", backups, err)
	}
	out, err := te.m.startServerRestore(ctx, te.Services, src, backups[0].Snapshot, false)
	if err != nil {
		t.Fatal(err)
	}
	if job := te.wait(t, out.Body.Job); job.State != jobs.StateSucceeded {
		t.Fatalf("the restore's job = %s %+v", job.State, job.Error)
	}
	te.startsAgain()
	te.comesBack(t)
	if got := te.read(t, siteDir(slug, "blog")+"/index.html"); got != "the last day" || !te.exists(loadedFrom(slug, "shop")) {
		t.Errorf("the site's page is %q, and the database's older data is back: %t", got, te.exists(loadedFrom(slug, "shop")))
	}
	restores, _, err := Restore.List(ctx, te.Store, store.Query{Limit: store.MaxLimit})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range restores {
		if slices.ContainsFunc(r.Spec.Resources, func(r RestoreResource) bool { return r.ID == db }) != (r.Spec.Point == before.ID) {
			t.Errorf("from %s come back %+v", r.Spec.Point, r.Spec.Resources)
		}
	}
}

// A schedule snapshots the rest when it can't tell where something is, and
// says so.
func TestSnapshotsGoOnWithoutWhatCantBeFound(t *testing.T) {
	te := newEnv(t)
	scope, _ := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	te.site(t, scope, unknownSite, nil)
	id := store.NewID(Schedule.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Snapshot", Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Schedule.Name(), ID: id, Scope: store.ServerScope(),
		Spec: mustJSON(ScheduleSpec{Name: "hourly", Target: Target{AllAccounts: true}, Every: 60})}}})
	te.actionJob(t, Schedule.Name(), "snapshot", id)
	if points := te.points(t, PointFilter{Source: SourceSnapshot}); len(points) != 1 || !slices.Equal(titles(points[0]), []string{"blog"}) {
		t.Errorf("the snapshots are %+v", points)
	}
	statusOf(t, te, Schedule, id, "what went wrong in the schedule's status", func(st ScheduleStatus) bool { return strings.Contains(st.Error, unknownSite) })
}
