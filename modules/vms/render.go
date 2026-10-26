package vms

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Where the module keeps what isn't inside Incus.
const (
	isosDir    = system.VirtDir + "/isos"
	importsDir = system.VirtDir + "/imports"
)

// isoPath is where an ISO image of the library is kept, and preparedPath
// where its Windows media with the drivers in it is.
func isoPath(id store.ID) string      { return path.Join(isosDir, string(id)+".iso") }
func preparedPath(id store.ID) string { return path.Join(isosDir, string(id)+"-virtio.iso") }

// importPath reports whether a disk image may be imported from p: on a
// data disk, or under the imports directory.
func importPath(p string) bool {
	if !path.IsAbs(p) || path.Clean(p) != p || strings.ContainsRune(p, 0) {
		return false
	}
	return strings.HasPrefix(p, importsDir+"/") || strings.HasPrefix(p, system.DataDisksDir+"/") || strings.HasPrefix(p, system.VirtDir+"/archives/")
}

// importAllowed reports whether a machine of scope may be made from a file
// at p: an admin's from a data disk or the imports directory, an
// account's from its own directory under it.
func importAllowed(p string, scope store.Scope) bool {
	if scope.Level == store.ScopeServer {
		return importPath(p) && !strings.HasPrefix(p, system.VirtDir+"/archives/")
	}
	dir := importsDirOf(scope)
	return path.IsAbs(p) && path.Clean(p) == p && strings.HasPrefix(p, dir+"/")
}

// importsDirOf is where files a machine of scope is made from go: the
// imports directory, or an account's own directory under it.
func importsDirOf(scope store.Scope) string {
	if scope.Level == store.ScopeServer {
		return importsDir
	}
	return path.Join(importsDir, string(scope.ID))
}

// importsOr says the other place an admin's machine is made from.
func importsOr(scope store.Scope) string {
	if scope.Level == store.ScopeServer {
		return " or on a data disk"
	}
	return ""
}

// instanceName is a machine's name in Incus: its own for the server's
// machines, and for an account's, whose names are the account's alone,
// with its account's mark, so that two accounts' machines of one name
// don't meet in Incus. No machine name holds two dashes in a row, so no
// name of the server's is an account's.
func instanceName(scope store.Scope, name string) string {
	if scope.Level == store.ScopeServer {
		return name
	}
	sum := sha256.Sum256([]byte(scope.ID))
	return name + "--" + hex.EncodeToString(sum[:6])
}

// maxAccountName is how long an account's machine's name may be, so that
// its name in Incus, with the account's mark, is a name Incus takes.
const maxAccountName = 63 - len("--") - 12

// poolFor is the Incus storage pool a machine's disks are in: its own, on
// a volume of the storage module, or the default one on the system disk.
func poolFor(spec MachineSpec, name string) string {
	if spec.StoragePool != "" {
		return "rs-" + name
	}
	return system.DefaultVirtPool
}

// renderInput is what rendering a machine needs besides its spec: its ID,
// its name in Incus, the machine's own when empty, the Incus pool of its
// disks, the bridges its network cards are on, the files of its media in
// order, and the instance a clone copies.
type renderInput struct {
	ID      store.ID
	Name    string
	Spec    MachineSpec
	Pool    string
	Bridges map[string]string
	Media   []string
	Clone   string
	// Account says the machine is an account's, whose cards are kept from
	// other machines and from claiming what isn't theirs.
	Account bool
}

// imageServer is the image server machines are made from.
var imageServer = system.ImageServers[0]

