package linux

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// fakeNetworkd is a server's network with networkd as Debian 13 has it: it
// makes the devices its .netdev files describe, leaves them when the files
// go, and fails to make one that is there already unless it made it itself
// and never let go of it. A card whose bridge it couldn't make stays
// without a network.
type fakeNetworkd struct {
	t       *testing.T
	root    string
	devices map[string]*fakeDevice
	// made are the devices networkd knows as its own.
	made map[string]bool
	argv []string
}

type fakeDevice struct {
	kind, master, address, file string
}

func (f *fakeNetworkd) run(cmd system.Command) (system.Output, error) {
	line := filepath.Base(cmd.Path) + " " + strings.Join(cmd.Args, " ")
	f.argv = append(f.argv, line)
	switch {
	case line == "networkctl reload":
		f.reload()
	case line == "networkctl --json=short list":
		var doc struct{ Interfaces []networkctlLink }
		for name, d := range f.devices {
			doc.Interfaces = append(doc.Interfaces, networkctlLink{Name: name, NetworkFile: d.file})
		}
		return marshalled(f.t, doc), nil
	case line == "ip -json -details address show":
		var links []ipLink
		for name, d := range f.devices {
			l := ipLink{IfName: name, LinkType: "ether", Master: d.master}
			if d.kind != "" {
				l.LinkInfo = &struct {
					InfoKind string `json:"info_kind"`
				}{d.kind}
			}
			if d.address != "" {
				l.AddrInfo = append(l.AddrInfo, struct {
					Family    string `json:"family"`
					Local     string `json:"local"`
					PrefixLen int    `json:"prefixlen"`
					Scope     string `json:"scope"`
					Dynamic   bool   `json:"dynamic"`
				}{"inet", d.address, 24, "global", false})
			}
			links = append(links, l)
		}
		return marshalled(f.t, links), nil
	case strings.HasPrefix(line, "ip link delete dev "):
		name := cmd.Args[3]
		if f.devices[name] == nil {
			return system.Output{ExitCode: 1}, errors.New("no such device")
		}
		delete(f.devices, name)
		delete(f.made, name)
		for _, d := range f.devices {
			if d.master == name {
				d.master = ""
			}
		}
	case strings.HasPrefix(line, "ip link set dev "):
		port, master := f.devices[cmd.Args[3]], cmd.Args[5]
		if port == nil || f.devices[master] == nil {
			return system.Output{ExitCode: 1}, errors.New("no such device")
		}
		port.master = master
	default:
		f.t.Errorf("ran %s", line)
	}
	return system.Output{}, nil
}

func marshalled(t *testing.T, v any) system.Output {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return system.Output{Stdout: data}
}

// reload is what networkd does with the files it finds.
func (f *fakeNetworkd) reload() {
	dir := filepath.Join(f.root, "etc/systemd/network")
	entries, err := os.ReadDir(dir)
	if err != nil {
		f.t.Fatal(err)
	}
	files := map[string][]byte{}
	for _, e := range entries {
		if files[e.Name()], err = os.ReadFile(filepath.Join(dir, e.Name())); err != nil {
			f.t.Fatal(err)
		}
	}
	wanted := netdevs(files)
	for name, kind := range wanted {
		if f.devices[name] == nil {
			f.devices[name] = &fakeDevice{kind: kind}
			f.made[name] = true
		}
	}
	for name := range f.made {
		if _, ok := wanted[name]; !ok {
			delete(f.made, name)
		}
	}
	for name, d := range f.devices {
		file := "50-racksail-" + name + ".network"
		data, ok := files[file]
		if !ok {
			// networkd lets go of what it configured.
			if d.file != "" {
				d.file, d.address, d.master = "", "", ""
			}
			continue
		}
		u, err := system.ParseUnitFile(data)
		if err != nil {
			f.t.Fatal(err)
		}
		d.file, d.address, d.master = file, "", ""
		for _, e := range u.Section("Network").Entries {
			switch e.Key {
			case "Address":
				d.address = strings.TrimSuffix(e.Value, "/24")
			case "Bridge":
				if f.made[e.Value] {
					d.master = e.Value
				}
			}
		}
	}
}

func newFakeNetworkd(t *testing.T) (*system.Backend, *fakeNetworkd) {
	t.Helper()
	wait := deviceWait
	deviceWait = 20 * time.Millisecond
	t.Cleanup(func() { deviceWait = wait })
	f := &fakeNetworkd{t: t, devices: map[string]*fakeDevice{"enp1s0": {address: "192.0.2.10"}}, made: map[string]bool{}}
	b, _, _, root := newTestBackend(t, func(cmd system.Command) (system.Output, error) { return f.run(cmd) })
	f.root = root
	return b, f
}

