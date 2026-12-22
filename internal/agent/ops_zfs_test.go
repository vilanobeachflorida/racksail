package agent

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// listDownloads counts how often a simulated server downloaded its package
// lists.
func listDownloads(m *sim.Machine) int {
	n := 0
	for _, c := range m.Calls() {
		if c.Area == "packages" && c.Op == "update_index" {
			n++
		}
	}
	return n
}

// installedNames lists which of some packages a simulated server has.
func installedNames(t *testing.T, m *sim.Machine, names ...string) []string {
	t.Helper()
	pkgs, err := m.Backend().Packages.Installed(context.Background(), names...)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, p := range pkgs {
		out = append(out, p.Name)
	}
	slices.Sort(out)
	return out
}

// Contrib is turned on from the Debian mirrors the server's own sources
// name, for ZFS alone, once; a check changes nothing.
func TestEnsureZFSSource(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	b := m.Backend()
	res, err := EnsureZFSSource.Call(ctx, c, Empty{}, CallOptions{Check: true})
	if err != nil || !res.Changed || len(res.Effects) != 1 ||
		res.Effects[0].Source != "http://deb.debian.org/debian http://security.debian.org/debian-security" {
		t.Fatalf("the check = %+v, %v", res, err)
	}
	if _, err := b.Files.Stat(ctx, system.ZFSSourcesFile); !errors.Is(err, system.ErrNotFound) || listDownloads(m) != 0 {
		t.Fatalf("the check wrote the sources (%v) or downloaded the lists %d times", err, listDownloads(m))
	}
	if _, err := b.Packages.Candidates(ctx, "zfs-dkms"); !errors.Is(err, system.ErrNotFound) {
		t.Fatalf("ZFS without contrib: %v", err)
	}
	if res, err := EnsureZFSSource.Call(ctx, c, Empty{}, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("turning contrib on = %+v, %v", res, err)
	}
	sources, err := b.Files.ReadFile(ctx, system.ZFSSourcesFile, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"\nTypes: deb\nURIs: http://deb.debian.org/debian\nSuites: trixie trixie-updates\nComponents: contrib\nSigned-By: /usr/share/keyrings/debian-archive-keyring.gpg\n",
		"\nTypes: deb\nURIs: http://security.debian.org/debian-security\nSuites: trixie-security\nComponents: contrib\nSigned-By: /usr/share/keyrings/debian-archive-keyring.gpg\n",
	} {
		if !strings.Contains(string(sources), want) {
			t.Errorf("the sources don't have %q:\n%s", want, sources)
		}
	}
	if prefs, err := b.Files.ReadFile(ctx, system.ZFSPrefsFile, 0); err != nil || !strings.Contains(string(prefs), "Package: src:zfs-linux\n") {
		t.Errorf("the pin: %v\n%s", err, prefs)
	}
	if listDownloads(m) != 1 {
		t.Errorf("the lists were downloaded %d times", listDownloads(m))
	}
	if _, err := b.Packages.Candidates(ctx, "zfs-dkms", "zfsutils-linux"); err != nil {
		t.Errorf("ZFS with contrib: %v", err)
	}
	if res, err := EnsureZFSSource.Call(ctx, c, Empty{}, CallOptions{}); err != nil || res.Changed || listDownloads(m) != 1 {
		t.Errorf("again = %+v, %v, after %d downloads", res, err, listDownloads(m))
	}

	// Someone turns contrib on for everything: Racksail's files go, and
	// ZFS comes from the server's own sources.
	err = b.Files.WriteFile(ctx, system.AptSourcesList, []byte("deb http://deb.debian.org/debian trixie main contrib\n"), 0o644, system.Owner{})
	if err != nil {
		t.Fatal(err)
	}
	res, err = EnsureZFSSource.Call(ctx, c, Empty{}, CallOptions{})
	if err != nil || !res.Changed || len(res.Effects) != 2 {
		t.Fatalf("with contrib on = %+v, %v", res, err)
	}
	for _, name := range []string{system.ZFSSourcesFile, system.ZFSPrefsFile} {
		if _, err := b.Files.Stat(ctx, name); !errors.Is(err, system.ErrNotFound) {
			t.Errorf("%s is still there: %v", name, err)
		}
	}
	if _, err := b.Packages.Candidates(ctx, "zfs-dkms"); err != nil {
		t.Errorf("ZFS from the server's own contrib: %v", err)
	}
	if res, err := EnsureZFSSource.Call(ctx, c, Empty{}, CallOptions{}); err != nil || res.Changed {
		t.Errorf("again with contrib on = %+v, %v", res, err)
	}
}

