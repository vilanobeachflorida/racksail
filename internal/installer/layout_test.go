package installer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	file := filepath.Join("testdata", name+".golden")
	if *update {
		if err := os.WriteFile(file, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("%v (run go test -update)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from %s; run go test ./internal/installer -update after an intended change:\n%s", name, file, got)
	}
}

// installerMachine is a simulated machine as the installer image sees it:
// the image's own system on one disk and empty disks to install on.
func installerMachine(t *testing.T) *sim.Machine {
	t.Helper()
	m, err := SimulatedImage()
	if err != nil {
		t.Fatal(err)
	}
	small := system.Disk{Name: "vdc", Path: "/dev/vdc", ByID: "/dev/disk/by-id/virtio-SIM0003", Model: "SIM VIRTIO", Serial: "SIM0003", SizeBytes: 8 * 1000 * 1000 * 1000, Transport: "virtio"}
	if err := m.AddDisk(small); err != nil {
		t.Fatal(err)
	}
	return m
}

func inventory(t *testing.T, m *sim.Machine) []system.Disk {
	t.Helper()
	disks, err := m.Backend().Disks.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return disks
}

func TestPlanLayoutGolden(t *testing.T) {
	inv := inventory(t, installerMachine(t))
	cases := []struct {
		name  string
		disks Disks
		arch  string
	}{
		{"single-amd64", Disks{Layout: "single", Devices: []string{"/dev/disk/by-id/virtio-SIM0001"}}, "amd64"},
		{"single-arm64", Disks{Layout: "single", Devices: []string{"/dev/vda"}}, "arm64"},
		{"mirror-amd64", Disks{Layout: "mirror", Devices: []string{"/dev/vda", "/dev/vdb"}}, "amd64"},
		{"custom-nvme", Disks{Layout: "custom", Profile: "raid1", Devices: []string{"/dev/nvme1n1", "/dev/sda"}}, "amd64"},
	}
	for _, c := range cases {
		l, err := PlanLayout(c.disks, inv, c.arch)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		out, _ := json.MarshalIndent(l, "", "  ")
		golden(t, "layout-"+c.name, append(out, '\n'))
	}
	bad := map[string]struct {
		disks Disks
		want  error
	}{
		"the running system": {Disks{Layout: "single", Devices: []string{"/dev/nvme0n1"}}, ErrDiskInUse},
		"too small":          {Disks{Layout: "single", Devices: []string{"/dev/vdc"}}, ErrDiskTooSmall},
		"missing":            {Disks{Layout: "single", Devices: []string{"/dev/sdz"}}, ErrDiskNotFound},
		"nothing to keep":    {Disks{Layout: "single", Devices: []string{"/dev/vda"}, KeepData: true}, ErrNothingToKeep},
	}
	for name, c := range bad {
		if _, err := PlanLayout(c.disks, inv, "amd64"); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", name, err, c.want)
		}
	}
	if _, err := PlanLayout(Disks{Layout: "custom", Profile: "raid1c3", Devices: []string{"/dev/vda", "/dev/vdb"}}, inv, "amd64"); err == nil {
		t.Error("raid1c3 needs three disks")
	}
}

// describePlan writes a plan as text: each step, its operations and the
// files it writes, so a golden file shows what an install does.
func describePlan(steps []Step) []byte {
	var b bytes.Buffer
	for i, s := range steps {
		fmt.Fprintf(&b, "%d. %s\n", i+1, s.Title)
		for _, op := range s.Ops {
			if files, ok := op.Input.(agent.TargetFilesInput); ok {
				fmt.Fprintf(&b, "   %s\n", op.Op)
				for _, f := range files.Files {
					fmt.Fprintf(&b, "   --- %s (%04o)\n", f.Path, f.Mode)
					for line := range strings.SplitSeq(strings.TrimSuffix(string(f.Content), "\n"), "\n") {
						fmt.Fprintf(&b, "   | %s\n", line)
					}
				}
				continue
			}
			in, _ := json.Marshal(op.Input)
			fmt.Fprintf(&b, "   %s %s\n", op.Op, in)
		}
	}
	return b.Bytes()
}

const testKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAILOVCx0Utmhvafzmm0HYOckUK9zP6j0GTY3znySw9HGV e2e@racksail.test"

func TestInstallPlanGolden(t *testing.T) {
	inv := inventory(t, installerMachine(t))
	a, err := ParseAnswers([]byte(`
format: 1
mode: install
hostname: web1.example.test
locale: en-US
keyboard: us
channel: beta
mirror: http://mirror.example.test/debian/
network: {mode: static, address: 203.0.113.10/24, gateway: 203.0.113.1, dns: [9.9.9.9], vlan: 20, ipv6: {mode: static, address: "2001:db8::10/64", gateway: "2001:db8::1"}}
disks: {layout: mirror, devices: [/dev/vda, /dev/vdb], confirmWipe: true}
account: {username: admin, sshKeys: ["` + testKey + `"]}
`))
	if err != nil {
		t.Fatal(err)
	}
	steps, err := InstallSteps(a, inv, Options{Arch: "amd64", UEFI: true, Source: "/usr/local/bin/racksail"})
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "install-mirror-static", describePlan(steps))
}

