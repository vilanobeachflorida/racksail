package linux

import (
	"archive/tar"
	"bytes"
	"cmp"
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
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
	"unsafe"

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
	// Racksail's own get numbers that packages don't take, unless they have to
	// have some.
	for _, u := range []system.User{{Name: "racksail-mail", System: true}, {Name: "racksail-share-anna", UID: 650, System: true}, {Name: "racksail-dav", UID: 640, GID: 641, System: true}} {
		if err := b.Users.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	for _, g := range []system.Group{{Name: "racksail-shares", System: true}, {Name: "racksail-dav", GID: 641, System: true}} {
		if err := b.Users.CreateGroup(ctx, g); err != nil {
			t.Fatal(err)
		}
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
		"/usr/sbin/useradd --no-create-home --shell /usr/sbin/nologin -K SUB_UID_COUNT=0 -K SUB_GID_COUNT=0 --system -K SYS_UID_MAX=799 -K SYS_GID_MAX=799 --user-group -- racksail-mail",
		"/usr/sbin/useradd --no-create-home --shell /usr/sbin/nologin -K SUB_UID_COUNT=0 -K SUB_GID_COUNT=0 --system -K SYS_GID_MAX=799 --uid 650 --user-group -- racksail-share-anna",
		"/usr/sbin/useradd --no-create-home --shell /usr/sbin/nologin -K SUB_UID_COUNT=0 -K SUB_GID_COUNT=0 --system --uid 640 --gid 641 -- racksail-dav",
		"/usr/sbin/groupadd --system -K SYS_GID_MAX=799 -- racksail-shares",
		"/usr/sbin/groupadd --system --gid 641 -- racksail-dav",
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

// Two that install the same archive at once both have it installed, though
// only the first to finish puts it in place.
func TestInstallArchiveTwiceAtOnce(t *testing.T) {
	const program = "ELF"
	var asked sync.WaitGroup
	asked.Add(2)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Neither is there yet when both ask for it.
		asked.Done()
		asked.Wait()
		io.WriteString(w, program)
	}))
	defer srv.Close()
	root := testRoot(t)
	b := NewWith(Options{Root: root, Runner: &fakeRunner{}, Systemd: &fakeSystemd{}, HTTP: srv.Client()})
	sum := sha256.Sum256([]byte(program))
	a := system.Archive{URL: srv.URL + "/tool", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(program)),
		Format: system.FormatFile, Executable: true, Dest: "/opt/racksail/runtimes/tool/1.0.0"}
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- b.Packages.InstallArchive(context.Background(), a) }()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Errorf("installing it twice at once: %v", err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(root, "opt/racksail/runtimes/tool"))
	if err != nil || len(entries) != 1 {
		t.Errorf("installing it left %v, %v", entries, err)
	}
}

// testSubvolume is a subvolume of a disk: the ID of the one it is in, and its
// path from that one.
type testSubvolume struct {
	id, in uint64
	path   string
	system.Subvolume
}

// testKernel says what the kernel would of the subvolumes on a machine's
// disks, by the disks' devices.
type testKernel struct {
	mounts []mountEntry
	disks  map[string][]testSubvolume
	broken error
}

// full is the path of a subvolume from the top of its disk.
func (k *testKernel) full(device string, id uint64) string {
	i := slices.IndexFunc(k.disks[device], func(sv testSubvolume) bool { return sv.id == id })
	if i < 0 {
		return "/"
	}
	return path.Join(k.full(device, k.disks[device][i].in), k.disks[device][i].path)
}

// place says which disk an open directory is on, and where from its top.
func (k *testKernel) place(dir *fdDir) (string, string) {
	m, ok := holdingMount(k.mounts, dir.path)
	if !ok || m.FSType != "btrfs" {
		return "", ""
	}
	return m.Source, path.Join(m.Root, strings.TrimPrefix(dir.path, m.Target))
}

func (k *testKernel) at(dir *fdDir) (system.Subvolume, bool, error) {
	device, full := k.place(dir)
	if full == "/" {
		return system.Subvolume{ID: topLevelID}, true, nil
	}
	for _, sv := range k.disks[device] {
		if k.full(device, sv.id) == full {
			is := sv.Subvolume
			is.ID = sv.id
			return is, true, nil
		}
	}
	return system.Subvolume{}, false, nil
}

func (k *testKernel) all(dir *fdDir) ([]nestedSubvolume, error) {
	device, _ := k.place(dir)
	var out []nestedSubvolume
	for _, sv := range k.disks[device] {
		one := nestedSubvolume{Subvolume: sv.Subvolume, in: sv.in}
		one.ID, one.Path = sv.id, sv.path
		out = append(out, one)
	}
	return out, k.broken
}

