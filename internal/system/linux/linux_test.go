package linux

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// fakeRunner records commands and answers them from a handler.
type fakeRunner struct {
	mu      sync.Mutex
	calls   []system.Command
	handler func(cmd system.Command) (system.Output, error)
	// stdin is what the last streamed program read.
	stdin []byte
}

func (f *fakeRunner) Run(ctx context.Context, cmd system.Command) (system.Output, error) {
	if err := cmd.Validate(); err != nil {
		return system.Output{}, err
	}
	f.mu.Lock()
	f.calls = append(f.calls, cmd)
	f.mu.Unlock()
	if f.handler == nil {
		return system.Output{}, nil
	}
	return f.handler(cmd)
}

func (f *fakeRunner) Stream(ctx context.Context, cmd system.Command, in io.Reader, out io.Writer) error {
	f.mu.Lock()
	f.calls = append(f.calls, cmd)
	f.mu.Unlock()
	if in == nil {
		return nil
	}
	// The program reads all it is given, as btrfs receive does, and fails
	// when its input breaks off.
	data, err := io.ReadAll(in)
	f.mu.Lock()
	f.stdin = data
	f.mu.Unlock()
	if err != nil {
		return &system.ExitError{Program: cmd.Path, ExitCode: 1, Stderr: "ERROR: short read from stream"}
	}
	return nil
}

func (f *fakeRunner) argv() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		out = append(out, strings.Join(append([]string{c.Path}, c.Args...), " "))
	}
	return out
}

// fakeSystemd records unit operations.
type fakeSystemd struct {
	ops   []string
	props map[string]map[string]any
}

func (f *fakeSystemd) DaemonReload(ctx context.Context) error {
	f.ops = append(f.ops, "daemon-reload")
	return nil
}
func (f *fakeSystemd) Start(ctx context.Context, n string) error   { return f.op("start", n) }
func (f *fakeSystemd) Stop(ctx context.Context, n string) error    { return f.op("stop", n) }
func (f *fakeSystemd) Restart(ctx context.Context, n string) error { return f.op("restart", n) }
func (f *fakeSystemd) Reload(ctx context.Context, n string) error  { return f.op("reload", n) }
func (f *fakeSystemd) Enable(ctx context.Context, n []string) error {
	return f.op("enable", strings.Join(n, ","))
}
func (f *fakeSystemd) Disable(ctx context.Context, n []string) error {
	return f.op("disable", strings.Join(n, ","))
}
func (f *fakeSystemd) Properties(ctx context.Context, n string) (map[string]any, error) {
	if p, ok := f.props[n]; ok {
		return p, nil
	}
	return map[string]any{"LoadState": "not-found", "ActiveState": "inactive", "SubState": "dead"}, nil
}
func (f *fakeSystemd) List(ctx context.Context, patterns []string) ([]string, error) {
	var out []string
	for n := range f.props {
		for _, p := range patterns {
			if ok, _ := filepath.Match(p, n); ok {
				out = append(out, n)
			}
		}
	}
	return out, nil
}
func (f *fakeSystemd) Kill(ctx context.Context, n string, sig int32) error {
	return f.op("kill", fmt.Sprintf("%s:%d", n, sig))
}
func (f *fakeSystemd) ResetFailed(ctx context.Context, n string) error {
	return f.op("reset-failed", n)
}
func (f *fakeSystemd) Freeze(ctx context.Context, n string) error {
	return f.op("freeze", n)
}
func (f *fakeSystemd) Thaw(ctx context.Context, n string) error {
	return f.op("thaw", n)
}
func (f *fakeSystemd) op(verb, name string) error {
	f.ops = append(f.ops, verb+" "+name)
	return nil
}

// testRoot builds a machine root whose account files map both root and
// "tester" to the user running the tests, so ownership changes need no
// privileges.
func testRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	uid, gid := os.Getuid(), os.Getgid()
	write(t, root, "/etc/passwd", fmt.Sprintf("root:x:%d:%d:root:/root:/bin/bash\ntester:x:%d:%d:Tester,,,:/home/tester:/bin/bash\nblog:x:20001:20001::/srv/racksail/accounts/blog:/usr/sbin/nologin\n", uid, gid, uid, gid))
	write(t, root, "/etc/group", fmt.Sprintf("root:x:%d:\ntesters:x:%d:\nusers:x:100:blog,tester\nblog:x:20001:\n", gid, gid))
	for _, dir := range []string{"etc/systemd/system", "etc/systemd/network"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(t, root, "/etc/shadow", "root:*:19000:0:99999:7:::\ntester:$y$hash:19000::::::\nblog:!:19000::::::\n")
	write(t, root, "/etc/subuid", "blog:1065536:65536\n")
	return root
}