// renderInstance turns a machine into the Incus instance that runs it.
func renderInstance(in renderInput) (system.InstanceSpec, error) {
	s := in.Spec
	vm := s.Type == TypeVM
	name := in.Name
	if name == "" {
		name = s.Name
	}
	out := system.InstanceSpec{
		Name: name, Type: system.InstanceContainer, Description: s.Description, Owner: string(in.ID), Pool: in.Pool,
		Config: map[string]string{}, Devices: map[string]system.Device{},
	}
	if vm {
		out.Type = system.InstanceVM
	}
	cfg := out.Config
	if len(s.CPUSet) > 0 {
		cfg["limits.cpu"] = system.FormatCPUSet(s.CPUSet)
	} else {
		cfg["limits.cpu"] = strconv.Itoa(s.CPUs)
	}
	cfg["limits.memory"] = strconv.Itoa(s.MemoryMB) + "MiB"
	cfg["boot.autostart"] = strconv.FormatBool(s.Autostart.Enabled)
	if o := s.Autostart.Order; o > 0 {
		cfg["boot.autostart.priority"] = strconv.Itoa(101 - o)
		cfg["boot.stop.priority"] = strconv.Itoa(o)
	}
	if d := s.Autostart.DelaySeconds; d > 0 {
		cfg["boot.autostart.delay"] = strconv.Itoa(d)
	}
	if sch := s.Snapshots.Schedule; sch != "" {
		schedule, err := snapshotSchedule(sch)
		if err != nil {
			return system.InstanceSpec{}, err
		}
		cfg["snapshots.schedule"] = schedule
		cfg["snapshots.pattern"] = scheduledPrefix + "%d"
		if s.Snapshots.KeepDays > 0 {
			cfg["snapshots.expiry"] = strconv.Itoa(s.Snapshots.KeepDays) + "d"
		}
		cfg["snapshots.schedule.stopped"] = strconv.FormatBool(s.Snapshots.WhenStopped)
	}
	if vm {
		if s.Hugepages {
			cfg["limits.memory.hugepages"] = "true"
		}
		if s.Firmware.Type == "bios" {
			cfg["security.csm"] = "true"
			cfg["security.secureboot"] = "false"
		} else {
			cfg["security.secureboot"] = strconv.FormatBool(s.Firmware.SecureBoot)
		}
		if s.LiveMigration {
			cfg["migration.stateful"] = "true"
		}
		if s.Source.Type == "image" {
			cfg["agent.nic_config"] = "true"
		}
	} else if s.Nesting {
		cfg["security.nesting"] = "true"
	}
	if c := s.CloudInit; c != nil && s.Source.Type == "image" {
		data, err := renderUserData(s.Name, *c)
		if err != nil {
			return system.InstanceSpec{}, err
		}
		cfg["cloud-init.user-data"] = data
	}
	if netcfg, err := renderNetworkConfig(in.ID, s); err != nil {
		return system.InstanceSpec{}, err
	} else if netcfg != "" && s.Source.Type == "image" {
		cfg["cloud-init.network-config"] = netcfg
	}
	if vm && s.Source.Type == "image" && (s.CloudInit != nil || cfg["cloud-init.network-config"] != "") {
		out.Devices["cloudinit"] = system.Device{"type": "disk", "source": "cloud-init:config"}
	}

	for i, d := range s.Disks {
		size := strconv.Itoa(d.SizeGB) + "GiB"
		if i == 0 {
			root := system.Device{"type": "disk", "path": "/", "pool": in.Pool, "size": size}
			if vm && d.Bus != "" {
				root["io.bus"] = d.Bus
			}
			out.Devices["root"] = root
			continue
		}
		vol := name + "-" + d.Name
		out.Volumes = append(out.Volumes, system.VolumeSpec{Name: vol, Size: size, Block: vm})
		dev := system.Device{"type": "disk", "pool": in.Pool, "source": vol}
		if vm {
			if d.Bus != "" {
				dev["io.bus"] = d.Bus
			}
		} else {
			dev["path"] = d.Path
		}
		out.Devices["disk-"+d.Name] = dev
	}
	for _, n := range s.Networks {
		bridge := in.Bridges[n.Name]
		if bridge == "" {
			return system.InstanceSpec{}, fmt.Errorf("the network card %s has no bridge", n.Name)
		}
		// The card has its name in the guest: a container's Incus names,
		// and a virtual machine's the Incus agent, as agent.nic_config asks.
		dev := system.Device{"type": "nic", "nictype": "bridged", "parent": bridge, "hwaddr": macFor(in.ID, n), "name": n.Name}
		if n.VLAN > 0 {
			dev["vlan"] = strconv.Itoa(n.VLAN)
		}
		if in.Account {
			// An account's card is on a network of the account's own, and
			// still sends only from its own MAC and fixed address, sends no
			// IPv6 at all, router advertisements included, and reaches no
			// other card of the account's but through the server, so a
			// guest can't answer for another machine's address and take
			// its traffic, forwards included. A card the plan hasn't given
			// its address yet sends nothing.
			dev["security.mac_filtering"] = "true"
			dev["security.port_isolation"] = "true"
			dev["ipv4.address"] = "none"
			if pfx, err := netip.ParsePrefix(n.Address); err == nil && pfx.Addr().Is4() {
				dev["ipv4.address"] = pfx.Addr().String()
			}
			dev["security.ipv4_filtering"] = "true"
			dev["ipv6.address"] = "none"
			dev["security.ipv6_filtering"] = "true"
		}
		out.Devices["nic-"+n.Name] = dev
	}
	if vm && s.Firmware.TPM {
		out.Devices["tpm"] = system.Device{"type": "tpm", "path": "/dev/tpm0"}
	}
	for i, file := range in.Media {
		dev := system.Device{"type": "disk", "source": file}
		if i < len(s.Media) && s.Media[i].Boot {
			dev["boot.priority"] = "10"
		}
		out.Devices[fmt.Sprintf("cd%d", i)] = dev
	}
	for i, p := range s.PCI {
		switch {
		case p.GPU:
			out.Devices[fmt.Sprintf("gpu%d", i)] = system.Device{"type": "gpu", "gputype": "physical", "pci": p.Address}
		default:
			out.Devices[fmt.Sprintf("pci%d", i)] = system.Device{"type": "pci", "address": p.Address}
		}
	}
	for i, u := range s.USB {
		dev := system.Device{"type": "usb", "vendorid": u.VendorID, "productid": u.ProductID, "required": "false"}
		if u.Serial != "" {
			dev["serial"] = u.Serial
		}
		out.Devices[fmt.Sprintf("usb%d", i)] = dev
	}
	switch s.Source.Type {
	case "image":
		out.Source = system.InstanceSource{Type: "image", Server: imageServer, Image: s.Source.Image}
	case "clone":
		out.Source = system.InstanceSource{Type: "copy", Instance: in.Clone, Snapshot: s.Source.Snapshot}
	case "backup":
		// Importing the backup makes the instance, which is then updated
		// to this spec.
		out.Source = system.InstanceSource{Type: "backup"}
	default:
		out.Source = system.InstanceSource{Type: "empty"}
		if !vm {
			return system.InstanceSpec{}, errors.New("a system container is made from an image or a backup")
		}
	}
	if err := out.Validate(); err != nil {
		return system.InstanceSpec{}, err
	}
	return out, nil
}

