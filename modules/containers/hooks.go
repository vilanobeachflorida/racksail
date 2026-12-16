package containers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// hookOwner is who the module's hooks are, in previews.
const hookOwner = "module:containers"

// Configuration points other hooks may patch: the engines' settings files
// as Racksail renders them.
var (
	pointDockerDaemon     = hooks.Point("system.docker.daemon")
	pointPodmanContainers = hooks.Point("system.podman.containers")
)

func jsonRaw(v any) (json.RawMessage, error) { return json.Marshal(v) }

// Hooks implements modules.HookProvider: what apps and stacks need from
// other modules goes into the same change set as they do, through the
// capabilities that provide it; the engines' settings files are declared
// for system hooks to patch; networks and the app data location that are
// in use can't be taken away; an account runs containers only on a
// hosting plan that includes them; and what apps and stacks mount of the
// server as it is has to be there.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.setServices(svc)
	if svc != nil && svc.Hooks != nil && svc.Hooks.Registry != nil {
		_ = svc.Hooks.Registry.DeclareConfig(hooks.ConfigService{
			Point:       pointDockerDaemon,
			Description: "Docker Engine's daemon.json as Racksail renders it from the container engine's settings, before it is written.",
			Check:       m.checkDaemonConfig,
			Invariants: []hooks.Invariant{
				hooks.KeepValue("hosts", "Docker Engine listens only on its own socket, which only root reaches"),
				hooks.KeepValue("authorization-plugins", "nothing stands between the panel and the engine"),
			},
		})
		_ = svc.Hooks.Registry.DeclareConfig(hooks.ConfigService{
			Point:       pointPodmanContainers,
			Description: "Podman's containers.conf drop-in as Racksail renders it from the container engine's settings, before it is written.",
			Check:       m.checkPodmanConfig,
		})
	}
	modify := func(kind, op string, fn func(ctx context.Context, c *hooks.Context) error) hooks.Registration {
		return hooks.Registration{
			Point: hooks.KindPoint(kind, op, changeset.StagePlan), Kind: hooks.Modify, Owner: hookOwner,
			Failure: hooks.Block, Deadline: 5 * time.Second, OnModify: fn,
		}
	}
	validate := func(kind, op string, fn func(ctx context.Context, c *hooks.Context) error) hooks.Registration {
		return hooks.Registration{
			Point: hooks.KindPoint(kind, op, changeset.StageValidate), Kind: hooks.Validate, Owner: hookOwner,
			Failure: hooks.Block, Deadline: 5 * time.Second, OnValidate: fn,
		}
	}
	app, stack, network, engine := AppKind.Name(), StackKind.Name(), NetworkKind.Name(), EngineKind.Name()
	return []hooks.Registration{
		modify(app, "create", m.publishApps),
		modify(app, "update", m.publishApps),
		modify(app, "delete", m.releaseOwners),
		modify(app, "roll_back", m.restoreData),
		modify(stack, "create", m.publishStacks),
		modify(stack, "update", m.publishStacks),
		modify(stack, "delete", m.releaseOwners),
		modify(stack, "roll_back", m.restoreData),
		modify(network, "create", m.attachBridges),
		modify(network, "update", m.attachBridges),
		modify(network, "delete", m.releaseBridges),
		modify(engine, "create", m.allocateAppData),
		modify(engine, "update", m.allocateAppData),
		modify(engine, "delete", m.releaseAppData),
		validate(network, "delete", m.networkInUse),
		validate(engine, "delete", m.engineInUse),
		validate(app, "create", m.checkPlan),
		validate(app, "update", m.checkPlan),
		validate(app, "start", m.checkPlan),
		validate(stack, "create", m.checkPlan),
		validate(stack, "update", m.checkPlan),
		validate(stack, "start", m.checkPlan),
		validate(app, "create", m.checkHostPaths),
		validate(app, "update", m.checkHostPaths),
		validate(app, "start", m.checkHostPaths),
		validate(stack, "create", m.checkHostPaths),
		validate(stack, "update", m.checkHostPaths),
		validate(stack, "start", m.checkHostPaths),
	}
}

