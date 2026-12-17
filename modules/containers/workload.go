package containers

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// defaultNetworkName is the network apps on the bridge share, one per
// engine, so they reach each other by name.
const defaultNetworkName = "racksail"

// Where the engines' settings are written.
const (
	dockerConfigFile     = "/etc/docker/daemon.json"
	podmanConfigFile     = "/etc/containers/containers.conf.d/racksail.conf"
	podmanRegistriesFile = "/etc/containers/registries.conf.d/racksail.conf"
)

// How many files a program in one of Docker Engine's containers may have
// open, and how many it may ask for. Debian's containerd sets no limit,
// which leaves the kernel's of a billion, and a program that closes every
// file it could have open before it starts another, as Tvheadend does,
// takes minutes for that.
const (
	openFiles    = 65536
	maxOpenFiles = 524288
)

// engineOf returns the engine an owner's containers run in: the account's
// own rootless Podman, or the server's engine.
func engineOf(ctx context.Context, rd store.Reader, scope store.Scope) (system.EngineRef, error) {
	if scope.Level == store.ScopeAccount {
		slug, err := accountSlug(ctx, rd, scope)
		if err != nil {
			return system.EngineRef{}, err
		}
		return system.EngineRef{Runtime: system.RuntimePodman, User: slug}, nil
	}
	eng, err := engineSettings(ctx, rd)
	if err != nil {
		return system.EngineRef{}, err
	}
	return system.EngineRef{Runtime: eng.Spec.Runtime}, nil
}

// ranIn is the engine a resource ran in, as its status names it, which
// removing it goes to even when the engine's settings change in the same
// change set; the engine it would run in now when it never ran.
func ranIn(label string, now system.EngineRef) system.EngineRef {
	if e, ok := parseEngine(label); ok {
		return e
	}
	return now
}

// engineLabel names an engine in statuses.
func engineLabel(e system.EngineRef) string { return e.String() }

// DaemonNeeds is what Docker Engine's daemon.json needs beyond the
// engine's settings.
type DaemonNeeds struct {
	// IPv6 says a network of the server's engine has IPv6, the default one
	// or another, which Docker Engine only routes with ip6tables.
	IPv6 bool
	// Version is Docker Engine's version, when it is known.
	Version string
}

// ip6tablesExperimental reports whether a version of Docker Engine has
// ip6tables only among its experimental features, as before 27, the one
// Debian 13 ships among them, and as an engine whose version isn't known
// yet is taken to.
func ip6tablesExperimental(version string) bool {
	major, _, _ := strings.Cut(strings.TrimPrefix(version, "v"), ".")
	n, err := strconv.Atoi(major)
	return err != nil || n < 27
}

// DaemonConfig renders Docker Engine's daemon.json from the engine's
// settings: the size of containers' logs, how many files their programs may
// have open, mirrors, containers that keep running while the daemon
// restarts, and with IPv6 the rules that route it, published ports included.
func DaemonConfig(s EngineSpec, needs DaemonNeeds) []byte {
	applyEngineDefaults(&s)
	cfg := map[string]any{
		"log-driver":      "json-file",
		"log-opts":        map[string]string{"max-size": strconv.Itoa(s.LogMaxSizeMB) + "m", "max-file": strconv.Itoa(s.LogMaxFiles)},
		"default-ulimits": map[string]any{"nofile": map[string]any{"Name": "nofile", "Soft": openFiles, "Hard": maxOpenFiles}},
		"live-restore":    true,
		"userland-proxy":  false,
	}
	if len(s.RegistryMirrors) > 0 {
		cfg["registry-mirrors"] = s.RegistryMirrors
	}
	if needs.IPv6 {
		cfg["ip6tables"] = true
		if ip6tablesExperimental(needs.Version) {
			cfg["experimental"] = true
		}
	}
	raw, _ := json.MarshalIndent(cfg, "", "  ")
	return append(raw, '\n')
}

// PodmanConfig renders the part of containers.conf Racksail sets for
// Podman, root and rootless alike: the size of containers' logs.
func PodmanConfig(s EngineSpec) []byte {
	out, err := renderPodmanConfig(podmanConfigDoc(s))
	if err != nil {
		// The document is the module's own, of strings and numbers.
		panic(err)
	}
	return out
}