func write(t *testing.T, root, p, content string) {
	t.Helper()
	full := filepath.Join(root, p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newTestBackend(t *testing.T, handler func(system.Command) (system.Output, error)) (*system.Backend, *fakeRunner, *fakeSystemd, string) {
	t.Helper()
	root := testRoot(t)
	runner := &fakeRunner{handler: handler}
	sd := &fakeSystemd{props: map[string]map[string]any{}}
	b := NewWith(Options{Root: root, Runner: runner, Systemd: sd})
	if err := b.Check(); err != nil {
		t.Fatal(err)
	}
	return b, runner, sd, root
}

func TestAccounts(t *testing.T) {
	ctx := context.Background()
	b, runner, _, _ := newTestBackend(t, nil)
	blog, err := b.Users.LookupUser(ctx, "blog")
	if err != nil {
		t.Fatal(err)
	}
	if !blog.Locked || blog.SubIDs == nil || blog.SubIDs.Start != 1065536 || !slices.Contains(blog.Groups, "users") || blog.System {
		t.Errorf("blog = %+v", blog)
	}
	tester, _ := b.Users.LookupUser(ctx, "tester")
	if tester.Comment != "Tester,,," || tester.Locked {
		t.Errorf("tester = %+v", tester)
	}
	if _, err := b.Users.LookupUser(ctx, "nobody-here"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("missing user: %v", err)
	}

	err = b.Users.CreateUser(ctx, system.User{Name: "shop", UID: 20002, Home: "/srv/racksail/accounts/shop", SubIDs: &system.IDRange{Start: 1131072, Count: 65536}})
	if err != nil {
		t.Fatal(err)
	}
	blog.Locked = false
	blog.SubIDs = &system.IDRange{Start: 2000000, Count: 65536}
	blog.Groups = nil
	if err := b.Users.UpdateUser(ctx, blog); err != nil {
		t.Fatal(err)
	}
	if err := b.Users.CreateUser(ctx, system.User{Name: "--evil"}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a name that looks like an option must be refused: %v", err)
	}
	// userdel never removes the home, which it would do as root through any
	// link in it; the agent removes homes itself.
	if err := b.Users.DeleteUser(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/usr/sbin/useradd --no-create-home --shell /usr/sbin/nologin -K SUB_UID_COUNT=0 -K SUB_GID_COUNT=0 --home-dir /srv/racksail/accounts/shop --uid 20002 --user-group -- shop",
		"/usr/sbin/usermod --add-subuids 1131072-1196607 --add-subgids 1131072-1196607 -- shop",
		"/usr/sbin/usermod --shell /usr/sbin/nologin --comment  --groups  --unlock --del-subuids 1065536-1131071 --del-subgids 1065536-1131071 --add-subuids 2000000-2065535 --add-subgids 2000000-2065535 -- blog",
		"/usr/sbin/userdel -- shop",
	}
	if got := runner.argv(); !slices.Equal(got, want) {
		t.Errorf("commands:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A user's description reads back as it was written. Cut at its first
// comma, "Acme, Inc." would never match what Racksail wants, and every
// reconcile would find the user changed and write it again.
func TestDescriptionsReadBackWhole(t *testing.T) {
	b, _, _, root := newTestBackend(t, nil)
	const comment = "Racksail account Acme, Inc."
	write(t, root, "/etc/passwd", "acme:x:20002:20002:"+comment+":/srv/racksail/accounts/acme:/usr/sbin/nologin\n")
	if u, err := b.Users.LookupUser(context.Background(), "acme"); err != nil || u.Comment != comment {
		t.Errorf("acme = %+v, %v", u, err)
	}
}

func TestFilesAdapter(t *testing.T) {
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, nil)
	f := b.Files
	me := system.Owner{User: "tester", Group: "testers"}
	if err := f.Mkdir(ctx, "/srv", 0o755, me); err != nil {
		t.Fatal(err)
	}
	if err := f.Mkdir(ctx, "/srv", 0o755, me); !errors.Is(err, system.ErrExists) {
		t.Errorf("second mkdir: %v", err)
	}
	if err := f.WriteFile(ctx, "/srv/site.conf", []byte("v1"), 0o640, me); err != nil {
		t.Fatal(err)
	}
	if err := f.WriteFile(ctx, "/srv/site.conf", []byte("v2"), 0o600, me); err != nil {
		t.Fatal(err)
	}
	info, err := f.Stat(ctx, "/srv/site.conf")
	if err != nil || info.Size != 2 || info.Perm() != 0o600 || info.UID != os.Getuid() || info.Owner == "" {
		t.Errorf("stat = %+v, %v", info, err)
	}
	data, _ := f.ReadFile(ctx, "/srv/site.conf", 0)
	if string(data) != "v2" {
		t.Errorf("content = %q", data)
	}
	if _, err := f.ReadFile(ctx, "/srv/site.conf", 1); !errors.Is(err, system.ErrTooLarge) {
		t.Errorf("limit: %v", err)
	}
	if err := f.Symlink(ctx, "site.conf", "/srv/link"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ReadFile(ctx, "/srv/link", 0); err == nil {
		t.Error("reading through a final symbolic link must fail")
	}
	if info, _ := f.Stat(ctx, "/srv/link"); !info.IsSymlink() || info.Target != "site.conf" {
		t.Errorf("symlink stat = %+v", info)
	}
	if err := f.Chmod(ctx, "/srv/link", 0o777); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("chmod through a symlink: %v", err)
	}
	entries, _ := f.ReadDir(ctx, "/srv")
	if len(entries) != 2 {
		t.Errorf("entries = %+v", entries)
	}
	if err := f.Remove(ctx, "/srv"); !errors.Is(err, system.ErrNotEmpty) {
		t.Errorf("removing a non-empty dir: %v", err)
	}
	if err := f.WriteFile(ctx, "/srv/x", nil, 0o644, system.Owner{User: "ghost"}); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("unknown owner: %v", err)
	}
	if err := f.WriteFile(ctx, "/srv/../etc/passwd", nil, 0o644, me); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("unclean path: %v", err)
	}
	leftovers, _ := filepath.Glob(filepath.Join(root, "srv", ".racksail-*"))
	if len(leftovers) != 0 {
		t.Errorf("temporary files left behind: %v", leftovers)
	}
}

func TestUnitsAdapter(t *testing.T) {
	ctx := context.Background()
	b, runner, sd, root := newTestBackend(t, nil)
	sd.props["racksail-site-blog.service"] = map[string]any{
		"Description": "Blog", "LoadState": "loaded", "ActiveState": "active", "SubState": "running",
		"UnitFileState": "enabled", "MainPID": uint32(4242), "MemoryCurrent": uint64(32 << 20),
		"CPUUsageNSec": uint64(1_500_000_000), "TasksCurrent": uint64(3), "NRestarts": uint32(1),
		"ActiveEnterTimestamp": uint64(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMicro()), "Slice": "racksail-accounts-blog.slice",
		"ExecMainExitTimestamp": uint64(0),
	}
	finished := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	sd.props["racksail-snapraid-media-sync.service"] = map[string]any{
		"LoadState": "loaded", "ActiveState": "inactive", "SubState": "dead", "ExecMainExitTimestamp": uint64(finished.UnixMicro()), "ExecMainStatus": int32(75),
	}
	if st, err := b.Units.Status(ctx, "racksail-snapraid-media-sync.service"); err != nil || !st.FinishedAt.Equal(finished) || st.ExitStatus != 75 {
		t.Errorf("a run that ended = %+v, %v", st, err)
	}
	delete(sd.props, "racksail-snapraid-media-sync.service")
	if err := b.Units.WriteUnit(ctx, "racksail-site-blog.service", []byte("[Service]\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "etc/systemd/system/racksail-site-blog.service")); err != nil {
		t.Errorf("unit file not written: %v", err)
	}
	if err := b.Units.WriteDropIn(ctx, "php8.4-fpm.service", "50-racksail", []byte("[Service]\nLimitNOFILE=65536\n")); err != nil {
		t.Fatal(err)
	}
	// Someone's own drop-in keeps the directory, which goes with the last.
	dropIns := filepath.Join(root, "etc/systemd/system/php8.4-fpm.service.d")
	if err := os.WriteFile(filepath.Join(dropIns, "own.conf"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := b.Units.RemoveDropIn(ctx, "php8.4-fpm.service", "50-racksail"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dropIns, "own.conf")); err != nil {
		t.Errorf("someone's own drop-in went too: %v", err)
	}
	if err := b.Units.RemoveDropIn(ctx, "php8.4-fpm.service", "own"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dropIns); !os.IsNotExist(err) {
		t.Errorf("an empty directory of drop-ins stays: %v", err)
	}
	st, err := b.Units.Status(ctx, "racksail-site-blog.service")
	if err != nil || !st.Active() || st.MainPID != 4242 || st.MemoryBytes != 32<<20 || st.CPUTime != 1500*time.Millisecond || st.ActiveSince.Year() != 2026 ||
		!st.FinishedAt.IsZero() || !st.InSlice("racksail-accounts-blog.slice") {
		t.Errorf("status = %+v, %v", st, err)
	}
	list, _ := b.Units.List(ctx, "racksail-*")
	if len(list) != 1 {
		t.Errorf("list = %+v", list)
	}
	if err := b.Units.Kill(ctx, "racksail-site-blog.service", system.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	if err := b.Units.Start(ctx, "../evil.service"); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("bad unit name: %v", err)
	}
	if !slices.Contains(sd.ops, "kill racksail-site-blog.service:10") {
		t.Errorf("USR1 should be signal 10 on Linux: %v", sd.ops)
	}
	// Units are managed through systemd's D-Bus API alone.
	if got := runner.argv(); len(got) != 0 {
		t.Errorf("commands = %v", got)
	}
}

// Freezing goes to systemd's FreezeUnit and ThawUnit, and the status of a
// running unit says whether its processes are frozen.
func TestUnitsFreeze(t *testing.T) {
	ctx := context.Background()
	b, _, sd, _ := newTestBackend(t, nil)
	sd.props["racksail-accounts-acme.slice"] = map[string]any{
		"LoadState": "loaded", "ActiveState": "active", "SubState": "active", "FreezerState": "frozen",
	}
	sd.props["racksail-accounts-idle.slice"] = map[string]any{
		"LoadState": "loaded", "ActiveState": "inactive", "SubState": "dead", "FreezerState": "running",
	}
	if err := b.Units.Freeze(ctx, "racksail-accounts-acme.slice"); err != nil {
		t.Fatal(err)
	}
	if err := b.Units.Thaw(ctx, "racksail-accounts-acme.slice"); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(sd.ops, "freeze racksail-accounts-acme.slice") || !slices.Contains(sd.ops, "thaw racksail-accounts-acme.slice") {
		t.Errorf("ops = %v", sd.ops)
	}
	if err := b.Units.Freeze(ctx, "../evil.slice"); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("bad unit name: %v", err)
	}
	st, err := b.Units.Status(ctx, "racksail-accounts-acme.slice")
	if err != nil || !st.Frozen() {
		t.Errorf("status = %+v, %v", st, err)
	}
	// A unit that doesn't run has nothing frozen, whatever systemd says.
	if st, _ := b.Units.Status(ctx, "racksail-accounts-idle.slice"); st.FreezerState != "" || st.Frozen() {
		t.Errorf("status of an inactive unit = %+v", st)
	}
}

// Removing a unit takes its drop-ins with it, those systemctl set-property
// wrote under system.control included, as earlier versions had it set an
// account slice's limits, so a unit of the same name made later starts
// without the limits of this one.
func TestRemovingAUnitTakesItsDropIns(t *testing.T) {
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, nil)
	const slice = "racksail-accounts-blog.slice"
	write(t, root, "/etc/systemd/system/"+slice, "[Slice]\nMemoryMax=512M\n")
	write(t, root, "/etc/systemd/system/"+slice+".d/racksail-limits.conf", "[Slice]\nMemoryMax=1G\n")
	write(t, root, "/etc/systemd/system.control/"+slice+".d/50-MemoryMax.conf", "[Slice]\nMemoryMax=2G\n")
	write(t, root, "/run/systemd/system.control/"+slice+".d/50-CPUWeight.conf", "[Slice]\nCPUWeight=10\n")
	// Removing the unit takes the drop-ins set-property wrote with it, so a
	// unit of the same name made later starts without its limits.
	if err := b.Units.RemoveUnit(ctx, slice); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"etc/systemd/system", "etc/systemd/system.control", "run/systemd/system.control"} {
		if _, err := os.Stat(filepath.Join(root, dir, slice+".d")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s/%s.d is still there: %v", dir, slice, err)
		}
	}
}

func TestPackagesParsing(t *testing.T) {
	installed := parseDpkgQuery([]byte("knot\t3.4.7-1\tamd64\t4096\tinstalled\nold\t1.0\tamd64\t10\tconfig-files\n"))
	if len(installed) != 1 || installed[0].InstalledBytes != 4096*1024 {
		t.Errorf("dpkg-query = %+v", installed)
	}
	inst := parseInst([]byte("NOTE: simulation\nInst php8.4-common (8.4.13-1+0~20251002 Sury:packages.sury.org [amd64])\nInst libc6 [2.41-11] (2.41-12 Debian:13.1/stable [arm64]) []\nConf php8.4-common (8.4.13-1)\n"))
	if len(inst) != 2 || inst[0].Origin != "Sury:packages.sury.org" || inst[1].Version != "2.41-12" || inst[1].Arch != "arm64" {
		t.Errorf("inst = %+v", inst)
	}
	sizes := parseAptShow([]byte("Package: knot\nVersion: 3.4.7-1\nInstalled-Size: 4000\nSize: 1048576\nDescription: dns\n\nPackage: unbound\nSize: 900\n"))
	if sizes["knot"].DownloadBytes != 1048576 || sizes["knot"].InstalledBytes != 4000*1024 || sizes["unbound"].DownloadBytes != 900 {
		t.Errorf("sizes = %+v", sizes)
	}
}

func TestPackagesCommands(t *testing.T) {
	ctx := context.Background()
	b, runner, _, root := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		if cmd.Path == progDpkgQuery {
			return system.Output{Stdout: []byte("knot\t3.4.7-1\tamd64\t10\tinstalled\n"), ExitCode: 1}, &system.ExitError{Program: cmd.Path, ExitCode: 1}
		}
		return system.Output{}, nil
	})
	got, err := b.Packages.Installed(ctx, "knot", "unknown-pkg")
	if err != nil || len(got) != 1 {
		t.Errorf("installed = %+v, %v", got, err)
	}
	if err := b.Packages.Install(ctx, system.PackageRequest{Name: "knot"}, system.PackageRequest{Name: "unbound", Version: "1.22.0-2"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Packages.Install(ctx, system.PackageRequest{Name: "-oAPT::Evil=1"}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("option-like package names must be refused: %v", err)
	}
	src := system.AptSource{
		Name: "pgdg", URIs: []string{"https://apt.postgresql.org/pub/repos/apt"}, Suites: []string{"trixie-pgdg"}, Components: []string{"main"},
		Key: []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----\nk\n-----END PGP PUBLIC KEY BLOCK-----\n"), Packages: []string{"postgresql-*"},
	}
	if err := b.Packages.AddSource(ctx, src); err != nil {
		t.Fatal(err)
	}
	if names, _ := b.Packages.Sources(ctx); !slices.Equal(names, []string{"pgdg"}) {
		t.Errorf("sources = %v", names)
	}
	if _, err := os.Stat(filepath.Join(root, "etc/apt/keyrings/racksail-pgdg.asc")); err != nil {
		t.Error(err)
	}
	if err := b.Packages.RemoveSource(ctx, "pgdg"); err != nil {
		t.Fatal(err)
	}
	argv := runner.argv()
	if !slices.Contains(argv, "/usr/bin/apt-get install -y -q --no-install-recommends -o DPkg::Lock::Timeout=300 -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold -- knot unbound=1.22.0-2") {
		t.Errorf("install command missing from %v", argv)
	}
}

// apt gives up at once when another one downloads the package lists, so the
// adapter asks again until that one is done, for a while.
func TestPackageListsInUse(t *testing.T) {
	inUse := &system.ExitError{Program: progAptGet, ExitCode: 100, Stderr: "E: Could not get lock /var/lib/apt/lists/lock. It is held by process 1138 (apt-get)\nE: Unable to lock directory /var/lib/apt/lists/"}
	offline := &system.ExitError{Program: progAptGet, ExitCode: 100, Stderr: "E: Some index files failed to download."}
	for name, tt := range map[string]struct {
		answers []error
		want    error
		calls   int
	}{
		"another apt is done soon":  {[]error{inUse, inUse, nil}, nil, 3},
		"another apt never is":      {[]error{inUse}, inUse, 152},
		"the mirror can't be found": {[]error{offline}, offline, 1},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var calls int
				b, _, _, _ := newTestBackend(t, func(system.Command) (system.Output, error) {
					err := tt.answers[min(calls, len(tt.answers)-1)]
					calls++
					return system.Output{}, err
				})
				if err := b.Packages.UpdateIndex(t.Context()); !errors.Is(err, tt.want) || (err == nil) != (tt.want == nil) {
					t.Errorf("the update ended with %v, want %v", err, tt.want)
				}
				if calls != tt.calls {
					t.Errorf("apt ran %d times, want %d", calls, tt.calls)
				}
			})
		})
	}
}

