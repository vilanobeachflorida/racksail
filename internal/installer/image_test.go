package installer

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

func TestImageVariant(t *testing.T) {
	ctx := context.Background()
	m := installerMachine(t)
	f := m.Backend().Files
	if !OnImage(ctx, f) || ImageVariant(ctx, f) != "standard" {
		t.Errorf("the simulated image is the standard one: %v %q", OnImage(ctx, f), ImageVariant(ctx, f))
	}
	if err := f.WriteFile(ctx, ReleaseFile, []byte("NAME=\"Racksail installer\"\nVARIANT_ID=\"firmware\"\n"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if got := ImageVariant(ctx, f); got != "firmware" {
		t.Errorf("variant = %q", got)
	}
	inv := inventory(t, m)
	a := &Answers{Format: 1, Mode: ModeInstall, Disks: Disks{Layout: "single", Devices: []string{"/dev/vda"}, ConfirmWipe: true}, Account: Account{Username: "admin", SSHKeys: []string{testKey}}}
	// The machine's network card and processor say which firmware it needs.
	facts := system.MachineFacts{Arch: "amd64", CPU: system.CPUInfo{Vendor: "GenuineIntel"}, PCI: []system.PCIDeviceFact{
		{Address: "0000:01:00.0", Class: "0200", Driver: "bnx2x"},
		{Address: "0000:02:00.0", Class: "0200", Driver: "bnx2x"},
		{Address: "0000:03:00.0", Class: "0108", Driver: "nvme"},
		{Address: "0000:04:00.0", Class: "0200", Driver: "r8169"},
	}}
	firmware := FirmwarePackages(facts)
	if want := []string{"firmware-bnx2x", "firmware-realtek", "intel-microcode"}; !slices.Equal(firmware, want) {
		t.Errorf("firmware = %q, want %q", firmware, want)
	}
	if got := FirmwarePackages(system.MachineFacts{Arch: "arm64", CPU: system.CPUInfo{Vendor: "ARM"}}); len(got) != 0 {
		t.Errorf("an arm64 machine with nothing that needs firmware got %q", got)
	}
	steps, err := InstallSteps(a, inv, Options{Arch: "amd64", Source: ImageSource, Firmware: firmware})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range steps {
		for _, op := range s.Ops {
			if in, ok := op.Input.(agent.BootstrapInput); ok {
				args := strings.Join(agent.MmdebstrapArgs(in, in.Mirrors[0]), " ")
				for _, want := range []string{"--components=main,non-free-firmware", "firmware-bnx2x", "intel-microcode", "trixie-security main non-free-firmware"} {
					if !strings.Contains(args, want) {
						t.Errorf("mmdebstrap %s lacks %q", args, want)
					}
				}
				if strings.Contains(args, "firmware-qlogic") {
					t.Errorf("mmdebstrap %s adds firmware the machine doesn't need", args)
				}
			}
		}
	}
}

func TestInstalledMarker(t *testing.T) {
	ctx := context.Background()
	f := installerMachine(t).Backend().Files
	if Installed(ctx, f) {
		t.Fatal("a fresh image hasn't installed anything")
	}
	if err := MarkInstalled(ctx, f); err != nil {
		t.Fatal(err)
	}
	if !Installed(ctx, f) {
		t.Error("the image forgot its install")
	}
}

func TestAnswersURL(t *testing.T) {
	cases := map[string]struct {
		cmdline, want string
		bad           bool
	}{
		"none":     {cmdline: "BOOT_IMAGE=/live/vmlinuz boot=live quiet"},
		"https":    {cmdline: "boot=live racksail.answers=https://deploy.example.test/web1.yaml quiet", want: "https://deploy.example.test/web1.yaml"},
		"http":     {cmdline: "racksail.answers=http://deploy.example.test/web1.yaml", bad: true},
		"userinfo": {cmdline: "racksail.answers=https://me:secret@deploy.example.test/a.yaml", bad: true},
		"empty":    {cmdline: "racksail.answers=", bad: true},
	}
	for name, c := range cases {
		got, err := AnswersURL(c.cmdline)
		if (err != nil) != c.bad || got != c.want {
			t.Errorf("%s: AnswersURL = %q, %v", name, got, err)
		}
	}
}

const answersYAML = `format: 1
mode: install
hostname: web1.example.test
network: {mode: dhcp}
disks: {layout: single, devices: [/dev/vda], confirmWipe: true}
account: {username: admin, githubKeys: octo-cat}
`

func TestFindAnswersOnAUSBStick(t *testing.T) {
	ctx := context.Background()
	m := installerMachine(t)
	b := m.Backend()
	if data, _, err := FindAnswers(ctx, b, ""); err != nil || data != nil {
		t.Fatalf("no stick: %q, %v", data, err)
	}
	stick := system.Disk{
		Name: "sdu", Path: "/dev/sdu", Model: "SIM USB", Serial: "SIMUSB1", SizeBytes: 8 * 1000 * 1000 * 1000, Transport: "usb", Removable: true,
		Partitions: []system.Partition{{Name: "sdu1", Path: "/dev/sdu1", Number: 1, SizeBytes: 8*1000*1000*1000 - 1<<20, FSType: "vfat", Label: "RACKSAIL", UUID: "1234-ABCD"}},
	}
	if err := m.AddDisk(stick); err != nil {
		t.Fatal(err)
	}
	if _, _, err := FindAnswers(ctx, b, ""); err == nil || !strings.Contains(err.Error(), "has no answers.yaml") {
		t.Errorf("an empty stick: %v", err)
	}
	if err := simWrite(ctx, b.Files, answersMount+"/"+AnswersFile, []byte(answersYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	data, source, err := FindAnswers(ctx, b, "boot=live")
	if err != nil || string(data) != answersYAML || source != "/dev/sdu1" {
		t.Fatalf("FindAnswers = %q, %q, %v", data, source, err)
	}
	mounts, _ := b.Mounts.List(ctx)
	for _, mt := range mounts {
		if mt.Target == answersMount {
			t.Error("the stick is still mounted")
		}
	}
}

// A virtual machine started from the installer's CD image can be given its
// answers as a second CD.
func TestFindAnswersOnACD(t *testing.T) {
	ctx := context.Background()
	m := installerMachine(t)
	b := m.Backend()
	if err := m.AddDisc(system.Disk{Name: "sr0", Model: "SIM DVD-ROM", Serial: "SIMCD1", SizeBytes: 400 << 20, FSType: "iso9660", Label: "RACKSAIL_AMD64"}); err != nil {
		t.Fatal(err)
	}
	if data, _, err := FindAnswers(ctx, b, ""); err != nil || data != nil {
		t.Fatalf("only the installer's own CD: %q, %v", data, err)
	}
	if err := m.AddDisc(system.Disk{Name: "sr1", Model: "SIM DVD-ROM", Serial: "SIMCD2", SizeBytes: 1 << 20, FSType: "iso9660", Label: "RACKSAIL"}); err != nil {
		t.Fatal(err)
	}
	if err := simWrite(ctx, b.Files, answersMount+"/"+AnswersFile, []byte(answersYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	data, source, err := FindAnswers(ctx, b, "boot=live")
	if err != nil || string(data) != answersYAML || source != "/dev/sr1" {
		t.Fatalf("FindAnswers = %q, %q, %v", data, source, err)
	}
	mounts, _ := b.Mounts.List(ctx)
	for _, mt := range mounts {
		if mt.Target == answersMount {
			t.Error("the CD is still mounted")
		}
	}
}

func TestKernelConsoles(t *testing.T) {
	cases := map[string][]string{
		"BOOT_IMAGE=/live/vmlinuz boot=live quiet splash console=ttyS0,115200n8 console=tty0": {"ttyS0,115200n8", "tty0"},
		"console=tty0 console=ttyAMA0,115200n8":                                               {"tty0", "ttyAMA0,115200n8"},
		"console=ttyS1,9600 console=tty0 console=ttyS1,9600":                                  {"tty0", "ttyS1,9600"},
		"console=hvc0":            {"hvc0"},
		"boot=live quiet":         nil,
		"console=/dev/sda1":       nil,
		"console=ttyS0;reboot":    nil,
		"console=lp0 console=tty": {"tty"},
	}
	for cmdline, want := range cases {
		if got := KernelConsoles(cmdline); !slices.Equal(got, want) {
			t.Errorf("KernelConsoles(%q) = %q, want %q", cmdline, got, want)
		}
	}
}

func TestKernelBasicGraphics(t *testing.T) {
	cases := map[string]bool{
		"BOOT_IMAGE=/live/vmlinuz boot=live nomodeset console=ttyS0,115200n8 console=tty0": true,
		"nomodeset": true,
		"BOOT_IMAGE=/live/vmlinuz boot=live quiet splash console=ttyS0,115200n8 console=tty0": false,
		"i915.nomodeset=1 nomodeset=0": false,
		"":                             false,
	}
	for cmdline, want := range cases {
		if got := KernelBasicGraphics(cmdline); got != want {
			t.Errorf("KernelBasicGraphics(%q) = %v, want %v", cmdline, got, want)
		}
	}
}

// A server installed from the image keeps the consoles the image was
// started with, GRUB's menu on the serial port among them once GRUB finds
// the port, so its boot and a login prompt show on its serial console too,
// and the basic graphics the image was started with.
func TestInstallKeepsTheConsoles(t *testing.T) {
	m := installerMachine(t)
	inv := inventory(t, m)
	a := &Answers{Format: 1, Mode: ModeInstall, Disks: Disks{Layout: "single", Devices: []string{"/dev/vda"}, ConfirmWipe: true}, Account: Account{Username: "admin", SSHKeys: []string{testKey}}}
	written := func(opts Options) map[string]agent.TargetFile {
		steps, err := InstallSteps(a, inv, opts)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]agent.TargetFile{}
		for _, s := range steps {
			for _, op := range s.Ops {
				if in, ok := op.Input.(agent.TargetFilesInput); ok {
					if err := in.Validate(); err != nil {
						t.Fatal(err)
					}
					for _, f := range in.Files {
						if f.Path == grubConsolesPath || f.Path == grubSerialPath {
							out[f.Path] = f
						}
					}
				}
			}
		}
		return out
	}
	if got := written(Options{Arch: "amd64", Source: ImageSource}); len(got) != 0 {
		t.Errorf("without consoles the installer wrote %v", slices.Collect(maps.Keys(got)))
	}
	got := written(Options{Arch: "amd64", Source: ImageSource, Consoles: []string{"ttyS0,115200n8", "tty0"}})
	consoles, serial := string(got[grubConsolesPath].Content), got[grubSerialPath]
	if want := `GRUB_CMDLINE_LINUX="$GRUB_CMDLINE_LINUX console=ttyS0,115200n8 console=tty0"` + "\n"; !strings.Contains(consoles, want) {
		t.Errorf("%s lacks %q:\n%s", grubConsolesPath, want, consoles)
	}
	// grub-mkconfig would set the port up unguarded, which a machine
	// without it shows errors for on every boot.
	if strings.Contains(consoles, "GRUB_TERMINAL") || strings.Contains(consoles, "GRUB_SERIAL_COMMAND") || strings.Contains(consoles, "nomodeset") {
		t.Errorf("%s sets GRUB's terminals or basic graphics:\n%s", grubConsolesPath, consoles)
	}
	if serial.Mode != 0o755 || !strings.HasPrefix(string(serial.Content), "#!/bin/sh\n") ||
		!strings.Contains(string(serial.Content), "cat <<'EOF'\nif serial --unit=0 --speed=115200; then\n"+
			"\tterminal_input --append serial\n\tterminal_output --append serial\nfi\nEOF\n") {
		t.Errorf("%s, mode %o:\n%s", grubSerialPath, serial.Mode, serial.Content)
	}
	got = written(Options{Arch: "arm64", Source: ImageSource, Consoles: []string{"tty0", "ttyAMA0,115200n8"}})
	if _, ok := got[grubSerialPath]; ok || !strings.Contains(string(got[grubConsolesPath].Content), "console=tty0 console=ttyAMA0,115200n8\"") {
		t.Errorf("on arm64 GRUB keeps the firmware's console:\n%s", got[grubConsolesPath].Content)
	}
	if got := string(grubSerial(Options{Consoles: []string{"tty0", "ttyS1,9600e7"}})); !strings.Contains(got, "if serial --unit=1 --speed=9600; then\n") {
		t.Errorf("a second serial port at 9600:\n%s", got)
	}
	// GRUB shows the error of a serial command that fails on every boot,
	// guarded or not, so a port the machine lacks gets no GRUB menu, while
	// the kernel keeps the console.
	got = written(Options{Arch: "amd64", Source: ImageSource, Consoles: []string{"ttyS0,115200n8", "tty0"}, AbsentPorts: []string{"ttyS0"}})
	if _, ok := got[grubSerialPath]; ok || !strings.Contains(string(got[grubConsolesPath].Content), "console=ttyS0,115200n8 console=tty0\"") {
		t.Errorf("a machine without ttyS0: %v\n%s", slices.Collect(maps.Keys(got)), got[grubConsolesPath].Content)
	}
	if got := string(grubSerial(Options{Consoles: []string{"ttyS0,115200n8", "ttyS1,9600"}, AbsentPorts: []string{"ttyS0"}})); !strings.Contains(got, "if serial --unit=1 --speed=9600; then\n") {
		t.Errorf("the port the machine has after one it lacks:\n%s", got)
	}
	got = written(Options{Arch: "amd64", Source: ImageSource, Consoles: []string{"ttyS0,115200n8", "tty0"}, BasicGraphics: true})
	if want := `console=ttyS0,115200n8 console=tty0 nomodeset"`; !strings.Contains(string(got[grubConsolesPath].Content), want) {
		t.Errorf("%s lacks %q:\n%s", grubConsolesPath, want, got[grubConsolesPath].Content)
	}
	got = written(Options{Arch: "amd64", Source: ImageSource, BasicGraphics: true})
	if _, ok := got[grubSerialPath]; ok || !strings.Contains(string(got[grubConsolesPath].Content), `GRUB_CMDLINE_LINUX="$GRUB_CMDLINE_LINUX nomodeset"`) {
		t.Errorf("basic graphics without consoles: %v", got)
	}
}

// A serial port is absent when the kernel has no such port or found no
// UART at it, and only then.
func TestAbsentSerialPorts(t *testing.T) {
	ctx := context.Background()
	b := installerMachine(t).Backend()
	for port, typ := range map[string]string{"ttyS0": "4\n", "ttyS1": "0\n"} {
		if err := simWrite(ctx, b.Files, "/sys/class/tty/"+port+"/type", []byte(typ), 0o444); err != nil {
			t.Fatal(err)
		}
	}
	consoles := []string{"tty0", "ttyS0,115200n8", "ttyS1,9600", "ttyS2", "ttyS1", "ttyAMA0,115200n8", "hvc0"}
	if got := AbsentSerialPorts(ctx, b.Files, consoles); !slices.Equal(got, []string{"ttyS1", "ttyS2"}) {
		t.Errorf("AbsentSerialPorts(%q) = %q", consoles, got)
	}
}

// Right after the image boots, a USB stick may not have shown up when the
// installer first looks; it keeps looking until the machine has been up for
// AnswersSettle, and later starts look once.
func TestFindAnswersAtBoot(t *testing.T) {
	ctx := context.Background()
	m := installerMachine(t)
	b := m.Backend()
	// No /proc/uptime: look once.
	if data, _, err := FindAnswersAtBoot(ctx, b, "", BootWait{Every: time.Millisecond}); err != nil || data != nil {
		t.Fatalf("without an uptime: %q, %v", data, err)
	}
	if err := simWrite(ctx, b.Files, "/proc/uptime", []byte("4.25 3.10\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	if up, ok := Uptime(ctx, b.Files); !ok || up != 4250*time.Millisecond {
		t.Fatalf("Uptime = %v, %v", up, ok)
	}
	stick := system.Disk{
		Name: "sdu", Path: "/dev/sdu", Model: "SIM USB", Serial: "SIMUSB3", SizeBytes: 8 * 1000 * 1000 * 1000, Transport: "usb", Removable: true,
		FSType: "vfat", Label: "RACKSAIL", UUID: "9876-ABCD",
	}
	if err := simWrite(ctx, b.Files, answersMount+"/"+AnswersFile, []byte(answersYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	plugged := make(chan error, 1)
	go func() {
		time.Sleep(30 * time.Millisecond)
		plugged <- m.AddDisk(stick)
	}()
	data, source, err := FindAnswersAtBoot(ctx, b, "", BootWait{Every: 5 * time.Millisecond})
	if err != nil || string(data) != answersYAML || source != "/dev/sdu" {
		t.Fatalf("a stick that shows up late: %q, %q, %v", data, source, err)
	}
	if err := <-plugged; err != nil {
		t.Fatal(err)
	}

	// Once the machine has been up long enough, nothing more turns up.
	other := installerMachine(t)
	if err := simWrite(ctx, other.Backend().Files, "/proc/uptime", []byte("19.99 3.10\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if data, _, err := FindAnswersAtBoot(ctx, other.Backend(), "", BootWait{Every: time.Hour}); err != nil || data != nil {
		t.Fatalf("nothing plugged in: %q, %v", data, err)
	}
	if waited := time.Since(start); waited > 5*time.Second {
		t.Errorf("waited %s past the settle time", waited)
	}
	if err := simWrite(ctx, other.Backend().Files, "/proc/uptime", []byte("3.00 3.10\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := FindAnswersAtBoot(cancelled, other.Backend(), "", BootWait{Every: time.Hour}); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled wait: %v", err)
	}
	for _, bad := range []string{"", "soon 1.0", "-3 1.0"} {
		if err := simWrite(ctx, other.Backend().Files, "/proc/uptime", []byte(bad), 0o444); err != nil {
			t.Fatal(err)
		}
		if up, ok := Uptime(ctx, other.Backend().Files); ok {
			t.Errorf("Uptime(%q) = %v", bad, up)
		}
	}
}

// The image starts the installer before the network is up, so the answers'
// URL is tried again for a while, and the person at the console is told why
// it waits.
func TestFindAnswersAtBootWaitsForTheNetwork(t *testing.T) {
	ctx := context.Background()
	m := installerMachine(t)
	const url = "https://deploy.example.test/web1.yaml"
	cmdline := "boot=live racksail.answers=" + url
	var told []string
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		time.Sleep(30 * time.Millisecond)
		m.SetDownload(url, []byte(answersYAML))
	}()
	w := BootWait{Every: 5 * time.Millisecond, Network: 10 * time.Second, Retrying: func(err error, left time.Duration) {
		told = append(told, err.Error())
		if left <= 0 || left > 10*time.Second {
			t.Errorf("tried for %s more", left)
		}
	}}
	data, source, err := FindAnswersAtBoot(ctx, m.Backend(), cmdline, w)
	<-answered
	if err != nil || string(data) != answersYAML || source != url {
		t.Fatalf("answers once the network is up: %q, %q, %v", data, source, err)
	}
	if len(told) != 1 || !strings.Contains(told[0], url) {
		t.Errorf("the console was told %q", told)
	}

	// The console is told again when the reason turns from a network
	// that isn't up to a server that answered, but not for every try.
	told = nil
	other := installerMachine(t)
	other.SetDownload(url, []byte(answersYAML))
	unreachable := &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ENETUNREACH)}
	other.FailNext("packages.fetch", url, fmt.Errorf("downloading %s: %w", url, unreachable))
	other.FailNext("packages.fetch", url, fmt.Errorf("downloading %s: %w", url, unreachable))
	other.FailNext("packages.fetch", url, fmt.Errorf("downloading %s: 404 Not Found", url))
	other.FailNext("packages.fetch", url, fmt.Errorf("downloading %s: 404 Not Found", url))
	if data, _, err := FindAnswersAtBoot(ctx, other.Backend(), cmdline, w); err != nil || string(data) != answersYAML {
		t.Fatalf("answers after the network and the server came round: %q, %v", data, err)
	}
	if len(told) != 2 || !strings.Contains(told[0], "network is unreachable") || !strings.Contains(told[1], "404 Not Found") {
		t.Errorf("the console was told %q", told)
	}

	// A URL that never answers is an error once the wait is over, and one
	// that isn't https is refused at once.
	other = installerMachine(t)
	start := time.Now()
	if _, _, err := FindAnswersAtBoot(ctx, other.Backend(), cmdline, BootWait{Every: time.Millisecond, Network: 20 * time.Millisecond}); err == nil {
		t.Error("a URL that never answers")
	}
	if waited := time.Since(start); waited > 5*time.Second {
		t.Errorf("waited %s for a URL given 20ms", waited)
	}
	if _, _, err := FindAnswersAtBoot(ctx, other.Backend(), "racksail.answers=http://deploy.example.test/a.yaml", BootWait{Every: time.Hour, Network: time.Hour}); err == nil {
		t.Error("a plain http URL")
	}
}

// A volume that can't be read right after the machine starts, as when the
// mount fails that moment, is read again until the machine has been up for
// AnswersSettle; past it, why it couldn't be read is returned. Each
// installer mounts it at a directory of its own, which it removes after.
func TestFindAnswersAtBootReadsAVolumeAgain(t *testing.T) {
	ctx := context.Background()
	if path.Dir(answersMount) != "/run/racksail/answers" || path.Base(answersMount) != strconv.Itoa(os.Getpid()) {
		t.Errorf("the answers volume is mounted at %s", answersMount)
	}
	stick := system.Disk{
		Name: "sdu", Path: "/dev/sdu", Model: "SIM USB", Serial: "SIMUSB4", SizeBytes: 8 * 1000 * 1000 * 1000, Transport: "usb", Removable: true,
		FSType: "vfat", Label: "RACKSAIL", UUID: "5555-ABCD",
	}
	m := installerMachine(t)
	b := m.Backend()
	if err := simWrite(ctx, b.Files, "/proc/uptime", []byte("4.25 3.10\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := m.AddDisk(stick); err != nil {
		t.Fatal(err)
	}
	if err := simWrite(ctx, b.Files, answersMount+"/"+AnswersFile, []byte(answersYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	busy := fmt.Errorf("mounting %s: mount: %s: /dev/sdu already mounted: %w", answersMount, answersMount, system.ErrExists)
	m.FailNext("mounts.mount", answersMount, busy)
	m.FailNext("mounts.mount", answersMount, busy)
	data, source, err := FindAnswersAtBoot(ctx, b, "", BootWait{Every: 5 * time.Millisecond})
	if err != nil || string(data) != answersYAML || source != "/dev/sdu" {
		t.Fatalf("a mount that failed at first: %q, %q, %v", data, source, err)
	}

	other := installerMachine(t)
	if err := simWrite(ctx, other.Backend().Files, "/proc/uptime", []byte("19.99 3.10\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := other.AddDisk(stick); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	data, source, err = FindAnswersAtBoot(ctx, other.Backend(), "", BootWait{Every: time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "has no answers.yaml") || source != "/dev/sdu" || data != nil {
		t.Errorf("a stick without the file: %q, %q, %v", data, source, err)
	}
	if waited := time.Since(start); waited > 5*time.Second {
		t.Errorf("waited %s past the settle time", waited)
	}
	if _, err := other.Backend().Files.Stat(ctx, answersMount); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the mount point was left behind: %v", err)
	}
	mounts, _ := other.Backend().Mounts.List(ctx)
	for _, mt := range mounts {
		if mt.Source == "/dev/sdu" {
			t.Errorf("the stick is still mounted at %s", mt.Target)
		}
	}
}

// Waiting for the network is only said to be what the installer does when
// no server answered.
func TestNetworkDown(t *testing.T) {
	dial := func(err error) error {
		return &url.Error{Op: "Get", URL: "https://deploy.example.test/web1.yaml", Err: &net.OpError{Op: "dial", Net: "tcp", Err: err}}
	}
	for name, c := range map[string]struct {
		err  error
		down bool
	}{
		"no route":         {dial(os.NewSyscallError("connect", syscall.ENETUNREACH)), true},
		"no host route":    {dial(os.NewSyscallError("connect", syscall.EHOSTUNREACH)), true},
		"no address yet":   {dial(os.NewSyscallError("connect", syscall.EADDRNOTAVAIL)), true},
		"no name server":   {dial(&net.DNSError{Err: "server misbehaving", Name: "deploy.example.test", IsTemporary: true}), true},
		"slow":             {dial(os.ErrDeadlineExceeded), true},
		"unknown name":     {dial(&net.DNSError{Err: "no such host", Name: "deploy.example.test", IsNotFound: true}), false},
		"refused":          {dial(os.NewSyscallError("connect", syscall.ECONNREFUSED)), false},
		"not found":        {errors.New("downloading https://deploy.example.test/web1.yaml: 404 Not Found"), false},
		"untrusted":        {&url.Error{Op: "Get", URL: "https://deploy.example.test/web1.yaml", Err: &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}}, false},
		"handshake failed": {&url.Error{Op: "Get", URL: "https://deploy.example.test/web1.yaml", Err: &net.OpError{Op: "remote error", Err: errors.New("tls: handshake failure")}}, false},
		"simulated":        {fmt.Errorf("downloading https://deploy.example.test/web1.yaml: %w", system.ErrNotFound), false},
	} {
		if got := NetworkDown(fmt.Errorf("fetching the answers: %w", c.err)); got != c.down {
			t.Errorf("%s: NetworkDown(%v) = %v", name, c.err, got)
		}
	}
	unreachable := dial(os.NewSyscallError("connect", syscall.ENETUNREACH))
	if got := RetryingAnswers(Words{}, unreachable, 2*time.Minute-3*time.Millisecond); !strings.Contains(got, "network is unreachable. The network may still be coming up, so the installer tries again for 2 minutes.") {
		t.Errorf("a network that isn't up: %q", got)
	}
	if got := RetryingAnswers(Words{}, errors.New("downloading https://deploy.example.test/web1.yaml: 404 Not Found"), 95*time.Second); !strings.Contains(got, "404 Not Found. The server answered, so the network is up; the installer tries again for 95 seconds") {
		t.Errorf("a server that answered: %q", got)
	}
	for d, want := range map[time.Duration]string{time.Minute: "a minute", 2 * time.Minute: "2 minutes", time.Second: "a second", 90 * time.Second: "90 seconds", 1500 * time.Millisecond: "2 seconds"} {
		if got := HumanDuration(Words{}, d); got != want {
			t.Errorf("HumanDuration(%s) = %q, want %q", d, got, want)
		}
	}
}

func TestFindAnswersAtAURL(t *testing.T) {
	ctx := context.Background()
	m := installerMachine(t)
	m.SetDownload("https://deploy.example.test/web1.yaml", []byte(answersYAML))
	data, source, err := FindAnswers(ctx, m.Backend(), "racksail.answers=https://deploy.example.test/web1.yaml")
	if err != nil || string(data) != answersYAML || source != "https://deploy.example.test/web1.yaml" {
		t.Fatalf("FindAnswers = %q, %q, %v", data, source, err)
	}
	if _, _, err := FindAnswers(ctx, m.Backend(), "racksail.answers=https://deploy.example.test/missing.yaml"); err == nil {
		t.Error("a URL that doesn't answer is an error, not an interactive install")
	}
}

func TestImportGitHubKeys(t *testing.T) {
	ctx := context.Background()
	m := installerMachine(t)
	a, err := ParseAnswers([]byte(answersYAML))
	if err != nil {
		t.Fatal(err)
	}
	other := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGGr5sCbxB2oWqYhTVuJZp7mRW2Sb4uUmPoIDkf0h0Qp"
	m.SetDownload("https://github.com/octo-cat.keys", []byte(strings.Join(strings.Fields(testKey)[:2], " ")+"\n"+other+"\n"))
	a.Account.SSHKeys = []string{testKey}
	if err := ImportGitHubKeys(ctx, m.Backend().Packages, a); err != nil {
		t.Fatal(err)
	}
	if len(a.Account.SSHKeys) != 2 || a.Account.SSHKeys[1] != other+" github.com/octo-cat" {
		t.Errorf("keys = %q", a.Account.SSHKeys)
	}

	m.SetDownload("https://github.com/octo-cat.keys", []byte("\n"))
	a.Account.SSHKeys = nil
	if err := ImportGitHubKeys(ctx, m.Backend().Packages, a); err == nil {
		t.Error("an account with no keys leaves the admin no way in")
	}
	m.SetDownload("https://github.com/octo-cat.keys", []byte("<html>rate limited</html>\n"))
	if err := ImportGitHubKeys(ctx, m.Backend().Packages, a); err == nil {
		t.Error("a page that isn't a key list is refused")
	}
}

func TestExportLog(t *testing.T) {
	ctx := context.Background()
	m := installerMachine(t)
	b := m.Backend()
	if _, err := ExportLog(ctx, b, []byte("log")); err == nil {
		t.Error("there is no stick to write to")
	}
	stick := system.Disk{
		Name: "sdu", Path: "/dev/sdu", Model: "SIM USB", Serial: "SIMUSB2", SizeBytes: 4 * 1000 * 1000 * 1000, Transport: "usb", Removable: true,
		Partitions: []system.Partition{{Name: "sdu1", Path: "/dev/sdu1", Number: 1, SizeBytes: 4*1000*1000*1000 - 1<<20, FSType: "vfat", Label: "STICK", UUID: "5678-ABCD"}},
	}
	if err := m.AddDisk(stick); err != nil {
		t.Fatal(err)
	}
	dev, err := ExportLog(ctx, b, []byte("[1/9] Partition the disks\n"))
	if err != nil || dev != "/dev/sdu1" {
		t.Fatalf("ExportLog = %q, %v", dev, err)
	}
	if got, _ := b.Files.ReadFile(ctx, usbMount+"/"+LogFile, 0); string(got) != "[1/9] Partition the disks\n" {
		t.Errorf("log = %q", got)
	}
}

// The install says the prompts the harness watches for in its answers'
// language, and the harness's answers keep English, and the image says the
// others in its terminal's, which on its consoles is English, so their
// English words are the lines in ConsoleWaits.
func TestThePromptsTheHarnessWatchesForAreTheInstallsWords(t *testing.T) {
	said := map[string]string{
		"installer.image.asking":                   NoAnswersNotice,
		"installer.image.fix_answers":              AnswersAgainPrompt,
		"installer.unattended.press_enter":         RetryPrompt,
		"installer.unattended.press_enter_restart": RestartPrompt,
	}
	for key, line := range said {
		if got := (Words{}).T(key); got != line {
			t.Errorf("the install says %q for %s in English, but the harness watches for %q", got, key, line)
		}
		if !slices.Contains(ConsoleWaits, line) {
			t.Errorf("the harness doesn't watch for %q", line)
		}
	}
	if len(said) != len(ConsoleWaits) {
		t.Errorf("the harness watches for %d lines, and the test knows the words of %d", len(ConsoleWaits), len(said))
	}
}