// macFor is a network card's MAC address: the one asked for, or one that
// stays the same for the machine and card, in Incus's own range, so the
// guest keeps its leases when the machine is moved or restored.
func macFor(id store.ID, n NIC) string {
	if n.MAC != "" {
		return n.MAC
	}
	h := fnv.New32a()
	h.Write([]byte(string(id) + "/" + n.Name))
	v := h.Sum32()
	return fmt.Sprintf("10:66:6a:%02x:%02x:%02x", byte(v>>16), byte(v>>8), byte(v))
}

// snapshotSchedule turns a schedule as people write it into Incus's.
func snapshotSchedule(s string) (string, error) {
	switch s {
	case "hourly", "daily", "weekly", "monthly", "yearly":
		return "@" + s, nil
	}
	fields := strings.Fields(s)
	if len(fields) != 5 {
		return "", errors.New("use hourly, daily, weekly, monthly, or five cron fields such as 0 3 * * *")
	}
	spec := system.InstanceSpec{Name: "check", Type: system.InstanceContainer, Owner: "check", Pool: "check",
		Config:  map[string]string{"snapshots.schedule": strings.Join(fields, " ")},
		Devices: map[string]system.Device{"root": {"type": "disk", "path": "/", "pool": "check"}},
		Source:  system.InstanceSource{Type: "image", Server: imageServer, Image: "check"}}
	if err := spec.Validate(); err != nil {
		return "", errors.New("use five cron fields of numbers, ranges, lists and steps, such as 0 3 * * *")
	}
	return strings.Join(fields, " "), nil
}

