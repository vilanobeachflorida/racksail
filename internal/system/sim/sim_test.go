package sim

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io/fs"
	"math/big"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

func newMachine(t *testing.T) (*Machine, *system.Backend) {
	t.Helper()
	m := New(Options{Hostname: "test"})
	b := m.Backend()
	if err := b.Check(); err != nil {
		t.Fatal(err)
	}
	return m, b
}

func TestFreshMachine(t *testing.T) {
	ctx := context.Background()
	_, b := newMachine(t)
	facts, err := b.Facts.Facts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !facts.OS.IsDebian13() || facts.Hostname != "test" || !facts.KVM {
		t.Errorf("facts = %+v", facts)
	}
	panel, err := b.Units.Status(ctx, "racksail-panel.service")
	if err != nil || !panel.Active() || panel.MainPID == 0 {
		t.Errorf("panel unit = %+v, %v", panel, err)
	}
	procs, _ := b.Processes.List(ctx)
	procs = slices.DeleteFunc(procs, func(p system.Process) bool { return p.User != "racksail" })
	if len(procs) != 1 || procs[0].Unit != "racksail-panel.service" {
		t.Errorf("racksail processes = %+v", procs)
	}
	// An installed server holds the panel's sockets, the edge's and the
	// add-ons', as it holds the edge's own, all started at boot.
	for _, name := range []string{system.PanelSocketUnit, system.AddonsSocketUnit, system.EdgeSocketUnit} {
		if st, err := b.Units.Status(ctx, name); err != nil || st.SubState != "listening" || st.UnitFileState != "enabled" {
			t.Errorf("%s = %+v, %v", name, st, err)
		}
	}
	svs, err := b.Btrfs.Subvolumes(ctx, "/")
	if err != nil || len(svs) != 6 {
		t.Errorf("subvolumes = %d, %v", len(svs), err)
	}
}

func TestFiles(t *testing.T) {
	ctx := context.Background()
	_, b := newMachine(t)
	f := b.Files
	if err := f.WriteFile(ctx, "/nope/file", []byte("x"), 0o644, system.Owner{}); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("missing parent: %v", err)
	}
	if err := f.Mkdir(ctx, "/srv/racksail/accounts/blog", 0o750, system.Owner{User: "racksail"}); err != nil {
		t.Fatal(err)
	}
	if err := f.Mkdir(ctx, "/srv/racksail/accounts/blog", 0o750, system.Owner{}); !errors.Is(err, system.ErrExists) {
		t.Errorf("second mkdir: %v", err)
	}
	if err := f.WriteFile(ctx, "/srv/racksail/accounts/blog/index.html", []byte("hello"), 0o640, system.Owner{User: "racksail", Group: "racksail"}); err != nil {
		t.Fatal(err)
	}
	info, err := f.Stat(ctx, "/srv/racksail/accounts/blog/index.html")
	if err != nil || info.Owner != "racksail" || info.Perm() != 0o640 || info.Size != 5 {
		t.Errorf("stat = %+v, %v", info, err)
	}
	if _, err := f.ReadFile(ctx, "/srv/racksail/accounts/blog/index.html", 2); !errors.Is(err, system.ErrTooLarge) {
		t.Errorf("read limit: %v", err)
	}
	if err := f.Remove(ctx, "/srv/racksail/accounts/blog"); !errors.Is(err, system.ErrNotEmpty) {
		t.Errorf("remove non-empty dir: %v", err)
	}
	if err := f.Rename(ctx, "/srv/racksail/accounts/blog", "/srv/racksail/accounts/shop"); err != nil {
		t.Fatal(err)
	}
	data, err := f.ReadFile(ctx, "/srv/racksail/accounts/shop/index.html", 0)
	if err != nil || string(data) != "hello" {
		t.Errorf("after rename: %q, %v", data, err)
	}
	entries, _ := f.ReadDir(ctx, "/srv/racksail/accounts")
	if len(entries) != 1 || !entries[0].IsDir() {
		t.Errorf("readdir = %+v", entries)
	}
	if err := f.RemoveAll(ctx, "/srv/racksail/accounts/shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Stat(ctx, "/srv/racksail/accounts/shop/index.html"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("after RemoveAll: %v", err)
	}
	if err := f.WriteFile(ctx, "relative", nil, 0o644, system.Owner{}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("relative path: %v", err)
	}
}