// withSubvolumes gives a machine mounts and the subvolumes of its disks. Each
// has a directory wherever a mount shows it.
func withSubvolumes(t *testing.T, b *system.Backend, root, mountinfo string, disks map[string][]testSubvolume) *testKernel {
	t.Helper()
	write(t, root, "/proc/self/mountinfo", mountinfo)
	k := &testKernel{mounts: parseMountinfo([]byte(mountinfo)), disks: disks}
	for _, m := range k.mounts {
		dirs := []string{m.Target}
		for _, sv := range disks[m.Source] {
			if full := k.full(m.Source, sv.id); isUnderPath(full, m.Root) {
				dirs = append(dirs, path.Join(m.Target, strings.TrimPrefix(full, m.Root)))
			}
		}
		for _, dir := range dirs {
			if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	b.Btrfs.(*btrfs).kernel = k
	return k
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

// Whichever mount of a disk is asked about, each subvolume that a mount shows
// has the path where it can be reached, and what the kernel says of it. Those
// that no mount shows, or that something else hides, aren't listed.
func TestWhereSubvolumesAre(t *testing.T) {
	forged := "x\nID 261 gen 40 top level 258 uuid - path @srv/accounts/shop"
	disks := map[string][]testSubvolume{
		"/dev/vda3": {
			{id: 256, in: 5, path: "@"},
			{id: 257, in: 5, path: "@log"},
			{id: 258, in: 5, path: "@srv"},
			{id: 259, in: 5, path: "@snapshots"},
			{id: 260, in: 256, path: "var/lib/machines"},
			{id: 261, in: 258, path: "accounts/blog"},
			{id: 262, in: 261, path: "Filme/Film.[1080p] 2"},
			{id: 263, in: 262, path: "a/b"},
			{id: 264, in: 259, path: "racksail/bkrun_1/srv-racksail-abdff825", Subvolume: system.Subvolume{
				UUID: "11111111-0000-0000-0000-000000000264", ParentUUID: "11111111-0000-0000-0000-000000000258", ReadOnly: true, CreatedAt: time.Date(2026, 12, 22, 18, 0, 7, 0, time.UTC),
			}},
			{id: 265, in: 258, path: "@snapshots/films"},
			{id: 266, in: 259, path: "films"},
			{id: 267, in: 5, path: "@old"},
			{id: 268, in: 267, path: "accounts/blog"},
			{id: 269, in: 261, path: forged},
			{id: 270, in: 258, path: "shares/films"},
			{id: 271, in: 999, path: "in one that went"},
		},
		"/dev/vdb": {
			{id: 256, in: 5, path: "films"},
			{id: 257, in: 256, path: "old"},
			{id: 258, in: 5, path: ".snapshots/racksail/bkrun_1/films-1"},
		},
		"/dev/vdc": {
			{id: 300, in: 5, path: "a, b"},
			{id: 301, in: 300, path: "c"},
		},
	}
	want := map[string]map[uint64]string{
		"/dev/vda3": {
			256: "/", 257: "/var/log", 258: "/srv/racksail", 259: "/.snapshots", 260: "/var/lib/machines", 261: "/srv/racksail/accounts/blog",
			262: "/srv/racksail/accounts/blog/Filme/Film.[1080p] 2", 263: "/srv/racksail/accounts/blog/Filme/Film.[1080p] 2/a/b",
			264: "/.snapshots/racksail/bkrun_1/srv-racksail-abdff825", 265: "/srv/racksail/@snapshots/films", 266: "/.snapshots/films",
			269: "/srv/racksail/accounts/blog/" + forged,
		},
		"/dev/vdb": {256: "/mnt/racksail/tank/films", 257: "/mnt/racksail/tank/films/old", 258: "/mnt/racksail/tank/.snapshots/racksail/bkrun_1/films-1"},
		"/dev/vdc": {300: "/mnt/racksail/named", 301: "/mnt/racksail/named/c"},
	}
	mounts := `22 1 0:21 /@ / rw,noatime shared:1 - btrfs /dev/vda3 rw,subvolid=256,subvol=/@
23 22 0:21 /@log /var/log rw,noatime shared:2 - btrfs /dev/vda3 rw,subvolid=257,subvol=/@log
24 22 0:21 /@srv /srv/racksail rw,noatime shared:3 - btrfs /dev/vda3 rw,subvolid=258,subvol=/@srv
25 22 0:21 /@snapshots /.snapshots rw,noatime shared:4 - btrfs /dev/vda3 rw,subvolid=259,subvol=/@snapshots
26 22 0:40 / /mnt/racksail/tank rw,noatime shared:5 - btrfs /dev/vdb rw,subvolid=5,subvol=/
27 22 0:41 /a,\040b /mnt/racksail/named rw,noatime shared:6 - btrfs /dev/vdc rw,subvolid=300,subvol=/a,\040b
28 24 259:3 / /srv/racksail/shares rw,noatime shared:7 - xfs /dev/vdd rw
29 22 259:1 / /boot/efi rw,relatime shared:8 - vfat /dev/vda2 rw
`
	b, _, _, root := newTestBackend(t, nil)
	withSubvolumes(t, b, root, mounts, disks)
	for asked, device := range map[string]string{
		"/": "/dev/vda3", "/srv/racksail": "/dev/vda3", "/srv/racksail/accounts": "/dev/vda3", "/srv/racksail/accounts/blog/Filme": "/dev/vda3", "/.snapshots": "/dev/vda3", "/srv/racksail/not/there": "/dev/vda3",
		"/.snapshots/racksail/bkrun_1": "/dev/vda3", "/var/log": "/dev/vda3", "/mnt/racksail/tank": "/dev/vdb", "/mnt/racksail/tank/films": "/dev/vdb", "/mnt/racksail/named": "/dev/vdc",
	} {
		svs, err := b.Btrfs.Subvolumes(t.Context(), asked)
		if err != nil {
			t.Fatalf("asked about %s: %v", asked, err)
		}
		got := map[uint64]string{}
		for _, sv := range svs {
			got[sv.ID] = sv.Path
			if i := slices.IndexFunc(disks[device], func(o testSubvolume) bool { return o.id == sv.ID }); sv.UUID != disks[device][i].UUID || sv.ParentUUID != disks[device][i].ParentUUID ||
				sv.ReadOnly != disks[device][i].ReadOnly || !sv.CreatedAt.Equal(disks[device][i].CreatedAt) {
				t.Errorf("asked about %s, subvolume %d is %+v", asked, sv.ID, sv)
			}
		}
		if !maps.Equal(got, want[device]) {
			t.Errorf("asked about %s, there are\n%v, not\n%v", asked, got, want[device])
		}
		if !slices.IsSortedFunc(svs, func(a, b system.Subvolume) int { return cmp.Compare(a.ID, b.ID) }) {
			t.Errorf("asked about %s, they come as %+v", asked, svs)
		}
	}
	if _, err := b.Btrfs.Subvolumes(t.Context(), "/boot/efi"); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("asked about a disk that isn't Btrfs: %v", err)
	}
	// What is mounted over a mount hides all that one shows, unless another
	// shows it as well.
	withSubvolumes(t, b, root, mounts+`30 26 259:4 / /mnt/racksail/tank rw,noatime shared:9 - xfs /dev/vde rw
31 22 0:40 /films /mnt/films rw,noatime shared:10 - btrfs /dev/vdb rw,subvolid=256,subvol=/films
32 31 259:5 / /mnt/films/old rw,noatime shared:11 - xfs /dev/vdf rw
33 22 0:40 /films /srv/films rw,noatime shared:12 - btrfs /dev/vdb rw,subvolid=256,subvol=/films
`, disks)
	svs, err := b.Btrfs.Subvolumes(t.Context(), "/mnt/films")
	if err != nil || len(svs) != 2 || svs[0].Path != "/mnt/films" || svs[1].Path != "/srv/films/old" {
		t.Errorf("a disk of which most is hidden has %+v, %v", svs, err)
	}
	if _, err := b.Btrfs.Subvolumes(t.Context(), "/mnt/racksail/tank"); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("asked about what is mounted over it: %v", err)
	}
}

// A folder that an app, an SFTP login or the VMs' storage uses is mounted for
// them too, and an administrator may show one elsewhere. Each subvolume is
// where it was made all the same, or what is in it would be missing from
// backups and its volume would look like a plain folder.
func TestSubvolumesInUseAreWhereTheyWereMade(t *testing.T) {
	disks := map[string][]testSubvolume{
		"/dev/vda3": {
			{id: 256, in: 5, path: "@"}, {id: 258, in: 5, path: "@srv"}, {id: 259, in: 5, path: "@snapshots"}, {id: 261, in: 258, path: "accounts/blog"},
			{id: 262, in: 258, path: "vms/pool"}, {id: 263, in: 262, path: "virtual-machines/desk"}, {id: 264, in: 259, path: "racksail/bkrun_1/blog-1"},
		},
		"/dev/vdb": {{id: 256, in: 5, path: "films"}, {id: 257, in: 256, path: "old"}, {id: 258, in: 5, path: "photos"}},
	}
	own := `22 1 0:21 /@ / rw,noatime shared:1 - btrfs /dev/vda3 rw,subvolid=256,subvol=/@
23 22 0:21 /@srv /srv/racksail rw,noatime shared:2 - btrfs /dev/vda3 rw,subvolid=258,subvol=/@srv
24 22 0:21 /@snapshots /.snapshots rw,noatime shared:3 - btrfs /dev/vda3 rw,subvolid=259,subvol=/@snapshots
`
	tank := "25 22 0:40 / /mnt/racksail/tank rw,noatime shared:4 - btrfs /dev/vdb rw,subvolid=5,subvol=/\n"
	users := `40 22 0:21 /@srv/accounts/blog /run/racksail-sftp/blog-anna/files rw,nosuid,nodev,noexec shared:2 - btrfs /dev/vda3 rw,subvolid=261,subvol=/@srv/accounts/blog
41 22 0:40 /films /run/racksail-pins/docker/plex/1 ro,nosuid,nodev shared:4 - btrfs /dev/vdb rw,subvolid=256,subvol=/films
42 22 0:21 /@srv/vms/pool /var/lib/incus/storage-pools/racksail rw,noatime shared:2 - btrfs /dev/vda3 rw,subvolid=262,subvol=/@srv/vms/pool
43 22 0:40 /films /srv/films rw,noatime shared:4 - btrfs /dev/vdb rw,subvolid=256,subvol=/films
`
	system := map[uint64]string{
		256: "/", 258: "/srv/racksail", 259: "/.snapshots", 261: "/srv/racksail/accounts/blog", 262: "/srv/racksail/vms/pool",
		263: "/srv/racksail/vms/pool/virtual-machines/desk", 264: "/.snapshots/racksail/bkrun_1/blog-1",
	}
	b, _, _, root := newTestBackend(t, nil)
	for _, tc := range []struct {
		mounts, asked string
		want          map[uint64]string
	}{
		{own + tank + users, "/", system},
		{own + tank + users, "/srv/racksail/accounts", system},
		{own + tank + users, "/.snapshots/racksail", system},
		{own + tank + users, "/mnt/racksail/tank", map[uint64]string{256: "/mnt/racksail/tank/films", 257: "/mnt/racksail/tank/films/old", 258: "/mnt/racksail/tank/photos"}},
		{own + tank + users, "/srv/films", map[uint64]string{256: "/srv/films", 257: "/srv/films/old", 258: "/mnt/racksail/tank/photos"}},
		// One mounted again while an app has it comes after what the app has.
		{own + users[:strings.LastIndex(users, "43 ")] + tank, "/mnt/racksail/tank", map[uint64]string{256: "/mnt/racksail/tank/films", 257: "/mnt/racksail/tank/films/old", 258: "/mnt/racksail/tank/photos"}},
		// What only the app has is there.
		{own + users[:strings.LastIndex(users, "43 ")], "/run/racksail-pins/docker/plex/1", map[uint64]string{256: "/run/racksail-pins/docker/plex/1", 257: "/run/racksail-pins/docker/plex/1/old"}},
	} {
		withSubvolumes(t, b, root, tc.mounts, disks)
		svs, err := b.Btrfs.Subvolumes(t.Context(), tc.asked)
		got := map[uint64]string{}
		for _, sv := range svs {
			got[sv.ID] = sv.Path
		}
		if err != nil || !maps.Equal(got, tc.want) {
			t.Errorf("asked about %s, there are\n%v, %v, not\n%v\nwith the mounts\n%s", tc.asked, got, err, tc.want, tc.mounts)
		}
	}
}

// A list that can't be had is an error, not an empty one, which would leave
// what is in subvolumes out of backups without a word.
func TestSubvolumesThatCannotBeListed(t *testing.T) {
	b, _, _, root := newTestBackend(t, nil)
	k := withSubvolumes(t, b, root, "33 22 0:40 / /mnt/racksail/tank rw,noatime - btrfs /dev/sda rw,subvolid=5,subvol=/\n", map[string][]testSubvolume{"/dev/sda": {{id: 256, in: 5, path: "a"}}})
	k.broken = syscall.EIO
	if svs, err := b.Btrfs.Subvolumes(t.Context(), "/mnt/racksail/tank"); !errors.Is(err, syscall.EIO) || len(svs) > 0 {
		t.Errorf("subvolumes that can't be listed: %+v, %v", svs, err)
	}
}

// Whoever nests subvolumes deeper than any path goes loses only those from the
// list, and nobody else's.
func TestSubvolumesDeeperThanAnyPath(t *testing.T) {
	var all []nestedSubvolume
	for id := uint64(300); id < 100300; id++ {
		all = append(all, nestedSubvolume{Subvolume: system.Subvolume{ID: id, Path: "d"}, in: max(id-1, 299)})
	}
	all[0].in = 5
	all = append(all, nestedSubvolume{Subvolume: system.Subvolume{ID: 100300, Path: "a/b"}, in: 5}, nestedSubvolume{Subvolume: system.Subvolume{ID: 100301, Path: "c"}, in: 100300})
	from := fromTop(all)
	if len(from) != 1+maxPath/2+2 || from[301] != "/d/d" || from[100301] != "/a/b/c" {
		t.Errorf("%d have a path, and two of them %q and %q", len(from), from[301], from[100301])
	}
}

// treeItem is an item of the tree a filesystem has its subvolumes in.
type treeItem struct {
	id     uint64
	kind   uint32
	offset uint64
	data   []byte
}

// searchTree finds items the way the kernel does: from the first one asked for
// on, as many as fit.
func searchTree(tree []treeItem) func(*treeSearch) error {
	return func(args *treeSearch) error {
		n, buf := uint32(0), args.Found[:0]
		for _, it := range tree {
			key := []uint64{it.id, uint64(it.kind), it.offset}
			if slices.Compare(key, []uint64{args.MinID, uint64(args.MinType), args.MinOffset}) < 0 || slices.Compare(key, []uint64{args.MaxID, uint64(args.MaxType), args.MaxOffset}) > 0 {
				continue
			}
			if n == args.Num || len(buf)+32+len(it.data) > len(args.Found) {
				break
			}
			buf = binary.NativeEndian.AppendUint64(buf, 41) // the generation
			buf = binary.NativeEndian.AppendUint64(buf, it.id)
			buf = binary.NativeEndian.AppendUint64(buf, it.offset)
			buf = binary.NativeEndian.AppendUint32(buf, it.kind)
			buf = binary.NativeEndian.AppendUint32(buf, uint32(len(it.data)))
			buf = append(buf, it.data...)
			n++
		}
		args.Num = n
		return nil
	}
}

// The kernel's own tree says what each subvolume is and where, a page at a
// time, whatever its name.
func TestReadSubvolumes(t *testing.T) {
	describes := func(id uint64, readOnly bool, created uint64) treeItem {
		item := make([]byte, 439)
		if readOnly {
			item[208] = 1
		}
		item[247+15], item[263+15], item[279] = byte(id), byte(id+1), 0x20
		binary.LittleEndian.PutUint64(item[339:], created)
		binary.LittleEndian.PutUint32(item[347:], 5)
		return treeItem{id: id, kind: 132, offset: 7, data: item}
	}
	isIn := func(id, in, dir uint64, name string) treeItem {
		item := binary.LittleEndian.AppendUint64(nil, dir)
		item = binary.LittleEndian.AppendUint64(item, 3)
		item = binary.LittleEndian.AppendUint16(item, uint16(len(name)))
		return treeItem{id: id, kind: 144, offset: in, data: append(item, name...)}
	}
	tree := []treeItem{{id: 1, kind: 132, data: make([]byte, 439)}, {id: 5, kind: 132, data: make([]byte, 439)}, {id: 5, kind: 156, offset: 256, data: make([]byte, 19)}}
	var want []nestedSubvolume
	for id := uint64(257); id < 357; id++ {
		name := fmt.Sprintf("film %d\nID 5 gen 1 top level 5 path @srv", id)
		tree = append(tree, describes(id, id%2 == 0, 1798000000+id), isIn(id, id-251, id%3, name))
		if id%3 == 1 {
			name = "a/b/" + name
		}
		want = append(want, nestedSubvolume{in: id - 251, Subvolume: system.Subvolume{
			ID: id, Path: name, UUID: fmt.Sprintf("00000000-0000-0000-0000-%012x", byte(id)), ParentUUID: fmt.Sprintf("00000000-0000-0000-0000-%012x", byte(id+1)),
			ReceivedUUID: "20000000-0000-0000-0000-000000000000", ReadOnly: id%2 == 0, CreatedAt: time.Unix(int64(1798000000+id), 5).UTC(),
		}})
	}
	// One that a kernel before 3.6 made is described with less.
	tree = append(tree, treeItem{id: 390, kind: 132, data: describes(390, true, 0).data[:239]}, isIn(390, 5, 256, "old"))
	want = append(want, nestedSubvolume{in: 5, Subvolume: system.Subvolume{ID: 390, Path: "old", ReadOnly: true}})
	// These are left out: one that was deleted, one whose directory went, one
	// too deep for a path, one that nothing describes, and one of the kernel's
	// own.
	tree = append(tree, describes(400, false, 1), describes(401, false, 1), isIn(401, 5, 90, "gone"), describes(402, false, 1), isIn(402, 5, 91, "deep"), isIn(403, 5, 256, "what"),
		treeItem{id: 1<<64 - 9, kind: 132, data: make([]byte, 439)})
	lookup := func(args *dirLookup) error {
		switch args.Dir {
		case 90:
			return syscall.ENOENT
		case 91:
			return syscall.ENAMETOOLONG
		case 1:
			copy(args.Path[:], "a/b/")
		}
		return nil
	}
	got, err := readSubvolumes(searchTree(tree), lookup)
	if err != nil || len(got) != len(want) {
		t.Fatalf("the tree has %d subvolumes, %v, not %d", len(got), err, len(want))
	}
	for i, sv := range got {
		if sv != want[i] {
			t.Fatalf("a subvolume is\n%+v, not\n%+v", sv, want[i])
		}
	}

	if _, err := readSubvolumes(func(*treeSearch) error { return syscall.EPERM }, lookup); !errors.Is(err, syscall.EPERM) {
		t.Errorf("a tree that can't be searched: %v", err)
	}
	if _, err := readSubvolumes(searchTree(tree), func(*dirLookup) error { return syscall.EIO }); !errors.Is(err, syscall.EIO) {
		t.Errorf("a directory that can't be looked up: %v", err)
	}
	if _, err := readSubvolumes(func(args *treeSearch) error { binary.NativeEndian.PutUint32(args.Found[28:], 1<<20); return nil }, lookup); err == nil {
		t.Error("an item longer than the answer is no error")
	}
	if _, err := readSubvolumes(searchTree([]treeItem{describes(256, false, 1), {id: 256, kind: 144, offset: 5, data: make([]byte, 17)}}), lookup); err == nil {
		t.Error("an item without all it should have is no error")
	}
	// The last item there can be is no reason to search for it again and again.
	n := 0
	if _, err := readSubvolumes(func(args *treeSearch) error {
		if n++; n > 3 {
			t.Fatal("it searches on and on")
		}
		return searchTree([]treeItem{{id: 256, kind: 144, offset: 1<<64 - 1, data: make([]byte, 19)}})(args)
	}, lookup); err != nil {
		t.Error(err)
	}
}

// A server that runs from a USB stick has its data pool mounted for its own
// start as well, and its own folders on it where they belong.
func TestWhereSubvolumesOfAStickServerAre(t *testing.T) {
	disks := map[string][]testSubvolume{"/dev/sda": {
		{id: 256, in: 5, path: "photos"}, {id: 257, in: 5, path: ".racksail/home"}, {id: 258, in: 257, path: "sam"}, {id: 259, in: 5, path: ".racksail/var-lib.partial"},
	}}
	mounts := []string{
		"30 22 0:40 / /run/racksail-usb/pool rw,noatime - btrfs /dev/sda rw,subvolid=5,subvol=/\n",
		"31 22 0:40 /.racksail /run/racksail-usb/data rw,noatime - btrfs /dev/sda rw,subvolid=5,subvol=/\n",
		"32 22 0:40 /.racksail/home /home rw,noatime - btrfs /dev/sda rw,subvolid=257,subvol=/.racksail/home\n",
		"33 22 0:40 / /mnt/racksail/tank rw,noatime - btrfs /dev/sda rw,subvolid=5,subvol=/\n",
	}
	b, _, _, root := newTestBackend(t, nil)
	for n, want := range map[int][]string{
		3: {"/run/racksail-usb/pool/photos", "/home", "/home/sam", "/run/racksail-usb/data/var-lib.partial"},
		4: {"/mnt/racksail/tank/photos", "/home", "/home/sam", "/mnt/racksail/tank/.racksail/var-lib.partial"},
	} {
		withSubvolumes(t, b, root, strings.Join(mounts[:n], ""), disks)
		svs, err := b.Btrfs.Subvolumes(t.Context(), "/run/racksail-usb/pool")
		var got []string
		for _, sv := range svs {
			got = append(got, sv.Path)
		}
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("with %d mounts, they are at %q, %v, not %q", n, got, err, want)
		}
	}
}

