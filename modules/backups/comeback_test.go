package backups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// startsAgain has the module look for what a server's restore left as a panel
// does that has just started.
func (te *testEnv) startsAgain() {
	te.m.mu.Lock()
	defer te.m.mu.Unlock()
	te.m.marker, te.m.markerKnown, te.m.waited = nil, false, nil
}

// lost has the server come back from the newest backup of it at a destination,
// as far as its panel does: it has the state it had while that was taken, and
// what the restore left for it. No site's program runs on it yet.
func (te *testEnv) lost(t *testing.T, dest *store.Object[DestinationSpec, DestinationStatus]) *ServerRestoreMarker {
	t.Helper()
	points := te.points(t, PointFilter{Scopes: []store.Scope{store.ServerScope()}, Source: SourceBackup, Destination: dest.ID})
	i := slices.IndexFunc(points, func(p Point) bool { return p.Panel })
	if i < 0 {
		t.Fatalf("there is no backup of the server among %+v", points)
	}
	p := points[i]
	err := te.m.records().DeletePoints(ctx, []string{p.ID})
	sites, _, listed := siteKind.List(ctx, te.Store, store.Query{Limit: store.MaxLimit})
	for _, s := range sites {
		err = errors.Join(err, te.Machine.Backend().Files.RemoveAll(ctx, runningFile(slugOf(ctx, te.Store, s.Scope), s.Spec.Name)))
	}
	if err := errors.Join(err, listed); err != nil {
		t.Fatal(err)
	}
	marker := &ServerRestoreMarker{Snapshot: p.Snapshot, Location: display(dest.Spec), Repository: dest.Status.Repository, Policy: p.Origin, Time: p.Time,
		Started: te.clock(), Server: ServerData{Resources: p.Resources, Paths: p.Paths, Lacks: p.Lacks}}
	te.mark(t, marker)
	return marker
}

// mark leaves a marker as a server's restore does.
func (te *testEnv) mark(t *testing.T, marker *ServerRestoreMarker) {
	t.Helper()
	te.write(t, path.Dir(markerFile), map[string]string{path.Base(markerFile): string(mustJSON(marker))})
	te.startsAgain()
}

// goesOn takes the comeback of a restored server one step on, and says when
// the next one is due.
func (te *testEnv) goesOn(t *testing.T) time.Duration {
	t.Helper()
	wait, err := te.m.comeBackStep(ctx, te.Services)
	if err != nil {
		t.Fatal(err)
	}
	return wait
}

// goesOnUntil takes the comeback on until something is so.
func (te *testEnv) goesOnUntil(t *testing.T, what string, ok func(comeback) bool) comeback {
	t.Helper()
	var c comeback
	eventually(t, what, func() bool {
		te.goesOn(t)
		c = factsOr(ctx, te.m.records(), comebackID, comeback{})
		return ok(c)
	})
	return c
}

// comesBack has all of a restored server's data put back, as its panel does.
func (te *testEnv) comesBack(t *testing.T) {
	t.Helper()
	eventually(t, "the server's data back", func() bool {
		wait := te.goesOn(t)
		te.advance(wait)
		return wait == 0
	})
}

// told are the messages of events of a type, newest first.
func (te *testEnv) told(t *testing.T, typ string) []string {
	t.Helper()
	list, _, err := te.Events.QueryEvents(ctx, events.Query{Types: []string{typ}})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range list {
		out = append(out, e.Message)
	}
	return out
}

// named are what the parts of a comeback put back, by name.
func named(parts ...comebackPart) [][]string {
	var out [][]string
	for _, p := range parts {
		var names []string
		for _, t := range p.Pieces {
			names = append(names, t.What)
		}
		out = append(out, names)
	}
	return out
}

