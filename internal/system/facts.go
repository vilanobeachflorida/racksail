package system

import (
	"context"
	"slices"
	"time"
)

// Facts reports what the machine is.
type Facts interface {
	Facts(ctx context.Context) (MachineFacts, error)
}

// MachineFacts describes a machine: its identity, operating system and the
// hardware that decides which modules can run on it.
type MachineFacts struct {
	Hostname  string    `json:"hostname"`
	FQDN      string    `json:"fqdn,omitempty"`
	MachineID string    `json:"machineId,omitempty"`
	BootID    string    `json:"bootId,omitempty"`
	OS        OSRelease `json:"os"`
	Kernel    string    `json:"kernel"`
	// Arch uses Go's names: amd64 or arm64.
	Arch        string   `json:"arch"`
	CPU         CPUInfo  `json:"cpu"`
	MemoryBytes int64    `json:"memoryBytes"`
	SwapBytes   int64    `json:"swapBytes"`
	Firmware    Firmware `json:"firmware"`
	TPM         bool     `json:"tpm" doc:"A TPM 2.0 device is present"`
	// TPMVersion is the major version the TPM reports, such as "2".
	TPMVersion string `json:"tpmVersion,omitempty" doc:"Major version of the TPM, such as 2"`
	// Virtualization is empty on bare metal and names the hypervisor
	// otherwise, as systemd-detect-virt reports it.
	Virtualization string `json:"virtualization,omitempty"`
	// KVM is true when /dev/kvm is usable, so virtual machines can run.
	KVM   bool `json:"kvm"`
	IOMMU bool `json:"iommu" doc:"An IOMMU is active, so devices can be passed through to VMs"`
	// Disks and NICs list the physical block devices and network
	// interfaces, without partitions, loop devices or virtual links.
	Disks []DiskFact `json:"disks,omitempty" doc:"Physical disks"`
	NICs  []NICFact  `json:"nics,omitempty" doc:"Network interfaces backed by a device"`
	// PCI and USB list the devices that can be passed through to virtual
	// machines, and Hugepages the memory the kernel keeps for them.
	PCI       []PCIDeviceFact `json:"pci,omitempty" doc:"PCI devices, with their IOMMU groups"`
	USB       []USBDeviceFact `json:"usb,omitempty" doc:"USB devices plugged in"`
	Hugepages HugepagesFact   `json:"hugepages,omitzero" doc:"The huge pages the kernel keeps"`
	// Timezone should be UTC on every Racksail server.
	Timezone string `json:"timezone"`
	// RacksailBinary is where the racksail executable is installed, one
	// of RacksailBinaries; Racksail says where to take it to be when
	// it's empty.
	RacksailBinary string `json:"racksailBinary,omitempty" doc:"Where the racksail executable is installed: /usr/bin/racksail by its package, /usr/local/bin/racksail by the installer and install.sh"`
	// PrivilegedContainers says root made PrivilegedContainersMarker.
	PrivilegedContainers bool `json:"privilegedContainers,omitempty" doc:"Whether root on the server allows its own container engines containers that could take it over, by making /var/lib/racksail-agent/allow-privileged-containers"`
	// Stick is nil on a server that was installed to a disk.
	Stick       *StickFact `json:"stick,omitempty" doc:"The USB stick the server runs from; missing on a server that was installed to a disk"`
	BootTime    time.Time  `json:"bootTime"`
	CollectedAt time.Time  `json:"collectedAt"`
}

// UsableMemory is the memory there is for what the server runs: all of it,
// less what the image of a server that runs from a USB stick takes for as
// long as it runs.
func (f MachineFacts) UsableMemory() int64 {
	if f.Stick == nil {
		return f.MemoryBytes
	}
	return max(f.MemoryBytes-f.Stick.MemoryBytes, 0)
}

// OSRelease is the subset of /etc/os-release Racksail uses.
type OSRelease struct {
	ID              string `json:"id"`
	VersionID       string `json:"versionId"`
	VersionCodename string `json:"versionCodename,omitempty"`
	PrettyName      string `json:"prettyName,omitempty"`
}

// IsDebian13 reports whether the OS is the one Racksail supports.
func (o OSRelease) IsDebian13() bool { return o.ID == "debian" && o.VersionID == "13" }

// CPUInfo describes the processors.
type CPUInfo struct {
	Model   string `json:"model"`
	Vendor  string `json:"vendor,omitempty" doc:"GenuineIntel, AuthenticAMD or the arm64 implementer"`
	Sockets int    `json:"sockets,omitempty"`
	Cores   int    `json:"cores"`
	Threads int    `json:"threads"`
	// Flags are the feature flags the kernel reports: "flags" on amd64 and
	// "Features" on arm64.
	Flags []string `json:"flags,omitempty" doc:"Feature flags such as vmx, svm, aes or avx2"`
	// Virtualization reports hardware virtualization support (VT-x, AMD-V or
	// the arm64 equivalent), whether or not KVM is currently usable.
	Virtualization bool `json:"virtualization"`
	// VirtualizationType names the extension: vmx, svm or arm64.
	VirtualizationType string `json:"virtualizationType,omitempty" doc:"vmx (Intel VT-x), svm (AMD-V) or arm64"`
}

// HasFlag reports whether the CPU advertises a feature flag.
func (c CPUInfo) HasFlag(flag string) bool { return slices.Contains(c.Flags, flag) }

// Firmware describes how the machine booted.
type Firmware struct {
	UEFI       bool `json:"uefi" doc:"Whether the server booted with UEFI"`
	SecureBoot bool `json:"secureBoot" doc:"Whether UEFI Secure Boot is on"`
}

// DiskFact summarizes a disk for placement and hardware checks. The storage
// module's inventory (Disks.List) has the details.
type DiskFact struct {
	Name       string `json:"name" doc:"Kernel name, such as sda or nvme0n1"`
	Model      string `json:"model,omitempty"`
	Serial     string `json:"serial,omitempty"`
	SizeBytes  int64  `json:"sizeBytes"`
	Rotational bool   `json:"rotational"`
	Removable  bool   `json:"removable"`
	Transport  string `json:"transport,omitempty" doc:"sata, nvme, usb, sas or virtio"`
	// ByID is the disk's link under /dev/disk/by-id, which names it
	// whatever order the kernel finds the disks in.
	ByID string `json:"byId,omitempty" doc:"The disk's link under /dev/disk/by-id"`
}

// NICFact summarizes a network interface backed by a device.
type NICFact struct {
	Name      string `json:"name"`
	MAC       string `json:"mac,omitempty"`
	Driver    string `json:"driver,omitempty"`
	SpeedMbps int    `json:"speedMbps,omitempty"`
	Up        bool   `json:"up"`
}

// VirtualizationFlag returns the feature flag that means hardware
// virtualization on amd64, or "" when there is none.
func VirtualizationFlag(flags []string) string {
	for _, f := range []string{"vmx", "svm"} {
		if slices.Contains(flags, f) {
			return f
		}
	}
	return ""
}
