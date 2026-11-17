package unraid

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// maxXML bounds a Docker template or a libvirt definition.
const maxXML = 1 << 20

// Template is a container dockerMan added, as its template in
// config/plugins/dockerMan/templates-user keeps it.
type Template struct {
	File        string
	Name        string
	Repository  string
	Network     string
	Privileged  bool
	WebUI       string
	ExtraParams string
	Configs     []TemplateConfig
}

// TemplateConfig is one of a template's settings: a port, a path, a
// variable, a device or a label.
type TemplateConfig struct {
	Name   string `xml:"Name,attr"`
	Target string `xml:"Target,attr"`
	// Default is what the template offers; Value is what the person set,
	// the element's text.
	Default string `xml:"Default,attr"`
	Mode    string `xml:"Mode,attr"`
	Type    string `xml:"Type,attr"`
	Mask    string `xml:"Mask,attr"`
	Value   string `xml:",chardata"`
}

// value is what the setting is set to: what the person set, or the
// template's default.
func (c TemplateConfig) value() string {
	if v := strings.TrimSpace(c.Value); v != "" {
		return v
	}
	return strings.TrimSpace(c.Default)
}

type templateXML struct {
	Name        string           `xml:"Name"`
	Repository  string           `xml:"Repository"`
	Network     string           `xml:"Network"`
	Privileged  string           `xml:"Privileged"`
	WebUI       string           `xml:"WebUI"`
	ExtraParams string           `xml:"ExtraParams"`
	Configs     []TemplateConfig `xml:"Config"`
	Networking  struct {
		Mode string `xml:"Mode"`
	} `xml:"Networking"`
}

// parseTemplate reads a Docker template. Older templates name their
// network in Networking; their other settings come over as they are.
func parseTemplate(data []byte) (Template, error) {
	if len(data) > maxXML {
		return Template{}, errors.New("it is larger than 1 MiB")
	}
	var t templateXML
	if err := newDecoder(data).Decode(&t); err != nil {
		return Template{}, fmt.Errorf("it isn't a Docker template: %w", err)
	}
	if strings.TrimSpace(t.Repository) == "" {
		return Template{}, errors.New("it names no image")
	}
	network := strings.TrimSpace(t.Network)
	if network == "" {
		network = strings.TrimSpace(t.Networking.Mode)
	}
	priv, _ := strconv.ParseBool(strings.TrimSpace(t.Privileged))
	return Template{
		Name: strings.TrimSpace(t.Name), Repository: strings.TrimSpace(t.Repository), Network: network, Privileged: priv,
		WebUI: strings.TrimSpace(t.WebUI), ExtraParams: strings.TrimSpace(t.ExtraParams), Configs: t.Configs,
	}, nil
}

// Domain is a VM as its libvirt definition describes it.
type Domain struct {
	Name     string
	MemoryMB int
	CPUs     int
	UEFI     bool
	// SecureBoot says its firmware is the one with Secure Boot keys.
	SecureBoot bool
	TPM        bool
	OS         string
	Disks      []DomainDisk
	// Networks are the bridges or libvirt networks its cards are on.
	Networks []string
	// Passthrough are the host's devices it is given.
	Passthrough []string
	// CDROMs are ISO images it mounts.
	CDROMs []string
	// Definition is the libvirt XML as it is.
	Definition string
}

// DomainDisk is a disk of a VM: an image file, or a whole disk of the
// server.
type DomainDisk struct {
	File   string
	Device string
	Format string
	Bus    string
}