// everything is a policy that backs up the server and all accounts, with some
// further folders.
func (te *testEnv) everything(t *testing.T, dest *store.Object[DestinationSpec, DestinationStatus], dirs ...string) *store.Object[PolicySpec, PolicyStatus] {
	t.Helper()
	te.m.panelState = statePanel{db: "the panel's database"}
	pol := te.policy(t, PolicySpec{Name: "everything", Target: Target{Server: true, AllAccounts: true, Paths: dirs}, Frequency: FrequencyDaily,
		Destinations: []store.ID{dest.ID}, Keep: Retention{Last: 10}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	return pol
}

// A restored server's data comes back in restores of their own, the quick ones
// together and what may take hours apart. What works with data that isn't back
// waits for it, and nothing else does. Until all is back, nothing is backed up
// by itself.
func TestTheDataOfARestoredServerComesBack(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, slug := te.account(t)
	te.runs.turnOn(map[string][]string{"player": {media}, "wiki": {"/srv/racksail/elsewhere"}})
	te.runs.shows(map[string][]string{"notes": {media + "/subtitles"}, "wiki": {"/srv/racksail/other"}})
	blog := te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	player := te.site(t, scope, "player", map[string]string{"library.db": "all films"})
	wiki := te.site(t, scope, "wiki", map[string]string{"index.php": "a page"})
	notes := te.site(t, scope, "notes", map[string]string{"index.php": "a note"})
	shop := te.database(t, scope, "shop")
	te.write(t, media, map[string]string{"film.mkv": "a film"})
	dest := te.destination(t, "offsite")
	te.everything(t, dest, media)

	files := te.Machine.Backend().Files
	for _, gone := range []string{siteDir(slug, "blog"), siteDir(slug, "player"), siteDir(slug, "wiki"), siteDir(slug, "notes"), media} {
		if err := files.RemoveAll(ctx, gone); err != nil {
			t.Fatal(err)
		}
	}
	marker := te.lost(t, dest)
	if got := te.awaiting(t); !got[blog] || !got[player] || !got[wiki] || !got[notes] || !te.m.comingBack(ctx, te.Services, te.clock()) {
		t.Fatalf("before anything is known, %v wait", got)
	}
	arrives := make(chan struct{})
	insteadOf(t, "restore", "offsite", func(ctx context.Context, m *sim.Machine, u sim.TransientUnit) (system.Output, error) {
		if slices.ContainsFunc(u.Command, func(arg string) bool { return strings.Contains(arg, media) }) {
			select {
			case <-arrives:
			case <-ctx.Done():
				return system.Output{}, ctx.Err()
			}
		}
		return simRestic(ctx, m, u)
	})

	c := te.goesOnUntil(t, "all but the films back", func(c comeback) bool {
		return len(c.Parts) > 0 && !slices.ContainsFunc(c.Parts, func(p comebackPart) bool { return !p.Settled && p.Pieces[0].Name != media })
	})
	got := map[string]bool{}
	for _, p := range c.Parts {
		for _, t := range p.Pieces {
			got[fmt.Sprint(len(p.Pieces), " ", t.What)] = p.Long
		}
	}
	if want := map[string]bool{"1 Site blog": true, "1 Site player": true, "1 Site wiki": true, "1 Site notes": true, "1 Database shop": false, "1 " + media: true}; !maps.Equal(got, want) || c.Parts[5].Pieces[0].Name != media || c.Destination != dest.ID {
		t.Errorf("the server comes back in %v (%+v)", got, c)
	}
	if got := te.awaiting(t); len(got) != 2 || !got[player] || !got[notes] {
		t.Errorf("while the films are missing, %v wait", got)
	}
	eventually(t, "what waits for nothing running", func() bool { return te.running(slug, "blog") && te.running(slug, "wiki") })
	if te.running(slug, "player") || te.running(slug, "notes") || !te.m.comingBack(ctx, te.Services, te.clock()) || !te.exists(markerFile) || len(te.told(t, EventServerBack)) > 0 {
		t.Errorf("it is over before the films are back: %+v", c)
	}
	if got := te.told(t, EventServerRestored); len(got) != 1 || got[0] != "The server was restored from its backup of "+marker.Time.Format(time.RFC3339)+", and the data of an account and of the server is being put back." {
		t.Errorf("it says %q", got)
	}

	close(arrives)
	te.comesBack(t)
	if te.read(t, media+"/film.mkv") != "a film" || te.read(t, siteDir(slug, "player")+"/library.db") != "all films" {
		t.Error("the films or what the player knows of them aren't back")
	}
	eventually(t, "the rest running", func() bool { return te.running(slug, "player") && te.running(slug, "notes") })
	if got := te.told(t, EventServerBack); len(got) != 1 || !strings.HasSuffix(got[0], " is back.") {
		t.Errorf("at the end it says %q", got)
	}
	if raw, err := te.m.records().Facts(ctx, comebackID); te.exists(markerFile) || len(raw) > 0 || err != nil || te.m.comingBack(ctx, te.Services, te.clock()) || len(te.awaiting(t)) > 0 {
		t.Errorf("something is left of it: %s, %v, and %v wait", raw, err, te.awaiting(t))
	}
	for _, r := range te.restores(t) {
		typ := jobRestoreLong
		if len(r.Spec.Resources) == 1 && r.Spec.Resources[0].ID == shop {
			typ = jobRestore
		}
		if j, err := te.Queue.Get(ctx, r.Status.Job); err != nil || j.Type != typ || !r.Spec.Replace || !r.Spec.KeepPools || !r.Spec.NoSnapshot {
			t.Errorf("the restore %+v ran as %+v (%v)", r.Spec, j, err)
		}
	}
}

// What works with a database waits for it on a restored server as well, once
// its own files are back.
func TestWhatNeedsADatabaseWaitsForIt(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, slug := te.account(t)
	te.runs.turnOn(nil)
	shop := te.site(t, scope, "shop", map[string]string{"index.php": "shop"})
	te.site(t, scope, "blog", map[string]string{"index.php": "blog"})
	te.runs.needsData(map[string][]store.ID{"shop": {te.database(t, scope, "orders")}})
	dest := te.destination(t, "offsite")
	te.everything(t, dest)
	for _, name := range []string{"shop", "blog"} {
		if err := te.Machine.Backend().Files.RemoveAll(ctx, siteDir(slug, name)); err != nil {
			t.Fatal(err)
		}
	}
	te.lost(t, dest)
	arrives := make(chan struct{})
	te.loads.turnOn(func(ctx context.Context, _ string) {
		select {
		case <-arrives:
		case <-ctx.Done():
		}
	})
	te.goesOnUntil(t, "all but the database back", func(c comeback) bool {
		return len(c.Parts) == 3 && !slices.ContainsFunc(c.Parts, func(p comebackPart) bool { return !p.Settled && !strings.HasPrefix(p.Pieces[0].What, "Database") })
	})
	eventually(t, "the blog running", func() bool { return te.running(slug, "blog") })
	if got := te.awaiting(t); !got[shop] || te.running(slug, "shop") {
		t.Errorf("before its database is back the shop runs: %v, and %v wait", te.running(slug, "shop"), got)
	}
	close(arrives)
	te.comesBack(t)
	eventually(t, "the shop running", func() bool { return te.running(slug, "shop") })
}

// dataOf says what data kinds have, by their names.
type dataOf map[string]capabilities.Backup

func (d dataOf) Backup(kind string) (capabilities.Backup, bool) { b, ok := d[kind]; return b, ok }

func (d dataOf) Kinds() []string { return slices.Sorted(maps.Keys(d)) }

// An account's sites come back with their databases, by one restore that loads
// those first, and what an app waits for by one of its own.
func TestSitesComeBackWithTheirDatabases(t *testing.T) {
	stop := func(context.Context, *store.Resource) ([]agent.Step, error) { return nil, nil }
	data := dataOf{"t.site": {Stop: stop, Together: true}, "t.app": {Stop: stop}, "t.db": {}, "t.share": {Large: true}}
	te := newEnv(t)
	p := Point{ID: "bkpt_1"}
	var src source
	for _, r := range []PointResource{
		{ID: "site_1", Kind: "t.site", Title: "blog", Paths: []string{"/a/blog"}}, {ID: "app_1", Kind: "t.app", Title: "wiki", Paths: []string{"/b/wiki"}},
		{ID: "db_1", Kind: "t.db", Title: "blog"}, {ID: "site_2", Kind: "t.site", Title: "shop", Paths: []string{"/a/shop"}},
		{ID: "share_1", Kind: "t.share", Title: "films", Paths: []string{"/c/films"}},
	} {
		p.Resources, src.Resources = append(p.Resources, r), append(src.Resources, r.ID)
	}
	var got []string
	for _, part := range partsOf(te.Services, data, p, src) {
		var ids []string
		for _, t := range part.Pieces {
			ids = append(ids, t.Name)
		}
		got = append(got, fmt.Sprint(part.Long, ids))
	}
	if want := []string{"true [app_1]", "true [share_1]", "false [site_1 db_1 site_2]"}; !slices.Equal(got, want) {
		t.Errorf("they come back as %q, want %q", got, want)
	}
}

// restores are all restores there are, oldest first.
func (te *testEnv) restores(t *testing.T) []*store.Object[RestoreSpec, RestoreStatus] {
	t.Helper()
	list, _, err := Restore.List(ctx, te.Store, store.Query{Limit: store.MaxLimit})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// A restore that fails is tried again a few times. After that it is a
// person's, who is told: they try it once more, or do without what it was to
// put back. Until then what needs that waits, and backups lack it.
func TestWhatDoesntComeBackIsTriedAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		does func(t *testing.T, te *testEnv, id store.ID, mended func())
		says string
		back bool
	}{
		"it is tried once more": {
			does: func(t *testing.T, te *testEnv, id store.ID, mended func()) {
				mended()
				te.retried(t, id)
			},
			says: " is back.", back: true,
		},
		"it is deleted": {
			does: func(t *testing.T, te *testEnv, id store.ID, _ func()) {
				te.MustApply(t, changeset.Request{Title: "Do without it", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Restore.Name(), ID: id}}})
			},
			says: " is back, but for Site blog, whose restore was deleted.",
		},
		"it is put back another way": {
			does: func(t *testing.T, te *testEnv, _ store.ID, mended func()) {
				mended()
				r := te.restores(t)[0]
				if r := te.restore(t, r.Scope, RestoreSpec{Point: r.Spec.Point, Resources: r.Spec.Resources, Replace: true}, nil); r.Status.State != StateDone {
					t.Fatalf("the restore by hand = %+v", r.Status)
				}
			},
			says: " is back.", back: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			te := newEnv(t)
			te.key(t)
			scope, slug := te.account(t)
			te.runs.turnOn(nil)
			blog := te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
			dest := te.destination(t, "offsite")
			pol := te.everything(t, dest)
			te.write(t, siteDir(slug, "blog"), map[string]string{"index.html": "not mine"})
			te.advance(time.Hour)
			mended := te.spoil(t, "offsite", "hello")
			te.lost(t, dest)

			tries := func() int {
				list := te.restores(t)
				if len(list) != 1 {
					t.Fatalf("there are %d restores", len(list))
				}
				return factsOr(ctx, te.m.records(), list[0].ID, restoreFacts{}).Tries
			}
			failed := func(n int) func(comeback) bool {
				return func(c comeback) bool { return len(c.Parts) == 1 && c.Parts[0].Error != "" && tries() == n }
			}
			te.goesOnUntil(t, "the restore failed", failed(1))
			for i, again := range comebackAgain {
				te.advance(again - time.Minute)
				if te.goesOn(t); tries() != i+1 || len(te.told(t, EventServerUnfinished)) > 0 {
					t.Fatalf("the restore was tried %d times before the time for it", tries())
				}
				te.advance(time.Minute)
				te.goesOnUntil(t, "the restore tried again", failed(i+2))
			}
			te.advance(48 * time.Hour)
			for range 3 {
				if wait := te.goesOn(t); wait != comebackPause || tries() != 4 {
					t.Errorf("after the last try, it was tried %d times, and the next look is in %s", tries(), wait)
				}
			}
			if got := te.told(t, EventServerUnfinished); len(got) != 1 || !strings.HasPrefix(got[0], "Not all data of the restored server is back. Site blog couldn't be put back: ") {
				t.Errorf("it says %q", got)
			}
			if te.m.comingBack(ctx, te.Services, te.clock()) || !te.awaiting(t)[blog] || te.running(slug, "blog") {
				t.Errorf("backups are still held up, or the blog runs without its files; %v wait", te.awaiting(t))
			}
			if rec := te.run(t, pol); rec.Outcome != OutcomePartial || !strings.Contains(rec.Message, "Site blog: Site blog hasn't been put back yet since the server was restored.") {
				t.Errorf("a backup meanwhile = %+v", rec)
			}
			if p := te.points(t, PointFilter{Scopes: []store.Scope{scope}, Source: SourceBackup})[0]; len(p.Resources) > 0 || len(p.Lacks) != 1 || p.Lacks[0].Resource != blog {
				t.Errorf("the backup of the account has %+v, and lacks %+v", p.Resources, p.Lacks)
			}

			tc.does(t, te, te.restores(t)[0].ID, mended)
			te.comesBack(t)
			if got := te.told(t, EventServerBack); len(got) != 1 || !strings.HasSuffix(got[0], tc.says) {
				t.Errorf("at the end it says %q", got)
			}
			eventually(t, "the blog running", func() bool { return te.running(slug, "blog") })
			want := "not mine"
			if tc.back {
				want = "hello"
			}
			if got := te.read(t, siteDir(slug, "blog")+"/index.html"); got != want || te.exists(markerFile) || len(te.awaiting(t)) > 0 {
				t.Errorf("the page is %q, and %v wait", got, te.awaiting(t))
			}
			if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
				t.Errorf("a backup afterwards = %+v", rec)
			}
		})
	}
}

