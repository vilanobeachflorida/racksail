package linux

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"golang.org/x/sys/unix"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

func TestFactsHardware(t *testing.T) {
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, nil)
	write(t, root, "/etc/os-release", "ID=debian\nVERSION_ID=\"13\"\n")
	write(t, root, "/proc/meminfo", "MemTotal: 1000 kB\n")
	write(t, root, "/proc/cpuinfo", "processor\t: 0\nvendor_id\t: AuthenticAMD\nmodel name\t: AMD EPYC\nphysical id\t: 0\ncore id\t: 0\nflags\t: fpu sse2 svm aes avx2\n\n"+
		"processor\t: 1\nvendor_id\t: AuthenticAMD\nmodel name\t: AMD EPYC\nphysical id\t: 1\ncore id\t: 0\nflags\t: fpu sse2 svm aes avx2\n")
	write(t, root, "/sys/class/tpm/tpm0/tpm_version_major", "2\n")
	// NICs: one with a device and a driver, and a bridge without a device.
	write(t, root, "/sys/devices/pci0000:00/0000:00:03.0/net/enp3s0/address", "52:54:00:aa:bb:cc\n")
	write(t, root, "/sys/devices/pci0000:00/0000:00:03.0/net/enp3s0/operstate", "up\n")
	write(t, root, "/sys/devices/pci0000:00/0000:00:03.0/net/enp3s0/speed", "10000\n")
	os.MkdirAll(filepath.Join(root, "sys/devices/pci0000:00/0000:00:03.0/net/enp3s0/device"), 0o755)
	os.MkdirAll(filepath.Join(root, "sys/bus/pci/drivers/ixgbe"), 0o755)
	os.Symlink("../../../../../bus/pci/drivers/ixgbe", filepath.Join(root, "sys/devices/pci0000:00/0000:00:03.0/net/enp3s0/device/driver"))
	write(t, root, "/sys/devices/virtual/net/br0/address", "aa:aa:aa:aa:aa:aa\n")
	os.MkdirAll(filepath.Join(root, "sys/class/net"), 0o755)
	os.Symlink("../../devices/pci0000:00/0000:00:03.0/net/enp3s0", filepath.Join(root, "sys/class/net/enp3s0"))
	os.Symlink("../../devices/virtual/net/br0", filepath.Join(root, "sys/class/net/br0"))

	facts, err := b.Facts.Facts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cpu := facts.CPU
	if cpu.Vendor != "AuthenticAMD" || cpu.Sockets != 2 || !cpu.Virtualization || cpu.VirtualizationType != "svm" || !cpu.HasFlag("avx2") {
		t.Errorf("cpu = %+v", cpu)
	}
	if !facts.TPM || facts.TPMVersion != "2" {
		t.Errorf("tpm = %v %q", facts.TPM, facts.TPMVersion)
	}
	if len(facts.NICs) != 1 || facts.NICs[0] != (system.NICFact{Name: "enp3s0", MAC: "52:54:00:aa:bb:cc", Driver: "ixgbe", SpeedMbps: 10000, Up: true}) {
		t.Errorf("nics = %+v", facts.NICs)
	}
	arm := parseCPUInfo([]byte("processor\t: 0\nFeatures\t: fp asimd aes\nCPU implementer\t: 0xc0\n\nprocessor\t: 1\nFeatures\t: fp asimd aes\n"))
	if arm.Vendor != "Ampere" || arm.Threads != 2 || arm.Sockets != 1 || !slices.Equal(arm.Flags, []string{"fp", "asimd", "aes"}) || arm.Virtualization {
		t.Errorf("arm64 cpu = %+v", arm)
	}
}

// busesLsblk is lsblk's listing, shortened, of a Debian 13 server with a disk
// on each bus, two disks in a USB dock that gives both its own serial, and
// devices that aren't disks. Where udev keeps the serials differs: a SAS
// disk's is ID_SCSI_SERIAL, with the WWN in ID_SERIAL_SHORT, which has the
// SATA, USB and NVMe disks' serials, and a virtio disk's is ID_SERIAL.
const busesLsblk = `{"blockdevices": [
{"name":"loop0","path":"/dev/loop0","type":"loop","size":51200,"model":null,"serial":null,"wwn":null,"rota":false,"tran":null,"rm":false},
{"name":"sda","path":"/dev/sda","type":"disk","size":1073741824,"model":"QEMU HARDDISK","serial":"VSCSISERIAL1","wwn":null,"rota":true,"tran":null,"rm":false},
{"name":"sdb","path":"/dev/sdb","type":"disk","size":1073741824,"model":"QEMU HARDDISK","serial":"SASSERIAL1","wwn":"0x5000c500a1b2c3d4","rota":true,"tran":"sas","rm":false},
{"name":"sdc","path":"/dev/sdc","type":"disk","size":1073741824,"model":"QEMU HARDDISK","serial":"proto1","wwn":null,"rota":true,"tran":"sata","rm":false},
{"name":"sde","path":"/dev/sde","type":"disk","size":1073741824,"model":"QEMU HARDDISK","serial":"USBSERIAL1","wwn":null,"rota":true,"tran":"usb","rm":false},
{"name":"sdf","path":"/dev/sdf","type":"disk","size":1073741824,"model":"QEMU HARDDISK","serial":"DOCK0001","wwn":null,"rota":true,"tran":"usb","rm":false},
{"name":"sdg","path":"/dev/sdg","type":"disk","size":1073741824,"model":"QEMU HARDDISK","serial":"DOCK0001","wwn":null,"rota":true,"tran":"usb","rm":false},
{"name":"sr0","path":"/dev/sr0","type":"rom","size":400934912,"model":"QEMU DVD-ROM","serial":"QM00001","wwn":null,"rota":true,"tran":"sata","rm":true},
{"name":"zram0","path":"/dev/zram0","type":"disk","size":2053111808,"model":null,"serial":null,"wwn":null,"rota":false,"tran":null,"rm":false},
{"name":"vda","path":"/dev/vda","type":"disk","size":1073741824,"model":null,"serial":"VIRTSERIAL1","wwn":null,"rota":true,"tran":"virtio","rm":false,"children":[
 {"name":"vda1","path":"/dev/vda1","type":"part","size":1072693248,"model":null,"serial":null,"wwn":null,"rota":true,"tran":"virtio","rm":false,"fstype":"btrfs","partn":1,"mountpoints":["/"]}]},
{"name":"vdb","path":"/dev/vdb","type":"disk","size":1073741824,"model":null,"serial":null,"wwn":null,"rota":true,"tran":"virtio","rm":false},
{"name":"nvme0n1","path":"/dev/nvme0n1","type":"disk","size":1073741824,"model":"QEMU NVMe Ctrl","serial":"NVMESERIAL1","wwn":"nvme.1b36-4e56","rota":false,"tran":"nvme","rm":false},
{"name":"nvme1n1","path":"/dev/nvme1n1","type":"disk","size":1073741824,"model":"QEMU NVMe Ctrl","serial":"NVMEMULTI1","wwn":"nvme.1b36-4e57","rota":false,"tran":"nvme","rm":false}]}`

