package network

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// NAT bridges need the server to forward their traffic. Forwarding stays on
// once it is, since containers and VMs something else runs may need it too.
// IPv6 forwarding has a catch: an interface whose kernel takes router
// advertisements stops taking them once the server forwards, unless its
// accept_ra says 2, and it would lose the routes they give. So those that
// take them are told to go on. systemd-networkd, which takes them itself
// for the interfaces it configures, stops by default too, so the files of
// other people's that don't say either way get a drop-in that says to go
// on; Racksail's own files always say.

// forwardingFile keeps what forwarding needs across reboots.
const forwardingFile = "/etc/sysctl.d/90-racksail-network-forwarding.conf"

// sysctlInterface is an interface name a kernel parameter can name.
var sysctlInterface = lazyregexp.New(`^[a-z0-9_-]{1,15}$`)

// acceptRADropIn is the drop-in that keeps an interface another networkd
// file configures taking router advertisements. It sorts early, so a
// drop-in of the admin's own says the last word.
const acceptRADropIn = "10-racksail-accept-ra.conf"

// acceptRAContent is what the drop-in says.
var acceptRAContent = []byte(system.GeneratedHeader + "\n[Network]\nIPv6AcceptRA=yes\n")

// networkdDirs are where networkd reads .network files from.
var networkdDirs = []string{system.NetworkdDir, "/run/systemd/network", "/usr/local/lib/systemd/network", "/usr/lib/systemd/network"}

