package containers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// An app a migration brings from an Unraid server carries its template,
// which the import reads as importing the template here does, so the
// devices, privileges, extra parameters, labels and networks it reads come
// over. The item says what became of the template's paths: appdata is the
// item's data, a whole share the share imported for it, and paths of the
// old server that don't come over, which the source's plan names, are
// left out rather than mounted from a directory of this server that may
// be something else.

// lanNetworkName is how Unraid names the networks that give containers
// addresses on the LAN: after the interface they sit on, such as br0 or
// its VLAN br0.20.
var lanNetworkName = regexp.MustCompile(`^(br|bond|eth)[0-9]+(\.[0-9]+)?$`)

// importNetworks are what one import attaches its apps to, and takes of
// the server: the container networks by name, those it makes included, so
// apps that shared a network on the source share one here, and the names
// and ports of the apps it plans, which mustn't clash with each other any
// more than with the server's.
type importNetworks struct {
	byName map[string]store.ID
	specs  map[store.ID]NetworkSpec
	loaded bool
	ports  []usedPort
	names  map[string]string
	// pending are the networks the import makes, until the first app that
	// joins one is planned, so an app left out leaves no network behind.
	pending map[store.ID]changeset.Change
}

func newImportNetworks() *importNetworks {
	return &importNetworks{byName: map[string]store.ID{}, specs: map[store.ID]NetworkSpec{}, names: map[string]string{}, pending: map[store.ID]changeset.Change{}}
}

// load reads the networks of the import's scope once.
func (n *importNetworks) load(ctx context.Context, rd store.Reader, scope store.Scope) error {
	if n.loaded || rd == nil {
		return nil
	}
	nets, err := listAll(ctx, rd, NetworkKind, store.Query{Scope: &scope})
	if err != nil {
		return err
	}
	for _, net := range nets {
		if !net.Deleted() {
			n.byName[net.Spec.Name] = net.ID
			n.specs[net.ID] = net.Spec
		}
	}
	n.loaded = true
	return nil
}

// networkName turns a template's network into a container network's name,
// such as br0.20 into br0-20.
func networkName(network string) string {
	n := strings.Trim(nameCleaner.ReplaceAllString(strings.ToLower(network), "-"), "-")
	if len(n) > 40 {
		n = strings.Trim(n[:40], "-")
	}
	return n
}

// attach finds the network an app on one of the old server's networks
// joins here: the network of the same name; for one with addresses on the
// LAN, the server's own LAN network when it has one, or the one whose
// range holds the app's address; and for a network of the old server's
// own behind it, such as one people made for a reverse proxy and its
// apps, a bridge of that name, made with the import. An app whose LAN
// network has no counterpart here gets none.
func (n *importNetworks) attach(ctx context.Context, rd store.Reader, scope store.Scope, network, ip string) (store.ID, NetworkSpec, bool, error) {
	if err := n.load(ctx, rd, scope); err != nil {
		return "", NetworkSpec{}, false, err
	}
	name := networkName(network)
	if id, ok := n.byName[name]; ok && name != "" {
		return id, n.specs[id], true, nil
	}
	if lanNetworkName.MatchString(network) {
		var lans []store.ID
		for id, s := range n.specs {
			if s.Driver == "macvlan" || s.Driver == "ipvlan" {
				lans = append(lans, id)
			}
		}
		slices.Sort(lans)
		if addr, err := netip.ParseAddr(ip); err == nil {
			for _, id := range lans {
				if inRange(n.specs[id].Subnet, addr) {
					return id, n.specs[id], true, nil
				}
			}
		}
		if len(lans) == 1 {
			return lans[0], n.specs[lans[0]], true, nil
		}
		return "", NetworkSpec{}, false, nil
	}
	if name == "" || name == defaultNetworkName {
		return "", NetworkSpec{}, false, nil
	}
	spec := NetworkSpec{Name: name, Driver: "bridge", Description: "Made by a migration for the apps that shared the network " + network + " on the server they came from"}
	id := store.NewID(NetworkKind.Info().Prefix)
	raw, err := json.Marshal(spec)
	if err != nil {
		return "", NetworkSpec{}, false, err
	}
	n.pending[id] = changeset.Change{Op: changeset.OpCreate, Kind: NetworkKind.Name(), ID: id, Scope: scope, Spec: raw}
	n.byName[name], n.specs[id] = id, spec
	return id, spec, true, nil
}

