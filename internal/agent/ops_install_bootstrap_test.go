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
)

const (
	lanMirror    = "http://mirror.lan:3142/debian"
	debianMirror = "https://deb.debian.org/debian"
	ftpMirror    = "https://ftp.debian.org/debian"
)

// bootstrapMachine is an installer's machine with the new system mounted
// below the target, a data subvolume and the EFI system partition below it
// holding what an earlier install left, and a network that reaches Debian's
// own mirror. Its mmdebstrap records the mirror it was given and fails
// partway, leaving half of a system behind, for the mirrors in broken.
func bootstrapMachine(t *testing.T, broken ...string) (*sim.Machine, *[]string) {
	t.Helper()
	ctx := context.Background()
	m := sim.New(sim.Options{})
	b := m.Backend()
	write := func(p, data string) {
		t.Helper()
		if err := mkdirAll(ctx, b.Files, path.Dir(p)); err != nil {
			t.Fatal(err)
		}
		if err := b.Files.WriteFile(ctx, p, []byte(data), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, mp := range []string{system.InstallTarget, target("/var/log"), target("/boot/efi")} {
		if err := mkdirAll(ctx, b.Files, mp); err != nil {
			t.Fatal(err)
		}
		if err := b.Mounts.Mount(ctx, system.Mount{Source: "tmpfs", Target: mp, FSType: "tmpfs"}); err != nil {
			t.Fatal(err)
		}
	}
	write(target("/var/log/racksail/kept.log"), "kept")
	write(target("/boot/efi/EFI/debian/grubx64.efi"), "kept")
	m.SetDownload(debianMirror+"/dists/trixie/InRelease", []byte("Origin: Debian\nCodename: trixie\n"))
	tried := &[]string{}
	m.SetProgram(progMmdebstrap, func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		i := slices.Index(cmd.Args, "--")
		source := cmd.Args[i+3]
		mirror := strings.Fields(source)[1]
		*tried = append(*tried, mirror)
		write(target("/etc/apt/sources.list"), source+"\n")
		write(target("/var/log/apt/term.log"), "installing from "+mirror+"\n")
		if slices.Contains(broken, mirror) {
			write(target("/usr/lib/x86_64-linux-gnu/half-unpacked.so"), "")
			return system.Output{ExitCode: 1, Stderr: []byte("E: Failed to fetch " + mirror + "/pool/main/b/bash/bash_5.2.37-1_amd64.deb  Connection failed\n")}, nil
		}
		write(target("/usr/bin/bash"), "")
		return system.Output{}, nil
	})
	return m, tried
}

func bootstrapInput(mirrors ...string) BootstrapInput {
	return BootstrapInput{Suite: "trixie", Arch: "amd64", Mirrors: mirrors, SecurityMirror: "https://deb.debian.org/debian-security"}
}

// A plain HTTP mirror the answers name, such as one on the local network,
// is asked whether it answers like the others, so one that doesn't gives
// way to Debian's own.
func TestBootstrapAsksPlainHTTPMirrorsFirst(t *testing.T) {
	ctx := context.Background()
	m, tried := bootstrapMachine(t)
	c := NewLocal(m.Backend(), nil)
	in := bootstrapInput(lanMirror, debianMirror)
	res, err := BootstrapDebian.Call(ctx, c, in, CallOptions{Check: true})
	if err != nil || res.Mirror != debianMirror {
		t.Errorf("an unreachable mirror on the network previews as %q, %v", res.Mirror, err)
	}
	if res, err = BootstrapDebian.Call(ctx, c, in, CallOptions{}); err != nil || res.Mirror != debianMirror {
		t.Errorf("an unreachable mirror on the network installs from %q, %v", res.Mirror, err)
	}
	if !slices.Equal(*tried, []string{debianMirror}) {
		t.Errorf("mmdebstrap tried %q", *tried)
	}

	// Once it takes connections on its port, it is the one installed from.
	m.SetReachable("mirror.lan:3142", true, "")
	if res, err := BootstrapDebian.Call(ctx, c, in, CallOptions{Check: true}); err != nil || res.Mirror != lanMirror {
		t.Errorf("a mirror on the network that answers previews as %q, %v", res.Mirror, err)
	}

	// No mirror that answers is no install.
	_, err = BootstrapDebian.Call(ctx, c, bootstrapInput("http://gone.lan/debian", ftpMirror), CallOptions{})
	if !errors.Is(err, errNoMirrorAnswers) || !strings.Contains(err.Error(), "http://gone.lan/debian: no connection to port 80") {
		t.Errorf("no mirror answering: %v", err)
	}
}

// A mirror that answers but fails partway, as one that goes away or serves
// a broken file does, gives way to the next one that answers, which
// installs on a root cleared of what the first left, while the filesystems
// mounted below it keep what they hold.
func TestBootstrapFallsBackWhenAMirrorFailsPartway(t *testing.T) {
	ctx := context.Background()
	m, tried := bootstrapMachine(t, lanMirror)
	b := m.Backend()
	m.SetReachable("mirror.lan:3142", true, "")
	c := NewLocal(b, nil)
	res, err := BootstrapDebian.Call(ctx, c, bootstrapInput(lanMirror, ftpMirror, debianMirror), CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Mirror != debianMirror || len(res.Effects) != 1 || res.Effects[0].Detail != debianMirror {
		t.Errorf("installed from %q: %+v", res.Mirror, res.Effects)
	}
	// Debian's content delivery network didn't answer, so its main archive
	// was passed over.
	if !slices.Equal(*tried, []string{lanMirror, debianMirror}) {
		t.Errorf("mmdebstrap tried %q", *tried)
	}
	exists := func(p string) bool {
		_, err := b.Files.Stat(ctx, target(p))
		return err == nil
	}
	if exists("/usr/lib/x86_64-linux-gnu") || !exists("/usr/bin/bash") {
		t.Error("the second mirror didn't install on a cleared root")
	}
	for _, p := range []string{"/var/log/racksail/kept.log", "/var/log/apt/term.log", "/boot/efi/EFI/debian/grubx64.efi"} {
		if !exists(p) {
			t.Errorf("%s, on a filesystem mounted below the root, was removed", p)
		}
	}
	sources, err := b.Files.ReadFile(ctx, target("/etc/apt/sources.list"), 0)
	if err != nil || !strings.HasPrefix(string(sources), "deb "+debianMirror+" trixie main") {
		t.Errorf("sources.list = %q, %v", sources, err)
	}

	// When every mirror fails, each one's failure is told.
	m, tried = bootstrapMachine(t, lanMirror, debianMirror)
	m.SetReachable("mirror.lan:3142", true, "")
	_, err = BootstrapDebian.Call(ctx, NewLocal(m.Backend(), nil), bootstrapInput(lanMirror, debianMirror), CallOptions{})
	if err == nil || !strings.Contains(err.Error(), "installing Debian from "+lanMirror+": ") ||
		!strings.Contains(err.Error(), "installing Debian from "+debianMirror+": ") || errors.Is(err, errNoMirrorAnswers) {
		t.Errorf("every mirror failing: %v", err)
	}
	if !slices.Equal(*tried, []string{lanMirror, debianMirror}) {
		t.Errorf("mmdebstrap tried %q", *tried)
	}

	// One that fails with none after it answering says so, not that no
	// mirror answered, since one did.
	m, _ = bootstrapMachine(t, lanMirror)
	m.SetReachable("mirror.lan:3142", true, "")
	_, err = BootstrapDebian.Call(ctx, NewLocal(m.Backend(), nil), bootstrapInput(lanMirror, ftpMirror), CallOptions{})
	if err == nil || !strings.Contains(err.Error(), "installing Debian from "+lanMirror+": ") ||
		!strings.Contains(err.Error(), "no other Debian mirror answered: "+ftpMirror) || errors.Is(err, errNoMirrorAnswers) {
		t.Errorf("a failure with no mirror left: %v", err)
	}
}

// Clearing the root removes what is on it alone: never what is mounted
// below it, however deep, nor the directories that lead there.
func TestClearRootKeepsWhatIsMountedBelowIt(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{})
	b := m.Backend()
	deep := target("/var/lib/racksail-db")
	for _, mp := range []string{system.InstallTarget, deep} {
		if err := mkdirAll(ctx, b.Files, mp); err != nil {
			t.Fatal(err)
		}
		if err := b.Mounts.Mount(ctx, system.Mount{Source: "tmpfs", Target: mp, FSType: "tmpfs"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{deep + "/mysql/ibdata1", target("/var/lib/dpkg/status"), target("/var/cache/apt/pkgcache.bin"), target("/etc/passwd")} {
		if err := mkdirAll(ctx, b.Files, path.Dir(p)); err != nil {
			t.Fatal(err)
		}
		if err := b.Files.WriteFile(ctx, p, []byte("x"), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Files.Symlink(ctx, "usr/bin", target("/bin")); err != nil {
		t.Fatal(err)
	}
	if err := clearRoot(ctx, b); err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, dir := range []string{system.InstallTarget, target("/var"), target("/var/lib")} {
		entries, err := b.Files.ReadDir(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			left = append(left, e.Path)
		}
	}
	if want := []string{target("/var"), target("/var/lib"), deep}; !slices.Equal(left, want) {
		t.Errorf("left %q, want %q", left, want)
	}
	if _, err := b.Files.Stat(ctx, deep+"/mysql/ibdata1"); err != nil {
		t.Errorf("what is mounted below the root was removed: %v", err)
	}
}