// A snapshot is of the subvolume that was asked for, or it goes: btrfs follows
// a symbolic link that was put in the subvolume's place meanwhile.
func TestSnapshotsAreOfWhatWasAskedFor(t *testing.T) {
	const source, other, dest = "/srv/racksail/accounts/blog/mine", "/srv/racksail/accounts/shop", "/.snapshots/racksail/bkrun_1/mine-1"
	uuid := func(id uint64) string { return fmt.Sprintf("11111111-0000-0000-0000-%012d", id) }
	var k *testKernel
	var root string
	swap := false
	var ran []string
	b, _, _, root := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		ran = append(ran, strings.Join(cmd.Args, " "))
		if cmd.Args[1] == "snapshot" {
			of := uuid(262)
			if swap {
				of = uuid(261)
			}
			k.disks["/dev/vda3"] = append(k.disks["/dev/vda3"], testSubvolume{id: 270, in: 259, path: "racksail/bkrun_1/mine-1", Subvolume: system.Subvolume{UUID: uuid(270), ParentUUID: of}})
			return system.Output{}, os.MkdirAll(filepath.Join(root, dest), 0o755)
		}
		return system.Output{}, nil
	})
	mounts := `21 1 0:21 /@ / rw,noatime shared:1 - btrfs /dev/vda3 rw,subvolid=256,subvol=/@
22 21 0:21 /@srv /srv/racksail rw,noatime shared:3 - btrfs /dev/vda3 rw,subvolid=258,subvol=/@srv
23 21 0:21 /@snapshots /.snapshots rw,noatime shared:4 - btrfs /dev/vda3 rw,subvolid=259,subvol=/@snapshots
`
	set := func() {
		ran = nil
		k = withSubvolumes(t, b, root, mounts, map[string][]testSubvolume{"/dev/vda3": {
			{id: 256, in: 5, path: "@", Subvolume: system.Subvolume{UUID: uuid(256)}},
			{id: 258, in: 5, path: "@srv", Subvolume: system.Subvolume{UUID: uuid(258)}}, {id: 259, in: 5, path: "@snapshots", Subvolume: system.Subvolume{UUID: uuid(259)}},
			{id: 261, in: 258, path: "accounts/shop", Subvolume: system.Subvolume{UUID: uuid(261)}}, {id: 262, in: 258, path: "accounts/blog/mine", Subvolume: system.Subvolume{UUID: uuid(262)}},
		}})
	}
	took := "subvolume snapshot -r -- " + source + " " + dest
	set()
	if err := b.Btrfs.Snapshot(t.Context(), source, dest, true); err != nil || !slices.Equal(ran, []string{took}) {
		t.Errorf("a snapshot: %q, %v", ran, err)
	}
	if sv, ok, err := b.Btrfs.(*btrfs).subvolume("/"); err != nil || !ok || sv.ID != 256 {
		t.Errorf("the system's subvolume is %+v, %v, %v", sv, ok, err)
	}
	set()
	swap = true
	if err := b.Btrfs.Snapshot(t.Context(), source, dest, true); !errors.Is(err, system.ErrInvalid) || !slices.Equal(ran, []string{took, "subvolume delete -- " + dest}) {
		t.Errorf("a snapshot of what took the subvolume's place: %q, %v", ran, err)
	}
	set()
	if err := os.Symlink("../shop", filepath.Join(root, "srv/racksail/accounts/blog/link")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/srv/racksail/accounts/blog/link", "/srv/racksail/accounts/blog", "/srv/racksail/accounts/blog/none"} {
		if err := b.Btrfs.Snapshot(t.Context(), p, dest, true); !errors.Is(err, system.ErrNotFound) || len(ran) > 0 {
			t.Errorf("a snapshot of %s: %q, %v", p, ran, err)
		}
	}
	if sv, ok, err := b.Btrfs.(*btrfs).subvolume(other); err != nil || !ok || sv.ID != 261 || sv.Path != other {
		t.Errorf("the other subvolume is %+v, %v, %v", sv, ok, err)
	}
}