// A restore that a person cancels isn't tried again.
func TestACanceledRestoreIsAPersons(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, _ := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	dest := te.destination(t, "offsite")
	te.everything(t, dest)
	te.lost(t, dest)
	waits, _ := heldUp(t, "restore", "offsite")
	te.goesOn(t)
	soon(t, "the restore started", waits)
	r := statusOf(t, te, Restore, te.restores(t)[0].ID, "the restore's job", func(st RestoreStatus) bool { return st.Job != "" })
	if ok, err := te.Queue.Cancel(ctx, r.Job); !ok || err != nil {
		t.Fatalf("canceling it: %t, %v", ok, err)
	}
	c := te.goesOnUntil(t, "the end of it", func(c comeback) bool { return !c.Ended.IsZero() })
	te.advance(time.Hour)
	if te.goesOn(t); len(te.told(t, EventServerUnfinished)) != 1 || factsOr(ctx, te.m.records(), c.Parts[0].ID, restoreFacts{}).Tries != 1 {
		t.Errorf("a canceled restore: %+v", factsOr(ctx, te.m.records(), c.Parts[0].ID, restoreFacts{}))
	}
}

// What comes back from where: the newest backup of the server and those of its
// accounts have most, and what they lack comes from older ones, from those of
// other policies and at other destinations. The panel only knows the backups
// there were when its state was saved, so what is gone since isn't used.
func TestWhereARestoredServersDataComesFrom(t *testing.T) {
	setup := func(t *testing.T) (te *testEnv, scope store.Scope, slug string, offsite, nas *store.Object[DestinationSpec, DestinationStatus]) {
		te = newEnv(t)
		te.key(t)
		scope, slug = te.account(t)
		te.site(t, scope, "blog", map[string]string{"index.html": "v1"})
		te.write(t, media, map[string]string{"film.mkv": "a film"})
		offsite, nas = te.destination(t, "offsite"), te.destination(t, "nas")
		pol := te.policy(t, PolicySpec{Name: "films", Target: Target{Paths: []string{media}, AllAccounts: true}, Frequency: FrequencyWeekly, Destinations: []store.ID{nas.ID}})
		if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
			t.Fatalf("the backup of the films = %+v", rec)
		}
		te.advance(time.Hour)
		te.write(t, siteDir(slug, "blog"), map[string]string{"index.html": "v2"})
		te.everything(t, offsite)
		te.advance(time.Hour)
		te.write(t, siteDir(slug, "blog"), map[string]string{"index.html": "lost"})
		te.write(t, media, map[string]string{"film.mkv": "lost"})
		return te, scope, slug, offsite, nas
	}
	is := func(t *testing.T, te *testEnv, slug, page, film string) {
		t.Helper()
		if p, f := te.read(t, siteDir(slug, "blog")+"/index.html"), te.read(t, media+"/film.mkv"); p != page || f != film {
			t.Errorf("back are the page %q and the film %q, not %q and %q", p, f, page, film)
		}
	}
	t.Run("another destination has the rest", func(t *testing.T) {
		te, _, slug, offsite, _ := setup(t)
		te.lost(t, offsite)
		te.comesBack(t)
		is(t, te, slug, "v2", "a film")
	})
	t.Run("the repository was somewhere else for the restore", func(t *testing.T) {
		te, _, slug, offsite, _ := setup(t)
		marker := te.lost(t, offsite)
		marker.Location = "/media/usb/backups"
		te.mark(t, marker)
		te.comesBack(t)
		is(t, te, slug, "v2", "a film")
	})
	t.Run("another repository is where it was", func(t *testing.T) {
		te, _, slug, offsite, nas := setup(t)
		marker := te.lost(t, offsite)
		marker.Location = display(nas.Spec)
		te.mark(t, marker)
		if c := te.goesOnUntil(t, "the plan", func(c comeback) bool { return !c.Planned.IsZero() }); c.Destination != offsite.ID {
			t.Errorf("the server was restored from %s, not %s", c.Destination, offsite.ID)
		}
		te.comesBack(t)
		is(t, te, slug, "v2", "a film")
	})
	t.Run("a backup is gone", func(t *testing.T) {
		te, scope, slug, offsite, _ := setup(t)
		newest := te.points(t, PointFilter{Scopes: []store.Scope{scope}, Destination: offsite.ID})[0]
		te.lost(t, offsite)
		if err := te.Machine.Backend().Files.Remove(ctx, "/srv/racksail/backups/offsite/snapshots/"+newest.Snapshot); err != nil {
			t.Fatal(err)
		}
		te.comesBack(t)
		is(t, te, slug, "v1", "a film")
		if len(te.points(t, PointFilter{Scopes: []store.Scope{scope}, Destination: offsite.ID})) != 1 {
			t.Error("what the panel knows of the backup that is gone went with it")
		}
	})
	t.Run("no destination is the one", func(t *testing.T) {
		te, _, slug, offsite, _ := setup(t)
		marker := te.lost(t, offsite)
		marker.Location, marker.Repository = "s3:https://s3.example.com/gone", strings.Repeat("ab", 32)
		te.mark(t, marker)
		te.comesBack(t)
		is(t, te, slug, "v2", "a film")
		if len(te.points(t, PointFilter{Scopes: []store.Scope{store.ServerScope()}, Destination: offsite.ID})) > 0 {
			t.Error("the backup of the server was put down for another destination")
		}
	})
	t.Run("the other destination doesn't answer", func(t *testing.T) {
		te, _, slug, offsite, _ := setup(t)
		te.lost(t, offsite)
		back := off(t, "nas", "list", "restore")
		c := te.goesOnUntil(t, "the blog back", func(c comeback) bool {
			return len(c.Parts) == 2 && c.Parts[0].Settled && c.Parts[1].Error != ""
		})
		is(t, te, slug, "v2", "lost")
		if got := c.Parts[1].Pieces[0].Name; got != media {
			t.Errorf("%s isn't back, not the films", got)
		}
		back()
		te.advance(comebackAgain[0])
		te.comesBack(t)
		is(t, te, slug, "v2", "a film")
	})
	t.Run("the destination doesn't answer", func(t *testing.T) {
		te, _, slug, offsite, _ := setup(t)
		te.lost(t, offsite)
		off(t, "offsite", "list")
		for i := 1; i < listTries; i++ {
			if _, err := te.m.comeBackStep(ctx, te.Services); err == nil {
				t.Fatalf("at try %d, it went on without the destination", i)
			}
		}
		if len(te.restores(t)) > 0 || len(te.told(t, EventServerRestored)) > 0 {
			t.Error("something was put back before it was known where from")
		}
		te.comesBack(t)
		is(t, te, slug, "v1", "a film")
	})
}