// renderUserData writes a machine's cloud-config: its host name, the user
// with sudo and SSH keys, its packages and time zone, with whatever more
// was given merged in: its lists after Racksail's, its mappings key by key,
// and its other values in place of Racksail's.
func renderUserData(name string, c CloudInit) (string, error) {
	tz := c.Timezone
	if tz == "" {
		tz = "UTC"
	}
	cfg := map[string]any{"hostname": name, "timezone": tz, "ssh_pwauth": false}
	keys := make([]any, 0, len(c.SSHKeys))
	for _, k := range c.SSHKeys {
		keys = append(keys, strings.TrimSpace(k))
	}
	if c.User != "" {
		user := map[string]any{
			"name": c.User, "groups": "sudo", "shell": "/bin/bash", "sudo": "ALL=(ALL) NOPASSWD:ALL", "lock_passwd": true,
		}
		if len(keys) > 0 {
			user["ssh_authorized_keys"] = keys
		}
		cfg["users"] = []any{"default", user}
	} else if len(keys) > 0 {
		cfg["ssh_authorized_keys"] = keys
	}
	if len(c.Packages) > 0 {
		cfg["package_update"] = true
		pkgs := make([]any, 0, len(c.Packages))
		for _, p := range c.Packages {
			pkgs = append(pkgs, p)
		}
		cfg["packages"] = pkgs
	}
	if extra := strings.TrimSpace(c.UserData); extra != "" {
		var more map[string]any
		if err := yaml.Unmarshal([]byte(extra), &more); err != nil {
			return "", fmt.Errorf("the extra cloud-config isn't YAML: %v", err)
		}
		cfg = mergeConfig(cfg, more)
	}
	var b bytes.Buffer
	b.WriteString("#cloud-config\n")
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(cfg); err != nil {
		return "", err
	}
	return b.String(), nil
}

// mergeConfig merges more into base: lists are appended, mappings merged
// key by key, and anything else replaced.
func mergeConfig(base, more map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(more))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range more {
		switch cur := out[k].(type) {
		case map[string]any:
			if m, ok := v.(map[string]any); ok {
				out[k] = mergeConfig(cur, m)
				continue
			}
		case []any:
			if l, ok := v.([]any); ok {
				out[k] = append(slices.Clone(cur), l...)
				continue
			}
		}
		out[k] = v
	}
	return out
}

// checkUserData accepts cloud-config that is YAML of a mapping.
func checkUserData(s string) error {
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(s), &doc); err != nil {
		return fmt.Errorf("it isn't YAML cloud-config: %v", err)
	}
	if doc == nil {
		return errors.New("it holds no settings")
	}
	return nil
}

// renderNetworkConfig writes the network config of a machine whose cards
// have fixed addresses, in cloud-init's version 2 format; empty when none
// has one. Cards without a fixed address use DHCP. Each card is found by
// its MAC address and given its name, since a virtual machine's cards are
// named by the guest's kernel until the Incus agent runs.
func renderNetworkConfig(id store.ID, s MachineSpec) (string, error) {
	fixed := slices.ContainsFunc(s.Networks, func(n NIC) bool { return n.Address != "" })
	if !fixed {
		return "", nil
	}
	type ethernet struct {
		Match     map[string]string `yaml:"match,omitempty"`
		SetName   string            `yaml:"set-name,omitempty"`
		DHCP4     bool              `yaml:"dhcp4"`
		Addresses []string          `yaml:"addresses,omitempty"`
		Routes    []map[string]any  `yaml:"routes,omitempty"`
		DNS       map[string]any    `yaml:"nameservers,omitempty"`
	}
	eth := map[string]ethernet{}
	gatewaySet := false
	for _, n := range s.Networks {
		e := ethernet{DHCP4: n.Address == "", Match: map[string]string{"macaddress": strings.ToLower(macFor(id, n))}, SetName: n.Name}
		if n.Address != "" {
			pfx, err := netip.ParsePrefix(n.Address)
			if err != nil {
				return "", err
			}
			e.Addresses = []string{n.Address}
			// The bridge is the network's first address, as the network
			// module hands them out, and the guest's way out and resolver.
			gw := pfx.Masked().Addr().Next()
			if !gatewaySet && n.Mode == "nat" {
				e.Routes = []map[string]any{{"to": "default", "via": gw.String()}}
				e.DNS = map[string]any{"addresses": []string{gw.String()}}
				gatewaySet = true
			}
		}
		eth[n.Name] = e
	}
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(map[string]any{"version": 2, "ethernets": eth}); err != nil {
		return "", err
	}
	return b.String(), nil
}