// A disk is picked from the inventory by its serial and found in the facts
// by it when a change is planned, so both know it by the same one, whatever
// bus it is on.
func TestFactsKnowDisksByTheInventorysSerials(t *testing.T) {
	ctx := context.Background()
	listing, failing := busesLsblk, false
	b, runner, _, root := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		switch {
		case cmd.Path != progLsblk:
			return system.Output{}, nil
		case failing:
			return system.Output{ExitCode: 1}, &system.ExitError{Program: cmd.Path, ExitCode: 1}
		}
		return system.Output{Stdout: []byte(listing)}, nil
	})
	write(t, root, "/etc/os-release", "ID=debian\nVERSION_ID=\"13\"\n")
	write(t, root, "/proc/meminfo", "MemTotal: 1000 kB\n")
	write(t, root, "/proc/cpuinfo", "processor\t: 0\n")
	// What the same server has in sysfs, where only the NVMe disks have a
	// serial, and one that can be reached over several paths is listed by a
	// hidden one first.
	for name, serial := range map[string]string{
		"loop0": "", "sda": "", "sdb": "", "sdc": "", "sde": "", "sdf": "", "sdg": "", "sr0": "", "zram0": "", "vda": "", "vdb": "",
		"nvme0n1": "NVMESERIAL1         \n", "nvme1c1n1": "NVMEMULTI1          \n", "nvme1n1": "NVMEMULTI1          \n",
	} {
		write(t, root, "/sys/block/"+name+"/size", "2097152\n")
		if serial != "" {
			write(t, root, "/sys/block/"+name+"/device/serial", serial)
		}
	}
	for link, name := range map[string]string{
		"scsi-0QEMU_QEMU_HARDDISK_VSCSISERIAL1": "sda", "scsi-35000c500a1b2c3d4": "sdb", "wwn-0x5000c500a1b2c3d4": "sdb",
		"ata-QEMU_HARDDISK_proto1": "sdc", "usb-QEMU_QEMU_HARDDISK_USBSERIAL1-0:0": "sde", "usb-QEMU_QEMU_HARDDISK_DOCK0001-0:1": "sdf",
		"usb-QEMU_QEMU_HARDDISK_DOCK0001-0:0": "sdg", "virtio-VIRTSERIAL1": "vda", "virtio-VIRTSERIAL1-part1": "vda1",
		"nvme-QEMU_NVMe_Ctrl_NVMESERIAL1": "nvme0n1", "nvme-QEMU_NVMe_Ctrl_NVMESERIAL1_1": "nvme0n1", "nvme-QEMU_NVMe_Ctrl_NVMEMULTI1": "nvme1n1",
	} {
		dir := filepath.Join(root, "dev/disk/by-id")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../../"+name, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}

	facts, err := b.Facts.Facts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := runner.argv(); !slices.ContainsFunc(got, func(c string) bool { return strings.HasPrefix(c, "/usr/bin/lsblk --properties-by udev ") }) {
		t.Errorf("the facts, which are read for every plan, may read the disks themselves: %v", got)
	}
	var got []string
	for _, d := range facts.Disks {
		got = append(got, strings.Join([]string{d.Name, d.Serial, d.Transport, path.Base(d.ByID)}, " "))
	}
	want := []string{
		"nvme0n1 NVMESERIAL1 nvme nvme-QEMU_NVMe_Ctrl_NVMESERIAL1",
		"nvme1n1 NVMEMULTI1 nvme nvme-QEMU_NVMe_Ctrl_NVMEMULTI1",
		"sda VSCSISERIAL1  scsi-0QEMU_QEMU_HARDDISK_VSCSISERIAL1",
		"sdb SASSERIAL1 sas scsi-35000c500a1b2c3d4",
		"sdc proto1 sata ata-QEMU_HARDDISK_proto1",
		"sde USBSERIAL1 usb usb-QEMU_QEMU_HARDDISK_USBSERIAL1-0:0",
		"sdf DOCK0001 usb usb-QEMU_QEMU_HARDDISK_DOCK0001-0:1",
		"sdg DOCK0001 usb usb-QEMU_QEMU_HARDDISK_DOCK0001-0:0",
		"vda VIRTSERIAL1 virtio virtio-VIRTSERIAL1",
		"vdb  virtio .",
	}
	if !slices.Equal(got, want) {
		t.Errorf("the facts' disks:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	inventory, err := b.Disks.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range inventory {
		i := slices.IndexFunc(facts.Disks, func(f system.DiskFact) bool { return f.Name == d.Name })
		switch {
		case i < 0 && d.Name != "zram0":
			t.Errorf("the inventory has %s, and the facts don't", d.Name)
		case i >= 0 && facts.Disks[i] != d.Fact():
			t.Errorf("the facts have %+v, and the inventory %+v", facts.Disks[i], d)
		}
	}

	// Without a listing the rest of the facts still come.
	for what, set := range map[string]func(){"lsblk fails": func() { failing = true }, "lsblk prints nothing": func() { failing, listing = false, "" }} {
		set()
		if facts, err := b.Facts.Facts(ctx); err != nil || len(facts.Disks) != 0 || facts.OS.ID != "debian" {
			t.Errorf("when %s: %+v, %v", what, facts, err)
		}
	}
}

// journalctl leaves out what is over 4,096 bytes, which isn't the same as a
// message that says nothing.
func TestJournalMessage(t *testing.T) {
	for raw, want := range map[string]string{`"hi"`: "hi", `""`: "", `[104,105,255]`: "hi\ufffd", "null": longMessage, `{"a":1}`: "", "": ""} {
		if got := journalMessage([]byte(raw)); got != want {
			t.Errorf("%q: %q, want %q", raw, got, want)
		}
	}
}

func TestJournalAdapter(t *testing.T) {
	ctx := context.Background()
	out := `{"__REALTIME_TIMESTAMP":"1760000000000000","__CURSOR":"s=a;i=1","_SYSTEMD_UNIT":"init.scope","UNIT":"knot.service","SYSLOG_IDENTIFIER":"systemd","_PID":"1","PRIORITY":"6","MESSAGE":"Started knot.service."}
{"__REALTIME_TIMESTAMP":"1760000001000000","__CURSOR":"s=a;i=2","_SYSTEMD_UNIT":"knot.service","SYSLOG_IDENTIFIER":"knotd","_PID":"321","PRIORITY":"3","MESSAGE":[104,105,255]}
{"__REALTIME_TIMESTAMP":"17600000020000`
	b, runner, _, _ := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		return system.Output{Stdout: []byte(out)}, nil
	})
	warning := system.PriorityWarning
	page, err := b.Journal.Read(ctx, system.JournalQuery{
		Units: []string{"knot.service"}, Priority: &warning, Grep: "zone (a)", Since: time.Unix(1759999999, 500000000), Limit: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) != 2 || page.Cursor != "s=a;i=2" {
		t.Fatalf("page = %+v", page)
	}
	if e := page.Entries[0]; e.Unit != "knot.service" || e.PID != 1 || e.Priority != 6 || e.Time.Unix() != 1760000000 {
		t.Errorf("systemd's own message about the unit = %+v", e)
	}
	if e := page.Entries[1]; e.Message != "hi�" || e.Identifier != "knotd" || e.Priority != 3 {
		t.Errorf("binary message = %+v", e)
	}
	want := "/usr/bin/journalctl --output=json --no-pager --quiet --unit=knot.service --since=@1759999999.500000 --priority=4 --grep=zone \\(a\\) --case-sensitive=false --lines=10"
	if got := runner.argv(); len(got) != 1 || got[0] != want {
		t.Errorf("command = %v\nwant %s", got, want)
	}
	if _, err := b.Journal.Read(ctx, system.JournalQuery{Units: []string{"--evil"}}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a bad unit: %v", err)
	}
	if args := journalArgs(system.JournalQuery{After: "s=a;i=2", Newest: true, Namespace: "blog"}); !slices.Contains(args, "--after-cursor=s=a;i=2") ||
		!slices.Contains(args, "--namespace=blog") || !slices.Contains(args, "--reverse") {
		t.Errorf("paging args = %v", args)
	}
	// What the kernel logged is matched on the transport journald sets,
	// over every boot: --dmesg would hold it to the current one.
	got := strings.Join(journalArgs(system.JournalQuery{Kernel: true, Since: time.Unix(1759999999, 0), Priority: &warning, Newest: true, Limit: 50}), " ")
	if want := "--output=json --no-pager --quiet --since=@1759999999.000000 --priority=4 _TRANSPORT=kernel --reverse --lines=50"; got != want {
		t.Errorf("kernel args = %s\nwant %s", got, want)
	}
	for _, q := range []system.JournalQuery{{Kernel: true, Units: []string{"ssh.service"}}, {Kernel: true, Namespace: "blog"}} {
		if _, err := b.Journal.Read(ctx, q); !errors.Is(err, system.ErrInvalid) {
			t.Errorf("the kernel's lines of %+v: %v", q, err)
		}
	}
	none, _, _, _ := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		return system.Output{ExitCode: 1}, &system.ExitError{Program: cmd.Path, ExitCode: 1}
	})
	if page, err := none.Journal.Read(ctx, system.JournalQuery{Grep: "nothing"}); err != nil || len(page.Entries) != 0 {
		t.Errorf("no match = %+v, %v", page, err)
	}
}