// checkDaemonConfig has Docker Engine read a patched daemon.json as it
// would when it starts (dockerd --validate), so a patch it would refuse is
// thrown away before anything is written. Until Docker Engine is
// installed, which happens when the first app needs it, only the shape of
// the document is checked; EnsureEngine has it read the settings again
// before it writes them, and puts the settings before back when Docker
// Engine doesn't come back with them.
func (m *Module) checkDaemonConfig(ctx context.Context, doc map[string]any) error {
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	for _, key := range []string{"log-driver", "data-root", "storage-driver", "default-runtime"} {
		if v, ok := doc[key]; ok {
			if _, isString := v.(string); !isString {
				return fmt.Errorf("%s must be a string", key)
			}
		}
	}
	if opts, ok := doc["log-opts"]; ok {
		if _, isMap := opts.(map[string]any); !isMap {
			return fmt.Errorf("log-opts must be a mapping")
		}
	}
	// The agent refuses what keeps Docker Engine from being Racksail's;
	// saying so here refuses a patch before anything is planned.
	if err := checkDockerSettings(raw); err != nil {
		return err
	}
	return m.engineReads(ctx, system.RuntimeDocker, append(raw, '\n'))
}

// checkPodmanConfig has Podman read a patched containers.conf drop-in.
func (m *Module) checkPodmanConfig(ctx context.Context, doc map[string]any) error {
	raw, err := renderPodmanConfig(doc)
	if err != nil {
		return err
	}
	if err := checkPodmanSettings(raw); err != nil {
		return err
	}
	return m.engineReads(ctx, system.RuntimePodman, raw)
}

// engineReads has an engine that is installed read settings, and says why
// it refuses them.
func (m *Module) engineReads(ctx context.Context, runtime string, config []byte) error {
	svc := m.services()
	if svc == nil || svc.Agent == nil {
		return nil
	}
	check, err := CheckEngineSettings.Call(ctx, svc.Agent, SettingsInput{Runtime: runtime, Config: config}, agent.CallOptions{})
	if err != nil {
		return err
	}
	if check.Problem != "" {
		return ErrSettingsRefused.New("engine", runtimeName(runtime), "reason", check.Problem)
	}
	return nil
}

// ownerOf is the change's resource as a capability's owner.
func ownerOf(ch changeset.ResourceChange) capabilities.Owner {
	return capabilities.Owner{ID: ch.ID, Kind: ch.Kind, Scope: ch.Scope}
}

// appPublications are the web interfaces of an app to serve through the
// edge.
func appPublications(s AppSpec) []capabilities.EdgePublication {
	w := s.Web
	if w == nil || !w.Publish || s.Network.Mode == NetworkNone {
		return nil
	}
	port := w.LocalPort
	if s.Network.Mode == NetworkHost {
		port = w.Port
	}
	return []capabilities.EdgePublication{publication("web", w.Host, port, w.Scheme, w.Access, w.HealthPath)}
}

// publication serves a web interface through the edge, and all of it: the
// path its pages start at is where people open it, while what those pages
// load may be anywhere on the host.
func publication(name, host string, port uint16, scheme, access, health string) capabilities.EdgePublication {
	p := capabilities.EdgePublication{
		Name: name, Host: host, Access: capabilities.EdgeAccess(access), HealthPath: health,
		Upstream: capabilities.EdgeUpstream{Network: "tcp", Address: fmt.Sprintf("127.0.0.1:%d", port), TLS: scheme == "https"},
	}
	if p.Access == "" {
		p.Access = capabilities.EdgePublic
	}
	return p
}

// stackPublications are the web interfaces of a stack's services.
func stackPublications(s StackSpec) []capabilities.EdgePublication {
	p, _ := ParseCompose([]byte(s.Compose), stackVars(s))
	var out []capabilities.EdgePublication
	for _, w := range s.Web {
		if port := webPort(p, w); w.Publish && port != 0 {
			out = append(out, publication(publicationName(w.Service), w.Host, port, w.Scheme, w.Access, w.HealthPath))
		}
	}
	return out
}

// prefixes reads the networks a port is opened for.
func prefixes(from []string) []netip.Prefix {
	var out []netip.Prefix
	for _, f := range from {
		if p, err := netip.ParsePrefix(f); err == nil {
			out = append(out, p.Masked())
		} else if a, err := netip.ParseAddr(f); err == nil {
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
		}
	}
	return out
}