// On a server that runs from a USB stick, ZFS's module is part of the image,
// and dpkg knows nothing of the package it was compiled from.
func TestZFSOfTheImageIsInstalled(t *testing.T) {
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		return system.Output{Stdout: []byte("zfsutils-linux\t2.3.9-0+deb13u1\tamd64\t10\tinstalled\n"), ExitCode: 1}, &system.ExitError{Program: cmd.Path, ExitCode: 1}
	})
	installed := func(names ...string) string {
		t.Helper()
		pkgs, err := b.Packages.Installed(ctx, names...)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, p := range pkgs {
			out = append(out, p.Name+" "+p.Version)
		}
		return strings.Join(out, ", ")
	}
	if got := installed("zfs-dkms", "zfsutils-linux"); got != "zfsutils-linux 2.3.9-0+deb13u1" {
		t.Errorf("without a module these are installed: %s", got)
	}
	marker := filepath.Join(root, system.StickZFSFile)
	if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("2.3.9-0+deb13u1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := installed("zfs-dkms", "zfsutils-linux"); got != "zfsutils-linux 2.3.9-0+deb13u1, zfs-dkms 2.3.9-0+deb13u1" {
		t.Errorf("with a module in the image these are installed: %s", got)
	}
	if got := installed("zfsutils-linux"); got != "zfsutils-linux 2.3.9-0+deb13u1" {
		t.Errorf("asked for one package, these are installed: %s", got)
	}
}

// What apt says when its package lists have no such package or version, or
// name a file the mirror no longer has, counts as not found; its other
// failures don't.
func TestPackagesTheListsLack(t *testing.T) {
	ctx := context.Background()
	unfetched := "\nE: Unable to fetch some archives, maybe run apt-get update or try with --fix-missing?\n"
	stderr := map[string]string{
		"nftables":       "E: Unable to locate package nftables\n",
		"knot":           "Package knot is not available, but is referred to by another package.\nE: Package 'knot' has no installation candidate\n",
		"knot=3.4.7-1":   "E: Version '3.4.7-1' for 'knot' was not found\n",
		"unbound":        "E: Failed to fetch http://deb.debian.org/debian/pool/main/u/unbound/unbound_1.22.0-2_amd64.deb  404  Not Found [IP: 151.101.2.132 80]" + unfetched,
		"bind9":          "E: Failed to fetch http://deb.debian.org/debian/pool/main/b/bind9/bind9_9.20.9-1_amd64.deb  Temporary failure resolving 'deb.debian.org'" + unfetched,
		"postfix":        "E: Sub-process /usr/bin/dpkg returned an error code (1)\n",
		"postfix=3.10.1": "",
	}
	b, _, _, _ := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		return system.Output{ExitCode: 100}, &system.ExitError{Program: cmd.Path, ExitCode: 100, Stderr: stderr[cmd.Args[len(cmd.Args)-1]]}
	})
	for arg, lacking := range map[string]bool{"nftables": true, "knot": true, "knot=3.4.7-1": true, "unbound": true, "bind9": false, "postfix": false, "postfix=3.10.1": false} {
		name, version, _ := strings.Cut(arg, "=")
		err := b.Packages.Install(ctx, system.PackageRequest{Name: name, Version: version})
		if err == nil || errors.Is(err, system.ErrNotFound) != lacking {
			t.Errorf("installing %s: %v", arg, err)
		}
	}
	if _, err := b.Packages.Candidates(ctx, "nftables"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("resolving a package the lists lack: %v", err)
	}
}

func tarGz(t *testing.T, files map[string]string, links map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, name := range names {
		body := files[name]
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(body))
	}
	for name, target := range links {
		if err := tw.WriteHeader(&tar.Header{Name: name, Linkname: target, Typeflag: tar.TypeSymlink}); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func TestInstallArchive(t *testing.T) {
	ctx := context.Background()
	good := tarGz(t, map[string]string{"node-v22/bin/node": "ELF", "node-v22/lib/x.js": "js"}, map[string]string{"node-v22/bin/npm": "../lib/x.js"})
	evil := tarGz(t, map[string]string{"node-v22/../../escape": "x"}, nil)
	badLink := tarGz(t, map[string]string{"node-v22/a": "x"}, map[string]string{"node-v22/link": "/etc/shadow"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/good.tar.gz":
			w.Write(good)
		case "/evil.tar.gz":
			w.Write(evil)
		case "/badlink.tar.gz":
			w.Write(badLink)
		}
	}))
	defer srv.Close()
	root := testRoot(t)
	sum := func(data []byte) string { s := sha256.Sum256(data); return hex.EncodeToString(s[:]) }
	// Archives must come over https, so a TLS server stands in for the vendor.
	tls := httptest.NewTLSServer(srv.Config.Handler)
	defer tls.Close()
	b := NewWith(Options{Root: root, Runner: &fakeRunner{}, Systemd: &fakeSystemd{}, HTTP: tls.Client()})

	a := system.Archive{URL: tls.URL + "/good.tar.gz", SHA256: sum(good), Size: int64(len(good)), Format: "tar.gz", Dest: "/opt/racksail/runtimes/node/22.0.0", StripComponents: 1}
	if err := b.Packages.InstallArchive(ctx, a); err != nil {
		t.Fatal(err)
	}
	node, err := os.ReadFile(filepath.Join(root, "opt/racksail/runtimes/node/22.0.0/bin/node"))
	if err != nil || string(node) != "ELF" {
		t.Errorf("unpacked node = %q, %v", node, err)
	}
	if target, _ := os.Readlink(filepath.Join(root, "opt/racksail/runtimes/node/22.0.0/bin/npm")); target != "../lib/x.js" {
		t.Errorf("npm link = %q", target)
	}

	wrongSum := a
	wrongSum.Dest = "/opt/racksail/runtimes/node/22.0.1"
	wrongSum.SHA256 = strings.Repeat("0", 64)
	if err := b.Packages.InstallArchive(ctx, wrongSum); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("checksum mismatch: %v", err)
	}
	tooBig := a
	tooBig.Dest = "/opt/racksail/runtimes/node/22.0.2"
	tooBig.Size = 10
	if err := b.Packages.InstallArchive(ctx, tooBig); !errors.Is(err, system.ErrTooLarge) {
		t.Errorf("size limit: %v", err)
	}
	for _, tc := range []struct {
		name string
		data []byte
	}{{"evil", evil}, {"badlink", badLink}} {
		bad := system.Archive{URL: tls.URL + "/" + tc.name + ".tar.gz", SHA256: sum(tc.data), Size: int64(len(tc.data)), Format: "tar.gz", Dest: "/opt/racksail/runtimes/x/" + tc.name}
		if err := b.Packages.InstallArchive(ctx, bad); !errors.Is(err, system.ErrInvalid) {
			t.Errorf("%s archive: %v", tc.name, err)
		}
		if _, err := os.Stat(filepath.Join(root, "opt/racksail/runtimes/x", tc.name)); err == nil {
			t.Errorf("%s archive left a destination behind", tc.name)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "escape")); err == nil {
		t.Error("an archive escaped its destination")
	}
}

// answers is a server that gives one answer after the other, and then the
// last of them for good: a status, or the file with the status 200.
type answers struct {
	statuses []int
	file     string
	asked    int
}

func (a *answers) RoundTrip(req *http.Request) (*http.Response, error) {
	status := a.statuses[min(a.asked, len(a.statuses)-1)]
	a.asked++
	body := http.StatusText(status)
	if status == http.StatusOK {
		body = a.file
	}
	return &http.Response{Status: fmt.Sprint(status, " ", http.StatusText(status)), StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

// A file to install is asked for again when its server can't answer just
// now, but not when the server says that it hasn't got it.
func TestInstallArchiveAsksAFailingServerAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		statuses []int
		asked    int
		err      string
	}{
		"now and then": {[]int{500, 200}, 2, ""},
		"twice":        {[]int{503, 500, 200}, 3, ""},
		"for good":     {[]int{500}, 3, "500 Internal Server Error"},
		"not there":    {[]int{404, 200}, 1, "404 Not Found"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				srv := &answers{statuses: tc.statuses, file: "<?php"}
				root := testRoot(t)
				b := NewWith(Options{Root: root, Runner: &fakeRunner{}, Systemd: &fakeSystemd{}, HTTP: &http.Client{Transport: srv}})
				sum := sha256.Sum256([]byte(srv.file))
				err := b.Packages.InstallArchive(t.Context(), system.Archive{
					URL: "https://vendor.example/tool.phar", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(srv.file)),
					Format: system.FormatFile, Dest: "/opt/racksail/runtimes/tool/1.0.0",
				})
				if (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
					t.Errorf("installing gave %v, want %q", err, tc.err)
				}
				if srv.asked != tc.asked {
					t.Errorf("the server was asked %d times, want %d", srv.asked, tc.asked)
				}
				if _, err := os.Stat(filepath.Join(root, "opt/racksail/runtimes/tool/1.0.0/tool.phar")); (err == nil) != (tc.err == "") {
					t.Errorf("the installed file: %v", err)
				}
			})
		})
	}
}

// A program published as one file compressed with bzip2, as restic's
// builds are, is decompressed and installed as a program.
func TestInstallCompressedProgram(t *testing.T) {
	ctx := context.Background()
	program, _ := hex.DecodeString("425a683931415926535936ea3b91000001d5800010400003041e241e00200022086d268794298000aa9c802f9d2b5252f8bb9229c28481b751dc88")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tool_1.0.0_linux_amd64.bz2":
			w.Write(program)
		case "/plain.bz2":
			w.Write([]byte("not bzip2"))
		}
	}))
	defer srv.Close()
	root := testRoot(t)
	b := NewWith(Options{Root: root, Runner: &fakeRunner{}, Systemd: &fakeSystemd{}, HTTP: srv.Client()})
	sum := func(data []byte) string { s := sha256.Sum256(data); return hex.EncodeToString(s[:]) }
	a := system.Archive{URL: srv.URL + "/tool_1.0.0_linux_amd64.bz2", SHA256: sum(program), Size: int64(len(program)),
		Format: system.FormatFileBzip2, Executable: true, Dest: "/opt/racksail/runtimes/tool/1.0.0"}
	if err := b.Packages.InstallArchive(ctx, a); err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(root, "opt/racksail/runtimes/tool/1.0.0/tool_1.0.0_linux_amd64")
	data, err := os.ReadFile(installed)
	if err != nil || string(data) != "ELF restic build\n" {
		t.Errorf("installed = %q, %v", data, err)
	}
	if info, err := os.Stat(installed); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("the program's mode = %v, %v", info.Mode().Perm(), err)
	}
	bad := system.Archive{URL: srv.URL + "/plain.bz2", SHA256: sum([]byte("not bzip2")), Size: 9, Format: system.FormatFileBzip2, File: "plain", Dest: "/opt/racksail/runtimes/tool/1.0.1"}
	if err := b.Packages.InstallArchive(ctx, bad); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a download that isn't bzip2: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "opt/racksail/runtimes/tool/1.0.1")); err == nil {
		t.Error("a download that couldn't be unpacked left its destination behind")
	}
}