// What an app has of a pool, a login of an account and Incus of its storage is
// on the disks there are, not on more of them.
func TestFilesystemsWhoseRoomCounts(t *testing.T) {
	var got []string
	for _, mt := range filesystems(parseMountinfo([]byte(`22 1 0:21 /@ / rw,noatime shared:1 - btrfs /dev/vda3 rw,subvolid=256,subvol=/@
23 22 0:21 /@srv /srv/racksail rw,noatime shared:2 - btrfs /dev/vda3 rw,subvolid=258,subvol=/@srv
24 22 0:24 / /run rw,nosuid,nodev shared:3 - tmpfs tmpfs rw,size=800000k
25 22 8:0 / /mnt/racksail/tank rw,noatime shared:4 - xfs /dev/sda rw
26 22 8:16 / /mnt/racksail/tank rw,noatime shared:5 - xfs /dev/sdb rw
40 24 0:21 /@srv/accounts/blog /run/racksail-sftp/blog-anna/files rw,nosuid,nodev,noexec shared:2 - btrfs /dev/vda3 rw,subvolid=258,subvol=/@srv
41 24 8:16 /films /run/racksail-pins/docker/plex/1 ro,nosuid,nodev shared:5 - xfs /dev/sdb rw
42 22 0:21 /@srv/vms/pool /var/lib/incus/storage-pools/racksail rw,noatime shared:2 - btrfs /dev/vda3 rw,subvolid=262,subvol=/@srv/vms/pool
`))) {
		got = append(got, mt.Target)
	}
	if want := []string{"/", "/srv/racksail", "/mnt/racksail/tank"}; !slices.Equal(got, want) {
		t.Errorf("the filesystems are %q, not %q", got, want)
	}
}