// appOpenings are the firewall openings of an app's open ports.
func appOpenings(s AppSpec) []capabilities.FirewallOpening {
	var out []capabilities.FirewallOpening
	for _, p := range s.Ports {
		if !p.Open {
			continue
		}
		o := capabilities.FirewallOpening{
			Name: fmt.Sprintf("%s-%d-%s", s.Name, p.Host, p.Protocol), Protocol: p.Protocol, Port: p.Host, From: prefixes(p.From),
			Description: fmt.Sprintf("Port %d/%s of the app %s", p.Host, p.Protocol, s.Name),
		}
		if a, err := netip.ParseAddr(p.Address); err == nil && !a.IsUnspecified() {
			o.To = []netip.Addr{a}
		}
		out = append(out, o)
	}
	return out
}

// stackOpenings are the firewall openings of a stack's open ports.
func stackOpenings(s StackSpec) []capabilities.FirewallOpening {
	var out []capabilities.FirewallOpening
	for _, o := range s.Openings {
		out = append(out, capabilities.FirewallOpening{
			Name: fmt.Sprintf("%s-%d-%s", s.Name, o.Port, o.Protocol), Protocol: o.Protocol, Port: o.Port, From: prefixes(o.From),
			Description: fmt.Sprintf("Port %d/%s of the stack %s", o.Port, o.Protocol, s.Name),
		})
	}
	return out
}

// publishOwner asks the edge and the firewall for what an owner wants,
// and adds what they answer to the change set. Both are always there: the
// edge is the panel's own and the network module is always on. Should the
// edge not answer, the owner's status says so and the background work
// publishes it once it does.
func (m *Module) publishOwner(ctx context.Context, c *hooks.Context, ch changeset.ResourceChange, pubs []capabilities.EdgePublication, openings []capabilities.FirewallOpening) error {
	svc := m.services()
	if svc == nil {
		return nil
	}
	rd, _ := store.ReaderFrom(ctx)
	owner := ownerOf(ch)
	if edge, err := capabilities.Edge.Get(svc.Capabilities); err == nil && (len(pubs) > 0 || ch.Op == changeset.OpUpdate) {
		plan, err := edge.Publish(ctx, rd, capabilities.PublishRequest{Owner: owner, Publications: pubs})
		if err != nil {
			return err
		}
		if err := capabilities.Contribute(c.ChangeSet, plan.Changes); err != nil {
			return err
		}
	}
	if fw, err := capabilities.Firewall.Get(svc.Capabilities); err == nil && (len(openings) > 0 || ch.Op == changeset.OpUpdate) {
		changes, err := fw.Open(ctx, rd, capabilities.OpeningsRequest{Owner: owner, Openings: openings})
		if err != nil {
			return err
		}
		if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
			return err
		}
	}
	return nil
}

func (m *Module) publishApps(ctx context.Context, c *hooks.Context) error {
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		var spec AppSpec
		if err := json.Unmarshal(ch.After, &spec); err != nil {
			return err
		}
		if err := m.publishOwner(ctx, c, ch, appPublications(spec), appOpenings(spec)); err != nil {
			return err
		}
		if err := m.provisionDatabases(ctx, c, i); err != nil {
			return err
		}
	}
	return nil
}

func (m *Module) publishStacks(ctx context.Context, c *hooks.Context) error {
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		var spec StackSpec
		if err := json.Unmarshal(ch.After, &spec); err != nil {
			return err
		}
		if err := m.publishOwner(ctx, c, ch, stackPublications(spec), stackOpenings(spec)); err != nil {
			return err
		}
	}
	return nil
}

// releaseOwners takes an app's or a stack's publications and openings
// away with it.
func (m *Module) releaseOwners(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	if svc == nil {
		return nil
	}
	rd, _ := store.ReaderFrom(ctx)
	for _, i := range c.Changes {
		id := c.ChangeSet.Changes[i].ID
		if edge, err := capabilities.Edge.Get(svc.Capabilities); err == nil {
			changes, err := edge.Unpublish(ctx, rd, id)
			if err != nil {
				return err
			}
			if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
				return err
			}
		}
		if fw, err := capabilities.Firewall.Get(svc.Capabilities); err == nil {
			changes, err := fw.Close(ctx, rd, id)
			if err != nil {
				return err
			}
			if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
				return err
			}
		}
		if c.ChangeSet.Changes[i].Kind == AppKind.Name() {
			if err := m.releaseDatabases(ctx, c, id); err != nil {
				return err
			}
		}
		m.updates.remove(id)
		m.autos.forget(id)
		m.republished.forget(id)
	}
	return nil
}

