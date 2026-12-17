package linux

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

type network struct{ h *host }

type ipLink struct {
	IfIndex   int      `json:"ifindex"`
	IfName    string   `json:"ifname"`
	Flags     []string `json:"flags"`
	MTU       int      `json:"mtu"`
	OperState string   `json:"operstate"`
	LinkType  string   `json:"link_type"`
	Address   string   `json:"address"`
	Master    string   `json:"master"`
	// Link is what a VLAN is built on.
	Link     string `json:"link"`
	LinkInfo *struct {
		InfoKind string `json:"info_kind"`
	} `json:"linkinfo"`
	AddrInfo []struct {
		Family    string `json:"family"`
		Local     string `json:"local"`
		PrefixLen int    `json:"prefixlen"`
		Scope     string `json:"scope"`
		Dynamic   bool   `json:"dynamic"`
	} `json:"addr_info"`
}

// parseIPAddr converts `ip -json -details address show` output.
func parseIPAddr(out []byte) ([]system.Interface, error) {
	var links []ipLink
	if err := json.Unmarshal(out, &links); err != nil {
		return nil, fmt.Errorf("reading ip output: %w", err)
	}
	ifaces := make([]system.Interface, 0, len(links))
	for _, l := range links {
		ifc := system.Interface{
			Name: l.IfName, Index: l.IfIndex, MTU: l.MTU, Master: l.Master,
			Up:      contains(l.Flags, "UP"),
			Carrier: contains(l.Flags, "LOWER_UP"),
			Type:    "other",
		}
		if l.LinkType == "ether" {
			ifc.MAC = l.Address
			ifc.Type = "ether"
		}
		if l.LinkType == "loopback" {
			ifc.Type = "loopback"
		}
		if l.LinkInfo != nil {
			switch l.LinkInfo.InfoKind {
			case "bond", "vlan", "bridge", "wireguard":
				ifc.Type = l.LinkInfo.InfoKind
			case "veth", "tun", "macvlan", "ipvlan", "vxlan":
				ifc.Type = "other"
			}
		}
		for _, a := range l.AddrInfo {
			if a.Local == "" {
				continue
			}
			ifc.Addresses = append(ifc.Addresses, system.Address{CIDR: a.Local + "/" + strconv.Itoa(a.PrefixLen), Scope: a.Scope, Dynamic: a.Dynamic})
		}
		ifaces = append(ifaces, ifc)
	}
	return ifaces, nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func (n *network) Interfaces(ctx context.Context) ([]system.Interface, error) {
	out, err := n.h.exec(ctx, progIP, "-json", "-details", "address", "show")
	if err != nil {
		return nil, fmt.Errorf("listing interfaces: %w", err)
	}
	ifaces, err := parseIPAddr(out)
	if err != nil {
		return nil, err
	}
	for i := range ifaces {
		if data, err := os.ReadFile(n.h.path(path.Join("/sys/class/net", ifaces[i].Name, "speed"))); err == nil {
			if speed, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && speed > 0 {
				ifaces[i].SpeedMbps = speed
			}
		}
	}
	// What configures each interface comes from networkd, when it runs; a
	// server whose network another tool manages answers without it.
	if out, err := n.h.exec(ctx, progNetworkctl, "--json=short", "list"); err == nil {
		setups := parseNetworkctl(out)
		for i := range ifaces {
			if s, ok := setups[ifaces[i].Name]; ok {
				ifaces[i].NetworkFile, ifaces[i].SetupState, ifaces[i].IAID = s.NetworkFile, s.SetupState, s.iaid()
			}
		}
	}
	return ifaces, nil
}

// networkctlLink is what networkctl says about one interface.
type networkctlLink struct {
	Name        string `json:"Name"`
	NetworkFile string `json:"NetworkFile"`
	SetupState  string `json:"AdministrativeState"`
	DHCPv4      struct {
		ClientIdentifier []int `json:"ClientIdentifier"`
	} `json:"DHCPv4Client"`
}

// iaid is the interface's number in the identifier it gives DHCP servers,
// when that is made of such a number and the server's own identifier, as
// networkd makes it: a byte of 255, then the number's four (RFC 4361).
// It is 0 when the identifier is another kind, or there is none.
func (l networkctlLink) iaid() uint32 {
	id := l.DHCPv4.ClientIdentifier
	if len(id) < 5 || id[0] != 255 {
		return 0
	}
	var n uint32
	for _, b := range id[1:5] {
		n = n<<8 | uint32(b&0xff)
	}
	return n
}

// parseNetworkctl reads `networkctl --json=short list`, keyed by interface
// name. Output it can't read gives nothing, since what configures an
// interface is extra information.
func parseNetworkctl(out []byte) map[string]networkctlLink {
	var doc struct {
		Interfaces []networkctlLink `json:"Interfaces"`
	}
	if json.Unmarshal(out, &doc) != nil {
		return nil
	}
	links := make(map[string]networkctlLink, len(doc.Interfaces))
	for _, l := range doc.Interfaces {
		if l.Name != "" {
			links[l.Name] = l
		}
	}
	return links
}

// parseIPRoute converts `ip -json route show table all` output, leaving out
// the kernel's local and broadcast routes.
func parseIPRoute(out []byte, family int) ([]system.Route, error) {
	var raw []struct {
		Dst      string `json:"dst"`
		Gateway  string `json:"gateway"`
		Dev      string `json:"dev"`
		Metric   int    `json:"metric"`
		Table    any    `json:"table"`
		Type     string `json:"type"`
		Protocol string `json:"protocol"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("reading ip output: %w", err)
	}
	var routes []system.Route
	for _, r := range raw {
		table := 254
		switch t := r.Table.(type) {
		case string:
			switch t {
			case "local":
				continue
			case "main":
			default:
				if n, err := strconv.Atoi(t); err == nil {
					table = n
				}
			}
		case float64:
			table = int(t)
		}
		if r.Type == "local" || r.Type == "broadcast" || r.Type == "multicast" {
			continue
		}
		dst := r.Dst
		if dst == "default" {
			dst = "0.0.0.0/0"
			if family == 6 {
				dst = "::/0"
			}
		} else if !strings.Contains(dst, "/") {
			if family == 6 {
				dst += "/128"
			} else {
				dst += "/32"
			}
		}
		route := system.Route{Destination: dst, Gateway: r.Gateway, Interface: r.Dev, Metric: r.Metric}
		if table != 254 {
			route.Table = table
		}
		routes = append(routes, route)
	}
	return routes, nil
}

func (n *network) Routes(ctx context.Context) ([]system.Route, error) {
	var all []system.Route
	for _, family := range []int{4, 6} {
		out, err := n.h.exec(ctx, progIP, "-"+strconv.Itoa(family), "-json", "route", "show", "table", "all")
		if err != nil {
			return nil, fmt.Errorf("listing routes: %w", err)
		}
		routes, err := parseIPRoute(out, family)
		if err != nil {
			return nil, err
		}
		all = append(all, routes...)
	}
	return all, nil
}

var networkdFilePattern = lazyregexp.New(`^50-racksail[A-Za-z0-9._-]*\.(network|netdev|link)$`)

func (n *network) ApplyConfig(ctx context.Context, files map[string][]byte) error {
	for name := range files {
		if !networkdFilePattern.MatchString(name) {
			return fmt.Errorf("networkd file name %q must start with 50-racksail: %w", name, system.ErrInvalid)
		}
	}
	f := &filesAdapter{n.h}
	current, err := n.Config(ctx)
	if err != nil {
		return err
	}
	before, after := netdevs(current), netdevs(files)
	ports := map[string][]string{}
	for dev, kind := range after {
		if _, ok := before[dev]; ok {
			continue
		}
		left, err := n.makeWay(ctx, dev, kind, attaches(files, dev))
		if err != nil {
			return err
		}
		if len(left) > 0 {
			ports[dev] = left
		}
	}
	for name := range current {
		if _, keep := files[name]; !keep {
			if err := f.remove(ctx, path.Join(system.NetworkdDir, name)); err != nil {
				return err
			}
		}
	}
	for name, data := range files {
		if err := f.write(ctx, path.Join(system.NetworkdDir, name), data); err != nil {
			return err
		}
	}
	if _, err := n.h.exec(ctx, progNetworkctl, "reload"); err != nil {
		return wrap("reloading systemd-networkd", err)
	}
	for dev, list := range ports {
		n.putBack(ctx, dev, list)
	}
	for dev, kind := range before {
		if _, ok := after[dev]; !ok {
			n.clearAway(ctx, dev, kind)
		}
	}
	return nil
}

// networkd makes the devices .netdev files describe, and leaves them there
// when the files go. It can't take one back once it let go of it: when the
// file returns, as when a change that went back is tried once more, making
// the device fails because it exists, and the card the files put in the
// bridge or bond waits for it without a network, which cuts the server
// off. So a device goes with its file, and one that is left over from
// before makes way for its file.

// netdevs names the devices the .netdev files among files describe, with
// the kind of each.
func netdevs(files map[string][]byte) map[string]string {
	out := map[string]string{}
	for name, data := range files {
		if path.Ext(name) != ".netdev" {
			continue
		}
		u, err := system.ParseUnitFile(data)
		if err != nil {
			continue
		}
		dev := u.Section("NetDev")
		var ifname, kind string
		for _, e := range dev.Entries {
			switch e.Key {
			case "Name":
				ifname = e.Value
			case "Kind":
				kind = e.Value
			}
		}
		if ifname != "" {
			out[ifname] = kind
		}
	}
	return out
}

// attaches reports whether one of the .network files puts an interface in
// the bridge dev.
func attaches(files map[string][]byte, dev string) bool {
	for name, data := range files {
		if path.Ext(name) != ".network" {
			continue
		}
		u, err := system.ParseUnitFile(data)
		if err != nil {
			continue
		}
		for _, e := range u.Section("Network").Entries {
			if e.Key == "Bridge" && e.Value == dev {
				return true
			}
		}
	}
	return false
}

// device is what is known of a network device and of what uses it.
type device struct {
	kind string
	// ports are bridged or bonded into it.
	ports []string
	// used is whether it has addresses or a network file, is itself in a
	// bridge or bond, or has a VLAN built on it.
	used bool
}

// device looks up a network device; it returns nil when there is none of
// that name.
func (n *network) device(ctx context.Context, name string) (*device, error) {
	out, err := n.h.exec(ctx, progIP, "-json", "-details", "address", "show")
	if err != nil {
		return nil, fmt.Errorf("listing interfaces: %w", err)
	}
	var links []ipLink
	if err := json.Unmarshal(out, &links); err != nil {
		return nil, fmt.Errorf("reading ip output: %w", err)
	}
	var dev *device
	for _, l := range links {
		if l.IfName != name {
			continue
		}
		dev = &device{used: l.Master != ""}
		if l.LinkInfo != nil {
			dev.kind = l.LinkInfo.InfoKind
		}
		for _, a := range l.AddrInfo {
			dev.used = dev.used || a.Scope == "global"
		}
	}
	if dev == nil {
		return nil, nil
	}
	for _, l := range links {
		if l.Master == name {
			dev.ports = append(dev.ports, l.IfName)
		}
		dev.used = dev.used || l.Link == name
	}
	if out, err := n.h.exec(ctx, progNetworkctl, "--json=short", "list"); err == nil {
		dev.used = dev.used || parseNetworkctl(out)[name].NetworkFile != ""
	}
	return dev, nil
}

// makeWay removes a device an earlier file left, before its file comes
// back, when nothing uses it. One of Racksail's own bridges goes even with
// virtual machines' cards in it when a file puts the server's card in
// there too, which would otherwise be cut off; it returns those to be put
// back into the new one. Anything else that is in use stays: it may be
// something else's.
func (n *network) makeWay(ctx context.Context, name, kind string, attached bool) ([]string, error) {
	dev, err := n.device(ctx, name)
	if err != nil || dev == nil || dev.kind != kind {
		return nil, err
	}
	if own := system.OwnBridge(name) && attached; !own && (dev.used || len(dev.ports) > 0) {
		return nil, nil
	}
	if _, err := n.h.exec(ctx, progIP, "link", "delete", "dev", name); err != nil {
		return nil, fmt.Errorf("removing %s, left over from before: %w", name, err)
	}
	return dev.ports, nil
}

// How long a device is waited for, and how often it is looked at.
var (
	deviceWait  = 5 * time.Second
	deviceEvery = 100 * time.Millisecond
)

// waitFor looks at a device until done says so or the time runs out.
func (n *network) waitFor(ctx context.Context, name string, done func(*device) bool) bool {
	deadline := time.Now().Add(deviceWait)
	for {
		if dev, err := n.device(ctx, name); err == nil && done(dev) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(deviceEvery):
		}
	}
}

// putBack puts what was in a bridge into the one networkd made in its
// place. What is gone by then, as a virtual machine that stopped, or is in
// there already, needs nothing.
func (n *network) putBack(ctx context.Context, name string, ports []string) {
	if !n.waitFor(ctx, name, func(dev *device) bool { return dev != nil }) {
		return
	}
	for _, port := range ports {
		_, _ = n.h.exec(ctx, progIP, "link", "set", "dev", port, "master", name)
	}
}

// clearAway removes a device whose file is gone, once networkd took the
// card out of it and its addresses off it. One that is still used then
// stays, as a bridge with virtual machines in it does: they reach each
// other there at least.
func (n *network) clearAway(ctx context.Context, name, kind string) {
	var found *device
	free := n.waitFor(ctx, name, func(dev *device) bool {
		found = dev
		return dev == nil || dev.kind != kind || (!dev.used && len(dev.ports) == 0)
	})
	if free && found != nil && found.kind == kind {
		_, _ = n.h.exec(ctx, progIP, "link", "delete", "dev", name)
	}
}

func (n *network) Config(ctx context.Context) (map[string][]byte, error) {
	entries, err := os.ReadDir(n.h.path(system.NetworkdDir))
	if errors.Is(err, fs.ErrNotExist) {
		return map[string][]byte{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	for _, e := range entries {
		if !networkdFilePattern.MatchString(e.Name()) {
			continue
		}
		data, err := os.ReadFile(n.h.path(path.Join(system.NetworkdDir, e.Name())))
		if err != nil {
			return nil, err
		}
		out[e.Name()] = data
	}
	return out, nil
}

func (n *network) Hostname(ctx context.Context) (string, error) {
	data, err := os.ReadFile(n.h.path("/etc/hostname"))
	if err != nil {
		return "", mapErr("reading", "/etc/hostname", err)
	}
	return strings.TrimSpace(string(data)), nil
}

var hostnamePattern = lazyregexp.New(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func (n *network) SetHostname(ctx context.Context, name string) error {
	if !hostnamePattern.MatchString(name) {
		return fmt.Errorf("hostname %q: %w", name, system.ErrInvalid)
	}
	_, err := n.h.exec(ctx, progHostnamectl, "set-hostname", "--", name)
	return wrap("setting the hostname", err)
}

// filesAdapter is a small wrapper for adapters that write root-owned
// configuration files.
type filesAdapter struct{ h *host }

func (f *filesAdapter) write(ctx context.Context, p string, data []byte) error {
	if err := os.MkdirAll(f.h.path(path.Dir(p)), 0o755); err != nil {
		return mapErr("write", p, err)
	}
	return (&files{f.h}).WriteFile(ctx, p, data, 0o644, system.Owner{})
}

func (f *filesAdapter) remove(ctx context.Context, p string) error {
	err := (&files{f.h}).Remove(ctx, p)
	if errors.Is(err, system.ErrNotFound) {
		return nil
	}
	return err
}
