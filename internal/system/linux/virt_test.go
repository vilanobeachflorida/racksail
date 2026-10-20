package linux

import (
	"bufio"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lxc/incus/v6/shared/api"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

func TestParseQemuImgInfo(t *testing.T) {
	info, err := parseQemuImgInfo([]byte(`{"virtual-size": 68719476736, "filename": "/a.qcow2", "format": "qcow2", "actual-size": 1288490188, "dirty-flag": false}`))
	if err != nil || info != (system.DiskImageInfo{Format: "qcow2", VirtualBytes: 64 << 30, FileBytes: 1288490188}) {
		t.Errorf("info = %+v, %v", info, err)
	}
	if _, err := parseQemuImgInfo([]byte(`{"format": "luks", "virtual-size": 1}`)); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("an encrypted image: %v", err)
	}
	if _, err := parseQemuImgInfo([]byte(`qemu-img: Could not open`)); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("not JSON: %v", err)
	}
}

// An image that names other files of the server, which qemu-img would read
// into the disk, is refused, and one that isn't its format.
func TestCheckImageAlone(t *testing.T) {
	const self = "/srv/racksail/vms/pools/default/.racksail-staging/import-1.img"
	ok := map[string]any{"format": "qcow2", "virtual-size": 1 << 30, "format-specific": map[string]any{"type": "qcow2", "data": map[string]any{"compat": "1.1"}}}
	vmdk := map[string]any{"format": "vmdk", "format-specific": map[string]any{"type": "vmdk", "data": map[string]any{"extents": []map[string]any{{"filename": self, "format": "monolithicSparse"}}}}}
	for name, c := range map[string]struct {
		info   map[string]any
		format string
		ok     bool
	}{
		"plain qcow2":    {ok, "qcow2", true},
		"one-file vmdk":  {vmdk, "vmdk", true},
		"backing file":   {map[string]any{"format": "qcow2", "backing-filename": "/etc/shadow"}, "qcow2", false},
		"full backing":   {map[string]any{"format": "qcow2", "full-backing-filename": "/dev/sda"}, "qcow2", false},
		"data file":      {map[string]any{"format": "qcow2", "format-specific": map[string]any{"data": map[string]any{"data-file": "/root/key"}}}, "qcow2", false},
		"other extents":  {map[string]any{"format": "vmdk", "format-specific": map[string]any{"data": map[string]any{"extents": []map[string]any{{"filename": "/dev/sda"}}}}}, "vmdk", false},
		"another format": {ok, "vdi", false},
	} {
		raw, _ := json.Marshal(c.info)
		if err := checkImageAlone(raw, c.format, self); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A raw image is copied as it is, and one with metadata is opened without
// a backing file, whatever it says.
func TestDiskArgs(t *testing.T) {
	if got := writeDiskArgs("raw", "/mnt/racksail/a/vdisk1.img", "/pool/root.img"); !slices.Equal(got, []string{"convert", "-n", "-f", "raw", "-O", "raw", "--", "/mnt/racksail/a/vdisk1.img", "/pool/root.img"}) {
		t.Errorf("raw = %q", got)
	}
	got := writeDiskArgs("qcow2", `/srv/racksail/vms/imports/a "b".qcow2`, "/pool/root.img")
	if len(got) != 7 || got[0] != "convert" || got[1] != "-n" || got[4] != "--" || !strings.HasPrefix(got[5], "json:") || got[6] != "/pool/root.img" {
		t.Fatalf("qcow2 = %q", got)
	}
	var opts map[string]any
	if err := json.Unmarshal([]byte(strings.TrimPrefix(got[5], "json:")), &opts); err != nil {
		t.Fatal(err)
	}
	if b, ok := opts["backing"]; !ok || b != nil || opts["driver"] != "qcow2" || opts["file"].(map[string]any)["filename"] != `/srv/racksail/vms/imports/a "b".qcow2` {
		t.Errorf("options = %v", opts)
	}
	if got := readDiskArgs("/pool/root.img", "qcow2", "/archive/disk0.qcow2"); !slices.Equal(got, []string{"convert", "-f", "raw", "-O", "qcow2", "--", "/pool/root.img", "/archive/disk0.qcow2"}) {
		t.Errorf("read = %q", got)
	}
}

// An image only root may change is read where it is; any other is copied
// where only root can change it first.
func TestStageImage(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the test checks files of a user other than root")
	}
	root := t.TempDir()
	v := newVirt(&host{root: root})
	write(t, root, "/mnt/racksail/a/disk.qcow2", "QFI\xfb")
	staged, cleanup, err := v.stageImage("/mnt/racksail/a/disk.qcow2", "/pool")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(staged, "/pool/.racksail-staging/import-") {
		t.Errorf("staged at %s", staged)
	}
	data, err := os.ReadFile(filepath.Join(root, staged))
	if err != nil || string(data) != "QFI\xfb" {
		t.Errorf("the copy = %q, %v", data, err)
	}
	cleanup()
	if _, err := os.Stat(filepath.Join(root, staged)); err == nil {
		t.Error("the copy stayed")
	}
	if err := os.Symlink(filepath.Join(root, "etc/shadow"), filepath.Join(root, "mnt/racksail/a/link.qcow2")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := v.stageImage("/mnt/racksail/a/link.qcow2", "/pool"); err == nil {
		t.Error("an image through a symlink was read")
	}
}

func TestParseHugepages(t *testing.T) {
	h := parseHugepages("MemTotal:       65537000 kB\nHugePages_Total:    4096\nHugePages_Free:     1024\nHugepagesize:       2048 kB\n")
	if h != (system.HugepagesFact{PageBytes: 2 << 20, Total: 4096, Free: 1024}) {
		t.Errorf("hugepages = %+v", h)
	}
}

func TestParsePCIIDs(t *testing.T) {
	db := "# pci.ids\n10de  NVIDIA Corporation\n\t2684  AD102 [GeForce RTX 4090]\n\t\t10de 167c  RTX 4090 Founders Edition\n\t22ba  AD102 High Definition Audio Controller\n8086  Intel Corporation\n\t125c  Ethernet Controller I226-V\nC 00  Unclassified device\n\t00  Non-VGA unclassified device\n"
	vendors, devices := parsePCIIDs(bufio.NewScanner(strings.NewReader(db)), map[string]bool{"10de": true})
	if vendors["10de"] != "NVIDIA Corporation" || devices["10de:2684"] != "AD102 [GeForce RTX 4090]" || devices["10de:22ba"] == "" || len(devices) != 2 || vendors["8086"] != "" {
		t.Errorf("vendors = %v, devices = %v", vendors, devices)
	}
}

// The PCI and USB devices of the server are read from sysfs, with their
// IOMMU groups, drivers and names.
func TestHostDevices(t *testing.T) {
	root := t.TempDir()
	f := &facts{h: &host{root: root}}
	dev := "/sys/bus/pci/devices/0000:01:00.0"
	write(t, root, dev+"/vendor", "0x10de\n")
	write(t, root, dev+"/device", "0x2684\n")
	write(t, root, dev+"/class", "0x030000\n")
	write(t, root, dev+"/numa_node", "-1\n")
	write(t, root, "/sys/kernel/iommu_groups/14/type", "DMA\n")
	write(t, root, "/sys/bus/pci/drivers/vfio-pci/bind", "")
	if err := os.Symlink(filepath.Join(root, "sys/kernel/iommu_groups/14"), filepath.Join(root, dev, "iommu_group")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "sys/bus/pci/drivers/vfio-pci"), filepath.Join(root, dev, "driver")); err != nil {
		t.Fatal(err)
	}
	write(t, root, "/usr/share/misc/pci.ids", "10de  NVIDIA Corporation\n\t2684  AD102 [GeForce RTX 4090]\n")
	usb := "/sys/bus/usb/devices/1-3"
	for k, v := range map[string]string{"idVendor": "10C4", "idProduct": "ea60", "busnum": "1", "devnum": "2", "speed": "12", "product": "Sonoff Zigbee 3.0 USB Dongle Plus", "bDeviceClass": "00"} {
		write(t, root, usb+"/"+k, v+"\n")
	}
	write(t, root, "/sys/bus/usb/devices/1-3:1.0/idVendor", "10c4\n")
	// The server's root disk is on an NVMe controller behind a bridge, and
	// it is reached through one of two network cards; the other card, the
	// disk nobody uses and the virtual bridge aren't the server's.
	for _, addr := range []string{"0000:00:1d.0", "0000:3d:00.0", "0000:04:00.0", "0000:05:00.0", "0000:06:00.0"} {
		write(t, root, "/sys/bus/pci/devices/"+addr+"/class", "0x010802\n")
	}
	link := func(target, name string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(root, target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(root, target), filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	link("/sys/devices/pci0000:00/0000:00:1d.0/0000:3d:00.0/nvme/nvme0/nvme0n1", "/sys/block/nvme0n1")
	write(t, root, "/sys/devices/pci0000:00/0000:00:1d.0/0000:3d:00.0/nvme/nvme0/nvme0n1/nvme0n1p2/partition", "2\n")
	write(t, root, "/proc/self/mounts", "/dev/nvme0n1p2 / btrfs rw 0 0\nproc /proc proc rw 0 0\n")
	write(t, root, "/proc/swaps", "Filename Type Size Used Priority\n")
	link("/sys/devices/pci0000:00/0000:04:00.0/ata1/host0/target0:0:0/0:0:0:0/block/sda", "/sys/block/sda")
	link("/sys/devices/pci0000:00/0000:05:00.0/net/enp5s0", "/sys/class/net/enp5s0")
	link("/sys/devices/pci0000:00/0000:05:00.0", "/sys/devices/pci0000:00/0000:05:00.0/net/enp5s0/device")
	write(t, root, "/sys/devices/pci0000:00/0000:05:00.0/net/enp5s0/flags", "0x1003\n")
	link("/sys/devices/pci0000:00/0000:06:00.0/net/enp6s0", "/sys/class/net/enp6s0")
	link("/sys/devices/pci0000:00/0000:06:00.0", "/sys/devices/pci0000:00/0000:06:00.0/net/enp6s0/device")
	write(t, root, "/sys/devices/pci0000:00/0000:06:00.0/net/enp6s0/flags", "0x1002\n")
	link("/sys/devices/virtual/net/rsbr0", "/sys/class/net/rsbr0")
	write(t, root, "/sys/devices/virtual/net/rsbr0/flags", "0x1003\n")
	uses := map[string][]string{}
	for _, d := range f.pciDevices() {
		if len(d.HostUses) > 0 {
			uses[d.Address] = d.HostUses
		}
	}
	want := map[string][]string{"0000:00:1d.0": {"disk nvme0n1"}, "0000:3d:00.0": {"disk nvme0n1"}, "0000:05:00.0": {"network card enp5s0"}}
	if !maps.EqualFunc(uses, want, slices.Equal) {
		t.Errorf("host uses = %v, want %v", uses, want)
	}
	for _, addr := range []string{"0000:00:1d.0", "0000:3d:00.0", "0000:04:00.0", "0000:05:00.0", "0000:06:00.0"} {
		if err := os.RemoveAll(filepath.Join(root, "sys/bus/pci/devices", addr)); err != nil {
			t.Fatal(err)
		}
	}
	pci := f.pciDevices()
	if len(pci) != 1 || pci[0].IOMMUGroup != 14 || pci[0].Driver != "vfio-pci" || pci[0].Class != "0300" || pci[0].Name != "AD102 [GeForce RTX 4090]" || pci[0].Vendor != "NVIDIA Corporation" {
		t.Errorf("pci = %+v", pci)
	}
	usbs := f.usbDevices()
	if len(usbs) != 1 || usbs[0].VendorID != "10c4" || usbs[0].SpeedMbps != 12 || usbs[0].Hub {
		t.Errorf("usb = %+v", usbs)
	}
}

// An instance made from a backup gets the volumes made from the volumes'
// backups in place of those of the instance the backup was taken of.
func TestRenameVolumeSources(t *testing.T) {
	devs := api.DevicesMap{
		"root":      {"type": "disk", "path": "/", "pool": "old"},
		"disk-data": {"type": "disk", "pool": "old", "source": "web-1-data", "path": "/data"},
		"disk-logs": {"type": "disk", "pool": "old", "source": "web-1-old-logs"},
		"theirs":    {"type": "disk", "pool": "old", "source": "db-cache"},
		"nic-eth0":  {"type": "nic", "nictype": "bridged", "parent": "rsbr0"},
	}
	got := renameVolumeSources(devs, "web-2", "racksail", []string{"web-2-data", "web-2-logs", "web-2-old-logs"})
	if got["disk-data"]["source"] != "web-2-data" || got["disk-data"]["pool"] != "racksail" {
		t.Errorf("disk-data = %v", got["disk-data"])
	}
	if got["disk-logs"]["source"] != "web-2-old-logs" {
		t.Errorf("the longest ending wins: %v", got["disk-logs"])
	}
	if got["theirs"]["source"] != "db-cache" || got["theirs"]["pool"] != "old" || got["root"]["pool"] != "old" {
		t.Errorf("what isn't a volume of the backup's instance changed: %v %v", got["theirs"], got["root"])
	}
	if devs["disk-data"]["source"] != "web-1-data" {
		t.Error("the backup's devices were changed in place")
	}
}