// Subvolumes says which of them are snapshots taken when, in the time zone it
// asks btrfs for, whichever the server's is.
func TestSubvolumesSayWhenSnapshotsWereTaken(t *testing.T) {
	b, _, _, root := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		all := "ID 256 gen 40 top level 5 parent_uuid - received_uuid - uuid 11111111-0000-0000-0000-000000000001 path @srv\n" +
			"ID 270 gen 31 top level 5 parent_uuid 11111111-0000-0000-0000-000000000001 received_uuid - uuid 11111111-0000-0000-0000-000000000002 path @snapshots/racksail/update_1/blog 2-0a1b2c3d\n"
		switch args := strings.Join(cmd.Args, " "); args {
		case "subvolume list -q -R -u -- /srv/racksail":
			return system.Output{Stdout: []byte(all)}, nil
		case "subvolume list -r -q -u -- /srv/racksail":
			return system.Output{Stdout: []byte("ID 270 gen 31 top level 5 parent_uuid 11111111-0000-0000-0000-000000000001 uuid 11111111-0000-0000-0000-000000000002 path @snapshots/racksail/update_1/blog 2-0a1b2c3d\n")}, nil
		case "subvolume list -s -- /srv/racksail":
			if !slices.Contains(cmd.Env, "TZ=UTC") {
				t.Errorf("btrfs tells the time in %v", cmd.Env)
			}
			return system.Output{Stdout: []byte("ID 270 gen 31 cgen 31 top level 5 otime 2026-12-22 18:00:07 path @snapshots/racksail/update_1/blog 2-0a1b2c3d\n")}, nil
		default:
			return system.Output{}, fmt.Errorf("unexpected: %s", args)
		}
	})
	write(t, root, "/proc/self/mountinfo", "23 22 0:21 /@srv /srv/racksail rw,noatime shared:2 - btrfs /dev/sda2 rw,subvolid=256,subvol=/@srv\n"+
		"24 22 0:21 /@snapshots /.snapshots rw,noatime shared:3 - btrfs /dev/sda2 rw,subvolid=257,subvol=/@snapshots\n")
	svs, err := b.Btrfs.Subvolumes(t.Context(), "/srv/racksail")
	if err != nil || len(svs) != 2 {
		t.Fatalf("subvolumes = %+v, %v", svs, err)
	}
	if svs[0].Path != "/srv/racksail" || !svs[0].CreatedAt.IsZero() || svs[0].ReadOnly {
		t.Errorf("what holds the sites = %+v", svs[0])
	}
	if want := time.Date(2026, 12, 22, 18, 0, 7, 0, time.UTC); svs[1].Path != "/.snapshots/racksail/update_1/blog 2-0a1b2c3d" || !svs[1].CreatedAt.Equal(want) || !svs[1].ReadOnly {
		t.Errorf("the snapshot = %+v", svs[1])
	}
}

// A mount of all of a Btrfs filesystem shows the subvolume the others are in.
// One of a subvolume or of a folder, as a bind mount is, doesn't.
func TestWhereBtrfsIsMountedFromItsTop(t *testing.T) {
	b, _, _, root := newTestBackend(t, nil)
	write(t, root, "/proc/self/mountinfo", `22 1 0:21 /@ / rw,noatime shared:1 - btrfs /dev/vda3 rw,subvolid=256,subvol=/@
23 22 0:40 / /mnt/racksail/tank rw,noatime shared:2 - btrfs /dev/vdb rw,subvolid=5,subvol=/
24 22 0:40 /photos /srv/racksail/photos rw,noatime shared:2 - btrfs /dev/vdb rw,subvolid=5,subvol=/
25 22 0:41 / /mnt/racksail/old rw,noatime shared:3 - btrfs /dev/vdc rw,subvolid=5,subvol=/
26 25 259:1 / /mnt/racksail/old rw,noatime shared:4 - xfs /dev/vdd rw
27 22 259:2 / /mnt/racksail/films rw,noatime shared:5 - xfs /dev/vde rw
`)
	for mount, want := range map[string]bool{
		"/": false, "/mnt/racksail/tank": true, "/mnt/racksail/tank/photos": false, "/srv/racksail/photos": false,
		"/mnt/racksail/old": false, "/mnt/racksail/films": false,
	} {
		if got, err := b.Btrfs.TopLevel(t.Context(), mount); err != nil || got != want {
			t.Errorf("%s: %v, %v", mount, got, err)
		}
	}
}

// btrfs lists what is in the subvolume it is asked about by the paths from
// that one, and everything else by the paths from the top of the filesystem.
// Whichever mount is asked about, each has the path where it can be reached.
func TestWhereSubvolumesAre(t *testing.T) {
	type subvolume struct {
		id, in     uint64
		path, live string
	}
	disks := map[string][]subvolume{
		"/dev/vda3": {
			{256, 5, "@", "/"},
			{257, 5, "@log", "/var/log"},
			{258, 5, "@srv", "/srv/racksail"},
			{259, 5, "@snapshots", "/.snapshots"},
			{260, 256, "var/lib/machines", "/var/lib/machines"},
			{261, 258, "accounts/blog", "/srv/racksail/accounts/blog"},
			{262, 261, "Filme/Film.[1080p] 2", "/srv/racksail/accounts/blog/Filme/Film.[1080p] 2"},
			{263, 262, "a/b", "/srv/racksail/accounts/blog/Filme/Film.[1080p] 2/a/b"},
			{264, 259, "racksail/bkrun_1/srv-racksail-abdff825", "/.snapshots/racksail/bkrun_1/srv-racksail-abdff825"},
			// These two read the same in a list from /srv/racksail.
			{265, 258, "@snapshots/films", "/srv/racksail/@snapshots/films"},
			{266, 259, "films", "/.snapshots/films"},
			{267, 5, "@old", "/@old"},
			{268, 267, "accounts/blog", "/@old/accounts/blog"},
		},
		"/dev/vdb": {
			{256, 5, "films", "/mnt/racksail/tank/films"},
			{257, 256, "old", "/mnt/racksail/tank/films/old"},
			{258, 5, ".snapshots/racksail/bkrun_1/films-1", "/mnt/racksail/tank/.snapshots/racksail/bkrun_1/films-1"},
		},
		"/dev/vdc": {
			{300, 5, "a, b", "/mnt/racksail/named"},
			{301, 300, "c", "/mnt/racksail/named/c"},
		},
	}
	mounts := map[string]struct {
		device string
		id     uint64
		subvol string
	}{
		"/": {"/dev/vda3", 256, "/@"}, "/var/log": {"/dev/vda3", 257, "/@log"}, "/srv/racksail": {"/dev/vda3", 258, "/@srv"},
		"/.snapshots": {"/dev/vda3", 259, "/@snapshots"}, "/mnt/racksail/tank": {"/dev/vdb", 5, "/"}, "/mnt/racksail/named": {"/dev/vdc", 300, `/a,\040b`},
	}
	// list is what btrfs lists of a disk when asked about one subvolume.
	list := func(disk []subvolume, asked uint64) string {
		var out strings.Builder
		for _, sv := range disk {
			full, in := sv.path, sv.in
			for in != asked && in != 5 {
				up := disk[slices.IndexFunc(disk, func(o subvolume) bool { return o.id == in })]
				full, in = up.path+"/"+full, up.in
			}
			fmt.Fprintf(&out, "ID %d gen 40 top level %d parent_uuid - received_uuid - uuid 11111111-0000-0000-0000-%012d path %s\n", sv.id, sv.in, sv.id, full)
		}
		return out.String()
	}
	b, _, _, root := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		m, ok := mounts[cmd.Args[len(cmd.Args)-1]]
		if !ok {
			return system.Output{}, fmt.Errorf("unexpected: %q", cmd.Args)
		}
		if len(cmd.Args) != 7 || cmd.Args[2] != "-q" {
			return system.Output{}, nil
		}
		return system.Output{Stdout: []byte(list(disks[m.device], m.id))}, nil
	})
	var info strings.Builder
	for i, target := range slices.Sorted(maps.Keys(mounts)) {
		m := mounts[target]
		fmt.Fprintf(&info, "%d 22 0:21 %s %s rw,noatime shared:2 - btrfs %s rw,compress=zstd:1,subvolid=%d,subvol=%s\n", 23+i, m.subvol, target, m.device, m.id, m.subvol)
	}
	write(t, root, "/proc/self/mountinfo", info.String()+"40 22 259:1 / /boot/efi rw,relatime shared:3 - vfat /dev/vda2 rw\n")
	for asked, device := range map[string]string{
		"/": "/dev/vda3", "/srv/racksail": "/dev/vda3", "/srv/racksail/accounts": "/dev/vda3", "/srv/racksail/accounts/blog/Filme": "/dev/vda3", "/.snapshots": "/dev/vda3",
		"/.snapshots/racksail/bkrun_1": "/dev/vda3", "/var/log": "/dev/vda3", "/mnt/racksail/tank": "/dev/vdb", "/mnt/racksail/tank/films": "/dev/vdb", "/mnt/racksail/named": "/dev/vdc",
	} {
		svs, err := b.Btrfs.Subvolumes(t.Context(), asked)
		if err != nil || len(svs) != len(disks[device]) {
			t.Fatalf("asked about %s: %+v, %v", asked, svs, err)
		}
		for i, want := range disks[device] {
			if svs[i].ID != want.id || svs[i].Path != want.live {
				t.Errorf("asked about %s, subvolume %d is at %q, not %q", asked, want.id, svs[i].Path, want.live)
			}
		}
	}
	if _, err := b.Btrfs.Subvolumes(t.Context(), "/boot/efi"); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("asked about a disk that isn't Btrfs: %v", err)
	}
	write(t, root, "/proc/self/mountinfo", "23 22 0:21 /@srv /srv/racksail rw,noatime shared:2 - btrfs /dev/vda3 rw\n")
	if svs, err := b.Btrfs.Subvolumes(t.Context(), "/srv/racksail"); err == nil {
		t.Errorf("without knowing which subvolume is mounted, there are %+v", svs)
	}
	// A list that leads in a circle ends.
	circle := parseSubvolumeList([]byte("ID 300 gen 1 top level 301 parent_uuid - received_uuid - uuid - path a\nID 301 gen 1 top level 300 parent_uuid - received_uuid - uuid - path b\n"))
	if fromTop(circle, 258, "/@srv"); len(circle) != 2 || circle[0].Path != "a" {
		t.Errorf("a list that leads in a circle: %+v", circle)
	}
}

