package vms

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// maxDefinitionBytes bounds a libvirt definition read for an import.
const maxDefinitionBytes = 256 << 10

// Imported is what a libvirt definition, such as one of an Unraid
// server's VMs, says of a machine, as a machine of Racksail: its settings,
// the disk images to import, and what didn't carry over.
type Imported struct {
	Spec  MachineSpec    `json:"spec" doc:"The machine the definition describes, as Racksail makes it"`
	Disks []ImportedDisk `json:"disks" doc:"The disk images to import, in the order of the machine's disks"`
	// Notes say what didn't carry over, and what to do about it.
	Notes []ImportNote `json:"notes,omitempty" doc:"What didn't carry over, and what to do about it"`
}

// ImportedDisk is a disk image a definition names.
type ImportedDisk struct {
	// Path is where the definition says the image is, and Found where it
	// is on this server, through the paths given.
	Path   string `json:"path" doc:"Where the definition says the image is"`
	Found  string `json:"found,omitempty" doc:"Where it is on this server, through the paths given"`
	Format string `json:"format" doc:"The image's format, as the definition says"`
	// Bus is how the source's machine saw the disk.
	Bus       string `json:"bus,omitempty" doc:"How the source's machine saw the disk: virtio, sata, scsi or ide"`
	SizeBytes int64  `json:"sizeBytes,omitempty" doc:"The size of the disk the image holds, in bytes, once the server read it"`
	// Problem says why the image can't be imported as it is.
	Problem string `json:"problem,omitempty" doc:"Why the image can't be imported as it is"`
}

// ImportNote is something of a definition that didn't carry over.
type ImportNote struct {
	// Code says what it is about, for the panel to say in the person's
	// language: graphics, cdrom, bus, network-model, block-disk, cpu,
	// memory or pci-unknown.
	Code    string `json:"code" doc:"What the note is about"`
	Message string `json:"message" doc:"What didn't carry over and what to do, in English"`
}

type libvirtDomain struct {
	XMLName  xml.Name `xml:"domain"`
	Type     string   `xml:"type,attr"`
	Name     string   `xml:"name"`
	Desc     string   `xml:"description"`
	Metadata struct {
		Template struct {
			Name string `xml:"name,attr"`
			OS   string `xml:"os,attr"`
		} `xml:"vmtemplate"`
	} `xml:"metadata"`
	Memory struct {
		Unit  string `xml:"unit,attr"`
		Value string `xml:",chardata"`
	} `xml:"memory"`
	MemoryBacking *struct {
		Hugepages *struct{} `xml:"hugepages"`
	} `xml:"memoryBacking"`
	VCPU struct {
		CPUSet string `xml:"cpuset,attr"`
		Value  string `xml:",chardata"`
	} `xml:"vcpu"`
	CPUTune struct {
		Pins []struct {
			VCPU   string `xml:"vcpu,attr"`
			CPUSet string `xml:"cpuset,attr"`
		} `xml:"vcpupin"`
	} `xml:"cputune"`
	OS struct {
		Type struct {
			Arch    string `xml:"arch,attr"`
			Machine string `xml:"machine,attr"`
		} `xml:"type"`
		Loader *struct {
			Type   string `xml:"type,attr"`
			Secure string `xml:"secure,attr"`
			Value  string `xml:",chardata"`
		} `xml:"loader"`
		Firmware string `xml:"firmware,attr"`
	} `xml:"os"`
	Devices struct {
		Disks []struct {
			Type   string `xml:"type,attr"`
			Device string `xml:"device,attr"`
			Driver struct {
				Type string `xml:"type,attr"`
			} `xml:"driver"`
			Source struct {
				File string `xml:"file,attr"`
				Dev  string `xml:"dev,attr"`
			} `xml:"source"`
			Target struct {
				Dev string `xml:"dev,attr"`
				Bus string `xml:"bus,attr"`
			} `xml:"target"`
			Boot struct {
				Order string `xml:"order,attr"`
			} `xml:"boot"`
		} `xml:"disk"`
		Interfaces []struct {
			Type string `xml:"type,attr"`
			MAC  struct {
				Address string `xml:"address,attr"`
			} `xml:"mac"`
			Source struct {
				Bridge  string `xml:"bridge,attr"`
				Network string `xml:"network,attr"`
				Dev     string `xml:"dev,attr"`
			} `xml:"source"`
			Model struct {
				Type string `xml:"type,attr"`
			} `xml:"model"`
		} `xml:"interface"`
		HostDevs []struct {
			Type   string `xml:"type,attr"`
			Source struct {
				Address *struct {
					Domain   string `xml:"domain,attr"`
					Bus      string `xml:"bus,attr"`
					Slot     string `xml:"slot,attr"`
					Function string `xml:"function,attr"`
				} `xml:"address"`
				Vendor struct {
					ID string `xml:"id,attr"`
				} `xml:"vendor"`
				Product struct {
					ID string `xml:"id,attr"`
				} `xml:"product"`
			} `xml:"source"`
		} `xml:"hostdev"`
		TPM *struct {
			Model string `xml:"model,attr"`
		} `xml:"tpm"`
		Graphics []struct {
			Type string `xml:"type,attr"`
		} `xml:"graphics"`
	} `xml:"devices"`
}

