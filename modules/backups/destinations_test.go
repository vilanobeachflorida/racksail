package backups

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// A local destination on a storage pool gets a volume of its own there,
// with its quota, in the destination's change. Its repository is made
// once the volume is there; changing the quota changes the volume, and
// deleting the destination leaves the volume and its backups on the pool,
// kept.
func TestDestinationOnAPool(t *testing.T) {
	pools := capabilitiestest.NewStorage()
	te := newEnvWith(t, pools)
	te.key(t)
	list, err := pools.Pools(ctx, te.Store)
	if err != nil || len(list) != 1 {
		t.Fatalf("pools = %+v, %v", list, err)
	}
	pool := list[0]
	te.btrfsPool(t, "sdx", pool.Mount, nil)
	id := store.NewID(Destination.Info().Prefix)
	spec := DestinationSpec{Name: "tank", Type: TypeLocal, Local: &LocalTarget{Pool: pool.ID, Quota: 100 << 30}}
	te.MustApply(t, changeset.Request{Title: "Add tank", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Destination.Name(), ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
	}}})
	reqs := pools.Requests()
	if len(reqs) == 0 {
		t.Fatal("no volume was asked for")
	}
	req := reqs[0]
	if req.Owner.ID != id || req.Owner.Kind != Destination.Name() || req.Purpose != capabilities.VolumeBackup || req.Name != volumeName ||
		req.Pool != pool.ID || req.QuotaBytes != 100<<30 {
		t.Errorf("the volume asked for = %+v", req)
	}
	vols, err := pools.Volumes(ctx, te.Store, id)
	if err != nil || len(vols) != 1 || !strings.HasPrefix(vols[0].Path, pool.Mount+"/") {
		t.Fatalf("the destination's volumes = %+v, %v", vols, err)
	}
	dir := vols[0].Path
	d, err := Destination.Get(ctx, te.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if d.Status.Phase != store.PhasePending || !slices.ContainsFunc(d.Status.Conditions, func(c store.Condition) bool { return c.Reason == conditionWaitingVolume }) {
		t.Errorf("before its volume is there the destination = %+v", d.Status)
	}
	if te.exists(dir + "/config") {
		t.Error("the repository was made before its volume")
	}

	// The storage module makes the volume, and the destination its
	// repository in it.
	if _, err := agent.EnsureVolume.Call(ctx, te.Agent, agent.VolumeInput{Path: dir, Subvolume: true, Mode: 0o700}, agent.CallOptions{}); err != nil {
		if _, err := agent.EnsureDir.Call(ctx, te.Agent, agent.EnsureDirInput{Path: dir, Mode: 0o700, Parents: true}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	te.m.refresh(id, "its volume is there")
	st := statusOf(t, te, Destination, id, "the repository on the pool", func(st DestinationStatus) bool {
		return st.Phase == store.PhaseReady && st.Repository != ""
	})
	if st.Location != dir || !te.exists(dir+"/config") || !te.exists(dir+"/"+repoMarker) {
		t.Errorf("the repository = %+v in %s", st, dir)
	}

	scope, _ := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{id}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Errorf("a backup to the pool = %+v", rec)
	}

	spec.Local.Quota = 200 << 30
	te.MustApply(t, changeset.Request{Title: "Grow tank", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Destination.Name(), ID: id, Spec: modulestest.JSON(t, spec),
	}}})
	if vols, _ := pools.Volumes(ctx, te.Store, id); len(vols) != 1 || vols[0].QuotaBytes != 200<<30 || vols[0].Path != dir {
		t.Errorf("after the quota changed the volume = %+v", vols)
	}

	te.MustApply(t, changeset.Request{Title: "Stop using tank", Changes: []changeset.Change{
		{Op: changeset.OpUpdate, Kind: Policy.Name(), ID: pol.ID, Spec: modulestest.JSON(t, PolicySpec{
			Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{te.destination(t, "spare").ID},
		})},
		{Op: changeset.OpDelete, Kind: Destination.Name(), ID: id},
	}})
	if kept := pools.Kept(); len(kept) != 1 || kept[0].Path != dir {
		t.Errorf("the volumes kept = %+v", kept)
	}
	if !te.exists(dir + "/config") {
		t.Error("deleting the destination deleted its backups")
	}
}

// Without the storage module, a destination on a pool is refused, saying
// why, and the others go on.
func TestDestinationOnAPoolNeedsStorage(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	_, err := te.Submit(t, changeset.Request{Title: "Add tank", DryRun: true, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Destination.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, DestinationSpec{Name: "tank", Type: TypeLocal, Local: &LocalTarget{Pool: store.NewID("pool")}}),
	}}})
	if !ErrStorageNeeded.Is(err) {
		t.Errorf("a destination on a pool without storage: %v", err)
	}
	te.destination(t, "plain")
}

