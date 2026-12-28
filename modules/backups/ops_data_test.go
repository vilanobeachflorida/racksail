package backups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// addDisk puts a disk in the server, whose filesystem is mounted at a
// directory.
func (te *testEnv) addDisk(t *testing.T, name, fstype, at string, size int64) {
	t.Helper()
	if err := te.Machine.AddDisk(system.Disk{Name: name, Model: "SIM DISK", Serial: "S-" + name, SizeBytes: size, FSType: fstype}); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.EnsureDir.Call(ctx, te.Agent, agent.EnsureDirInput{Path: at, Mode: 0o755, Parents: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := te.Machine.Backend().Mounts.Mount(ctx, system.Mount{Source: "/dev/" + name, Target: at, FSType: fstype}); err != nil {
		t.Fatal(err)
	}
}

// names are what is in a directory.
func (te *testEnv) names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := te.Machine.Backend().Files.ReadDir(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, e := range entries {
		out = append(out, path.Base(e.Path))
	}
	slices.Sort(out)
	return out
}

// backedUp backs up a folder to a destination away from the server and
// returns the restore point.
func (te *testEnv) backedUp(t *testing.T, dir string) Point {
	t.Helper()
	te.key(t)
	dest := te.destination(t, "offsite")
	pol := te.policy(t, PolicySpec{Name: "data", Target: Target{Paths: []string{dir}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	return te.points(t, PointFilter{Source: SourceBackup})[0]
}

// leftNothing fails when a restore left something on a disk or in the
// staging.
func (te *testEnv) leftNothing(t *testing.T, disk string) {
	t.Helper()
	if te.exists(disk + "/" + system.RestoreDir) {
		t.Errorf("a restore left something on the disk: %v", te.names(t, disk+"/"+system.RestoreDir))
	}
	if te.exists(StagingDir) {
		if left := te.names(t, StagingDir); len(left) > 0 {
			t.Errorf("a restore left something in the staging: %v", left)
		}
	}
}

// A shared folder can hold more than the system's disk has room for. What a
// restore brings back goes to the folder's own disk from the start and is
// moved into its place there, and it looks as it did.
func TestRestoresBringDataBackOnItsOwnDisk(t *testing.T) {
	const disk, media = "/mnt/racksail/films", "/mnt/racksail/films/media"
	te := newEnv(t)
	te.addDisk(t, "sdx", "xfs", disk, 1<<40)
	film := strings.Repeat("a film ", 20<<10)
	te.write(t, media, map[string]string{"film.mkv": film, "trips/beach.mkv": "sand", "notes.txt": "one"})
	files := te.Machine.Backend().Files
	for i, p := range []string{media + "/film.mkv", media + "/trips", media} {
		id := fmt.Sprint(1000 + i)
		if err := files.Chown(ctx, p, system.Owner{User: id, Group: id}); err != nil {
			t.Fatal(err)
		}
		if err := files.Chmod(ctx, p, fs.ModeSetgid|0o750); err != nil {
			t.Fatal(err)
		}
		if err := te.Machine.SetModTime(p, time.Date(2019, time.June, 1+i, 0, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
	}
	then := te.looks(t, media)
	p := te.backedUp(t, media)
	// The staging is on a disk much smaller than the folder.
	te.addDisk(t, "sdy", "ext4", StagingDir, 64<<10)

	if err := files.RemoveAll(ctx, media); err != nil {
		t.Fatal(err)
	}
	te.Machine.ResetCalls()
	r := te.restore(t, store.ServerScope(), RestoreSpec{Point: p.ID, Paths: []string{media}}, nil)
	if r.Status.State != StateDone || r.Status.Files != 3 {
		t.Fatalf("the restore = %+v", r.Status)
	}
	same(t, "after losing the folder", te.looks(t, media), then)
	te.leftNothing(t, disk)
	moved := disk + "/" + system.RestoreDir + "/" + path.Base(restoreStaging(r.ID)) + media + "/film.mkv " + media + "/film.mkv"
	var found bool
	for _, c := range te.Machine.Calls() {
		found = found || c.Op == "rename" && c.Target == moved
		if underAny(c.Target, []string{StagingDir}) && strings.HasSuffix(c.Target, "film.mkv") {
			t.Errorf("%s %s of a file that goes to another disk: %s", c.Area, c.Op, c.Target)
		}
	}
	if !found {
		t.Error("the film wasn't moved into its place")
	}

	// What is there stays, or is replaced when that is asked for.
	te.write(t, media, map[string]string{"notes.txt": "two"})
	if err := files.Remove(ctx, media+"/film.mkv"); err != nil {
		t.Fatal(err)
	}
	for _, replace := range []bool{false, true} {
		r := te.restore(t, store.ServerScope(), RestoreSpec{Point: p.ID, Paths: []string{media}, Replace: replace}, nil)
		if r.Status.State != StateDone {
			t.Fatalf("the restore = %+v", r.Status)
		}
		want := map[bool]string{false: "two", true: "one"}[replace]
		if got := te.read(t, media+"/notes.txt"); got != want {
			t.Errorf("replacing %v, the notes say %q, not %q", replace, got, want)
		}
		if te.read(t, media+"/film.mkv") != film {
			t.Errorf("replacing %v, the film didn't come back", replace)
		}
		te.leftNothing(t, disk)
	}
}

// Everyone may be allowed to write at the top of a disk. What someone put
// where restores keep their data there is neither used nor touched, and the
// data comes back by way of the staging.
func TestRestoresLeaveADirectoryThatIsntTheirs(t *testing.T) {
	const disk, media = "/mnt/racksail/films", "/mnt/racksail/films/media"
	const planted = disk + "/" + system.RestoreDir
	te := newEnv(t)
	te.addDisk(t, "sdx", "xfs", disk, 1<<40)
	te.write(t, media, map[string]string{"film.mkv": "a film"})
	p := te.backedUp(t, media)
	files := te.Machine.Backend().Files
	someone := system.Owner{User: "1000", Group: "1000"}
	for what, plant := range map[string]func() error{
		"a directory of someone's": func() error {
			if err := files.Mkdir(ctx, planted, 0o700, someone); err != nil {
				return err
			}
			return files.WriteFile(ctx, planted+"/theirs.txt", []byte("mine"), 0o644, someone)
		},
		"a directory open to everyone": func() error { return files.Mkdir(ctx, planted, 0o777, system.Owner{}) },
		"a file":                       func() error { return files.WriteFile(ctx, planted, []byte("mine"), 0o644, someone) },
		"a link":                       func() error { return files.Symlink(ctx, "media", planted) },
	} {
		if err := plant(); err != nil {
			t.Fatal(err)
		}
		was := te.looks(t, planted)
		if err := files.RemoveAll(ctx, media); err != nil {
			t.Fatal(err)
		}
		r := te.restore(t, store.ServerScope(), RestoreSpec{Point: p.ID, Paths: []string{media}}, nil)
		if r.Status.State != StateDone || te.read(t, media+"/film.mkv") != "a film" {
			t.Errorf("with %s there, the restore = %+v", what, r.Status)
		}
		same(t, "after a restore with "+what+" there", te.looks(t, planted), was)
		if left := te.names(t, StagingDir); len(left) > 0 {
			t.Errorf("with %s there, the restore left %v in the staging", what, left)
		}
		if err := files.RemoveAll(ctx, planted); err != nil {
			t.Fatal(err)
		}
	}
}

// A restore that doesn't fit is refused before it writes anything, wherever
// what it brings back would take the room, and says how much there is. A
// smaller one goes ahead, also where little is free.
func TestRestoresThatDontFit(t *testing.T) {
	const small, media = "/mnt/racksail/small", "/mnt/racksail/small/media"
	for _, tt := range []struct {
		what, fstype string
		size         int64
		// staging is how large the disk is that the staging is on, when it
		// has one of its own.
		staging int64
		says    string
	}{
		{"on the disk it goes to", "xfs", 256 << 10, 0, "What the restore brings back takes 250 KiB, and the disk " + media + " is on has room for 125.4 KiB while it keeps 125.4 KiB free."},
		{"on a disk that can't keep all of it", "exfat", 256 << 10, 0, "and the disk " + media + " is on has room for 125.4 KiB"},
		{"in the staging", "exfat", 1 << 40, 256 << 10, "and the disk " + media + " is on has room for 125.4 KiB"},
	} {
		t.Run(tt.what, func(t *testing.T) {
			te := newEnv(t)
			te.addDisk(t, "sdx", tt.fstype, small, tt.size)
			te.write(t, media, map[string]string{"long.mkv": strings.Repeat("long", 150<<8), "short.mkv": strings.Repeat("short", 20<<10)})
			p := te.backedUp(t, media)
			if tt.staging > 0 {
				te.addDisk(t, "sdy", "ext4", StagingDir, tt.staging)
			}
			if err := te.Machine.Backend().Files.RemoveAll(ctx, media); err != nil {
				t.Fatal(err)
			}
			te.Machine.ResetCalls()
			r := te.restore(t, store.ServerScope(), RestoreSpec{Point: p.ID, Paths: []string{media}}, nil)
			if r.Status.State != StateFailed || !strings.Contains(r.Status.Error, tt.says) {
				t.Errorf("the restore = %+v", r.Status)
			}
			for _, c := range te.Machine.Calls() {
				if strings.HasSuffix(c.Target, ".mkv") {
					t.Errorf("%s %s before the restore was refused: %s", c.Area, c.Op, c.Target)
				}
			}
			te.leftNothing(t, small)
			r = te.restore(t, store.ServerScope(), RestoreSpec{Point: p.ID, Paths: []string{media + "/short.mkv"}}, nil)
			if r.Status.State != StateDone || te.exists(media+"/long.mkv") || !te.exists(media+"/short.mkv") {
				t.Errorf("the smaller restore = %+v", r.Status)
			}
			te.leftNothing(t, small)
		})
	}
}

// The same goes for what is only read back from the staging, such as a
// database's dump, but a test of a backup takes what little it needs.
func TestRestoresToTheStagingThatDontFit(t *testing.T) {
	const media = "/srv/racksail/media"
	te := newEnv(t)
	te.write(t, media, map[string]string{"film.mkv": strings.Repeat("film", 50<<10)})
	p := te.backedUp(t, media)
	repo, err := te.m.repoOf(ctx, te.Services, p.Destination, nil)
	if err != nil {
		t.Fatal(err)
	}
	te.addDisk(t, "sdy", "ext4", StagingDir, 256<<10)
	in := RestoreInput{Repo: repo, Snapshot: p.Snapshot, Include: []string{media}, Target: StagingDir + "/restore-01", Foreground: true}
	if _, err := RestoreFiles.Call(ctx, te.Agent, in, agent.CallOptions{}); !ErrNoRoom.Is(err) || te.exists(in.Target+media) {
		t.Errorf("a restore that doesn't fit = %v", err)
	}
	in.Foreground = false
	if _, err := RestoreFiles.Call(ctx, te.Agent, in, agent.CallOptions{}); err != nil || !te.exists(in.Target+media+"/film.mkv") {
		t.Errorf("a restore nobody waits for = %v", err)
	}
}

// A restore that goes on after it was cut off has part of its data on the disk
// already, and needs room for the rest of it only. What is there isn't read to
// find out how much that is, which would take as long as the restore did.
func TestARestoreThatGoesOnNeedsRoomForTheRest(t *testing.T) {
	const disk, media = "/mnt/racksail/films", "/mnt/racksail/films/media"
	long, short := strings.Repeat("long", 100<<10), strings.Repeat("short", 8<<10)
	for name, tt := range map[string]struct {
		// at is where the disk is that the restore brings its data to, and
		// stage what it brings it into there.
		at, stage string
		restore   func(te *testEnv, repo Repo, p Point) error
	}{
		"on the data's own disk": {disk, disk + "/" + system.RestoreDir + "/restore-01", func(te *testEnv, repo Repo, p Point) error {
			_, err := RestoreData.Call(ctx, te.Agent, DataInput{Repo: repo, Snapshot: p.Snapshot, Target: StagingDir + "/restore-01", Places: []DataPlace{{From: media, To: media}}}, agent.CallOptions{})
			return err
		}},
		"in the staging": {StagingDir, StagingDir + "/restore-01", func(te *testEnv, repo Repo, p Point) error {
			_, err := RestoreFiles.Call(ctx, te.Agent, RestoreInput{Repo: repo, Snapshot: p.Snapshot, Include: []string{media}, Target: StagingDir + "/restore-01", Foreground: true}, agent.CallOptions{})
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			te := newEnv(t)
			te.write(t, media, map[string]string{"long.mkv": long, "short.mkv": short})
			p := te.backedUp(t, media)
			repo, err := te.m.repoOf(ctx, te.Services, p.Destination, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := te.Machine.Backend().Files.RemoveAll(ctx, media); err != nil {
				t.Fatal(err)
			}
			te.addDisk(t, "sdx", "xfs", tt.at, 1<<20)
			te.write(t, tt.stage+media, map[string]string{"long.mkv": long})
			// Nobody but root can look into what a restore brings back.
			if err := te.Machine.Backend().Files.Chmod(ctx, path.Dir(tt.stage), 0o700); err != nil {
				t.Fatal(err)
			}
			insteadOf(t, "restore", "offsite", func(ctx context.Context, m *sim.Machine, u sim.TransientUnit) (system.Output, error) {
				i := slices.IndexFunc(u.Command, func(arg string) bool { return strings.HasPrefix(arg, "--target=") })
				if adds := slices.Contains(u.Command, dryRun); i < 0 || adds != strings.HasSuffix(u.Command[i], "/"+system.TreeTempPrefix+"room") {
					t.Errorf("a restore, or adding one up, goes to a directory for the other: %q", u.Command)
				}
				return simRestic(ctx, m, u)
			})
			if err := tt.restore(te, repo, p); err != nil {
				t.Errorf("the restore that goes on: %v", err)
			}
			if got := te.read(t, tt.stage+media+"/short.mkv"); got != short {
				t.Errorf("it brought back %d bytes of the short film", len(got))
			}
			// Without what was there, the same restore doesn't fit.
			if err := te.Machine.Backend().Files.RemoveAll(ctx, tt.stage); err != nil {
				t.Fatal(err)
			}
			te.write(t, tt.at, map[string]string{"other.iso": long})
			if err := tt.restore(te, repo, p); !ErrNoRoom.Is(err) {
				t.Errorf("a restore that doesn't fit: %v", err)
			}
		})
	}
}

// Data that two places need is in both, whichever comes first.
func TestDataTwoPlacesNeed(t *testing.T) {
	const disk, media = "/mnt/racksail/films", "/mnt/racksail/films/media"
	for _, order := range [][]int{{0, 1}, {1, 0}} {
		te := newEnv(t)
		te.addDisk(t, "sdx", "xfs", disk, 1<<40)
		te.write(t, media, map[string]string{"film.mkv": "a film", "notes.txt": "one"})
		p := te.backedUp(t, media)
		repo, err := te.m.repoOf(ctx, te.Services, p.Destination, nil)
		if err != nil {
			t.Fatal(err)
		}
		all := []DataPlace{{From: media, To: disk + "/copy"}, {From: media + "/film.mkv", To: disk + "/film.mkv"}, {From: media + "/gone", To: disk + "/gone"}}
		places := []DataPlace{all[order[0]], all[order[1]], all[2]}
		target := StagingDir + "/restore-01"
		if _, err := RestoreData.Call(ctx, te.Agent, DataInput{Repo: repo, Snapshot: p.Snapshot, Target: target, Places: places}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
		res, err := PlaceData.Call(ctx, te.Agent, PlaceDataInput{Target: target, Places: places}, agent.CallOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Places) != 3 || !res.Places[0].Held || !res.Places[1].Held || res.Places[2].Held || res.Places[order[0]].Files != 2 || res.Places[order[1]].Files != 1 {
			t.Errorf("the places = %+v", res.Places)
		}
		for name, want := range map[string]string{"copy/film.mkv": "a film", "copy/notes.txt": "one", "film.mkv": "a film", "gone": ""} {
			if got := te.read(t, disk+"/"+name); got != want {
				t.Errorf("%s holds %q, not %q", name, got, want)
			}
		}
	}
}

// What a restore still brings back to a disk is no part of the data there:
// neither a backup nor what is put back from a snapshot has it.
func TestWhatARestoreBringsBackIsntData(t *testing.T) {
	const disk = "/srv/racksail"
	te := newEnv(t)
	te.write(t, disk, map[string]string{"media/beach.jpg": "sand", system.RestoreDir + "/restore-01/srv/racksail/media/snow.jpg": "half of it"})
	p := te.backedUp(t, disk)
	list, _, err := te.m.pointFiles(ctx, te.Services, p, disk, 100)
	if err != nil || len(list) == 0 || slices.ContainsFunc(list, func(f FileEntry) bool { return f.Name == system.RestoreDir }) {
		t.Errorf("the backup holds %+v, %v", list, err)
	}
	r := te.restore(t, store.ServerScope(), RestoreSpec{Point: p.ID, Paths: []string{disk}, Replace: true}, nil)
	if r.Status.State != StateDone || r.Status.Snapshot == "" {
		t.Fatalf("the restore that replaces what is there = %+v", r.Status)
	}
	for _, point := range []string{p.ID, r.Status.Snapshot} {
		for _, name := range []string{"media", system.RestoreDir} {
			if err := te.Machine.Backend().Files.RemoveAll(ctx, disk+"/"+name); err != nil {
				t.Fatal(err)
			}
		}
		if r := te.restore(t, store.ServerScope(), RestoreSpec{Point: point, Paths: []string{disk}}, nil); r.Status.State != StateDone {
			t.Errorf("restoring from %s = %+v", point, r.Status)
		}
		if te.read(t, disk+"/media/beach.jpg") != "sand" || te.exists(disk+"/"+system.RestoreDir) {
			t.Errorf("after restoring from %s, the disk holds %v", point, te.names(t, disk))
		}
	}
}

// A pool that has the own data of a server which runs from a USB stick is
// backed up without it. A backup from before that was so has it, and nothing
// of it comes back over what the server uses.
func TestAPoolIsWithoutTheServersOwnData(t *testing.T) {
	const pool, logins = "/mnt/racksail/tank", usb.DataFolder + "/accounts"
	te := newEnv(t)
	te.addDisk(t, "sdx", "xfs", pool, 1<<40)
	files := te.Machine.Backend().Files
	keep := func(p, content string) {
		t.Helper()
		if err := files.Mkdir(ctx, path.Dir(p), 0o700, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
		if err := files.WriteFile(ctx, p, []byte(content), 0o600, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	te.write(t, pool, map[string]string{"media/film.mkv": "a film", "media/" + logins: "a copy"})
	keep(pool+"/"+logins, "old logins")
	holds := func(p Point) []string {
		t.Helper()
		var out []string
		for _, dir := range []string{pool, pool + "/media"} {
			list, _, err := te.m.pointFiles(ctx, te.Services, p, dir, 100)
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range list {
				out = append(out, path.Base(dir)+"/"+f.Name)
			}
		}
		slices.Sort(out)
		return out
	}
	te.key(t)
	dest := te.destination(t, "offsite")
	pol := te.policy(t, PolicySpec{Name: "data", Target: Target{Paths: []string{pool}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	backUp := func() Point {
		t.Helper()
		te.advance(time.Hour)
		if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
			t.Fatalf("the backup = %+v", rec)
		}
		return slices.MaxFunc(te.points(t, PointFilter{Source: SourceBackup}), func(a, b Point) int { return a.Time.Compare(b.Time) })
	}
	all := []string{"media/" + usb.DataFolder, "media/film.mkv", "tank/" + usb.DataFolder, "tank/media"}
	before := backUp()
	if got := holds(before); !slices.Equal(got, all) {
		t.Errorf("a server with a system disk backs up %q", got)
	}
	state, err := json.Marshal(usb.State{Phase: usb.PhaseReady, Pool: &usb.Pool{Name: "tank", Type: usb.PoolSingle, UUID: "0c1d2e3f-0000-4000-8000-000000000001", FSType: "xfs"}})
	if err != nil {
		t.Fatal(err)
	}
	keep(system.StickStateFile, string(state))
	te.write(t, pool, map[string]string{"media/film.mkv": "cut short", "media/" + logins: "changed"})
	keep(pool+"/"+logins, "logins")
	r := te.restore(t, store.ServerScope(), RestoreSpec{Point: before.ID, Paths: []string{pool}, Replace: true}, nil)
	if r.Status.State != StateDone {
		t.Fatalf("the restore = %+v", r.Status)
	}
	for name, want := range map[string]string{"media/film.mkv": "a film", logins: "logins", "media/" + logins: "a copy"} {
		if got := te.read(t, pool+"/"+name); got != want {
			t.Errorf("%s holds %q, not %q", name, got, want)
		}
	}
	if after := backUp(); after.ID == before.ID {
		t.Error("the second backup is the first one")
	} else if got := holds(after); !slices.Equal(got, slices.Delete(slices.Clone(all), 2, 3)) {
		t.Errorf("a server with its data on the pool backs up %q", got)
	}
}

// changing is a server's agent that does something else once it is done with
// an operation, or before some, or doesn't know some.
type changing struct {
	agent.Client
	unknown []string
	op      string
	after   func()
	before  map[string]func(context.Context)
}

func (c *changing) Call(ctx context.Context, op string, input json.RawMessage, opts agent.CallOptions) (json.RawMessage, error) {
	if slices.Contains(c.unknown, op) {
		return nil, agent.ErrUnknownOperation.New("op", op)
	}
	if first := c.before[op]; first != nil && !opts.Check {
		first(ctx)
	}
	out, err := c.Client.Call(ctx, op, input, opts)
	if op == c.op && c.after != nil {
		c.after()
	}
	return out, err
}

// blogOn makes a site on a server of its own whose agent is client, backs it
// up and returns its folder, and what restores it, or the paths given.
func (te *testEnv) blogOn(t *testing.T, client *changing) (string, func(RestoreSpec) RestoreStatus) {
	t.Helper()
	te.TurnOn(t, "cluster")
	m := newMachine()
	addr := te.nextAddress()
	te.lan.Join(addr.String(), m)
	client.Client = agent.NewLocal(m.Backend(), quiet)
	te.answers(client, m)
	srv := te.join("web2", addr, client)
	te.key(t)
	offsite := te.remote(t, "offsite")
	scope, slug := te.accountOn(t, srv, client)
	blog := te.siteOn(t, scope, srv, client, "blog", map[string]string{"index.php": "v1"})
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{offsite.ID}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	p := te.points(t, PointFilter{Source: SourceBackup})[0]
	return siteDir(slug, "blog"), func(spec RestoreSpec) RestoreStatus {
		t.Helper()
		if spec.Point == "" {
			spec.Point = p.ID
		}
		if len(spec.Paths) == 0 {
			spec.Resources = []RestoreResource{{ID: blog}}
		}
		return te.restore(t, scope, spec, nil).Status
	}
}

// Bringing data back can take hours, and what changes until it replaces what
// is there can be put back too.
func TestWhatChangesWhileDataComesBackIsKept(t *testing.T) {
	te := newEnv(t)
	client := &changing{op: RestoreData.Name()}
	dir, restore := te.blogOn(t, client)
	writeOn(t, client, dir, map[string]string{"index.php": "v2"})
	client.after = func() { writeOn(t, client, dir, map[string]string{"index.php": "v3"}) }
	st := restore(RestoreSpec{Replace: true})
	if st.State != StateDone || st.Snapshot == "" || readOn(t, client, dir+"/index.php") != "v1" {
		t.Fatalf("the restore = %+v, and the site is %q", st, readOn(t, client, dir+"/index.php"))
	}
	client.after = nil
	if st := restore(RestoreSpec{Point: st.Snapshot, Paths: []string{dir}, Replace: true}); st.State != StateDone {
		t.Fatalf("putting it back = %+v", st)
	}
	if got := readOn(t, client, dir+"/index.php"); got != "v3" {
		t.Errorf("the site was put back as %q, not as it was right before the restore replaced it", got)
	}
}

// A server that isn't upgraded yet restores as its release does.
func TestRestoresOnAnEarlierRelease(t *testing.T) {
	te := newEnv(t)
	client := &changing{unknown: []string{RestoreData.Name(), PlaceData.Name()}}
	dir, restore := te.blogOn(t, client)
	writeOn(t, client, dir, map[string]string{"index.php": "v2"})
	st := restore(RestoreSpec{Replace: true})
	if st.State != StateDone || st.Files != 1 || readOn(t, client, dir+"/index.php") != "v1" {
		t.Errorf("the restore = %+v, and the site is %q", st, readOn(t, client, dir+"/index.php"))
	}
	list, err := agent.ListDir.Call(ctx, client, agent.PathInput{Path: StagingDir}, agent.CallOptions{})
	if err != nil || len(list.Entries) > 0 {
		t.Errorf("the restore left %+v in the staging, %v", list.Entries, err)
	}
}

// Data is brought back beside its place where that is on another disk than
// the staging, and moving it there takes no copy that loses anything.
func TestWhereDataIsBroughtBackTo(t *testing.T) {
	const state = system.StateDir
	installed := []system.Mount{
		{Source: "/dev/sda2", Target: "/", FSType: "btrfs"},
		{Source: "/dev/sda2", Target: state, FSType: "btrfs"},
		{Source: "/dev/sda2", Target: "/srv/racksail", FSType: "btrfs"},
		{Source: "/dev/sdb", Target: "/mnt/racksail/photos", FSType: "btrfs"},
		{Source: "tank", Target: "/mnt/racksail/tank", FSType: "zfs"},
		{Source: "tank/media", Target: "/mnt/racksail/tank/media", FSType: "zfs"},
		{Source: "array", Target: "/mnt/racksail/array", FSType: "fuse.mergerfs"},
		{Source: "/dev/sdc1", Target: "/mnt/racksail/usb1", FSType: "exfat"},
		{Source: "nas:/films", Target: "/mnt/racksail/nas", FSType: "nfs4"},
		{Source: "/dev/sdd", Target: "/mnt/racksail/new", FSType: "xfs"},
		{Source: "tmpfs", Target: "/mnt/racksail/new", FSType: "tmpfs"},
		{Source: "/dev/sde", Target: "/mnt/racksail/a:b", FSType: "xfs"},
	}
	debian := []system.Mount{
		{Source: "/dev/sda1", Target: "/", FSType: "ext4"},
		{Source: "/dev/sda3", Target: "/var", FSType: "ext4"},
	}
	own := []system.Mount{
		{Source: "/dev/sda1", Target: "/", FSType: "ext4"},
		{Source: "/dev/sdb1", Target: "/srv", FSType: "xfs"},
		{Source: "/dev/sdc1", Target: "/srv/racksail/media", FSType: "xfs"},
	}
	stick := []system.Mount{
		{Source: "overlay", Target: "/", FSType: "overlay"},
		{Source: "/dev/nvme0n1p1", Target: "/mnt/racksail/cache", FSType: "btrfs"},
		{Source: "/dev/nvme0n1p1", Target: state, FSType: "btrfs"},
		{Source: "/dev/nvme0n1p1", Target: "/srv/racksail", FSType: "btrfs"},
		{Source: "array", Target: "/mnt/racksail/array", FSType: "fuse.mergerfs"},
	}
	for _, tt := range []struct {
		mounts   []system.Mount
		to, want string
	}{
		{installed, "/srv/racksail/media", ""},
		{installed, "/mnt/racksail/photos", "/mnt/racksail/photos"},
		{installed, "/mnt/racksail/photos/2019/beach.jpg", "/mnt/racksail/photos"},
		{installed, "/mnt/racksail/photos2", ""},
		{installed, "/mnt/racksail/tank/files", "/mnt/racksail/tank"},
		{installed, "/mnt/racksail/tank/media/films", "/mnt/racksail/tank/media"},
		{installed, "/mnt/racksail/array/media", "/mnt/racksail/array"},
		{installed, "/mnt/racksail/usb1/media", ""},
		{installed, "/mnt/racksail/nas/media", ""},
		{installed, "/mnt/racksail/new/media", ""},
		{installed, "/mnt/racksail/a:b/media", ""},
		{debian, "/srv/racksail/media", "/srv/racksail"},
		{debian, "/mnt/racksail/media", ""},
		{own, "/srv/racksail/accounts/acme", "/srv/racksail"},
		{own, "/srv/racksail/media/films", "/srv/racksail/media"},
		{stick, "/srv/racksail/accounts/acme", ""},
		{stick, "/mnt/racksail/cache/media", ""},
		{stick, "/mnt/racksail/array/media", "/mnt/racksail/array"},
	} {
		want := tt.want
		if want != "" {
			want += "/" + system.RestoreDir
		}
		if got := besideOf(tt.mounts, tt.to); got != want {
			t.Errorf("data for %s is brought back to %q, not %q", tt.to, got, want)
		}
		// Whatever is brought back is found again without knowing where it
		// went.
		if want != "" && !slices.Contains(besides(tt.mounts), want) {
			t.Errorf("%s isn't looked at for what a restore left: %v", want, besides(tt.mounts))
		}
	}
}