// off has a destination answer nothing to some of what is asked of it, until
// back is called.
func off(t *testing.T, destination string, actions ...string) (back func()) {
	t.Helper()
	var on atomic.Bool
	for _, action := range actions {
		insteadOf(t, action, destination, func(ctx context.Context, m *sim.Machine, u sim.TransientUnit) (system.Output, error) {
			if !on.Load() {
				return simExitCode(1, "Fatal: unable to open repository: connection refused")
			}
			return simRestic(ctx, m, u)
		})
	}
	return func() { on.Store(true) }
}

// What no backup holds anything of is said, at the start and once the rest is
// back, unless it is still there.
func TestARestoredServerNamesWhatNoBackupHolds(t *testing.T) {
	te := withTank(t)
	const films = tank + "/films"
	te.write(t, films, map[string]string{"film.mkv": "a film"})
	scope, _ := te.account(t)
	dest := te.destination(t, "offsite")
	te.everything(t, dest)
	te.policy(t, PolicySpec{Name: "later", Target: Target{Paths: []string{media, films, photos + "/gone"}}, Frequency: FrequencyWeekly, Destinations: []store.ID{dest.ID}})
	te.database(t, scope, "shop")
	te.lost(t, dest)
	te.goesOn(t)
	te.advance(mountedFor)
	te.comesBack(t)
	for _, typ := range []string{EventServerRestored, EventServerBack} {
		list, _, err := te.Events.QueryEvents(ctx, events.Query{Types: []string{typ}})
		if err != nil || len(list) != 1 || !strings.HasSuffix(list[0].Message, ". No backup holds anything of "+media+", "+photos+"/gone, Database shop.") || list[0].Severity != events.SeverityWarning {
			t.Errorf("%s says %+v (%v)", typ, list, err)
		}
	}
}

