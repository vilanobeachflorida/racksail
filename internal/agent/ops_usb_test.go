package agent

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

const testHash = "$y$j9T$abcdefghijklmnopqrstuv$0123456789012345678901234567890123456789012"

// newStick is a new server that runs from a USB stick.
func newStick(t *testing.T) (*sim.Machine, *Local) {
	t.Helper()
	m := sim.New(sim.Options{Hostname: "stick", Stick: true})
	return m, NewLocal(m.Backend(), nil)
}

func must[In Input, Out any](t *testing.T, op *Op[In, Out], c Client, in In) Out {
	t.Helper()
	out, err := op.Call(t.Context(), c, in, CallOptions{})
	if err != nil {
		t.Fatalf("%s: %v", op.Name(), err)
	}
	return out
}

// makePool makes a Btrfs pool of two disks, as the storage module does.
func makePool(t *testing.T, c *Local) PoolMountInput {
	t.Helper()
	must(t, EnsureFilesystem, c, FilesystemInput{Devices: []string{diskA, diskB}, Type: "btrfs", Label: "rs0123456789",
		Profiles: system.BtrfsProfiles{Data: "raid1", Metadata: "raid1"}})
	in := PoolMountInput{Name: "tank", Description: "Racksail pool tank", Source: diskA, FSType: "btrfs", Options: []string{"noatime", "compress=zstd:1"}}
	must(t, EnsurePoolMount, c, in)
	return in
}

// restartsWhenIdle checks that something that restarts the server is refused
// while packages change, which a restart would leave half done, and when that
// begins right after it was looked at. Refused, it changes nothing: the next
// start would go by what it left.
func restartsWhenIdle(t *testing.T, m *sim.Machine, do func(check bool) error) {
	t.Helper()
	refused := func(when string, check bool) {
		t.Helper()
		m.ResetCalls()
		if err := do(check); !ErrPackagesChanging.Is(err) {
			t.Errorf("%s (check %v): %v", when, check, err)
		}
		// du only reads.
		changed := slices.DeleteFunc(m.Calls(), func(c sim.Call) bool { return c.Target == "/usr/bin/du" })
		if len(changed) != 0 {
			t.Errorf("%s (check %v) it changed %v", when, check, changed)
		}
	}
	m.SetPackagesChanging(true)
	defer m.SetPackagesChanging(false)
	refused("while packages change", true)
	refused("while packages change", false)
	m.SetPackagesChanging(false)
	was := keepsOn.checks
	defer func() { keepsOn.checks = was }()
	KeepOn(func(context.Context, *system.Backend) error {
		m.SetPackagesChanging(true)
		return nil
	})
	refused("when packages begin to change at the last moment", false)
}

func moveTo(pool string) MoveServerDataInput {
	return MoveServerDataInput{ServerDataInput: ServerDataInput{Pool: pool}}
}

func state(t *testing.T, m *sim.Machine) usb.State {
	t.Helper()
	st, ok, err := usb.ReadState(t.Context(), m.Backend().Files)
	if err != nil || !ok {
		t.Fatalf("reading what the start found: %v, %v", ok, err)
	}
	return st
}

func mountAt(t *testing.T, m *sim.Machine, target string) (system.Mount, bool) {
	t.Helper()
	mounts, err := m.Backend().Mounts.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(mounts, func(mt system.Mount) bool { return mt.Target == target })
	if i < 0 {
		return system.Mount{}, false
	}
	return mounts[i], true
}

// Going back to the image before writes that to the stick first, and only
// when the server does restart.
func TestGoBackToImage(t *testing.T) {
	m, c := newStick(t)
	makePool(t, c)
	must(t, MoveServerData, c, moveTo("tank"))
	first := state(t, m).Image
	if err := m.PutImage(t.Context(), "1.1.0+20261222"); err != nil {
		t.Fatal(err)
	}
	m.Reboot()
	must(t, ConfirmImage, c, ConfirmImageInput{})
	restartsWhenIdle(t, m, func(check bool) error {
		_, err := GoBackToImage.Call(t.Context(), c, Empty{}, CallOptions{Check: check})
		return err
	})
	m.Reboot()
	if st := state(t, m); st.Image != "1.1.0+20261222" {
		t.Fatalf("after it was refused the server is %+v", st)
	}
	must(t, GoBackToImage, c, Empty{})
	m.Reboot()
	if st := must(t, StickStatus, c, Empty{}); st.Image != first || st.WentBack == nil || !st.WentBack.ByHand {
		t.Errorf("after going back the server is %+v", st)
	}
}