func TestBridgeComesBackAfterItWentBack(t *testing.T) {
	ctx := context.Background()
	b, f := newFakeNetworkd(t)
	card := map[string][]byte{"50-racksail-enp1s0.network": []byte("[Match]\nName=enp1s0\n\n[Network]\nAddress=192.0.2.10/24\n")}
	bridged := map[string][]byte{
		"50-racksail-enp1s0.network": []byte("[Match]\nName=enp1s0\n\n[Network]\nBridge=rsbr0\n"),
		"50-racksail-rsbr0.netdev":   []byte("[NetDev]\nName=rsbr0\nKind=bridge\n"),
		"50-racksail-rsbr0.network":  []byte("[Match]\nName=rsbr0\n\n[Network]\nAddress=192.0.2.10/24\n"),
	}
	apply := func(files map[string][]byte) {
		t.Helper()
		if err := b.Network.ApplyConfig(ctx, files); err != nil {
			t.Fatal(err)
		}
	}
	apply(card)
	apply(bridged)
	if f.devices["enp1s0"].master != "rsbr0" {
		t.Fatalf("the card isn't in the new bridge: %+v", f.devices["enp1s0"])
	}

	// Nobody kept the change, so the files from before are back, and the
	// bridge goes.
	apply(card)
	if f.devices["rsbr0"] != nil || f.devices["enp1s0"].address != "192.0.2.10" {
		t.Errorf("after going back: bridge %+v, card %+v", f.devices["rsbr0"], f.devices["enp1s0"])
	}
	apply(bridged)
	if f.devices["enp1s0"].master != "rsbr0" {
		t.Errorf("the card isn't in the bridge when it's tried again: %+v", f.devices["enp1s0"])
	}

	// With a virtual machine in it, the bridge stays when it goes back, and
	// the one made in its place the next time has the machine in it.
	f.devices["tap1"] = &fakeDevice{kind: "tun", master: "rsbr0"}
	apply(card)
	if f.devices["rsbr0"] == nil || f.devices["tap1"].master != "rsbr0" {
		t.Errorf("the machine lost its bridge: %+v, %+v", f.devices["rsbr0"], f.devices["tap1"])
	}
	apply(bridged)
	if f.devices["enp1s0"].master != "rsbr0" || f.devices["tap1"].master != "rsbr0" {
		t.Errorf("tried again with a machine in it: card %+v, machine %+v", f.devices["enp1s0"], f.devices["tap1"])
	}
}

func TestDevicesOfOthersStay(t *testing.T) {
	ctx := context.Background()
	bond := map[string][]byte{"50-racksail-bond0.netdev": []byte("[NetDev]\nName=bond0\nKind=bond\n")}
	nat := map[string][]byte{
		"50-racksail-rsbr1.netdev":  []byte("[NetDev]\nName=rsbr1\nKind=bridge\n"),
		"50-racksail-rsbr1.network": []byte("[Match]\nName=rsbr1\n\n[Network]\nAddress=10.64.0.1/24\n"),
	}
	for name, c := range map[string]struct {
		files   map[string][]byte
		device  string
		there   fakeDevice
		port    string
		removed bool
	}{
		"a bond with addresses":              {bond, "bond0", fakeDevice{kind: "bond", address: "192.0.2.20"}, "", false},
		"a bond with a card":                 {bond, "bond0", fakeDevice{kind: "bond"}, "enp1s0", false},
		"a bond in a bridge":                 {bond, "bond0", fakeDevice{kind: "bond", master: "br0"}, "", false},
		"a bond networkd configures":         {bond, "bond0", fakeDevice{kind: "bond", file: "10-netplan-bond0.network"}, "", false},
		"a VLAN of the bond's name":          {bond, "bond0", fakeDevice{kind: "vlan"}, "", false},
		"a bond nothing uses":                {bond, "bond0", fakeDevice{kind: "bond"}, "", true},
		"a bridge that only machines are in": {nat, "rsbr1", fakeDevice{kind: "bridge"}, "tap1", false},
	} {
		t.Run(name, func(t *testing.T) {
			b, f := newFakeNetworkd(t)
			f.devices["tap1"] = &fakeDevice{kind: "tun"}
			f.devices[c.device] = &c.there
			if c.port != "" {
				f.devices[c.port].master = c.device
			}
			if err := b.Network.ApplyConfig(ctx, c.files); err != nil {
				t.Fatal(err)
			}
			if got := slices.Contains(f.argv, "ip link delete dev "+c.device); got != c.removed {
				t.Errorf("removed = %v, want %v: %v", got, c.removed, f.argv)
			}
		})
	}
}