func TestMetricsAdapter(t *testing.T) {
	ctx := context.Background()
	b, _, sd, root := newTestBackend(t, nil)
	write(t, root, "/proc/uptime", "3600.50 7000.00\n")
	write(t, root, "/proc/loadavg", "0.50 0.40 0.30 1/200 4242\n")
	write(t, root, "/proc/stat", "cpu  1000 10 500 80000 200 5 15 20 0 0\ncpu0 500 5 250 40000 100 2 7 10 0 0\ncpu1 500 5 250 40000 100 3 8 10 0 0\nbtime 1760000000\n")
	write(t, root, "/proc/meminfo", "MemTotal: 8000000 kB\nMemFree: 1000000 kB\nMemAvailable: 5000000 kB\nBuffers: 100000 kB\nCached: 2000000 kB\nSwapTotal: 1000000 kB\nSwapFree: 900000 kB\n")
	write(t, root, "/proc/pressure/cpu", "some avg10=1.50 avg60=1.00 avg300=0.50 total=123\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n")
	write(t, root, "/proc/pressure/io", "some avg10=4.00 avg60=3.00 avg300=2.00 total=9\nfull avg10=2.00 avg60=1.00 avg300=0.50 total=5\n")
	write(t, root, "/proc/diskstats", "   8       0 sda 100 0 2000 50 300 0 4000 80 0 120 130 0 0 0 0\n   8       1 sda1 1 0 8 0 1 0 8 0 0 1 1 0 0 0 0\n   7       0 loop0 1 0 2 0 0 0 0 0 0 0 0 0 0 0 0\n")
	write(t, root, "/proc/net/dev", "Inter-|   Receive                                                |  Transmit\n face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n    lo: 100 1 0 0 0 0 0 0 100 1 0 0 0 0 0 0\n  eth0: 5000 50 1 2 0 0 0 0 9000 90 3 4 0 0 0 0\n")
	write(t, root, "/proc/self/mountinfo", "")
	write(t, root, "/sys/block/sda/size", "100\n")
	write(t, root, "/sys/block/loop0/size", "100\n")
	m, err := b.Metrics.System(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if m.Uptime != 3600500*time.Millisecond || m.CPUs != 2 || m.Load.One != 0.5 || m.CPU.User != 10*time.Second || m.CPU.Idle != 800*time.Second || m.CPU.Steal != 200*time.Millisecond {
		t.Errorf("cpu = %+v %v %v", m.CPU, m.Uptime, m.Load)
	}
	if m.Memory.TotalBytes != 8000000*1024 || m.Memory.UsedBytes() != 3000000*1024 || m.Memory.SwapFreeBytes != 900000*1024 {
		t.Errorf("memory = %+v", m.Memory)
	}
	if m.Pressure.CPU.Some10 != 1.5 || m.Pressure.IO.Full60 != 1 {
		t.Errorf("pressure = %+v", m.Pressure)
	}
	if len(m.Disks) != 1 || m.Disks[0] != (system.DiskIO{Name: "sda", ReadOps: 100, ReadBytes: 2000 * 512, WriteOps: 300, WriteBytes: 4000 * 512, BusyTime: 120 * time.Millisecond}) {
		t.Errorf("disks = %+v", m.Disks)
	}
	if len(m.Networks) != 1 || m.Networks[0].RxBytes != 5000 || m.Networks[0].TxDropped != 4 {
		t.Errorf("networks = %+v", m.Networks)
	}

	cg := "/racksail.slice/racksail-accounts.slice/racksail-accounts-blog.slice/racksail-site-blog.service"
	sd.props["racksail-site-blog.service"] = map[string]any{"LoadState": "loaded", "ActiveState": "active", "ControlGroup": cg}
	dir := "/sys/fs/cgroup" + cg
	write(t, root, dir+"/cpu.stat", "usage_usec 2500000\nuser_usec 2000000\n")
	write(t, root, dir+"/memory.current", "41943040\n")
	write(t, root, dir+"/memory.peak", "52428800\n")
	write(t, root, dir+"/pids.current", "7\n")
	write(t, root, dir+"/io.stat", "8:0 rbytes=1000 wbytes=2000 rios=1 wios=2\n259:0 rbytes=10 wbytes=20 rios=1 wios=1\n")
	write(t, root, dir+"/memory.pressure", "some avg10=0.25 avg60=0 avg300=0 total=1\n")
	units, err := b.Metrics.Units(ctx, "racksail-site-blog.service", "stopped.service")
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != 1 {
		t.Fatalf("units = %+v", units)
	}
	u := units[0]
	if u.CPUUsage != 2500*time.Millisecond || u.MemoryBytes != 40<<20 || u.MemoryPeakBytes != 50<<20 || u.Tasks != 7 || u.IOReadBytes != 1010 || u.IOWriteBytes != 2020 || u.Pressure.Memory.Some10 != 0.25 {
		t.Errorf("unit = %+v", u)
	}
}

func TestSMARTParsing(t *testing.T) {
	nvme := []byte(`{"device":{"protocol":"NVMe"},"model_name":"Samsung SSD 990 PRO","serial_number":"S6Z1","firmware_version":"4B2QJXD7",
"smart_status":{"passed":true},"temperature":{"current":41},"power_on_time":{"hours":1200},"power_cycle_count":33,
"nvme_smart_health_information_log":{"critical_warning":0,"available_spare":100,"percentage_used":3,"data_units_read":1000,"data_units_written":2000,"unsafe_shutdowns":5,"media_errors":0},
"nvme_self_test_log":{"current_self_test_operation":{"value":0},"table":[{"self_test_code":{"string":"Extended"},"self_test_result":{"value":0,"string":"Completed without error"},"power_on_hours":1100}]}}`)
	r, err := parseSmartctl(nvme)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Supported || !r.Healthy || r.Protocol != "NVMe" || r.PercentageUsed != 3 || r.DataWrittenBytes != 2000*512000 || r.PowerCycles != 33 ||
		r.SelfTest == nil || *r.SelfTest != (system.SMARTSelfTest{Status: "passed", Type: "long", LifetimeHours: 1100}) {
		t.Errorf("nvme = %+v %+v", r, r.SelfTest)
	}
	running := []byte(`{"device":{"protocol":"NVMe"},"nvme_smart_health_information_log":{},"nvme_self_test_log":{"current_self_test_operation":{"value":1},"current_self_test_completion_percent":30}}`)
	if r, _ := parseSmartctl(running); r.SelfTest == nil || r.SelfTest.Status != "running" || r.SelfTest.RemainingPercent != 70 || r.SelfTest.Type != "short" {
		t.Errorf("running nvme test = %+v", r.SelfTest)
	}
	ata := []byte(`{"device":{"protocol":"ATA"},"smart_support":{"available":true,"enabled":true},"smart_status":{"passed":false},
"ata_smart_attributes":{"table":[{"id":5,"name":"Reallocated_Sector_Ct","value":90,"worst":90,"thresh":10,"when_failed":"","raw":{"value":120}},
{"id":197,"name":"Current_Pending_Sector","value":100,"worst":100,"thresh":0,"when_failed":"now","raw":{"value":8}}]},
"ata_smart_data":{"self_test":{"status":{"value":0,"passed":true}}},
"ata_smart_self_test_log":{"standard":{"table":[{"type":{"string":"Short offline"},"status":{"passed":false,"string":"Completed: read failure"},"lifetime_hours":30000}]}}}`)
	r, err = parseSmartctl(ata)
	if err != nil {
		t.Fatal(err)
	}
	if r.Healthy || r.ReallocatedSectors != 120 || r.PendingSectors != 8 || !r.Attributes[1].Failing || r.SelfTest.Status != "failed" || r.SelfTest.Type != "short" {
		t.Errorf("ata = %+v %+v", r, r.SelfTest)
	}
	inProgress := []byte(`{"smart_support":{"available":true,"enabled":true},"ata_smart_data":{"self_test":{"status":{"value":249,"remaining_percent":90}}}}`)
	if r, _ := parseSmartctl(inProgress); r.SelfTest == nil || r.SelfTest.Status != "running" || r.SelfTest.RemainingPercent != 90 {
		t.Errorf("ata test in progress = %+v", r.SelfTest)
	}
}

// smartOnceTooHot is what smartctl reports of a disk whose airflow
// temperature reached its threshold once, at 55 °C, with nothing else ever
// wrong with it. smartctl passes it, and exits with 32 only to say that an
// attribute was past its threshold in the past.
const smartOnceTooHot = `{"json_format_version":[1,0],"smartctl":{"version":[7,4],"exit_status":32},
"device":{"name":"/dev/sdb","info_name":"/dev/sdb [SAT]","type":"sat","protocol":"ATA"},
"model_family":"Seagate Desktop HDD.15","model_name":"ST4000DM000-1F2168","firmware_version":"CC54",
"smart_support":{"available":true,"enabled":true},"smart_status":{"passed":true},
"ata_smart_attributes":{"revision":10,"table":[
{"id":1,"name":"Raw_Read_Error_Rate","value":117,"worst":99,"thresh":6,"when_failed":"","flags":{"value":15,"string":"POSR-- ","prefailure":true,"updated_online":true,"performance":true,"error_rate":true,"event_count":false,"auto_keep":false},"raw":{"value":158523520,"string":"158523520"}},
{"id":5,"name":"Reallocated_Sector_Ct","value":100,"worst":100,"thresh":10,"when_failed":"","flags":{"value":51,"string":"PO--CK ","prefailure":true,"updated_online":true,"performance":false,"error_rate":false,"event_count":true,"auto_keep":true},"raw":{"value":0,"string":"0"}},
{"id":187,"name":"Reported_Uncorrect","value":100,"worst":100,"thresh":0,"when_failed":"","flags":{"value":50,"string":"-O--CK ","prefailure":false,"updated_online":true,"performance":false,"error_rate":false,"event_count":true,"auto_keep":true},"raw":{"value":0,"string":"0"}},
{"id":188,"name":"Command_Timeout","value":100,"worst":100,"thresh":0,"when_failed":"","flags":{"value":50,"string":"-O--CK ","prefailure":false,"updated_online":true,"performance":false,"error_rate":false,"event_count":true,"auto_keep":true},"raw":{"value":0,"string":"0 0 0"}},
{"id":190,"name":"Airflow_Temperature_Cel","value":76,"worst":45,"thresh":45,"when_failed":"past","flags":{"value":34,"string":"-O---K ","prefailure":false,"updated_online":true,"performance":false,"error_rate":false,"event_count":false,"auto_keep":true},"raw":{"value":924123160,"string":"24 (Min/Max 21/55)"}},
{"id":197,"name":"Current_Pending_Sector","value":100,"worst":100,"thresh":0,"when_failed":"","flags":{"value":18,"string":"-O--C- ","prefailure":false,"updated_online":true,"performance":false,"error_rate":false,"event_count":true,"auto_keep":false},"raw":{"value":0,"string":"0"}},
{"id":198,"name":"Offline_Uncorrectable","value":100,"worst":100,"thresh":0,"when_failed":"","flags":{"value":16,"string":"----C- ","prefailure":false,"updated_online":false,"performance":false,"error_rate":false,"event_count":true,"auto_keep":false},"raw":{"value":0,"string":"0"}},
{"id":199,"name":"UDMA_CRC_Error_Count","value":200,"worst":200,"thresh":0,"when_failed":"","flags":{"value":62,"string":"-OSRCK ","prefailure":false,"updated_online":true,"performance":true,"error_rate":true,"event_count":true,"auto_keep":true},"raw":{"value":0,"string":"0"}}]},
"power_on_time":{"hours":32780},"power_cycle_count":77,"temperature":{"current":24}}`

// An attribute that was past its threshold only in the past isn't read as
// failing, nor is the exit status smartctl says so with read as an error.
func TestSMARTOfADiskOnceTooHot(t *testing.T) {
	b, _, _, _ := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		if cmd.Path != progSmartctl {
			return system.Output{}, nil
		}
		return system.Output{Stdout: []byte(smartOnceTooHot), ExitCode: 32}, &system.ExitError{Program: cmd.Path, ExitCode: 32}
	})
	r, err := b.Disks.SMART(context.Background(), "sdb")
	if err != nil {
		t.Fatal(err)
	}
	if !r.Supported || !r.Healthy || r.ReallocatedSectors != 0 || r.PendingSectors != 0 || r.TemperatureC != 24 || len(r.Attributes) != 8 {
		t.Fatalf("report = %+v", r)
	}
	for _, a := range r.Attributes {
		if a.Failing || a.FailedInPast != (a.ID == 190) || a.PreFailure != (a.ID == 1 || a.ID == 5) {
			t.Errorf("attribute %d, %s = %+v", a.ID, a.Name, a)
		}
	}
}