// Of the sources in apt's one-line format, the Debian mirrors are the ones
// signed with Debian's keyring, or with no keyring named, at an address
// that is Debian's or a mirror's; a disc and another vendor's repository
// aren't, and backports are left out.
func TestEnsureZFSSourceFromOneLineSources(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	b := m.Backend()
	list := `# deb cdrom:[Debian GNU/Linux 13.0.0 _Trixie_]/ trixie main
deb cdrom:[Debian GNU/Linux 13.0.0 _Trixie_]/ trixie main
deb http://ftp.us.debian.org/debian/ trixie main non-free-firmware
deb-src http://ftp.us.debian.org/debian/ trixie main
deb [arch=amd64 signed-by=/usr/share/keyrings/debian-archive-keyring.gpg] http://10.0.0.5:3142/debian-security trixie-security main
deb http://ftp.us.debian.org/debian/ trixie-updates main # the updates
deb http://ftp.us.debian.org/debian/ trixie-backports main
deb [signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/debian trixie stable
`
	err := errors.Join(b.Files.Remove(ctx, system.AptSourceDir+"/debian.sources"),
		b.Files.WriteFile(ctx, system.AptSourcesList, []byte(list), 0o644, system.Owner{}))
	if err != nil {
		t.Fatal(err)
	}
	if res, err := EnsureZFSSource.Call(ctx, c, Empty{}, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("= %+v, %v", res, err)
	}
	sources, err := b.Files.ReadFile(ctx, system.ZFSSourcesFile, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := "\nTypes: deb\nURIs: http://ftp.us.debian.org/debian/\nSuites: trixie\nComponents: contrib\n" +
		"\nTypes: deb\nURIs: http://10.0.0.5:3142/debian-security\nSuites: trixie-security\nComponents: contrib\nSigned-By: /usr/share/keyrings/debian-archive-keyring.gpg\n" +
		"\nTypes: deb\nURIs: http://ftp.us.debian.org/debian/\nSuites: trixie-updates\nComponents: contrib\n"
	if _, body, _ := strings.Cut(string(sources), "keeps apt from installing anything else from it.\n"); body != want {
		t.Errorf("the sources are\n%s\nwant\n%s", body, want)
	}

	// A server with no Debian mirror to add contrib from says so.
	err = b.Files.WriteFile(ctx, system.AptSourcesList, []byte("deb cdrom:[Debian GNU/Linux 13.0.0 _Trixie_]/ trixie main\n"), 0o644, system.Owner{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureZFSSource.Call(ctx, c, Empty{}, CallOptions{}); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "no Debian mirror") {
		t.Errorf("without a mirror: %v", err)
	}
}

// A server that runs from a USB stick has ZFS in its image, and the steps
// that set ZFS up on one installed to a disk leave it as it is.
func TestZFSStepsOnAStick(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "stick", Stick: true})
	c := NewLocal(m.Backend(), nil)
	for _, op := range []*Op[Empty, Result]{EnsureZFSSource, InstallKernelHeaders} {
		if res, err := op.Call(ctx, c, Empty{}, CallOptions{}); err != nil || res.Changed {
			t.Errorf("%+v, %v", res, err)
		}
	}
	if _, err := m.Backend().Files.Stat(ctx, system.ZFSSourcesFile); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("a stick has contrib: %v", err)
	}
}