// Backups never take backups: a policy that takes the folder a local
// repository is in, or the accounts' area with the backups' own folder in
// it, backs up everything there but the repositories, those of
// destinations deleted since too, and a policy can't take a folder inside
// one.
func TestBackupsLeaveRepositoriesOut(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	disk := "/mnt/racksail/usb1"
	te.write(t, disk+"/media", map[string]string{"film.mkv": "a film"})
	usb := te.destinationAt(t, "usb", disk+"/backups")
	old := te.destinationAt(t, "old", disk+"/old-backups")
	plain := te.destination(t, "offsite")
	pol := te.policy(t, PolicySpec{Name: "media", Target: Target{Paths: []string{disk}}, Frequency: FrequencyDaily, Destinations: []store.ID{usb.ID, plain.ID}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	te.MustApply(t, changeset.Request{Title: "Delete old", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Destination.Name(), ID: old.ID}}})
	te.advance(25 * time.Hour)
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the second backup = %+v", rec)
	}
	points := te.points(t, PointFilter{Destination: plain.ID})
	if len(points) == 0 {
		t.Fatal("no backup went to the second destination")
	}
	for _, dir := range []string{disk, disk + "/backups", disk + "/old-backups"} {
		files, _, err := te.m.pointFiles(ctx, te.Services, points[0], dir, 100)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, f := range files {
			names = append(names, f.Name)
		}
		switch dir {
		case disk:
			if !slices.Contains(names, "media") {
				t.Errorf("%s in the backup = %v", dir, names)
			}
		default:
			// A repository's folder keeps only its marker.
			if !slices.Equal(names, []string{repoMarker}) && len(names) != 0 {
				t.Errorf("the backup took the repository in %s: %v", dir, names)
			}
		}
	}
	_, err := te.Submit(t, changeset.Request{Title: "Inside", DryRun: true, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Policy.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, PolicySpec{Name: "inside", Target: Target{Paths: []string{disk + "/backups/data"}}, Frequency: FrequencyDaily, Destinations: []store.ID{plain.ID}}),
	}}})
	if f := i18n.From(err); f == nil || !slices.ContainsFunc(f.Fields, func(fe i18n.FieldError) bool {
		return fe.Path == "spec.target.paths" && fe.Code == ErrTargetPath.Code
	}) {
		t.Errorf("a policy that takes a folder inside a repository: %v", err)
	}

	// The accounts' area holds the destinations without a pool of their
	// own.
	area := te.policy(t, PolicySpec{Name: "everything", Target: Target{Paths: []string{"/srv/racksail"}}, Frequency: FrequencyDaily, Destinations: []store.ID{usb.ID}})
	if rec := te.run(t, area); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup of the accounts' area = %+v", rec)
	}
	backups := te.points(t, PointFilter{Destination: usb.ID, Origin: area.ID})
	if len(backups) == 0 {
		t.Fatal("no backup of the accounts' area")
	}
	files, _, err := te.m.pointFiles(ctx, te.Services, backups[0], LocalRepositories, 100)
	if err == nil && len(files) > 0 {
		t.Errorf("the backup of the accounts' area took the repositories: %+v", files)
	}
}

// destinationAt makes a local destination in a directory of a data disk.
func (te *testEnv) destinationAt(t *testing.T, name, dir string) *store.Object[DestinationSpec, DestinationStatus] {
	t.Helper()
	id := store.NewID(Destination.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Add " + name, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Destination.Name(), ID: id, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, DestinationSpec{Name: name, Type: TypeLocal, Local: &LocalTarget{Path: dir}}),
	}}})
	d, err := Destination.Get(ctx, te.Store, id)
	if err != nil || d.Status.Phase != store.PhaseReady || d.Status.Repository == "" {
		t.Fatalf("destination %s = %+v, %v", name, d, err)
	}
	return d
}

// away has a destination answer nothing until back is called, as a server
// that is switched off does, and counts what is asked of it.
func away(t *testing.T, name string) (asked func(action string) int, back func()) {
	t.Helper()
	var mu sync.Mutex
	tries, off := map[string]int{}, true
	for _, action := range []string{"open", "backup", "forget"} {
		insteadOf(t, action, name, func(ctx context.Context, m *sim.Machine, u sim.TransientUnit) (system.Output, error) {
			mu.Lock()
			defer mu.Unlock()
			if tries[action]++; off {
				return simExitCode(1, "Fatal: unable to open repository: connection refused")
			}
			return simRestic(ctx, m, u)
		})
	}
	asked = func(action string) int {
		mu.Lock()
		defer mu.Unlock()
		return tries[action]
	}
	return asked, func() {
		mu.Lock()
		defer mu.Unlock()
		off = false
	}
}