// inRange reports whether an address is in a network's range.
func inRange(subnet string, addr netip.Addr) bool {
	p, err := netip.ParsePrefix(subnet)
	return err == nil && p.Contains(addr.Unmap())
}

// templateOf reads the Unraid template an item carries; ok is false for an
// item without one, or with one that isn't an Unraid template, which is
// imported from its own fields.
func templateOf(app *capabilities.AppItem) (*ImportedApp, bool) {
	if app == nil || strings.TrimSpace(app.Template) == "" {
		return nil, false
	}
	imported, err := ParseUnraidTemplate([]byte(app.Template))
	if err != nil {
		return nil, false
	}
	return imported, true
}

// volumeAt is the item's volume at a path in the container.
func volumeAt(volumes []capabilities.AppVolume, p string) (capabilities.AppVolume, bool) {
	for _, v := range volumes {
		if v.Path == p {
			return v, true
		}
	}
	return capabilities.AppVolume{}, false
}

// templateSpec makes an app's settings of the template its item carries.
// It answers why the app is left out instead, when it is.
func (n *importNetworks) templateSpec(ctx context.Context, rd store.Reader, req capabilities.ArchiveImport, it capabilities.ArchiveItem, imported *ImportedApp) (AppSpec, string, error) {
	app := it.App
	s := imported.Spec
	s.Name = appName(app.Name)
	var volumes []AppVolume
	names := map[string]bool{}
	data := func(name, at string, readOnly bool) {
		v := AppVolume{Type: VolumeData, Name: volumeName(name, "", names), Path: at, ReadOnly: readOnly}
		names[v.Name] = true
		volumes = append(volumes, v)
	}
	for _, v := range s.Volumes {
		iv, found := volumeAt(app.Volumes, v.Path)
		switch {
		case v.Type == VolumeTmpfs:
			volumes = append(volumes, v)
		case v.Type == VolumeHost && v.ReadOnly && slices.Contains(readOnlyHostFiles, v.Source):
			// The server's time zone, which this server has as well.
			volumes = append(volumes, v)
		case v.Type == VolumeHost && slices.Contains(engineSockets, v.Source) && v.Path == hostSocket:
			// It controlled the old server's engine, as it may this one's:
			// the source's plan says so.
			s.DockerSocket = true
			s.AcceptRisks = appendRisk(s.AcceptRisks, RiskDockerSocket)
		case found && iv.Data != "":
			data(dataName(iv.Data), v.Path, v.ReadOnly)
		case found && iv.Share != "":
			id, ok := req.IDs[iv.Share]
			if !ok {
				return AppSpec{}, "it mounts the share " + iv.Share + ", which isn't imported", nil
			}
			volumes = append(volumes, AppVolume{Type: VolumeShare, Share: id, Path: v.Path, ReadOnly: v.ReadOnly})
		case v.Type == VolumeData:
			// Data the item doesn't carry starts anew, as the plan says.
			data(v.Name, v.Path, v.ReadOnly)
		}
	}
	s.Volumes = volumes
	s.Ports = nil
	switch mode := imported.network; {
	case s.Network.Mode == NetworkHost:
		s.AcceptRisks = appendRisk(s.AcceptRisks, RiskHostNetwork)
	case s.Network.Mode == NetworkNone:
	case strings.HasPrefix(mode, "container:"):
		// Its traffic went through the other container, such as a VPN's,
		// which it can't here: it waits, reached by no port, for someone
		// to look at it before it starts on the bridge.
		s.Stopped = true
	case s.Network.Mode == NetworkCustom:
		id, net, ok, err := n.attach(ctx, rd, req.Scope, mode, s.Network.IPv4)
		if err != nil {
			return AppSpec{}, "", err
		}
		if !ok {
			// Without a LAN network here it waits, stopped on the bridge
			// and reached by no port, until someone puts it on one.
			s.Network = AppNetwork{Mode: NetworkBridge, DNS: s.Network.DNS, ExtraHosts: s.Network.ExtraHosts}
			s.Stopped = true
			break
		}
		s.Network.Network = id
		// The engine gives an address of the network's range alone, and a
		// bridge made here picks its own.
		if a, err := netip.ParseAddr(s.Network.IPv4); err != nil || !a.Is4() || !inRange(net.Subnet, a) {
			s.Network.IPv4 = ""
		}
		if a, err := netip.ParseAddr(s.Network.IPv6); err != nil || !net.IPv6 || !inRange(net.Subnet6, a) {
			s.Network.IPv6 = ""
		}
		if net.Driver == "bridge" {
			// A bridge of its own maps ports as the default one does, and
			// apps on it find each other by the names they had.
			s.Ports = slices.Clone(imported.ports)
		}
		if imported.name != s.Name && hostnamePattern.MatchString(imported.name) {
			s.Network.Aliases = append(s.Network.Aliases, imported.name)
		}
	default:
		s.Ports = slices.Clone(imported.ports)
	}
	if s.Network.Mode != NetworkCustom {
		// A fixed address is one of a network of the app's own.
		s.Network.IPv4, s.Network.IPv6 = "", ""
	}
	s.Ports = onePerPort(s.Ports)
	// The template carries no values of its masked variables: the source
	// gives them as the app's secrets, and a variable it gives none for
	// is left out rather than named without a value.
	given := map[string]string{}
	if v, ok := req.Secret(it.Key, "spec.secretEnv"); ok {
		given = parseSecretEnv(v)
	}
	s.SecretEnvNames = slices.DeleteFunc(s.SecretEnvNames, func(name string) bool { _, ok := given[name]; return !ok })
	if len(s.SecretEnvNames) == 0 {
		s.SecretEnvNames = nil
	}
	sanitizeTemplateSpec(&s)
	if s.Privileged || slices.ContainsFunc(s.CapAdd, func(c string) bool { return slices.Contains(riskyCapabilities, strings.TrimPrefix(c, "CAP_")) }) {
		s.AcceptRisks = appendRisk(s.AcceptRisks, RiskPrivileged)
	}
	return s, "", nil
}

