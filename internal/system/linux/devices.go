package linux

import (
	"bufio"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// pciIDFiles are where Debian keeps the PCI ID database, pciutils' first.
var pciIDFiles = []string{"/usr/share/misc/pci.ids", "/usr/share/hwdata/pci.ids"}

// pciDevices lists the server's PCI devices from sysfs, with their IOMMU
// groups, drivers and names.
func (f *facts) pciDevices() []system.PCIDeviceFact {
	dir := f.h.path("/sys/bus/pci/devices")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	uses := f.pciHostUses()
	var out []system.PCIDeviceFact
	for _, e := range entries {
		addr := e.Name()
		if !system.ValidPCIAddress(addr) {
			continue
		}
		dev := filepath.Join(dir, addr)
		d := system.PCIDeviceFact{
			Address:    addr,
			VendorID:   hexID(readTrim(filepath.Join(dev, "vendor"))),
			DeviceID:   hexID(readTrim(filepath.Join(dev, "device"))),
			Class:      pciClass(readTrim(filepath.Join(dev, "class"))),
			IOMMUGroup: -1,
			Driver:     linkBase(filepath.Join(dev, "driver")),
			BootVGA:    readTrim(filepath.Join(dev, "boot_vga")) == "1",
			HostUses:   uses[addr],
		}
		if g := linkBase(filepath.Join(dev, "iommu_group")); g != "" {
			if n, err := strconv.Atoi(g); err == nil {
				d.IOMMUGroup = n
			}
		}
		if n, err := strconv.Atoi(readTrim(filepath.Join(dev, "numa_node"))); err == nil && n > 0 {
			d.NUMANode = n
		}
		out = append(out, d)
	}
	slices.SortFunc(out, func(a, b system.PCIDeviceFact) int { return strings.Compare(a.Address, b.Address) })
	f.namePCI(out)
	return out
}

// pciHostUses maps PCI addresses to what the server itself has behind
// them: disks it mounts, swaps on, or builds arrays, volumes or Btrfs
// filesystems from, and network cards that are up or part of a bridge or
// bond. Every device on the way to one counts, as the disk or card goes
// with any of them.
func (f *facts) pciHostUses() map[string][]string {
	uses := map[string][]string{}
	mark := func(link, use string) {
		target, err := filepath.EvalSymlinks(link)
		if err != nil {
			return
		}
		for _, part := range strings.Split(filepath.ToSlash(target), "/") {
			if system.ValidPCIAddress(part) && !slices.Contains(uses[part], use) {
				uses[part] = append(uses[part], use)
			}
		}
	}
	busy := f.busyBlockDevices()
	blocks := f.h.path("/sys/block")
	disks, _ := os.ReadDir(blocks)
	for _, e := range disks {
		if diskBusy(filepath.Join(blocks, e.Name()), e.Name(), busy) {
			mark(filepath.Join(blocks, e.Name()), "disk "+e.Name())
		}
	}
	nets := f.h.path("/sys/class/net")
	cards, _ := os.ReadDir(nets)
	for _, e := range cards {
		dir := filepath.Join(nets, e.Name())
		if netBusy(dir) {
			mark(filepath.Join(dir, "device"), "network card "+e.Name())
		}
	}
	return uses
}

// busyBlockDevices are the block devices, disks or partitions, the
// server mounts, swaps on or has in a Btrfs filesystem.
func (f *facts) busyBlockDevices() map[string]bool {
	busy := map[string]bool{}
	add := func(dev string) {
		if !strings.HasPrefix(dev, "/dev/") {
			return
		}
		if target, err := filepath.EvalSymlinks(f.h.path(dev)); err == nil {
			busy[filepath.Base(target)] = true
		}
		busy[filepath.Base(dev)] = true
	}
	for _, file := range []string{"/proc/self/mounts", "/proc/swaps"} {
		data, err := os.ReadFile(f.h.path(file))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			if fields := strings.Fields(line); len(fields) > 0 {
				add(fields[0])
			}
		}
	}
	filesystems, _ := os.ReadDir(f.h.path("/sys/fs/btrfs"))
	for _, fs := range filesystems {
		devs, _ := os.ReadDir(filepath.Join(f.h.path("/sys/fs/btrfs"), fs.Name(), "devices"))
		for _, d := range devs {
			busy[d.Name()] = true
		}
	}
	return busy
}

// diskBusy says whether the server uses a disk: it or one of its
// partitions is busy, or holds part of an array or a volume group.
func diskBusy(dir, disk string, busy map[string]bool) bool {
	held := func(dir string) bool {
		holders, _ := os.ReadDir(filepath.Join(dir, "holders"))
		return len(holders) > 0
	}
	if busy[disk] || held(dir) {
		return true
	}
	parts, _ := os.ReadDir(dir)
	for _, p := range parts {
		sub := filepath.Join(dir, p.Name())
		if _, err := os.Stat(filepath.Join(sub, "partition")); err != nil {
			continue
		}
		if busy[p.Name()] || held(sub) {
			return true
		}
	}
	return false
}