// PodmanRegistries renders the registries.conf drop-in that sends Docker
// Hub pulls through the mirrors, or nothing without mirrors.
func PodmanRegistries(s EngineSpec) []byte {
	if len(s.RegistryMirrors) == 0 {
		return nil
	}
	var b strings.Builder
	b.WriteString("# Written by Racksail from the container engine's settings; changes here are replaced.\n")
	b.WriteString("[[registry]]\nprefix = \"docker.io\"\nlocation = \"docker.io\"\n")
	for _, m := range s.RegistryMirrors {
		host := strings.TrimSuffix(strings.TrimPrefix(m, "https://"), "/")
		fmt.Fprintf(&b, "\n[[registry.mirror]]\nlocation = %q\n", host)
	}
	return []byte(b.String())
}

// engineSetup is the EnsureEngine step of an engine.
func engineSetup(e system.EngineRef, s EngineSpec, needs DaemonNeeds) EnsureEngineInput {
	in := EnsureEngineInput{Engine: e}
	switch {
	case e.Runtime == system.RuntimeDocker:
		in.Config = DaemonConfig(s, needs)
	default:
		in.Config, in.Registries = PodmanConfig(s), PodmanRegistries(s)
	}
	if e.Rootless() {
		in.Slice = system.AccountSlice(e.User)
	}
	return in
}

// defaultNetwork is the network apps on the bridge share in an engine.
func defaultNetworkSpec(e system.EngineRef, s EngineSpec) system.ContainerNetworkSpec {
	n := system.ContainerNetworkSpec{Name: defaultNetworkName, Driver: "bridge", Labels: map[string]string{system.LabelOwner: "racksail"}}
	if e.Rootless() {
		return n
	}
	if s.DefaultSubnet != "" {
		n.Subnets = append(n.Subnets, system.NetworkSubnet{Subnet: s.DefaultSubnet})
	}
	if s.IPv6 && s.IPv6Subnet != "" {
		n.IPv6 = true
		n.Subnets = append(n.Subnets, system.NetworkSubnet{Subnet: s.IPv6Subnet})
	}
	return n
}

// networkSpec is a container network as the engine makes it.
func networkSpec(s NetworkSpec, parent, name string) system.ContainerNetworkSpec {
	n := system.ContainerNetworkSpec{Name: name, Driver: s.Driver, IPv6: s.IPv6, Internal: s.Internal}
	if n.Driver == "" {
		n.Driver = "bridge"
	}
	if s.Subnet != "" {
		n.Subnets = append(n.Subnets, system.NetworkSubnet{Subnet: s.Subnet, Gateway: s.Gateway, IPRange: s.IPRange})
	}
	if s.IPv6 && s.Subnet6 != "" {
		n.Subnets = append(n.Subnets, system.NetworkSubnet{Subnet: s.Subnet6, Gateway: s.Gateway6})
	}
	switch n.Driver {
	case "macvlan":
		n.Options = map[string]string{"parent": parent, "macvlan_mode": "bridge"}
	case "ipvlan":
		mode := s.Mode
		if mode == "" {
			mode = "l2"
		}
		n.Options = map[string]string{"parent": parent, "ipvlan_mode": mode}
	}
	return n
}

// parseSecretEnv reads secret variables kept as KEY=value lines.
func parseSecretEnv(text string) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(strings.TrimPrefix(k, "export "))
		if !ok || !envNamePattern.MatchString(k) {
			continue
		}
		if unq, err := strconv.Unquote(v); err == nil && strings.HasPrefix(v, `"`) {
			v = unq
		}
		out[k] = v
	}
	return out
}

// envList turns variables into KEY=value entries, in order.
func envList(env map[string]string) []string {
	out := make([]string, 0, len(env))
	for _, k := range sortedNames(env) {
		out = append(out, k+"="+env[k])
	}
	return out
}

// imageOf is the image an app's container runs: the digest it is pinned
// to, or its tag.
func imageOf(image, digest string) (string, error) {
	r, err := system.ParseImageRef(image)
	if err != nil {
		return "", err
	}
	if digest != "" {
		return r.WithDigest(digest), nil
	}
	if r.Digest != "" {
		return r.String(), nil
	}
	return r.Tagged(), nil
}

// healthOf turns an app's health check into the engine's.
func healthOf(h *AppHealthCheck) *system.HealthCheck {
	if h == nil {
		return nil
	}
	if h.Disabled {
		return &system.HealthCheck{Test: []string{"NONE"}}
	}
	out := &system.HealthCheck{
		Interval: seconds(h.IntervalSeconds, 30), Timeout: seconds(h.TimeoutSeconds, 10),
		StartPeriod: time.Duration(h.StartPeriodSeconds) * time.Second, Retries: h.Retries,
	}
	if out.Retries == 0 {
		out.Retries = 3
	}
	if h.Shell != "" {
		out.Test = []string{"CMD-SHELL", h.Shell}
	} else {
		out.Test = append([]string{"CMD"}, h.Command...)
	}
	return out
}

