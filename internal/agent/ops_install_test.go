package agent

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/packaging/motd"
)

const installTestKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAILOVCx0Utmhvafzmm0HYOckUK9zP6j0GTY3znySw9HGV admin@laptop"

// The installer's operations take nothing outside the target, and refuse
// what would reach further before anything runs.
func TestInstallOperationsValidate(t *testing.T) {
	root := system.SystemSubvolume{Name: "@", Mount: "/"}
	data := system.SystemSubvolume{Name: "@srv", Mount: "/srv", Data: true}
	admin := TargetAdmin{Username: "admin", SSHKeys: []string{installTestKey}}
	setup := func(f func(*SystemSetupInput)) SystemSetupInput {
		in := SystemSetupInput{Binary: "/usr/local/bin/racksail", Source: "/usr/local/bin/racksail", Admin: admin, Enable: []string{"ssh.service"}}
		f(&in)
		return in
	}
	cases := []struct {
		name string
		in   Input
		ok   bool
	}{
		{"a target on a disk", InstallTargetInput{Devices: []string{"/dev/vda3"}, ESP: "/dev/vda2", Subvolumes: []system.SystemSubvolume{root, data}}, true},
		{"a device outside /dev", InstallTargetInput{Devices: []string{"/tmp/disk.img"}, Subvolumes: []system.SystemSubvolume{root}}, false},
		{"a device path that climbs", InstallTargetInput{Devices: []string{"/dev/../etc/shadow"}, Subvolumes: []system.SystemSubvolume{root}}, false},
		{"no root first", InstallTargetInput{Devices: []string{"/dev/vda3"}, Subvolumes: []system.SystemSubvolume{data, root}}, false},
		{"a kept root", InstallTargetInput{Devices: []string{"/dev/vda3"}, Subvolumes: []system.SystemSubvolume{{Name: "@", Mount: "/", Data: true}}}, false},
		{"a subvolume name with a slash", InstallTargetInput{Devices: []string{"/dev/vda3"}, Subvolumes: []system.SystemSubvolume{root, {Name: "@a/b", Mount: "/a"}}}, false},
		{"a relative mount", InstallTargetInput{Devices: []string{"/dev/vda3"}, Subvolumes: []system.SystemSubvolume{root, {Name: "@srv", Mount: "srv"}}}, false},

		{"Debian from its mirror", BootstrapInput{Suite: "trixie", Arch: "amd64", Mirrors: []string{"https://deb.debian.org/debian"}, SecurityMirror: "https://deb.debian.org/debian-security", Packages: []string{"linux-image-amd64"}, Components: []string{"non-free-firmware"}}, true},
		{"an FTP mirror", BootstrapInput{Suite: "trixie", Arch: "amd64", Mirrors: []string{"ftp://ftp.debian.org/debian"}, SecurityMirror: "https://deb.debian.org/debian-security"}, false},
		{"a mirror with a password", BootstrapInput{Suite: "trixie", Arch: "amd64", Mirrors: []string{"https://me:secret@mirror.example/debian"}, SecurityMirror: "https://deb.debian.org/debian-security"}, false},
		{"a mirror with spaces", BootstrapInput{Suite: "trixie", Arch: "amd64", Mirrors: []string{"https://mirror.example/debian main"}, SecurityMirror: "https://deb.debian.org/debian-security"}, false},
		{"another architecture", BootstrapInput{Suite: "trixie", Arch: "riscv64", Mirrors: []string{"https://deb.debian.org/debian"}, SecurityMirror: "https://deb.debian.org/debian-security"}, false},
		{"an unknown archive area", BootstrapInput{Suite: "trixie", Arch: "amd64", Mirrors: []string{"https://deb.debian.org/debian"}, SecurityMirror: "https://deb.debian.org/debian-security", Components: []string{"experimental"}}, false},
		{"an option as a package", BootstrapInput{Suite: "trixie", Arch: "amd64", Mirrors: []string{"https://deb.debian.org/debian"}, SecurityMirror: "https://deb.debian.org/debian-security", Packages: []string{"--allow-unauthenticated"}}, false},

		{"a configuration file", TargetFilesInput{Files: []TargetFile{{Path: "/etc/hostname", Content: []byte("web1\n"), Mode: 0o644}}}, true},
		{"a relative file", TargetFilesInput{Files: []TargetFile{{Path: "etc/hostname", Mode: 0o644}}}, false},
		{"the root itself", TargetFilesInput{Files: []TargetFile{{Path: "/", Mode: 0o644}}}, false},
		{"a file others may write", TargetFilesInput{Files: []TargetFile{{Path: "/etc/hostname", Mode: 0o666}}}, false},
		{"a set-user-ID file", TargetFilesInput{Files: []TargetFile{{Path: "/usr/bin/x", Mode: 0o755 | fs.ModeSetuid}}}, false},
		{"removing what is written", TargetFilesInput{Files: []TargetFile{{Path: "/etc/a", Mode: 0o644}}, Remove: []string{"/etc/a"}}, false},
		{"removing a path that climbs", TargetFilesInput{Files: []TargetFile{{Path: "/etc/a", Mode: 0o644}}, Remove: []string{"/etc/../../x"}}, false},

		{"an admin with a key", setup(func(*SystemSetupInput) {}), true},
		{"root as the admin", setup(func(in *SystemSetupInput) { in.Admin.Username = "root" }), false},
		{"an admin without a way in", setup(func(in *SystemSetupInput) { in.Admin.SSHKeys = nil }), false},
		{"a plain password", setup(func(in *SystemSetupInput) { in.Admin.PasswordHash = "hunter2hunter2" }), false},
		{"an MD5 crypt hash", setup(func(in *SystemSetupInput) { in.Admin.PasswordHash = "$1$saltsalt$abcdefghijklmnop" }), false},
		{"a yescrypt hash", setup(func(in *SystemSetupInput) {
			in.Admin.PasswordHash = "$y$j9T$abcdefghijklmnop$abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"
		}), true},
		{"a key with a newline", setup(func(in *SystemSetupInput) { in.Admin.SSHKeys = []string{installTestKey + "\nssh-rsa AAAA"} }), false},
		{"a handover elsewhere", setup(func(in *SystemSetupInput) { in.Handovers = []string{"/etc/shadow"} }), false},
		{"a handover below the state", setup(func(in *SystemSetupInput) { in.Handovers = []string{"/var/lib/racksail/x/../../../etc/shadow"} }), false},
		{"a relative binary", setup(func(in *SystemSetupInput) { in.Binary = "racksail" }), false},

		{"GRUB for both firmwares", BootloaderInput{Arch: "amd64", ESPs: []string{"/dev/vda2"}, BIOSDisks: []string{"/dev/vda"}}, true},
		{"BIOS on arm64", BootloaderInput{Arch: "arm64", ESPs: []string{"/dev/vda1"}, BIOSDisks: []string{"/dev/vda"}}, false},
		{"nowhere to boot from", BootloaderInput{Arch: "amd64"}, false},

		{"an installed system", MountInstalledInput{Devices: []string{"/dev/vda3"}, Subvolumes: []system.SystemSubvolume{root}}, true},
		{"an installed system off /dev", MountInstalledInput{Devices: []string{"/srv/x"}, Subvolumes: []system.SystemSubvolume{root}}, false},
		{"a new password", TargetPasswordInput{Username: "admin", PasswordHash: "$6$saltsalt$abcdefghijklmnopqrstuvwxyz"}, true},
		{"root's password", TargetPasswordInput{Username: "root", PasswordHash: "$6$saltsalt$abcdefghijklmnopqrstuvwxyz"}, false},
		{"a password in the clear", TargetPasswordInput{Username: "admin", PasswordHash: "correct horse"}, false},
		{"the console of a binary", ConsoleScreenInput{Binary: "/usr/bin/racksail"}, true},
		{"the console of a relative binary", ConsoleScreenInput{Binary: "bin/racksail"}, false},
		{"a reboot", PowerInput{Action: "reboot"}, true},
		{"a halt", PowerInput{Action: "halt"}, false},
		{"an uplink", UplinkInput{Files: map[string]string{UplinkPrefix + "uplink.network": "[Match]\nName=eno1\n\n[Network]\nDHCP=yes\n"}}, true},
		{"no uplink", UplinkInput{}, true},
		{"the network module's file", UplinkInput{Files: map[string]string{"50-racksail-eno1.network": "[Match]\nName=eno1\n"}}, false},
		{"an uplink that runs a program", UplinkInput{Files: map[string]string{UplinkPrefix + "uplink.network": "[Match]\nName=eno1\n\n[Network]\nDHCP=yes\n\n[Exec]\nExecStart=/bin/sh\n"}}, false},
	}
	for _, c := range cases {
		err := c.in.Validate()
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want ok %v", c.name, err, c.ok)
		}
	}
}