// A destination that was away when it was last looked at is asked again by
// the next backup, which goes there once it is back. While it is away nothing
// is dumped or paused for it, and the backup says why it failed.
func TestBackupsGoToADestinationThatIsBack(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, _ := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	te.database(t, scope, "blog")
	dest := te.remote(t, "offsite")
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{Accounts: []store.ID{scope.ID}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})

	asked, back := away(t, "offsite")
	if err := te.Runner.Reconcile(ctx, dest.ID, nil); err == nil {
		t.Fatal("the destination opens while it is away")
	}
	statusOf(t, te, Destination, dest.ID, "the destination's failure in its status", func(st DestinationStatus) bool { return st.Phase == store.PhaseFailed })
	te.Machine.ResetCalls()
	rec := te.run(t, pol)
	if rec.Outcome != OutcomeFailed || !strings.Contains(rec.Message, "connection refused") {
		t.Errorf("the backup to a destination that is away = %s: %s", rec.Outcome, rec.Message)
	}
	if te.did("files.write", func(p string) bool { return strings.HasSuffix(p, "/dump.sql") }) >= 0 || asked("backup") != 0 {
		t.Error("the backup dumped a database, or went on, with nowhere to go")
	}

	back()
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Errorf("the backup to a destination that is back = %s: %s", rec.Outcome, rec.Message)
	}
	statusOf(t, te, Destination, dest.ID, "the destination being ready again in its status", func(st DestinationStatus) bool { return st.Phase == store.PhaseReady })
}

// Backups to a destination that has no repository yet say so.
func TestBackupsToADestinationNotSetUpYet(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	away(t, "offsite")
	id := store.NewID(Destination.Info().Prefix)
	if cs, err := te.Submit(t, changeset.Request{Title: "Add offsite", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Destination.Name(), ID: id, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, DestinationSpec{Name: "offsite", Type: TypeREST, REST: &RESTTarget{URL: "https://backup.example.com:8000/offsite"}}),
	}}}); err == nil && cs.State != changeset.StateFailed {
		t.Fatalf("setting the destination up while it is away = %s", cs.State)
	}
	scope, _ := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{Accounts: []store.ID{scope.ID}}, Frequency: FrequencyDaily, Destinations: []store.ID{id}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeFailed || !strings.Contains(rec.Message, "has no repository yet") || !strings.Contains(rec.Message, "connection refused") {
		t.Errorf("the backup = %s: %s", rec.Outcome, rec.Message)
	}
}

// A destination that stops answering while a backup goes on is left alone for
// the rest of it, rather than tried with each thing the backup takes, and the
// others get all of it.
func TestBackupsGiveUpOnADestinationThatIsGone(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	var accounts []store.ID
	for range 4 {
		scope, _ := te.account(t)
		te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
		accounts = append(accounts, scope.ID)
	}
	offsite, disk := te.remote(t, "offsite"), te.destination(t, "disk")
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{Accounts: accounts}, Frequency: FrequencyDaily, Destinations: []store.ID{offsite.ID, disk.ID}})
	tries, gone := 0, func(ctx context.Context, m *sim.Machine, u sim.TransientUnit) (system.Output, error) {
		return simExitCode(1, "Fatal: unable to open repository: connection refused")
	}
	insteadOf(t, "backup", "offsite", func(ctx context.Context, m *sim.Machine, u sim.TransientUnit) (system.Output, error) {
		if tries++; tries == 1 {
			return simRestic(ctx, m, u)
		}
		insteadOf(t, "open", "offsite", gone)
		return gone(ctx, m, u)
	})
	rec := te.run(t, pol)
	if rec.Outcome != OutcomePartial || len(rec.Destinations) != 2 {
		t.Fatalf("the backup = %+v", rec)
	}
	if d := rec.Destinations[0]; d.Outcome != OutcomePartial || d.Snapshots != 1 || len(d.Problems) < 3 || !strings.Contains(d.Problems[0], "connection refused") {
		t.Errorf("at offsite = %+v", d)
	}
	if d := rec.Destinations[1]; d.Outcome != OutcomeSucceeded || d.Snapshots != 4 {
		t.Errorf("at disk = %+v", d)
	}
	if tries != 2 {
		t.Errorf("offsite was tried %d times", tries)
	}
}

// The first backup after an update that brings a new restic installs it.
func TestBackupsInstallANewRestic(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, _ := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	dest := te.destination(t, "disk")
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{Accounts: []store.ID{scope.ID}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	if err := te.Machine.Backend().Files.RemoveAll(ctx, resticDir()); err != nil {
		t.Fatal(err)
	}
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Errorf("the backup = %s: %s", rec.Outcome, rec.Message)
	}
}