func TestBtrfsParsing(t *testing.T) {
	mounts := parseMountinfo([]byte(`22 1 0:21 /@ / rw,noatime shared:1 - btrfs /dev/nvme0n1p2 rw,compress=zstd:1,subvolid=256,subvol=/@
23 22 0:21 /@srv /srv/racksail rw,noatime shared:2 - btrfs /dev/nvme0n1p2 rw,subvolid=258,subvol=/@srv
24 22 259:1 / /boot/efi rw,relatime shared:3 - vfat /dev/nvme0n1p1 rw
25 22 0:21 /@data /mnt/racksail/my\040data rw shared:4 - btrfs /dev/nvme0n1p2 rw,subvolid=259,subvol=/@data
`))
	if len(mounts) != 4 || mounts[3].Target != "/mnt/racksail/my data" || mounts[1].Root != "/@srv" || mounts[1].Subvolume != 258 || mounts[1].SubvolumeRoot != "/@srv" {
		t.Fatalf("mountinfo = %+v", mounts)
	}
	svs := parseSubvolumeList([]byte("ID 256 gen 10 top level 5 parent_uuid -                                    uuid 11111111-0000-0000-0000-000000000001 path @\nID 260 gen 12 top level 258 parent_uuid 11111111-0000-0000-0000-000000000002 uuid 11111111-0000-0000-0000-000000000003 path @srv/accounts/blog\n"))
	if len(svs) != 2 || svs[1].ParentUUID == "" || svs[0].ParentUUID != "" {
		t.Fatalf("subvolumes = %+v", svs)
	}
	// With -R, subvolumes that arrived by receive name where they came from.
	received := parseSubvolumeList([]byte("ID 256 gen 10 top level 5 parent_uuid -                                    received_uuid -                                    uuid 11111111-0000-0000-0000-000000000001 path @\n" +
		"ID 261 gen 14 top level 258 parent_uuid -                                    received_uuid 22222222-0000-0000-0000-000000000009 uuid 11111111-0000-0000-0000-000000000004 path @srv/restore/blog-1\n"))
	if len(received) != 2 || received[0].ReceivedUUID != "" || received[1].ReceivedUUID != "22222222-0000-0000-0000-000000000009" ||
		received[1].UUID != "11111111-0000-0000-0000-000000000004" || received[1].Path != "@srv/restore/blog-1" {
		t.Errorf("received subvolumes = %+v", received)
	}
	if m, ok := holdingMount(mounts, "/srv/racksail/accounts/blog"); !ok || m.Target != "/srv/racksail" {
		t.Errorf("the mount holding an account = %+v", m)
	}
	if m, ok := holdingMount(mounts, "/boot/efi/EFI"); !ok || m.FSType != "vfat" {
		t.Errorf("the mount holding the EFI partition = %+v", m)
	}
	if got := livePath(mounts, "/dev/nvme0n1p2", "@srv/accounts/blog"); got != "/srv/racksail/accounts/blog" {
		t.Errorf("livePath = %q", got)
	}
	if got := livePath(mounts, "/dev/nvme0n1p2", "@"); got != "/" {
		t.Errorf("livePath(@) = %q", got)
	}
	// A server that runs from a USB stick has its data pool mounted for its
	// own start as well.
	stick := parseMountinfo([]byte(`30 22 0:40 / /run/racksail-usb/pool rw,noatime - btrfs /dev/sda rw,subvol=/
31 22 0:40 /.racksail /run/racksail-usb/data rw,noatime - btrfs /dev/sda rw,subvol=/
32 22 0:40 /.racksail/home /home rw,noatime - btrfs /dev/sda rw,subvol=/
33 22 0:40 / /mnt/racksail/tank rw,noatime - btrfs /dev/sda rw,subvol=/
`))
	for rel, want := range map[string]string{
		"photos": "/mnt/racksail/tank/photos", ".racksail/home": "/home", ".racksail/home/sam": "/home/sam",
		".racksail/var-lib.partial": "/mnt/racksail/tank/.racksail/var-lib.partial",
	} {
		if got := livePath(stick, "/dev/sda", rel); got != want {
			t.Errorf("livePath(%s) on a stick server = %q, not %q", rel, got, want)
		}
	}
	if got := livePath(stick[:3], "/dev/sda", "photos"); got != "/run/racksail-usb/pool/photos" {
		t.Errorf("livePath before the pool has its place = %q", got)
	}
	q, err := parseQgroupShow([]byte("qgroupid         rfer         excl     max_rfer     max_excl \n--------         ----         ----     --------     -------- \n0/260        16384        16384   1073741824         none \n"))
	if err != nil || q.ReferencedBytes != 16384 || q.LimitBytes != 1<<30 {
		t.Errorf("qgroup = %+v, %v", q, err)
	}
	u := parseFilesystemUsage([]byte("Overall:\n    Device size:\t\t 21474836480\n    Used:\t\t\t   397606912\n    Free (estimated):\t\t 20219850752\t(min: 20219850752)\nData,RAID1: Size:1073741824, Used:386924544 (36.04%)\n   /dev/sda\t1073741824\n   /dev/sdb\t1073741824\n\nMetadata,RAID1: Size:536870912, Used:5324800 (0.99%)\n   /dev/sda\t536870912\n   /dev/sdb\t536870912\n"))
	if u.SizeBytes != 21474836480 || u.Data != "raid1" || u.Metadata != "raid1" || len(u.Devices) != 2 || u.MultipleProfiles || u.MissingDevices != 0 {
		t.Errorf("usage = %+v", u)
	}
	// Mounted degraded after a disk went, part of what it wrote since keeps
	// one copy.
	u = parseFilesystemUsage([]byte("Overall:\n    Device size:\t\t 21474836480\n    Device missing:\t\t 10737418240\n    Used:\t\t\t   397606912\n" +
		"    Multiple profiles:\t\t       yes\t(data)\n" +
		"Data,single: Size:1073741824, Used:1048576 (0.10%)\n   /dev/sda\t1073741824\n\n" +
		"Data,RAID1: Size:1073741824, Used:386924544 (36.04%)\n   /dev/sda\t1073741824\n   missing\t1073741824\n\n" +
		"Metadata,RAID1: Size:536870912, Used:5324800 (0.99%)\n   /dev/sda\t536870912\n   missing\t536870912\n\n" +
		"Unallocated:\n   /dev/sda\t8589934592\n   missing\t9126805504\n"))
	if u.Data != "single" || u.Metadata != "raid1" || !u.MultipleProfiles || u.MissingDevices != 1 || u.MissingBytes != 10737418240 || len(u.Devices) != 1 {
		t.Errorf("degraded usage = %+v", u)
	}
	s := parseScrubStatus([]byte("UUID: x\nScrub started:    Thu Oct 15 10:00:00 2026\nStatus:           finished\ndata_bytes_scrubbed: 1000\ntree_bytes_scrubbed: 24\ncsum_errors: 2\ncorrected_errors: 1\n"))
	if s.Running || s.BytesScrubbed != 1024 || s.Errors != 2 || s.CorrectedCount != 1 || s.StartedAt.Day() != 15 {
		t.Errorf("scrub = %+v", s)
	}
}

func TestDisksParsing(t *testing.T) {
	modern := []byte(`{"blockdevices":[
	 {"name":"nvme0n1","path":"/dev/nvme0n1","type":"disk","size":512110190592,"model":"SSD 512GB","serial":"S1","wwn":null,"rota":false,"tran":"nvme","rm":false,"fstype":null,"label":null,"uuid":null,"partuuid":null,"partn":null,"mountpoints":[null],
	  "children":[{"name":"nvme0n1p1","path":"/dev/nvme0n1p1","type":"part","size":1073741824,"fstype":"vfat","label":"EFI","uuid":"1A2B","partuuid":"p1","partn":1,"mountpoints":["/boot/efi"]},
	              {"name":"nvme0n1p2","path":"/dev/nvme0n1p2","type":"part","size":511035342336,"fstype":"btrfs","uuid":"u2","partn":2,"mountpoints":["/var/log","/"]}]},
	 {"name":"sda","path":"/dev/sda","type":"disk","size":4000787030016,"model":"HDD 4TB ","serial":"H1","rota":true,"tran":"sata","rm":false,"mountpoints":[null]},
	 {"name":"zram0","path":"/dev/zram0","type":"disk","size":1024,"mountpoints":["[SWAP]"]},
	 {"name":"loop0","path":"/dev/loop0","type":"loop","size":1}]}`)
	disks, err := parseLsblk(modern, map[string]string{"sda": "/dev/disk/by-id/ata-HDD_4TB_H1"}, lsblkDisk)
	if err != nil {
		t.Fatal(err)
	}
	if len(disks) != 3 || !disks[0].System || disks[1].System || !disks[1].Rotational || disks[1].Model != "HDD 4TB" || disks[1].ByID == "" {
		t.Fatalf("disks = %+v", disks)
	}
	if p := disks[0].Partitions[1]; p.Number != 2 || !slices.Equal(p.MountPoints, []string{"/", "/var/log"}) {
		t.Errorf("partition = %+v", p)
	}
	// A root filesystem on RAID and LVM still marks its disks as the
	// system's, and what's built on a disk keeps it in use.
	layered := []byte(`{"blockdevices":[
	 {"name":"sda","path":"/dev/sda","type":"disk","size":1000,"mountpoints":[null],"children":[
	  {"name":"sda1","path":"/dev/sda1","type":"part","partn":1,"fstype":"linux_raid_member","mountpoints":[null],"children":[
	   {"name":"md0","path":"/dev/md0","type":"raid1","fstype":"LVM2_member","mountpoints":[null],"children":[
	    {"name":"vg-root","path":"/dev/mapper/vg-root","type":"lvm","fstype":"ext4","mountpoints":["/"]}]}]}]},
	 {"name":"sdb","path":"/dev/sdb","type":"disk","size":1000,"mountpoints":[null],"children":[
	  {"name":"vg-data","path":"/dev/mapper/vg-data","type":"lvm","fstype":"xfs","mountpoints":["/srv/data"]}]},
	 {"name":"sdc","path":"/dev/sdc","type":"disk","size":1000,"mountpoints":[null],"children":[
	  {"name":"sdc1","path":"/dev/sdc1","type":"part","partn":1,"fstype":"crypto_LUKS","mountpoints":[null],"children":[
	   {"name":"luks-1","path":"/dev/mapper/luks-1","type":"crypt","mountpoints":[null]}]}]}]}`)
	disks, err = parseLsblk(layered, nil, lsblkDisk)
	if err != nil || len(disks) != 3 {
		t.Fatalf("layered disks = %+v, %v", disks, err)
	}
	if !disks[0].System || !slices.Equal(disks[0].Partitions[0].Holders, []string{"md0", "vg-root"}) {
		t.Errorf("a root on RAID and LVM = %+v", disks[0])
	}
	if disks[1].System || !slices.Equal(disks[1].Holders, []string{"vg-data"}) {
		t.Errorf("a disk with LVM on it = %+v", disks[1])
	}
	if disks[2].System || !slices.Equal(disks[2].Partitions[0].Holders, []string{"luks-1"}) {
		t.Errorf("an encrypted partition = %+v", disks[2])
	}
	old := []byte(`{"blockdevices":[{"name":"sdb","path":"/dev/sdb","type":"disk","size":"1000","rota":"1","rm":"0","mountpoints":[null]}]}`)
	disks, err = parseLsblk(old, nil, lsblkDisk)
	if err != nil || disks[0].SizeBytes != 1000 || !disks[0].Rotational {
		t.Errorf("old lsblk format = %+v, %v", disks, err)
	}
	// A virtual machine's CD drive is no disk, though an ISO image given to
	// it as a USB disk is. An empty drive has no filesystem.
	drives := []byte(`{"blockdevices":[
	 {"name":"sda","path":"/dev/sda","type":"disk","size":921600,"model":"QEMU HARDDISK","serial":"vdisk2","wwn":null,"rota":true,"tran":"usb","rm":false,"fstype":"iso9660","label":"RACKSAIL","uuid":"2026-12-13-14-15-26-00","partuuid":null,"partn":null,"mountpoints":[null]},
	 {"name":"sr0","path":"/dev/sr0","type":"rom","size":400934912,"model":"QEMU DVD-ROM","serial":"QM00001","wwn":null,"rota":true,"tran":"sata","rm":true,"fstype":"iso9660","label":"RACKSAIL","uuid":"2026-12-07-15-06-03-00","partuuid":null,"partn":null,"mountpoints":[null]},
	 {"name":"sr1","path":"/dev/sr1","type":"rom","size":1073741312,"model":"QEMU DVD-ROM","serial":"QM00003","rota":true,"tran":"sata","rm":true,"mountpoints":[null]}]}`)
	disks, err = parseLsblk(drives, nil, lsblkDisk)
	if err != nil || len(disks) != 1 || disks[0].Name != "sda" {
		t.Errorf("disks beside CD drives = %+v, %v", disks, err)
	}
	discs, err := parseLsblk(drives, map[string]string{"sr0": "/dev/disk/by-id/ata-QEMU_DVD-ROM_QM00001"}, lsblkROM)
	if err != nil || len(discs) != 2 {
		t.Fatalf("CD drives = %+v, %v", discs, err)
	}
	if d := discs[0]; d.Path != "/dev/sr0" || d.FSType != "iso9660" || d.Label != "RACKSAIL" || !d.Removable || d.System || d.ByID == "" {
		t.Errorf("a CD drive with a disc = %+v", d)
	}
	if d := discs[1]; d.Path != "/dev/sr1" || d.FSType != "" || len(d.Partitions) != 0 {
		t.Errorf("an empty CD drive = %+v", d)
	}
	report, err := parseSmartctl([]byte(`{"smart_support":{"available":true,"enabled":true},"smart_status":{"passed":true},"temperature":{"current":36},"power_on_time":{"hours":1200},
	 "ata_smart_attributes":{"table":[{"id":5,"name":"Reallocated_Sector_Ct","value":100,"worst":100,"thresh":10,"when_failed":"","raw":{"value":0}},{"id":197,"name":"Current_Pending_Sector","value":1,"worst":1,"thresh":0,"when_failed":"now","raw":{"value":8}}]}}`))
	if err != nil || !report.Supported || !report.Healthy || report.TemperatureC != 36 || !report.Attributes[1].Failing {
		t.Errorf("smart = %+v, %v", report, err)
	}
}