func TestInstallOnTheSimulatedServer(t *testing.T) {
	ctx := context.Background()
	m := installerMachine(t)
	b := m.Backend()
	a, err := ParseAnswers([]byte(`
format: 1
mode: install
hostname: web1.example.test
mirror: https://unreachable.example.test/debian
network: {mode: dhcp}
disks: {layout: mirror, devices: [/dev/vda, /dev/vdb], confirmWipe: true}
account: {username: admin, sshKeys: ["` + testKey + `"]}
`))
	if err != nil {
		t.Fatal(err)
	}
	steps, err := InstallSteps(a, inventory(t, m), Options{Arch: "amd64", Source: ImageSource, MemoryBytes: 16 << 30})
	if err != nil {
		t.Fatal(err)
	}
	var bootstrap agent.BootstrapInput
	for _, s := range steps {
		for _, op := range s.Ops {
			if in, ok := op.Input.(agent.BootstrapInput); ok {
				bootstrap = in
			}
		}
	}
	for _, want := range []string{system.ZramPackage, system.TimeSyncPackage} {
		if !slices.Contains(bootstrap.Packages, want) {
			t.Errorf("the new system doesn't get %s: %v", want, bootstrap.Packages)
		}
	}
	client := agent.NewLocal(b, nil)
	var titles []string
	if err := RunSteps(ctx, client, steps, func(i int, s Step) { titles = append(titles, s.Title) }); err != nil {
		t.Fatal(err)
	}
	if len(titles) != len(steps) {
		t.Errorf("ran %v", titles)
	}
	read := func(p string) string {
		data, err := b.Files.ReadFile(ctx, filepath.Join(system.InstallTarget, p), 0)
		if err != nil {
			t.Errorf("%s: %v", p, err)
		}
		return string(data)
	}
	if got := read("/etc/hostname"); got != "web1\n" {
		t.Errorf("hostname = %q", got)
	}
	fstab := read("/etc/fstab")
	for _, want := range []string{"/var/lib/racksail-db\tbtrfs\tnoatime,subvol=/@db", "/boot/efi\tvfat"} {
		if !strings.Contains(fstab, want) {
			t.Errorf("fstab lacks %q:\n%s", want, fstab)
		}
	}
	if passwd := read("/etc/passwd"); !strings.Contains(passwd, "racksail:") || !strings.Contains(passwd, "admin:") {
		t.Errorf("passwd = %s", passwd)
	}
	if keys := read("/home/admin/.ssh/authorized_keys"); keys != testKey+"\n" {
		t.Errorf("authorized_keys = %q", keys)
	}
	if bin := read(InstalledBinary); bin != "racksail binary" {
		t.Errorf("racksail = %q", bin)
	}
	if !strings.Contains(read("/etc/apt/sources.list"), "deb https://deb.debian.org/debian trixie main") {
		t.Error("the unreachable mirror should have given way to Debian's own")
	}
	// The new system boots with Racksail's kernel and network defaults, its
	// connection tracking table sized to the machine's memory, compressed
	// swap and the clock synchronized.
	sysctl := read(system.KernelSysctlFile)
	for _, want := range []string{"net.ipv4.tcp_congestion_control = bbr\n", "net.core.default_qdisc = fq\n", "net.netfilter.nf_conntrack_max = 1048576\n"} {
		if !strings.Contains(sysctl, want) {
			t.Errorf("%s lacks %q:\n%s", system.KernelSysctlFile, want, sysctl)
		}
	}
	if !strings.Contains(read(system.ModulesLoadFile), "tcp_bbr") {
		t.Errorf("%s doesn't load BBR", system.ModulesLoadFile)
	}
	if !strings.Contains(read(system.ZramGeneratorFile), "[zram0]") {
		t.Errorf("%s doesn't set up zram", system.ZramGeneratorFile)
	}
	if !strings.Contains(read(system.TimesyncdDropIn), "debian.pool.ntp.org") {
		t.Errorf("%s doesn't name Debian's pool", system.TimesyncdDropIn)
	}
	for _, p := range []string{"/boot/efi/EFI/debian/shimx64.efi", "/boot/efi/EFI/BOOT/BOOTX64.EFI", "/boot/grub/i386-pc/core.img", "/boot/grub/grub.cfg", "/var/lib/racksail/bootstrap.json"} {
		read(p)
	}
	if _, err := b.Files.Stat(ctx, filepath.Join(system.InstallTarget, system.UnitDir, "multi-user.target.wants", PanelUnit)); err != nil {
		t.Errorf("the panel isn't enabled: %v", err)
	}
	mounts, _ := b.Mounts.List(ctx)
	for _, mt := range mounts {
		if strings.HasPrefix(mt.Target, system.InstallTarget) {
			t.Errorf("%s is still mounted", mt.Target)
		}
	}
	disks := inventory(t, m)
	found := Existing(disks)
	if len(found) != 1 || !found[0].Racksail || len(found[0].Devices) != 2 {
		t.Fatalf("found = %+v", found)
	}

	// After a failure halfway, ReleaseTarget unmounts what the install
	// mounted, and a new plan erases the filesystems it made first.
	if _, err := agent.PrepareInstallTarget.Call(ctx, client, steps[2].Ops[0].Input.(agent.InstallTargetInput), agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := ReleaseTarget(ctx, client); err != nil {
		t.Fatal(err)
	}
	if mounts, _ := b.Mounts.List(ctx); slices.ContainsFunc(mounts, func(mt system.Mount) bool { return strings.HasPrefix(mt.Target, system.InstallTarget) }) {
		t.Error("the target is still mounted after ReleaseTarget")
	}
	again, err := InstallSteps(a, inventory(t, m), Options{Arch: "amd64", Source: ImageSource})
	if err != nil {
		t.Fatal(err)
	}
	var erased []string
	for _, op := range again[0].Ops {
		if in, ok := op.Input.(agent.DeviceInput); ok {
			erased = append(erased, in.Device)
		}
	}
	// The BIOS boot partitions hold no filesystem to erase.
	if want := []string{"/dev/vda2", "/dev/vda3", "/dev/vda", "/dev/vdb2", "/dev/vdb3", "/dev/vdb"}; !slices.Equal(erased, want) {
		t.Errorf("erased %q, want %q", erased, want)
	}

	// A reinstall keeps the data subvolumes and makes the root afresh, with
	// the subvolumes the old root held inside it, as a container engine
	// leaves under /var/lib.
	if err := RunSteps(ctx, client, again, nil); err != nil {
		t.Fatal(err)
	}
	disks = inventory(t, m)
	a.Disks.KeepData, a.Disks.ConfirmWipe = true, false
	layout, err := PlanLayout(a.Disks, disks, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	// The rescue mode's mount finds every subvolume of the system.
	in := agent.MountInstalledInput{Devices: layout.Root.Devices, ESP: layout.ESPs()[0], Subvolumes: layout.Subvolumes}
	if _, err := agent.MountInstalledSystem.Call(ctx, client, in, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := ReleaseTarget(ctx, client); err != nil {
		t.Fatal(err)
	}
	// The old root holds a file and subvolumes of its own.
	if err := b.Mounts.Mount(ctx, system.Mount{Source: layout.Root.Devices[0], Target: system.InstallTarget, FSType: "btrfs", Options: []string{"subvolid=5"}}); err != nil {
		t.Fatal(err)
	}
	leftover := filepath.Join(system.InstallTarget, "@/etc/leftover")
	for _, dir := range []string{"@/etc", "@/var/lib"} {
		if err := mkdirAll(ctx, b.Files, filepath.Join(system.InstallTarget, dir)); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Files.WriteFile(ctx, leftover, []byte("old"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	for _, nested := range []string{"@/var/lib/machines", "@/var/lib/machines/web"} {
		if err := b.Btrfs.CreateSubvolume(ctx, filepath.Join(system.InstallTarget, nested)); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Mounts.Unmount(ctx, system.InstallTarget); err != nil {
		t.Fatal(err)
	}
	steps, err = InstallSteps(a, disks, Options{Arch: "amd64", Source: ImageSource})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range steps {
		if s.Title == "Partition the disks" {
			t.Error("a reinstall that keeps data mustn't partition the disks")
		}
	}
	before := len(m.Calls())
	if err := RunSteps(ctx, client, steps, nil); err != nil {
		t.Fatal(err)
	}
	var deleted, created []string
	for _, c := range m.Calls()[before:] {
		name := c.Target[strings.LastIndex(c.Target, "/")+1:]
		switch {
		case c.Area == "btrfs" && c.Op == "delete_subvolume":
			deleted = append(deleted, strings.TrimPrefix(c.Target, system.InstallTarget))
		case c.Area == "btrfs" && c.Op == "create_subvolume":
			created = append(created, name)
		}
	}
	// The root goes with what it held, deepest first, and nothing else does.
	if want := []string{"/@/var/lib/machines/web", "/@/var/lib/machines", "/@"}; !slices.Equal(deleted, want) {
		t.Errorf("deleted %q, want %q", deleted, want)
	}
	if !slices.Contains(created, "@") {
		t.Errorf("the root wasn't made afresh: created %q", created)
	}
	for _, sv := range []string{"@log", "@state", "@srv", "@db", "@snapshots"} {
		if slices.Contains(created, sv) {
			t.Errorf("%s was made again instead of kept", sv)
		}
	}
	if _, err := b.Files.Stat(ctx, leftover); err == nil {
		t.Error("the old root's files survived the reinstall")
	}
}

func TestExplain(t *testing.T) {
	err := &StepError{Title: "Install Debian 13", Err: errors.New("none of the Debian mirrors answered: x")}
	if !strings.Contains(Explain(Words{}, err), "mirrors couldn't be reached") {
		t.Errorf("explain = %q", Explain(Words{}, err))
	}
	if got := Explain(Words{}, &StepError{Title: "Unmount the new system", Err: errors.New("busy")}); !strings.HasPrefix(got, "Unmount the new system didn't work") {
		t.Errorf("explain = %q", got)
	}
}