// The headers come for the kernel that runs and, with their flavor's
// package, for every kernel update; the module is compiled where it is
// missing, and loads once Secure Boot trusts its key.
func TestZFSModuleOps(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	b := m.Backend()
	facts, err := b.Facts.Facts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	running := facts.Kernel
	if _, err := EnsureZFSModule.Call(ctx, c, Empty{}, CallOptions{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("loading ZFS before it is installed: %v", err)
	}
	if res, err := EnsureZFSModule.Call(ctx, c, Empty{}, CallOptions{Check: true}); err != nil || !res.Changed {
		t.Errorf("a check before ZFS is installed = %+v, %v", res, err)
	}
	res, err := InstallKernelHeaders.Call(ctx, c, Empty{}, CallOptions{Check: true})
	if err != nil || !res.Changed || len(installedNames(t, m, "linux-headers-"+running)) != 0 {
		t.Fatalf("the check = %+v, %v", res, err)
	}
	if res, err := InstallKernelHeaders.Call(ctx, c, Empty{}, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("installing the headers = %+v, %v", res, err)
	}
	if got := installedNames(t, m, "linux-headers-"+running, "linux-headers-amd64"); len(got) != 2 {
		t.Errorf("installed %q", got)
	}
	if res, err := InstallKernelHeaders.Call(ctx, c, Empty{}, CallOptions{}); err != nil || res.Changed {
		t.Errorf("again = %+v, %v", res, err)
	}
	steps := []Step{
		EnsureZFSSource.Step(Empty{}),
		InstallPackages.Step(InstallPackagesInput{Packages: []system.PackageRequest{{Name: "zfs-dkms"}, {Name: "zfsutils-linux"}}}),
	}
	if _, err := Execute(ctx, c, steps, CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureZFSModule.Call(ctx, c, Empty{}, CallOptions{}); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "enroll") {
		t.Fatalf("before Secure Boot trusts the key: %v", err)
	}
	if err := b.ZFS.EnrollKey(ctx, "one-time password"); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureZFSModule.Call(ctx, c, Empty{}, CallOptions{}); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "restart the server and confirm") {
		t.Fatalf("with the key waiting to be enrolled: %v", err)
	}
	m.Reboot()
	if res, err := EnsureZFSModule.Call(ctx, c, Empty{}, CallOptions{}); err != nil || res.Changed {
		t.Fatalf("with the key enrolled = %+v, %v", res, err)
	}

	// A kernel update without its headers' package leaves the next kernel
	// without the module, which a restart can't load.
	if err := b.Packages.Remove(ctx, false, "linux-headers-amd64"); err != nil {
		t.Fatal(err)
	}
	m.OfferUpgrade("linux-image-amd64", "6.12.57-1")
	if err := b.Packages.Upgrade(ctx, true); err != nil {
		t.Fatal(err)
	}
	const next = "6.12.57+deb13-amd64"
	if st, _ := b.ZFS.Status(ctx); st.NextKernel() != next || st.ModuleFor(next) || !st.Loaded {
		t.Fatalf("after the kernel update: %+v", st)
	}
	// Setting ZFS up again brings the next kernel's headers with their
	// flavor's package, which compile the module for it.
	res, err = InstallKernelHeaders.Call(ctx, c, Empty{}, CallOptions{})
	if err != nil || !res.Changed {
		t.Fatalf("headers for the next kernel = %+v, %v", res, err)
	}
	if got := installedNames(t, m, "linux-headers-"+next, "linux-headers-amd64"); len(got) != 2 {
		t.Errorf("installed %q", got)
	}
	if st, _ := b.ZFS.Status(ctx); !st.ModuleFor(next) {
		t.Fatalf("the next kernel has no module: %+v", st)
	}
	m.Reboot()
	if res, err := EnsureZFSModule.Call(ctx, c, Empty{}, CallOptions{}); err != nil || res.Changed {
		t.Fatalf("on the new kernel = %+v, %v", res, err)
	}

	// One whose module failed to compile has it compiled when ZFS is set up
	// again, and what the compiler said when it fails.
	if err := b.Packages.Remove(ctx, false, "linux-headers-amd64"); err != nil {
		t.Fatal(err)
	}
	m.OfferUpgrade("linux-image-amd64", "6.12.63-1")
	if err := b.Packages.Upgrade(ctx, true); err != nil {
		t.Fatal(err)
	}
	m.Reboot()
	const newest = "6.12.63+deb13-amd64"
	m.FailZFSBuild(newest, true)
	if _, err := InstallKernelHeaders.Call(ctx, c, Empty{}, CallOptions{}); err == nil || !strings.Contains(err.Error(), "dkms") {
		t.Fatalf("headers whose module fails to compile: %v", err)
	}
	if res, err := EnsureZFSModule.Call(ctx, c, Empty{}, CallOptions{Check: true}); err != nil || !slices.ContainsFunc(res.Effects, func(e system.Effect) bool {
		return e.Action == "compile-module" && e.Detail == newest
	}) {
		t.Errorf("the check = %+v, %v", res, err)
	}
	if _, err := EnsureZFSModule.Call(ctx, c, Empty{}, CallOptions{}); err == nil || !strings.Contains(err.Error(), system.ZFSBuildLog) {
		t.Errorf("a module that fails to compile: %v", err)
	}
	m.FailZFSBuild(newest, false)
	if res, err := EnsureZFSModule.Call(ctx, c, Empty{}, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("compiled again = %+v, %v", res, err)
	}
	if st, _ := b.ZFS.Status(ctx); !st.Loaded {
		t.Errorf("not loaded: %+v", st)
	}
}