func TestMoveServerData(t *testing.T) {
	m, c := newStick(t)
	files := m.Backend().Files
	in := makePool(t, c)
	move := moveTo("tank")
	res, err := MoveServerData.Call(t.Context(), c, move, CallOptions{Check: true})
	if err != nil || !res.Changed || len(res.Effects) != 1 {
		t.Fatalf("preview = %+v, %v", res, err)
	}
	must(t, SetServerLogin, c, ServerLoginInput{Username: "sam", PasswordHash: testHash})
	if st := must(t, StickStatus, c, Empty{}); st.Phase != usb.PhaseNew || st.Admin != "sam" || !st.Present || st.Pool != nil {
		t.Errorf("before the move the stick is %+v", st)
	}
	restartsWhenIdle(t, m, func(check bool) error {
		_, err := MoveServerData.Call(t.Context(), c, move, CallOptions{Check: check})
		return err
	})
	if res := must(t, MoveServerData, c, move); !res.Changed {
		t.Fatal("nothing changed")
	}

	// The server has started again, with its data there.
	if u, err := m.Backend().Users.LookupUser(t.Context(), "sam"); err != nil || !slices.Contains(u.Groups, "sudo") || m.PasswordHash("sam") != testHash {
		t.Errorf("the administrator is %+v (%v)", u, err)
	}
	st := state(t, m)
	if st.Phase != usb.PhaseReady || st.Pool == nil {
		t.Fatalf("the server is %+v", st)
	}
	p := *st.Pool
	if p.Name != "tank" || p.Type != usb.PoolBtrfs || p.UUID == "" || len(p.Disks) != 2 || !slices.Equal(p.Options, []string{"compress=zstd:1"}) {
		t.Errorf("the data pool is %+v", p)
	}
	if res := must(t, MoveServerData, c, move); res.Changed {
		t.Error("moved the data to the pool it's on")
	}

	// It runs on without the stick.
	m.PullStick(true)
	if st := must(t, StickStatus, c, Empty{}); st.Phase != usb.PhaseReady || st.Present || st.Admin != "sam" {
		t.Errorf("without its stick the server is %+v", st)
	}
	m.PullStick(false)
	if st := must(t, StickStatus, c, Empty{}); !st.Present {
		t.Error("the stick is back and nobody noticed")
	}

	// The storage module finds its pool in the usual place, without a unit
	// that would mount it a second time.
	in.Source = system.DiskByUUIDDir + "/" + p.UUID
	if _, ok := mountAt(t, m, "/mnt/racksail/tank"); ok {
		t.Fatal("the pool is in its usual place before anyone put it there")
	}
	if res := must(t, EnsurePoolMount, c, in); !res.Changed {
		t.Error("showing the data pool changed nothing")
	}
	if mt, ok := mountAt(t, m, "/mnt/racksail/tank"); !ok || mt.FSType != "btrfs" || slices.Contains(mt.Options, "ro") {
		t.Errorf("the pool's place has %+v", mt)
	}
	if _, err := m.Backend().Units.ReadUnit(t.Context(), `mnt-racksail-tank.mount`); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the data pool has a mount unit (%v)", err)
	}
	if res := must(t, EnsurePoolMount, c, in); res.Changed {
		t.Errorf("shown already, and still changed %+v", res.Effects)
	}
	hidden := func(when string) {
		t.Helper()
		if mt, ok := mountAt(t, m, "/mnt/racksail/tank/.racksail"); !ok || mt.FSType != "tmpfs" || !slices.Contains(mt.Options, "ro") || !slices.Contains(mt.Options, "mode=0700") {
			t.Errorf("%s, the server's own data shows in the pool's place: %+v", when, mt)
		}
	}
	hidden("once the pool is shown")

	// Read-only holds for that place, and the server's data stays writable.
	in.ReadOnly = true
	must(t, EnsurePoolMount, c, in)
	hidden("with the pool read-only")
	if err := files.WriteFile(t.Context(), "/mnt/racksail/tank/x", nil, 0o644, system.Owner{}); err == nil {
		t.Error("wrote to the pool's read-only place")
	}
	if err := files.WriteFile(t.Context(), "/var/lib/racksail/x", nil, 0o644, system.Owner{}); err != nil {
		t.Errorf("the server can't write its data: %v", err)
	}

	// Other options hold from now on and for the next start.
	in.ReadOnly, in.Options = false, []string{"noatime", "nofail", "compress=lzo"}
	must(t, EnsurePoolMount, c, in)
	if got := state(t, m).Pool.Options; !slices.Equal(got, []string{"compress=lzo"}) {
		t.Errorf("the next start mounts the pool with %v", got)
	}

	for name, call := range map[string]func() error{
		"unmounted": func() error {
			_, err := RemovePoolMount.Call(t.Context(), c, MountNameInput{Name: "tank"}, CallOptions{})
			return err
		},
		"formatted": func() error {
			_, err := FormatDevice.Call(t.Context(), c, FormatInput{Spec: system.FormatSpec{Type: "xfs", Devices: []string{diskA}}}, CallOptions{})
			return err
		},
		"replaced by another file system": func() error {
			other := in
			other.Source = "/dev/disk/by-id/nvme-SIM_SSD_1TB_S0002"
			_, err := EnsurePoolMount.Call(t.Context(), c, other, CallOptions{})
			return err
		},
	} {
		if err := call(); err == nil {
			t.Errorf("the data pool was %s", name)
		}
	}
}