// What the kernel tells about a subvolume has the size its struct has, and is
// read from where it is in it.
func TestWhatTheKernelSaysOfASubvolume(t *testing.T) {
	var info subvolumeInfo
	if size := unsafe.Sizeof(info); size != 504 {
		t.Errorf("it is %d bytes, not 504", size)
	}
	for name, tc := range map[string]struct{ is, want uintptr }{
		"flags": {unsafe.Offsetof(info.Flags), 288}, "uuid": {unsafe.Offsetof(info.UUID), 296}, "parent_uuid": {unsafe.Offsetof(info.ParentUUID), 312},
		"received_uuid": {unsafe.Offsetof(info.ReceivedUUID), 328}, "otime": {unsafe.Offsetof(info.CreatedAt), 392},
	} {
		if tc.is != tc.want {
			t.Errorf("%s is at %d, not %d", name, tc.is, tc.want)
		}
	}
	if sv := info.subvolume(); sv != (system.Subvolume{}) {
		t.Errorf("nothing is read as %+v", sv)
	}
	info.ID, info.Flags = 270, 1
	info.UUID = [16]byte{0x0a, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 0xff}
	info.ParentUUID[15], info.ReceivedUUID[0] = 1, 0x20
	info.CreatedAt = subvolumeTime{Sec: 1798000007, Nsec: 5}
	want := system.Subvolume{
		ID: 270, UUID: "0a010203-0405-0607-0809-0a0b0c0d0eff", ParentUUID: "00000000-0000-0000-0000-000000000001", ReceivedUUID: "20000000-0000-0000-0000-000000000000",
		ReadOnly: true, CreatedAt: time.Unix(1798000007, 5).UTC(),
	}
	if sv := info.subvolume(); sv != want {
		t.Errorf("it is read as %+v, not %+v", sv, want)
	}
}