func appendRisk(risks []string, risk string) []string {
	if slices.Contains(risks, risk) {
		return risks
	}
	return append(risks, risk)
}

// onePerPort keeps the first of the ports a template maps twice on the
// server, which an app can't.
func onePerPort(ports []AppPort) []AppPort {
	var out []AppPort
	seen := map[string]bool{}
	for _, p := range ports {
		key := fmt.Sprintf("%d/%s", p.Host, p.Protocol)
		if seen[key] || len(out) == 64 {
			continue
		}
		seen[key] = true
		out = append(out, p)
	}
	return out
}

// sanitizeTemplateSpec leaves out what a template sets that apps here
// can't take, so one odd setting doesn't stop a whole import: devices
// apps may not use, labels Racksail keeps for itself, names and paths of
// the wrong shape, and lists past what an app holds.
func sanitizeTemplateSpec(s *AppSpec) {
	s.Devices = slices.DeleteFunc(s.Devices, func(d string) bool { return !devicePattern.MatchString(d) })
	if len(s.Devices) > 16 {
		s.Devices = s.Devices[:16]
	}
	for k := range s.ContainerLabels {
		if !labelKeyPattern.MatchString(k) || strings.HasPrefix(k, "racksail.com/") {
			delete(s.ContainerLabels, k)
		}
	}
	if s.Hostname != "" && !hostnamePattern.MatchString(s.Hostname) {
		s.Hostname = ""
	}
	if s.User != "" && !userPattern.MatchString(s.User) {
		s.User = ""
	}
	if s.WorkingDir != "" && !strings.HasPrefix(s.WorkingDir, "/") {
		s.WorkingDir = ""
	}
	if len(s.Command) > 64 {
		s.Command = nil
	}
	if len(s.CapAdd) > 16 {
		s.CapAdd = s.CapAdd[:16]
	}
	if len(s.SecretEnvNames) > 128 {
		s.SecretEnvNames = s.SecretEnvNames[:128]
	}
	if len(s.Volumes) > 64 {
		s.Volumes = s.Volumes[:64]
	}
	s.Network.DNS = slices.DeleteFunc(s.Network.DNS, func(a string) bool { _, err := netip.ParseAddr(a); return err != nil })
	if len(s.Network.DNS) > 8 {
		s.Network.DNS = s.Network.DNS[:8]
	}
	s.Network.ExtraHosts = slices.DeleteFunc(s.Network.ExtraHosts, func(h string) bool {
		name, addr, ok := strings.Cut(h, ":")
		_, err := netip.ParseAddr(strings.Trim(addr, "[]"))
		return !ok || name == "" || err != nil && addr != "host-gateway"
	})
	if len(s.Network.ExtraHosts) > 32 {
		s.Network.ExtraHosts = s.Network.ExtraHosts[:32]
	}
	if r := &s.Resources; r.MemoryMB > 0 && r.MemoryReservationMB > r.MemoryMB {
		r.MemoryReservationMB = 0
	}
	if h := s.HealthCheck; h != nil && !h.Disabled {
		switch {
		case h.Shell == "" && len(h.Command) == 0:
			s.HealthCheck = nil
		default:
			h.Retries = max(h.Retries, 0)
		}
	}
}