// A server that hasn't restarted since a kernel update has ZFS compiled for
// the kernel it starts with next, as Debian's archive has no other's
// headers, and is told to restart; before the update it is told to install
// it.
func TestZFSAfterAKernelUpdate(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	b := m.Backend()
	facts, _ := b.Facts.Facts(ctx)
	m.OfferUpgrade("linux-image-amd64", "6.12.57-1")
	m.OfferUpgrade("linux-headers-amd64", "6.12.57-1")
	if _, err := EnsureZFSSource.Call(ctx, c, Empty{}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallKernelHeaders.Call(ctx, c, Empty{}, CallOptions{}); !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "install the updates") {
		t.Fatalf("headers the archive no longer has: %v", err)
	}
	if err := b.Packages.Upgrade(ctx, true); err != nil {
		t.Fatal(err)
	}
	const next = "6.12.57+deb13-amd64"
	if res, err := InstallKernelHeaders.Call(ctx, c, Empty{}, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("after the update = %+v, %v", res, err)
	}
	if got := installedNames(t, m, "linux-headers-"+facts.Kernel, "linux-headers-"+next, "linux-headers-amd64"); !slices.Equal(got, []string{"linux-headers-" + next, "linux-headers-amd64"}) {
		t.Errorf("installed %q", got)
	}
	_, err := InstallPackages.Call(ctx, c, InstallPackagesInput{Packages: []system.PackageRequest{{Name: "zfs-dkms"}, {Name: "zfsutils-linux"}}}, CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.ZFS.EnrollKey(ctx, "one-time password"); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureZFSModule.Call(ctx, c, Empty{}, CallOptions{}); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "restart the server to load it") {
		t.Errorf("before the restart: %v", err)
	}
	m.Reboot()
	if res, err := EnsureZFSModule.Call(ctx, c, Empty{}, CallOptions{}); err != nil || res.Changed {
		t.Errorf("after the restart = %+v, %v", res, err)
	}
}

// Setting ZFS up again, as each resync of a ZFS pool does, doesn't fail
// while the kernel that runs has the module, though Debian's archive no
// longer has the headers of the kernel the server starts with next.
func TestZFSHeadersTheArchiveNoLongerHas(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	b := m.Backend()
	steps := []Step{
		EnsureZFSSource.Step(Empty{}),
		InstallKernelHeaders.Step(Empty{}),
		InstallPackages.Step(InstallPackagesInput{Packages: []system.PackageRequest{{Name: "zfs-dkms"}, {Name: "zfsutils-linux"}}}),
		EnsureZFSModule.Step(Empty{}),
	}
	if err := b.ZFS.EnrollKey(ctx, "one-time password"); err == nil {
		t.Fatal("enrolled a key before DKMS made one")
	}
	if _, err := Execute(ctx, c, steps[:3], CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	if err := b.ZFS.EnrollKey(ctx, "one-time password"); err != nil {
		t.Fatal(err)
	}
	m.Reboot()
	if err := b.Packages.Remove(ctx, false, "linux-headers-amd64"); err != nil {
		t.Fatal(err)
	}
	m.OfferUpgrade("linux-image-amd64", "6.12.57-1")
	if err := b.Packages.Upgrade(ctx, true); err != nil {
		t.Fatal(err)
	}
	m.OfferUpgrade("linux-image-amd64", "6.12.63-1")
	if _, err := Execute(ctx, c, steps, CallOptions{}, nil); err != nil {
		t.Fatalf("setting ZFS up again: %v", err)
	}
	if got := installedNames(t, m, "linux-headers-6.12.57+deb13-amd64", "linux-headers-6.12.63+deb13-amd64", "linux-headers-amd64"); !slices.Equal(got, []string{"linux-headers-6.12.63+deb13-amd64", "linux-headers-amd64"}) {
		t.Errorf("installed %q", got)
	}
	if st, _ := b.ZFS.Status(ctx); !st.Loaded || st.ModuleFor(st.NextKernel()) {
		t.Errorf("%+v", st)
	}
}