// The pool with the server's own data shows without it, or not at all.
func TestTheServersDataIsHidden(t *testing.T) {
	m, c := newStick(t)
	in := makePool(t, c)
	must(t, MoveServerData, c, moveTo("tank"))
	in.Source = system.DiskByUUIDDir + "/" + state(t, m).Pool.UUID
	place, folder := "/mnt/racksail/tank", "/mnt/racksail/tank/"+usb.DataFolder
	m.FailNext("mounts.mount", folder, errors.New("no memory"))
	if _, err := EnsurePoolMount.Call(t.Context(), c, in, CallOptions{}); err == nil || !strings.Contains(err.Error(), "no memory") {
		t.Errorf("the folder couldn't be hidden, and the pool is shown: %v", err)
	}
	if mt, ok := mountAt(t, m, place); ok {
		t.Errorf("the pool is shown with the server's data: %+v", mt)
	}
	must(t, EnsurePoolMount, c, in)

	// A server that was updated while it ran shows it until it is asked to.
	if err := m.Backend().Mounts.Unmount(t.Context(), folder); err != nil {
		t.Fatal(err)
	}
	for _, check := range []bool{true, false} {
		if res, err := EnsurePoolMount.Call(t.Context(), c, in, CallOptions{Check: check}); err != nil || !res.Changed {
			t.Errorf("hiding it later (check %v) = %+v, %v", check, res, err)
		}
		if _, ok := mountAt(t, m, folder); ok == check {
			t.Errorf("after hiding it (check %v) it is hidden: %v", check, ok)
		}
	}
	if res := must(t, EnsurePoolMount, c, in); res.Changed {
		t.Errorf("hidden already, and still changed %+v", res.Effects)
	}
	// Nothing goes into the pool's place when hiding it fails there, but
	// what is there stays.
	if err := m.Backend().Mounts.Unmount(t.Context(), folder); err != nil {
		t.Fatal(err)
	}
	m.FailNext("mounts.mount", folder, errors.New("no memory"))
	if _, err := EnsurePoolMount.Call(t.Context(), c, in, CallOptions{}); err == nil {
		t.Error("the folder couldn't be hidden, and nobody said so")
	}
	if _, ok := mountAt(t, m, place); !ok {
		t.Error("the pool went away from those who use it")
	}
}

// Whatever the panel asks for, the agent keeps out of the folder: its files
// have a place of their own, where they are guarded.
func TestServersData(t *testing.T) {
	for p, want := range map[string]bool{
		"/mnt/racksail/tank/.racksail":                                                   true,
		"/mnt/racksail/tank/.racksail/var-lib/racksail/secrets":                          true,
		"/mnt/racksail/tank.d1/.racksail/opt":                                            true,
		"/mnt/racksail/tank/.racksail-20261223-051500/var-lib":                           true,
		"/mnt/racksail/tank/.snapshots/racksail/chg_01/tank-0a1b2c3d/.racksail":          true,
		"/mnt/racksail/tank/.snapshots/racksail/chg_01/tank-0a1b2c3d/.racksail/accounts": true,
		"/mnt/racksail/tank":                            false,
		"/mnt/racksail/tank/media/.racksail":            false,
		"/mnt/racksail/tank/.racksail-restore/x":        false,
		"/mnt/racksail/tank/.racksails":                 false,
		"/mnt/racksail/tank/.snapshots/racksail/chg_01": false,
		"/mnt/racksail/tank/.snapshots/racksail/chg_01/tank-0a1b2c3d/media/.racksail/note": false,
		"/mnt/racksail/.racksail": false,
		"/mnt/racksail":           false,
		"/srv/racksail/.racksail": false,
		"/var/lib/racksail":       false,
	} {
		if got := ServersData(p); got != want {
			t.Errorf("ServersData(%s) = %v", p, got)
		}
	}
	own := "/mnt/racksail/tank/" + usb.DataFolder
	for name, in := range map[string]Input{
		"reading a secret":      ReadFileInput{Path: own + "/var-lib-racksail/secrets/one"},
		"writing a program":     WriteFileInput{Path: own + "/opt/racksail/bin/racksail", Mode: 0o755},
		"a folder in it":        EnsureDirInput{Path: own + "/home/sam", Mode: 0o755},
		"the folder itself":     EnsureDirInput{Path: own, Mode: 0o755},
		"removing it":           RemovePathInput{Path: own, Recursive: true},
		"removing one aside":    RemovePathInput{Path: own + "-20261223-051500", Recursive: true},
		"packing it":            CreateArchiveInput{Root: own, Source: ".", Dest: "all.tar", Format: system.FormatTar, Mode: 0o600},
		"unpacking over it":     ExtractArchiveInput{Root: own, Archive: "all.tar", Dest: ".", Format: system.FormatTar, Merge: true},
		"a link into it":        EnsureSymlinkInput{Path: own + "/home/sam", Target: "/etc"},
		"listing what it has":   PathInput{Path: own},
		"a volume in its place": VolumeInput{Path: own, Mode: 0o755},
	} {
		if err := in.Validate(); err == nil {
			t.Errorf("%s was accepted: %+v", name, in)
		}
	}
	if CheckReadPrivate(own) == nil || CheckWritePrivate(own+"/var-lib") == nil {
		t.Error("a backup or a restore may reach it by its name")
	}
}