// smartctl tells an attribute past its threshold now from one that was
// only in the past, and a pre-failure attribute from an old-age one.
func TestSMARTAttributesFailNowOrInThePast(t *testing.T) {
	for _, tc := range []struct {
		name string
		attr string
		want system.SMARTAttribute
	}{
		{
			"never past its threshold",
			`{"id":1,"name":"Raw_Read_Error_Rate","value":117,"worst":99,"thresh":6,"when_failed":"","flags":{"value":15,"string":"POSR-- ","prefailure":true,"updated_online":true,"performance":true,"error_rate":true,"event_count":false,"auto_keep":false},"raw":{"value":158523520,"string":"158523520"}}`,
			system.SMARTAttribute{ID: 1, Name: "Raw_Read_Error_Rate", Value: 117, Worst: 99, Threshold: 6, Raw: 158523520, PreFailure: true},
		},
		{
			"an old-age attribute past its threshold in the past",
			`{"id":190,"name":"Airflow_Temperature_Cel","value":76,"worst":45,"thresh":45,"when_failed":"past","flags":{"value":34,"string":"-O---K ","prefailure":false,"updated_online":true,"performance":false,"error_rate":false,"event_count":false,"auto_keep":true},"raw":{"value":924123160,"string":"24 (Min/Max 21/55)"}}`,
			system.SMARTAttribute{ID: 190, Name: "Airflow_Temperature_Cel", Value: 76, Worst: 45, Threshold: 45, Raw: 924123160, FailedInPast: true},
		},
		{
			"a pre-failure attribute past its threshold in the past",
			`{"id":3,"name":"Spin_Up_Time","value":178,"worst":20,"thresh":21,"when_failed":"past","flags":{"value":39,"string":"POS--K ","prefailure":true,"updated_online":true,"performance":true,"error_rate":false,"event_count":false,"auto_keep":true},"raw":{"value":6075,"string":"6075"}}`,
			system.SMARTAttribute{ID: 3, Name: "Spin_Up_Time", Value: 178, Worst: 20, Threshold: 21, Raw: 6075, FailedInPast: true, PreFailure: true},
		},
		{
			"an old-age attribute past its threshold now",
			`{"id":190,"name":"Airflow_Temperature_Cel","value":44,"worst":44,"thresh":45,"when_failed":"now","flags":{"value":34,"string":"-O---K ","prefailure":false,"updated_online":true,"performance":false,"error_rate":false,"event_count":false,"auto_keep":true},"raw":{"value":940900408,"string":"56 (Min/Max 21/56)"}}`,
			system.SMARTAttribute{ID: 190, Name: "Airflow_Temperature_Cel", Value: 44, Worst: 44, Threshold: 45, Raw: 940900408, Failing: true},
		},
		{
			"a pre-failure attribute past its threshold now",
			`{"id":3,"name":"Spin_Up_Time","value":20,"worst":20,"thresh":21,"when_failed":"now","flags":{"value":39,"string":"POS--K ","prefailure":true,"updated_online":true,"performance":true,"error_rate":false,"event_count":false,"auto_keep":true},"raw":{"value":9480,"string":"9480"}}`,
			system.SMARTAttribute{ID: 3, Name: "Spin_Up_Time", Value: 20, Worst: 20, Threshold: 21, Raw: 9480, Failing: true, PreFailure: true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := parseSmartctl([]byte(`{"ata_smart_attributes":{"revision":10,"table":[` + tc.attr + `]}}`))
			if err != nil {
				t.Fatal(err)
			}
			if len(r.Attributes) != 1 || r.Attributes[0] != tc.want {
				t.Errorf("attributes = %+v, want %+v", r.Attributes, tc.want)
			}
		})
	}
}

// A file whose modification time was set back, as Samba keeps it when it
// moves a deleted file into a recycle bin, still tells when it changed.
func TestBeneathTellsWhenAFileChanged(t *testing.T) {
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, nil)
	start := time.Now().Add(-time.Minute)
	write(t, root, "/srv/racksail/shares/docs/taxes.pdf", "x")
	old := time.Date(2025, 4, 15, 9, 0, 0, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(root, "srv/racksail/shares/docs/taxes.pdf"), old, old); err != nil {
		t.Fatal(err)
	}
	view := b.Files.Beneath("/srv/racksail")
	info, err := view.Stat(ctx, "/srv/racksail/shares/docs/taxes.pdf")
	if err != nil || !info.ModTime.Equal(old) || info.ChangeTime.Before(start) {
		t.Fatalf("stat = %+v, %v; want the old modification time and a change since %s", info, err, start)
	}
	entries, err := view.ReadDir(ctx, "/srv/racksail/shares/docs")
	if err != nil || len(entries) != 1 || !entries[0].ModTime.Equal(old) || entries[0].ChangeTime.Before(start) {
		t.Fatalf("listing = %+v, %v", entries, err)
	}
}

func TestTreeStaysInside(t *testing.T) {
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, nil)
	me := system.Owner{User: "tester", Group: "testers"}
	write(t, root, "/srv/acct/site/index.html", "hello")
	write(t, root, "/etc/shadow-copy", "secret")
	os.Symlink("../../../etc/shadow-copy", filepath.Join(root, "srv/acct/site/escape"))
	os.Symlink("index.html", filepath.Join(root, "srv/acct/site/inside"))
	tr, err := b.Files.OpenTree(ctx, "/srv/acct")
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	// Links are never followed, not even ones that stay inside.
	if _, err := tr.Open("site/inside"); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a link inside the tree: %v", err)
	}
	if _, err := tr.Open("site/escape"); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a link out of the tree: %v", err)
	}
	if _, err := tr.Open("../etc/shadow-copy"); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a name out of the tree: %v", err)
	}
	if info, err := tr.Lstat("site/escape"); err != nil || !info.IsSymlink() || info.Target != "../../../etc/shadow-copy" {
		t.Errorf("lstat of the link = %+v, %v", info, err)
	}
	if err := tr.Mkdir("site/uploads", 0o750, me); err != nil {
		t.Fatal(err)
	}
	if n, err := tr.Create("site/uploads/a.txt", strings.NewReader("data"), 0o640, me); err != nil || n != 4 {
		t.Fatalf("create = %d, %v", n, err)
	}
	// The test root maps tester to the user running the tests.
	if info, _ := tr.Lstat("site/uploads/a.txt"); info.Perm() != 0o640 || info.Size != 4 || info.UID != os.Getuid() {
		t.Errorf("created file = %+v", info)
	}
	if _, err := tr.Create("site/uploads", strings.NewReader("x"), 0o644, me); !errors.Is(err, system.ErrExists) {
		t.Errorf("replacing a directory: %v", err)
	}
	if err := tr.Symlink("../../etc", "site/out", me); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a link that leaves the tree: %v", err)
	}
	if err := tr.Symlink("../site/index.html", "site/uploads/back", me); err != nil {
		t.Errorf("a relative link inside: %v", err)
	}
	entries, err := tr.ReadDir("site")
	if err != nil || len(entries) != 4 {
		t.Errorf("readdir = %+v, %v", entries, err)
	}
	rr, err := tr.OpenRandom("site/index.html")
	if err != nil || rr.Size() != 5 {
		t.Errorf("random reader = %v, %v", rr, err)
	} else {
		rr.Close()
	}
	if err := tr.Remove("site/uploads"); !errors.Is(err, system.ErrNotEmpty) {
		t.Errorf("removing a full directory: %v", err)
	}
	// Times are given to the names themselves, to a link as well, and to
	// the tree's own directory.
	then := time.Date(2019, time.July, 6, 12, 30, 15, 123456789, time.UTC)
	for i, name := range []string{".", "site", "site/uploads/a.txt", "site/inside"} {
		at := then.AddDate(0, 0, i)
		if err := tr.(system.TreeTimes).SetModTime(name, at); err != nil {
			t.Errorf("giving %s a time: %v", name, err)
		}
		if info, err := tr.Lstat(name); err != nil || info.ModTime.Sub(at).Abs() > time.Microsecond {
			t.Errorf("%s last changed %s, %v, not %s", name, info.ModTime, err, at)
		}
	}
	if err := tr.(system.TreeTimes).SetModTime("../etc", then); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("giving a time out of the tree: %v", err)
	}
	leftovers, _ := filepath.Glob(filepath.Join(root, "srv/acct/site/uploads", system.TreeTempPrefix+"*"))
	if len(leftovers) != 0 {
		t.Errorf("temporary files left: %v", leftovers)
	}
}