// What is on a storage pool that the server still has stays as it is, and what
// isn't there comes back, also when someone puts something in its place before:
// shares open before their data is back.
func TestWhatIsWrittenBeforeTheDataIsBack(t *testing.T) {
	te := withTank(t)
	const films, music, books = tank + "/films", tank + "/music", tank + "/books"
	te.write(t, films, map[string]string{"film.mkv": "a film"})
	te.write(t, music, map[string]string{"song.mp3": "a song"})
	te.write(t, books, map[string]string{"book.epub": "a book"})
	dest := te.destination(t, "offsite")
	te.everything(t, dest, photos, films, music, books)
	empty := func(dirs ...string) {
		t.Helper()
		for _, dir := range dirs {
			for _, name := range te.names(t, dir) {
				if err := te.Machine.Backend().Files.Remove(ctx, dir+"/"+name); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	empty(photos, films, books)
	te.write(t, music, map[string]string{"song.mp3": "a better take"})
	te.lost(t, dest)

	// The pool is looked at once what is on it had the time to be mounted too.
	if wait := te.goesOn(t); wait != comebackEvery || len(te.restores(t)) > 0 {
		t.Fatalf("it went on before it looked at the pool, and the next look is in %s", wait)
	}
	te.advance(mountedFor)
	arrives := make(chan struct{})
	insteadOf(t, "restore", "offsite", func(ctx context.Context, m *sim.Machine, u sim.TransientUnit) (system.Output, error) {
		<-arrives
		return simRestic(ctx, m, u)
	})
	c := te.goesOnUntil(t, "the restores made", func(c comeback) bool { return len(c.Parts) > 0 && c.Parts[0].Made })
	if got := named(c.Parts...); !slices.Equal(got[0], []string{music}) || len(got) != 4 {
		t.Errorf("what is still there doesn't come first: %v", got)
	}
	te.write(t, photos, map[string]string{"new.jpg": "from a phone"})
	te.write(t, films, map[string]string{"new.mkv": "from a laptop"})
	close(arrives)
	te.comesBack(t)
	for dir, want := range map[string][]string{photos: {"beach.jpg", "new.jpg"}, films: {"film.mkv", "new.mkv"}, music: {"song.mp3"}, books: {"book.epub"}} {
		if got := te.names(t, dir); !slices.Equal(got, want) {
			t.Errorf("%s has %v, not %v", dir, got, want)
		}
	}
	if got := te.read(t, music+"/song.mp3"); got != "a better take" {
		t.Errorf("the song that survived is %q", got)
	}
}

// A pool that comes later is looked at when it does, so that what someone puts
// on it before the next try doesn't keep the data away.
func TestAPoolThatComesLater(t *testing.T) {
	te := withTank(t)
	dest := te.destination(t, "offsite")
	te.everything(t, dest, photos, media)
	if err := te.Machine.Backend().Files.Remove(ctx, photos+"/beach.jpg"); err != nil {
		t.Fatal(err)
	}
	back := te.takeOut(t, tank)
	te.lost(t, dest)
	c := te.goesOnUntil(t, "the photos not back", func(c comeback) bool {
		return slices.ContainsFunc(c.Parts, func(p comebackPart) bool { return p.Pieces[0].Name == photos && p.Error != "" })
	})
	if len(c.Pools) > 0 || te.read(t, media+"/list.txt") != "all of it" {
		t.Errorf("without the pool: %+v", c)
	}
	back()
	te.goesOn(t)
	te.advance(mountedFor)
	te.goesOn(t)
	te.write(t, photos, map[string]string{"new.jpg": "from a phone"})
	te.advance(comebackAgain[0])
	te.comesBack(t)
	if got := te.names(t, photos); !slices.Equal(got, []string{"beach.jpg", "new.jpg"}) {
		t.Errorf("the photos are %v", got)
	}
}

// A panel that starts again goes on where it was: it makes no restore twice,
// not even one it had made without noting that, and none for another server's
// restore, which its state may say something about.
func TestAComebackGoesOnAfterARestart(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, slug := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	te.database(t, scope, "shop")
	dest := te.destination(t, "offsite")
	te.everything(t, dest)
	te.write(t, siteDir(slug, "blog"), map[string]string{"index.html": "lost"})
	if err := updateFacts(ctx, te.m.records(), comebackID, func(c *comeback) {
		*c = comeback{Snapshot: "0123abcd", Began: te.clock(), Planned: te.clock(), Parts: []comebackPart{{ID: "bkrst_old", Pieces: []comebackPiece{{Name: media, What: media}}}}}
	}); err != nil {
		t.Fatal(err)
	}
	te.lost(t, dest)
	waits, goOn := heldUp(t, "restore", "offsite")
	c := te.goesOnUntil(t, "the restores made", func(c comeback) bool { return len(c.Parts) > 0 })
	soon(t, "one of them started", waits)
	if len(c.Parts) != 2 || len(te.restores(t)) != 2 {
		t.Fatalf("it made %d restores for %+v", len(te.restores(t)), c.Parts)
	}
	c.Parts[0].Made, c.Parts[1].Made = false, false
	if err := te.m.keepComeback(ctx, c); err != nil {
		t.Fatal(err)
	}
	te.startsAgain()
	te.goesOn(t)
	goOn()
	te.comesBack(t)
	if n := len(te.restores(t)); n != 2 || te.read(t, siteDir(slug, "blog")+"/index.html") != "hello" || len(te.told(t, EventServerRestored)) != 1 {
		t.Errorf("after the restart there are %d restores, and the page is %q", n, te.read(t, siteDir(slug, "blog")+"/index.html"))
	}

	// What a state from another server says of its restore goes without one here.
	if err := te.m.keepComeback(ctx, c); err != nil {
		t.Fatal(err)
	}
	te.startsAgain()
	if wait := te.goesOn(t); wait != 0 {
		t.Errorf("without a restored server, the next look is in %s", wait)
	}
	if raw, err := te.m.records().Facts(ctx, comebackID); len(raw) > 0 || err != nil {
		t.Errorf("what is left is %s (%v)", raw, err)
	}
}

// A part whose restore can't be made keeps no other from being made. It is
// tried again, and stays an alert when it never works.
func TestARestoreThatCantBeMadeStopsNoOther(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, slug := te.account(t)
	blog := te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	shop := te.database(t, scope, "shop")
	dest := te.destination(t, "offsite")
	te.everything(t, dest)
	te.write(t, siteDir(slug, "blog"), map[string]string{"index.html": "lost"})
	marker := te.lost(t, dest)
	point := te.points(t, PointFilter{Scopes: []store.Scope{scope}})[0].ID
	good, bad := store.NewID(Restore.Info().Prefix), store.NewID(Restore.Info().Prefix)
	if err := te.m.keepComeback(ctx, comeback{Snapshot: marker.Snapshot, Began: marker.Started, Destination: dest.ID, Planned: te.clock(), Told: EventServerRestored, Parts: []comebackPart{
		{ID: bad, Scope: scope, Point: "backup:bkdest_gone/0123abcd", Pieces: []comebackPiece{{Name: string(shop), What: "Database shop"}}},
		{ID: good, Scope: scope, Point: point, Pieces: []comebackPiece{{Name: string(blog), What: "Site blog", Dirs: []string{siteDir(slug, "blog")}}}},
	}}); err != nil {
		t.Fatal(err)
	}
	c := te.goesOnUntil(t, "the blog back", func(c comeback) bool { return c.Parts[1].Settled })
	if c.Parts[0].Made || c.Parts[0].Error == "" || len(te.restores(t)) != 1 || te.read(t, siteDir(slug, "blog")+"/index.html") != "hello" || !te.awaiting(t)[shop] {
		t.Errorf("with a restore that can't be made: %+v", c.Parts)
	}
	for _, again := range comebackAgain {
		te.advance(again)
		te.goesOn(t)
	}
	if wait := te.goesOn(t); wait != 0 || te.exists(markerFile) || len(te.awaiting(t)) > 0 {
		t.Errorf("it goes on after the last try, in %s", wait)
	}
	if got := te.told(t, EventServerUnfinished); len(got) != 1 || !strings.HasPrefix(got[0], "Not all data of the restored server is back. Database shop couldn't be put back: ") || strings.Contains(got[0], "Try the restores") || len(te.told(t, EventServerBack)) > 0 {
		t.Errorf("it says %q, and %q", got, te.told(t, EventServerBack))
	}
	if raw, err := te.m.records().Facts(ctx, bad); len(raw) > 0 || err != nil {
		t.Errorf("a restore that was never made left %s (%v)", raw, err)
	}
}

// While a restored server's data comes back, copies and archives of what isn't
// there wait too, and a backup someone asks for goes without it. All of it
// goes on after a day, whatever still isn't back.
func TestNothingTakesWhatIsntBackYet(t *testing.T) {
	te := newEnv(t)
	// The first backup by itself is due after the policy was made, which has
	// the real time.
	te.advance(time.Since(te.clock()))
	te.TurnOn(t, "cluster")
	te.key(t)
	srv, _ := te.standby(t, "web2")
	scope, slug := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	te.database(t, scope, "shop")
	te.write(t, media, map[string]string{"film.mkv": "a film"})
	dest := te.destination(t, "offsite")
	pol := te.everything(t, dest, media)
	te.lost(t, dest)

	if rec := te.run(t, pol); rec.Outcome != OutcomePartial || te.points(t, PointFilter{Scopes: []store.Scope{store.ServerScope()}})[0].Paths != nil {
		t.Errorf("a backup before it is known what comes back = %+v", rec)
	}
	repl := store.NewID(Replication.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Copy", Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Replication.Name(), ID: repl, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, ReplicationSpec{Name: "standby", To: srv, Target: Target{Accounts: []store.ID{scope.ID}}})}}})
	copied := te.wait(t, te.actionStarts(t, Replication.Name(), "replicate", repl))
	if copied.Error == nil || !strings.Contains(copied.Error.Message, "hasn't been put back yet since the server was restored.") {
		t.Errorf("a copy to the standby = %+v", copied.Error)
	}
	arc := store.NewID(Archive.Info().Prefix)
	if _, err := te.Submit(t, changeset.Request{Title: "Export", Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Archive.Name(), ID: arc, Scope: scope, Spec: modulestest.JSON(t, ArchiveSpec{})}}}); err != nil {
		t.Fatal(err)
	}
	st := statusOf(t, te, Archive, arc, "the archive's end", func(st ArchiveStatus) bool { return st.State == StateFailed || st.State == StateDone })
	if st.State != StateFailed || st.Error != "The account's data hasn't been put back yet since the server was restored." {
		t.Errorf("an archive = %+v", st)
	}

	due := func(after time.Duration) bool {
		t.Helper()
		before, daily := len(te.jobsOf(t, jobRun, pol.ID)), time.Time{}
		te.m.look(ctx, te.Services, te.clock().Add(after), &daily)
		return len(te.jobsOf(t, jobRun, pol.ID)) > before
	}
	if due(72 * time.Hour) {
		t.Error("a backup starts by itself before it is known what comes back")
	}
	waits, goOn := heldUp(t, "restore", "offsite")
	te.goesOn(t)
	soon(t, "a restore started", waits)
	if due(settlesWithin - time.Minute) {
		t.Error("a backup starts by itself while the data comes back")
	}
	if !due(settlesWithin + 24*time.Hour) {
		t.Error("nothing is backed up by itself for longer than a day")
	}
	goOn()
	te.comesBack(t)
	if te.m.comingBack(ctx, te.Services, te.clock()) || te.read(t, siteDir(slug, "blog")+"/index.html") != "hello" {
		t.Error("it isn't over")
	}
}

// lostAgent is a server whose agent doesn't answer.
type lostAgent struct{ agent.Client }

func (lostAgent) Call(context.Context, string, json.RawMessage, agent.CallOptions) (json.RawMessage, error) {
	return nil, agent.ErrUnreachable.New("reason", "connection refused")
}

// The panel can't tell whether the server was restored while its agent doesn't
// answer, so nothing goes on by itself either. What the marker is about when it
// can't be read is lost, and holds nothing up.
func TestAMarkerThatCantBeRead(t *testing.T) {
	te := newEnv(t)
	has := func(svc *modules.Services) {
		te.m.mu.Lock()
		defer te.m.mu.Unlock()
		te.m.svc = svc
	}
	without := *te.Services
	without.Agent = lostAgent{without.Agent}
	has(&without)
	te.startsAgain()
	if !te.m.comingBack(ctx, &without, te.clock()) {
		t.Error("something goes on by itself without the agent")
	}
	if _, err := (restores{m: te.m}).Awaiting(ctx, te.Store); err == nil {
		t.Error("nothing waits without the agent")
	}
	has(te.Services)
	te.write(t, path.Dir(markerFile), map[string]string{path.Base(markerFile): "{"})
	if te.m.comingBack(ctx, te.Services, te.clock()) || len(te.awaiting(t)) > 0 || te.goesOn(t) != 0 {
		t.Error("a marker that can't be read holds something up")
	}
}

// The run that the server was restored from was still going when the panel's
// state was saved. It did what it was for.
func TestTheRunAServerWasRestoredFrom(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, _ := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	offsite, nas := te.destination(t, "offsite"), te.destination(t, "nas")
	pol := te.everything(t, offsite)
	marker := te.lost(t, offsite)
	const interrupted = "The panel stopped while this job was running. Retry it to run it again."
	run := func(started time.Time, dests ...DestinationRun) RunRecord {
		t.Helper()
		rec := RunRecord{ID: store.NewID(prefixRun), Policy: pol.ID, Frequency: FrequencyDaily, Job: store.NewID("job"), Started: started, Outcome: OutcomeRunning, Destinations: dests}
		if err := te.m.records().PutRun(ctx, rec); err != nil {
			t.Fatal(err)
		}
		te.m.backupEnded(ctx, &jobs.Job{ID: rec.Job, Type: jobRun, State: jobs.StateFailed, StartedAt: &started, Error: &jobs.Failure{Code: jobs.ErrInterrupted.Code, Message: interrupted},
			Args: mustJSON(runArgs{Policy: pol.ID, Frequency: rec.Frequency, Run: rec.ID})})
		got, err := te.m.records().Run(ctx, rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	before := marker.Time.Add(-time.Minute)
	at := func(d *store.Object[DestinationSpec, DestinationStatus], outcome string, problems ...string) DestinationRun {
		return DestinationRun{Destination: d.ID, Name: d.Spec.Name, Outcome: outcome, Snapshots: 1, Problems: problems}
	}
	if got := run(before, at(offsite, OutcomeRunning)); got.Outcome != OutcomeSucceeded || got.Message != "" || !got.Finished.Equal(marker.Time) || got.Destinations[0].Snapshots != 2 {
		t.Errorf("the run it came from = %+v", got)
	}
	if st := statusOf(t, te, Policy, pol.ID, "when the policy last worked", func(st PolicyStatus) bool { return st.LastSuccess.Equal(marker.Time) }); st.Last == nil || st.Last.Outcome != OutcomeSucceeded {
		t.Errorf("the policy = %+v", st)
	}
	if got := run(before); got.Outcome != OutcomeSucceeded || len(got.Destinations) != 1 || got.Destinations[0].Name != "offsite" || got.Destinations[0].Snapshots != 1 {
		t.Errorf("one whose record names no destination yet = %+v", got)
	}
	if got := run(before, at(offsite, OutcomeRunning, "blog: a file couldn't be read")); got.Outcome != OutcomePartial || got.Message != "offsite: blog: a file couldn't be read" {
		t.Errorf("a run with a problem = %+v", got)
	}
	if got := run(before, at(nas, OutcomeRunning), at(offsite, OutcomeRunning)); got.Outcome != OutcomePartial || got.Destinations[1].Outcome != OutcomeSucceeded || !strings.HasPrefix(got.Message, "nas: The server was restored from this backup") {
		t.Errorf("a run to two destinations = %+v", got)
	}
	if got := run(before, at(nas, OutcomeFailed), at(offsite, OutcomeRunning)); got.Outcome != OutcomePartial || got.Destinations[0].Outcome != OutcomeFailed {
		t.Errorf("a run to one that failed = %+v", got)
	}
	if got := run(marker.Time.Add(time.Minute), at(offsite, OutcomeRunning)); got.Outcome != OutcomeFailed || got.Message != interrupted {
		t.Errorf("a run that began later = %+v", got)
	}
	marker.Server.Lacks = []Lack{{Path: media, What: media}}
	te.mark(t, marker)
	if got := run(before, at(offsite, OutcomeRunning)); got.Outcome != OutcomePartial || got.Message != "offsite: server: without "+media {
		t.Errorf("one whose own backup of the server lacks something = %+v", got)
	}
}

// What Racksail keeps at the top of a storage pool, and empty folders, make no
// files of anyone's.
func TestANewPoolHasNoFiles(t *testing.T) {
	te := withTank(t)
	files := te.Machine.Backend().Files
	put := func(at string) {
		t.Helper()
		if err := files.WriteFile(ctx, at, []byte("x"), 0o600, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(files.RemoveAll(ctx, photos), files.Mkdir(ctx, tank+"/.racksail", 0o700, system.Owner{}),
		files.Mkdir(ctx, tank+"/shares", 0o755, system.Owner{}), files.Mkdir(ctx, tank+"/shares/films", 0o755, system.Owner{})); err != nil {
		t.Fatal(err)
	}
	for _, own := range []string{"/.snapraid.content", "/snapraid.parity", "/.racksail/state.db"} {
		put(tank + own)
	}
	if held, err := heldOn(ctx, te.Agent, []string{tank}); err != nil || len(held) > 0 {
		t.Errorf("a new pool has files: %v, %v", held, err)
	}
	for _, file := range []string{"/shares/films/.hidden", "/shares/films/film.mkv", "/film.mkv"} {
		put(tank + file)
		if held, err := heldOn(ctx, te.Agent, []string{tank}); err != nil || !slices.Equal(held, []string{tank}) {
			t.Errorf("a pool with %s holds %v (%v)", file, held, err)
		}
		if err := files.Remove(ctx, tank+file); err != nil {
			t.Fatal(err)
		}
	}
}