// networkFileName is a .network file's name that a drop-in directory can
// be named after.
var networkFileName = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._@-]{0,200}\.network$`)

// acceptRAPath returns where the drop-in goes that keeps an interface
// taking router advertisements once the server forwards IPv6: for one that
// isn't a bridge, configured by someone else's .network file that doesn't
// say whether it takes them.
func acceptRAPath(ctx context.Context, files system.Files, ifc system.Interface) (string, bool) {
	if ifc.NetworkFile == "" || ifc.Type == "loopback" || ifc.Type == "bridge" {
		return "", false
	}
	dir, base := path.Split(ifc.NetworkFile)
	if !slices.Contains(networkdDirs, path.Clean(dir)) || !networkFileName.MatchString(base) || strings.HasPrefix(base, "50-racksail") {
		return "", false
	}
	data, err := files.ReadFile(ctx, ifc.NetworkFile, 1<<20)
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if key, _, ok := strings.Cut(strings.TrimSpace(line), "="); ok && strings.TrimSpace(key) == "IPv6AcceptRA" {
			return "", false
		}
	}
	return path.Join(system.NetworkdDir, base+".d", acceptRADropIn), true
}

// mkdirs makes the directories of networkd's drop-ins that are missing.
func mkdirs(ctx context.Context, files system.Files, dir string) error {
	for _, d := range []string{path.Dir(system.NetworkdDir), system.NetworkdDir, dir} {
		if _, err := files.Stat(ctx, d); err == nil {
			continue
		}
		if err := files.Mkdir(ctx, d, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			return err
		}
	}
	return nil
}

// EnableForwardingInput says which families NAT bridges forward.
type EnableForwardingInput struct {
	IPv4 bool `json:"ipv4,omitempty" doc:"Whether IPv4 is forwarded"`
	IPv6 bool `json:"ipv6,omitempty" doc:"Whether IPv6 is forwarded"`
}

// Validate implements agent.Input.
func (EnableForwardingInput) Validate() error { return nil }

// EnableForwarding turns forwarding on for the families NAT bridges need,
// now and across reboots, and keeps interfaces that take IPv6 router
// advertisements taking them.
var EnableForwarding = agent.Register(agent.Def[EnableForwardingInput, agent.Result]{
	Name:    "network.EnableForwarding",
	Summary: "Let the server forward traffic for its NAT bridges",
	Description: "Turns on IPv4 or IPv6 forwarding, which stays on, and keeps it on across reboots in " + forwardingFile + ". " +
		"With IPv6, every interface whose kernel takes router advertisements, and new ones, are told to go on taking them, " +
		"which the kernel would stop once it forwards, so they keep their routes; so are those another systemd-networkd file " +
		"configures without saying whether they take them, by a drop-in in " + system.NetworkdDir + ".",
	Effects: func(in EnableForwardingInput) []system.Effect {
		var out []system.Effect
		if in.IPv4 {
			out = append(out, system.Effect{Type: system.EffectKernel, Action: "set", Target: "net.ipv4.ip_forward", Detail: "1"})
		}
		if in.IPv6 {
			out = append(out, system.Effect{Type: system.EffectKernel, Action: "set", Target: "net.ipv6.conf.all.forwarding", Detail: "1"})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in EnableForwardingInput) (agent.Result, error) {
		files, sysctl := env.System.Files, env.System.Sysctl
		current, err := files.ReadFile(ctx, forwardingFile, 1<<20)
		if err != nil && !errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, err
		}
		// What the file holds stays: forwarding is never turned off again,
		// so what keeps it working mustn't be either.
		want := parseSysctlFile(current)
		if in.IPv4 {
			want["net.ipv4.ip_forward"] = "1"
		}
		var dropIns []string
		if in.IPv6 {
			want["net.ipv6.conf.all.forwarding"] = "1"
			keys := []string{"net.ipv6.conf.default.accept_ra"}
			ifaces, err := env.System.Network.Interfaces(ctx)
			if err != nil {
				return agent.Result{}, err
			}
			for _, ifc := range ifaces {
				if ifc.Type != "loopback" && sysctlInterface.MatchString(ifc.Name) {
					keys = append(keys, "net.ipv6.conf."+ifc.Name+".accept_ra")
				}
				if p, ok := acceptRAPath(ctx, files, ifc); ok && !slices.Contains(dropIns, p) {
					if have, err := files.ReadFile(ctx, p, 1<<16); err != nil || !bytes.Equal(have, acceptRAContent) {
						dropIns = append(dropIns, p)
					}
				}
			}
			for _, k := range keys {
				if v, err := sysctl.Get(ctx, k); err == nil && strings.TrimSpace(v) == "1" {
					want[k] = "2"
				}
			}
		}
		if len(want) == 0 {
			return agent.Unchanged(), nil
		}
		file, err := system.RenderSysctl(want)
		if err != nil {
			return agent.Result{}, err
		}
		var effects []system.Effect
		var todo []string
		for _, k := range slices.Sorted(maps.Keys(want)) {
			if v, err := sysctl.Get(ctx, k); err == nil && strings.TrimSpace(v) == want[k] {
				continue
			}
			if errors.Is(err, system.ErrNotFound) && !strings.HasSuffix(k, "forwarding") && k != "net.ipv4.ip_forward" {
				// An interface that is gone; the file sets it if it comes back.
				continue
			}
			todo = append(todo, k)
			effects = append(effects, system.Effect{Type: system.EffectKernel, Action: "set", Target: k, Detail: want[k]})
		}
		fileChanged := !bytes.Equal(current, file)
		if fileChanged {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: forwardingFile})
		}
		for _, p := range dropIns {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: p})
		}
		if len(effects) == 0 {
			return agent.Unchanged(), nil
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		// The drop-ins first, so networkd keeps taking advertisements
		// whenever it next configures the interfaces.
		for _, p := range dropIns {
			if err := mkdirs(ctx, files, path.Dir(p)); err != nil {
				return agent.Result{}, err
			}
			if err := files.WriteFile(ctx, p, acceptRAContent, 0o644, system.Owner{}); err != nil {
				return agent.Result{}, err
			}
		}
		for _, k := range todo {
			if err := sysctl.Set(ctx, k, want[k]); err != nil {
				return agent.Result{}, err
			}
		}
		if fileChanged {
			if err := files.WriteFile(ctx, forwardingFile, file, 0o644, system.Owner{}); err != nil {
				return agent.Result{}, err
			}
		}
		return agent.Changed(effects...), nil
	},
})

// parseSysctlFile reads what a sysctl.d file Racksail wrote sets, leaving
// out what Racksail wouldn't set.
func parseSysctlFile(data []byte) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if ok && system.CheckSysctl(k, v) == nil {
			out[k] = v
		}
	}
	return out
}

// routeForwarding says which families what owners route, such as VPNs'
// peers, needs forwarded: those that run on the panel's own server, as the
// firewall routes only theirs.
func routeForwarding(cfg *netConfig) EnableForwardingInput {
	var in EnableForwardingInput
	for _, o := range cfg.openings {
		if cfg.owners[o.Spec.Owner].Server != "" {
			continue
		}
		for _, r := range o.Spec.Routes {
			for _, n := range r.Networks {
				if n.Addr().Is6() {
					in.IPv6 = true
				} else {
					in.IPv4 = true
				}
			}
		}
	}
	return in
}

// forwarding says which families the NAT bridges need forwarded.
func forwarding(cfg *netConfig) EnableForwardingInput {
	var in EnableForwardingInput
	for _, b := range cfg.bridges {
		if b.Spec.Mode != capabilities.BridgeNAT {
			continue
		}
		for _, s := range b.Spec.Subnets {
			if strings.Contains(s, ":") {
				in.IPv6 = true
			} else {
				in.IPv4 = true
			}
		}
	}
	return in
}
