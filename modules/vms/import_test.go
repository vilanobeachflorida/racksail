package vms

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

func testdata(t testing.TB, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func noteCodes(imp Imported) []string {
	var out []string
	for _, n := range imp.Notes {
		out = append(out, n.Code)
	}
	return out
}

// An Unraid server's Windows 11 VM becomes a machine with its CPUs
// pinned, UEFI with Secure Boot and a TPM, its network card on the LAN
// with its MAC address, its graphics card and USB stick passed through and
// its disk image to import, and what doesn't carry over is said.
func TestParseUnraid(t *testing.T) {
	imp, err := parseLibvirt(testdata(t, "unraid-windows11.xml"), map[string]string{"/mnt/user": "/mnt/racksail/array"})
	if err != nil {
		t.Fatal(err)
	}
	s := imp.Spec
	if s.Name != "windows-11" || s.Type != TypeVM || s.OS != "windows" || s.State != StateStopped || s.Description != "Gaming and office" {
		t.Errorf("machine = %+v", s)
	}
	if s.CPUs != 4 || s.MemoryMB != 16384 || !slices.Equal(s.CPUSet, []int{2, 3, 6, 7}) || s.Hugepages {
		t.Errorf("cpu and memory = %d %d %v %v", s.CPUs, s.MemoryMB, s.CPUSet, s.Hugepages)
	}
	if s.Firmware != (Firmware{Type: "uefi", SecureBoot: true, TPM: true}) {
		t.Errorf("firmware = %+v", s.Firmware)
	}
	if len(s.Networks) != 1 || s.Networks[0].Mode != "lan" || s.Networks[0].MAC != "52:54:00:3a:5c:7e" {
		t.Errorf("networks = %+v", s.Networks)
	}
	if !slices.Equal(s.PCI, []PCIDevice{{Address: "0000:01:00.0"}, {Address: "0000:01:00.1"}}) {
		t.Errorf("pci = %+v", s.PCI)
	}
	if !slices.Equal(s.USB, []USBDevice{{VendorID: "10c4", ProductID: "ea60"}}) {
		t.Errorf("usb = %+v", s.USB)
	}
	want := ImportedDisk{Path: "/mnt/user/domains/Windows 11/vdisk1.img", Found: "/mnt/racksail/array/domains/Windows 11/vdisk1.img", Format: "raw", Bus: "sata"}
	if len(imp.Disks) != 1 || imp.Disks[0] != want {
		t.Errorf("disks = %+v", imp.Disks)
	}
	if len(s.Disks) != 1 || s.Disks[0].Name != "root" || s.Disks[0].Bus != "nvme" {
		t.Errorf("machine disks = %+v", s.Disks)
	}
	if s.Source.Type != "import" || len(s.Source.Disks) != 1 || s.Source.Disks[0] != (ImportDisk{Path: want.Found, Format: "raw"}) || !strings.Contains(s.Source.Definition, "<domain") {
		t.Errorf("source = %+v", s.Source)
	}
	if codes := noteCodes(imp); !slices.Equal(codes, []string{"bus", "cdrom", "cdrom", "graphics"}) {
		t.Errorf("notes = %v", imp.Notes)
	}
}

// A plain libvirt VM's qcow2 disks are found where they are, a whole
// disk of the source isn't imported, and its networks become NAT and an
// isolated one.
func TestParseLibvirt(t *testing.T) {
	imp, err := parseLibvirt(testdata(t, "libvirt-debian.xml"), map[string]string{"/var/lib/libvirt/images": "/srv/racksail/vms/imports/router"})
	if err != nil {
		t.Fatal(err)
	}
	s := imp.Spec
	if s.Name != "debian12-router" || s.OS != "linux" || s.CPUs != 2 || s.MemoryMB != 1024 || !s.Hugepages || s.Firmware.Type != "bios" || s.CPUSet != nil {
		t.Errorf("machine = %+v", s)
	}
	if len(imp.Disks) != 2 || imp.Disks[0].Found != "/srv/racksail/vms/imports/router/debian12-router.qcow2" || imp.Disks[1].Format != "qcow2" || imp.Disks[1].Problem != "" {
		t.Errorf("disks = %+v", imp.Disks)
	}
	if len(s.Disks) != 2 || s.Disks[0].Name != "root" || s.Disks[1].Name != "data" || s.Disks[0].Bus != "virtio-blk" {
		t.Errorf("machine disks = %+v", s.Disks)
	}
	if len(s.Networks) != 2 || s.Networks[0].Mode != "nat" || s.Networks[1].Mode != "isolated" || s.Networks[1].MAC != "52:54:00:aa:bb:02" {
		t.Errorf("networks = %+v", s.Networks)
	}
	if codes := noteCodes(imp); !slices.Equal(codes, []string{"block-disk", "network-model", "graphics"}) {
		t.Errorf("notes = %v", imp.Notes)
	}

	// Without the paths, the images are where the source had them, which
	// isn't where Racksail imports from.
	imp, err = parseLibvirt(testdata(t, "libvirt-debian.xml"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if imp.Disks[0].Problem == "" || imp.Disks[0].Found != "" {
		t.Errorf("a disk outside the imports = %+v", imp.Disks[0])
	}
	imp, _ = parseLibvirt(testdata(t, "libvirt-debian.xml"), map[string]string{"/var/lib/libvirt": "/etc"})
	if !strings.Contains(imp.Disks[0].Problem, "data disk") {
		t.Errorf("a disk mapped outside the imports = %+v", imp.Disks[0])
	}
}

func TestParseLibvirtRefuses(t *testing.T) {
	for name, xml := range map[string]string{
		"not xml":     "VM: windows",
		"no domain":   "<network><name>default</name></network>",
		"no name":     "<domain><memory>1024</memory><vcpu>1</vcpu></domain>",
		"no cpus":     "<domain><name>a</name><memory>1048576</memory><vcpu>0</vcpu></domain>",
		"no memory":   "<domain><name>a</name><memory>none</memory><vcpu>1</vcpu></domain>",
		"memory unit": "<domain><name>a</name><memory unit='parsec'>1</memory><vcpu>1</vcpu></domain>",
		"too much":    "<domain><name>a</name><memory unit='TiB'>64</memory><vcpu>1</vcpu></domain>",
		"entity":      `<!DOCTYPE d [<!ENTITY x "xx">]><domain><name>&x;</name><memory>1</memory><vcpu>1</vcpu></domain>`,
		"too large":   "<domain><name>a</name><description>" + strings.Repeat("a", maxDefinitionBytes) + "</description></domain>",
	} {
		if _, err := parseLibvirt([]byte(xml), nil); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	for in, want := range map[string]string{"Windows 11": "windows-11", "  HAOS 13.2  ": "haos-13-2", "123": "vm-123", "Ubuntu_Server (old)": "ubuntu-server-old"} {
		if got := machineName(in); got != want {
			t.Errorf("machineName(%q) = %q, want %q", in, got, want)
		}
	}
}

// A card on libvirt's default network stays behind NAT however the
// definition names it, as Unraid's VM manager names it by its bridge,
// virbr0; libvirt's other networks are isolated, and the server's own
// bridges and devices are on the LAN.
func TestParseLibvirtNetworks(t *testing.T) {
	for card, want := range map[string]string{
		"<interface type='bridge'><source bridge='virbr0'/></interface>":    "nat",
		"<interface type='network'><source network='default'/></interface>": "nat",
		"<interface type='user'/>":                                                "nat",
		"<interface type='bridge'><source bridge='virbr1'/></interface>":          "isolated",
		"<interface type='network'><source network='dmz'/></interface>":           "isolated",
		"<interface type='bridge'><source bridge='br0'/></interface>":             "lan",
		"<interface type='direct'><source dev='eth0' mode='bridge'/></interface>": "lan",
	} {
		imp, err := parseLibvirt([]byte("<domain><name>a</name><memory unit='MiB'>512</memory><vcpu>1</vcpu><devices>"+card+"</devices></domain>"), nil)
		if err != nil {
			t.Fatalf("%s: %v", card, err)
		}
		if len(imp.Spec.Networks) != 1 || imp.Spec.Networks[0].Mode != want {
			t.Errorf("%s: networks = %+v, want one %s", card, imp.Spec.Networks, want)
		}
	}
}

// Whatever the definition, reading it doesn't panic, and the machine it
// makes has a name and disks a machine may have.
func FuzzParseLibvirt(f *testing.F) {
	f.Add(testdata(f, "unraid-windows11.xml"))
	f.Add(testdata(f, "libvirt-debian.xml"))
	f.Add([]byte("<domain><name>x</name><memory unit='G'>2</memory><vcpu>1</vcpu><cputune><vcpupin vcpu='0' cpuset='1'/></cputune></domain>"))
	f.Fuzz(func(t *testing.T, data []byte) {
		imp, err := parseLibvirt(data, map[string]string{"/mnt/user": "/mnt/racksail/array"})
		if err != nil {
			return
		}
		if !namePattern.MatchString(imp.Spec.Name) || imp.Spec.CPUs < 1 || imp.Spec.MemoryMB < 128 || len(imp.Spec.Disks) == 0 {
			t.Errorf("machine = %+v", imp.Spec)
		}
		if len(imp.Spec.Source.Disks) != len(imp.Disks) || len(imp.Disks) > len(imp.Spec.Disks) {
			t.Errorf("disks = %+v, %+v", imp.Disks, imp.Spec.Disks)
		}
	})
}

// An Unraid VM is imported: its definition is read with the size of its
// disk image as the server sees it, the machine is made from the answer,
// and its image is written into its disk once.
func TestImportUnraid(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	te.bridge(t, "rsbr0")
	image := "/mnt/racksail/array/domains/Windows 11/vdisk1.img"
	content := []byte("an NTFS partition")
	files := te.Machine.Backend().Files
	for _, dir := range []string{"/mnt/racksail/array", "/mnt/racksail/array/domains", "/mnt/racksail/array/domains/Windows 11"} {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := files.WriteFile(ctx, image, sim.SimDiskImage("raw", 80<<30, content), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	srv := te.apiServer(t, te.Admin)
	body, _ := json.Marshal(map[string]any{"definition": string(testdata(t, "unraid-windows11.xml")), "paths": map[string]string{"/mnt/user": "/mnt/racksail/array"}})
	var imp Imported
	if code := call(t, http.MethodPost, srv.URL+"/api/v1/vms/imports/inspect", bytes.NewReader(body), &imp); code != http.StatusOK {
		t.Fatalf("inspect = %d", code)
	}
	if imp.Disks[0].SizeBytes != 80<<30 || imp.Spec.Disks[0].SizeGB != 80 || !imp.Spec.PCI[0].GPU || imp.Spec.PCI[1].GPU {
		t.Fatalf("import = %+v", imp)
	}

	te.Machine.ResetCalls()
	obj := te.create(t, imp.Spec)
	if !obj.Status.Imported || obj.Status.Phase != store.PhaseReady || obj.Status.State != "stopped" {
		t.Fatalf("status = %+v", obj.Status)
	}
	if got := diskOf(t, te, "windows-11", "root"); !bytes.HasSuffix(got, content) {
		t.Errorf("the disk = %q", got)
	}
	in := instance(t, te.Machine, "windows-11")
	if in.Devices["nic-eth0"]["hwaddr"] != "52:54:00:3a:5c:7e" || in.Devices["tpm"]["type"] != "tpm" || in.Devices["gpu0"]["pci"] != "0000:01:00.0" || in.Devices["usb0"]["vendorid"] != "10c4" || in.Config["limits.cpu"] != "2-3,6-7" {
		t.Errorf("instance = %v %v", in.Config, in.Devices)
	}
	te.action(t, obj.ID, "start", nil)
	te.action(t, obj.ID, "stop", StopInput{Force: true})
	writes := 0
	for _, c := range te.Machine.Calls() {
		if c.Op == "write_disk" {
			writes++
		}
	}
	if writes != 1 {
		t.Errorf("the image was written %d times", writes)
	}

	// An account imports only from its own directory.
	acct := te.Account(t)
	s := imp.Spec
	s.Name, s.PCI, s.USB, s.CPUSet = "theirs", nil, nil, nil
	_, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: acct, Spec: spec(t, s)}}})
	if !hasField(err, "spec.source.disks[0].path") {
		t.Errorf("an account importing from a data disk: %v", err)
	}
	var theirs Imported
	asAccount := te.apiServer(t, te.Admin)
	call(t, http.MethodPost, asAccount.URL+"/api/v1/vms/imports/inspect?owner="+string(acct.Level)+":"+string(acct.ID), bytes.NewReader(body), &theirs)
	if !strings.Contains(theirs.Disks[0].Problem, importsDirOf(acct)) {
		t.Errorf("an account's import = %+v", theirs.Disks)
	}
}

// diskOf reads a stopped instance's disk.
func diskOf(t *testing.T, te *testEnv, instance, disk string) []byte {
	t.Helper()
	p := system.VirtDir + "/read-" + instance + "-" + disk
	if err := te.Machine.Backend().Virt.ReadDisk(ctx, system.DiskRead{Instance: instance, Disk: disk, Path: p, Format: "raw"}); err != nil {
		t.Fatal(err)
	}
	data, err := te.Machine.Backend().Files.ReadFile(ctx, p, 0)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// An imported machine gets a name its owner's machines may have, with
// room for its disks' volumes and a number when the name is taken.
func TestFreeName(t *testing.T) {
	acct := store.AccountScope(store.NewID("acct"))
	disks := []Disk{{Name: "root"}, {Name: "disk1"}}
	long := strings.Repeat("windows-", 10)
	taken := map[string]bool{}
	first := freeName(long, acct, disks, taken)
	taken[first] = true
	second := freeName(long, acct, disks, taken)
	for _, n := range []string{first, second} {
		if !namePattern.MatchString(n) || len(instanceName(acct, n))+1+len("disk1") > 63 {
			t.Errorf("%q is too long for an account's machine with a disk", n)
		}
	}
	if first == second || !strings.HasSuffix(second, "-2") {
		t.Errorf("names = %q, %q", first, second)
	}
	if got := freeName("Windows 11", store.ServerScope(), disks, map[string]bool{"windows-11": true}); got != "windows-11-2" {
		t.Errorf("a taken server name = %q", got)
	}
}