func TestDisksCommands(t *testing.T) {
	ctx := context.Background()
	b, runner, _, _ := newTestBackend(t, nil)
	if err := b.Disks.Partition(ctx, "sda", []system.PartitionSpec{{Number: 1, SizeBytes: 1 << 30, Type: "efi", Name: "EFI"}, {Number: 2, Type: "linux"}}); err != nil {
		t.Fatal(err)
	}
	if err := b.Disks.Format(ctx, system.FormatSpec{Type: "btrfs", Devices: []string{"/dev/sda2", "/dev/sdb"}, Label: "pool", Profiles: system.BtrfsProfiles{Data: "raid1", Metadata: "raid1c3"}}); err != nil {
		t.Fatal(err)
	}
	// A parity disk takes the parity of a data disk of its own size, so
	// nothing of it is set aside.
	for _, fsType := range []string{"xfs", "ext4"} {
		if err := b.Disks.Format(ctx, system.FormatSpec{Type: fsType, Devices: []string{"/dev/sdc"}, Label: "parity1", OneFile: true}); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Disks.Format(ctx, system.FormatSpec{Type: "ext4", Devices: []string{"/dev/sda1", "/dev/sdb"}}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("ext4 on two devices: %v", err)
	}
	if err := b.Disks.Wipe(ctx, "/dev/../etc/passwd"); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("bad device: %v", err)
	}
	want := []string{
		"/usr/sbin/sgdisk --zap-all --new=1:0:+1048576K --typecode=1:EF00 --change-name=1:EFI --new=2:0:0 --typecode=2:8300 -- /dev/sda",
		"/usr/bin/udevadm settle",
		"/usr/sbin/mkfs.btrfs --label pool --data raid1 --metadata raid1c3 -- /dev/sda2 /dev/sdb",
		"/usr/bin/udevadm settle",
		"/usr/sbin/mkfs.xfs -m reflink=0,rmapbt=0 -L parity1 -- /dev/sdc",
		"/usr/bin/udevadm settle",
		"/usr/sbin/mkfs.ext4 -F -m 0 -T largefile4 -L parity1 -- /dev/sdc",
		"/usr/bin/udevadm settle",
	}
	if got := runner.argv(); !slices.Equal(got, want) {
		t.Errorf("commands:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// What a device holds is read from lsblk, which knows only what udev has
// taken in, and udev looks at a device once mkfs is done with it. So once a
// format returns, the next step has to find what it made.
func TestFormatWaitsForUdev(t *testing.T) {
	ctx := context.Background()
	made := map[string]string{progMkfsBtrfs: "btrfs", progMkfsExt4: "ext4", progMkfsXfs: "xfs", progMkfsVfat: "vfat", progMkswap: "swap", progCryptsetup: system.FSTypeLUKS}
	// On the disk is what it really holds, and known what udev says it does.
	var onDisk, known, fails string
	b, _, _, _ := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		if cmd.Path == fails {
			return system.Output{ExitCode: 1}, &system.ExitError{Program: cmd.Path, ExitCode: 1}
		}
		switch cmd.Path {
		case progUdevadm:
			known = onDisk
		case progLsblk:
			fsType := "null"
			if known != "" {
				fsType = strconv.Quote(known)
			}
			return system.Output{Stdout: []byte(`{"blockdevices": [{"name":"sda","path":"/dev/sda","type":"disk","size":1073741824,"serial":"proto1","tran":"sata","fstype":` + fsType + `}]}`)}, nil
		default:
			if made[cmd.Path] == "" {
				t.Errorf("ran %s", cmd.Path)
			}
			onDisk = made[cmd.Path]
		}
		return system.Output{}, nil
	})
	format := func(kind string) error {
		if kind == system.FSTypeLUKS {
			return b.Crypt.Format(ctx, "/dev/sda", []byte("a passphrase"))
		}
		return b.Disks.Format(ctx, system.FormatSpec{Type: kind, Devices: []string{"/dev/sda"}, Label: "media"})
	}
	for prog, kind := range made {
		onDisk, known, fails = "", "", ""
		if err := format(kind); err != nil {
			t.Fatal(err)
		}
		if disks, err := b.Disks.List(ctx); err != nil || len(disks) != 1 || disks[0].FSType != kind {
			t.Errorf("right after making %s, the disk reads as %+v, %v", kind, disks, err)
		}
		// What failed is what the error names: making it, or the wait.
		for program, want := range map[string]string{prog: "/dev/sda", progUdevadm: "waiting for"} {
			fails = program
			var exit *system.ExitError
			if err := format(kind); !errors.As(err, &exit) || exit.Program != program || !strings.Contains(err.Error(), want) {
				t.Errorf("%s when %s fails: %v", kind, program, err)
			}
		}
	}
}

func TestFirewallAdapter(t *testing.T) {
	ctx := context.Background()
	var applied []byte
	b, runner, _, _ := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		switch {
		case cmd.Path == progNft && slices.Equal(cmd.Args, []string{"--json", "list", "tables"}):
			return system.Output{Stdout: []byte(`{"nftables":[{"metainfo":{"version":"1.1.3"}},{"table":{"family":"inet","name":"racksail","handle":1}},{"table":{"family":"ip","name":"nat","handle":2}}]}`)}, nil
		case cmd.Path == progNft && slices.Contains(cmd.Args, "--file"):
			applied = cmd.Stdin
		case cmd.Path == progNft && len(cmd.Args) > 2 && cmd.Args[2] == "set":
			return system.Output{Stdout: []byte(`{"nftables":[{"set":{"family":"inet","name":"bans","table":"racksail","elem":["192.0.2.1",{"prefix":{"addr":"198.51.100.0","len":24}},{"elem":{"val":"203.0.113.9","timeout":3600,"expires":1800}}]}}]}`)}, nil
		}
		return system.Output{}, nil
	})
	ruleset := []byte("table inet racksail {\n  chain input { type filter hook input priority 0; policy drop; }\n}")
	if err := b.Firewall.Apply(ctx, ruleset); err != nil {
		t.Fatal(err)
	}
	if want := "delete table inet racksail\n" + string(ruleset) + "\n"; string(applied) != want {
		t.Errorf("script = %q, want %q", applied, want)
	}
	for _, bad := range []string{
		"table ip nat { }",
		"flush ruleset\n" + string(ruleset),
		"include \"/etc/shadow\"\n" + string(ruleset),
		string(ruleset) + "\nadd rule ip nat postrouting accept\n",
	} {
		before := len(runner.argv())
		if err := b.Firewall.Apply(ctx, []byte(bad)); !errors.Is(err, system.ErrInvalid) {
			t.Errorf("Apply(%q): %v", bad, err)
		}
		if err := b.Firewall.Check(ctx, []byte(bad)); !errors.Is(err, system.ErrInvalid) {
			t.Errorf("Check(%q): %v", bad, err)
		}
		// nft never sees a refused ruleset.
		if after := runner.argv(); len(after) != before {
			t.Errorf("ran %v for a refused ruleset", after[before:])
		}
	}
	bans := system.SetRef{Family: "inet", Table: "racksail", Set: "bans"}
	if err := b.Firewall.AddElements(ctx, bans, system.SetElement{Value: "192.0.2.7", Timeout: time.Hour}, system.SetElement{Value: "2001:db8::/32"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Firewall.AddElements(ctx, bans, system.SetElement{Value: "1.2.3.4 } ; flush ruleset"}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("injected element: %v", err)
	}
	elems, err := b.Firewall.Elements(ctx, bans)
	if err != nil || len(elems) != 3 || elems[2].Value != "203.0.113.9" || elems[2].Timeout != 30*time.Minute || elems[1].Value != "198.51.100.0/24" {
		t.Errorf("elements = %+v, %v", elems, err)
	}
	if !slices.Contains(runner.argv(), "/usr/sbin/nft add element inet racksail bans { 192.0.2.7 timeout 3600s, 2001:db8::/32 }") {
		t.Errorf("add element command missing: %v", runner.argv())
	}
}

func TestNetworkAdapter(t *testing.T) {
	ctx := context.Background()
	b, runner, _, root := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		if cmd.Path != progIP {
			return system.Output{}, nil
		}
		if slices.Contains(cmd.Args, "address") {
			return system.Output{Stdout: []byte(`[{"ifindex":1,"ifname":"lo","flags":["LOOPBACK","UP","LOWER_UP"],"mtu":65536,"link_type":"loopback","address":"00:00:00:00:00:00","addr_info":[{"family":"inet","local":"127.0.0.1","prefixlen":8,"scope":"host"}]},
			 {"ifindex":2,"ifname":"enp1s0","flags":["BROADCAST","MULTICAST","UP","LOWER_UP"],"mtu":1500,"link_type":"ether","address":"52:54:00:12:34:56","master":"br0","addr_info":[{"family":"inet","local":"203.0.113.10","prefixlen":24,"scope":"global","dynamic":true}]},
			 {"ifindex":3,"ifname":"br0","flags":["UP"],"mtu":1500,"link_type":"ether","address":"52:54:00:aa:bb:cc","linkinfo":{"info_kind":"bridge"},"addr_info":[]}]`)}, nil
		}
		if cmd.Args[0] == "-6" {
			return system.Output{Stdout: []byte(`[{"dst":"default","gateway":"fe80::1","dev":"enp1s0","metric":1024},{"type":"local","dst":"::1","dev":"lo","table":"local"}]`)}, nil
		}
		return system.Output{Stdout: []byte(`[{"dst":"default","gateway":"203.0.113.1","dev":"enp1s0","metric":100},{"dst":"10.0.0.0/8","gateway":"10.1.1.1","dev":"enp1s0","table":"100"},{"type":"broadcast","dst":"203.0.113.255","dev":"enp1s0","table":"local"}]`)}, nil
	})
	write(t, root, "/sys/class/net/enp1s0/speed", "1000\n")
	ifaces, err := b.Network.Interfaces(ctx)
	if err != nil || len(ifaces) != 3 || ifaces[1].SpeedMbps != 1000 || ifaces[1].Master != "br0" || ifaces[2].Type != "bridge" || !ifaces[1].Addresses[0].Dynamic {
		t.Errorf("interfaces = %+v, %v", ifaces, err)
	}
	routes, err := b.Network.Routes(ctx)
	if err != nil || len(routes) != 3 || routes[0].Destination != "0.0.0.0/0" || routes[1].Table != 100 || routes[2].Destination != "::/0" {
		t.Errorf("routes = %+v, %v", routes, err)
	}
	write(t, root, "/etc/systemd/network/50-racksail-old.network", "[Match]\n")
	write(t, root, "/etc/systemd/network/10-cloud.network", "[Match]\n")
	if err := b.Network.ApplyConfig(ctx, map[string][]byte{"50-racksail-enp1s0.network": []byte("[Match]\nName=enp1s0\n")}); err != nil {
		t.Fatal(err)
	}
	cfg, _ := b.Network.Config(ctx)
	if len(cfg) != 1 || cfg["50-racksail-enp1s0.network"] == nil {
		t.Errorf("config = %v", cfg)
	}
	if _, err := os.Stat(filepath.Join(root, "etc/systemd/network/10-cloud.network")); err != nil {
		t.Error("files Racksail doesn't own must stay")
	}
	if !slices.Contains(runner.argv(), "/usr/bin/networkctl reload") {
		t.Errorf("networkd was not reloaded: %v", runner.argv())
	}
	if err := b.Network.SetHostname(ctx, "-bad"); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("bad hostname: %v", err)
	}
}