// The data pool takes the place of the system disk in the snapshots before
// a change: what holds secrets goes where only the agent reaches.
func TestSnapshotsOnAStick(t *testing.T) {
	m, c := newStick(t)
	pool := makePool(t, c)
	must(t, MoveServerData, c, moveTo("tank"))
	pool.Source = system.DiskByUUIDDir + "/" + state(t, m).Pool.UUID
	must(t, EnsurePoolMount, c, pool)
	b := m.Backend()
	photos, blog := "/mnt/racksail/tank/photos", "/srv/racksail/accounts/blog"
	if err := b.Btrfs.CreateSubvolume(t.Context(), photos); err != nil {
		t.Fatal(err)
	}
	mkdirs(t, b.Files, path.Dir(blog))
	if err := b.Btrfs.CreateSubvolume(t.Context(), blog); err != nil {
		t.Fatal(err)
	}
	out := must(t, SnapshotPaths, c, SnapshotPathsInput{Label: "chg_01test", Paths: []string{
		photos + "/2026", blog + "/index.html", "/var/lib/private/something", "/etc/samba/smb.conf", "/usr/lib/systemd/system/smbd.service",
	}})
	want := []Snapshot{
		{Source: photos, Path: "/mnt/racksail/tank/.snapshots/racksail/chg_01test/" + snapshotName(photos)},
		{Source: blog, Path: SnapshotDir + "/chg_01test/" + snapshotName(blog)},
		{Source: "/var/lib", Path: SystemSnapshotDir + "/chg_01test/" + snapshotName("/var/lib")},
	}
	if !slices.Equal(out.Snapshots, want) {
		t.Errorf("the snapshots are %+v", out.Snapshots)
	}
	// The system itself is the image, which doesn't change.
	if !slices.Equal(out.Unprotected, []string{"/etc/samba/smb.conf", "/usr/lib/systemd/system/smbd.service"}) {
		t.Errorf("not covered: %q", out.Unprotected)
	}
}