type domainXML struct {
	Type     string `xml:"type,attr"`
	Name     string `xml:"name"`
	Metadata struct {
		Template struct {
			OS string `xml:"os,attr"`
		} `xml:"vmtemplate"`
	} `xml:"metadata"`
	Memory struct {
		Unit  string `xml:"unit,attr"`
		Value string `xml:",chardata"`
	} `xml:"memory"`
	VCPU string `xml:"vcpu"`
	OS   struct {
		Firmware string `xml:"firmware,attr"`
		Loader   struct {
			Secure string `xml:"secure,attr"`
			Value  string `xml:",chardata"`
		} `xml:"loader"`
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
				Bus string `xml:"bus,attr"`
			} `xml:"target"`
		} `xml:"disk"`
		Interfaces []struct {
			Type   string `xml:"type,attr"`
			Source struct {
				Bridge  string `xml:"bridge,attr"`
				Network string `xml:"network,attr"`
			} `xml:"source"`
		} `xml:"interface"`
		Hostdevs []struct {
			Type   string `xml:"type,attr"`
			Source struct {
				Address struct {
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
		TPM []struct{} `xml:"tpm"`
	} `xml:"devices"`
}

// parseDomain reads a libvirt definition for what the plan says of the VM:
// its name and size, its disks and what it is given of the server. The VMs
// module reads the definition itself when it imports the VM.
func parseDomain(data []byte) (Domain, error) {
	if len(data) > maxXML {
		return Domain{}, errors.New("it is larger than 1 MiB")
	}
	var x domainXML
	if err := newDecoder(data).Decode(&x); err != nil {
		return Domain{}, fmt.Errorf("it isn't a libvirt definition: %w", err)
	}
	name := strings.TrimSpace(x.Name)
	if name == "" {
		return Domain{}, errors.New("it names no VM")
	}
	d := Domain{Name: name, OS: strings.TrimSpace(x.Metadata.Template.OS), Definition: string(data)}
	d.MemoryMB = memoryMB(x.Memory.Value, x.Memory.Unit)
	d.CPUs, _ = strconv.Atoi(strings.TrimSpace(x.VCPU))
	loader := strings.ToLower(x.OS.Loader.Value)
	d.UEFI = strings.EqualFold(x.OS.Firmware, "efi") || strings.Contains(loader, "ovmf") || strings.Contains(loader, "efi")
	d.SecureBoot = x.OS.Loader.Secure == "yes" || strings.Contains(loader, "secure") || strings.Contains(loader, "_ms")
	d.TPM = len(x.Devices.TPM) > 0
	for _, disk := range x.Devices.Disks {
		dd := DomainDisk{Device: disk.Device, Format: disk.Driver.Type, Bus: disk.Target.Bus}
		switch {
		case disk.Type == "file" || disk.Source.File != "":
			dd.File = strings.TrimSpace(disk.Source.File)
		case disk.Source.Dev != "":
			dd.File = strings.TrimSpace(disk.Source.Dev)
		}
		if dd.File == "" {
			continue
		}
		if disk.Device == "cdrom" {
			d.CDROMs = append(d.CDROMs, dd.File)
			continue
		}
		if disk.Device != "" && disk.Device != "disk" {
			continue
		}
		d.Disks = append(d.Disks, dd)
	}
	for _, nic := range x.Devices.Interfaces {
		switch {
		case nic.Source.Bridge != "":
			d.Networks = append(d.Networks, nic.Source.Bridge)
		case nic.Source.Network != "":
			d.Networks = append(d.Networks, "network:"+nic.Source.Network)
		default:
			d.Networks = append(d.Networks, nic.Type)
		}
	}
	for _, h := range x.Devices.Hostdevs {
		a := h.Source.Address
		switch {
		case h.Type == "pci" && a.Bus != "":
			d.Passthrough = append(d.Passthrough, fmt.Sprintf("PCI %s:%s:%s.%s", hexPart(a.Domain, 4), hexPart(a.Bus, 2), hexPart(a.Slot, 2), hexPart(a.Function, 1)))
		case h.Type == "usb" && h.Source.Vendor.ID != "":
			d.Passthrough = append(d.Passthrough, fmt.Sprintf("USB %s:%s", hexPart(h.Source.Vendor.ID, 4), hexPart(h.Source.Product.ID, 4)))
		case h.Type != "":
			d.Passthrough = append(d.Passthrough, strings.ToUpper(h.Type))
		}
	}
	return d, nil
}

// hexPart writes a libvirt address part, such as 0x01, as width hex
// digits.
func hexPart(s string, width int) string {
	n, err := strconv.ParseUint(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(s)), "0x"), 16, 32)
	if err != nil {
		return strings.Repeat("0", width)
	}
	return fmt.Sprintf("%0*x", width, n)
}

// memoryMB reads libvirt's memory, in KiB unless its unit says otherwise.
func memoryMB(value, unit string) int {
	n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	var bytes int64
	switch strings.ToLower(strings.TrimSpace(unit)) {
	case "b", "bytes":
		bytes = n
	case "", "k", "kib":
		bytes = n << 10
	case "kb":
		bytes = n * 1000
	case "m", "mib":
		bytes = n << 20
	case "mb":
		bytes = n * 1000 * 1000
	case "g", "gib":
		bytes = n << 30
	case "gb":
		bytes = n * 1000 * 1000 * 1000
	default:
		return 0
	}
	if bytes > 1<<50 {
		return 0
	}
	return int(bytes >> 20)
}