func TestProcAndFacts(t *testing.T) {
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		switch cmd.Path {
		case progDetectVirt:
			return system.Output{Stdout: []byte("kvm\n")}, nil
		case progHostname:
			return system.Output{Stdout: []byte("web1.example.test\n")}, nil
		}
		return system.Output{}, nil
	})
	write(t, root, "/proc/stat", "cpu  1 2 3\nbtime 1760000000\n")
	write(t, root, "/proc/4242/stat", "4242 (php-fpm: pool (www)) S 1 4242 4242 0 -1 4194560 100 0 0 0 250 50 0 0 20 0 1 0 1000 123456 789 18446744073709551615\n")
	write(t, root, "/proc/4242/status", "Name:\tphp-fpm\nUid:\t20001\t20001\t20001\t20001\nVmRSS:\t   2048 kB\n")
	write(t, root, "/proc/4242/cmdline", "php-fpm: pool www\x00")
	write(t, root, "/proc/4242/cgroup", "0::/racksail.slice/racksail-accounts.slice/racksail-accounts-blog.slice/racksail-site-blog.service\n")
	write(t, root, "/proc/self/mountinfo", "")
	procs, err := b.Processes.List(ctx)
	if err != nil || len(procs) != 1 {
		t.Fatalf("processes = %+v, %v", procs, err)
	}
	p := procs[0]
	if p.Command != "php-fpm: pool (www)" || p.User != "blog" || p.RSSBytes != 2<<20 || p.CPUTime != 3*time.Second || p.Unit != "racksail-site-blog.service" || p.Started.Unix() != 1760000010 {
		t.Errorf("process = %+v", p)
	}
	if err := b.Processes.Signal(ctx, 1, system.SIGTERM); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("signalling PID 1: %v", err)
	}

	write(t, root, "/proc/sys/net/core/somaxconn", "4096\n")
	if v, err := b.Sysctl.Get(ctx, "net.core.somaxconn"); err != nil || v != "4096" {
		t.Errorf("sysctl get = %q, %v", v, err)
	}
	if err := b.Sysctl.Set(ctx, "net.core.somaxconn", "8192"); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "proc/sys/net/core/somaxconn")); string(data) != "8192\n" {
		t.Errorf("sysctl file = %q", data)
	}
	// What was set reads the same, so setting it again changes nothing.
	write(t, root, "/proc/sys/net/ipv4/ip_local_port_range", "10000\t19999\n")
	if v, err := b.Sysctl.Get(ctx, "net.ipv4.ip_local_port_range"); err != nil || v != "10000 19999" {
		t.Errorf("sysctl get of two numbers = %q, %v", v, err)
	}

	write(t, root, "/etc/os-release", "PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nID=debian\nVERSION_ID=\"13\"\nVERSION_CODENAME=trixie\n")
	write(t, root, "/etc/hostname", "web1\n")
	write(t, root, "/proc/cpuinfo", "processor\t: 0\nmodel name\t: Test CPU\nphysical id\t: 0\ncore id\t: 0\nflags\t: fpu vmx sse\n\nprocessor\t: 1\nmodel name\t: Test CPU\nphysical id\t: 0\ncore id\t: 0\nflags\t: fpu vmx sse\n")
	write(t, root, "/proc/meminfo", "MemTotal:        8000000 kB\nSwapTotal:       1000000 kB\n")
	write(t, root, "/proc/sys/kernel/osrelease", "6.12.48+deb13-amd64\n")
	write(t, root, "/sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c", "\x06\x00\x00\x00\x01")
	write(t, root, "/sys/class/tpm/tpm0/uevent", "")
	write(t, root, "/etc/timezone", "Etc/UTC\n")
	facts, err := b.Facts.Facts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !facts.OS.IsDebian13() || facts.Hostname != "web1" || facts.FQDN != "web1.example.test" || facts.CPU.Threads != 2 || facts.CPU.Cores != 1 ||
		!facts.CPU.Virtualization || facts.MemoryBytes != 8000000*1024 || !facts.Firmware.UEFI || !facts.Firmware.SecureBoot || !facts.TPM ||
		facts.Virtualization != "kvm" || facts.Timezone != "Etc/UTC" || facts.BootTime.Unix() != 1760000000 {
		t.Errorf("facts = %+v", facts)
	}
}

