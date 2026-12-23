package backups

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// looks says of everything at and below a path whose it is, its mode, when it
// last changed and where a link leads.
func (te *testEnv) looks(t *testing.T, p string) map[string]string {
	t.Helper()
	files := te.Machine.Backend().Files
	info, err := files.Stat(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{p: fmt.Sprintf("%s %d:%d %s %s", info.Mode, info.UID, info.GID, info.ModTime.UTC().Format(time.DateTime), info.Target)}
	if info.IsDir() {
		below, err := files.ReadDir(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range below {
			maps.Copy(out, te.looks(t, e.Path))
		}
	}
	return out
}

// same compares what a folder looks like with what it should.
func same(t *testing.T, when string, got, want map[string]string) {
	t.Helper()
	for _, p := range slices.Sorted(maps.Keys(want)) {
		if got[p] != want[p] {
			t.Errorf("%s, %s is %q, not %q", when, p, got[p], want[p])
		}
	}
	for _, p := range slices.Sorted(maps.Keys(got)) {
		if _, ok := want[p]; !ok {
			t.Errorf("%s, %s is there", when, p)
		}
	}
}

// What a restore brings back is as it was: a photo keeps the day it was
// taken, and a folder whose it is and who may open it, the restored one
// itself included. So does what is put back after a restore replaced it.
func TestRestoresKeepOwnersModesAndTimes(t *testing.T) {
	const media = "/srv/racksail/media"
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	files := te.Machine.Backend().Files
	te.write(t, media, map[string]string{"photos/2019/beach.jpg": "sand", "photos/list.txt": "one", "notes": "mine"})
	te.subvolumes(t, map[string]string{media + "/trips/snow.jpg": "snow"})
	if err := files.Symlink(ctx, "photos/2019/beach.jpg", media+"/latest"); err != nil {
		t.Fatal(err)
	}
	// set gives each path an owner, a mode and a day of its own, and what is
	// made in a folder its group.
	set := func(year int, paths ...string) {
		t.Helper()
		for i, p := range paths {
			id := fmt.Sprint(year + i)
			if err := files.Chown(ctx, p, system.Owner{User: id, Group: id}); err != nil {
				t.Fatal(err)
			}
			if err := files.Chmod(ctx, p, fs.ModeSetgid|0o700|fs.FileMode((3*year+i)%8<<3)); err != nil {
				t.Fatal(err)
			}
			if err := te.Machine.SetModTime(p, time.Date(year, time.March, i+1, 12, 0, 0, 0, time.UTC)); err != nil {
				t.Fatal(err)
			}
		}
	}
	all := []string{media, media + "/photos", media + "/photos/2019", media + "/photos/2019/beach.jpg", media + "/photos/list.txt", media + "/notes", media + "/trips", media + "/trips/snow.jpg"}
	set(2019, all...)
	if err := te.Machine.SetModTime(media+"/latest", time.Date(2018, time.May, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	then := te.looks(t, media)
	pol := te.policy(t, PolicySpec{Name: "media", Target: Target{Paths: []string{media}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	p := te.points(t, PointFilter{Source: SourceBackup})[0]
	restore := func(from string, spec RestoreSpec) RestoreStatus {
		t.Helper()
		spec.Point = from
		r := te.restore(t, store.ServerScope(), spec, nil)
		if r.Status.State != StateDone {
			t.Fatalf("restoring %+v = %+v", spec, r.Status)
		}
		return r.Status
	}

	if err := files.RemoveAll(ctx, media); err != nil {
		t.Fatal(err)
	}
	restore(p.ID, RestoreSpec{Paths: []string{media}})
	same(t, "after losing the folder", te.looks(t, media), then)

	// Only what is missing comes back, a folder on the way as it was too,
	// and the rest stays as it is now.
	set(2024, all...)
	if err := files.RemoveAll(ctx, media+"/photos/2019"); err != nil {
		t.Fatal(err)
	}
	set(2024, all[:2]...)
	want := te.looks(t, media)
	restore(p.ID, RestoreSpec{Paths: []string{media + "/photos/2019/beach.jpg"}})
	got := te.looks(t, media)
	want[all[2]], want[all[3]] = then[all[2]], then[all[3]]
	if whose := strings.Join(strings.Fields(then[all[2]])[:2], " "); !strings.HasPrefix(got[all[2]], whose+" ") {
		t.Errorf("the folder on the way is %q, not %s", got[all[2]], whose)
	}
	got[all[1]], got[all[2]] = want[all[1]], want[all[2]]
	same(t, "after losing a photo", got, want)
	if err := files.RemoveAll(ctx, media+"/photos/2019"); err != nil {
		t.Fatal(err)
	}
	restore(p.ID, RestoreSpec{Paths: []string{media}})
	got = te.looks(t, media)
	got[all[1]] = want[all[1]]
	same(t, "after losing a folder of photos", got, want)

	// Replacing makes all of it as it was, and it can be put back, also what
	// is in a subvolume of its own.
	if err := files.RemoveAll(ctx, media+"/photos/2019"); err != nil {
		t.Fatal(err)
	}
	te.write(t, media, map[string]string{"photos/2019": "a file in the folder's place", "photos/list.txt": "two", "trips/snow.jpg": "mud"})
	set(2022, all[0], all[1], all[2], all[4], all[5], all[6], all[7])
	now := te.looks(t, media)
	before := restore(p.ID, RestoreSpec{Paths: []string{media}, Replace: true}).Snapshot
	same(t, "after replacing", te.looks(t, media), then)
	if before == "" {
		t.Fatal("nothing was taken of what the restore replaced")
	}
	if err := files.RemoveAll(ctx, media+"/photos/2019"); err != nil {
		t.Fatal(err)
	}
	restore(before, RestoreSpec{Paths: []string{media}, Replace: true})
	same(t, "after putting it back", te.looks(t, media), now)
	if err := files.RemoveAll(ctx, media); err != nil {
		t.Fatal(err)
	}
	restore(before, RestoreSpec{Paths: []string{media}})
	same(t, "after losing the folder again", te.looks(t, media), now)
	for name, content := range map[string]string{"photos/2019": "a file in the folder's place", "photos/list.txt": "two", "trips/snow.jpg": "mud", "notes": "mine"} {
		if got := te.read(t, path.Join(media, name)); got != content {
			t.Errorf("%s was put back as %q", name, got)
		}
	}
}

// A folder stays when the backup has a file or a link in its place, as what
// is in it may be nowhere else.
func TestRestoresNeverReplaceAFolderWithAFile(t *testing.T) {
	const media = "/srv/racksail/media"
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	files := te.Machine.Backend().Files
	te.write(t, media, map[string]string{"list": "one", "photos/beach.jpg": "sand"})
	if err := files.Symlink(ctx, "photos", media+"/latest"); err != nil {
		t.Fatal(err)
	}
	pol := te.policy(t, PolicySpec{Name: "media", Target: Target{Paths: []string{media}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	for _, p := range []string{"list", "latest", "photos/beach.jpg"} {
		if err := files.Remove(ctx, media+"/"+p); err != nil {
			t.Fatal(err)
		}
	}
	te.write(t, media, map[string]string{"list/new.txt": "new", "latest/new.jpg": "newer"})
	p := te.points(t, PointFilter{Source: SourceBackup})[0]
	r := te.restore(t, store.ServerScope(), RestoreSpec{Point: p.ID, Paths: []string{media}, Replace: true}, nil)
	if r.Status.State != StateDone || r.Status.Files != 1 {
		t.Errorf("the restore = %+v", r.Status)
	}
	for name, content := range map[string]string{"list/new.txt": "new", "latest/new.jpg": "newer", "photos/beach.jpg": "sand"} {
		if got := te.read(t, path.Join(media, name)); got != content {
			t.Errorf("%s is %q", name, got)
		}
	}
}

// Backups made before subvolumes were taken with what is around them hold an
// empty folder for each, everyone's to open. Replacing from such a backup
// leaves the one that is there as it is, an account's home say, and gives any
// other folder back what it had. Whoever asks for such a folder alone is told
// that the backup has nothing in it.
func TestRestoresLeaveWhatTheBackupHasAStandInFor(t *testing.T) {
	const homes = "/srv/racksail/homes"
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	files := te.Machine.Backend().Files
	te.write(t, homes, map[string]string{"list": "acme"})
	was := map[string]fs.FileMode{homes + "/acme": 0o755, homes + "/new": 0o755, homes + "/drop": 0o777 | fs.ModeSticky}
	for p, mode := range was {
		if err := errors.Join(files.Mkdir(ctx, p, 0o755, system.Owner{}), files.Chmod(ctx, p, mode)); err != nil {
			t.Fatal(err)
		}
	}
	pol := te.policy(t, PolicySpec{Name: "homes", Target: Target{Paths: []string{homes}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	p := te.points(t, PointFilter{Source: SourceBackup})[0]

	te.write(t, homes, map[string]string{"list": "nobody", "acme/index.html": "hello"})
	for home := range was {
		if err := errors.Join(files.Chown(ctx, home, system.Owner{User: "1001", Group: "1001"}), files.Chmod(ctx, home, 0o710|fs.ModeSetgid)); err != nil {
			t.Fatal(err)
		}
	}
	now := te.looks(t, homes)
	acme := homes + "/acme"
	for _, tt := range []struct {
		paths, lacking []string
		state, why     string
	}{
		{[]string{homes}, nil, StateDone, ""},
		{[]string{homes + "/list", acme}, []string{acme}, StateDone, ""},
		{[]string{acme}, []string{acme}, StateFailed, "The restore point " + p.ID + " holds no files in " + acme + ", so nothing came back."},
	} {
		paths := tt.paths
		r := te.restore(t, store.ServerScope(), RestoreSpec{Point: p.ID, Paths: paths, Replace: true}, nil)
		if r.Status.State != tt.state || r.Status.Error != tt.why || !slices.Equal(r.Status.Lacking, tt.lacking) {
			t.Fatalf("restoring %q = %+v", paths, r.Status)
		}
		got := te.looks(t, homes)
		if !strings.HasPrefix(got[homes+"/drop"], "dtrwxrwxrwx 0:0 ") {
			t.Errorf("after restoring %q, the folder that was everyone's to write is %q", paths, got[homes+"/drop"])
		}
		for _, p := range []string{homes + "/acme", homes + "/acme/index.html", homes + "/new"} {
			if got[p] != now[p] {
				t.Errorf("after restoring %q, %s is %q, not %q", paths, p, got[p], now[p])
			}
		}
	}
	if got := te.read(t, homes+"/list"); got != "acme" {
		t.Errorf("the list was put back as %q", got)
	}
}

// A restore that brings nothing back because the backup hasn't got it says
// so, instead of that it is done. One that finds something of what it was
// asked for restores that.
func TestRestoresOfWhatTheBackupHasnt(t *testing.T) {
	const media = "/srv/racksail/media"
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	te.write(t, media, map[string]string{"photos/beach.jpg": "sand"})
	pol := te.policy(t, PolicySpec{Name: "media", Target: Target{Paths: []string{media}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	p := te.points(t, PointFilter{Source: SourceBackup})[0]
	never, beach := media+"/photos/never.jpg", media+"/photos/beach.jpg"
	r := te.restore(t, store.ServerScope(), RestoreSpec{Point: p.ID, Paths: []string{never}, Replace: true}, nil)
	if want := "The restore point " + p.ID + " doesn't hold " + never + "."; r.Status.State != StateFailed || r.Status.Error != want {
		t.Errorf("restoring what isn't there = %+v, not %q", r.Status, want)
	}
	r = te.restore(t, store.ServerScope(), RestoreSpec{Point: p.ID, Paths: []string{never, beach}, Replace: true}, nil)
	if r.Status.State != StateDone || r.Status.Files != 1 || !slices.Equal(r.Status.Lacking, []string{never}) {
		t.Errorf("restoring both = %+v", r.Status)
	}
	te.saysRestored(t, r.ID, "put back what that holds, which is nothing of "+never+".")
	r = te.restore(t, store.ServerScope(), RestoreSpec{Point: p.ID, Paths: []string{beach}, Replace: true}, nil)
	if r.Status.State != StateDone || r.Status.Lacking != nil {
		t.Errorf("restoring what is there = %+v", r.Status)
	}
	te.saysRestored(t, r.ID, "put its data back.")
}

// What a restore replaced comes back by the paths its restore point lists, as
// the panel's Put back asks for them, also those an earlier release recorded
// as of a resource without an ID.
func TestPuttingBackWhatARestoreReplaced(t *testing.T) {
	const media = "/srv/racksail/media"
	beach, snow := media+"/beach.jpg", media+"/snow.jpg"
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	te.write(t, media, map[string]string{"beach.jpg": "sand", "snow.jpg": "snow"})
	pol := te.policy(t, PolicySpec{Name: "media", Target: Target{Paths: []string{media}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	p := te.points(t, PointFilter{Source: SourceBackup})[0]
	for _, earlier := range []bool{false, true} {
		te.write(t, media, map[string]string{"beach.jpg": "a lake", "snow.jpg": "rain"})
		r := te.restore(t, store.ServerScope(), RestoreSpec{Point: p.ID, Paths: []string{beach, snow}, Replace: true}, nil)
		if r.Status.State != StateDone || te.read(t, beach) != "sand" {
			t.Fatalf("the restore = %+v", r.Status)
		}
		before, err := te.m.pointOf(ctx, te.Services, te.Store, r.Status.Snapshot)
		if err != nil {
			t.Fatal(err)
		}
		if earlier {
			before.Paths, before.Resources = nil, []PointResource{{Paths: before.Paths}}
			if err := te.m.records().PutPoints(ctx, []Point{before}); err != nil {
				t.Fatal(err)
			}
		}
		v := viewOf(ctx, te.Store, te.Services.Kinds, before)
		if !slices.Equal(v.Paths, []string{beach, snow}) || v.Resources != nil {
			t.Fatalf("what the restore replaced is listed as %q of %+v", v.Paths, v.Resources)
		}
		r = te.restore(t, store.ServerScope(), RestoreSpec{Point: before.ID, Paths: v.Paths, Replace: true}, nil)
		if got := te.read(t, beach) + ", " + te.read(t, snow); r.Status.State != StateDone || got != "a lake, rain" {
			t.Errorf("putting it back = %+v, and there is %s", r.Status, got)
		}
	}
}

// saysRestored checks how the event of a restore that is done ends.
func (te *testEnv) saysRestored(t *testing.T, restore store.ID, end string) {
	t.Helper()
	list, _, err := te.Events.QueryEvents(ctx, events.Query{Types: []string{EventRestoreCompleted}, Subject: restore})
	if err != nil || len(list) != 1 || !strings.HasSuffix(list[0].Message, end) {
		t.Errorf("the restore said %+v, %v, not that it %s", list, err, end)
	}
}

// A folder that was empty when it was backed up comes back empty when the
// backup was taken of that folder: an account that keeps nothing yet, say.
func TestRestoresOfFoldersThatWereEmpty(t *testing.T) {
	const inbox = "/srv/racksail/inbox"
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	files := te.Machine.Backend().Files
	if err := files.Mkdir(ctx, inbox, 0o770, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	pol := te.policy(t, PolicySpec{Name: "inbox", Target: Target{Paths: []string{inbox}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	p := te.points(t, PointFilter{Source: SourceBackup})[0]
	if err := files.RemoveAll(ctx, inbox); err != nil {
		t.Fatal(err)
	}
	if r := te.restore(t, store.ServerScope(), RestoreSpec{Point: p.ID, Paths: []string{inbox}}, nil); r.Status.State != StateDone || r.Status.Lacking != nil {
		t.Errorf("restoring an empty folder = %+v", r.Status)
	}
	if info, err := files.Stat(ctx, inbox); err != nil || !info.IsDir() || info.Perm() != 0o770 {
		t.Errorf("the folder came back as %+v, %v", info, err)
	}
}

// What an account restores in place is as it was, the folders on the way
// included, and what it restores into another folder is its own.
func TestAccountsRestoreInPlaceAndElsewhere(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	scope, slug := te.account(t)
	te.site(t, scope, "shop", map[string]string{"uploads/2019/beach.jpg": "sand"})
	files := te.Machine.Backend().Files
	uploads := siteDir(slug, "shop") + "/uploads"
	for p, mode := range map[string]fs.FileMode{uploads: 0o770 | fs.ModeSetgid, uploads + "/2019": 0o750 | fs.ModeSetgid, uploads + "/2019/beach.jpg": 0o640} {
		if err := errors.Join(files.Chown(ctx, p, system.Owner{User: slug, Group: "users"}), files.Chmod(ctx, p, mode)); err != nil {
			t.Fatal(err)
		}
	}
	was := te.looks(t, uploads)
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	p := te.points(t, PointFilter{Scopes: []store.Scope{scope}, Source: SourceBackup})[0]
	// mine drops the days, which the folder on the way hasn't.
	mine := func(looks map[string]string) map[string]string {
		out := map[string]string{}
		for p, look := range looks {
			out[p] = strings.Join(strings.Fields(look)[:2], " ")
		}
		return out
	}
	for _, paths := range [][]string{{uploads + "/2019/beach.jpg"}, {uploads}} {
		if err := files.RemoveAll(ctx, uploads); err != nil {
			t.Fatal(err)
		}
		if r := te.restore(t, scope, RestoreSpec{Point: p.ID, Paths: paths}, owner(scope)); r.Status.State != StateDone || r.Status.Files != 1 {
			t.Errorf("restoring %q = %+v", paths, r.Status)
		}
		same(t, "after restoring "+paths[0], mine(te.looks(t, uploads)), mine(was))
	}
	to := accountHome(slug) + "/earlier"
	if r := te.restore(t, scope, RestoreSpec{Point: p.ID, Paths: []string{uploads}, To: to}, owner(scope)); r.Status.State != StateDone || r.Status.Files != 1 {
		t.Errorf("restoring to %s = %+v", to, r.Status)
	}
	moved := to + strings.TrimPrefix(uploads, accountHome(slug))
	for p, want := range map[string]fs.FileMode{to: fs.ModeDir | 0o755, path.Dir(moved): fs.ModeDir | 0o755, moved: fs.ModeDir | 0o770, moved + "/2019": fs.ModeDir | 0o750, moved + "/2019/beach.jpg": 0o640} {
		if info, err := files.Stat(ctx, p); err != nil || info.Owner != slug || info.Group != slug || info.Mode != want {
			t.Errorf("%s is %+v, %v", p, info, err)
		}
	}
}