var (
	nameChars = lazyregexp.New(`[^a-z0-9-]+`)
	dashes    = lazyregexp.New(`-+`)
)

// machineName turns a VM's name, such as "Windows 11", into a machine's,
// windows-11.
func machineName(s string) string {
	n := nameChars.ReplaceAllString(strings.ToLower(strings.TrimSpace(s)), "-")
	n = strings.Trim(dashes.ReplaceAllString(n, "-"), "-")
	if n == "" || n[0] < 'a' || n[0] > 'z' {
		n = "vm-" + n
	}
	if len(n) > 63 {
		n = strings.TrimRight(n[:63], "-")
	}
	return strings.TrimRight(n, "-")
}

// parseLibvirt reads a libvirt domain definition into a machine of
// Racksail, with the disk images to import. paths maps where the source
// kept its files to where they are on this server, longest prefix first,
// such as /mnt/user to the mount of an adopted Unraid array.
func parseLibvirt(data []byte, paths map[string]string) (Imported, error) {
	if len(data) > maxDefinitionBytes {
		return Imported{}, fmt.Errorf("the definition is larger than %d KiB", maxDefinitionBytes>>10)
	}
	var d libvirtDomain
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = true
	if err := dec.Decode(&d); err != nil {
		return Imported{}, fmt.Errorf("it isn't a libvirt domain's XML: %v", err)
	}
	if d.XMLName.Local != "domain" || strings.TrimSpace(d.Name) == "" {
		return Imported{}, errors.New("it isn't a libvirt domain's XML: it names no domain")
	}
	var out Imported
	note := func(code, format string, args ...any) {
		out.Notes = append(out.Notes, ImportNote{Code: code, Message: fmt.Sprintf(format, args...)})
	}
	s := MachineSpec{
		Name: machineName(d.Name), Type: TypeVM, State: StateStopped, OS: guessOS(d.Name, d.Metadata.Template.OS, d.Metadata.Template.Name),
		Description: strings.TrimSpace(d.Desc),
	}
	if s.Description == "" {
		s.Description = "Imported from " + strings.TrimSpace(d.Name)
	}
	if len(s.Description) > 500 {
		s.Description = s.Description[:500]
	}
	mem, err := libvirtMemoryMiB(d.Memory.Value, d.Memory.Unit)
	if err != nil {
		return Imported{}, err
	}
	s.MemoryMB = max(int(mem), 128)
	if d.MemoryBacking != nil && d.MemoryBacking.Hugepages != nil {
		s.Hugepages = true
		s.MemoryMB += s.MemoryMB % 2
	}
	cpus, err := strconv.Atoi(strings.TrimSpace(d.VCPU.Value))
	if err != nil || cpus < 1 || cpus > 256 {
		return Imported{}, fmt.Errorf("the definition gives %q CPUs", strings.TrimSpace(d.VCPU.Value))
	}
	s.CPUs = cpus
	if pins := d.CPUTune.Pins; len(pins) == cpus {
		set := make([]int, 0, cpus)
		for _, p := range pins {
			c, err := strconv.Atoi(strings.TrimSpace(p.CPUSet))
			if err != nil || slices.Contains(set, c) {
				set = nil
				break
			}
			set = append(set, c)
		}
		if len(set) == cpus {
			s.CPUSet = set
		} else {
			note("cpu", "Its CPUs are pinned to more than one of the server's each, which Racksail doesn't do; it runs on any of the server's CPUs.")
		}
	}
	switch l := d.OS.Loader; {
	case d.OS.Firmware == "efi", l != nil && (l.Type == "pflash" || strings.Contains(strings.ToLower(l.Value), "ovmf") || strings.Contains(strings.ToLower(l.Value), "efi")):
		s.Firmware.Type = "uefi"
		s.Firmware.SecureBoot = l != nil && l.Secure == "yes"
	default:
		s.Firmware.Type = "bios"
	}
	if d.Devices.TPM != nil {
		if s.Firmware.Type == "uefi" {
			s.Firmware.TPM = true
		} else {
			note("tpm", "It has a TPM but boots with BIOS, which a TPM needs UEFI for; it has none.")
		}
	}
	disk := 0
	for _, dk := range d.Devices.Disks {
		switch dk.Device {
		case "cdrom":
			if dk.Source.File != "" {
				note("cdrom", "Its CD drive held %s, which isn't carried over. Add the image to the ISO library and put it in the machine's CD drive if it needs it.", path.Base(dk.Source.File))
			}
			continue
		case "floppy":
			note("cdrom", "Its floppy drive isn't carried over.")
			continue
		}
		src := dk.Source.File
		if dk.Type == "block" || src == "" {
			note("block-disk", "Its disk %s is a whole disk of the source server, not an image, so it isn't imported. Copy it to an image first.", dk.Source.Dev)
			continue
		}
		format := dk.Driver.Type
		if format == "" || format == "raw" {
			format = "raw"
		}
		id := ImportedDisk{Path: src, Format: format, Bus: dk.Target.Bus}
		if !slices.Contains(system.DiskFormats, format) {
			id.Problem = fmt.Sprintf("its format, %s, isn't one Racksail converts", format)
		}
		if found, ok := mapPath(src, paths); ok {
			id.Found = found
			if !importPath(found) {
				id.Problem = "it isn't on a data disk or under " + importsDir
			}
		} else {
			id.Problem = "give where the source's " + path.Dir(src) + " is on this server"
		}
		name := "root"
		if disk > 0 {
			name = "data"
			if disk > 1 {
				name = "data" + strconv.Itoa(disk)
			}
		}
		bus := ""
		switch dk.Target.Bus {
		case "virtio":
			bus = "virtio-blk"
		case "sata", "ide":
			// Every operating system has an NVMe driver; few have virtio's.
			bus = "nvme"
			note("bus", "Its %s disk %s becomes an NVMe disk, which every operating system has a driver for.", strings.ToUpper(dk.Target.Bus), dk.Target.Dev)
		}
		s.Disks = append(s.Disks, Disk{Name: name, SizeGB: 1, Bus: bus})
		out.Disks = append(out.Disks, id)
		disk++
	}
	if len(s.Disks) == 0 {
		s.Disks = []Disk{{Name: "root", SizeGB: 20}}
		note("block-disk", "It has no disk image to import, so it gets an empty disk.")
	}
	for i, ifc := range d.Devices.Interfaces {
		n := NIC{Name: "eth" + strconv.Itoa(i), Mode: "nat"}
		switch {
		// libvirt's networks are on bridges it calls virbr0, virbr1 and on,
		// virbr0 the default network's, which Unraid names its VMs' cards
		// behind NAT by.
		case ifc.Type == "bridge" && ifc.Source.Bridge == "virbr0":
		case ifc.Type == "bridge" && strings.HasPrefix(ifc.Source.Bridge, "virbr"):
			n.Mode = "isolated"
		case ifc.Type == "bridge" || ifc.Type == "direct" || ifc.Type == "macvtap":
			n.Mode = "lan"
		case ifc.Type == "network" && ifc.Source.Network != "default":
			n.Mode = "isolated"
		}
		if mac := strings.ToLower(ifc.MAC.Address); macPattern.MatchString(mac) && unicastMAC(mac) {
			n.MAC = mac
		}
		if m := ifc.Model.Type; m != "" && m != "virtio" && m != "virtio-net" {
			note("network-model", "Its network card %s was an emulated %s, and is a virtio one now, which Windows needs the virtio drivers for.", n.Name, m)
		}
		s.Networks = append(s.Networks, n)
	}
	for _, h := range d.Devices.HostDevs {
		switch h.Type {
		case "pci":
			a := h.Source.Address
			if a == nil {
				continue
			}
			addr, ok := pciAddress(a.Domain, a.Bus, a.Slot, a.Function)
			if !ok {
				note("pci-unknown", "A PCI device of the source has an address Racksail can't read, so it isn't passed through.")
				continue
			}
			s.PCI = append(s.PCI, PCIDevice{Address: addr})
		case "usb":
			v, p := hexID4(h.Source.Vendor.ID), hexID4(h.Source.Product.ID)
			if v != "" && p != "" {
				s.USB = append(s.USB, USBDevice{VendorID: v, ProductID: p})
			}
		}
	}
	if len(d.Devices.Graphics) > 0 {
		note("graphics", "Its %s display is replaced by Racksail's console, in the browser.", strings.ToUpper(d.Devices.Graphics[0].Type))
	}
	if mem > 0 && int64(s.MemoryMB) != mem {
		note("memory", "Its memory is rounded to %d MiB.", s.MemoryMB)
	}
	s.Source = Source{Type: "import", Definition: string(data)}
	for _, id := range out.Disks {
		s.Source.Disks = append(s.Source.Disks, ImportDisk{Path: id.Found, Format: id.Format})
	}
	out.Spec = s
	return out, nil
}

