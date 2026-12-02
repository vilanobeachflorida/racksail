package system

import (
	"slices"
	"strings"
)

// PCIDeviceFact is a PCI device of the server, which can be passed through
// to a virtual machine when the IOMMU keeps it apart from the rest.
type PCIDeviceFact struct {
	// Address is the device's place on the bus, such as 0000:01:00.0.
	Address string `json:"address" doc:"The device's place on the PCI bus" example:"0000:01:00.0"`
	// VendorID and DeviceID are four hexadecimal digits each.
	VendorID string `json:"vendorId" doc:"The vendor's ID, four hexadecimal digits" example:"10de"`
	DeviceID string `json:"deviceId" doc:"The device's ID, four hexadecimal digits" example:"2684"`
	// Vendor and Name come from the PCI ID database when the server has it.
	Vendor string `json:"vendor,omitempty" doc:"The vendor's name" example:"NVIDIA Corporation"`
	Name   string `json:"name,omitempty" doc:"The device's name" example:"AD102 [GeForce RTX 4090]"`
	// Class is the class code's first four hexadecimal digits, such as
	// 0300 for a VGA controller.
	Class string `json:"class" doc:"The device's class, four hexadecimal digits" example:"0300"`
	// IOMMUGroup is the group of devices the IOMMU can't keep apart, which
	// are passed through together; -1 when the IOMMU is off.
	IOMMUGroup int `json:"iommuGroup" doc:"The IOMMU group the device is in; -1 when there is none"`
	// Driver is the kernel driver bound to it, such as nvme or vfio-pci.
	Driver   string `json:"driver,omitempty" doc:"The kernel driver bound to the device" example:"nvidia"`
	NUMANode int    `json:"numaNode,omitempty" doc:"The NUMA node it is attached to"`
	// BootVGA marks the graphics card the firmware showed the console on.
	BootVGA bool `json:"bootVga,omitempty" doc:"Whether the server's console is on this graphics card"`
	// HostUses are what the server itself has behind the device, such as
	// "disk nvme0n1" or "network card enp3s0", which passing it through
	// would take away from the server.
	HostUses []string `json:"hostUses,omitempty" doc:"What the server itself uses behind the device: its disks in use and its network cards that are up"`
}

// GPU reports whether the device is a display controller.
func (d PCIDeviceFact) GPU() bool { return strings.HasPrefix(d.Class, "03") }

// Bridge reports whether the device is a PCI bridge, which IOMMU groups
// may hold beside the devices behind it without stopping passthrough.
func (d PCIDeviceFact) Bridge() bool { return d.Class == "0604" || d.Class == "0600" }

// HostUse is what the server needs the device for, which passing it
// through to a virtual machine would take away from it; empty when
// nothing. It completes "the device is ...".
func (d PCIDeviceFact) HostUse() string {
	switch {
	case d.Bridge():
		return "a bridge the devices behind it hang from"
	case d.BootVGA:
		return "the graphics card the server's own console is on"
	case strings.HasPrefix(d.Class, "06"), d.Class == "0500", d.Class == "0c05", d.Class == "0800":
		return "part of the motherboard"
	case len(d.HostUses) > 0:
		return "in use by the server, for its " + strings.Join(d.HostUses, " and ")
	}
	return ""
}

// TakenFromHost reports what passing the PCI device at an address through
// to a virtual machine would take away from the server: the device itself
// or another one of its IOMMU group, which goes with it, and what the
// server needs that one for. A bridge in the group stays with the server.
// An address the facts don't list has nothing of the server's behind it.
func (f MachineFacts) TakenFromHost(address string) (PCIDeviceFact, string, bool) {
	i := slices.IndexFunc(f.PCI, func(d PCIDeviceFact) bool { return d.Address == address })
	if i < 0 {
		return PCIDeviceFact{}, "", false
	}
	d := f.PCI[i]
	if use := d.HostUse(); use != "" {
		return d, use, true
	}
	if d.IOMMUGroup < 0 {
		return PCIDeviceFact{}, "", false
	}
	for _, o := range f.PCI {
		if o.IOMMUGroup != d.IOMMUGroup || o.Address == d.Address || o.Bridge() {
			continue
		}
		if use := o.HostUse(); use != "" {
			return o, use, true
		}
	}
	return PCIDeviceFact{}, "", false
}

