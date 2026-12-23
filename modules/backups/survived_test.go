package backups

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A place has files in it when it is one, or when there is one in it, however
// deep. A link counts, a tree of empty directories doesn't, nor does what
// isn't there.
func TestWhichPlacesHaveFiles(t *testing.T) {
	te := newEnv(t)
	const root = "/srv/racksail/places"
	te.write(t, root+"/file", map[string]string{"deep/down/here.txt": "a file"})
	te.write(t, root+"/gone", map[string]string{"deep/down/here.txt": "a file"})
	if err := te.Machine.Backend().Files.Remove(ctx, root+"/gone/deep/down/here.txt"); err != nil {
		t.Fatal(err)
	}
	te.write(t, root+"/link", map[string]string{"there/x": ""})
	if err := te.Machine.Backend().Files.Remove(ctx, root+"/link/there/x"); err != nil {
		t.Fatal(err)
	}
	if err := te.Machine.Backend().Files.Symlink(ctx, "nowhere", root+"/link/there/x"); err != nil {
		t.Fatal(err)
	}
	asked := []string{root + "/gone", root + "/file", root + "/missing", root + "/link", root + "/file/deep/down/here.txt"}
	res, err := HoldsFiles.Call(ctx, te.Agent, HeldInput{Paths: asked}, agent.CallOptions{})
	if want := []string{asked[1], asked[3], asked[4]}; err != nil || !slices.Equal(res.Paths, want) {
		t.Errorf("those with files are %v (%v), want %v", res.Paths, err, want)
	}
	for _, in := range []HeldInput{{}, {Paths: []string{"/etc/racksail"}}, {Paths: []string{root + "/../x"}}, {Paths: slices.Repeat(asked[:1], maxHeld+1)}} {
		if in.Validate() == nil {
			t.Errorf("it looks at %.60v", in.Paths)
		}
	}
}

// After a server lost its system disk, what is on its other disks is newer
// than any backup. Its restore leaves a folder there as it is as a whole, and
// says so. One that is empty, or gone, comes back like what was on the system
// disk.
func TestARestoreKeepsWhatSurvivedOnPools(t *testing.T) {
	te := withTank(t)
	const music, films = tank + "/music", tank + "/films"
	te.write(t, music, map[string]string{"song.mp3": "a song"})
	te.write(t, films, map[string]string{"film.mkv": "a film"})
	dest := te.destination(t, "offsite")
	all := []string{photos, music, films, media}
	pol := te.policy(t, PolicySpec{Name: "files", Target: Target{Paths: all}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	te.run(t, pol)
	point := te.points(t, PointFilter{Source: SourceBackup})[0]

	files := te.Machine.Backend().Files
	lose := func() {
		t.Helper()
		for _, gone := range []string{photos + "/beach.jpg", films, media} {
			if err := files.RemoveAll(ctx, gone); err != nil {
				t.Fatal(err)
			}
		}
		te.write(t, photos, map[string]string{"lake.jpg": "water"})
		te.write(t, music, map[string]string{"song.mp3": "a better take"})
	}
	lose()
	spec := RestoreSpec{Point: point.ID, Paths: all, Replace: true, NoSnapshot: true, KeepPools: true}
	r := te.restore(t, store.ServerScope(), spec, nil)
	if r.Status.State != StateDone || r.Status.Files != 2 || len(r.Status.Lacking) > 0 || !slices.Equal(r.Status.Kept, []string{photos, music}) {
		t.Fatalf("the restore = %+v", r.Status)
	}
	if got := te.names(t, photos); !slices.Equal(got, []string{"lake.jpg"}) {
		t.Errorf("the photos are %v", got)
	}
	for file, want := range map[string]string{photos + "/lake.jpg": "water", music + "/song.mp3": "a better take", films + "/film.mkv": "a film", media + "/list.txt": "all of it"} {
		if got := te.read(t, file); got != want {
			t.Errorf("%s = %q, want %q", file, got, want)
		}
	}
	evs, _, err := te.Events.QueryEvents(ctx, events.Query{Types: []string{EventRestoreCompleted}, Subject: r.ID})
	if err != nil || len(evs) != 1 || !strings.Contains(evs[0].Message, "What is still on the server's storage pools stayed as it is: "+photos+", "+music+".") {
		t.Errorf("the events are %+v (%v)", evs, err)
	}

	// All of it survived: nothing is brought back, which is no failure.
	te.Machine.ResetCalls()
	spec.Paths = []string{photos, music}
	if r := te.restore(t, store.ServerScope(), spec, nil); r.Status.State != StateDone || r.Status.Files != 0 || !slices.Equal(r.Status.Kept, spec.Paths) {
		t.Errorf("a restore with nothing to do = %+v", r.Status)
	}
	// Whoever asks for the files of the backup gets them.
	spec.Paths, spec.KeepPools = all, false
	if r := te.restore(t, store.ServerScope(), spec, nil); r.Status.State != StateDone || len(r.Status.Kept) > 0 || te.read(t, music+"/song.mp3") != "a song" {
		t.Errorf("a restore that replaces it = %+v", r.Status)
	}
}

// A folder a restore had begun to fill on a pool didn't survive there: the
// restore fills it when it is tried again. One that did stays as it is.
func TestWhatARestoreBeganIsntWhatSurvived(t *testing.T) {
	te := withTank(t)
	const music = tank + "/music"
	te.write(t, photos, map[string]string{"lake.jpg": "water"})
	te.write(t, music, map[string]string{"song.mp3": "a song"})
	dest := te.destination(t, "offsite")
	all := []string{photos, music}
	pol := te.policy(t, PolicySpec{Name: "files", Target: Target{Paths: all}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	te.run(t, pol)
	point := te.points(t, PointFilter{Source: SourceBackup})[0]
	for _, name := range te.names(t, photos) {
		if err := te.Machine.Backend().Files.Remove(ctx, photos+"/"+name); err != nil {
			t.Fatal(err)
		}
	}
	te.write(t, music, map[string]string{"song.mp3": "a better take"})

	te.Machine.FailNext("files.chown", photos, errors.New("the disk is full"))
	r := te.restore(t, store.ServerScope(), RestoreSpec{Point: point.ID, Paths: all, Replace: true, NoSnapshot: true, KeepPools: true}, nil)
	if r.Status.State != StateFailed || !strings.HasPrefix(r.Status.Error, "Not everything is back. "+photos+" couldn't be restored: ") {
		t.Fatalf("the restore = %+v", r.Status)
	}
	if err := te.Machine.Backend().Files.Remove(ctx, photos+"/lake.jpg"); err != nil {
		t.Fatal(err)
	}
	st := te.retried(t, r.ID)
	if st.State != StateDone || !slices.Equal(st.Kept, []string{music}) || !slices.Equal(te.names(t, photos), []string{"beach.jpg", "lake.jpg"}) {
		t.Errorf("the restore that was tried again = %+v, and the photos are %v", st, te.names(t, photos))
	}
	if got := te.read(t, music+"/song.mp3"); got != "a better take" {
		t.Errorf("the song that survived is %q", got)
	}
}