func TestSetServerLogin(t *testing.T) {
	m, c := newStick(t)
	users, files := m.Backend().Users, m.Backend().Files
	in := ServerLoginInput{Username: "sam", PasswordHash: testHash, SSHKeys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIF0000000000000000000000000000000000000000 sam"}}
	if _, err := SetServerLogin.Call(t.Context(), c, in, CallOptions{Check: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := users.LookupUser(t.Context(), "sam"); !errors.Is(err, system.ErrNotFound) {
		t.Fatalf("the preview made the login (%v)", err)
	}
	must(t, SetServerLogin, c, in)
	if u, err := users.LookupUser(t.Context(), "sam"); err != nil || !slices.Contains(u.Groups, "sudo") || m.PasswordHash("sam") != testHash {
		t.Errorf("the administrator is %+v (%v)", u, err)
	}
	if keys, err := files.ReadFile(t.Context(), "/home/sam/.ssh/authorized_keys", 1<<10); err != nil || string(keys) != in.SSHKeys[0]+"\n" {
		t.Errorf("the keys are %q (%v)", keys, err)
	}

	// With keys alone, sudo can't ask for a password.
	in.PasswordHash = ""
	must(t, SetServerLogin, c, in)
	if _, err := files.Stat(t.Context(), adminSudoers); err != nil {
		t.Errorf("an administrator without a password can't use sudo: %v", err)
	}

	// The stick keeps the login before the server's data has a place.
	m.Reboot()
	if st := must(t, StickStatus, c, Empty{}); st.Admin != "sam" {
		t.Errorf("after a restart the stick is %+v", st)
	}
	if _, err := users.LookupUser(t.Context(), "sam"); err != nil {
		t.Errorf("the login is gone after a restart: %v", err)
	}

	// It never takes over what another user is.
	if err := users.CreateUser(t.Context(), system.User{Name: "shop", Home: "/srv/racksail/shop", Shell: "/usr/sbin/nologin"}); err != nil {
		t.Fatal(err)
	}
	in.Username = "shop"
	if _, err := SetServerLogin.Call(t.Context(), c, in, CallOptions{}); !errors.Is(err, ErrConflict) {
		t.Errorf("an account's user became the administrator: %v", err)
	}
	in.Username = "root"
	if _, err := SetServerLogin.Call(t.Context(), c, in, CallOptions{}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("root became the administrator: %v", err)
	}

	// An installed server has the login its installer made.
	in.Username = "sam"
	installed := NewLocal(sim.New(sim.Options{}).Backend(), nil)
	if _, err := SetServerLogin.Call(t.Context(), installed, in, CallOptions{}); !errors.Is(err, ErrConflict) {
		t.Errorf("made a login on an installed server: %v", err)
	}
	if st := must(t, StickStatus, installed, Empty{}); st.Phase != "" || st.Present {
		t.Errorf("an installed server has the stick %+v", st)
	}
}

func TestMoveServerDataRefuses(t *testing.T) {
	move := func(t *testing.T, c *Local, in MoveServerDataInput, want string) {
		t.Helper()
		if _, err := MoveServerData.Call(t.Context(), c, in, CallOptions{Check: true}); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), want) {
			t.Errorf("the preview says %v, want %q", err, want)
		}
		if _, err := MoveServerData.Call(t.Context(), c, in, CallOptions{}); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), want) {
			t.Errorf("failed with %v, want %q", err, want)
		}
	}
	t.Run("an installed server", func(t *testing.T) {
		_, c := newLocal(t)
		makePool(t, c)
		move(t, c, moveTo("tank"), "runs from a disk")
	})
	t.Run("no such pool", func(t *testing.T) {
		_, c := newStick(t)
		move(t, c, moveTo("tank"), "isn't mounted")
	})
	t.Run("another server's data", func(t *testing.T) {
		m, c := newStick(t)
		makePool(t, c)
		if err := m.Backend().Files.Mkdir(t.Context(), "/mnt/racksail/tank/"+usb.DataFolder, 0o700, system.Owner{}); err != nil {
			t.Fatal(err)
		}
		move(t, c, moveTo("tank"), "has the data of a server")
		// It can be set aside.
		in := moveTo("tank")
		in.Instead = true
		must(t, MoveServerData, c, in)
		if st := state(t, m); st.Phase != usb.PhaseReady {
			t.Errorf("the server is %+v", st)
		}
	})
	t.Run("too little room", func(t *testing.T) {
		m, c := newStick(t)
		makePool(t, c)
		m.SetProgram("/usr/bin/du", func(context.Context, *sim.Machine, system.Command) (system.Output, error) {
			return system.Output{Stdout: []byte("9000000000000\ttotal\n")}, nil
		})
		move(t, c, moveTo("tank"), "MB free")
	})
}

func TestDataPoolOnArray(t *testing.T) {
	m, c := newStick(t)
	uuid := "3f2b8c6e:9d1a4b7c:5e6f7a8b:9c0d1e2f"
	must(t, CreateArray, c, CreateArrayInput{Array: system.MDCreate{Name: "tank", UUID: uuid, Level: "raid1", Devices: []string{diskA, diskB}}})
	must(t, EnsureFilesystem, c, FilesystemInput{Devices: []string{system.MDByID(uuid)}, Type: "xfs", Label: "rs0123456789"})
	in := PoolMountInput{Name: "tank", Description: "Racksail pool tank", Source: system.MDByID(uuid), FSType: "xfs", Options: []string{"noatime"}}
	must(t, EnsurePoolMount, c, in)
	must(t, MoveServerData, c, moveTo("tank"))
	p := state(t, m).Pool
	if p == nil || p.Type != usb.PoolMD || p.Array != uuid || p.FSType != "xfs" || len(p.Disks) != 2 {
		t.Fatalf("the data pool is %+v", p)
	}
	must(t, EnsurePoolMount, c, in)
	// The array stays writable whatever the pool is for everyone else.
	must(t, AssembleArray, c, AssembleArrayInput{UUID: uuid, ReadOnly: true})
	if list := must(t, ListArrays, c, Empty{}); len(list.Running) != 1 || list.Running[0].ReadOnly {
		t.Errorf("the arrays are %+v", list)
	}
	if _, err := StopArray.Call(t.Context(), c, ArrayNameInput{Name: "tank"}, CallOptions{}); !errors.Is(err, ErrConflict) {
		t.Errorf("stopped the array with the server's data: %v", err)
	}
}