func TestKeyOnlyAdminGetsSudo(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{})
	b := m.Backend()
	for _, p := range []string{"/usr/local/bin/racksail", target("/etc/os-release"), target("/etc/passwd")} {
		if err := mkdirAll(ctx, b.Files, p[:strings.LastIndex(p, "/")]); err != nil {
			t.Fatal(err)
		}
		if err := b.Files.WriteFile(ctx, p, []byte("x\n"), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	var ran, tmpfiles []string
	m.SetProgram(progChroot, func(_ context.Context, _ *sim.Machine, cmd system.Command) (system.Output, error) {
		ran = append(ran, cmd.Args[1])
		return system.Output{}, nil
	})
	m.SetProgram(progTmpfiles, func(_ context.Context, _ *sim.Machine, cmd system.Command) (system.Output, error) {
		tmpfiles = append(tmpfiles, strings.Join(cmd.Args, " "))
		return system.Output{}, nil
	})
	c := NewLocal(b, nil)
	in := SystemSetupInput{Binary: "/usr/local/bin/racksail", Source: "/usr/local/bin/racksail", Admin: TargetAdmin{Username: "admin", SSHKeys: []string{installTestKey}}, Enable: []string{"ssh.service"}}
	if _, err := SetUpInstalledSystem.Call(ctx, c, in, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	// systemd-tmpfiles needs /proc, which the new system doesn't have
	// mounted, so it runs from outside.
	if slices.Contains(ran, progTmpfiles) || !slices.Equal(tmpfiles, []string{"--root=" + system.InstallTarget + " --create"}) {
		t.Errorf("systemd-tmpfiles ran in the new system: %v, and from outside it: %q", slices.Contains(ran, progTmpfiles), tmpfiles)
	}
	rule, err := b.Files.ReadFile(ctx, target(adminSudoers), 0)
	if err != nil || !strings.Contains(string(rule), "admin ALL=(ALL:ALL) NOPASSWD: ALL\n") {
		t.Errorf("sudoers = %q, %v", rule, err)
	}
	if st, err := b.Files.Stat(ctx, target(adminSudoers)); err != nil || st.Mode.Perm() != 0o440 {
		t.Errorf("sudoers mode = %v, %v", st.Mode, err)
	}
	if !slices.Contains(ran, progUseradd) || !slices.Contains(ran, progLocaleGen) {
		t.Errorf("ran %q", ran)
	}

	// An admin with a password uses sudo as Debian sets it up.
	if err := b.Files.Remove(ctx, target(adminSudoers)); err != nil {
		t.Fatal(err)
	}
	in.Admin.PasswordHash = "$6$saltsalt$abcdefghijklmnopqrstuvwxyz"
	if _, err := SetUpInstalledSystem.Call(ctx, c, in, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Files.Stat(ctx, target(adminSudoers)); err == nil {
		t.Error("an admin with a password got sudo without one")
	}
}

func TestConsoleOperations(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{})
	b := m.Backend()
	c := NewLocal(b, nil)
	var ran [][]string
	record := func(_ context.Context, _ *sim.Machine, cmd system.Command) (system.Output, error) {
		ran = append(ran, append([]string{cmd.Path}, cmd.Args...))
		return system.Output{}, nil
	}
	m.SetProgram(progSystemctl, record)
	m.SetProgram(progNetworkctl, record)

	if res, err := InstallConsoleScreen.Call(ctx, c, ConsoleScreenInput{Binary: "/usr/bin/racksail"}, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("install console: %+v, %v", res, err)
	}
	if script, err := b.Files.ReadFile(ctx, motd.Path, 0); err != nil || string(script) != string(motd.Script) {
		t.Errorf("motd = %q, %v", script, err)
	}
	if dropIn, err := b.Files.ReadFile(ctx, motd.ConsoleDropInPath, 0); err != nil || !strings.Contains(string(dropIn), "/usr/bin/racksail console") {
		t.Errorf("drop-in = %q, %v", dropIn, err)
	}
	if res, err := InstallConsoleScreen.Call(ctx, c, ConsoleScreenInput{Binary: "/usr/bin/racksail"}, CallOptions{}); err != nil || res.Changed {
		t.Errorf("installing the console again changed it: %+v, %v", res, err)
	}

	first := map[string]string{UplinkPrefix + "uplink.network": "[Match]\nName=eno1\n\n[Network]\nDHCP=yes\n"}
	res, err := ApplyUplink.Call(ctx, c, UplinkInput{Files: first}, CallOptions{})
	if err != nil || !res.Changed || len(res.Previous) != 0 {
		t.Fatalf("first uplink: %+v, %v", res, err)
	}
	second := map[string]string{UplinkPrefix + "uplink.network": "[Match]\nName=eno1\n\n[Network]\nAddress=203.0.113.10/24\nGateway=203.0.113.1\n"}
	res, err = ApplyUplink.Call(ctx, c, UplinkInput{Files: second}, CallOptions{})
	if err != nil || res.Previous[UplinkPrefix+"uplink.network"] != first[UplinkPrefix+"uplink.network"] {
		t.Fatalf("second uplink: %+v, %v", res, err)
	}
	// What the console keeps puts the old uplink back.
	if _, err := ApplyUplink.Call(ctx, c, UplinkInput{Files: res.Previous}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := b.Files.ReadFile(ctx, system.NetworkdDir+"/"+UplinkPrefix+"uplink.network", 0); string(got) != first[UplinkPrefix+"uplink.network"] {
		t.Errorf("rolled back to %q", got)
	}
	if _, err := ApplyUplink.Call(ctx, c, UplinkInput{Files: map[string]string{"50-racksail-x.network": "[Match]\nName=x\n"}}, CallOptions{}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("the network module's files: %v", err)
	}

	if _, err := PowerMachine.Call(ctx, c, PowerInput{Action: "poweroff"}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{progNetworkctl, "reload"}, {progNetworkctl, "reload"}, {progNetworkctl, "reload"}, {progSystemctl, "poweroff"}}
	if !slices.EqualFunc(ran, want, slices.Equal[[]string]) {
		t.Errorf("ran %q, want %q", ran, want)
	}

	// systemctl that the shutdown it asked for terminates has done what it
	// was asked, and so has one refused because that shutdown is already
	// under way; one killed for running out of time, or refused otherwise,
	// hasn't.
	inProgress := func(running string) string {
		return "Call to Reboot failed: Action " + running + " already in progress, refusing requested reboot operation.\n"
	}
	for _, tc := range []struct {
		err  *system.ExitError
		done bool
	}{
		{&system.ExitError{Program: progSystemctl, ExitCode: -1, Signal: syscall.SIGTERM}, true},
		{&system.ExitError{Program: progSystemctl, ExitCode: 1, Stderr: inProgress("reboot")}, true},
		{&system.ExitError{Program: progSystemctl, ExitCode: -1, Signal: syscall.SIGKILL}, false},
		{&system.ExitError{Program: progSystemctl, ExitCode: 1, Stderr: "Operation inhibited"}, false},
		{&system.ExitError{Program: progSystemctl, ExitCode: 1, Stderr: inProgress("suspend")}, false},
	} {
		m.FailNext("exec.run", progSystemctl, tc.err)
		res, err := PowerMachine.Call(ctx, c, PowerInput{Action: "reboot"}, CallOptions{})
		if (err == nil) != tc.done || (err == nil && !res.Changed) {
			t.Errorf("rebooting when systemctl %v: %+v, %v", tc.err, res, err)
		}
	}
}

func TestSetConsoleKeymap(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{})
	c := NewLocal(m.Backend(), nil)
	var compiled [][]string
	var loaded []string
	m.SetProgram(progCkbcomp, func(_ context.Context, _ *sim.Machine, cmd system.Command) (system.Output, error) {
		compiled = append(compiled, cmd.Args)
		return system.Output{Stdout: []byte("keymaps 0-127\nkeycode 16 = +q\n")}, nil
	})
	m.SetProgram(progLoadkeys, func(_ context.Context, _ *sim.Machine, cmd system.Command) (system.Output, error) {
		if len(cmd.Args) != 0 {
			t.Errorf("loadkeys %q", cmd.Args)
		}
		loaded = append(loaded, string(cmd.Stdin))
		return system.Output{}, nil
	})
	if res, err := SetConsoleKeymap.Call(ctx, c, ConsoleKeymapInput{Layout: "de-nodeadkeys"}, CallOptions{Check: true}); err != nil || !res.Changed || len(compiled) != 0 {
		t.Errorf("check = %+v, %v, ran %q", res, err, compiled)
	}
	if res, err := SetConsoleKeymap.Call(ctx, c, ConsoleKeymapInput{Layout: "de-nodeadkeys"}, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("de-nodeadkeys = %+v, %v", res, err)
	}
	if _, err := SetConsoleKeymap.Call(ctx, c, ConsoleKeymapInput{Layout: "gb"}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"-layout", "de", "-variant", "nodeadkeys"}, {"-layout", "gb"}}
	if !slices.EqualFunc(compiled, want, slices.Equal[[]string]) || len(loaded) != 2 || !strings.HasPrefix(loaded[0], "keymaps 0-127") {
		t.Errorf("compiled %q, loaded %q", compiled, loaded)
	}
	for _, bad := range []string{"", "DE", "de nodeadkeys", "-x", "../us"} {
		if _, err := SetConsoleKeymap.Call(ctx, c, ConsoleKeymapInput{Layout: bad}, CallOptions{}); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}