func seconds(n, fallback int) time.Duration {
	if n <= 0 {
		n = fallback
	}
	return time.Duration(n) * time.Second
}

// boundAddress is the address the engine publishes a port on: the one
// asked for, every address when none is, while the firewall lets others
// reach the port, and the loopback address otherwise. The server's engine
// forwards what reaches a published port into the container itself, which
// the firewall holds to the networks the port's opening names, but lets
// through for a port no opening names, so a port the firewall keeps closed
// is published where only the server itself, and the edge, reach it. Docker
// Engine before 28.0, which Debian 13 ships, forwards what another machine
// sends to 127.0.0.1 too, and so may rootful Podman, so the firewall drops
// whatever a forward sends on that was addressed to the loopback network.
func boundAddress(address string, open bool) string {
	if open {
		return address
	}
	if a, err := netip.ParseAddr(address); err == nil && a.IsLoopback() {
		return address
	}
	return "127.0.0.1"
}

// openingProtocol is an opening's protocol, tcp when it names none.
func openingProtocol(o StackOpening) string {
	if o.Protocol == "" {
		return "tcp"
	}
	return o.Protocol
}

// hostSocket is where the engine's socket is mounted in a container that
// may control it.
const hostSocket = "/var/run/docker.sock"

// appVolumePaths resolves where each of an app's volumes is on the server:
// data volumes in its data directory, shares where the storage module made
// them, and directories of the server as they are.
func appVolumePaths(s AppSpec, shares map[store.ID]string) ([]VolumeState, error) {
	var out []VolumeState
	for _, v := range s.Volumes {
		switch v.Type {
		case VolumeData:
			out = append(out, VolumeState{Name: v.Name, Path: path.Join(s.DataDir, v.Name)})
		case VolumeShare:
			p, ok := shares[v.Share]
			if !ok {
				return nil, ErrShareUnavailable.New("share", string(v.Share))
			}
			out = append(out, VolumeState{Name: v.Path, Path: path.Join(p, v.Folder), Folder: v.Folder})
		case VolumeHost:
			out = append(out, VolumeState{Name: v.Path, Path: v.Source})
		}
	}
	return out, nil
}

// appContainer is the container an app runs.
func appContainer(id store.ID, s AppSpec, e system.EngineRef, network string, secretEnv map[string]string, shares map[store.ID]string) (system.ContainerSpec, error) {
	image, err := imageOf(s.Image, s.Digest)
	if err != nil {
		return system.ContainerSpec{}, err
	}
	env := map[string]string{}
	for k, v := range s.Env {
		env[k] = v
	}
	for k, v := range secretEnv {
		env[k] = v
	}
	c := system.ContainerSpec{
		Name: s.Name, Image: image, Command: s.Command, Entrypoint: s.Entrypoint, Env: envList(env),
		Labels: map[string]string{system.LabelOwner: string(id)}, User: s.User, WorkingDir: s.WorkingDir, Hostname: s.Hostname,
		DNS: s.Network.DNS, ExtraHosts: s.Network.ExtraHosts, Restart: s.Restart, Health: healthOf(s.HealthCheck),
		NanoCPUs: int64(s.Resources.CPUs * 1e9), MemoryBytes: int64(s.Resources.MemoryMB) << 20,
		MemoryReservation: int64(s.Resources.MemoryReservationMB) << 20, PidsLimit: int64(s.Resources.Pids),
		ShmSizeBytes: int64(s.Resources.ShmSizeMB) << 20, Privileged: s.Privileged, CapAdd: s.CapAdd,
		Devices: slices.Clone(s.Devices),
	}
	for k, v := range s.ContainerLabels {
		c.Labels[k] = v
	}
	if s.Stopped {
		// A stopped app stays stopped when the engine or the server
		// restarts.
		c.Restart = "no"
	}
	if s.GPU {
		c.Devices = append(c.Devices, "/dev/dri")
	}
	switch s.Network.Mode {
	case NetworkHost:
		c.Network = "host"
	case NetworkNone:
		c.Network = "none"
	default:
		c.Network = network
		c.Networks = []system.NetworkAttachment{{Network: network, Aliases: s.Network.Aliases, IPv4: s.Network.IPv4, IPv6: s.Network.IPv6}}
		for _, p := range s.Ports {
			protocol := p.Protocol
			if protocol == "" {
				protocol = "tcp"
			}
			c.Ports = append(c.Ports, system.PortBinding{HostIP: boundAddress(p.Address, p.Open), HostPort: p.Host, ContainerPort: p.Container, Protocol: protocol})
		}
		if w := s.Web; w != nil && w.LocalPort != 0 {
			c.Ports = append(c.Ports, system.PortBinding{HostIP: "127.0.0.1", HostPort: w.LocalPort, ContainerPort: w.Port, Protocol: "tcp"})
		}
	}
	paths, err := appVolumePaths(s, shares)
	if err != nil {
		return system.ContainerSpec{}, err
	}
	i := 0
	for _, v := range s.Volumes {
		switch v.Type {
		case VolumeTmpfs:
			c.Mounts = append(c.Mounts, system.ContainerMount{Type: "tmpfs", Target: v.Path, SizeBytes: int64(v.SizeMB) << 20})
			continue
		}
		c.Mounts = append(c.Mounts, system.ContainerMount{Type: "bind", Source: paths[i].Path, Target: v.Path, ReadOnly: v.ReadOnly})
		i++
	}
	if s.DockerSocket {
		c.Mounts = append(c.Mounts, system.ContainerMount{Type: "bind", Source: e.Socket(), Target: hostSocket})
	}
	return c, nil
}