var macPattern = lazyregexp.New(`^[0-9a-f]{2}(:[0-9a-f]{2}){5}$`)

// guessOS tells Windows apart from the rest, from what the definition
// says: Unraid's template, or its name.
func guessOS(names ...string) string {
	for _, n := range names {
		l := strings.ToLower(n)
		if strings.Contains(l, "windows") || strings.HasPrefix(l, "win") {
			return "windows"
		}
	}
	for _, n := range names {
		l := strings.ToLower(n)
		for _, distro := range []string{"linux", "debian", "ubuntu", "fedora", "centos", "rocky", "alma", "arch", "alpine", "suse", "mint", "home assistant", "haos"} {
			if strings.Contains(l, distro) {
				return "linux"
			}
		}
	}
	return "other"
}

// libvirtMemoryMiB reads libvirt's memory in MiB, from its unit: KiB when
// it gives none.
func libvirtMemoryMiB(v, unit string) (int64, error) {
	n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("the definition gives %q of memory", strings.TrimSpace(v))
	}
	factor := map[string]float64{
		"": 1.0 / 1024, "k": 1.0 / 1024, "KiB": 1.0 / 1024, "KB": 1000.0 / 1048576, "b": 1.0 / 1048576, "bytes": 1.0 / 1048576,
		"M": 1, "MiB": 1, "MB": 1e6 / 1048576, "G": 1024, "GiB": 1024, "GB": 1e9 / 1048576, "T": 1 << 20, "TiB": 1 << 20,
	}[unit]
	if factor == 0 {
		return 0, fmt.Errorf("the definition gives memory in %q, which Racksail doesn't read", unit)
	}
	mib := int64(float64(n) * factor)
	if mib > 4194304 {
		return 0, errors.New("the definition gives more memory than a machine may have")
	}
	return mib, nil
}