func TestOSRunner(t *testing.T) {
	ctx := context.Background()
	r := &OSRunner{}
	out, err := r.Run(ctx, system.Command{Path: "/bin/echo", Args: []string{"hello"}})
	if err != nil || string(out.Stdout) != "hello\n" {
		t.Errorf("echo = %q, %v", out.Stdout, err)
	}
	_, err = r.Run(ctx, system.Command{Path: "/bin/ls", Args: []string{"/nonexistent-racksail-path"}})
	var exitErr *system.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode == 0 || !strings.Contains(err.Error(), "nonexistent-racksail-path") {
		t.Errorf("failing program: %v", err)
	}
	out, err = r.Run(ctx, system.Command{Path: "/usr/bin/head", Args: []string{"-c", "100", "/dev/zero"}, MaxOutput: 10})
	if err != nil || len(out.Stdout) != 10 {
		t.Errorf("output cap: %d bytes, %v", len(out.Stdout), err)
	}
	// A program a signal ends says which: systemd terminates what it stops,
	// and a program that runs out of time is killed.
	_, err = r.Run(ctx, system.Command{Path: "/bin/sh", Args: []string{"-c", "kill -TERM $$"}})
	if !errors.As(err, &exitErr) || exitErr.Signal != syscall.SIGTERM || exitErr.ExitCode != -1 || !strings.Contains(err.Error(), "was ended by signal 15") {
		t.Errorf("terminated program: %v", err)
	}
	err = r.Stream(ctx, system.Command{Path: "/bin/sh", Args: []string{"-c", "kill -TERM $$"}}, strings.NewReader(""), io.Discard)
	if !errors.As(err, &exitErr) || exitErr.Signal != syscall.SIGTERM {
		t.Errorf("terminated stream: %v", err)
	}
	_, err = r.Run(ctx, system.Command{Path: "/bin/sleep", Args: []string{"5"}, Timeout: 50 * time.Millisecond})
	if !errors.As(err, &exitErr) || exitErr.Signal != syscall.SIGKILL {
		t.Errorf("the timeout should kill the program: %v", err)
	}
	if _, err := r.Run(ctx, system.Command{Path: "/bin/echo", User: "nobody"}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("running as a user without a lookup: %v", err)
	}
	var buf bytes.Buffer
	if err := r.Stream(ctx, system.Command{Path: "/bin/cat"}, strings.NewReader("streamed"), &buf); err != nil || buf.String() != "streamed" {
		t.Errorf("stream = %q, %v", buf.String(), err)
	}
	dir := t.TempDir()
	in := filepath.Join(dir, "input.sql")
	if err := os.WriteFile(in, []byte("SELECT 1;\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = r.Run(ctx, system.Command{Path: "/bin/cat", StdinFile: in})
	if err != nil || string(out.Stdout) != "SELECT 1;\n" {
		t.Errorf("standard input from a file = %q, %v", out.Stdout, err)
	}
	if err := os.Symlink(in, filepath.Join(dir, "link.sql")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Run(ctx, system.Command{Path: "/bin/cat", StdinFile: filepath.Join(dir, "link.sql")}); err == nil {
		t.Error("standard input should never come through a link")
	}
	if _, err := r.Run(ctx, system.Command{Path: "/bin/cat", Stdin: []byte("x"), StdinFile: in}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("standard input given twice: %v", err)
	}
	var dump bytes.Buffer
	out, err = r.Run(ctx, system.Command{Path: "/usr/bin/head", Args: []string{"-c", "100000", "/dev/zero"}, Stdout: &dump, MaxOutput: 10})
	if err != nil || dump.Len() != 100000 || len(out.Stdout) != 0 {
		t.Errorf("standard output to a writer: %d bytes, %q, %v", dump.Len(), out.Stdout, err)
	}
	if _, err := r.Run(ctx, system.Command{Path: "/usr/bin/head", Args: []string{"-c", "10000000", "/dev/zero"}, Stdout: failingWriter{}}); err == nil {
		t.Error("output to a writer that fails should stop the program")
	}
	if _, err := r.Run(ctx, system.Command{Path: "/bin/echo", StdoutRate: 1024}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("an output rate without a writer: %v", err)
	}

	// A program that isn't on the server is told from anything else that
	// isn't there, and from one that can't be started.
	gone := filepath.Join(dir, "gone")
	_, err = r.Run(ctx, system.Command{Path: gone})
	if !errors.Is(err, system.ErrNotInstalled) || errors.Is(err, system.ErrNotFound) || err.Error() != gone+": not installed" {
		t.Errorf("a program that isn't there: %v", err)
	}
	if err := r.Stream(ctx, system.Command{Path: gone}, strings.NewReader(""), io.Discard); !errors.Is(err, system.ErrNotInstalled) {
		t.Errorf("a stream of a program that isn't there: %v", err)
	}
	if _, err := r.Run(ctx, system.Command{Path: in}); err == nil || errors.Is(err, system.ErrNotInstalled) {
		t.Errorf("a file that isn't a program: %v", err)
	}
}

// failingWriter fails every write, as a full disk does.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("no space left on device") }

// sendCommand builds one command of a Btrfs send stream, with its checksum.
func sendCommand(kind uint16, attrs ...[]byte) []byte {
	var payload []byte
	for _, a := range attrs {
		payload = append(payload, a...)
	}
	cmd := binary.LittleEndian.AppendUint32(nil, uint32(len(payload)))
	cmd = binary.LittleEndian.AppendUint16(cmd, kind)
	cmd = append(cmd, 0, 0, 0, 0)
	cmd = append(cmd, payload...)
	sum := ^crc32.Update(^uint32(0), crc32.MakeTable(crc32.Castagnoli), cmd)
	binary.LittleEndian.PutUint32(cmd[6:10], sum)
	return cmd
}

// sendAttribute is a type, length and value.
func sendAttribute(kind uint16, value []byte) []byte {
	a := binary.LittleEndian.AppendUint16(nil, kind)
	a = binary.LittleEndian.AppendUint16(a, uint16(len(value)))
	return append(a, value...)
}

func TestBtrfsReceiveIsConfined(t *testing.T) {
	ctx := context.Background()
	b, runner, _, _ := newTestBackend(t, nil)
	header := append([]byte("btrfs-stream\x00"), 1, 0, 0, 0)
	stream := slices.Concat(header,
		sendCommand(1, sendAttribute(15, []byte("blog")), sendAttribute(1, bytes.Repeat([]byte{1}, 16))),
		sendCommand(18, sendAttribute(15, []byte("su")), sendAttribute(5, binary.LittleEndian.AppendUint64(nil, 0o104755))),
		sendCommand(21))
	if err := b.Btrfs.Receive(ctx, "/srv/racksail/restore", bytes.NewReader(stream), nil); err != nil {
		t.Fatal(err)
	}
	if got := runner.argv(); len(got) != 1 || got[0] != "/usr/bin/btrfs receive --chroot -- /srv/racksail/restore" {
		t.Errorf("commands = %q", got)
	}
	// btrfs gets the stream with the set-user-ID bit taken off.
	if len(runner.stdin) != len(stream) || bytes.Contains(runner.stdin, binary.LittleEndian.AppendUint64(nil, 0o104755)) ||
		!bytes.Contains(runner.stdin, binary.LittleEndian.AppendUint64(nil, 0o100755)) {
		t.Errorf("btrfs got %x", runner.stdin)
	}
	// A stream the filter refuses fails with the filter's reason, not
	// btrfs's.
	device := slices.Concat(header, sendCommand(5, sendAttribute(15, []byte("sda")), sendAttribute(5, binary.LittleEndian.AppendUint64(nil, 0o060600))))
	err := b.Btrfs.Receive(ctx, "/srv/racksail/restore", bytes.NewReader(device), nil)
	if !errors.Is(err, system.ErrInvalid) || !strings.Contains(err.Error(), "device nodes") {
		t.Errorf("a device node: %v", err)
	}
}

func TestMountsAdapter(t *testing.T) {
	ctx := context.Background()
	b, runner, _, root := newTestBackend(t, nil)
	for _, dir := range []string{"mnt/racksail/pool", "etc/racksail"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(t, root, "/mnt/racksail/file", "")
	if err := os.Symlink("/etc", filepath.Join(root, "mnt/racksail/link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("racksail", filepath.Join(root, "mnt/elsewhere")); err != nil {
		t.Fatal(err)
	}
	pool := system.Mount{Source: "/dev/disk/by-id/ata-HDD_H1", Target: "/mnt/racksail/pool", FSType: "btrfs", Options: []string{"noatime", "nosuid", "nodev"}}
	if err := b.Mounts.Mount(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := b.Mounts.Unmount(ctx, pool.Target); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/usr/bin/mount -t btrfs -o noatime,nosuid,nodev -- /dev/disk/by-id/ata-HDD_H1 /mnt/racksail/pool",
		"/usr/bin/umount -- /mnt/racksail/pool",
	}
	if got := runner.argv(); !slices.Equal(got, want) {
		t.Errorf("commands = %q", got)
	}
	// mount and umount follow links in the paths they're given, so a
	// mount point reached through one is refused before they run.
	for _, target := range []string{"/mnt/racksail/link", "/mnt/elsewhere/pool", "/mnt/racksail/file", "/mnt/racksail/missing"} {
		bad := pool
		bad.Target = target
		if err := b.Mounts.Mount(ctx, bad); err == nil {
			t.Errorf("mounting at %s should fail", target)
		}
		if err := b.Mounts.Unmount(ctx, target); err == nil {
			t.Errorf("unmounting %s should fail", target)
		}
	}
	if err := b.Mounts.Unmount(ctx, "/"); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("unmounting /: %v", err)
	}
	if got := runner.argv(); len(got) != len(want) {
		t.Errorf("ran %q for refused mount points", got[len(want):])
	}
}

// What keeps a filesystem in use is found by what each process has open
// below it, whatever user it runs as, with the unit it belongs to.
func TestMountUsers(t *testing.T) {
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, nil)
	process := func(pid, comm, cgroup string, links map[string]string) {
		t.Helper()
		write(t, root, "/proc/"+pid+"/comm", comm+"\n")
		write(t, root, "/proc/"+pid+"/cgroup", "0::"+cgroup+"\n")
		if err := os.MkdirAll(filepath.Join(root, "proc", pid, "fd"), 0o755); err != nil {
			t.Fatal(err)
		}
		for name, to := range links {
			if err := os.Symlink(to, filepath.Join(root, "proc", pid, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	process("9100", "smbd", "/system.slice/smbd.service", map[string]string{
		"cwd": "/", "root": "/", "exe": "/usr/sbin/smbd", "fd/0": "/dev/null", "fd/31": "/mnt/racksail/tank/media/film.mkv", "fd/32": "/mnt/racksail/tank/media",
	})
	process("900", "bash", "/user.slice/user-1000.slice/session-4.scope", map[string]string{"cwd": "/mnt/racksail/tank", "root": "/", "exe": "/usr/bin/bash"})
	process("901", "mergerfs", `/system.slice/mnt-racksail-tank\x2dall.mount`, map[string]string{"cwd": "/", "root": "/", "fd/3": "/mnt/racksail/tank"})
	process("902", "cat", "/", map[string]string{"cwd": "/mnt/racksail/tank2", "root": "/", "fd/3": "/mnt/racksail/tank (deleted)", "fd/4": "pipe:[1234]"})
	write(t, root, "/proc/meminfo", "MemTotal: 1 kB\n")
	got, err := b.Mounts.Users(ctx, "/mnt/racksail/tank")
	want := []system.MountUser{
		{PID: 900, Command: "bash", Unit: "session-4.scope", Path: "/mnt/racksail/tank"},
		{PID: 901, Command: "mergerfs", Unit: `mnt-racksail-tank\x2dall.mount`, Path: "/mnt/racksail/tank"},
		{PID: 9100, Command: "smbd", Unit: "smbd.service"},
	}
	if err != nil || len(got) != len(want) {
		t.Fatalf("it is used by %+v, %v", got, err)
	}
	for i, u := range got {
		if want[i].Path == "" && strings.HasPrefix(u.Path, "/mnt/racksail/tank/media") {
			want[i].Path = u.Path
		}
		if u != want[i] {
			t.Errorf("it is used by %+v, want %+v", u, want[i])
		}
	}
	if _, err := b.Mounts.Users(ctx, "mnt"); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a path that isn't one: %v", err)
	}
}

// A filesystem may be in use for a moment after its last file was closed,
// by a program that is just being started. Only that is worth asking again
// for, and not for long.
func TestUnmountWhileInUse(t *testing.T) {
	busy := &system.ExitError{Program: progUmount, ExitCode: 32, Stderr: "umount: /mnt/racksail/pool: target is busy.\n"}
	missing := &system.ExitError{Program: progUmount, ExitCode: 32, Stderr: "umount: /mnt/racksail/pool: not mounted.\n"}
	for name, tc := range map[string]struct {
		// answers are what each umount says, the last one again and again.
		answers []error
		ran     int
		err     error
	}{
		"for a moment": {[]error{busy, busy, nil}, 3, nil},
		"for good":     {[]error{busy}, 21, busy},
		"not mounted":  {[]error{missing}, 1, missing},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ran := 0
				b, _, _, root := newTestBackend(t, func(system.Command) (system.Output, error) {
					ran++
					return system.Output{}, tc.answers[min(ran, len(tc.answers))-1]
				})
				if err := os.MkdirAll(filepath.Join(root, "mnt/racksail/pool"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := b.Mounts.Unmount(t.Context(), "/mnt/racksail/pool"); !errors.Is(err, tc.err) || ran != tc.ran {
					t.Errorf("unmounting ran umount %d times, not %d, and gave %v", ran, tc.ran, err)
				}
			})
		})
	}
}

func TestContainersParsing(t *testing.T) {
	out := []byte(`{"blockdevices":[
	 {"name":"sda","kname":"sda","path":"/dev/sda","type":"disk","size":8001563222016,"fstype":null,"ro":false,"mountpoints":[null],
	  "children":[{"name":"sda1","kname":"sda1","path":"/dev/sda1","type":"part","size":8001563189248,"fstype":"crypto_LUKS","ro":false,"mountpoints":[null],
	    "children":[{"name":"racksail-array-disk1","kname":"dm-0","path":"/dev/mapper/racksail-array-disk1","type":"crypt","size":8001546412032,
	      "fstype":"xfs","label":null,"uuid":"4c1f0e2a-0000-4000-8000-000000000001","ro":true,"mountpoints":["/mnt/racksail/array.disk1"]}]}]},
	 {"name":"nvme0n1","kname":"nvme0n1","path":"/dev/nvme0n1","type":"disk","size":512110190592,"ro":false,"mountpoints":[null]}]}`)
	list, err := parseContainers(out)
	if err != nil || len(list) != 1 {
		t.Fatalf("containers = %+v, %v", list, err)
	}
	c := list[0]
	if c.Name != "racksail-array-disk1" || c.Device != "/dev/sda1" || !c.ReadOnly || c.Volume.Path != "/dev/mapper/racksail-array-disk1" ||
		c.Volume.ByID != "/dev/disk/by-id/dm-name-racksail-array-disk1" || c.Volume.FSType != "xfs" || c.Volume.Name != "dm-0" ||
		len(c.Volume.MountPoints) != 1 {
		t.Errorf("container = %+v", c)
	}
}
