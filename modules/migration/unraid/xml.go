package unraid

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// maxXML bounds a Docker template or a libvirt definition.
const maxXML = 1 << 20

// Template is a container dockerMan added, as its template in
// config/plugins/dockerMan/templates-user keeps it.
type Template struct {
	File       string
	Name       string
	Repository string
	Network    string
	// MyIP is the address it has on a network with addresses on the LAN.
	MyIP        string
	Privileged  bool
	WebUI       string
	ExtraParams string
	Configs     []TemplateConfig
	// ExtraNetworks are the networks dockerMan joins it to besides
	// Network.
	ExtraNetworks []string
	// Tailscale says dockerMan joined it to a tailnet with Unraid's own
	// hook, as TailscaleHostname names it there when it is set.
	Tailscale         bool
	TailscaleHostname string
	// Raw is the template as the file keeps it, which travels with the
	// app, its secrets left out.
	Raw []byte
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
	MyIP        string           `xml:"MyIP"`
	Privileged  string           `xml:"Privileged"`
	WebUI       string           `xml:"WebUI"`
	ExtraParams string           `xml:"ExtraParams"`
	Configs     []TemplateConfig `xml:"Config"`
	// ExtraNetworks are names split at commas and spaces, as dockerMan
	// reads them.
	ExtraNetworks     string `xml:"ExtraNetworks"`
	TailscaleEnabled  string `xml:"TailscaleEnabled"`
	TailscaleHostname string `xml:"TailscaleHostname"`
	Networking        struct {
		Mode    string `xml:"Mode"`
		Publish struct {
			Ports []struct {
				HostPort      string `xml:"HostPort"`
				ContainerPort string `xml:"ContainerPort"`
				Protocol      string `xml:"Protocol"`
			} `xml:"Port"`
		} `xml:"Publish"`
	} `xml:"Networking"`
	Data struct {
		Volumes []struct {
			HostDir      string `xml:"HostDir"`
			ContainerDir string `xml:"ContainerDir"`
			Mode         string `xml:"Mode"`
		} `xml:"Volume"`
	} `xml:"Data"`
	Environment struct {
		Variables []struct {
			Name  string `xml:"Name"`
			Value string `xml:"Value"`
		} `xml:"Variable"`
	} `xml:"Environment"`
}

// legacyConfigs are the ports, paths and variables older templates keep in
// Networking, Data and Environment, as the Config elements newer ones have
// would say them, but for those the template's Config elements say
// already, as some templates keep both.
func (t templateXML) legacyConfigs() []TemplateConfig {
	proto := func(mode string) string {
		if strings.EqualFold(strings.TrimSpace(mode), "udp") {
			return "udp"
		}
		return "tcp"
	}
	// What a setting is about: its type and target, and a port's protocol.
	// Each is looked up in a set, as a template may hold thousands.
	about := func(c TemplateConfig) string {
		typ, target := strings.ToLower(c.Type), strings.TrimSpace(c.Target)
		switch typ {
		case "port":
			target += "/" + proto(c.Mode)
		case "path":
			target = path.Clean(target)
		}
		return typ + "\x00" + target
	}
	said := make(map[string]bool, len(t.Configs))
	for _, c := range t.Configs {
		said[about(c)] = true
	}
	var out []TemplateConfig
	add := func(c TemplateConfig) {
		if c.Target == "" || said[about(c)] {
			return
		}
		said[about(c)] = true
		out = append(out, c)
	}
	for _, p := range t.Networking.Publish.Ports {
		add(TemplateConfig{Type: "Port", Target: strings.TrimSpace(p.ContainerPort), Mode: proto(p.Protocol), Value: strings.TrimSpace(p.HostPort)})
	}
	for _, v := range t.Data.Volumes {
		add(TemplateConfig{Type: "Path", Target: strings.TrimSpace(v.ContainerDir), Mode: strings.TrimSpace(v.Mode), Value: strings.TrimSpace(v.HostDir)})
	}
	for _, v := range t.Environment.Variables {
		add(TemplateConfig{Type: "Variable", Target: strings.TrimSpace(v.Name), Value: v.Value})
	}
	return out
}

// parseTemplate reads a Docker template. Older templates name their
// network in Networking, and keep their ports, paths and variables in
// Networking, Data and Environment, which are read as Config elements.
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
	var extra []string
	for _, n := range strings.FieldsFunc(t.ExtraNetworks, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		if !strings.EqualFold(n, network) && !slices.ContainsFunc(extra, func(e string) bool { return strings.EqualFold(e, n) }) {
			extra = append(extra, n)
		}
	}
	return Template{
		Name: strings.TrimSpace(t.Name), Repository: strings.TrimSpace(t.Repository), Network: network, MyIP: strings.TrimSpace(t.MyIP),
		Privileged: priv, WebUI: strings.TrimSpace(t.WebUI), ExtraParams: strings.TrimSpace(t.ExtraParams), Configs: slices.Concat(t.Configs, t.legacyConfigs()),
		ExtraNetworks: extra, Tailscale: strings.EqualFold(strings.TrimSpace(t.TailscaleEnabled), "true"), TailscaleHostname: strings.TrimSpace(t.TailscaleHostname),
	}, nil
}