func TestBeneathNeverFollowsLinks(t *testing.T) {
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, nil)
	me := system.Owner{User: "tester", Group: "testers"}
	write(t, root, "/srv/racksail/accounts/a/www/index.html", "a")
	write(t, root, "/srv/racksail/accounts/b/secret.txt", "b's")
	write(t, root, "/etc/outside/secret.txt", "root's")
	os.Symlink(filepath.Join(root, "etc/outside"), filepath.Join(root, "srv/racksail/accounts/a/out"))
	os.Symlink("../b", filepath.Join(root, "srv/racksail/accounts/a/neighbour"))
	os.Symlink("www/index.html", filepath.Join(root, "srv/racksail/accounts/a/home.html"))
	view := b.Files.Beneath("/srv/racksail")

	// Nothing reaches past a link, wherever it points.
	for _, p := range []string{"/srv/racksail/accounts/a/out/secret.txt", "/srv/racksail/accounts/a/neighbour/secret.txt"} {
		if _, err := view.ReadFile(ctx, p, 0); !errors.Is(err, system.ErrInvalid) {
			t.Errorf("reading %s: %v", p, err)
		}
		if _, err := view.Stat(ctx, p); !errors.Is(err, system.ErrInvalid) {
			t.Errorf("stat of %s: %v", p, err)
		}
		if err := view.WriteFile(ctx, p, []byte("x"), 0o644, me); !errors.Is(err, system.ErrInvalid) {
			t.Errorf("writing %s: %v", p, err)
		}
		if _, err := view.ReadDir(ctx, path.Dir(p)); !errors.Is(err, system.ErrInvalid) {
			t.Errorf("listing %s: %v", path.Dir(p), err)
		}
		if _, err := view.OpenTree(ctx, path.Dir(p)); !errors.Is(err, system.ErrInvalid) {
			t.Errorf("a tree at %s: %v", path.Dir(p), err)
		}
	}
	if _, err := view.ReadFile(ctx, "/srv/racksail/accounts/a/home.html", 0); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("reading a link itself: %v", err)
	}
	if _, err := view.ReadFile(ctx, "/etc/outside/secret.txt", 0); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a path outside the view: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "etc/outside/secret.txt")); string(data) != "root's" {
		t.Errorf("the file behind the link changed: %q", data)
	}
	if info, err := view.Stat(ctx, "/srv/racksail/accounts/a/out"); err != nil || !info.IsSymlink() || info.Owner != "root" {
		t.Errorf("stat of the link itself = %+v, %v", info, err)
	}

	// Everything else works as through the plain files.
	if data, err := view.ReadFile(ctx, "/srv/racksail/accounts/a/www/index.html", 0); err != nil || string(data) != "a" {
		t.Errorf("read = %q, %v", data, err)
	}
	if _, err := view.ReadFile(ctx, "/srv/racksail/accounts/a/www/index.html", 0); err != nil {
		t.Fatal(err)
	}
	if err := view.Mkdir(ctx, "/srv/racksail/accounts/a/uploads", fs.ModeSticky|0o770, me); err != nil {
		t.Fatal(err)
	}
	if info, err := view.Stat(ctx, "/srv/racksail/accounts/a/uploads"); err != nil || !info.IsDir() || info.Perm() != 0o770 || info.Mode&fs.ModeSticky == 0 {
		t.Errorf("mkdir = %+v, %v", info, err)
	}
	if err := view.WriteFile(ctx, "/srv/racksail/accounts/a/uploads/f.txt", []byte("data"), 0o640, me); err != nil {
		t.Fatal(err)
	}
	if info, _ := view.Stat(ctx, "/srv/racksail/accounts/a/uploads/f.txt"); info.Perm() != 0o640 || info.Size != 4 || info.Owner != "root" {
		t.Errorf("written = %+v", info)
	}
	if err := view.Chmod(ctx, "/srv/racksail/accounts/a/uploads/f.txt", 0o600); err != nil {
		t.Fatal(err)
	}
	if err := view.Chmod(ctx, "/srv/racksail/accounts/a/out", 0o600); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("chmod of a link: %v", err)
	}
	if err := view.Chown(ctx, "/srv/racksail/accounts/a/uploads/f.txt", me); err != nil {
		t.Fatal(err)
	}
	// A write replaces a link rather than writing where it points.
	if err := view.WriteFile(ctx, "/srv/racksail/accounts/a/home.html", []byte("own"), 0o644, me); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Lstat(filepath.Join(root, "srv/racksail/accounts/a/home.html")); fi.Mode()&fs.ModeSymlink != 0 {
		t.Error("the link should have been replaced")
	}
	if data, _ := os.ReadFile(filepath.Join(root, "srv/racksail/accounts/a/www/index.html")); string(data) != "a" {
		t.Errorf("the link's target changed: %q", data)
	}
	if err := view.Rename(ctx, "/srv/racksail/accounts/a/uploads/f.txt", "/srv/racksail/accounts/a/uploads/g.txt"); err != nil {
		t.Fatal(err)
	}
	if err := view.Symlink(ctx, "g.txt", "/srv/racksail/accounts/a/uploads/h.txt"); err != nil {
		t.Fatal(err)
	}
	entries, err := view.ReadDir(ctx, "/srv/racksail/accounts/a/uploads")
	if err != nil || len(entries) != 2 || entries[0].Path != "/srv/racksail/accounts/a/uploads/g.txt" && entries[1].Path != "/srv/racksail/accounts/a/uploads/g.txt" {
		t.Errorf("readdir = %+v, %v", entries, err)
	}
	if err := view.Remove(ctx, "/srv/racksail/accounts/a/uploads"); !errors.Is(err, system.ErrNotEmpty) {
		t.Errorf("removing a full directory: %v", err)
	}
	// Removing a tree removes links in it, not what they point at.
	os.Symlink(filepath.Join(root, "etc/outside"), filepath.Join(root, "srv/racksail/accounts/a/uploads/out"))
	if err := view.RemoveAll(ctx, "/srv/racksail/accounts/a/uploads"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "etc/outside/secret.txt")); err != nil {
		t.Errorf("removing a tree followed a link: %v", err)
	}
	if _, err := view.Stat(ctx, "/srv/racksail/accounts/a/uploads"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("after removing: %v", err)
	}
	// Removing what isn't there, even where a directory above it is
	// missing too, removes nothing.
	if err := view.RemoveAll(ctx, "/srv/racksail/accounts/a/uploads/build/tmp"); err != nil {
		t.Errorf("removing under a missing directory: %v", err)
	}

	// A FIFO an account planted where a file was expected is refused at
	// once instead of holding the agent.
	if err := unix.Mkfifo(filepath.Join(root, "srv/racksail/accounts/a/pipe"), 0o644); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := view.ReadFile(ctx, "/srv/racksail/accounts/a/pipe", 0)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, system.ErrInvalid) {
			t.Errorf("reading a FIFO: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reading a FIFO blocked")
	}

	// A nested view still resolves from the outer root.
	inner := view.Beneath("/srv/racksail/accounts/a")
	if _, err := inner.ReadFile(ctx, "/srv/racksail/accounts/b/secret.txt", 0); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a path outside the nested view: %v", err)
	}
	if _, err := inner.ReadFile(ctx, "/srv/racksail/accounts/a/out/secret.txt", 0); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a link in the nested view: %v", err)
	}
}