// restoreData puts an app's or a stack's data back as the snapshot before
// its last update has it, when rolling back asks for it.
func (m *Module) restoreData(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	rd, _ := store.ReaderFrom(ctx)
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		var in RollbackInput
		if len(ch.Input) > 0 {
			if err := json.Unmarshal(ch.Input, &in); err != nil {
				return err
			}
		}
		if !in.RestoreData {
			continue
		}
		if svc == nil {
			return errNoServices
		}
		snaps, err := capabilities.Snapshots.Get(svc.Capabilities)
		if err != nil {
			return err
		}
		points, err := snaps.Snapshots(ctx, rd, ch.ID)
		if err != nil {
			return err
		}
		found := ""
		for _, p := range points {
			if strings.HasPrefix(p.Reason, "Before updating") {
				found = p.ID
				break
			}
		}
		if found == "" {
			return ErrNoSnapshot.New("name", resourceName(ch))
		}
		changes, err := snaps.Restore(ctx, rd, found)
		if err != nil {
			return err
		}
		if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
			return err
		}
	}
	return nil
}

// resourceName is the name in an app's or a stack's spec.
func resourceName(ch changeset.ResourceChange) string {
	var named struct {
		Name string `json:"name"`
	}
	spec := ch.After
	if len(spec) == 0 {
		spec = ch.Before
	}
	_ = json.Unmarshal(spec, &named)
	if named.Name == "" {
		return string(ch.ID)
	}
	return named.Name
}

// attachBridges puts a LAN network on the server's LAN bridge, when it has
// one, so the bridge stays while the network uses it. Without one, the
// network sits on the main interface and no bridge is made for it, since
// making one moves the server's own address.
func (m *Module) attachBridges(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	if svc == nil {
		return nil
	}
	b, err := capabilities.Bridges.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	rd, _ := store.ReaderFrom(ctx)
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		var spec NetworkSpec
		if err := json.Unmarshal(ch.After, &spec); err != nil {
			return err
		}
		if spec.Driver == "" || spec.Driver == "bridge" || spec.Parent != "" {
			continue
		}
		bridges, err := b.Bridges(ctx, rd)
		if err != nil {
			return err
		}
		lan := false
		for _, br := range bridges {
			lan = lan || br.Mode == capabilities.BridgeLAN
		}
		if !lan {
			continue
		}
		plan, err := b.Ensure(ctx, rd, capabilities.BridgeRequest{Owner: ownerOf(ch), Mode: capabilities.BridgeLAN, IPv6: spec.IPv6})
		if err != nil {
			return err
		}
		if err := capabilities.Contribute(c.ChangeSet, plan.Changes); err != nil {
			return err
		}
	}
	return nil
}

// releaseBridges takes a deleted network off its bridge.
func (m *Module) releaseBridges(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	if svc == nil {
		return nil
	}
	b, err := capabilities.Bridges.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	rd, _ := store.ReaderFrom(ctx)
	for _, i := range c.Changes {
		changes, err := b.Release(ctx, rd, c.ChangeSet.Changes[i].ID)
		if err != nil {
			return err
		}
		if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
			return err
		}
	}
	return nil
}