// HostDevices lists the addresses of the PCI devices that passing through
// to a virtual machine would take something away from the server, as
// TakenFromHost says.
func (f MachineFacts) HostDevices() []string {
	var out []string
	for _, d := range f.PCI {
		if _, _, taken := f.TakenFromHost(d.Address); taken {
			out = append(out, d.Address)
		}
	}
	return out
}

// USBDeviceFact is a USB device plugged into the server.
type USBDeviceFact struct {
	// Path is where it is plugged in, such as 1-2.3, and Bus and Device
	// its numbers now, which change when it is plugged in again.
	Path      string `json:"path" doc:"Where the device is plugged in, such as 1-2.3"`
	Bus       int    `json:"bus" doc:"The USB bus it is on"`
	Device    int    `json:"device" doc:"Its number on the bus, which changes when it is plugged in again"`
	VendorID  string `json:"vendorId" doc:"The vendor's ID, four hexadecimal digits" example:"10c4"`
	ProductID string `json:"productId" doc:"The product's ID, four hexadecimal digits" example:"ea60"`
	// Manufacturer, Product and Serial are what the device says of itself.
	Manufacturer string `json:"manufacturer,omitempty" doc:"Who made it, as it says" example:"Silicon Labs"`
	Product      string `json:"product,omitempty" doc:"What it is, as it says" example:"Sonoff Zigbee 3.0 USB Dongle Plus"`
	Serial       string `json:"serial,omitempty" doc:"Its serial number, when it has one"`
	// SpeedMbps is its link speed.
	SpeedMbps int `json:"speedMbps,omitempty" doc:"Its link speed, in Mbit/s"`
	// Hub marks hubs, which aren't passed through.
	Hub bool `json:"hub,omitempty" doc:"Whether it is a hub"`
}

// HugepagesFact says what huge pages the kernel keeps for virtual machines'
// memory.
type HugepagesFact struct {
	// PageBytes is the default huge page's size, 2 MiB on most servers.
	PageBytes int64 `json:"pageBytes,omitempty" doc:"The size of a huge page, in bytes"`
	Total     int   `json:"total,omitempty" doc:"How many huge pages the kernel keeps"`
	Free      int   `json:"free,omitempty" doc:"How many of them nothing uses"`
}

// pciClasses names the PCI classes servers have, by the class code's first
// four hexadecimal digits, or its first two for the rest of a class.
var pciClasses = map[string]string{
	"0100": "SCSI storage controller", "0101": "IDE interface", "0104": "RAID controller", "0106": "SATA controller",
	"0107": "Serial Attached SCSI controller", "0108": "Non-volatile memory controller", "01": "Storage controller",
	"0200": "Ethernet controller", "0280": "Network controller", "02": "Network controller",
	"0300": "VGA compatible controller", "0302": "3D controller", "0380": "Display controller", "03": "Display controller",
	"0401": "Multimedia audio controller", "0403": "Audio device", "04": "Multimedia controller",
	"0500": "RAM memory", "05": "Memory controller",
	"0600": "Host bridge", "0601": "ISA bridge", "0604": "PCI bridge", "06": "Bridge",
	"0700": "Serial controller", "07": "Communication controller",
	"0800": "PIC", "0805": "SD host controller", "0806": "IOMMU", "08": "System peripheral",
	"0c03": "USB controller", "0c05": "SMBus", "0c": "Serial bus controller",
	"0d": "Wireless controller", "10": "Encryption controller", "11": "Signal processing controller",
	"12": "Processing accelerator",
}

// PCIClassName names a PCI class code such as 0300, or "" for one it
// doesn't know.
func PCIClassName(class string) string {
	class = strings.ToLower(class)
	if n, ok := pciClasses[class]; ok {
		return n
	}
	if len(class) >= 2 {
		return pciClasses[class[:2]]
	}
	return ""
}