// netBusy says whether the server uses a network card: it is up, or part
// of a bridge or bond. Virtual interfaces have no device behind them.
func netBusy(dir string) bool {
	if _, err := os.Stat(filepath.Join(dir, "device")); err != nil {
		return false
	}
	if _, err := os.Lstat(filepath.Join(dir, "master")); err == nil {
		return true
	}
	flags, err := strconv.ParseUint(strings.TrimPrefix(readTrim(filepath.Join(dir, "flags")), "0x"), 16, 64)
	return err == nil && flags&1 != 0
}

// hexID turns sysfs's 0x10de into 10de.
func hexID(v string) string { return strings.ToLower(strings.TrimPrefix(v, "0x")) }

// pciClass turns sysfs's 0x030000 into 0300.
func pciClass(v string) string {
	v = hexID(v)
	if len(v) >= 4 {
		return v[:4]
	}
	return v
}

func readTrim(p string) string {
	data, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// linkBase is the last element of where a symbolic link points, such as
// the driver bound to a device.
func linkBase(p string) string {
	target, err := os.Readlink(p)
	if err != nil {
		return ""
	}
	return path.Base(filepath.ToSlash(target))
}

// namePCI fills in vendors' and devices' names from the PCI ID database,
// reading only as far as it needs to.
func (f *facts) namePCI(devs []system.PCIDeviceFact) {
	if len(devs) == 0 {
		return
	}
	want := map[string]bool{}
	for _, d := range devs {
		want[d.VendorID] = true
	}
	for _, file := range pciIDFiles {
		fh, err := os.Open(f.h.path(file))
		if err != nil {
			continue
		}
		vendors, devices := parsePCIIDs(bufio.NewScanner(fh), want)
		fh.Close()
		for i := range devs {
			devs[i].Vendor = vendors[devs[i].VendorID]
			devs[i].Name = devices[devs[i].VendorID+":"+devs[i].DeviceID]
		}
		return
	}
}

// parsePCIIDs reads the vendors asked for and their devices from a
// pci.ids file: vendors start a line, their devices follow indented by a
// tab, and subsystems by two.
func parsePCIIDs(sc *bufio.Scanner, want map[string]bool) (vendors, devices map[string]string) {
	vendors, devices = map[string]string{}, map[string]string{}
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	current := ""
	for sc.Scan() {
		line := sc.Text()
		if line == "" || line[0] == '#' {
			continue
		}
		// The device classes come after the vendors.
		if strings.HasPrefix(line, "C ") {
			break
		}
		switch {
		case line[0] != '\t':
			id, name, ok := strings.Cut(line, "  ")
			current = ""
			if ok && want[id] {
				current = id
				vendors[id] = strings.TrimSpace(name)
			}
		case current != "" && !strings.HasPrefix(line, "\t\t"):
			id, name, ok := strings.Cut(strings.TrimPrefix(line, "\t"), "  ")
			if ok {
				devices[current+":"+id] = strings.TrimSpace(name)
			}
		}
	}
	return vendors, devices
}

// usbDevices lists the USB devices plugged in, from sysfs.
func (f *facts) usbDevices() []system.USBDeviceFact {
	dir := f.h.path("/sys/bus/usb/devices")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []system.USBDeviceFact
	for _, e := range entries {
		name := e.Name()
		// Interfaces have a colon; devices don't.
		if strings.Contains(name, ":") {
			continue
		}
		dev := filepath.Join(dir, name)
		vendor := readTrim(filepath.Join(dev, "idVendor"))
		product := readTrim(filepath.Join(dev, "idProduct"))
		if vendor == "" || product == "" {
			continue
		}
		bus, _ := strconv.Atoi(readTrim(filepath.Join(dev, "busnum")))
		num, _ := strconv.Atoi(readTrim(filepath.Join(dev, "devnum")))
		speed, _ := strconv.ParseFloat(readTrim(filepath.Join(dev, "speed")), 64)
		out = append(out, system.USBDeviceFact{
			Path: name, Bus: bus, Device: num, VendorID: strings.ToLower(vendor), ProductID: strings.ToLower(product),
			Manufacturer: readTrim(filepath.Join(dev, "manufacturer")), Product: readTrim(filepath.Join(dev, "product")),
			Serial: readTrim(filepath.Join(dev, "serial")), SpeedMbps: int(speed),
			Hub: readTrim(filepath.Join(dev, "bDeviceClass")) == "09",
		})
	}
	slices.SortFunc(out, func(a, b system.USBDeviceFact) int {
		if a.Bus != b.Bus {
			return a.Bus - b.Bus
		}
		return a.Device - b.Device
	})
	return out
}

// hugepages reads the huge pages the kernel keeps from /proc/meminfo.
func (f *facts) hugepages() system.HugepagesFact {
	data, err := os.ReadFile(f.h.path("/proc/meminfo"))
	if err != nil {
		return system.HugepagesFact{}
	}
	return parseHugepages(string(data))
}

func parseHugepages(meminfo string) system.HugepagesFact {
	var h system.HugepagesFact
	for _, line := range strings.Split(meminfo, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		fields := strings.Fields(value)
		if len(fields) == 0 {
			continue
		}
		n, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			continue
		}
		switch key {
		case "HugePages_Total":
			h.Total = int(n)
		case "HugePages_Free":
			h.Free = int(n)
		case "Hugepagesize":
			h.PageBytes = n << 10
		}
	}
	return h
}