// allocateAppData makes the volume the server's apps keep their data in,
// in the pool the engine's settings name, and fills in where it is.
func (m *Module) allocateAppData(ctx context.Context, c *hooks.Context) error {
	rd, _ := store.ReaderFrom(ctx)
	for _, i := range c.Changes {
		ch := &c.ChangeSet.Changes[i]
		var spec EngineSpec
		if err := json.Unmarshal(ch.After, &spec); err != nil {
			return err
		}
		var before EngineSpec
		if len(ch.Before) > 0 {
			_ = json.Unmarshal(ch.Before, &before)
		}
		path := ""
		if spec.DataPool.Valid() {
			svc := m.services()
			if svc == nil {
				return errNoServices
			}
			storage, err := capabilities.Storage.Get(svc.Capabilities)
			if err != nil {
				return err
			}
			plan, err := storage.Allocate(ctx, rd, capabilities.VolumeRequest{
				Owner: ownerOf(*ch), Name: "appdata", Purpose: capabilities.VolumeApp, Pool: spec.DataPool,
				QuotaBytes: int64(spec.DataQuotaGB) << 30,
			})
			if err != nil {
				return err
			}
			if err := capabilities.Contribute(c.ChangeSet, plan.Changes); err != nil {
				return err
			}
			path = plan.Volume.Path
		} else if before.DataPool.Valid() {
			if svc := m.services(); svc != nil {
				if storage, err := capabilities.Storage.Get(svc.Capabilities); err == nil {
					changes, err := storage.Release(ctx, rd, ch.ID, false)
					if err != nil {
						return err
					}
					if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
						return err
					}
				}
			}
		}
		if spec.DataPath == path {
			continue
		}
		spec.DataPath = path
		after, err := json.Marshal(spec)
		if err != nil {
			return err
		}
		// The rest of the change set reads the settings as written.
		ch = &c.ChangeSet.Changes[i]
		ch.After = after
	}
	return nil
}

// releaseAppData gives the app data volume back once the settings go.
func (m *Module) releaseAppData(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	if svc == nil {
		return nil
	}
	storage, err := capabilities.Storage.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	rd, _ := store.ReaderFrom(ctx)
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		var spec EngineSpec
		if len(ch.Before) > 0 {
			_ = json.Unmarshal(ch.Before, &spec)
		}
		if !spec.DataPool.Valid() {
			continue
		}
		changes, err := storage.Release(ctx, rd, ch.ID, false)
		if err != nil {
			return err
		}
		if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
			return err
		}
	}
	return nil
}

// networkInUse refuses deleting a network apps or stacks still join,
// unless they go in the same change set.
func (m *Module) networkInUse(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok || c.Change == nil {
		return nil
	}
	var spec NetworkSpec
	_ = json.Unmarshal(c.Change.Before, &spec)
	scope := c.Change.Scope
	apps, err := listAll(ctx, rd, AppKind, store.Query{Scope: &scope})
	if err != nil {
		return err
	}
	var users []string
	for _, a := range apps {
		if !a.Deleted() && a.Spec.Network.Mode == NetworkCustom && a.Spec.Network.Network == c.Change.ID {
			users = append(users, a.Spec.Name)
		}
	}
	stacks, err := listAll(ctx, rd, StackKind, store.Query{Scope: &scope})
	if err != nil {
		return err
	}
	for _, s := range stacks {
		if s.Deleted() {
			continue
		}
		if p, err := ParseCompose([]byte(s.Spec.Compose), stackVars(s.Spec)); err == nil {
			for _, n := range p.Networks {
				if n.External == spec.Name {
					users = append(users, s.Spec.Name)
				}
			}
		}
	}
	if len(users) > 0 {
		return ErrNetworkInUse.New("network", spec.Name, "users", strings.Join(users, ", "))
	}
	return nil
}

// engineInUse refuses deleting the engine's settings while what they set
// is in use: the server's apps, stacks and networks run in Podman, which
// going back to the defaults would move to Docker Engine, or apps keep
// their data in the volume the settings made.
func (m *Module) engineInUse(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok || c.Change == nil {
		return nil
	}
	var spec EngineSpec
	_ = json.Unmarshal(c.Change.Before, &spec)
	applyEngineDefaults(&spec)
	if spec.Runtime != system.RuntimeDocker {
		used, err := serverInUse(ctx, rd)
		if err != nil {
			return err
		}
		if used {
			return ErrRuntimeInUse.New("runtime", runtimeName(spec.Runtime))
		}
	}
	if spec.DataPath == "" {
		return nil
	}
	server := store.ServerScope()
	apps, err := listAll(ctx, rd, AppKind, store.Query{Scope: &server})
	if err != nil {
		return err
	}
	for _, a := range apps {
		if !a.Deleted() && under(a.Spec.DataDir, spec.DataPath) {
			return ErrDataPathInUse.New("path", spec.DataPath)
		}
	}
	stacks, err := listAll(ctx, rd, StackKind, store.Query{Scope: &server})
	if err != nil {
		return err
	}
	for _, s := range stacks {
		if !s.Deleted() && under(s.Spec.DataDir, spec.DataPath) {
			return ErrDataPathInUse.New("path", spec.DataPath)
		}
	}
	return nil
}