// clash says what an app's name or ports would clash with on the server or
// in the import, which leaves it out rather than stop the import, as two
// old templates of one app, such as a container removed and added again,
// may map the same port.
func (n *importNetworks) clash(ctx context.Context, rd store.Reader, scope store.Scope, id store.ID, s AppSpec) (string, error) {
	if other, ok := n.names[s.Name]; ok {
		return fmt.Sprintf("another app of the import, %s, is called %s here too", other, s.Name), nil
	}
	used := slices.Clone(n.ports)
	if rd != nil {
		if err := checkNamesAndPorts(ctx, rd, id, scope, s.Name, nil, nil); ErrNameClash.Is(err) {
			return "an app or a stack here gives a container the name " + s.Name + " already", nil
		} else if err != nil {
			return "", err
		}
		taken, err := allUsedPorts(ctx, rd, id)
		if err != nil {
			return "", err
		}
		used = append(used, taken...)
	}
	for _, p := range usedPortsOfApp(id, scope, s) {
		for _, u := range used {
			if !p.clashes(u) {
				continue
			}
			if u.scope != scope {
				// Whose app it is isn't the import's to say.
				return fmt.Sprintf("it publishes port %d/%s, which another app here takes", p.port, p.protocol), nil
			}
			return fmt.Sprintf("it publishes port %d/%s, which %s takes here", p.port, p.protocol, u.name), nil
		}
	}
	return "", nil
}

// planned records an app the import makes, and adds the change that makes
// the network it joins ahead of the app's, when the import makes that.
func (n *importNetworks) planned(plan *capabilities.ArchivePlan, key string, id store.ID, scope store.Scope, s AppSpec) {
	if c, ok := n.pending[s.Network.Network]; ok && s.Network.Mode == NetworkCustom {
		plan.Changes = append(plan.Changes, c)
		delete(n.pending, s.Network.Network)
	}
	n.names[s.Name] = key
	n.ports = append(n.ports, usedPortsOfApp(id, scope, s)...)
}