func TestDataPoolOnZFS(t *testing.T) {
	m, c := newStick(t)
	files := m.Backend().Files
	layer := func(image string) usb.Layer {
		t.Helper()
		raw, err := files.ReadFile(t.Context(), usb.StickDir+"/images/"+image+"/image.json", 0)
		if err != nil {
			t.Fatal(err)
		}
		i, err := usb.ParseImage(raw)
		if err != nil {
			t.Fatal(err)
		}
		l, _ := i.Layer(usb.LayerZFS)
		return l
	}
	zfs := InstallPackagesInput{Packages: []system.PackageRequest{{Name: "zfs-dkms"}, {Name: "zfsutils-linux"}}}
	// The compiler is nothing the server keeps, so the preview doesn't list it.
	plan, err := InstallPackages.Call(t.Context(), c, zfs, CallOptions{Check: true})
	if err != nil {
		t.Fatal(err)
	}
	var planned []string
	for _, e := range plan.Effects {
		planned = append(planned, string(e.Type)+" "+e.Target)
	}
	if want := []string{"download zfs-dkms", "storage usb stick", "package zfsutils-linux"}; !slices.Equal(planned, want) || plan.Effects[0].DownloadBytes == 0 {
		t.Errorf("installing ZFS plans %+v", plan.Effects)
	}
	if layer("1.0.0+20261215") != (usb.Layer{}) {
		t.Error("the preview built ZFS")
	}
	must(t, InstallPackages, c, zfs)
	was := layer("1.0.0+20261215")
	if st := state(t, m); was.Size == 0 || !st.Has(usb.LayerZFS) {
		t.Errorf("the stick has the layer %+v, and the server is %+v", was, st)
	}
	if res := must(t, InstallPackages, c, zfs); res.Changed {
		t.Errorf("installing ZFS again did %+v", res.Effects)
	}
	// Secure Boot loads the module once its key is enrolled.
	must(t, EnrollModuleKey, c, EnrollKeyInput{Password: "only for this once"})
	m.Reboot()
	if res := must(t, InstallPackages, c, zfs); res.Changed {
		t.Errorf("after a restart ZFS had to be installed again: %+v", res.Effects)
	}
	spec := system.ZPoolCreate{Name: "tank", Mountpoint: "/mnt/racksail/tank", Vdevs: []system.ZVdevSpec{{Type: "mirror", Devices: []string{diskA, diskB}}}}
	must(t, CreateZpool, c, CreateZpoolInput{Pool: spec})
	must(t, MoveServerData, c, moveTo("tank"))
	p := state(t, m).Pool
	if p == nil || p.Type != usb.PoolZFS || len(p.Disks) != 2 {
		t.Fatalf("the data pool is %+v", p)
	}
	in := ImportZpoolInput{Name: "tank", Mountpoint: "/mnt/racksail/tank"}
	for _, readOnly := range []bool{false, true, false} {
		in.ReadOnly = readOnly
		if res := must(t, ImportZpool, c, in); !res.Changed {
			t.Errorf("read-only %v changed nothing", readOnly)
		}
		if res := must(t, ImportZpool, c, in); res.Changed {
			t.Errorf("read-only %v again changed %+v", readOnly, res.Effects)
		}
		if mt, ok := mountAt(t, m, "/mnt/racksail/tank"); !ok || slices.Contains(mt.Options, "ro") != readOnly {
			t.Errorf("read-only %v has %+v", readOnly, mt)
		}
	}
	for _, call := range m.Calls() {
		if call.Op == "zfs.export" {
			t.Error("the pool with the server's data was exported")
		}
	}
	if _, err := ExportZpool.Call(t.Context(), c, ZpoolNameInput{Name: "tank"}, CallOptions{}); !errors.Is(err, ErrConflict) {
		t.Errorf("exported the pool with the server's data: %v", err)
	}
	// A volume called as the dataset with a server's data is one like any
	// other where there is no such dataset.
	quota := map[string]string{"quota": "1073741824"}
	must(t, EnsureDataset, c, DatasetInput{Name: "tank/racksail"})
	must(t, EnsureDataset, c, DatasetInput{Name: "tank/racksail", Properties: quota})
	must(t, DatasetSnapshot, c, DatasetSnapshotInput{Dataset: "tank/racksail", Snapshot: "now", Action: "take"})
	if res := must(t, DeleteDataset, c, DatasetNameInput{Name: "tank/racksail"}); !res.Changed {
		t.Error("the volume wasn't deleted")
	}
	// Nothing touches one that has a server's data, in use or set aside, which
	// no mount shows.
	zpools := m.Backend().ZFS
	for _, name := range []string{"tank/racksail", "tank/racksail-20261223-051500"} {
		if err := zpools.CreateDataset(t.Context(), name, map[string]string{"mountpoint": "legacy"}); err != nil {
			t.Fatal(err)
		}
		if err := zpools.Snapshot(t.Context(), name, "before"); err != nil {
			t.Fatal(err)
		}
		for what, call := range map[string]func(CallOptions) error{
			"shown": func(o CallOptions) error {
				_, err := EnsureDataset.Call(t.Context(), c, DatasetInput{Name: name, Properties: map[string]string{"mountpoint": "/mnt/racksail/tank/all"}}, o)
				return err
			},
			"given another below it": func(o CallOptions) error {
				_, err := EnsureDataset.Call(t.Context(), c, DatasetInput{Name: name + "/more"}, o)
				return err
			},
			"destroyed": func(o CallOptions) error {
				_, err := DeleteDataset.Call(t.Context(), c, DatasetNameInput{Name: name}, o)
				return err
			},
			"rolled back": func(o CallOptions) error {
				_, err := DatasetSnapshot.Call(t.Context(), c, DatasetSnapshotInput{Dataset: name, Snapshot: "before", Action: "rollback"}, o)
				return err
			},
		} {
			for _, check := range []bool{true, false} {
				if err := call(CallOptions{Check: check}); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "own data") {
					t.Errorf("%s was %s (check %v): %v", name, what, check, err)
				}
			}
		}
	}
	for _, name := range []string{"tank/media", "tank/media/racksail", "tank/racksail-media"} {
		must(t, EnsureDataset, c, DatasetInput{Name: name})
		must(t, DatasetSnapshot, c, DatasetSnapshotInput{Dataset: name, Snapshot: "now", Action: "take"})
	}
	must(t, DeleteDataset, c, DatasetNameInput{Name: "tank/racksail-media"})
	if _, ok := mountAt(t, m, "/mnt/racksail/tank/"+usb.DataFolder); ok {
		t.Error("a ZFS pool has a folder hidden, though the server's data isn't in one")
	}
	// The next image gets a module for its own kernel before it starts.
	if err := m.PutImage(t.Context(), "1.1.0+20261222"); err != nil {
		t.Fatal(err)
	}
	m.Reboot()
	if st, l := state(t, m), layer("1.1.0+20261222"); st.Image != "1.1.0+20261222" || st.Phase != usb.PhaseReady || !slices.Contains(st.Layers, l.Name()) || l == was {
		t.Errorf("the server starts as %+v, with the layer %+v", st, l)
	}
	if res := must(t, InstallPackages, c, zfs); res.Changed {
		t.Errorf("in the new image ZFS had to be installed again: %+v", res.Effects)
	}
}

