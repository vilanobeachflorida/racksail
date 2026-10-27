package vms

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite golden files")

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	p := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(p, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("%v (run go test -update to create it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from the golden file:\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

func renderGolden(t *testing.T, name string, in renderInput) {
	t.Helper()
	out, err := renderInstance(in)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden(t, name, append(data, '\n'))
}

// Windows 11 as the template makes it: UEFI with Secure Boot and a TPM,
// the installer with the drivers in it and the drivers' image in its CD
// drives, its CPUs pinned on huge pages, a graphics card and a USB stick.
func TestRenderWindows(t *testing.T) {
	renderGolden(t, "windows11.golden.json", renderInput{
		ID: "vm_01k3windows11", Pool: "racksail", Bridges: map[string]string{"eth0": "rsbr1"},
		Media: []string{"/srv/racksail/vms/isos/iso_1-virtio.iso", "/srv/racksail/vms/isos/iso_2.iso"},
		Spec: MachineSpec{
			Name: "windows11", Type: TypeVM, OS: "windows", Description: "Gaming and office", Source: Source{Type: "empty"},
			CPUs: 4, CPUSet: []int{2, 3, 6, 7}, MemoryMB: 16384, Hugepages: true,
			Disks:     []Disk{{Name: "root", SizeGB: 128, Bus: "nvme"}, {Name: "games", SizeGB: 512, Bus: "nvme"}},
			Firmware:  Firmware{Type: "uefi", SecureBoot: true, TPM: true},
			Networks:  []NIC{{Name: "eth0", Mode: "lan", MAC: "52:54:00:3a:5c:7e"}},
			Media:     []Media{{ISO: "iso_1", Boot: true}, {ISO: "iso_2"}},
			PCI:       []PCIDevice{{Address: "0000:01:00.0", GPU: true}, {Address: "0000:01:00.1"}},
			USB:       []USBDevice{{VendorID: "10c4", ProductID: "ea60", Serial: "a2d1f4c63e10ed11b4a5d1d6c1b2c3d4"}},
			Autostart: Autostart{Enabled: true, Order: 2, DelaySeconds: 30}, State: StateRunning,
		},
	})
}

// A Debian cloud image with a user, packages and fixed addresses through
// cloud-init, a data disk, snapshots every day and live migration.
func TestRenderCloudImage(t *testing.T) {
	renderGolden(t, "debian-cloud.golden.json", renderInput{
		ID: "vm_01k3debiancloud", Pool: "racksail", Bridges: map[string]string{"eth0": "rsbr0", "eth1": "rsbr2"},
		Spec: MachineSpec{
			Name: "web1", Type: TypeVM, OS: "linux", Source: Source{Type: "image", Image: "debian/13/cloud"},
			CPUs: 2, MemoryMB: 2048, Disks: []Disk{{Name: "root", SizeGB: 20}, {Name: "data", SizeGB: 50, Bus: "virtio-blk"}},
			Firmware: Firmware{Type: "uefi", SecureBoot: true}, LiveMigration: true,
			Networks: []NIC{
				{Name: "eth0", Mode: "nat", Address: "10.64.0.20/24", Forwards: []Forward{{Protocol: "tcp", Port: 2222, ToPort: 22}}},
				{Name: "eth1", Mode: "isolated", Address: "10.64.2.5/24"},
			},
			CloudInit: &CloudInit{
				User: "ana", SSHKeys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGFw7LvwMxHf0FpGF5oxM8D5Gd+wMx3sVQyBO9g0R4e7 ana@laptop"},
				Packages: []string{"nginx", "qemu-guest-agent"}, Timezone: "Europe/Madrid",
				UserData: "runcmd:\n  - [systemctl, enable, --now, nginx]\npackages: [curl]\n",
			},
			Snapshots: SnapshotSchedule{Schedule: "daily", KeepDays: 7}, State: StateRunning,
		},
	})
}

// A system container with nesting, a directory volume and a NAT card,
// started in no particular order.
func TestRenderContainer(t *testing.T) {
	renderGolden(t, "container.golden.json", renderInput{
		ID: "vm_01k3container", Pool: "racksail", Bridges: map[string]string{"eth0": "rsbr0"},
		Spec: MachineSpec{
			Name: "builder", Type: TypeContainer, OS: "linux", Source: Source{Type: "image", Image: "ubuntu/24.04"}, Nesting: true,
			CPUs: 4, MemoryMB: 4096, Disks: []Disk{{Name: "root", SizeGB: 30}, {Name: "cache", SizeGB: 100, Path: "/var/cache/build"}},
			Networks: []NIC{{Name: "eth0", Mode: "nat"}}, PCI: []PCIDevice{{Address: "0000:00:02.0", GPU: true}},
			Snapshots: SnapshotSchedule{Schedule: "0 3 * * *", WhenStopped: true}, State: StateRunning,
		},
	})
}

// An account's machine on its own network: each card sends only from its
// MAC and fixed address and no IPv6, reaches no other card, and one whose
// address the plan hasn't given yet sends nothing at all.
func TestRenderAccountMachine(t *testing.T) {
	renderGolden(t, "account.golden.json", renderInput{
		ID: "vm_01k3account", Pool: "racksail", Account: true, Bridges: map[string]string{"eth0": "rsbr4", "eth1": "rsbr4"},
		Spec: MachineSpec{
			Name: "shop", Type: TypeVM, OS: "linux", Source: Source{Type: "image", Image: "debian/13/cloud"},
			CPUs: 2, MemoryMB: 2048, Disks: []Disk{{Name: "root", SizeGB: 20}}, Firmware: Firmware{Type: "uefi", SecureBoot: true},
			Networks: []NIC{
				{Name: "eth0", Mode: "nat", Address: "10.64.4.2/24", Forwards: []Forward{{Protocol: "tcp", Port: 2222, ToPort: 22}}},
				{Name: "eth1", Mode: "nat"},
			},
			State: StateRunning,
		},
	})
}

func TestRenderRefuses(t *testing.T) {
	base := renderInput{ID: "vm_01k3bad", Pool: "racksail", Spec: debian("bad")}
	noBridge := base
	noBridge.Spec.Networks = []NIC{{Name: "eth0", Mode: "nat"}}
	if _, err := renderInstance(noBridge); err == nil || !strings.Contains(err.Error(), "no bridge") {
		t.Errorf("a card without its bridge: %v", err)
	}
	empty := base
	empty.Spec.Type, empty.Spec.Source = TypeContainer, Source{Type: "empty"}
	if _, err := renderInstance(empty); err == nil {
		t.Error("an empty system container rendered")
	}
	schedule := base
	schedule.Spec.Snapshots.Schedule = "every tuesday"
	if _, err := renderInstance(schedule); err == nil {
		t.Error("a schedule that isn't one rendered")
	}
}

// A card's MAC address stays the same for the machine and card, in
// Incus's range, unless one is asked for.
func TestMACs(t *testing.T) {
	a, b := macFor("vm_1", NIC{Name: "eth0"}), macFor("vm_1", NIC{Name: "eth0"})
	if a != b || !strings.HasPrefix(a, "10:66:6a:") || macFor("vm_2", NIC{Name: "eth0"}) == a || macFor("vm_1", NIC{Name: "eth1"}) == a {
		t.Errorf("macs = %s %s", a, b)
	}
	if got := macFor("vm_1", NIC{Name: "eth0", MAC: "52:54:00:00:00:01"}); got != "52:54:00:00:00:01" {
		t.Errorf("a MAC asked for = %s", got)
	}
}

func TestSnapshotSchedules(t *testing.T) {
	for in, want := range map[string]string{"hourly": "@hourly", "daily": "@daily", "weekly": "@weekly", "monthly": "@monthly", "yearly": "@yearly", "0 3 * * *": "0 3 * * *", "*/15 * * * 1-5": "*/15 * * * 1-5"} {
		if got, err := snapshotSchedule(in); err != nil || got != want {
			t.Errorf("snapshotSchedule(%q) = %q, %v", in, got, err)
		}
	}
	for _, bad := range []string{"0 3 * *", "fortnightly", "0 3 * * * *", "a b c d e"} {
		if _, err := snapshotSchedule(bad); err == nil {
			t.Errorf("snapshotSchedule(%q) took it", bad)
		}
	}
}
