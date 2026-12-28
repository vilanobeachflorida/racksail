package backups

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// spoil takes what a file holds out of the repository of a destination on the
// system disk, as a bad sector there would, until back puts it back.
func (te *testEnv) spoil(t *testing.T, destination, contents string) (back func()) {
	t.Helper()
	files := te.Machine.Backend().Files
	blob := "/srv/racksail/backups/" + destination + "/data/" + simContent([]byte(contents))
	data, err := files.ReadFile(ctx, blob, 0)
	if err == nil {
		err = files.Remove(ctx, blob)
	}
	if err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := files.WriteFile(ctx, blob, data, 0o600, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
}

// retried tries a restore that failed again and returns how that ended.
func (te *testEnv) retried(t *testing.T, id store.ID) RestoreStatus {
	t.Helper()
	job := te.actionStarts(t, Restore.Name(), "retry", id)
	te.wait(t, job)
	return statusOf(t, te, Restore, id, "the end of the restore that was tried again", func(st RestoreStatus) bool {
		return st.Job == job && ended(st.State)
	})
}

// A backup with a damaged file in it keeps nothing else from coming back. The
// restore names what isn't back, and brings only that when it is tried again:
// what came back may have changed since.
func TestARestorePutsBackWhatItCan(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	var all []string
	write := func(what string) {
		t.Helper()
		for i, dir := range all {
			te.write(t, dir, map[string]string{"film.mkv": fmt.Sprint(what, i)})
		}
	}
	for i := range 16 {
		all = append(all, fmt.Sprintf("%s/%02d", media, i))
	}
	write("whole ")
	pol := te.policy(t, PolicySpec{Name: "media", Target: Target{Paths: []string{media}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	te.run(t, pol)
	point := te.points(t, PointFilter{Source: SourceBackup})[0]
	write("cut ")
	is := func(when string, want func(i int) string) {
		t.Helper()
		for i, dir := range all {
			if got := te.read(t, dir+"/film.mkv"); got != want(i) {
				t.Errorf("%s, %s is %q, not %q", when, dir, got, want(i))
			}
		}
	}

	var runs atomic.Int32
	insteadOf(t, "restore", "offsite", func(ctx context.Context, m *sim.Machine, u sim.TransientUnit) (system.Output, error) {
		runs.Add(1)
		return simRestic(ctx, m, u)
	})
	const bad = 11
	mended := te.spoil(t, "offsite", fmt.Sprint("whole ", bad))
	r := te.restore(t, store.ServerScope(), RestoreSpec{Point: point.ID, Paths: all, Replace: true}, nil)
	if want := "Not everything is back. " + all[bad] + " couldn't be restored: "; r.Status.State != StateFailed || !strings.HasPrefix(r.Status.Error, want) || r.Status.Files != 15 {
		t.Errorf("the restore = %+v", r.Status)
	}
	is("after the restore", func(i int) string {
		if i == bad {
			return fmt.Sprint("cut ", i)
		}
		return fmt.Sprint("whole ", i)
	})
	// Each time restic first adds up what comes back. One by one it would run
	// 34 times.
	if n := runs.Load(); n > 18 {
		t.Errorf("restic ran %d times to find the damaged one", n)
	}

	write("mine ")
	mended()
	again := te.retried(t, r.ID)
	if again.State != StateDone || again.Error != "" || again.Files != 16 || again.Snapshot != r.Status.Snapshot {
		t.Errorf("the restore that was tried again = %+v, after %+v", again, r.Status)
	}
	is("after it was tried again", func(i int) string {
		if i == bad {
			return fmt.Sprint("whole ", i)
		}
		return fmt.Sprint("mine ", i)
	})

	_, err := te.Submit(t, changeset.Request{Title: "Again", Changes: []changeset.Change{{Op: changeset.OpAction, Action: "retry", Kind: Restore.Name(), ID: r.ID}}})
	if !ErrNotFailed.Is(err) {
		t.Errorf("trying one again that is done: %v", err)
	}
}

// One database that can't be loaded back keeps nothing else of an account
// from coming back.
func TestARestoreGoesOnPastWhatItCantLoad(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "disk")
	scope, slug := te.account(t)
	blog := te.site(t, scope, "blog", map[string]string{"index.html": "v1"})
	var asked []RestoreResource
	for _, name := range []string{"shop", "stats", "crm"} {
		asked = append(asked, RestoreResource{ID: te.database(t, scope, name)})
	}
	point := te.nightly(t, scope, dest.ID)
	te.write(t, siteDir(slug, "blog"), map[string]string{"index.html": "v2"})

	broken := errors.New("the server has gone away")
	te.Machine.FailNext("files.write", loadedFrom(slug, "shop"), broken)
	te.Machine.FailNext("files.write", loadedFrom(slug, "stats"), broken)
	r := te.restore(t, scope, RestoreSpec{Point: point.ID, Resources: append([]RestoreResource{{ID: blog}}, asked...), Replace: true}, nil)
	if r.Status.State != StateFailed || !strings.HasPrefix(r.Status.Error, "Not everything is back. Database shop, Database stats couldn't be restored: ") {
		t.Errorf("the restore is %s: %s", r.Status.State, r.Status.Error)
	}
	if got := te.read(t, siteDir(slug, "blog")+"/index.html"); got != "v1" {
		t.Errorf("the site has %q", got)
	}
	if !te.exists(loadedFrom(slug, "crm")) {
		t.Error("the database after the ones that failed isn't back")
	}

	files := te.Machine.Backend().Files
	if err := files.Remove(ctx, loadedFrom(slug, "crm")); err != nil {
		t.Fatal(err)
	}
	if st := te.retried(t, r.ID); st.State != StateDone {
		t.Errorf("the restore that was tried again = %+v", st)
	}
	if !te.exists(loadedFrom(slug, "shop")) || !te.exists(loadedFrom(slug, "stats")) || te.exists(loadedFrom(slug, "crm")) {
		t.Error("the restore that was tried again didn't load the two databases that were missing, and those alone")
	}

	// Whoever asked for one of them alone is told what is wrong with it.
	te.Machine.FailNext("files.write", loadedFrom(slug, "shop"), broken)
	if r := te.restore(t, scope, RestoreSpec{Point: point.ID, Resources: asked[:1], Replace: true}, nil); r.Status.State != StateFailed || strings.Contains(r.Status.Error, "Not everything") {
		t.Errorf("the restore is %s: %s", r.Status.State, r.Status.Error)
	}
}

// Only what isn't back waits for a restore that is tried again. The rest goes
// on as it does.
func TestWhatIsBackDoesntWait(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "disk")
	scope, slug := te.account(t)
	te.runs.turnOn(nil)
	blog := te.site(t, scope, "blog", map[string]string{"index.html": "a blog"})
	shop := te.site(t, scope, "shop", map[string]string{"index.html": "a shop"})
	point := te.nightly(t, scope, dest.ID)
	mended := te.spoil(t, "disk", "a shop")
	r := te.restore(t, scope, RestoreSpec{Point: point.ID, Resources: []RestoreResource{{ID: blog}, {ID: shop}}, Replace: true}, nil)
	if r.Status.State != StateFailed || !te.running(slug, "blog") || !te.running(slug, "shop") {
		t.Fatalf("the restore = %+v; the blog runs: %v, the shop: %v", r.Status, te.running(slug, "blog"), te.running(slug, "shop"))
	}
	mended()
	goOn, err := te.m.hold(ctx, nil, alone("restore", r.ID))
	if err != nil {
		t.Fatal(err)
	}
	te.Machine.ResetCalls()
	job := te.actionStarts(t, Restore.Name(), "retry", r.ID)
	if got := te.awaiting(t); got[blog] || !got[shop] {
		t.Errorf("for the restore that is tried again wait %v", got)
	}
	goOn()
	te.wait(t, job)
	statusOf(t, te, Restore, r.ID, "the shop back", func(st RestoreStatus) bool { return st.State == StateDone })
	if te.did("files.remove", func(target string) bool { return target == runningFile(slug, "blog") }) >= 0 {
		t.Error("the blog was stopped")
	}
	if got := te.awaiting(t); len(got) > 0 || !te.running(slug, "shop") {
		t.Errorf("after it wait %v; the shop runs: %v", got, te.running(slug, "shop"))
	}
}

// A folder too large for its disk leaves the rest of a restore alone.
func TestARestoreGoesOnPastWhatDoesntFit(t *testing.T) {
	const small = "/mnt/racksail/small"
	te := newEnv(t)
	te.addDisk(t, "sdx", "xfs", small, 256<<10)
	te.write(t, small+"/films", map[string]string{"long.mkv": strings.Repeat("long", 150<<8)})
	te.write(t, small+"/songs", map[string]string{"song.mp3": "a song"})
	te.write(t, media, map[string]string{"list.txt": "all of it"})
	te.key(t)
	dest := te.destination(t, "offsite")
	all := []string{small + "/films", small + "/songs", media}
	pol := te.policy(t, PolicySpec{Name: "data", Target: Target{Paths: all}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	te.run(t, pol)
	point := te.points(t, PointFilter{Source: SourceBackup})[0]
	for _, dir := range all {
		if err := te.Machine.Backend().Files.RemoveAll(ctx, dir); err != nil {
			t.Fatal(err)
		}
	}
	r := te.restore(t, store.ServerScope(), RestoreSpec{Point: point.ID, Paths: all}, nil)
	if r.Status.State != StateFailed || !strings.HasPrefix(r.Status.Error, "Not everything is back. "+all[0]+" couldn't be restored: What the restore brings back takes 150 KiB, and the disk") {
		t.Errorf("the restore = %+v", r.Status)
	}
	if te.exists(all[0]) || te.read(t, all[1]+"/song.mp3") != "a song" || te.read(t, media+"/list.txt") != "all of it" {
		t.Error("what fits isn't back")
	}
	te.leftNothing(t, small)
}

// When the destination stops answering while a restore brings its data back,
// nothing is tried piece by piece, which would take an hour for each.
func TestARestoreStopsWhenItsDestinationIsGone(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	all := []string{media + "/films", media + "/songs", media + "/photos"}
	for _, dir := range all {
		te.write(t, dir, map[string]string{"list.txt": "all of it"})
	}
	pol := te.policy(t, PolicySpec{Name: "data", Target: Target{Paths: all}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	te.run(t, pol)
	point := te.points(t, PointFilter{Source: SourceBackup})[0]
	// Once a backup is there, the destination is looked at again.
	te.idleQueue(t)
	asked, back := away(t, "offsite")
	var runs atomic.Int32
	insteadOf(t, "restore", "offsite", func(context.Context, *sim.Machine, sim.TransientUnit) (system.Output, error) {
		runs.Add(1)
		return simExitCode(1, "Fatal: unable to load the index: connection refused")
	})
	r := te.restore(t, store.ServerScope(), RestoreSpec{Point: point.ID, Paths: all, Replace: true}, nil)
	if r.Status.State != StateFailed || !strings.Contains(r.Status.Error, "connection refused") || strings.Contains(r.Status.Error, "Not everything") {
		t.Errorf("the restore = %+v", r.Status)
	}
	if runs.Load() != 1 || asked("open") != 1 {
		t.Errorf("restic tried to restore %d times, and to open the repository %d times", runs.Load(), asked("open"))
	}
	back()
	insteadOf(t, "restore", "offsite", simRestic)
	if st := te.retried(t, r.ID); st.State != StateDone || st.Files != 3 {
		t.Errorf("the restore that was tried again = %+v", st)
	}
}

// What was deleted since a restore was asked for keeps nothing else from
// coming back.
func TestARestoreGoesOnPastWhatIsGone(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "disk")
	scope, slug := te.account(t)
	blog := te.site(t, scope, "blog", map[string]string{"index.html": "v1"})
	shop := te.site(t, scope, "shop", map[string]string{"index.html": "v1"})
	point := te.nightly(t, scope, dest.ID)
	te.write(t, siteDir(slug, "shop"), map[string]string{"index.html": "v2"})

	id := store.NewID(Restore.Info().Prefix)
	goOn, err := te.m.hold(ctx, nil, alone("restore", id))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := te.Submit(t, changeset.Request{Title: "Restore", Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Restore.Name(), ID: id, Scope: scope,
		Spec: modulestest.JSON(t, RestoreSpec{Point: point.ID, Resources: []RestoreResource{{ID: blog}, {ID: shop}}, Replace: true})}}}); err != nil {
		t.Fatal(err)
	}
	if err := te.Store.Write(ctx, store.WriteMeta{Actor: "system:test"}, func(tx store.Tx) error { return tx.Purge(ctx, blog) }); err != nil {
		t.Fatal(err)
	}
	goOn()
	st := statusOf(t, te, Restore, id, "the restore's end", func(st RestoreStatus) bool { return ended(st.State) })
	if st.State != StateFailed || !strings.HasPrefix(st.Error, "Not everything is back. Site blog couldn't be restored: ") {
		t.Errorf("the restore = %+v", st)
	}
	if got := te.read(t, siteDir(slug, "shop")+"/index.html"); got != "v1" {
		t.Errorf("the site that is there has %q", got)
	}
}

// What comes back on its own is what no other piece's folders lie in or
// around, in the backup or on the server. What goes to private directories
// comes back together, and what belongs to one piece always does.
func TestWhatComesBackOnItsOwn(t *testing.T) {
	const srv = "/srv/racksail"
	w := &serverRestore{}
	add := func(name string, places ...string) {
		w.pieces = append(w.pieces, piece{name, "Site " + name})
		for i := 0; i < len(places); i += 2 {
			w.places = append(w.places, placement{DataPlace{From: places[i], To: places[i+1]}, name})
		}
	}
	add("home", srv+"/acme", srv+"/acme")
	add("other", srv+"/acme-2", srv+"/acme-2")
	add("site", srv+"/acme/sites/blog", srv+"/acme/sites/blog")
	add("keys", keptKeys, keptKeys)
	add("moved", srv+"/old", srv+"/new", srv+"/old-too", srv+"/new-too")
	add("inside", srv+"/elsewhere", srv+"/new-too/inside")
	add("wide", srv+"/a", srv+"/a", srv+"/z", srv+"/z")
	add("deep", srv+"/z/deep", srv+"/z/deep")
	add("vpn", keptKeys+"/one.key", keptKeys+"/one.key")
	add("db")
	w.loads = []load{{Dumps: "/dumps/db", of: "db"}, {Dumps: "/dumps/blog", of: "site"}}
	w.asked = []string{"home"}

	var got []string
	for _, part := range w.apart() {
		var names []string
		for _, p := range part.pieces {
			names = append(names, p.name)
		}
		for _, l := range part.loads {
			names = append(names, l.Dumps)
		}
		got = append(got, strings.Join(names, " "))
		for _, pl := range part.places {
			if !slices.ContainsFunc(part.pieces, func(p piece) bool { return p.name == pl.of }) {
				t.Errorf("the part of %v has a place of %s", names, pl.of)
			}
		}
	}
	want := []string{"home site /dumps/blog", "other", "keys vpn", "moved inside", "wide deep", "db /dumps/db"}
	if !slices.Equal(got, want) {
		t.Errorf("the parts are %q, not %q", got, want)
	}
	all := together(w.apart())
	if len(all.pieces) != len(w.pieces) || len(all.places) != len(w.places) || len(all.loads) != 2 || !slices.Equal(all.asked, w.asked) {
		t.Errorf("together they are %+v", all)
	}
	w.without("site", "wide", "db")
	if len(w.pieces) != 7 || len(w.places) != 8 || len(w.loads) != 0 || slices.ContainsFunc(w.places, func(pl placement) bool { return pl.of == "wide" }) {
		t.Errorf("without some, the rest is %+v", w)
	}
}
