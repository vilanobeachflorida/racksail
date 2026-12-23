package backups

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// oddNames are files as people name them, with what each holds: with
// spaces, in other alphabets, and with the characters that patterns, units
// and shells read as more than themselves.
var oddNames = map[string]string{
	"Grüße aus Köln/lies mich.txt":     "umlauts and spaces",
	"Film.[1080p].mkv":                 "brackets",
	"Film.1.mkv":                       "what the brackets would match as a pattern",
	"[2019/half open [":                "brackets that never close",
	`what's "new" - all of it*?.txt`:   "quotes and wildcards",
	"what's new.txt":                   "nearly the same",
	`wp-content\uploads\logo.png`:      "backslashes",
	"C: 50% of $HOME; #1 & {a,b}~.txt": "what shells and units read",
	"休暇の写真/夏.jpg":                      "another alphabet",
	" spaces around ":                  "spaces at both ends",
	"-rf":                              "looks like an option",
	"!not/**/this":                     "a pattern's own words",
}

// Files come back whatever they are called: each by itself, with nothing
// else beside it, and all of them with the folder they are in. The browser
// of a backup opens their folders, and the test of a destination, which
// restores files by name, passes with them.
func TestRestoresTakeAnyName(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	scope, slug := te.account(t)
	te.site(t, scope, "shop", oddNames)
	dir := siteDir(slug, "shop")
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	points := te.points(t, PointFilter{Scopes: []store.Scope{scope}, Source: SourceBackup})
	if len(points) != 1 {
		t.Fatalf("restore points = %+v", points)
	}
	p := points[0]

	for name, content := range oddNames {
		files, _, err := te.m.pointFiles(ctx, te.Services, p, path.Dir(path.Join(dir, name)), 100)
		if err != nil || !slices.ContainsFunc(files, func(f FileEntry) bool { return f.Path == path.Join(dir, name) }) {
			t.Errorf("the folder of %q holds %+v, %v", name, files, err)
		}
		changed := map[string]string{}
		for other := range oddNames {
			changed[other] = "changed"
		}
		te.write(t, dir, changed)
		r := te.restore(t, scope, RestoreSpec{Point: p.ID, Paths: []string{path.Join(dir, name)}, Replace: true}, owner(scope))
		if r.Status.State != StateDone || r.Status.Files != 1 {
			t.Errorf("restoring %q = %+v", name, r.Status)
		}
		for other := range oddNames {
			want := "changed"
			if other == name {
				want = content
			}
			if got := te.read(t, path.Join(dir, other)); got != want {
				t.Errorf("after restoring %q, %q holds %q, not %q", name, other, got, want)
			}
		}
	}

	if err := te.Machine.Backend().Files.RemoveAll(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if r := te.restore(t, scope, RestoreSpec{Point: p.ID, Paths: []string{dir}}, owner(scope)); r.Status.State != StateDone || r.Status.Files != int64(len(oddNames)) {
		t.Errorf("restoring the folder = %+v", r.Status)
	}
	for name, content := range oddNames {
		if got := te.read(t, path.Join(dir, name)); got != content {
			t.Errorf("%q came back as %q", name, got)
		}
	}
	te.testPasses(t, dest.ID, len(oddNames))
}

// subvolumes makes subvolumes with a file each, as the volumes of a pool
// are, with one below another.
func (te *testEnv) subvolumes(t *testing.T, files map[string]string) {
	t.Helper()
	for _, p := range slices.SortedFunc(maps.Keys(files), func(a, b string) int { return strings.Compare(path.Dir(a), path.Dir(b)) }) {
		if err := te.Machine.Backend().Btrfs.CreateSubvolume(ctx, path.Dir(p)); err != nil {
			t.Fatal(err)
		}
		te.write(t, path.Dir(p), map[string]string{path.Base(p): files[p]})
	}
}

// A folder's backup has what is in subvolumes of their own below it, such as
// a pool's volumes, which a snapshot of the folder's own subvolume holds as
// empty directories. Where one can't be read from its snapshot, all of it is
// read as it is, without the snapshots other programs keep there.
func TestBackupsHoldSubvolumesBelowAFolder(t *testing.T) {
	const media = "/srv/racksail/media"
	for name, more := range map[string]map[string]string{
		"from snapshots": {},
		"live":           {media + "/tv shows/pilot.mkv": "pilot"},
	} {
		t.Run(name, func(t *testing.T) {
			te := newEnv(t)
			te.key(t)
			dest := te.destination(t, "offsite")
			te.write(t, media, map[string]string{"list.txt": "all of it"})
			files := map[string]string{media + "/photos/beach.jpg": "sand", media + "/photos/2026/snow.jpg": "snow"}
			maps.Copy(files, more)
			te.subvolumes(t, files)
			te.write(t, media+"/.snapshots", map[string]string{"1/info.xml": "taken by snapper"})
			if err := te.Machine.Backend().Btrfs.Snapshot(ctx, media+"/photos", media+"/.snapshots/1/snapshot", true); err != nil {
				t.Fatal(err)
			}
			files[media+"/list.txt"] = "all of it"

			pol := te.policy(t, PolicySpec{Name: "media", Target: Target{Paths: []string{media}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
			rec := te.run(t, pol)
			if rec.Outcome != OutcomeSucceeded || rec.Destinations[0].Files != int64(len(files)+1) {
				t.Fatalf("the backup = %+v", rec)
			}
			te.noRunSnapshots(t)
			lines, err := te.Services.Jobs.LogsAfter(ctx, rec.Job, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			live := map[string]any{}
			for _, l := range lines {
				if l.Message == "Reading files as they are, not from a snapshot" {
					live = l.Attrs
				}
			}
			if want := map[string]any{"live": "/srv/racksail, " + media + "/tv shows"}[name]; live["in"] != want {
				t.Errorf("the job's log says it read %v as it is, not %v", live["in"], want)
			}
			p := te.points(t, PointFilter{Source: SourceBackup})[0]
			for f := range files {
				list, _, err := te.m.pointFiles(ctx, te.Services, p, path.Dir(f), 100)
				if err != nil || !slices.ContainsFunc(list, func(e FileEntry) bool { return e.Path == f }) {
					t.Errorf("the backup holds %+v in the folder of %s, %v", list, f, err)
				}
			}
			for f := range files {
				te.write(t, path.Dir(f), map[string]string{path.Base(f): "broken"})
			}
			if r := te.restore(t, store.ServerScope(), RestoreSpec{Point: p.ID, Paths: []string{media}, Replace: true}, nil); r.Status.State != StateDone {
				t.Fatalf("the restore = %+v", r.Status)
			}
			for f, content := range files {
				if got := te.read(t, f); got != content {
					t.Errorf("%s came back as %q", f, got)
				}
			}
		})
	}
}

// noRunSnapshots checks that no backup's snapshot is left.
func (te *testEnv) noRunSnapshots(t *testing.T) {
	t.Helper()
	svs, err := te.Machine.Backend().Btrfs.Subvolumes(ctx, "/srv/racksail")
	if err != nil {
		t.Fatal(err)
	}
	for _, sv := range svs {
		if strings.Contains(sv.Path, "/"+labelRun) {
			t.Errorf("a backup left its snapshot %s", sv.Path)
		}
	}
}

// A schedule's snapshots of a folder hold the subvolumes below it too, and
// restoring the folder from them brings those back in place.
func TestSnapshotSchedulesHoldSubvolumesBelowAFolder(t *testing.T) {
	te := newEnv(t)
	const media = "/srv/racksail/media"
	te.write(t, media, map[string]string{"list.txt": "all of it"})
	files := map[string]string{media + "/photos/beach.jpg": "sand", media + "/photos/2026/snow.jpg": "snow", media + "/tv shows/pilot.mkv": "pilot"}
	te.subvolumes(t, files)
	files[media+"/list.txt"] = "all of it"
	id := store.NewID(Schedule.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Snapshot hourly", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Schedule.Name(), ID: id, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, ScheduleSpec{Name: "hourly", Target: Target{Paths: []string{media}}, Keep: Retention{Last: 2}}),
	}}})
	te.actionJob(t, Schedule.Name(), "snapshot", id)
	points := te.points(t, PointFilter{Source: SourceSnapshot, Origin: id})
	if len(points) != 1 || len(points[0].Mounts) != 4 {
		t.Fatalf("the schedule's snapshots = %+v", points)
	}
	for f := range files {
		te.write(t, path.Dir(f), map[string]string{path.Base(f): "broken"})
	}
	// One file of a subvolume, then all of the folder, here and elsewhere.
	pilot := media + "/tv shows/pilot.mkv"
	for _, spec := range []RestoreSpec{
		{Paths: []string{pilot}, Replace: true},
		{Paths: []string{media}, Replace: true},
		{Paths: []string{media}, To: "/srv/racksail/earlier"},
	} {
		spec.Point = points[0].ID
		want := int64(len(files))
		if spec.Paths[0] == pilot {
			want = 1
		}
		if r := te.restore(t, store.ServerScope(), spec, nil); r.Status.State != StateDone || r.Status.Files != want {
			t.Fatalf("restoring %s to %q = %+v", spec.Paths, spec.To, r.Status)
		}
		if got := te.read(t, pilot); got != "pilot" {
			t.Errorf("after restoring %s, the pilot is %q", spec.Paths, got)
		}
	}
	for f, content := range files {
		if got := te.read(t, f); got != content {
			t.Errorf("%s came back as %q", f, got)
		}
		if got := te.read(t, "/srv/racksail/earlier"+f); got != content {
			t.Errorf("the copy of %s is %q", f, got)
		}
	}
}

// A snapshot shows an empty folder where another disk is. A restore from it
// brings back what is around the disk and says that it holds nothing of what
// was on that, and it refuses to restore from there alone, before it changes
// anything.
func TestSnapshotsGoWithoutOtherDisksBelowAFolder(t *testing.T) {
	const media, disk = "/srv/racksail/media", "/srv/racksail/media/disk"
	te := newEnv(t)
	te.write(t, media, map[string]string{"list.txt": "all of it"})
	te.addDisk(t, "sdx", "ext4", disk, 1<<30)
	te.write(t, disk, map[string]string{"pilot.mkv": "pilot"})
	id := store.NewID(Schedule.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Snapshot hourly", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Schedule.Name(), ID: id, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, ScheduleSpec{Name: "hourly", Target: Target{Paths: []string{media}}, Keep: Retention{Last: 2}}),
	}}})
	te.actionJob(t, Schedule.Name(), "snapshot", id)
	p := te.points(t, PointFilter{Source: SourceSnapshot, Origin: id})[0]
	if !slices.Equal(p.Unprotected, []string{disk}) {
		t.Fatalf("the restore point goes without %q", p.Unprotected)
	}
	te.write(t, media, map[string]string{"list.txt": "broken", "disk/pilot.mkv": "broken"})

	r := te.restore(t, store.ServerScope(), RestoreSpec{Point: p.ID, Paths: []string{media}, Replace: true}, nil)
	if r.Status.State != StateDone || r.Status.Files != 1 || !slices.Equal(r.Status.Lacking, []string{disk}) {
		t.Errorf("restoring the folder = %+v", r.Status)
	}
	if got := te.read(t, media+"/list.txt") + ", " + te.read(t, disk+"/pilot.mkv"); got != "all of it, broken" {
		t.Errorf("the restore put back %s", got)
	}
	for _, path := range []string{disk, disk + "/pilot.mkv"} {
		r := te.restore(t, store.ServerScope(), RestoreSpec{Point: p.ID, Paths: []string{media + "/list.txt", path}, Replace: true}, nil)
		if want := "The restore point " + p.ID + " doesn't hold " + path + "."; r.Status.State != StateFailed || r.Status.Error != want || r.Status.Snapshot != "" {
			t.Errorf("restoring %s = %+v, not %q", path, r.Status, want)
		}
		if _, _, err := te.m.pointFiles(ctx, te.Services, p, path, 10); !ErrNotInPoint.Is(err) {
			t.Errorf("listing %s = %v", path, err)
		}
	}
}