// pciAddress writes libvirt's address parts, such as 0x0000, 0x01, 0x00
// and 0x0, as a PCI address such as 0000:01:00.0.
func pciAddress(domain, bus, slot, function string) (string, bool) {
	parse := func(s string, max int64) (int64, bool) {
		n, err := strconv.ParseInt(strings.TrimPrefix(strings.ToLower(s), "0x"), 16, 32)
		return n, err == nil && n >= 0 && n <= max
	}
	dm, ok1 := parse(domain, 0xffff)
	b, ok2 := parse(bus, 0xff)
	sl, ok3 := parse(slot, 0x1f)
	f, ok4 := parse(function, 7)
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return "", false
	}
	return fmt.Sprintf("%04x:%02x:%02x.%x", dm, b, sl, f), true
}

// hexID4 writes a USB ID such as 0x10c4 as 10c4.
func hexID4(s string) string {
	n, err := strconv.ParseUint(strings.TrimPrefix(strings.ToLower(s), "0x"), 16, 16)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%04x", n)
}

// mapPath finds where a path of the source server is on this one, by the
// longest prefix of paths that holds it. A path no prefix holds is found
// where it is when it is on a data disk or under the imports directory.
func mapPath(p string, paths map[string]string) (string, bool) {
	p = path.Clean(p)
	best, target := "", ""
	for from, to := range paths {
		from = path.Clean(from)
		if (p == from || strings.HasPrefix(p, from+"/")) && len(from) > len(best) {
			best, target = from, to
		}
	}
	if best == "" {
		return p, importPath(p)
	}
	to := path.Clean(target)
	if !path.IsAbs(to) {
		return "", false
	}
	return path.Join(to, strings.TrimPrefix(p, best)), true
}