func TestArchivesOnATree(t *testing.T) {
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, nil)
	me := system.Owner{User: "tester"}
	write(t, root, "/srv/acct/site/index.html", "<h1>hi</h1>")
	write(t, root, "/srv/acct/site/css/app.css", "body{}")
	write(t, root, "/srv/acct/site/.git/HEAD", "ref")
	os.Symlink("index.html", filepath.Join(root, "srv/acct/site/home.html"))
	tr, err := b.Files.OpenTree(ctx, "/srv/acct")
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	for _, format := range []system.ArchiveFormat{system.FormatTarGz, system.FormatTarZst, system.FormatZip, system.FormatTar} {
		name := "site." + string(format)
		stats, err := system.Pack(ctx, tr, system.PackSpec{Source: "site", Dest: name, Format: format, Exclude: []string{".git"}, Owner: me})
		if err != nil {
			t.Fatalf("%s: %v", format, err)
		}
		if stats.Files != 2 || stats.Links != 1 || stats.Dirs != 1 {
			t.Errorf("%s pack stats = %+v", format, stats)
		}
		dest := "restore-" + strings.ReplaceAll(string(format), ".", "-")
		stats, err = system.Unpack(ctx, tr, system.UnpackSpec{Archive: name, Dest: dest, Format: format, Owner: me})
		if err != nil {
			t.Fatalf("%s: %v", format, err)
		}
		if stats.Files != 2 || stats.Links != 1 {
			t.Errorf("%s unpack stats = %+v", format, stats)
		}
		data, err := os.ReadFile(filepath.Join(root, "srv/acct", dest, "css/app.css"))
		if err != nil || string(data) != "body{}" {
			t.Errorf("%s: unpacked css = %q, %v", format, data, err)
		}
		if target, _ := os.Readlink(filepath.Join(root, "srv/acct", dest, "home.html")); target != "index.html" {
			t.Errorf("%s: link = %q", format, target)
		}
		if _, err := os.Stat(filepath.Join(root, "srv/acct", dest, ".git")); err == nil {
			t.Errorf("%s: excluded files were packed", format)
		}
		if _, err := system.Unpack(ctx, tr, system.UnpackSpec{Archive: name, Dest: dest, Format: format, Owner: me}); !errors.Is(err, system.ErrNotEmpty) {
			t.Errorf("%s: unpacking over files without merging: %v", format, err)
		}
		if _, err := system.Unpack(ctx, tr, system.UnpackSpec{Archive: name, Dest: dest, Format: format, Owner: me, Merge: true}); err != nil {
			t.Errorf("%s: merging: %v", format, err)
		}
	}

	// A zip bomb in miniature and an archive that climbs out.
	var bomb bytes.Buffer
	zw := zip.NewWriter(&bomb)
	w, _ := zw.Create("big.bin")
	w.Write(bytes.Repeat([]byte{0}, 1<<20))
	climb, _ := zw.Create("../outside.txt")
	climb.Write([]byte("x"))
	zw.Close()
	write(t, root, "/srv/acct/bomb.zip", bomb.String())
	if _, err := system.Unpack(ctx, tr, system.UnpackSpec{Archive: "bomb.zip", Dest: "bomb", Format: system.FormatZip, Owner: me, MaxBytes: 1000}); !errors.Is(err, system.ErrTooLarge) {
		t.Errorf("size limit: %v", err)
	}
	if _, err := system.Unpack(ctx, tr, system.UnpackSpec{Archive: "bomb.zip", Dest: "bomb2", Format: system.FormatZip, Owner: me}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("climbing out: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "srv/outside.txt")); err == nil {
		t.Error("an entry escaped the destination")
	}
}

func signingKey(t *testing.T) (*openpgp.Entity, []byte) {
	t.Helper()
	e, err := openpgp.NewEntity("Vendor", "", "release@vendor.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	w, _ := armor.Encode(&b, openpgp.PublicKeyType, nil)
	e.Serialize(w)
	w.Close()
	return e, b.Bytes()
}

func TestInstallSignedArchive(t *testing.T) {
	ctx := context.Background()
	archive := tarGz(t, map[string]string{"node-v22/bin/node": "ELF"}, nil)
	sum := sha256.Sum256(archive)
	sums := []byte(hex.EncodeToString(sum[:]) + "  node-v22.tar.gz\n")
	key, public := signingKey(t)
	var sig bytes.Buffer
	if err := openpgp.ArmoredDetachSign(&sig, key, bytes.NewReader(sums), nil); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{"/node-v22.tar.gz": archive, "/SHASUMS256.txt": sums, "/SHASUMS256.txt.asc": sig.Bytes()}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(data)
	}))
	defer srv.Close()
	root := testRoot(t)
	b := NewWith(Options{Root: root, Runner: &fakeRunner{}, Systemd: &fakeSystemd{}, HTTP: srv.Client()})
	a := system.Archive{
		URL: srv.URL + "/node-v22.tar.gz", Size: int64(len(archive)), Format: "tar.gz", StripComponents: 1,
		Dest:      "/opt/racksail/runtimes/node/22.0.0",
		Signature: &system.ArchiveSignature{Key: "nodejs", URL: srv.URL + "/SHASUMS256.txt.asc", Checksums: srv.URL + "/SHASUMS256.txt", PublicKey: public},
	}
	if err := b.Packages.InstallArchive(ctx, a); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "opt/racksail/runtimes/node/22.0.0/bin/node")); err != nil || string(data) != "ELF" {
		t.Errorf("unpacked = %q, %v", data, err)
	}
	files["/SHASUMS256.txt"] = []byte(strings.Repeat("0", 64) + "  node-v22.tar.gz\n")
	tampered := a
	tampered.Dest = "/opt/racksail/runtimes/node/22.0.1"
	if err := b.Packages.InstallArchive(ctx, tampered); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a checksums list the signature doesn't cover: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "opt/racksail/runtimes/node/22.0.1")); err == nil {
		t.Error("a rejected archive left its directory behind")
	}
}

func TestFirewallKeepsBans(t *testing.T) {
	ctx := context.Background()
	b, runner, _, root := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		args := strings.Join(cmd.Args, " ")
		switch {
		case args == "--json list tables":
			return system.Output{Stdout: []byte(`{"nftables":[{"table":{"family":"inet","name":"racksail"}}]}`)}, nil
		case args == "--json list sets":
			return system.Output{Stdout: []byte(`{"nftables":[{"set":{"family":"inet","table":"racksail","name":"ban_ssh_v4","flags":["timeout"]}},` +
				`{"set":{"family":"inet","table":"racksail","name":"rate_tcp_22_v4","flags":["dynamic","timeout"]}},` +
				`{"set":{"family":"inet","table":"racksail","name":"ban_old_v4","flags":["timeout"]}},` +
				`{"set":{"family":"inet","table":"racksail","name":"block_countries_v4","type":"ipv4_addr","flags":["interval"]}},` +
				`{"set":{"family":"inet","table":"racksail","name":"allow_v4","type":"ipv4_addr","flags":["interval"]}},` +
				`{"set":{"family":"inet","table":"racksail","name":"out_blog","type":"cgroupsv2"}}]}`)}, nil
		case args == "--json list set inet racksail ban_ssh_v4":
			return system.Output{Stdout: []byte(`{"nftables":[{"set":{"elem":[{"elem":{"val":"192.0.2.9","timeout":3600,"expires":1200}}]}}]}`)}, nil
		case args == "--json list set inet racksail block_countries_v4":
			return system.Output{Stdout: []byte(`{"nftables":[{"set":{"elem":[{"prefix":{"addr":"198.51.100.0","len":24}}]}}]}`)}, nil
		case args == "--json list set inet racksail out_blog":
			return system.Output{Stdout: []byte(`{"nftables":[{"set":{"elem":["system.slice/racksail-blog.slice"]}}]}`)}, nil
		case args == "--json list set inet racksail allow_v4":
			t.Error("the allow list, whose elements the ruleset has, is read to be carried over")
		}
		return system.Output{}, nil
	})
	if err := os.MkdirAll(filepath.Join(root, "sys/fs/cgroup/system.slice/racksail-blog.slice"), 0o755); err != nil {
		t.Fatal(err)
	}
	ruleset, err := system.FirewallPolicy{
		Bans: []system.BanSet{{Name: "ssh", Timeout: time.Hour}}, BlockSets: []string{"countries"},
		AllowFrom: []string{"192.0.2.10"},
		Outbound:  []system.OutboundRule{{Mark: 1, Cgroups: "out_blog", CgroupLevel: 2, SNAT4: "203.0.113.20", Out4: "enp1s0"}},
	}.Render()
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Firewall.Apply(ctx, ruleset); err != nil {
		t.Fatal(err)
	}
	var script string
	for _, c := range runner.calls {
		if c.Path == progNft && slices.Equal(c.Args, []string{"--file", "-"}) {
			script = string(c.Stdin)
		}
	}
	if !strings.HasPrefix(script, "delete table inet racksail\n") || !strings.Contains(script, "add element inet racksail ban_ssh_v4 { 192.0.2.9 timeout 1200s }\n") {
		t.Errorf("script = %s", script)
	}
	// Blocked countries and accounts' cgroups stay in the same transaction,
	// rather than being empty until they are added again.
	for _, want := range []string{"add element inet racksail block_countries_v4 { 198.51.100.0/24 }\n", `add element inet racksail out_blog { "system.slice/racksail-blog.slice" }` + "\n"} {
		if !strings.Contains(script, want) {
			t.Errorf("the script lacks %q:\n%s", want, script)
		}
	}
	if strings.Contains(script, "ban_old_v4 {") || strings.Contains(script, "add element inet racksail rate_") {
		t.Errorf("sets the new ruleset drops, and rate meters, are not carried over:\n%s", script)
	}
}