// testPasses has a destination checked and its newest backup tested, and
// checks that the test restored some files.
func (te *testEnv) testPasses(t *testing.T, dest store.ID, files int) {
	t.Helper()
	te.actionJob(t, Destination.Name(), "check", dest)
	tests, _, err := te.m.records().Tests(ctx, dest, 1, TestRestore)
	if err != nil || len(tests) != 1 {
		t.Fatalf("the restore tests = %+v, %v", tests, err)
	}
	if !tests[0].Passed || tests[0].Files != int64(files) {
		t.Errorf("the restore test = %+v, not of %d files", tests[0], files)
	}
}

// A folder of the server's own is backed up and restored whatever it is
// called, with the owners its files had: also IDs that nobody here has, as
// on a disk from another server or in a rootless container's data. One that
// is a subvolume, whose snapshot a unit's properties couldn't name, is read
// as it is, and its snapshot goes.
func TestServersFoldersKeepNamesAndOwners(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	files := te.Machine.Backend().Files
	const media = "/srv/racksail/media"
	shows, films := media+"/TV Shows [HD]", media+"/Films"
	te.write(t, shows, map[string]string{"Pilot (2019).mkv": "pilot"})
	te.write(t, films, map[string]string{"Das Boot.mkv": "boat", "app/data.db": "rows"})
	subvolume := media + "/Home Videos"
	if err := te.Machine.Backend().Btrfs.CreateSubvolume(ctx, subvolume); err != nil {
		t.Fatal(err)
	}
	te.write(t, subvolume, map[string]string{"first steps.mp4": "steps"})
	owners := map[string][2]int{
		shows + "/Pilot (2019).mkv": {99, 98}, shows: {99, 98}, films + "/Das Boot.mkv": {99, 0}, films + "/app": {1065636, 1065637},
		films + "/app/data.db": {1065636, 1065637}, films: {0, 98}, subvolume + "/first steps.mp4": {4711, 4712},
	}
	give := func(p string, ids [2]int) {
		t.Helper()
		tr, err := files.OpenTree(ctx, path.Dir(p))
		if err != nil {
			t.Fatal(err)
		}
		defer tr.Close()
		if err := tr.(system.TreeOwners).SetOwnerIDs(path.Base(p), ids[0], ids[1]); err != nil {
			t.Fatal(err)
		}
	}
	for p, ids := range owners {
		give(p, ids)
	}
	paths := []string{shows, films, subvolume}
	pol := te.policy(t, PolicySpec{Name: "media", Target: Target{Paths: paths, Exclude: []string{"*.größe", "/srv/racksail/media/*/[ab]?"}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	te.noRunSnapshots(t)
	points := te.points(t, PointFilter{Source: SourceBackup})
	if len(points) != 1 || !slices.Equal(points[0].Paths, paths) {
		t.Fatalf("restore points = %+v", points)
	}
	for _, p := range []string{shows, films, subvolume + "/first steps.mp4"} {
		if err := files.RemoveAll(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	r := te.restore(t, store.ServerScope(), RestoreSpec{Point: points[0].ID, Paths: paths}, nil)
	if r.Status.State != StateDone || r.Status.Files != 4 {
		t.Fatalf("the restore = %+v", r.Status)
	}
	for p, content := range map[string]string{shows + "/Pilot (2019).mkv": "pilot", films + "/Das Boot.mkv": "boat", films + "/app/data.db": "rows", subvolume + "/first steps.mp4": "steps"} {
		if got := te.read(t, p); got != content {
			t.Errorf("%s came back as %q", p, got)
		}
	}
	for p, ids := range owners {
		// The folders a restore is given are made for it when they are gone.
		if p == shows || p == films {
			continue
		}
		info, err := files.Stat(ctx, p)
		if err != nil || info.UID != ids[0] || info.GID != ids[1] {
			t.Errorf("%s came back as %d:%d's, not %v's: %v", p, info.UID, info.GID, ids, err)
		}
	}
	te.testPasses(t, dest.ID, 4)
}

// A name that isn't text can't be asked for by itself, and the panel says
// to restore the folder instead.
func TestRestoresOfNamesThatArentText(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	scope, slug := te.account(t)
	te.site(t, scope, "shop", map[string]string{"index.php": "v1", "M\xfcller.jpg": "photo"})
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	p := te.points(t, PointFilter{Scopes: []store.Scope{scope}, Source: SourceBackup})[0]
	files, _, err := te.m.pointFiles(ctx, te.Services, p, siteDir(slug, "shop"), 100)
	if err != nil || len(files) != 2 {
		t.Fatalf("the files = %+v, %v", files, err)
	}
	for _, f := range files {
		_, err := te.Submit(t, changeset.Request{Title: "Restore", Actor: owner(scope), Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: Restore.Name(), Scope: scope, Spec: modulestest.JSON(t, RestoreSpec{Point: p.ID, Paths: []string{f.Path}}),
		}}})
		if f.Name == "index.php" {
			if err != nil {
				t.Errorf("restoring %s: %v", f.Path, err)
			}
			continue
		}
		if f := i18n.From(err); f == nil || !slices.ContainsFunc(f.Fields, func(fe i18n.FieldError) bool {
			return fe.Path == "spec.paths[0]" && strings.Contains(fe.Message, "restore the folder it is in")
		}) {
			t.Errorf("restoring a name that isn't text: %v", err)
		}
	}
	te.testPasses(t, dest.ID, 1)
}

// A folder is backed up to a destination on the same disk, as the ones that
// name no other place are, although the snapshot of the folder's subvolume
// is shown in the place of what holds the repository too. The backup leaves
// the repository out, and errors name it by its own place.
func TestBackupsBesideTheirDestination(t *testing.T) {
	const media = "/srv/racksail/media"
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "disk")
	files := te.Machine.Backend().Files
	repository := LocalRepositories + "/disk"
	te.write(t, media, map[string]string{"song.flac": "la"})
	both, err := agent.SnapshotPaths.Call(ctx, te.Agent, agent.SnapshotPathsInput{Paths: []string{media, repository}, Label: labelRun + "1"}, agent.CallOptions{Check: true})
	if err != nil || len(both.Snapshots) != 1 || both.Snapshots[0].Source != "/srv/racksail" {
		t.Fatalf("the folder and the repository are in %+v, %v", both, err)
	}
	pol := te.policy(t, PolicySpec{Name: "media", Target: Target{Paths: []string{"/srv/racksail"}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	points := te.points(t, PointFilter{Source: SourceBackup})
	kept, err := files.ReadDir(ctx, repository+"/snapshots")
	if err != nil || len(points) != 1 || len(kept) != 1 {
		t.Fatalf("%d backups are listed and %d in the repository, %v", len(points), len(kept), err)
	}
	repo, err := te.m.repoOf(ctx, te.Services, dest.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	list, err := ListFiles.Call(ctx, te.Agent, FilesInput{Repo: repo, Snapshot: points[0].Snapshot, Dir: "/srv/racksail", Recursive: true, Limit: 1000}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range list.Entries {
		names = append(names, e.Path)
	}
	if !slices.Contains(names, media+"/song.flac") || slices.ContainsFunc(names, func(p string) bool { return strings.HasPrefix(p, LocalRepositories+"/") }) {
		t.Errorf("the backup holds %v", names)
	}

	if err := errors.Join(files.RemoveAll(ctx, repository+"/locks"), files.WriteFile(ctx, repository+"/locks", nil, 0o600, system.Owner{})); err != nil {
		t.Fatal(err)
	}
	// Before the destination's status says that something is wrong, and after.
	for range 2 {
		rec := te.run(t, pol)
		if rec.Outcome != OutcomeFailed || !strings.Contains(rec.Message, "open "+repository+"/locks/") || strings.Contains(rec.Message, RunDir) {
			t.Errorf("the backup to a damaged repository = %s: %s", rec.Outcome, rec.Message)
		}
		if err := te.Runner.Reconcile(ctx, dest.ID, nil); err == nil {
			t.Error("the damaged repository opens")
		}
	}
	if left, err := files.ReadDir(ctx, RunDir); err != nil || len(left) != 0 {
		t.Errorf("the runs left %v, %v", left, err)
	}
}

// An account with hundreds of mailboxes or sites has a path or two for
// each, and patterns beside them: all of it is snapshotted, backed up,
// tested and restored.
func TestAccountsWithHundredsOfPaths(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	scope, slug := te.account(t)
	const sites = 300
	req := changeset.Request{Title: "Add sites"}
	for i := range sites {
		name := fmt.Sprintf("site-%d", i)
		req.Changes = append(req.Changes, changeset.Change{
			Op: changeset.OpCreate, Kind: siteKind.Name(), ID: store.NewID(siteKind.Info().Prefix), Scope: scope, Spec: modulestest.JSON(t, siteSpec{Name: name}),
		})
		te.write(t, siteDir(slug, name), map[string]string{"index.html": name})
	}
	te.MustApply(t, req)
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	rec := te.run(t, pol)
	if rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	p := te.points(t, PointFilter{Scopes: []store.Scope{scope}, Source: SourceBackup})[0]
	if len(p.Resources) != sites {
		t.Errorf("the backup holds %d resources", len(p.Resources))
	}
	var resources []RestoreResource
	for _, r := range p.Resources {
		resources = append(resources, RestoreResource{ID: r.ID})
	}
	te.write(t, siteDir(slug, "site-299"), map[string]string{"index.html": "broken"})
	if r := te.restore(t, scope, RestoreSpec{Point: p.ID, Resources: resources, Replace: true}, owner(scope)); r.Status.State != StateDone || r.Status.Files != sites {
		t.Errorf("the restore = %+v", r.Status)
	}
	if got := te.read(t, siteDir(slug, "site-299")+"/index.html"); got != "site-299" {
		t.Errorf("the last site came back as %q", got)
	}
	te.testPasses(t, dest.ID, sites)
}

// The restore test takes a sample of an account's many small files, and
// leaves room in it for its other paths, whichever comes first.
func TestTheSampleOfManySmallFiles(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	scope, slug := te.account(t)
	many := map[string]string{}
	for i := range testSampleFiles + 500 {
		many["mail/"+strconv.Itoa(i)] = strconv.Itoa(i)
	}
	te.site(t, scope, "archive", many)
	for _, name := range []string{"aaa", "blog", "shop"} {
		te.site(t, scope, name, map[string]string{"index.html": name})
	}
	if rec := te.run(t, te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	te.actionJob(t, Destination.Name(), "check", dest.ID)
	tests, _, err := te.m.records().Tests(ctx, dest.ID, 1, TestRestore)
	if err != nil || len(tests) != 1 || !tests[0].Passed || tests[0].Files <= testSampleShare || tests[0].Files > testSampleFiles {
		t.Fatalf("the restore test = %+v, %v", tests, err)
	}
	sampled := map[string]int{}
	for _, c := range te.Machine.Calls() {
		if c.Area != "files" || c.Op != "write" || !strings.HasPrefix(c.Target, StagingDir+"/test-") {
			continue
		}
		for _, name := range []string{"aaa", "archive", "blog", "shop"} {
			if strings.Contains(c.Target, siteDir(slug, name)+"/") {
				sampled[name]++
			}
		}
	}
	if sampled["aaa"] != 1 || sampled["blog"] != 1 || sampled["shop"] != 1 || int64(sampled["archive"]) != tests[0].Files-3 {
		t.Errorf("the sample = %v of %d files", sampled, tests[0].Files)
	}
}

// The limits on what one run of restic takes leave room for accounts with
// a few thousand mailboxes.
func TestBackupsTakeThousandsOfMailboxes(t *testing.T) {
	in := BackupInput{Repo: Repo{Name: "offsite", Location: "/mnt/racksail/usb1/backups", Password: strings.Repeat("k", 20)}, Tags: []string{"racksail"}, Host: "web1"}
	const mailboxes = 2000
	for i := range mailboxes {
		for _, p := range []string{fmt.Sprintf("/srv/racksail/mail/user%d", i), fmt.Sprintf("/srv/racksail/sieve/user%d", i)} {
			in.Paths = append(in.Paths, p)
			for _, x := range []string{"cyrus.cache", "cyrus.squat", "*.lock"} {
				in.Exclude = append(in.Exclude, p+"/"+x)
			}
		}
	}
	if err := in.Validate(); err != nil {
		t.Error(err)
	}
	if err := (agent.SnapshotPathsInput{Paths: in.Paths, Label: "bkrun_1"}).Validate(); err != nil {
		t.Error(err)
	}
	if err := (RestoreInput{Repo: in.Repo, Snapshot: "9f2c4e1a", Include: in.Paths, Target: StagingDir + "/restore-1"}).Validate(); err != nil {
		t.Error(err)
	}
}

// A path is given to restic as the pattern that matches it and nothing
// else, and what can't be given by name is refused.
func TestPathsAsPatterns(t *testing.T) {
	for p, want := range map[string]string{
		"/srv/racksail/plain.txt": "/srv/racksail/plain.txt",
		"/a/Film [1080p].mkv":     `/a/Film \[1080p].mkv`,
		`/a/b\c`:                  `/a/b\\c`,
		"/a/*/?":                  `/a/\*/\?`,
		"/a/**/c":                 `/a/\*\*/c`,
	} {
		got := patternOf(p)
		if got != want {
			t.Errorf("the pattern of %s is %s, not %s", p, got, want)
		}
		if !wellFormed(got) {
			t.Errorf("the pattern %s isn't well formed", got)
		}
	}
	for name := range maps.Keys(oddNames) {
		p := path.Join("/srv/racksail", name)
		for other := range maps.Keys(oddNames) {
			o := path.Join("/srv/racksail", other)
			if ok, err := path.Match(patternOf(p), o); err != nil || ok != (p == o) {
				t.Errorf("the pattern of %q matches %q: %v, %v", p, o, ok, err)
			}
		}
		if err := checkPath(p); err != nil {
			t.Errorf("%q: %v", p, err)
		}
		if plain := !strings.ContainsAny(p, " \"'\\:ößü休"); (checkPlainPath(p) == nil) != plain {
			t.Errorf("%q is a plain path: %v", p, !plain)
		}
	}
	for _, p := range []string{"", "/", "relative", "/a/../b", "/a/", "/a//b", "/a/line\nbreak", "/a/\x7f", "/a/M\xfcller", "/a/M\ufffdller", "/a/\x00"} {
		if err := checkPath(p); err == nil {
			t.Errorf("%q was taken", p)
		}
	}
	for pattern, ok := range map[string]bool{
		"*.tmp": true, "/srv/racksail/accounts/*/tmp": true, "!keep.tmp": true, "**/cache": true, "[a-z]*": true, "*.größe": true,
		"": false, "[abc": false, "/a/[/b": false, `ends\`: false, "line\nbreak": false, "M\xfcller": false,
	} {
		if err := checkPatterns([]string{pattern}); (err == nil) != ok {
			t.Errorf("the pattern %q: %v", pattern, err)
		}
	}
}