// rewriteXML copies an XML document, rewriting the start tags edit picks
// and leaving the rest byte for byte as it is, so nothing else of the
// document changes. edit gets each start tag as it is written, prefixes
// as they are, and returns the attributes to write in its place, whether
// to write it again with them, and whether to leave out the text inside
// the element.
func rewriteXML(data []byte, edit func(xml.StartElement) (attrs []xml.Attr, rewrite, blank bool)) ([]byte, error) {
	dec := newDecoder(data)
	var out bytes.Buffer
	copied, depth, blankAt := 0, 0, 0
	for {
		start := int(dec.InputOffset())
		tok, err := dec.RawToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		end := int(dec.InputOffset())
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			attrs, rewrite, blank := edit(t)
			empty := bytes.HasSuffix(data[start:end], []byte("/>"))
			if rewrite {
				out.Write(data[copied:start])
				writeStartTag(&out, t.Name, attrs, empty)
				copied = end
			}
			if blank && blankAt == 0 && !empty {
				blankAt = depth
			}
		case xml.EndElement:
			if blankAt == depth {
				blankAt = 0
			}
			depth--
		case xml.CharData:
			if blankAt > 0 {
				out.Write(data[copied:start])
				copied = end
			}
		}
	}
	out.Write(data[copied:])
	return out.Bytes(), nil
}

// writeStartTag writes a start tag, empty when the element has no content.
func writeStartTag(out *bytes.Buffer, name xml.Name, attrs []xml.Attr, empty bool) {
	qualified := func(n xml.Name) string {
		if n.Space != "" {
			return n.Space + ":" + n.Local
		}
		return n.Local
	}
	out.WriteString("<" + qualified(name))
	for _, a := range attrs {
		out.WriteString(" " + qualified(a.Name) + `="`)
		_ = xml.EscapeText(out, []byte(a.Value))
		out.WriteString(`"`)
	}
	if empty {
		out.WriteString("/>")
		return
	}
	out.WriteString(">")
}

func attrOf(t xml.StartElement, name string) string {
	for _, a := range t.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

// carriedText is a document as an archive item carries it: valid UTF-8 and
// no control characters but line breaks and tabs, which XML doesn't allow
// anyway.
func carriedText(data []byte) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(string(data), "?"))
}

// carriedTemplate is a template as its app item carries it, the values of
// its masked variables left out, which travel as the app's secrets; ok is
// false when it can't be read to leave them out.
func carriedTemplate(raw []byte) (string, bool) {
	out, err := rewriteXML(raw, func(t xml.StartElement) ([]xml.Attr, bool, bool) {
		if t.Name.Local != "Config" || !yes(attrOf(t, "Mask")) {
			return nil, false, false
		}
		attrs := slices.Clone(t.Attr)
		changed := false
		for i := range attrs {
			if attrs[i].Name.Local == "Default" && attrs[i].Value != "" {
				attrs[i].Value, changed = "", true
			}
		}
		return attrs, changed, true
	})
	if err != nil || len(out) > maxXML {
		return "", false
	}
	return carriedText(out), true
}

// carriedDefinition is a VM's libvirt definition as its item carries it,
// without the password of its graphical console; passworded says it had
// one.
func carriedDefinition(raw []byte) (def string, passworded bool, ok bool) {
	out, err := rewriteXML(raw, func(t xml.StartElement) ([]xml.Attr, bool, bool) {
		if t.Name.Local != "graphics" || !slices.ContainsFunc(t.Attr, func(a xml.Attr) bool { return a.Name.Local == "passwd" }) {
			return nil, false, false
		}
		passworded = true
		return slices.DeleteFunc(slices.Clone(t.Attr), func(a xml.Attr) bool { return a.Name.Local == "passwd" }), true, false
	})
	if err != nil || len(out) > maxXML {
		return "", false, false
	}
	return carriedText(out), passworded, true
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

// maxMemory is the most memory a VM's definition is read to have, in
// bytes: a PiB, past which it is wrong rather than large.
const maxMemory = 1 << 50

// memoryMB reads libvirt's memory, in KiB unless its unit says otherwise.
func memoryMB(value, unit string) int {
	n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	var scale int64
	switch strings.ToLower(strings.TrimSpace(unit)) {
	case "b", "bytes":
		scale = 1
	case "", "k", "kib":
		scale = 1 << 10
	case "kb":
		scale = 1000
	case "m", "mib":
		scale = 1 << 20
	case "mb":
		scale = 1000 * 1000
	case "g", "gib":
		scale = 1 << 30
	case "gb":
		scale = 1000 * 1000 * 1000
	case "t", "tib":
		scale = 1 << 40
	case "tb":
		scale = 1000 * 1000 * 1000 * 1000
	default:
		return 0
	}
	// Bounded before it is scaled, which a larger value would overflow
	// into a negative size, or a small one that looks right.
	if n > maxMemory/scale {
		return 0
	}
	return int(n * scale >> 20)
}
