package system

import (
	"slices"
	"testing"
)

// hostFacts is a server whose PCI devices are each needed by it in one of
// the ways passthrough would take away, or free.
func hostFacts() MachineFacts {
	return MachineFacts{IOMMU: true, PCI: []PCIDeviceFact{
		{Address: "0000:00:00.0", Class: "0600", IOMMUGroup: 0, Name: "Host Bridge"},
		{Address: "0000:00:01.0", Class: "0604", IOMMUGroup: 1, Name: "PCI Express Root Port"},
		{Address: "0000:00:02.0", Class: "0300", IOMMUGroup: 2, Name: "UHD Graphics 770", BootVGA: true},
		{Address: "0000:00:14.0", Class: "0c03", IOMMUGroup: 3, Name: "USB Controller"},
		{Address: "0000:00:14.2", Class: "0500", IOMMUGroup: 3, Name: "Shared SRAM"},
		{Address: "0000:00:1f.4", Class: "0c05", IOMMUGroup: 4, Name: "SMBus"},
		{Address: "0000:00:1f.5", Class: "0800", IOMMUGroup: 9, Name: "PIC"},
		{Address: "0000:00:1c.0", Class: "0604", IOMMUGroup: 5, Name: "PCI Express Root Port"},
		{Address: "0000:01:00.0", Class: "0300", IOMMUGroup: 5, Name: "GeForce RTX 4090"},
		{Address: "0000:01:00.1", Class: "0403", IOMMUGroup: 5, Name: "HD Audio"},
		{Address: "0000:02:00.0", Class: "0108", IOMMUGroup: 6, Name: "NVMe SSD Controller", HostUses: []string{"disk nvme0n1"}},
		{Address: "0000:03:00.0", Class: "0200", IOMMUGroup: 7, HostUses: []string{"network card enp3s0", "network card enp3s0d1"}},
		{Address: "0000:04:00.0", Class: "0200", IOMMUGroup: 8, Name: "I350 Gigabit port 0"},
		{Address: "0000:04:00.1", Class: "0200", IOMMUGroup: 8, Name: "I350 Gigabit port 1", HostUses: []string{"network card enp4s0f1"}},
		{Address: "0000:05:00.0", Class: "0106", IOMMUGroup: -1, Name: "SATA Controller"},
	}}
}

// What passing a device through would take from the server is found for
// the device and for what its IOMMU group takes with it, bridges aside,
// with the words the panel's refusal uses.
func TestTakenFromHost(t *testing.T) {
	f := hostFacts()
	for addr, want := range map[string][2]string{
		"0000:00:00.0": {"0000:00:00.0", "a bridge the devices behind it hang from"},
		"0000:00:01.0": {"0000:00:01.0", "a bridge the devices behind it hang from"},
		"0000:00:02.0": {"0000:00:02.0", "the graphics card the server's own console is on"},
		"0000:00:14.0": {"0000:00:14.2", "part of the motherboard"},
		"0000:00:14.2": {"0000:00:14.2", "part of the motherboard"},
		"0000:00:1f.4": {"0000:00:1f.4", "part of the motherboard"},
		"0000:00:1f.5": {"0000:00:1f.5", "part of the motherboard"},
		"0000:02:00.0": {"0000:02:00.0", "in use by the server, for its disk nvme0n1"},
		"0000:03:00.0": {"0000:03:00.0", "in use by the server, for its network card enp3s0 and network card enp3s0d1"},
		"0000:04:00.0": {"0000:04:00.1", "in use by the server, for its network card enp4s0f1"},
		"0000:04:00.1": {"0000:04:00.1", "in use by the server, for its network card enp4s0f1"},
		"0000:01:00.0": {},
		"0000:01:00.1": {},
		"0000:05:00.0": {},
		"0000:09:00.0": {},
	} {
		d, use, taken := f.TakenFromHost(addr)
		if taken != (want[0] != "") || d.Address != want[0] || use != want[1] {
			t.Errorf("TakenFromHost(%s) = %s, %q, %v; want %s, %q", addr, d.Address, use, taken, want[0], want[1])
		}
	}
	want := []string{"0000:00:00.0", "0000:00:01.0", "0000:00:02.0", "0000:00:14.0", "0000:00:14.2", "0000:00:1f.4", "0000:00:1f.5", "0000:00:1c.0", "0000:02:00.0", "0000:03:00.0", "0000:04:00.0", "0000:04:00.1"}
	if got := f.HostDevices(); !slices.Equal(got, want) {
		t.Errorf("HostDevices() = %v, want %v", got, want)
	}
	if got := (MachineFacts{}).HostDevices(); len(got) != 0 {
		t.Errorf("a server without PCI devices needs %v", got)
	}
}

// Importing leaves out the devices that would pass through to a virtual
// machine what the server needs, as a PCI device or a graphics card, each
// once beside what Unmanaged finds; a system container shares graphics
// cards with the server and keeps them.
func TestLeftOutHostDevices(t *testing.T) {
	host := hostFacts().HostDevices()
	vm := Instance{Name: "w", Type: InstanceVM, Pool: "racksail", Devices: map[string]Device{
		"root":        {"type": "disk", "path": "/", "pool": "racksail"},
		"gpu-console": {"type": "gpu", "gputype": "physical", "pci": "0000:00:02.0"},
		"gpu-rtx":     {"type": "gpu", "gputype": "physical", "pci": "0000:01:00.0"},
		"pci-audio":   {"type": "pci", "address": "0000:01:00.1"},
		"pci-nvme":    {"type": "pci", "address": "0000:02:00.0"},
		"pci-port0":   {"type": "pci", "address": "0000:04:00.0"},
		"pci-odd":     {"type": "pci", "address": "0000:03:00.0", "driver": "igc"},
		"hostfs":      {"type": "disk", "source": "/", "path": "/mnt/host"},
	}}
	keys, devices := LeftOut(vm, host)
	if want := []string{"gpu-console", "hostfs", "pci-nvme", "pci-odd", "pci-port0"}; len(keys) != 0 || !slices.Equal(devices, want) {
		t.Errorf("LeftOut(a virtual machine) = %v %v, want %v", keys, devices, want)
	}
	if _, devices := LeftOut(vm, nil); !slices.Equal(devices, []string{"hostfs", "pci-odd"}) {
		t.Errorf("without the server's devices, LeftOut = %v", devices)
	}
	ct := Instance{Name: "c", Type: InstanceContainer, Pool: "racksail", Devices: map[string]Device{
		"root": {"type": "disk", "path": "/", "pool": "racksail"},
		"gpu0": {"type": "gpu", "gputype": "physical", "pci": "0000:00:02.0"},
	}}
	if keys, devices := LeftOut(ct, host); len(keys)+len(devices) != 0 {
		t.Errorf("LeftOut(a system container) = %v %v", keys, devices)
	}
	for d, want := range map[string]string{"pci": "0000:02:00.0", "gpu": "0000:00:02.0"} {
		if got, ok := PassedThrough(vm.Devices[map[string]string{"pci": "pci-nvme", "gpu": "gpu-console"}[d]]); !ok || got != want {
			t.Errorf("PassedThrough(%s) = %s, %v", d, got, ok)
		}
	}
	if _, ok := PassedThrough(vm.Devices["root"]); ok {
		t.Error("a disk passes a PCI device through")
	}
}