// What can't be carried over is left out on its own: an element nft
// listed that can't be written again, and an account's cgroup whose
// service stopped, which nft would refuse along with the whole switch.
// Everything else of their sets is kept.
func TestFirewallKeepsWhatItCan(t *testing.T) {
	ctx := context.Background()
	loads := 0
	var scripts []string
	var root string
	b, _, _, dir := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		args := strings.Join(cmd.Args, " ")
		switch {
		case args == "--json list tables":
			return system.Output{Stdout: []byte(`{"nftables":[{"table":{"family":"inet","name":"racksail"}}]}`)}, nil
		case args == "--json list sets":
			return system.Output{Stdout: []byte(`{"nftables":[{"set":{"family":"inet","table":"racksail","name":"ban_ssh_v4","flags":["timeout"]}},` +
				`{"set":{"family":"inet","table":"racksail","name":"out_blog","type":"cgroupsv2"}}]}`)}, nil
		case args == "--json list set inet racksail ban_ssh_v4":
			return system.Output{Stdout: []byte(`{"nftables":[{"set":{"elem":[{"elem":{"val":"192.0.2.9","expires":1200}},"not an address",` +
				`{"elem":{"val":"198.51.100.0/24","expires":60}}]}}]}`)}, nil
		case args == "--json list set inet racksail out_blog":
			return system.Output{Stdout: []byte(`{"nftables":[{"set":{"elem":["system.slice/racksail-blog.slice","system.slice/racksail-gone.slice"]}}]}`)}, nil
		case args == "--file -":
			loads++
			scripts = append(scripts, string(cmd.Stdin))
			// The blog's service stops while the first script loads.
			if loads == 1 {
				if err := os.Remove(filepath.Join(root, "sys/fs/cgroup/system.slice/racksail-blog.slice")); err != nil {
					t.Error(err)
				}
				return system.Output{}, errors.New("Error: Could not process rule: No such file or directory")
			}
		}
		return system.Output{}, nil
	})
	root = dir
	if err := os.MkdirAll(filepath.Join(root, "sys/fs/cgroup/system.slice/racksail-blog.slice"), 0o755); err != nil {
		t.Fatal(err)
	}
	ruleset, err := system.FirewallPolicy{
		Bans:     []system.BanSet{{Name: "ssh", Timeout: time.Hour}},
		Outbound: []system.OutboundRule{{Mark: 1, Cgroups: "out_blog", CgroupLevel: 2, SNAT4: "203.0.113.20", Out4: "enp1s0"}},
	}.Render()
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Firewall.Apply(ctx, ruleset); err != nil {
		t.Fatalf("applying when a cgroup went meanwhile: %v", err)
	}
	if loads != 2 {
		t.Fatalf("the ruleset was loaded %d times", loads)
	}
	bans := "add element inet racksail ban_ssh_v4 { 192.0.2.9 timeout 1200s, 198.51.100.0/24 timeout 60s }\n"
	if !strings.Contains(scripts[0], bans) || !strings.Contains(scripts[0], `add element inet racksail out_blog { "system.slice/racksail-blog.slice" }`) {
		t.Errorf("the first script:\n%s", scripts[0])
	}
	if strings.Contains(scripts[0], "racksail-gone") || strings.Contains(scripts[0], "not an address") {
		t.Errorf("the first script kept what can't be kept:\n%s", scripts[0])
	}
	if !strings.Contains(scripts[1], bans) || strings.Contains(scripts[1], "add element inet racksail out_blog") {
		t.Errorf("the script after the blog's cgroup went:\n%s", scripts[1])
	}

	// Without cgroups to blame, a failing load isn't tried again.
	loads = 0
	other, _, _, _ := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		switch strings.Join(cmd.Args, " ") {
		case "--json list tables", "--json list sets":
			return system.Output{Stdout: []byte(`{"nftables":[]}`)}, nil
		case "--file -":
			loads++
			return system.Output{}, errors.New("Error: syntax error")
		}
		return system.Output{}, nil
	})
	if err := other.Firewall.Apply(ctx, ruleset); err == nil || loads != 1 {
		t.Errorf("a failing load = %v, after %d tries", err, loads)
	}
}

func TestUpgradesAndHolds(t *testing.T) {
	ctx := context.Background()
	b, runner, _, _ := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		if cmd.Path == progAptMark && len(cmd.Args) == 1 && cmd.Args[0] == "showhold" {
			return system.Output{Stdout: []byte("mariadb-server\npostgresql-17\n")}, nil
		}
		return system.Output{}, nil
	})
	if err := b.Packages.Upgrade(ctx, true); err != nil {
		t.Fatal(err)
	}
	held, err := b.Packages.Held(ctx)
	if err != nil || !slices.Equal(held, []string{"mariadb-server", "postgresql-17"}) {
		t.Errorf("held = %v, %v", held, err)
	}
	want := []string{
		"/usr/bin/apt-get full-upgrade -y -q -o DPkg::Lock::Timeout=300 -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold",
		"/usr/bin/apt-mark showhold",
	}
	if got := runner.argv(); !slices.Equal(got, want) {
		t.Errorf("commands = %v", got)
	}
}

func TestUpgradablePreviewsTheRightUpgrade(t *testing.T) {
	ctx := context.Background()
	b, runner, _, _ := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		return system.Output{Stdout: []byte("Inst sudo [1.9.16p2-3] (1.9.17-1 Debian:13/stable [amd64])\n")}, nil
	})
	for _, full := range []bool{false, true} {
		ups, err := b.Packages.Upgradable(ctx, full)
		if err != nil || len(ups) != 1 || ups[0].Name != "sudo" {
			t.Errorf("upgradable(%v) = %+v, %v", full, ups, err)
		}
	}
	got := runner.argv()
	if len(got) != 2 || !strings.Contains(got[0], "apt-get upgrade --simulate") || !strings.Contains(got[1], "apt-get full-upgrade --simulate") {
		t.Errorf("commands = %q", got)
	}
}

// On a server that runs from a USB stick, only what came on top of its image
// is upgraded. The rest would take up its memory, and be gone after a
// restart.
func TestUpgradesLeaveTheImageAlone(t *testing.T) {
	ctx := t.Context()
	offered := "Inst sudo [1.9.16p2-3] (1.9.17-1 Debian:13/stable [amd64])\nInst redis-server [5:8.0.2-3] (5:8.0.4-1 Debian-Security:13/stable-security [amd64])\n"
	b, runner, _, root := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		if slices.Contains(cmd.Args, "--simulate") {
			return system.Output{Stdout: []byte(offered)}, nil
		}
		return system.Output{}, nil
	})
	list := filepath.Join(root, system.StickPackagesFile)
	if err := os.MkdirAll(filepath.Dir(list), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(list, []byte("bash\nsudo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ups, err := b.Packages.Upgradable(ctx, true); err != nil || len(ups) != 1 || ups[0].Name != "redis-server" {
		t.Errorf("upgradable = %+v, %v", ups, err)
	}
	if err := b.Packages.Upgrade(ctx, true); err != nil {
		t.Fatal(err)
	}
	want := "/usr/bin/apt-get install --only-upgrade --no-install-recommends -y -q -o DPkg::Lock::Timeout=300 -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold -- redis-server"
	if got := runner.argv(); got[len(got)-1] != want {
		t.Errorf("commands = %q", got)
	}
	offered = "Inst sudo [1.9.16p2-3] (1.9.17-1 Debian:13/stable [amd64])\n"
	before := len(runner.argv())
	if err := b.Packages.Upgrade(ctx, true); err != nil || len(runner.argv()) != before+1 {
		t.Errorf("with nothing to upgrade but the image: %v, %q", err, runner.argv()[before:])
	}
}