func TestBtrfsParsing(t *testing.T) {
	mounts := parseMountinfo([]byte(`22 1 0:21 /@ / rw,noatime shared:1 - btrfs /dev/nvme0n1p2 rw,compress=zstd:1,subvolid=256,subvol=/@
23 22 0:21 /@srv /srv/racksail rw,noatime shared:2 - btrfs /dev/nvme0n1p2 rw,subvolid=258,subvol=/@srv
24 22 259:1 / /boot/efi rw,relatime shared:3 - vfat /dev/nvme0n1p1 rw
25 22 0:21 /@data /mnt/racksail/my\040data rw shared:4 - btrfs /dev/nvme0n1p2 rw,subvolid=259,subvol=/@data
`))
	if len(mounts) != 4 || mounts[3].Target != "/mnt/racksail/my data" || mounts[1].Root != "/@srv" {
		t.Fatalf("mountinfo = %+v", mounts)
	}
	if m, ok := holdingMount(mounts, "/srv/racksail/accounts/blog"); !ok || m.Target != "/srv/racksail" {
		t.Errorf("the mount holding an account = %+v", m)
	}
	if m, ok := holdingMount(mounts, "/boot/efi/EFI"); !ok || m.FSType != "vfat" {
		t.Errorf("the mount holding the EFI partition = %+v", m)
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
	// What a program leaves behind may have its output for ever.
	left := system.Command{Path: "/bin/sh", Args: []string{"-c", "sleep 60 & echo started; exit 3"}, OutputWait: 50 * time.Millisecond}
	began := time.Now()
	out, err = r.Run(ctx, left)
	if !errors.As(err, &exitErr) || exitErr.ExitCode != 3 || string(out.Stdout) != "started\n" || time.Since(began) > 30*time.Second {
		t.Errorf("a program that left another behind = %q, %v after %v", out.Stdout, err, time.Since(began))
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

// A command that is given up while it waits for a unit takes the unit with
// it, and one that ends by itself leaves systemd alone.
func TestUnitsWaitedForAreStopped(t *testing.T) {
	const unit = "racksail-backup-check-usb-1a2b3c4d.service"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b, _, sd, _ := newTestBackend(t, func(system.Command) (system.Output, error) {
		cancel()
		return system.Output{}, &system.ExitError{Program: "/usr/bin/systemd-run", ExitCode: -1, Signal: syscall.SIGKILL}
	})
	wait := system.Command{Path: "/usr/bin/systemd-run", Args: []string{"--wait", "--pipe", "--unit=" + strings.TrimSuffix(unit, ".service"), "--", "/bin/true"}}
	if _, err := b.Exec.Run(ctx, wait); err == nil || len(sd.ops) > 0 {
		t.Errorf("without the unit there: %v, %q", err, sd.ops)
	}
	sd.props[unit] = map[string]any{"LoadState": "loaded", "ActiveState": "active", "SubState": "running"}
	if _, err := b.Exec.Run(ctx, wait); err == nil || !slices.Equal(sd.ops, []string{"stop " + unit}) {
		t.Errorf("with the unit there: %v, %q", err, sd.ops)
	}
}