// A server whose data pool is gone says which disks it lacks, comes back
// with them, and forgets the pool when it is told to.
func TestStartOver(t *testing.T) {
	m, c := newStick(t)
	makePool(t, c)
	must(t, SetServerLogin, c, ServerLoginInput{Username: "sam", PasswordHash: testHash})
	refused := func(when string) {
		t.Helper()
		if _, err := StartOver.Call(t.Context(), c, Empty{}, CallOptions{}); !errors.Is(err, ErrConflict) {
			t.Errorf("started over %s: %v", when, err)
		}
	}
	refused("with the data in memory")
	must(t, MoveServerData, c, moveTo("tank"))
	if st := must(t, StickStatus, c, Empty{}); len(st.Missing) != 0 {
		t.Errorf("the pool is whole, and lacks %+v", st.Missing)
	}
	refused("with the data on its pool")

	var pulled []system.Disk
	pull := func() {
		t.Helper()
		pulled = nil
		disks, err := m.Backend().Disks.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range disks {
			if d.ByID == diskA || d.ByID == diskB {
				pulled = append(pulled, d)
				if err := m.RemoveDisk(d.Name); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	pull()
	m.Reboot()
	st := must(t, StickStatus, c, Empty{})
	if st.Phase != usb.PhaseWaiting || len(st.Missing) != 2 || st.Admin != "sam" || !st.Present {
		t.Fatalf("without its pool the server is %+v", st)
	}
	if _, err := SetServerLogin.Call(t.Context(), c, ServerLoginInput{Username: "eve", PasswordHash: testHash}, CallOptions{}); !errors.Is(err, ErrConflict) {
		t.Errorf("a server without its data took another login: %v", err)
	}
	for _, d := range pulled {
		if err := m.AddDisk(d); err != nil {
			t.Fatal(err)
		}
	}
	if st := must(t, StickStatus, c, Empty{}); len(st.Missing) != 0 || st.Phase != usb.PhaseWaiting {
		t.Errorf("with its disks back the server is %+v", st)
	}
	m.Reboot()
	if st := state(t, m); st.Phase != usb.PhaseReady {
		t.Fatalf("with its pool back the server starts as %+v", st)
	}

	pull()
	m.Reboot()
	m.PullStick(true)
	refused("without the stick")
	m.PullStick(false)
	if res, err := StartOver.Call(t.Context(), c, Empty{}, CallOptions{Check: true}); err != nil || !res.Changed {
		t.Errorf("preview = %+v, %v", res, err)
	}
	must(t, StartOver, c, Empty{})
	if st := state(t, m); st.Phase != usb.PhaseWaiting {
		t.Errorf("before it starts again the server is %+v", st)
	}
	m.Reboot()
	if st := state(t, m); st.Phase != usb.PhaseNew || st.Pool != nil {
		t.Errorf("started over, the server is %+v", st)
	}
	if st := must(t, StickStatus, c, Empty{}); st.Admin != "sam" || m.PasswordHash("sam") != testHash {
		t.Errorf("the administrator is %q", st.Admin)
	}
}

// A server that has started again from its stick has none of what was
// written to its memory, which isn't someone's change by hand.
func TestForgetGone(t *testing.T) {
	m, c := newStick(t)
	files := m.Backend().Files
	makePool(t, c)
	must(t, MoveServerData, c, moveTo("tank"))
	must(t, EnsureUnit, c, EnsureUnitInput{Name: "racksail-test.target", Content: []byte("[Unit]\nDescription=Test\n")})
	for _, p := range []string{"/run/racksail/test.conf", "/srv/racksail/test.conf"} {
		must(t, WriteFile, c, WriteFileInput{Path: p, Content: []byte("x=1\n"), Mode: 0o644})
	}
	// The agent starts anew with the server.
	missing := func() []string {
		var out []string
		for _, d := range must(t, CheckDrift, NewLocal(m.Backend(), nil), Empty{}).Drift {
			out = append(out, d.Target)
		}
		slices.Sort(out)
		return out
	}
	m.Reboot()
	if err := files.Remove(t.Context(), "/srv/racksail/test.conf"); err != nil {
		t.Fatal(err)
	}
	if got := missing(); len(got) < 2 {
		t.Fatalf("the ledger misses %v", got)
	}
	if err := ForgetGone(t.Context(), files, system.AgentStateDir); err != nil {
		t.Fatal(err)
	}
	if got := missing(); !slices.Equal(got, []string{"/srv/racksail/test.conf"}) {
		t.Errorf("the ledger misses %v, and only the file on the pool should be", got)
	}
}

// A server whose stick broke comes back on a new one, from what is on its
// pool.
func TestBringServerBack(t *testing.T) {
	m, c := newStick(t)
	makePool(t, c)
	in := ServerDataInput{Pool: "tank"}
	if out := must(t, FindServer, c, in); out.Server != nil {
		t.Errorf("an empty pool has the data of %+v", out.Server)
	}
	refused := func(want string) {
		t.Helper()
		for _, check := range []bool{true, false} {
			if _, err := BringServerBack.Call(t.Context(), c, in, CallOptions{Check: check}); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), want) {
				t.Errorf("bringing a server back says %v, want %q", err, want)
			}
		}
	}
	refused("has no data of a server")

	cfg, err := usb.Config{Admin: "anna", Pool: &usb.Pool{Name: "tank", Type: usb.PoolBtrfs, FSType: "btrfs", UUID: "0c3f5a6e-1111-4222-8333-444455556666"}}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	packed, err := usb.Pack([]usb.Entry{{Path: "/etc/hostname", Mode: 0o644, Data: []byte("nas\n")}, {Path: usb.ConfigFile, Mode: 0o644, Data: cfg}})
	if err != nil {
		t.Fatal(err)
	}
	data := "/mnt/racksail/tank/" + usb.DataFolder
	write := func(p string, content []byte) {
		t.Helper()
		if err := m.Backend().Files.WriteFile(t.Context(), p, content, 0o600, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	mkdirs(t, m.Backend().Files, data, data+"/settings")
	write(data+"/settings/"+usb.Named(7, packed), packed)
	write(data+"/versions.json", []byte(`{"database": "99.0.0"}`))
	if out := must(t, FindServer, c, in); out.Server == nil || out.Server.Name != "nas" || !out.Server.Newer {
		t.Errorf("the pool has the data of %+v", out.Server)
	}
	refused("99.0.0 last")

	write(data+"/versions.json", []byte(`{"database": "1.0.0"}`))
	restartsWhenIdle(t, m, func(check bool) error {
		_, err := BringServerBack.Call(t.Context(), c, in, CallOptions{Check: check})
		return err
	})
	if res := must(t, BringServerBack, c, in); !res.Changed {
		t.Error("nothing changed")
	}
	m.Reboot()
	st := must(t, StickStatus, c, Empty{})
	if st.Phase != usb.PhaseReady || st.Admin != "anna" || st.Pool == nil || len(st.Pool.Disks) != 2 {
		t.Errorf("the next start is %+v", st)
	}
	// It is the server now, and no other takes its place.
	refused("has data of its own")
	if out := must(t, FindServer, c, in); out.Server != nil {
		t.Errorf("the server finds itself: %+v", out.Server)
	}
}