// A file's ctime moves whenever it changes, its contents or not, and
// renaming it or setting its time back moves it too, as on Linux.
func TestFileChangeTime(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	m := New(Options{Hostname: "test", Clock: func() time.Time { return now }})
	f := m.Backend().Files
	if err := f.Mkdir(ctx, "/srv/racksail/docs", 0o750, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	p := "/srv/racksail/docs/taxes.pdf"
	if err := f.WriteFile(ctx, p, []byte("x"), 0o640, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	check := func(p string, mod, change time.Time) {
		t.Helper()
		info, err := f.Stat(ctx, p)
		if err != nil || !info.ModTime.Equal(mod) || !info.ChangeTime.Equal(change) {
			t.Fatalf("%s = %+v, %v; want modified %s and changed %s", p, info, err, mod, change)
		}
	}
	written := now
	check(p, written, written)

	now = now.Add(time.Hour)
	if err := m.SetModTime(p, written.Add(-365*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	check(p, written.Add(-365*24*time.Hour), now)

	now = now.Add(time.Hour)
	if err := f.Rename(ctx, p, "/srv/racksail/docs/old.pdf"); err != nil {
		t.Fatal(err)
	}
	check("/srv/racksail/docs/old.pdf", written.Add(-365*24*time.Hour), now)

	now = now.Add(time.Hour)
	if err := f.Chmod(ctx, "/srv/racksail/docs/old.pdf", 0o600); err != nil {
		t.Fatal(err)
	}
	check("/srv/racksail/docs/old.pdf", written.Add(-365*24*time.Hour), now)

	now = now.Add(time.Hour)
	if err := f.WriteFile(ctx, "/srv/racksail/docs/old.pdf", []byte("y"), 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	check("/srv/racksail/docs/old.pdf", now, now)
}

func TestUsers(t *testing.T) {
	ctx := context.Background()
	_, b := newMachine(t)
	u := b.Users
	acct := system.User{Name: "blog", UID: 20001, Home: "/srv/racksail/accounts/blog", SubIDs: &system.IDRange{Start: 1065536, Count: 65536}}
	if err := u.CreateUser(ctx, acct); err != nil {
		t.Fatal(err)
	}
	got, err := u.LookupUser(ctx, "blog")
	if err != nil || got.GID != 20001 || got.Shell != "/usr/sbin/nologin" {
		t.Errorf("lookup = %+v, %v", got, err)
	}
	if g, err := u.LookupGroup(ctx, "blog"); err != nil || g.GID != 20001 {
		t.Errorf("private group = %+v, %v", g, err)
	}
	if err := u.CreateUser(ctx, system.User{Name: "other", UID: 20001}); !errors.Is(err, system.ErrExists) {
		t.Errorf("duplicate uid: %v", err)
	}
	// useradd and usermod refuse what would break /etc/passwd's lines.
	if err := u.CreateUser(ctx, system.User{Name: "racksail-notes", System: true, Comment: "Racksail notes: storage"}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a comment with a colon: %v", err)
	}
	split := got
	split.Comment = "Blog\nroot2"
	if err := u.UpdateUser(ctx, split); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a comment of two lines: %v", err)
	}
	got.Groups = []string{"users"}
	got.Locked = true
	if err := u.UpdateUser(ctx, got); err != nil {
		t.Fatal(err)
	}
	if g, _ := u.LookupGroup(ctx, "users"); len(g.Members) != 1 || g.Members[0] != "blog" {
		t.Errorf("users members = %v", g.Members)
	}
	sys := system.User{Name: "racksail-addon", System: true}
	if err := u.CreateUser(ctx, sys); err != nil {
		t.Fatal(err)
	}
	if su, _ := u.LookupUser(ctx, "racksail-addon"); su.UID < 100 || su.UID > 999 {
		t.Errorf("system uid = %d", su.UID)
	}
	if err := u.DeleteUser(ctx, "blog"); err != nil {
		t.Fatal(err)
	}
	if _, err := u.LookupGroup(ctx, "blog"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("private group should go with the user: %v", err)
	}
	if err := u.DeleteUser(ctx, "root"); err == nil {
		t.Error("deleting root should fail")
	}
}

// systemd reloads services that say how, and mounts; anything else it
// refuses, running or not.
func TestReloadTakesAUnitThatCan(t *testing.T) {
	ctx := context.Background()
	_, b := newMachine(t)
	if err := b.Packages.Install(ctx, system.PackageRequest{Name: "cyrus-imapd"}, system.PackageRequest{Name: "postfix"}); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"racksail-reloads.service":  "[Service]\nExecStart=/usr/bin/true\nExecReload=/bin/kill -HUP $MAINPID\n",
		"racksail-notifies.service": "[Service]\nType=notify-reload\nExecStart=/usr/bin/true\n",
		"racksail-cant.service":     "[Service]\nExecStart=/usr/bin/true\n",
		"racksail-wakes.service":    "[Service]\nExecStart=/usr/bin/true\nExecReload=/bin/kill -HUP $MAINPID\n",
		"racksail-wakes.socket":     "[Socket]\nListenStream=/run/racksail-wakes.sock\n",
	} {
		if err := b.Files.WriteFile(ctx, unitPath(name), []byte(content), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	for name, can := range map[string]bool{
		"racksail-reloads.service": true, "racksail-notifies.service": true, "postfix.service": true,
		"racksail-wakes.socket": false, "racksail-cant.service": false, "cyrus-imapd.service": false,
	} {
		if err := b.Units.Start(ctx, name); err != nil {
			t.Fatalf("starting %s: %v", name, err)
		}
		err := b.Units.Reload(ctx, name)
		if can != (err == nil) || !can && !strings.Contains(err.Error(), "Job type reload is not applicable for unit "+name) {
			t.Errorf("reloading %s: %v", name, err)
		}
		if st, _ := b.Units.Status(ctx, name); !st.Active() {
			t.Errorf("reloading %s stopped it", name)
		}
	}
}

func TestUnitsAndPackages(t *testing.T) {
	ctx := context.Background()
	m, b := newMachine(t)
	if err := b.Units.Start(ctx, "knot.service"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("starting a unit of a missing package: %v", err)
	}
	cands, err := b.Packages.Candidates(ctx, "knot")
	if err != nil || len(cands) != 1 || cands[0].DownloadBytes == 0 {
		t.Fatalf("candidates = %+v, %v", cands, err)
	}
	if err := b.Packages.Install(ctx, system.PackageRequest{Name: "knot"}); err != nil {
		t.Fatal(err)
	}
	st, _ := b.Units.Status(ctx, "knot.service")
	if !st.Active() || st.UnitFileState != "enabled" {
		t.Errorf("knot after install = %+v", st)
	}
	if err := b.Packages.Install(ctx, system.PackageRequest{Name: "php8.4-fpm"}); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("a vendor package without its source should fail: %v", err)
	}
	src := system.AptSource{
		Name: "php", URIs: []string{"https://packages.sury.org/php/"}, Suites: []string{"trixie"}, Components: []string{"main"},
		Key: []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----\nx\n-----END PGP PUBLIC KEY BLOCK-----\n"), Packages: []string{"php*"},
	}
	if err := b.Packages.AddSource(ctx, src); err != nil {
		t.Fatal(err)
	}
	if err := b.Packages.Install(ctx, system.PackageRequest{Name: "php8.4-fpm"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := b.Packages.Installed(ctx, "php8.4-fpm", "php8.4-cli", "nginx"); len(got) != 2 {
		t.Errorf("installed = %+v", got)
	}

	unit := []byte("[Unit]\nDescription=Blog\n\n[Service]\nUser=racksail\nExecStart=/usr/bin/sleep infinity\n\n[Install]\nWantedBy=multi-user.target\n")
	if err := b.Units.WriteUnit(ctx, "racksail-site-blog.service", unit); err != nil {
		t.Fatal(err)
	}
	if err := b.Units.Start(ctx, "racksail-site-blog.service"); err != nil {
		t.Fatal(err)
	}
	st, _ = b.Units.Status(ctx, "racksail-site-blog.service")
	if !st.Active() || st.Description != "Blog" || st.UnitFileState != "disabled" {
		t.Errorf("site unit = %+v", st)
	}
	procs, _ := b.Processes.List(ctx)
	procs = slices.DeleteFunc(procs, func(p system.Process) bool { return p.Unit != "racksail-site-blog.service" })
	if len(procs) != 1 || procs[0].User != "racksail" || procs[0].Command != "sleep" {
		t.Errorf("site process = %+v", procs)
	}
	m.CrashUnit("racksail-site-blog.service")
	if st, _ = b.Units.Status(ctx, "racksail-site-blog.service"); !st.Failed() {
		t.Errorf("after crash = %+v", st)
	}
	list, _ := b.Units.List(ctx, "racksail-*")
	if len(list) < 5 {
		t.Errorf("racksail units = %d", len(list))
	}
	if err := b.Packages.Remove(ctx, false, "knot"); err != nil {
		t.Fatal(err)
	}
	if st, _ = b.Units.Status(ctx, "knot.service"); st.LoadState != "not-found" {
		t.Errorf("knot after removal = %+v", st)
	}

	m.OfferUpgrade("sudo", "1.9.17-1")
	up, _ := b.Packages.Upgradable(ctx, false)
	if len(up) != 1 || up[0].Version != "1.9.17-1" {
		t.Errorf("upgradable = %+v", up)
	}
}

// Removing a unit takes its drop-ins with it, those systemctl set-property
// kept under system.control included, as earlier versions had it set an
// account slice's limits, so a unit made later under its name doesn't
// inherit them; and a reboot empties /run, with the runtime ones.
func TestRemovingAUnitTakesItsDropIns(t *testing.T) {
	ctx := context.Background()
	m, b := newMachine(t)
	const slice = "racksail-accounts-blog.slice"
	if err := b.Units.WriteUnit(ctx, slice, []byte("[Slice]\nMemoryMax=1G\n")); err != nil {
		t.Fatal(err)
	}
	if err := b.Units.WriteDropIn(ctx, slice, "racksail-limits", []byte("[Slice]\nMemoryMax=2G\n")); err != nil {
		t.Fatal(err)
	}
	kept := func(dir string) {
		t.Helper()
		for _, d := range []string{path.Dir(dir), dir, dir + "/" + slice + ".d"} {
			if err := b.Files.Mkdir(ctx, d, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
				t.Fatal(err)
			}
		}
		if err := b.Files.WriteFile(ctx, dir+"/"+slice+".d/50-MemoryMax.conf", []byte("[Slice]\nMemoryMax=512M\n"), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	kept(system.ControlDir)
	kept(system.RuntimeControlDir)
	if err := b.Units.RemoveUnit(ctx, slice); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{system.UnitDir, system.ControlDir, system.RuntimeControlDir} {
		if _, err := b.Files.Stat(ctx, dir+"/"+slice+".d"); !errors.Is(err, system.ErrNotFound) {
			t.Errorf("%s/%s.d outlived the unit: %v", dir, slice, err)
		}
	}
	kept(system.RuntimeControlDir)
	m.Reboot()
	if _, err := b.Files.Stat(ctx, system.RuntimeControlDir); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("/run kept its drop-ins across a reboot: %v", err)
	}
}

func TestSnapshotsSendReceive(t *testing.T) {
	ctx := context.Background()
	_, b := newMachine(t)
	if err := b.Btrfs.CreateSubvolume(ctx, "/srv/racksail/accounts/blog"); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.WriteFile(ctx, "/srv/racksail/accounts/blog/a.txt", []byte("one"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Btrfs.SetQuota(ctx, "/srv/racksail/accounts/blog", 1<<30); err != nil {
		t.Fatal(err)
	}
	q, _ := b.Btrfs.Quota(ctx, "/srv/racksail/accounts/blog")
	if q.ReferencedBytes != 3 || q.LimitBytes != 1<<30 {
		t.Errorf("quota = %+v", q)
	}
	if err := b.Btrfs.Snapshot(ctx, "/srv/racksail/accounts/blog", "/.snapshots/blog-1", true); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.WriteFile(ctx, "/srv/racksail/accounts/blog/a.txt", []byte("two"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	old, _ := b.Files.ReadFile(ctx, "/.snapshots/blog-1/a.txt", 0)
	if string(old) != "one" {
		t.Errorf("snapshot content = %q", old)
	}

	var stream bytes.Buffer
	if err := b.Btrfs.Send(ctx, "/.snapshots/blog-1", "", &stream); err != nil {
		t.Fatal(err)
	}
	other := New(Options{Hostname: "standby"}).Backend()
	if err := other.Btrfs.Receive(ctx, "/.snapshots", &stream, nil); err != nil {
		t.Fatal(err)
	}
	got, err := other.Files.ReadFile(ctx, "/.snapshots/blog-1/a.txt", 0)
	if err != nil || string(got) != "one" {
		t.Errorf("received content = %q, %v", got, err)
	}
	sent, _ := b.Btrfs.Subvolumes(ctx, "/.snapshots")
	received, _ := other.Btrfs.Subvolumes(ctx, "/.snapshots")
	var sentUUID, receivedUUID string
	for _, sv := range sent {
		if sv.Path == "/.snapshots/blog-1" {
			sentUUID = sv.UUID
		}
	}
	for _, sv := range received {
		if sv.Path == "/.snapshots/blog-1" {
			receivedUUID = sv.ReceivedUUID
		}
	}
	if sentUUID == "" || receivedUUID != sentUUID {
		t.Errorf("the received snapshot came from %q, sent %q", receivedUUID, sentUUID)
	}

	// An incremental stream builds on the snapshot received before, found
	// by the UUID it came from, once the caller allows it.
	if err := b.Files.WriteFile(ctx, "/srv/racksail/accounts/blog/a.txt", []byte("three"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Btrfs.Snapshot(ctx, "/srv/racksail/accounts/blog", "/.snapshots/blog-3", true); err != nil {
		t.Fatal(err)
	}
	var incremental bytes.Buffer
	if err := b.Btrfs.Send(ctx, "/.snapshots/blog-3", "/.snapshots/blog-1", &incremental); err != nil {
		t.Fatal(err)
	}
	if err := other.Btrfs.Receive(ctx, "/.snapshots", bytes.NewReader(incremental.Bytes()), nil); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("an incremental stream without a policy: %v", err)
	}
	refuse := func(string) error { return system.ErrInvalid }
	if err := other.Btrfs.Receive(ctx, "/.snapshots", bytes.NewReader(incremental.Bytes()), refuse); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a refused parent: %v", err)
	}
	var asked string
	allow := func(uuid string) error { asked = uuid; return nil }
	if err := other.Btrfs.Receive(ctx, "/.snapshots", bytes.NewReader(incremental.Bytes()), allow); err != nil || asked != sentUUID {
		t.Errorf("incremental receive asked about %q: %v", asked, err)
	}
	if got, _ := other.Files.ReadFile(ctx, "/.snapshots/blog-3/a.txt", 0); string(got) != "three" {
		t.Errorf("incremental content = %q", got)
	}

	if err := b.Btrfs.Snapshot(ctx, "/srv/racksail/accounts/blog", "/.snapshots/blog-2", false); err != nil {
		t.Fatal(err)
	}
	if err := b.Btrfs.Send(ctx, "/.snapshots/blog-2", "", &bytes.Buffer{}); err == nil {
		t.Error("sending a writable snapshot should fail")
	}
	if err := b.Btrfs.DeleteSubvolume(ctx, "/srv/racksail/accounts/blog"); err != nil {
		t.Fatal(err)
	}
}

func TestDisksAndPools(t *testing.T) {
	ctx := context.Background()
	_, b := newMachine(t)
	if err := b.Disks.Wipe(ctx, "/dev/nvme0n1"); err == nil {
		t.Error("wiping the system disk must fail")
	}
	if err := b.Disks.Format(ctx, system.FormatSpec{Type: "btrfs", Devices: []string{"/dev/sda", "/dev/sdb"}, Label: "pool", Profiles: system.BtrfsProfiles{Data: "raid1", Metadata: "raid1"}}); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.Mkdir(ctx, "/mnt/racksail/pool", 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Mounts.Mount(ctx, system.Mount{Source: "/dev/sda", Target: "/mnt/racksail/pool", FSType: "btrfs"}); err != nil {
		t.Fatal(err)
	}
	usage, err := b.Btrfs.Usage(ctx, "/mnt/racksail/pool")
	if err != nil || usage.Data != "raid1" || len(usage.Devices) != 2 {
		t.Errorf("pool usage = %+v, %v", usage, err)
	}
	if err := b.Btrfs.RemoveDevice(ctx, "/mnt/racksail/pool", "/dev/sdb"); err == nil {
		t.Error("removing a device from a two-disk raid1 must fail")
	}
	if err := b.Btrfs.Balance(ctx, "/mnt/racksail/pool", system.BtrfsProfiles{Data: "raid1c3"}); err == nil {
		t.Error("raid1c3 needs three devices")
	}
	if err := b.Btrfs.ScrubStart(ctx, "/mnt/racksail/pool"); err != nil {
		t.Fatal(err)
	}
	report, err := b.Disks.SMART(ctx, "sda")
	if err != nil || !report.Healthy || report.TemperatureC == 0 {
		t.Errorf("smart = %+v, %v", report, err)
	}
	if err := b.Disks.Partition(ctx, "nvme1n1", []system.PartitionSpec{{Number: 1, SizeBytes: 1 << 30, Type: "efi"}, {Number: 2, Type: "linux"}}); err != nil {
		t.Fatal(err)
	}
	disks, _ := b.Disks.List(ctx)
	for _, d := range disks {
		if d.Name == "nvme1n1" && (len(d.Partitions) != 2 || d.Partitions[1].Name != "nvme1n1p2" || d.Partitions[1].PartUUID == "") {
			t.Errorf("partitions = %+v", d.Partitions)
		}
		// Every device of the pool carries its UUID, and the inventory
		// shows where the pool is mounted.
		if d.Name == "sda" && (d.UUID == "" || !slices.Equal(d.MountPoints, []string{"/mnt/racksail/pool"})) {
			t.Errorf("sda = %+v", d)
		}
	}
	sda, _ := system.FindDevice(disks, "/dev/sda")
	sdb, _ := system.FindDevice(disks, "/dev/sdb")
	if sda.UUID() == "" || sda.UUID() != sdb.UUID() {
		t.Errorf("pool members carry %q and %q", sda.UUID(), sdb.UUID())
	}

	// A partition named by its stable link is mounted from the device the
	// link leads to, as the kernel's mount table shows it.
	if err := b.Disks.Format(ctx, system.FormatSpec{Type: "ext4", Devices: []string{"/dev/disk/by-id/nvme-SIM_SSD_1TB_S0002-part2"}, Label: "scratch"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.Mkdir(ctx, "/mnt/racksail/scratch", 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Mounts.Mount(ctx, system.Mount{Source: "/dev/disk/by-id/nvme-SIM_SSD_1TB_S0002-part2", Target: "/mnt/racksail/scratch", FSType: "ext4"}); err != nil {
		t.Fatal(err)
	}
	mounts, _ := b.Mounts.List(ctx)
	if !slices.ContainsFunc(mounts, func(m system.Mount) bool { return m.Source == "/dev/nvme1n1p2" && m.Target == "/mnt/racksail/scratch" }) {
		t.Errorf("mounts = %+v", mounts)
	}
	disks, _ = b.Disks.List(ctx)
	part, _ := system.FindDevice(disks, "/dev/nvme1n1p2")
	if !slices.Equal(part.MountPoints(), []string{"/mnt/racksail/scratch"}) {
		t.Errorf("the partition's mount points = %v", part.MountPoints())
	}
	if err := b.Disks.Wipe(ctx, "/dev/nvme1n1p2"); err == nil {
		t.Error("wiping a mounted partition must fail")
	}
}

// A disc in an optical drive is listed apart from the disks, mounts, and
// stays out of reach of everything done to disks.
func TestDiscs(t *testing.T) {
	ctx := context.Background()
	m, b := newMachine(t)
	disks, err := b.Disks.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cd := system.Disk{Name: "sr0", Model: "SIM DVD-ROM", Serial: "SIMCD1", SizeBytes: 1 << 20, Transport: "sata", FSType: "iso9660", Label: "RACKSAIL"}
	if err := m.AddDisc(cd); err != nil {
		t.Fatal(err)
	}
	if err := m.AddDisc(cd); !errors.Is(err, system.ErrExists) {
		t.Errorf("a second disc in the same drive: %v", err)
	}
	if err := m.AddDisc(system.Disk{Name: disks[0].Name}); !errors.Is(err, system.ErrExists) {
		t.Errorf("a disc where a disk is: %v", err)
	}
	if after, err := b.Disks.List(ctx); err != nil || len(after) != len(disks) {
		t.Errorf("disks with a disc in = %d, %v; want %d", len(after), err, len(disks))
	}
	discs, err := b.Disks.Optical(ctx)
	if err != nil || len(discs) != 1 {
		t.Fatalf("discs = %+v, %v", discs, err)
	}
	if d := discs[0]; d.Path != "/dev/sr0" || !d.Removable || d.FSType != "iso9660" || d.ByID == "" {
		t.Errorf("disc = %+v", d)
	}
	if err := b.Disks.Wipe(ctx, "/dev/sr0"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("wiping a disc: %v", err)
	}
	if err := b.Files.Mkdir(ctx, "/mnt/cd", 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Mounts.Mount(ctx, system.Mount{Source: "/dev/sr0", Target: "/mnt/cd", FSType: "vfat"}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("mounting a disc as what it doesn't hold: %v", err)
	}
	if err := b.Mounts.Mount(ctx, system.Mount{Source: discs[0].ByID, Target: "/mnt/cd", FSType: "iso9660", Options: []string{"ro"}}); err != nil {
		t.Fatal(err)
	}
	if discs, _ := b.Disks.Optical(ctx); len(discs) != 1 || !slices.Equal(discs[0].MountPoints, []string{"/mnt/cd"}) {
		t.Errorf("a mounted disc = %+v", discs)
	}
	m.mu.Lock()
	data, err := json.Marshal(m.snapshot())
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := load(data, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if discs, err := loaded.Backend().Disks.Optical(ctx); err != nil || len(discs) != 1 || discs[0].Label != "RACKSAIL" {
		t.Errorf("discs after loading = %+v, %v", discs, err)
	}
}

func TestReceivedStreamsBringNoPrivileges(t *testing.T) {
	ctx := context.Background()
	_, b := newMachine(t)
	tool := base64.StdEncoding.EncodeToString([]byte("#!/bin/sh\n"))
	stream := `{"format":"racksail-sim-send/1","name":"evil"}
{"path":"bin/su","mode":` + strconv.Itoa(int(fs.ModeSetuid|fs.ModeSetgid|0o755)) + `,"data":"` + tool + `"}
`
	if err := b.Btrfs.Receive(ctx, "/srv/racksail", strings.NewReader(stream), nil); err != nil {
		t.Fatal(err)
	}
	info, err := b.Files.Stat(ctx, "/srv/racksail/evil/bin/su")
	if err != nil || info.Mode&(fs.ModeSetuid|fs.ModeSetgid) != 0 || info.Perm() != 0o755 {
		t.Errorf("received file = %+v, %v", info, err)
	}
	device := `{"format":"racksail-sim-send/1","name":"dev"}
{"path":"sda","mode":` + strconv.Itoa(int(fs.ModeDevice|0o666)) + `}
`
	if err := b.Btrfs.Receive(ctx, "/srv/racksail", strings.NewReader(device), nil); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a device node: %v", err)
	}
	if _, err := b.Files.Stat(ctx, "/srv/racksail/dev"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("a refused stream leaves nothing: %v", err)
	}
}

func TestFirewallAndNetwork(t *testing.T) {
	ctx := context.Background()
	m, b := newMachine(t)
	if err := b.Firewall.Check(ctx, []byte("table inet filter { }")); err == nil {
		t.Error("a ruleset touching foreign tables must be rejected")
	}
	ruleset := []byte("table inet racksail {\n  set bans {\n    type ipv4_addr\n    flags timeout\n  }\n  chain input {\n    type filter hook input priority 0; policy drop;\n  }\n}\n")
	if err := b.Firewall.Apply(ctx, ruleset); err != nil {
		t.Fatal(err)
	}
	bans := system.SetRef{Family: "inet", Table: "racksail", Set: "bans"}
	if err := b.Firewall.AddElements(ctx, bans, system.SetElement{Value: "198.51.100.7", Timeout: time.Hour}, system.SetElement{Value: "192.0.2.0/24"}); err != nil {
		t.Fatal(err)
	}
	elems, _ := b.Firewall.Elements(ctx, bans)
	if len(elems) != 2 {
		t.Errorf("elements = %+v", elems)
	}
	if err := b.Firewall.AddElements(ctx, system.SetRef{Family: "inet", Table: "racksail", Set: "missing"}, system.SetElement{Value: "192.0.2.1"}); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("unknown set: %v", err)
	}
	if err := b.Network.ApplyConfig(ctx, map[string][]byte{"10-other.network": nil}); err == nil {
		t.Error("files Racksail doesn't own must be refused")
	}
	if err := b.Network.ApplyConfig(ctx, map[string][]byte{"50-racksail-enp1s0.network": []byte("[Match]\nName=enp1s0\n")}); err != nil {
		t.Fatal(err)
	}
	cfg, _ := b.Network.Config(ctx)
	if len(cfg) != 1 {
		t.Errorf("config = %v", cfg)
	}
	if err := b.Network.SetHostname(ctx, "web1"); err != nil {
		t.Fatal(err)
	}
	if facts, _ := b.Facts.Facts(ctx); facts.Hostname != "web1" {
		t.Errorf("hostname fact = %q", facts.Hostname)
	}
	if v, _ := b.Sysctl.Get(ctx, "net.core.default_qdisc"); v != "fq_codel" {
		t.Errorf("sysctl = %q", v)
	}
	if err := b.Sysctl.Set(ctx, "net.core.default_qdisc", "fq"); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range m.Calls() {
		if c.Area == "sysctl" && c.Op == "set" && c.Target == "net.core.default_qdisc" {
			found = true
		}
	}
	if !found {
		t.Error("the sysctl call was not recorded")
	}
}

func TestExecAndFailures(t *testing.T) {
	ctx := context.Background()
	m, b := newMachine(t)
	if _, err := b.Exec.Run(ctx, system.Command{Path: "/usr/bin/knotc", Args: []string{"reload"}}); !errors.Is(err, ErrNotSimulated) {
		t.Errorf("unsimulated program: %v", err)
	}
	m.SetProgram("/usr/bin/knotc", func(ctx context.Context, m *Machine, cmd system.Command) (system.Output, error) {
		if len(cmd.Args) > 0 && cmd.Args[0] == "reload" {
			return system.Output{Stdout: []byte("OK\n")}, nil
		}
		return system.Output{Stderr: []byte("unknown command"), ExitCode: 1}, nil
	})
	out, err := b.Exec.Run(ctx, system.Command{Path: "/usr/bin/knotc", Args: []string{"reload"}})
	if err != nil || strings.TrimSpace(string(out.Stdout)) != "OK" {
		t.Errorf("knotc reload = %q, %v", out.Stdout, err)
	}
	_, err = b.Exec.Run(ctx, system.Command{Path: "/usr/bin/knotc", Args: []string{"bogus"}})
	var exitErr *system.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode != 1 {
		t.Errorf("failing program: %v", err)
	}
	if _, err := b.Exec.Run(ctx, system.Command{Path: "knotc"}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("relative program path: %v", err)
	}
	m.SetProgram("/usr/bin/cat", func(ctx context.Context, m *Machine, cmd system.Command) (system.Output, error) {
		return system.Output{Stdout: cmd.Stdin}, nil
	})
	if err := b.Files.WriteFile(ctx, "/root/input.sql", []byte("SELECT 1;\n"), 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	out, err = b.Exec.Run(ctx, system.Command{Path: "/usr/bin/cat", StdinFile: "/root/input.sql", User: "nobody"})
	if err != nil || string(out.Stdout) != "SELECT 1;\n" {
		t.Errorf("standard input from a file = %q, %v", out.Stdout, err)
	}
	if err := b.Files.Symlink(ctx, "/root/input.sql", "/root/link.sql"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Exec.Run(ctx, system.Command{Path: "/usr/bin/cat", StdinFile: "/root/link.sql"}); err == nil {
		t.Error("standard input should never come through a link")
	}
	if _, err := b.Exec.Run(ctx, system.Command{Path: "/usr/bin/cat", Stdin: []byte("x"), StdinFile: "/root/input.sql"}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("standard input given twice: %v", err)
	}

	boom := errors.New("simulated failure")
	m.FailNext("units.start", "ssh.service", boom)
	if err := b.Units.Start(ctx, "ssh.service"); !errors.Is(err, boom) {
		t.Errorf("injected failure: %v", err)
	}
	if err := b.Units.Start(ctx, "ssh.service"); err != nil {
		t.Errorf("the failure should only happen once: %v", err)
	}
}

// A program that Debian keeps in a package isn't there before the package
// is, whether something runs it or a service does.
func TestProgramsComeWithTheirPackages(t *testing.T) {
	ctx := context.Background()
	m, b := newMachine(t)
	const program, unit = "/usr/bin/cwebp", "pictures.service"
	RegisterProgram(program, func(context.Context, *Machine, system.Command) (system.Output, error) {
		return system.Output{Stdout: []byte("done\n")}, nil
	})
	t.Cleanup(func() {
		programsMu.Lock()
		defer programsMu.Unlock()
		delete(programs, program)
	})
	// systemd goes on without a program when the line says it may fail.
	content := []byte("[Service]\nType=oneshot\nExecStartPre=-/usr/bin/optipng in.png\nExecStart=" + program + " in.png -o out.webp\n")
	if err := b.Units.WriteUnit(ctx, unit, content); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Exec.Run(ctx, system.Command{Path: program}); !errors.Is(err, system.ErrNotInstalled) {
		t.Errorf("running it: %v", err)
	}
	if err := b.Units.Start(ctx, unit); !errors.Is(err, system.ErrNotInstalled) {
		t.Errorf("starting its service: %v", err)
	}
	if st, err := b.Units.Status(ctx, unit); err != nil || st.ActiveState != "failed" {
		t.Errorf("its service is %s, %v", st.ActiveState, err)
	}

	if err := b.Packages.Install(ctx, system.PackageRequest{Name: "webp"}); err != nil {
		t.Fatal(err)
	}
	if out, err := b.Exec.Run(ctx, system.Command{Path: program}); err != nil || string(out.Stdout) != "done\n" {
		t.Errorf("once it is installed: %q, %v", out.Stdout, err)
	}
	if err := b.Units.Start(ctx, unit); err != nil {
		t.Errorf("starting its service once it is installed: %v", err)
	}
	if !m.brings("/usr/bin/systemctl") {
		t.Error("a program every server has isn't there")
	}
}

func TestCertificates(t *testing.T) {
	ctx := context.Background()
	_, b := newMachine(t)
	chain, key := selfSigned(t, "mail.example.test")
	if err := b.Certs.Install(ctx, "mail", chain, key, system.Owner{Group: "racksail"}); err != nil {
		t.Fatal(err)
	}
	info, err := b.Certs.Get(ctx, "mail")
	if err != nil || len(info.DNSNames) != 1 || info.DNSNames[0] != "mail.example.test" {
		t.Errorf("cert = %+v, %v", info, err)
	}
	keyInfo, _ := b.Files.Stat(ctx, "/etc/racksail/certs/mail/privkey.pem")
	if keyInfo.Perm() != 0o640 || keyInfo.Group != "racksail" {
		t.Errorf("key file = %+v", keyInfo)
	}
	otherChain, _ := selfSigned(t, "other.test")
	if err := b.Certs.Install(ctx, "bad", otherChain, key, system.Owner{}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("mismatched key: %v", err)
	}
	all, _ := b.Certs.List(ctx)
	if len(all) != 1 {
		t.Errorf("list = %+v", all)
	}
}

func selfSigned(t *testing.T, name string) ([]byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

// A package's state directories outlive removing it, as Debian keeps a
// package's data until it is purged, and purging takes them with what
// they hold.
func TestPackageStateGoesWithAPurge(t *testing.T) {
	ctx := context.Background()
	RegisterPackage("racksail-test-state", PackageInfo{
		Version: "1.0-1", Users: []PackageUser{{Name: "teststate"}}, Dirs: []string{"/etc/teststate"}, State: []string{"/var/lib/teststate"},
	})
	_, b := newMachine(t)
	install := func() {
		t.Helper()
		if err := b.Packages.Install(ctx, system.PackageRequest{Name: "racksail-test-state"}); err != nil {
			t.Fatal(err)
		}
	}
	install()
	if info, err := b.Files.Stat(ctx, "/var/lib/teststate"); err != nil || !info.IsDir() {
		t.Fatalf("the package's state directory: %+v %v", info, err)
	}
	if err := b.Files.WriteFile(ctx, "/var/lib/teststate/db", []byte("kept"), 0o600, system.Owner{User: "teststate", Group: "teststate"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Packages.Remove(ctx, false, "racksail-test-state"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Files.Stat(ctx, "/var/lib/teststate/db"); err != nil {
		t.Errorf("removing the package took its data: %v", err)
	}
	install()
	if err := b.Packages.Remove(ctx, true, "racksail-test-state"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/var/lib/teststate/db", "/var/lib/teststate", "/etc/teststate"} {
		if _, err := b.Files.Stat(ctx, p); !errors.Is(err, system.ErrNotFound) {
			t.Errorf("%s stays after the purge: %v", p, err)
		}
	}
}

// The simulated archive has the packages Debian 13 has for the machine's
// architecture and no others, as apt would find, except for those another
// repository the machine has provides.
func TestPackagesDebianLacks(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		arch, name string
		has        bool
	}{
		{"amd64", "gdisk", true},
		{"arm64", "gdisk", true},
		{"amd64", "wsdd", false},
		{"arm64", "wsdd", false},
		{"amd64", "grub-efi-arm64", false},
		{"arm64", "grub-efi-arm64", true},
	} {
		b := New(Options{Arch: tc.arch}).Backend()
		_, candidates := b.Packages.Candidates(ctx, tc.name)
		install := b.Packages.Install(ctx, system.PackageRequest{Name: tc.name})
		installed, err := b.Packages.Installed(ctx, tc.name)
		if err != nil {
			t.Fatal(err)
		}
		if tc.has {
			if candidates != nil || install != nil || len(installed) != 1 {
				t.Errorf("%s on %s: candidates %v, install %v, installed %v", tc.name, tc.arch, candidates, install, installed)
			}
			continue
		}
		for _, err := range []error{candidates, install} {
			if !errors.Is(err, system.ErrNotFound) || !strings.Contains(err.Error(), "package "+tc.name+" has no installation candidate") {
				t.Errorf("%s on %s: %v", tc.name, tc.arch, err)
			}
		}
		if len(installed) != 0 {
			t.Errorf("%s was installed on %s", tc.name, tc.arch)
		}
	}
}
