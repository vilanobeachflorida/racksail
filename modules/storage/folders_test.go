package storage

import (
	"context"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The folders at the top of disks taken in from an old server are listed
// without anything written to them: by name, with Racksail's own, hidden
// folders, files and links left out, and with the volume that is each
// folder or lies inside it and what that volume keeps the data of.
func TestPoolFolders(t *testing.T) {
	m := New()
	e := modulestest.New(t, modulestest.Options{}, m)
	e.TurnOn(t, "storage")
	unraidDisks(t, e)
	ctx := auth.WithActor(context.Background(), e.Admin)
	// The simulator keeps files by their path, so the old server's are put
	// where the pool's merged view of its disks shows them.
	putFiles(t, e, map[string]string{
		"/mnt/racksail/array/Movies/film.mkv":       "frames",
		"/mnt/racksail/array/tv/show.mkv":           "frames",
		"/mnt/racksail/array/Photos/2019/cat.jpg":   "cat",
		"/mnt/racksail/array/.Trash-99/old.txt":     "old",
		"/mnt/racksail/array/shares/notes.txt":      "where volumes go",
		"/mnt/racksail/array/apps/notes.txt":        "where volumes go",
		"/mnt/racksail/array/.racksail/racksail.db": "a stick server's data",
		"/mnt/racksail/array/snapraid.content":      "SnapRAID's content file",
		"/mnt/racksail/array/notes.txt":             "a file",
	})
	if err := e.Machine.Backend().Files.Symlink(ctx, "/etc", "/mnt/racksail/array/etc"); err != nil {
		t.Fatal(err)
	}
	plan, err := adopt(t, e, unraidPool(), nil)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Take the array in", Changes: plan.Changes})
	pool := plan.Pool.ID
	resync(t, e, pool)
	if p := getPool(t, e, pool); !p.Spec.ReadOnly || !p.Status.Mounted {
		t.Fatalf("the pool taken in: %+v %+v", p.Spec, p.Status)
	}
	names := func(list PoolFolders) []string {
		var out []string
		for _, f := range list.Folders {
			out = append(out, f.Name)
		}
		return out
	}
	got, err := m.poolFolders(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"Movies", "Photos", "tv"}; !slices.Equal(names(got), want) || got.Mount != "/mnt/racksail/array" || !got.Mounted {
		t.Fatalf("the folders = %+v, want %v", got, want)
	}
	if f := got.Folders[0]; f.Path != "/mnt/racksail/array/Movies" || f.Volume != "" || f.Owner != "" {
		t.Errorf("a folder in no volume: %+v", f)
	}
	for _, serial := range []string{"U0001", "U0002", "U0003"} {
		if n := e.Machine.MountWrites("/dev/disk/by-id/ata-SIM_HDD_" + serial + "-part1"); n != 0 {
			t.Errorf("listing the folders wrote to the disk %s %d times", serial, n)
		}
	}

	// A folder made a volume where it is shows what keeps its data there,
	// and so does one that holds such a volume. The account stands for
	// what keeps its data in a volume, as a share would.
	alloc, err := capabilities.Storage.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	scope := e.Account(t)
	owner := capabilities.Owner{ID: scope.ID, Kind: "core.account", Scope: scope}
	var made []store.ID
	for name, dir := range map[string]string{"movies": "/mnt/racksail/array/Movies", "photos": "/mnt/racksail/array/Photos/2019"} {
		vp, err := alloc.Allocate(ctx, e.Store, capabilities.VolumeRequest{Owner: owner, Name: name, Purpose: capabilities.VolumeShare,
			Pool: pool, Existing: dir, KeepOwner: true})
		if err != nil {
			t.Fatal(err)
		}
		e.MustApply(t, changeset.Request{Title: "Volume " + name, Changes: vp.Changes})
		made = append(made, vp.Volume.ID)
	}
	if got, err = m.poolFolders(ctx, pool); err != nil {
		t.Fatal(err)
	}
	byName := map[string]PoolFolder{}
	for _, f := range got.Folders {
		byName[f.Name] = f
	}
	if f := byName["Movies"]; !slices.Contains(made, f.Volume) || f.Inside || f.Owner != scope.ID || f.OwnerKind != "core.account" || f.OwnerName != "Test account" {
		t.Errorf("the folder made a volume: %+v", f)
	}
	if f := byName["Photos"]; !slices.Contains(made, f.Volume) || f.Volume == byName["Movies"].Volume || !f.Inside || f.OwnerName != "Test account" {
		t.Errorf("the folder that holds a volume: %+v", f)
	}
	if f := byName["tv"]; f.Volume != "" {
		t.Errorf("the folder in no volume: %+v", f)
	}
	for _, serial := range []string{"U0001", "U0002", "U0003"} {
		if n := e.Machine.MountWrites("/dev/disk/by-id/ata-SIM_HDD_" + serial + "-part1"); n != 0 {
			t.Errorf("the volumes made of folders wrote to the disk %s %d times", serial, n)
		}
	}

	// While the pool isn't mounted, what is below its mount point is the
	// system disk's, and nothing is listed.
	p := getPool(t, e, pool)
	st := p.Status
	st.Mounted = false
	if err := store.SetStatus(ctx, e.Store, pool, st); err != nil {
		t.Fatal(err)
	}
	if got, err = m.poolFolders(ctx, pool); err != nil || got.Mounted || len(got.Folders) != 0 {
		t.Errorf("the folders of a pool that isn't mounted = %+v, %v", got, err)
	}
}

// A folder someone chose to share where it is is one of its pool's, not
// one where Racksail keeps its own data, and in no other volume, nor
// around one.
func TestCheckExisting(t *testing.T) {
	e := newEnv(t, modulestest.Options{})
	ctx := context.Background()
	create := createPool(t, PoolSpec{Name: "tank", Type: TypeBtrfs, Default: true, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	e.MustApply(t, changeset.Request{Title: "Pool", Changes: []changeset.Change{create}})
	pool := create.ID
	resync(t, e, pool)
	putFiles(t, e, map[string]string{
		"/mnt/racksail/tank/Media/Films/film.mkv": "frames",
		"/mnt/racksail/tank/Loose/file.txt":       "text",
		"/mnt/racksail/tank/Music/song.flac":      "sound",
	})
	alloc, err := capabilities.Storage.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	check, ok := alloc.(capabilities.ExistingChecker)
	if !ok {
		t.Fatal("the storage module doesn't check folders taken in place")
	}
	scope := e.Account(t)
	owner := capabilities.Owner{ID: scope.ID, Kind: "core.account", Scope: scope}
	films, err := alloc.Allocate(ctx, e.Store, capabilities.VolumeRequest{Owner: owner, Name: "films", Purpose: capabilities.VolumeShare,
		Pool: pool, Existing: "/mnt/racksail/tank/Media/Films", KeepOwner: true})
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Films", Changes: films.Changes})
	// A volume no one owns, as a kept one is.
	e.MustApply(t, changeset.Request{Title: "Loose", Changes: []changeset.Change{
		createVolume(t, VolumeSpec{Pool: pool, Name: "loose", Purpose: capabilities.VolumeShare, Existing: "/mnt/racksail/tank/Loose", KeepOwner: true}),
	}})
	other := store.NewID("share")
	for _, c := range []struct {
		dir   string
		owner store.ID
		want  *i18n.Def
	}{
		{"/mnt/racksail/tank/Music", other, nil},
		{"/mnt/racksail/tank/Media/Films", scope.ID, nil},
		{"/mnt/racksail/tank", other, ErrFolderNotOnPool},
		{"/mnt/racksail/tank/", other, ErrFolderNotOnPool},
		{"/mnt/racksail/vault/Music", other, ErrFolderNotOnPool},
		{"/mnt/racksail/tank/Media/../Music", other, ErrFolderNotOnPool},
		{"/mnt/racksail/tank/shares", other, ErrFolderOwn},
		{"/mnt/racksail/tank/apps/thing", other, ErrFolderOwn},
		{"/mnt/racksail/tank/.snapshots", other, ErrFolderOwn},
		{"/mnt/racksail/tank/.racksail", other, ErrFolderOwn},
		{"/mnt/racksail/tank/Media/Films", other, ErrFolderUsed},
		{"/mnt/racksail/tank/Media", other, ErrFolderUsed},
		{"/mnt/racksail/tank/Media/Films/2020", other, ErrFolderUsed},
		{"/mnt/racksail/tank/Loose", other, ErrFolderVolume},
	} {
		err := check.CheckExisting(ctx, e.Store, pool, c.dir, c.owner)
		switch {
		case c.want == nil && err != nil:
			t.Errorf("%s for %s: %v", c.dir, c.owner, err)
		case c.want != nil && !c.want.Is(err):
			t.Errorf("%s for %s = %v, want %s", c.dir, c.owner, err, c.want.Code)
		}
	}
	if err := check.CheckExisting(ctx, e.Store, pool, "/mnt/racksail/tank/Media", other); err == nil || !ErrFolderUsed.Is(err) ||
		i18n.From(err).Params["owner"] != "Test account" || i18n.From(err).Params["kind"] != "account" {
		t.Errorf("the folder around a volume names %v", err)
	}
	if err := check.CheckExisting(ctx, e.Store, store.NewID("pool"), "/mnt/racksail/tank/Music", other); !ErrPoolMissing.Is(err) {
		t.Errorf("a pool there isn't: %v", err)
	}
	p := getPool(t, e, pool)
	st := p.Status
	st.Mounted = false
	if err := store.SetStatus(ctx, e.Store, pool, st); err != nil {
		t.Fatal(err)
	}
	if err := check.CheckExisting(ctx, e.Store, pool, "/mnt/racksail/tank/Music", other); !ErrFolderUnmounted.Is(err) {
		t.Errorf("a folder of a pool that isn't mounted: %v", err)
	}
}
