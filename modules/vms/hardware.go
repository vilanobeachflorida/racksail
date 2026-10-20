package vms

import (
	"fmt"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// HostReport is what the server offers machines: its hardware, its PCI
// devices by IOMMU group with whether each can be passed through, its USB
// devices, and what it can't do, with why.
type HostReport struct {
	Arch        string               `json:"arch" doc:"amd64 or arm64"`
	CPU         HostCPU              `json:"cpu" doc:"The server's processors"`
	MemoryBytes int64                `json:"memoryBytes" doc:"The server's memory, in bytes"`
	Firmware    system.Firmware      `json:"firmware" doc:"How the server booted"`
	KVM         bool                 `json:"kvm" doc:"Whether virtual machines can run"`
	IOMMU       bool                 `json:"iommu" doc:"Whether the IOMMU is on, so devices can be passed through"`
	Nested      string               `json:"nested,omitempty" doc:"The hypervisor the server itself runs in, when it is a virtual machine"`
	Hugepages   system.HugepagesFact `json:"hugepages" doc:"The huge pages the server keeps for machines"`
	Checks      []HardwareCheck      `json:"checks" doc:"What the server can and can't do for machines, with why"`
	Groups      []IOMMUGroup         `json:"groups" doc:"The PCI devices, by IOMMU group"`
	USB         []USBReport          `json:"usb" doc:"The USB devices plugged in"`
}

// HostCPU is the server's processors.
type HostCPU struct {
	Model   string `json:"model" doc:"The processor's model"`
	Cores   int    `json:"cores" doc:"How many cores it has"`
	Threads int    `json:"threads" doc:"How many threads it runs, which machines' CPUs are pinned to by number"`
	// Virtualization is vmx, svm, arm64, or empty without it.
	Virtualization string `json:"virtualization,omitempty" doc:"The hardware virtualization it has: vmx for Intel VT-x, svm for AMD-V or arm64; none when left out"`
}

// HardwareCheck is one thing machines need of the server, and whether it
// has it.
type HardwareCheck struct {
	// ID is virtualization, kvm, iommu, nested or hugepages.
	ID string `json:"id" enum:"virtualization,kvm,iommu,nested,hugepages" doc:"What is checked"`
	// Status is ok, warning or error.
	Status string `json:"status" enum:"ok,warning,error" doc:"ok, warning, or error when machines can't do without it"`
	// Message says what was found and what to do, in English; the panel
	// says it in the person's language from ID and Status.
	Message string `json:"message" doc:"What was found and what to do"`
}

// IOMMUGroup is a group of PCI devices the IOMMU can't keep apart.
type IOMMUGroup struct {
	ID      int         `json:"id" doc:"The group's number; -1 for devices outside any group, while the IOMMU is off"`
	Devices []PCIReport `json:"devices" doc:"Its devices"`
}

// PCIReport is a PCI device and what passing it through means.
type PCIReport struct {
	system.PCIDeviceFact
	ClassName string `json:"className,omitempty" doc:"What kind of device it is" example:"VGA compatible controller"`
	// Passable says it can be passed through; Reason says why not, or
	// what to be careful about.
	Passable bool   `json:"passable" doc:"Whether it can be passed through to a virtual machine"`
	Reason   string `json:"reason,omitempty" doc:"Why it can't be passed through, or what to be careful of"`
	// Together are the devices of its group that go with it.
	Together []string `json:"together,omitempty" doc:"The other devices of its group, which go to the machine with it"`
	// UsedBy is the machine it is passed through to.
	UsedBy store.ID `json:"usedBy,omitempty" doc:"The machine it is passed through to"`
}

// USBReport is a USB device and the machine it is passed through to.
type USBReport struct {
	system.USBDeviceFact
	UsedBy store.ID `json:"usedBy,omitempty" doc:"The machine it is passed through to"`
}

// hostReport describes the server for machines, from its facts and the
// machines placed on it.
func hostReport(f system.MachineFacts, machines []*store.Object[MachineSpec, MachineStatus]) HostReport {
	r := HostReport{
		Arch: f.Arch, MemoryBytes: f.MemoryBytes, Firmware: f.Firmware, KVM: f.KVM, IOMMU: f.IOMMU, Nested: f.Virtualization, Hugepages: f.Hugepages,
		CPU:    HostCPU{Model: f.CPU.Model, Cores: f.CPU.Cores, Threads: f.CPU.Threads, Virtualization: f.CPU.VirtualizationType},
		Groups: []IOMMUGroup{}, USB: []USBReport{},
	}
	if !f.CPU.Virtualization {
		r.CPU.Virtualization = ""
	}
	r.Checks = hardwareChecks(f)
	pciUser := map[string]store.ID{}
	usbUser := map[string]store.ID{}
	for _, m := range machines {
		for _, p := range m.Spec.PCI {
			pciUser[p.Address] = m.ID
		}
		for _, u := range m.Spec.USB {
			usbUser[u.VendorID+":"+u.ProductID+":"+u.Serial] = m.ID
			usbUser[u.VendorID+":"+u.ProductID+":"] = m.ID
		}
	}
	byGroup := map[int][]system.PCIDeviceFact{}
	var ids []int
	for _, d := range f.PCI {
		if _, ok := byGroup[d.IOMMUGroup]; !ok {
			ids = append(ids, d.IOMMUGroup)
		}
		byGroup[d.IOMMUGroup] = append(byGroup[d.IOMMUGroup], d)
	}
	slices.Sort(ids)
	for _, id := range ids {
		devs := byGroup[id]
		slices.SortFunc(devs, func(a, b system.PCIDeviceFact) int { return strings.Compare(a.Address, b.Address) })
		g := IOMMUGroup{ID: id}
		// A device goes through with its whole group, so one the server
		// can't give up keeps every device of its group.
		stuck := ""
		for _, o := range devs {
			if ok, _ := passable(f, o); !ok && !o.Bridge() && stuck == "" {
				stuck = o.Address
			}
		}
		for _, d := range devs {
			rep := PCIReport{PCIDeviceFact: d, ClassName: system.PCIClassName(d.Class), UsedBy: pciUser[d.Address]}
			rep.Passable, rep.Reason = passable(f, d)
			if rep.Passable && stuck != "" {
				rep.Passable, rep.Reason = false, "Its IOMMU group holds "+stuck+", which can't be passed through, and a group only goes through whole."
			}
			for _, o := range devs {
				if o.Address != d.Address && !o.Bridge() {
					rep.Together = append(rep.Together, o.Address)
				}
			}
			g.Devices = append(g.Devices, rep)
		}
		r.Groups = append(r.Groups, g)
	}
	for _, u := range f.USB {
		if u.Hub {
			continue
		}
		used := usbUser[u.VendorID+":"+u.ProductID+":"+u.Serial]
		if used == "" {
			used = usbUser[u.VendorID+":"+u.ProductID+":"]
		}
		r.USB = append(r.USB, USBReport{USBDeviceFact: u, UsedBy: used})
	}
	return r
}

// hardwareChecks says what machines can and can't do on the server.
func hardwareChecks(f system.MachineFacts) []HardwareCheck {
	var out []HardwareCheck
	switch {
	case f.CPU.Virtualization:
		out = append(out, HardwareCheck{ID: "virtualization", Status: "ok", Message: "The processor has hardware virtualization (" + strings.ToUpper(f.CPU.VirtualizationType) + ")."})
	default:
		out = append(out, HardwareCheck{ID: "virtualization", Status: "error", Message: "The processor has no hardware virtualization, or it is off in the firmware. Turn on Intel VT-x or AMD-V in the firmware's settings; until then only system containers run."})
	}
	switch {
	case f.KVM:
		out = append(out, HardwareCheck{ID: "kvm", Status: "ok", Message: "KVM is available, so virtual machines run at full speed."})
	default:
		out = append(out, HardwareCheck{ID: "kvm", Status: "error", Message: "KVM isn't available, so virtual machines can't run: /dev/kvm is missing. It comes once hardware virtualization is on; system containers run either way."})
	}
	switch {
	case f.IOMMU:
		out = append(out, HardwareCheck{ID: "iommu", Status: "ok", Message: "The IOMMU is on, so PCI devices such as graphics cards can be passed through."})
	default:
		out = append(out, HardwareCheck{ID: "iommu", Status: "warning", Message: "The IOMMU is off, so no PCI device can be passed through. Turn on VT-d or AMD-Vi in the firmware, and add intel_iommu=on (Intel) or amd_iommu=on (AMD) to the kernel's command line."})
	}
	if f.Virtualization != "" {
		out = append(out, HardwareCheck{ID: "nested", Status: "warning", Message: "This server is itself a virtual machine (" + f.Virtualization + "), so machines run nested: slower, and without passthrough."})
	}
	if h := f.Hugepages; h.Total > 0 {
		out = append(out, HardwareCheck{ID: "hugepages", Status: "ok", Message: fmt.Sprintf("The kernel keeps %d MiB of huge pages, %d MiB of them free.", int64(h.Total)*h.PageBytes>>20, int64(h.Free)*h.PageBytes>>20)})
	}
	return out
}

// passable says whether a PCI device can be passed through: when it can't,
// why, and when it can, what to be careful of.
func passable(f system.MachineFacts, d system.PCIDeviceFact) (bool, string) {
	if !f.IOMMU || d.IOMMUGroup < 0 {
		return false, "The IOMMU is off."
	}
	if use := hostUse(d); use != "" {
		return false, "It is " + use + "."
	}
	switch {
	case strings.HasPrefix(d.Class, "01"):
		return true, "Every disk on it goes to the machine with it."
	case strings.HasPrefix(d.Class, "02"):
		return true, "Its network ports go to the machine with it."
	case d.Class == "0c03":
		return true, "Every USB device plugged into it goes with it."
	}
	return true, ""
}

// hostUse is what the server needs a PCI device for, which passing it
// through would take away from it; empty when nothing. It completes
// "the device is ...".
func hostUse(d system.PCIDeviceFact) string {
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

// checkHardware refuses a machine the server can't run: a virtual machine
// without KVM, devices it doesn't have or that aren't free, CPUs it
// doesn't have and more huge pages than it can keep.
func checkHardware(f system.MachineFacts, id store.ID, s MachineSpec, others []*store.Object[MachineSpec, MachineStatus]) error {
	if s.Type == TypeVM && !f.KVM {
		reason := "KVM isn't available"
		if !f.CPU.Virtualization {
			reason = "the processor's hardware virtualization is missing or off in the firmware"
		}
		return ErrNoKVM.New("reason", reason)
	}
	var fields []i18n.FieldError
	for i, c := range s.CPUSet {
		if f.CPU.Threads > 0 && c >= f.CPU.Threads {
			fields = append(fields, i18n.Field(fmt.Sprintf("spec.cpuSet[%d]", i), i18n.ErrBadValue, "reason", fmt.Sprintf("the server has CPUs 0 to %d", f.CPU.Threads-1)))
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	mine := map[string]bool{}
	for _, p := range s.PCI {
		mine[p.Address] = true
	}
	for _, p := range s.PCI {
		i := slices.IndexFunc(f.PCI, func(d system.PCIDeviceFact) bool { return d.Address == p.Address })
		if i < 0 {
			return ErrDeviceUnknown.New("kind", "PCI", "device", p.Address)
		}
		d := f.PCI[i]
		if s.Type == TypeContainer {
			// A system container gets a graphics card's render and display
			// devices, which it shares with the server and other
			// containers, so neither the IOMMU nor the card's group matter.
			if !p.GPU || !d.GPU() {
				return ErrDeviceUnknown.New("kind", "graphics", "device", p.Address)
			}
			continue
		}
		if !f.IOMMU || d.IOMMUGroup < 0 {
			return ErrNoIOMMU.New("device", deviceName(d))
		}
		if use := hostUse(d); use != "" {
			return ErrDeviceHost.New("device", deviceName(d), "use", use)
		}
		var missing []string
		for _, o := range f.PCI {
			if o.IOMMUGroup != d.IOMMUGroup || o.Address == d.Address || o.Bridge() {
				continue
			}
			if use := hostUse(o); use != "" {
				return ErrDeviceHost.New("device", deviceName(o), "use", use)
			}
			if !mine[o.Address] {
				missing = append(missing, o.Address)
			}
		}
		if len(missing) > 0 {
			return ErrDeviceShared.New("device", deviceName(d), "others", strings.Join(missing, ", "))
		}
		if p.GPU && !d.GPU() {
			return ErrDeviceUnknown.New("kind", "graphics", "device", p.Address)
		}
	}
	for _, o := range others {
		if o.ID == id || o.Deleted() {
			continue
		}
		for _, p := range o.Spec.PCI {
			// System containers share graphics cards; a virtual machine
			// has its devices to itself.
			if mine[p.Address] && (s.Type == TypeVM || o.Spec.Type == TypeVM) {
				return ErrDeviceTaken.New("device", p.Address, "machine", o.Spec.Name)
			}
		}
		for _, u := range o.Spec.USB {
			for _, w := range s.USB {
				// A device given without a serial is any device of its
				// vendor and product, so it meets one given with a serial.
				if u.VendorID == w.VendorID && u.ProductID == w.ProductID && (u.Serial == w.Serial || u.Serial == "" || w.Serial == "") {
					return ErrDeviceTaken.New("device", w.VendorID+":"+w.ProductID, "machine", o.Spec.Name)
				}
			}
		}
	}
	if need := hugepagesMiB(id, s, others); need > 0 && f.MemoryBytes > 0 {
		if max := f.MemoryBytes >> 20 / 2; need > max {
			return ErrHugepages.New("max", max, "need", need)
		}
	}
	return nil
}

func deviceName(d system.PCIDeviceFact) string {
	if d.Name != "" {
		return d.Name + " (" + d.Address + ")"
	}
	return d.Address
}

// hugepagesMiB is the memory, in MiB, the machines on a server keep in huge
// pages, with s in place of the machine id.
func hugepagesMiB(id store.ID, s MachineSpec, others []*store.Object[MachineSpec, MachineStatus]) int64 {
	var total int64
	if s.Hugepages && s.Type == TypeVM {
		total += int64(s.MemoryMB)
	}
	for _, o := range others {
		if o.ID != id && !o.Deleted() && o.Spec.Hugepages && o.Spec.Type == TypeVM {
			total += int64(o.Spec.MemoryMB)
		}
	}
	return total
}