// stackNetworkName is the engine's name of one of a stack's networks.
func stackNetworkName(stack string, n ComposeNetwork) string {
	if n.External != "" {
		return n.External
	}
	return stack + "_" + n.Name
}

// stackContainers are the containers of a stack's services, in the order
// they start, and the networks it makes.
func stackContainers(id store.ID, s StackSpec, p *Project, e system.EngineRef, vars map[string]string, parent string) ([]system.ContainerSpec, []system.ContainerNetworkSpec, []VolumeState, error) {
	var nets []system.ContainerNetworkSpec
	names := map[string]string{}
	for _, n := range p.Networks {
		name := stackNetworkName(s.Name, n)
		names[n.Name] = name
		if n.External != "" {
			continue
		}
		spec := system.ContainerNetworkSpec{Name: name, Driver: n.Driver, Subnets: n.Subnets, IPv6: n.IPv6, Internal: n.Internal, Options: n.Options,
			Labels: map[string]string{system.LabelOwner: string(id)}}
		if spec.Driver != "bridge" {
			if spec.Options == nil {
				spec.Options = map[string]string{}
			}
			if spec.Options["parent"] == "" {
				spec.Options["parent"] = parent
			}
		}
		nets = append(nets, spec)
	}
	volumes := map[string]bool{}
	// The service whose network each service is on, itself for most.
	owner := map[string]string{}
	var ownerOf func(name string, hops int) string
	ownerOf = func(name string, hops int) string {
		for _, svc := range p.Services {
			if other, ok := svc.sharedNetwork(); ok && svc.Name == name && hops < len(p.Services) {
				return ownerOf(other, hops+1)
			}
		}
		return name
	}
	for _, svc := range p.Services {
		owner[svc.Name] = ownerOf(svc.Name, 0)
	}
	var out []system.ContainerSpec
	for _, svc := range p.Services {
		image := svc.Image
		if d := s.Digests[svc.Name]; d != "" {
			r, err := system.ParseImageRef(svc.Image)
			if err != nil {
				return nil, nil, nil, err
			}
			image = r.WithDigest(d)
		} else if r, err := system.ParseImageRef(svc.Image); err == nil {
			if r.Digest != "" {
				image = r.String()
			} else {
				image = r.Tagged()
			}
		}
		env := map[string]string{}
		for k, v := range svc.Env {
			if v == "" {
				if fromVars, ok := vars[k]; ok {
					v = fromVars
				}
			}
			env[k] = v
		}
		c := system.ContainerSpec{
			Name: s.Name + "-" + svc.Name, Image: image, Command: svc.Command, Entrypoint: svc.Entrypoint, Env: envList(env),
			Labels: map[string]string{system.LabelOwner: string(id), system.LabelService: svc.Name}, User: svc.User,
			WorkingDir: svc.WorkingDir, Hostname: svc.Hostname, DNS: svc.DNS, ExtraHosts: svc.ExtraHosts, Restart: svc.Restart,
			MaxRetries: svc.MaxRetries, Health: svc.Health, NanoCPUs: svc.NanoCPUs, MemoryBytes: svc.Memory, MemoryReservation: svc.MemoryRes,
			PidsLimit: svc.Pids, ShmSizeBytes: svc.ShmSize, Privileged: svc.Privileged, CapAdd: svc.CapAdd, CapDrop: svc.CapDrop,
			Devices: svc.Devices, GroupAdd: svc.GroupAdd, Sysctls: svc.Sysctls, Init: svc.Init, ReadOnlyRoot: svc.ReadOnly,
			StopSignal: svc.StopSignal, StopTimeout: svc.StopTimeout, Tty: svc.Tty, OpenStdin: svc.StdinOpen,
		}
		for k, v := range svc.Labels {
			if !strings.HasPrefix(k, "racksail.com/") {
				c.Labels[k] = v
			}
		}
		if c.Restart == "" {
			c.Restart = "unless-stopped"
		}
		if s.Stopped {
			c.Restart = "no"
		}
		_, shares := svc.sharedNetwork()
		switch {
		case svc.NetworkMode == "host" || svc.NetworkMode == "none":
			c.Network = svc.NetworkMode
		case shares:
			// Its ports, its web interface's among them, are published by
			// the service whose network it is.
			c.Network = "container:" + s.Name + "-" + owner[svc.Name]
		default:
			for i, att := range svc.Networks {
				name := names[att.Network]
				aliases := append([]string{svc.Name}, att.Aliases...)
				c.Networks = append(c.Networks, system.NetworkAttachment{Network: name, Aliases: aliases, IPv4: att.IPv4, IPv6: att.IPv6})
				if i == 0 {
					c.Network = name
				}
			}
			for _, pt := range svc.Ports {
				open := slices.ContainsFunc(s.Openings, func(o StackOpening) bool { return o.Port == pt.Host && openingProtocol(o) == pt.Protocol })
				c.Ports = append(c.Ports, system.PortBinding{HostIP: boundAddress(pt.HostIP, open), HostPort: pt.Host, ContainerPort: pt.Container, Protocol: pt.Protocol})
			}
			for _, w := range s.Web {
				if owner[w.Service] == svc.Name && w.LocalPort != 0 {
					c.Ports = append(c.Ports, system.PortBinding{HostIP: "127.0.0.1", HostPort: w.LocalPort, ContainerPort: w.Port, Protocol: "tcp"})
				}
			}
		}
		for _, m := range svc.Mounts {
			switch m.Type {
			case MountTmpfs:
				c.Mounts = append(c.Mounts, system.ContainerMount{Type: "tmpfs", Target: m.Target, SizeBytes: m.Size})
			case MountVolume:
				name := m.Source
				if name == "" {
					name = "_" + svc.Name + strings.ReplaceAll(m.Target, "/", "_")
				}
				volumes[name] = true
				c.Mounts = append(c.Mounts, system.ContainerMount{Type: "bind", Source: path.Join(s.DataDir, "volumes", name), Target: m.Target, ReadOnly: m.ReadOnly})
			case MountBind:
				src := m.Source
				if !path.IsAbs(src) {
					src = path.Join(s.DataDir, src)
				}
				if slices.Contains(engineSockets, src) {
					src = e.Socket()
				}
				c.Mounts = append(c.Mounts, system.ContainerMount{Type: "bind", Source: src, Target: m.Target, ReadOnly: m.ReadOnly})
			}
		}
		out = append(out, c)
	}
	var vols []VolumeState
	for _, name := range sortedKeys(volumes) {
		vols = append(vols, VolumeState{Name: name, Path: path.Join(s.DataDir, "volumes", name)})
	}
	return out, nets, vols, nil
}

// writtenFileSteps write the secrets and configs a stack has the contents
// of, readable by whoever its containers run as, as compose mounts them;
// the stack's data directory, which only its owner may enter, keeps
// everyone else out.
func writtenFileSteps(e system.EngineRef, files map[string]string) []agent.Step {
	owner := system.Owner{}
	if e.Rootless() {
		owner = system.Owner{User: e.User, Group: e.User}
	}
	var steps []agent.Step
	for _, f := range slices.Sorted(maps.Keys(files)) {
		steps = append(steps, agent.WriteFile.Titled("Write "+f, agent.WriteFileInput{Path: f, Content: []byte(files[f]), Mode: 0o444, Owner: owner}))
	}
	return steps
}
