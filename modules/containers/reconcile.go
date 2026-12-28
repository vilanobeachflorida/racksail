package containers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// runPlan runs a plan's steps and sets the phase and the Ready condition
// from how it went, as reconcile.ApplySteps does, returning what the steps
// answered so the status can say what the engine reported.
func runPlan(ctx context.Context, generation int64, plan reconcile.Plan, ex reconcile.Executor, status *store.Status, now time.Time) ([]agent.StepResult, error) {
	results, err := ex.Run(ctx, plan.Steps)
	status.ObservedGeneration = generation
	if err != nil {
		e := i18n.From(err)
		status.Phase = store.PhaseFailed
		status.Message, status.Code, status.Params = e.Message, e.Code, e.Params
		status.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "ApplyFailed", Message: e.Message, Code: e.Code, Params: e.Params, ObservedGeneration: generation}, now)
		return results, err
	}
	status.Phase = store.PhaseReady
	status.Message, status.Code, status.Params = "", "", nil
	status.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionTrue, Reason: "Applied", ObservedGeneration: generation}, now)
	return results, nil
}

// degradeUnhealthy says, of a status whose settings were applied, that
// the resource is degraded while one of the containers that should run
// fails its health check. What reads the phase then sees that it doesn't
// work, as an installation's resource check does long after the install;
// the watch has the owner reconciled again as soon as a check starts or
// stops failing.
func degradeUnhealthy(status *store.Status, running bool, containers ...*ContainerState) {
	if !running || status.Phase != store.PhaseReady {
		return
	}
	for _, c := range containers {
		if c != nil && c.Health == "unhealthy" {
			e := i18n.From(ErrUnhealthy.New("container", c.Name))
			status.Phase, status.Message, status.Code, status.Params = store.PhaseDegraded, e.Message, e.Code, e.Params
			return
		}
	}
}

// outputsOf decodes what the steps of one operation answered.
func outputsOf[T any](results []agent.StepResult, op string) []T {
	var out []T
	for _, r := range results {
		if r.Step.Op != op {
			continue
		}
		var v T
		if err := json.Unmarshal(r.Output, &v); err == nil {
			out = append(out, v)
		}
	}
	return out
}

// inputOf decodes the input of a plan's step.
func inputOf[T any](s agent.Step) (T, bool) {
	var v T
	if typed, ok := s.Input.(T); ok {
		return typed, true
	}
	raw, err := json.Marshal(s.Input)
	if err != nil || json.Unmarshal(raw, &v) != nil {
		return v, false
	}
	return v, true
}

// engineSetup is the EnsureEngine step of an engine, with the settings
// files system hooks patched: system.docker.daemon for Docker Engine's
// daemon.json and system.podman.containers for Podman's containers.conf.
func (m *Module) engineSetup(ctx context.Context, rd store.Reader, e system.EngineRef, settings *store.Object[EngineSpec, EngineStatus]) (EnsureEngineInput, error) {
	in, _, err := m.engineSetupEffects(ctx, rd, e, settings)
	return in, err
}

// daemonNeeds finds what daemon.json needs beyond the engine's settings:
// IPv6, when the default network or one of the server's networks or
// stacks has it, and the version of Docker Engine the engine's status
// last saw.
func daemonNeeds(ctx context.Context, rd store.Reader, settings *store.Object[EngineSpec, EngineStatus]) (DaemonNeeds, error) {
	needs := DaemonNeeds{IPv6: settings.Spec.IPv6}
	if settings.Status.Runtime == system.RuntimeDocker {
		needs.Version = settings.Status.Version
	}
	if needs.IPv6 {
		return needs, nil
	}
	server := store.ServerScope()
	nets, err := listAll(ctx, rd, NetworkKind, store.Query{Scope: &server})
	if err != nil {
		return needs, err
	}
	for _, n := range nets {
		if !n.Deleted() && n.Spec.IPv6 {
			needs.IPv6 = true
			return needs, nil
		}
	}
	stacks, err := listAll(ctx, rd, StackKind, store.Query{Scope: &server})
	if err != nil {
		return needs, err
	}
	for _, st := range stacks {
		if st.Deleted() {
			continue
		}
		p, err := ParseCompose([]byte(st.Spec.Compose), stackVars(st.Spec))
		if err != nil {
			continue
		}
		for _, n := range p.Networks {
			if n.IPv6 && n.External == "" {
				needs.IPv6 = true
				return needs, nil
			}
		}
	}
	return needs, nil
}

func (m *Module) engineSetupEffects(ctx context.Context, rd store.Reader, e system.EngineRef, settings *store.Object[EngineSpec, EngineStatus]) (EnsureEngineInput, []system.Effect, error) {
	needs := DaemonNeeds{}
	if e.Runtime == system.RuntimeDocker && rd != nil {
		var err error
		if needs, err = daemonNeeds(ctx, rd, settings); err != nil {
			return EnsureEngineInput{}, nil, err
		}
	}
	s := settings.Spec
	in := engineSetup(e, s, needs)
	svc := m.services()
	if svc == nil || svc.Hooks == nil || svc.Hooks.Registry == nil {
		return in, nil, nil
	}
	if e.Runtime == system.RuntimeDocker {
		var doc map[string]any
		if err := json.Unmarshal(in.Config, &doc); err != nil {
			return in, nil, err
		}
		res, err := svc.Hooks.PatchConfig(ctx, "docker", "daemon", doc)
		if err != nil {
			return in, nil, err
		}
		raw, err := json.MarshalIndent(res.Config, "", "  ")
		if err != nil {
			return in, nil, err
		}
		in.Config = append(raw, '\n')
		return in, res.Effects(dockerConfigFile), nil
	}
	res, err := svc.Hooks.PatchConfig(ctx, "podman", "containers", podmanConfigDoc(s))
	if err != nil {
		return in, nil, err
	}
	config, err := renderPodmanConfig(res.Config)
	if err != nil {
		return in, nil, err
	}
	in.Config = config
	return in, res.Effects(podmanConfigFile), nil
}

// podmanConfigDoc is Podman's containers.conf drop-in as a document system
// hooks patch.
func podmanConfigDoc(s EngineSpec) map[string]any {
	applyEngineDefaults(&s)
	return map[string]any{
		"containers": map[string]any{"log_size_max": int64(s.LogMaxSizeMB) << 20},
		"engine":     map[string]any{"events_logger": "journald"},
	}
}

// renderPodmanConfig writes the drop-in as TOML, its keys not indented, as
// Podman's own files are.
func renderPodmanConfig(doc map[string]any) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("# Written by Racksail from the container engine's settings; changes here are replaced.\n")
	enc := toml.NewEncoder(&b)
	enc.Indent = ""
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// sharePaths finds where the shares an owner's volumes mount are: where
// the storage module made them, or, while it is off, where they were the
// last time the volumes were mounted.
func (m *Module) sharePaths(ctx context.Context, rd store.Reader, volumes []AppVolume, recorded []VolumeState) map[store.ID]string {
	out := map[store.ID]string{}
	var storage capabilities.StorageAllocation
	if svc := m.services(); svc != nil {
		if s, err := capabilities.Storage.Get(svc.Capabilities); err == nil {
			storage = s
		}
	}
	for _, v := range volumes {
		if v.Type != VolumeShare {
			continue
		}
		if storage != nil {
			if vols, err := storage.Volumes(ctx, rd, v.Share); err == nil && len(vols) > 0 {
				out[v.Share] = vols[0].Path
				continue
			}
		}
		for _, r := range recorded {
			if r.Name != v.Path || r.Path == "" {
				continue
			}
			if r.Folder == "" {
				out[v.Share] = r.Path
			} else if share, ok := strings.CutSuffix(r.Path, "/"+r.Folder); ok {
				out[v.Share] = share
			}
		}
	}
	return out
}

// lanParent is the interface a LAN network sits on: the one its settings
// name, the server's LAN bridge, or the interface of its main address.
func (m *Module) lanParent(ctx context.Context, rd store.Reader, owner store.ID, explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	if svc := m.services(); svc != nil {
		if b, err := capabilities.Bridges.Get(svc.Capabilities); err == nil {
			if bridges, err := b.Bridges(ctx, rd); err == nil {
				for _, br := range bridges {
					if br.Mode == capabilities.BridgeLAN && slices.Contains(br.Users, owner) {
						return br.Name, nil
					}
				}
				for _, br := range bridges {
					if br.Mode == capabilities.BridgeLAN {
						return br.Name, nil
					}
				}
			}
		}
		if a, err := capabilities.Addresses.Get(svc.Capabilities); err == nil {
			if addrs, err := a.Addresses(ctx, rd, capabilities.AddressFilter{Role: capabilities.AddressShared, Family: 4}); err == nil {
				for _, addr := range addrs {
					if addr.Interface != "" {
						return addr.Interface, nil
					}
				}
			}
		}
	}
	return "", ErrNoParent.New()
}

// networkStep makes a container network in its engine.
func (m *Module) networkStep(ctx context.Context, rd store.Reader, n *store.Object[NetworkSpec, NetworkStatus], e system.EngineRef) (agent.Step, string, error) {
	parent := ""
	if n.Spec.Driver != "" && n.Spec.Driver != "bridge" {
		p, err := m.lanParent(ctx, rd, n.ID, n.Spec.Parent)
		if err != nil {
			return agent.Step{}, "", err
		}
		parent = p
	}
	spec := networkSpec(n.Spec, parent, n.Spec.Name)
	spec.Labels = map[string]string{system.LabelOwner: string(n.ID)}
	return EnsureNetwork.Titled("Make the network "+n.Spec.Name, NetworkInput{Engine: e, Name: spec.Name, Network: spec}), parent, nil
}

// appNetwork is the network an app's container joins, with the steps that
// make it.
func (m *Module) appNetwork(ctx context.Context, rd store.Reader, n AppNetwork, e system.EngineRef, settings EngineSpec) (string, []agent.Step, error) {
	switch n.Mode {
	case NetworkHost:
		return "host", nil, nil
	case NetworkNone:
		return "none", nil, nil
	case NetworkCustom:
		net, err := NetworkKind.Get(ctx, rd, n.Network)
		if err != nil {
			return "", nil, ErrNetworkMissing.New("network", string(n.Network))
		}
		step, _, err := m.networkStep(ctx, rd, net, e)
		if err != nil {
			return "", nil, err
		}
		return net.Spec.Name, []agent.Step{step}, nil
	}
	spec := defaultNetworkSpec(e, settings)
	return defaultNetworkName, []agent.Step{EnsureNetwork.Titled("Make the default network", NetworkInput{Engine: e, Name: spec.Name, Network: spec})}, nil
}

// rootAllows refuses a container of the server's engine that could take
// the server over while root on the server hasn't allowed such containers,
// before anything runs, as the agent refuses it whoever asks.
func rootAllows(facts system.MachineFacts, e system.EngineRef, spec system.ContainerSpec) error {
	if e.Rootless() || facts.PrivilegedContainers {
		return nil
	}
	if what := spec.TakesServer(); what != "" {
		return agent.ErrTakesServer.New("name", spec.Name, "what", what, "marker", system.PrivilegedContainersMarker)
	}
	return nil
}

// secretOf resolves one of a resource's secrets.
func secretOf(ctx context.Context, req reconcile.Request, ref string) (string, error) {
	if ref == "" || req.Secrets == nil {
		return "", nil
	}
	value, err := req.Secrets.Get(ctx, secrets.Ref(ref))
	if err != nil {
		return "", err
	}
	return string(value), nil
}

// registryAuth resolves how to sign in to a private registry.
func registryAuth(ctx context.Context, req reconcile.Request, r *RegistryLogin) (*system.RegistryAuth, error) {
	if r == nil {
		return nil, nil
	}
	password, err := secretOf(ctx, req, r.Password)
	if err != nil {
		return nil, err
	}
	return &system.RegistryAuth{Server: r.Server, Username: r.Username, Password: password}, nil
}

// defaultParents are the directories that hold owners' data directories
// by default, which go when the last one in them does.
func defaultParent(ctx context.Context, rd store.Reader, scope store.Scope, dataDir string) string {
	parent := path.Dir(dataDir)
	if scope.Level == store.ScopeAccount {
		if slug, err := accountSlug(ctx, rd, scope); err == nil && parent == path.Join(system.AccountDir(slug), accountAppsDir) {
			return parent
		}
		return ""
	}
	if parent == serverAppsDir {
		return parent
	}
	if eng, err := engineSettings(ctx, rd); err == nil && eng.Spec.DataPath != "" && parent == eng.Spec.DataPath {
		return ""
	}
	return ""
}

// teardownSteps tidy up after an owner's last container in an engine
// goes: its data directories' parent, the default network, and the engine
// itself, each only when nothing else uses it.
func teardownSteps(ctx context.Context, rd store.Reader, scope store.Scope, e system.EngineRef, dataDir string) []agent.Step {
	var steps []agent.Step
	if parent := defaultParent(ctx, rd, scope, dataDir); parent != "" {
		steps = append(steps, RemoveEmptyDir.Titled("Remove "+parent+" once it is empty", DirInput{Path: parent}))
	}
	steps = append(steps, RemoveNetwork.Titled("Remove the default network once nothing uses it", RemoveNetworkInput{Engine: e, Name: defaultNetworkName, IfUnused: true}))
	if e.Rootless() {
		steps = append(steps, RemoveEngine.Titled("Remove "+engineName(e)+" once it runs nothing", EngineInput{Engine: e, IfUnused: true}))
	} else {
		steps = append(steps, StopEngine.Titled("Stop "+engineName(e)+" once it runs nothing", EngineInput{Engine: e, IfUnused: true}))
	}
	return steps
}

// containerState is a container as a status shows it.
func containerState(c system.ContainerInfo) *ContainerState {
	if c.Name == "" && c.ID == "" {
		return nil
	}
	s := &ContainerState{Name: c.Name, ID: c.ID, State: c.State, Health: c.Health, ExitCode: c.ExitCode, RestartCount: c.RestartCount, Ports: c.Ports}
	if !c.StartedAt.IsZero() {
		t := c.StartedAt
		s.StartedAt = &t
	}
	for name, ep := range c.Networks {
		if s.Addresses == nil {
			s.Addresses = map[string]string{}
		}
		addr := ep.IPv4
		if addr == "" {
			addr = ep.IPv6
		}
		s.Addresses[name] = addr
	}
	return s
}

// trackImage records the image a container runs, by every digest it is
// known by, keeping what it ran before to roll back to. The image moved
// when none of them is the one it ran.
func trackImage(img ImageState, ref string, digests []string, id string, keep, refresh int, now time.Time) ImageState {
	digest := ""
	if len(digests) > 0 {
		digest = digests[0]
	}
	if slices.Contains(digests, img.Digest) {
		digest = img.Digest
	}
	if digest != "" && img.Digest != "" && digest != img.Digest {
		prev := []string{img.Digest}
		for _, d := range img.Previous {
			if d != digest && !slices.Contains(prev, d) {
				prev = append(prev, d)
			}
		}
		if keep <= 0 {
			keep = 2
		}
		if len(prev) > keep {
			prev = prev[:keep]
		}
		img.Previous = prev
		img.UpdatedAt = &now
	}
	if digest != "" {
		img.Digest, img.Digests = digest, slices.Clone(digests)
	}
	img.Reference, img.ID, img.Refresh = ref, id, refresh
	return img
}

// digestsOf are the digests the image a container runs is known by, the
// one it was asked for first, for an agent that says only that.
func digestsOf(cr ContainerResult) []string {
	if len(cr.Digests) > 0 || cr.Digest == "" {
		return cr.Digests
	}
	return []string{cr.Digest}
}

// known are the digests an image a status names is known by.
func (i ImageState) known() []string {
	if len(i.Digests) > 0 {
		return i.Digests
	}
	if i.Digest != "" {
		return []string{i.Digest}
	}
	return nil
}

// newer reports whether a digest a check found is an image other than the
// one known by these.
func newer(latest string, known []string) bool {
	return latest != "" && len(known) > 0 && !slices.Contains(known, latest)
}

// appReconciler runs an app's container.
type appReconciler struct{ m *Module }

// waitSeconds is how long applying an app waits for its container to run.
const waitSeconds = 60

// appWait is how long applying an app waits for its container: a minute,
// or for an app with a health check of its own, as long as the engine
// takes at most to find whether the check passes, up to the most a step
// waits. A slow app is then ready once it answers its own check, rather
// than while it is still starting.
func appWait(h *AppHealthCheck) int {
	c := healthOf(h)
	if c == nil || h.Disabled {
		return waitSeconds
	}
	decided := c.StartPeriod + time.Duration(c.Retries+1)*(c.Interval+c.Timeout)
	return min(max(waitSeconds, int(decided/time.Second)), maxWaitSeconds)
}

func (r *appReconciler) Plan(ctx context.Context, obj *store.Object[AppSpec, AppStatus], req reconcile.Request) (reconcile.Plan, error) {
	rd := req.Read
	eng, err := engineOf(ctx, rd, obj.Scope)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if obj.Deleted() {
		eng = ranIn(obj.Status.Engine, eng)
		steps := []agent.Step{RemoveContainer.Titled("Remove the container of "+obj.Spec.Name, ContainerInput{Engine: eng, Name: obj.Spec.Name})}
		if obj.Spec.DataDir != "" && removableDataDir(ctx, rd, obj.Scope, obj.ID, obj.Spec.DataDir) {
			steps = append(steps, agent.RemovePath.Titled("Remove the data of "+obj.Spec.Name, agent.RemovePathInput{Path: obj.Spec.DataDir, Recursive: true}))
		}
		give, err := giveDNSPortBack(ctx, rd, obj.ID, obj.Status.Container)
		if err != nil {
			return reconcile.Plan{}, err
		}
		steps = append(steps, give...)
		return reconcile.Plan{Steps: append(steps, teardownSteps(ctx, rd, obj.Scope, eng, obj.Spec.DataDir)...)}, nil
	}
	settings, err := engineSettings(ctx, rd)
	if err != nil {
		return reconcile.Plan{}, err
	}
	var plan reconcile.Plan
	install, err := installSteps(ctx, rd, eng)
	if err != nil {
		return reconcile.Plan{}, err
	}
	plan.Steps = append(plan.Steps, install...)
	setup, effects, err := r.m.engineSetupEffects(ctx, rd, eng, settings)
	if err != nil {
		return reconcile.Plan{}, err
	}
	plan.Steps = append(plan.Steps, EnsureEngine.Titled("Start "+engineName(eng), setup))
	plan.Effects = append(plan.Effects, effects...)
	network, netSteps, err := r.m.appNetwork(ctx, rd, obj.Spec.Network, eng, settings.Spec)
	if err != nil {
		return reconcile.Plan{}, err
	}
	plan.Steps = append(plan.Steps, netSteps...)
	var dirs []string
	for _, v := range obj.Spec.Volumes {
		if v.Type == VolumeData {
			dirs = append(dirs, path.Join(obj.Spec.DataDir, v.Name))
		}
	}
	if len(dirs) > 0 {
		plan.Steps = append(plan.Steps, dataDirSteps(eng, settings.Spec, obj.Spec.DataDir, dirs)...)
	}
	secretText, err := secretOf(ctx, req, obj.Spec.SecretEnv)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if name := unsetSecret(req, obj.Spec.SecretEnvNames, parseSecretEnv(secretText)); name != "" {
		return reconcile.Plan{}, ErrSecretUnset.New("name", name)
	}
	auth, err := registryAuth(ctx, req, obj.Spec.Registry)
	if err != nil {
		return reconcile.Plan{}, err
	}
	shares := r.m.sharePaths(ctx, rd, obj.Spec.Volumes, obj.Status.Volumes)
	spec, err := appContainer(obj.ID, obj.Spec, eng, network, parseSecretEnv(secretText), shares)
	if err != nil {
		return reconcile.Plan{}, err
	}
	dbEnv, err := r.m.databaseConnection(ctx, req, obj.Spec.Name, obj.Spec.Database)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if len(dbEnv) > 0 {
		// The app's own variables go over its database's.
		for _, kv := range spec.Env {
			k, v, _ := strings.Cut(kv, "=")
			dbEnv[k] = v
		}
		spec.Env = envList(dbEnv)
	}
	if err := rootAllows(req.Facts, eng, spec); err != nil {
		return reconcile.Plan{}, err
	}
	for _, v := range obj.Spec.Volumes {
		if v.Type == VolumeShare && v.Folder != "" {
			plan.Steps = append(plan.Steps, MakeShareFolder.Titled("Make "+v.Folder+" in the share", ShareFolderInput{Share: shares[v.Share], Folder: v.Folder}))
		}
	}
	waits, err := r.m.awaitsData(ctx, rd, obj.ID)
	if err != nil {
		return reconcile.Plan{}, err
	}
	pull := obj.Spec.Refresh != obj.Status.Image.Refresh
	answersDNS := takesDNSPort(spec.Ports)
	if answersDNS {
		plan.Steps = append(plan.Steps, takeDNSPort(obj.Spec.Name))
	}
	plan.Steps = append(plan.Steps, EnsureContainer.Titled(containerStep(obj.Spec.Name, !obj.Spec.Stopped, waits), EnsureContainerInput{
		Engine: eng, Name: spec.Name, Spec: spec, Running: !obj.Spec.Stopped, Waits: waits && !obj.Spec.Stopped, Pull: pull,
		Auth: auth, WaitSeconds: appWait(obj.Spec.HealthCheck),
	}))
	if !answersDNS {
		give, err := giveDNSPortBack(ctx, rd, obj.ID, obj.Status.Container)
		if err != nil {
			return reconcile.Plan{}, err
		}
		plan.Steps = append(plan.Steps, give...)
	}
	// The image the app ran stays to roll back to; what nothing uses goes.
	if moved(obj.Status.Image, obj.Spec.Image, obj.Spec.Digest, pull) {
		prune, err := pruneAfter(ctx, rd, obj.Scope, eng, settings.Spec, []string{obj.Status.Image.Digest})
		if err != nil {
			return reconcile.Plan{}, err
		}
		plan.Steps = append(plan.Steps, prune...)
	}
	if mem := obj.Spec.Resources.MemoryMB; mem > 0 {
		plan.Effects = append(plan.Effects, system.Effect{Type: system.EffectProcess, Action: "run", Target: "container " + obj.Spec.Name, MemoryBytes: int64(mem) << 20})
	}
	return plan, nil
}

func (r *appReconciler) Apply(ctx context.Context, obj *store.Object[AppSpec, AppStatus], plan reconcile.Plan, ex reconcile.Executor) (AppStatus, error) {
	st := obj.Status
	now := time.Now().UTC()
	results, err := runPlan(ctx, obj.Generation, plan, ex, &st.Status, now)
	if obj.Deleted() {
		return st, err
	}
	var in EnsureContainerInput
	for _, s := range plan.Steps {
		if s.Op == EnsureContainer.Name() {
			in, _ = inputOf[EnsureContainerInput](s)
		}
	}
	st.Engine = engineLabel(in.Engine)
	if outs := outputsOf[ContainerResult](results, EnsureContainer.Name()); len(outs) > 0 {
		cr := outs[0]
		st.Container = containerState(cr.Container)
		st.Image = trackImage(st.Image, in.Spec.Image, digestsOf(cr), cr.Image.ID, obj.Spec.Updates.KeepImages, obj.Spec.Refresh, now)
		if remadeBy(cr) {
			r.m.health.remade(in.Engine, in.Spec.Name)
		}
	}
	if err != nil {
		return st, err
	}
	st.Volumes = volumeStates(obj.Spec.Volumes, in.Spec.Mounts)
	st.Web = r.m.webState(ctx, obj.ID, obj.Spec.Web, obj.Spec.Network.Mode)
	st.Update = r.m.updates.state(obj.ID, "", checkedImage(obj.Spec.Image), st.Image.known(), st.Update)
	loops := map[string]*restartLoop{in.Spec.Name: r.m.health.restartLoopOf(in.Engine, in.Spec.Name, obj.Status.Status)}
	degradeRestarting(&st.Status, !obj.Spec.Stopped, loops, in.Spec.Name)
	degradeUnhealthy(&st.Status, !obj.Spec.Stopped, st.Container)
	if in.Waits {
		sayWaits(&st.Status, obj.Spec.Name, st.Container)
	}
	return st, nil
}

// awaitsData reports whether an app or a stack waits for a restore to put
// its data back, which starts it once it did.
func (m *Module) awaitsData(ctx context.Context, rd store.Reader, id store.ID) (bool, error) {
	svc := m.services()
	if svc == nil {
		return false, nil
	}
	return capabilities.AwaitsData(ctx, svc.Capabilities, rd, id)
}

// mayStart refuses to start an app or a stack that waits for its data.
func (m *Module) mayStart(ctx context.Context, rd store.Reader, id store.ID, name string) error {
	if waits, err := m.awaitsData(ctx, rd, id); err != nil || !waits {
		return err
	}
	return ErrAwaitsData.New("name", name)
}

// sayWaits says, of a status whose settings were applied, that one of the
// containers waits for its data to be put back.
func sayWaits(status *store.Status, name string, containers ...*ContainerState) {
	if status.Phase != store.PhaseReady || !slices.ContainsFunc(containers, func(c *ContainerState) bool { return c != nil && c.State != "running" }) {
		return
	}
	e := i18n.From(ErrAwaitsData.New("name", name))
	status.Phase, status.Message, status.Code, status.Params = store.PhasePending, e.Message, e.Code, e.Params
}

// PlanAction implements reconcile.ActionPlanner.
func (r *appReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := AppKind.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	spec := obj.Spec
	switch req.Action {
	case "start", "stop":
		spec.Stopped = req.Action == "stop"
		return specPlan(spec)
	case "restart":
		eng, err := engineOf(ctx, req.Read, obj.Scope)
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		if spec.Stopped {
			return reconcile.ActionPlan{}, ErrNotRunning.New("name", spec.Name)
		}
		if err := r.m.mayStart(ctx, req.Read, obj.ID, spec.Name); err != nil {
			return reconcile.ActionPlan{}, err
		}
		return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{
			ControlContainer.Titled("Restart "+spec.Name, ControlInput{Engine: eng, Name: spec.Name, Verb: "restart"}),
		}}}, nil
	case "apply_update":
		steps, err := r.m.snapshotBefore(ctx, req.Read, req.Resource, "Before updating "+spec.Image+r.m.updates.target(obj.ID, "", checkedImage(spec.Image)))
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		spec.Digest = ""
		spec.Refresh++
		plan, err := specPlan(spec)
		plan.Plan.Steps = steps
		return plan, err
	case "roll_back":
		var in RollbackInput
		if len(req.Input) > 0 {
			if err := json.Unmarshal(req.Input, &in); err != nil {
				return reconcile.ActionPlan{}, i18n.ErrBadRequest.Wrap(err, "reason", err.Error())
			}
		}
		target := in.Digest
		if target == "" {
			if len(obj.Status.Image.Previous) == 0 {
				return reconcile.ActionPlan{}, ErrNoPreviousImage.New("name", spec.Name)
			}
			target = obj.Status.Image.Previous[0]
		}
		spec.Digest = target
		return specPlan(spec)
	}
	return reconcile.ActionPlan{}, fmt.Errorf("containers: an app has no action %q", req.Action)
}

// ApplyAction implements reconcile.ActionApplier: an update answers with
// the image it pulled.
func (r *appReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	if req.Action != "apply_update" {
		return nil, nil
	}
	obj, err := AppKind.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	out := UpdateOutput{Images: []string{}}
	if obj.Status.Image.Digest != "" {
		out.Images = append(out.Images, obj.Status.Image.Reference+"@"+obj.Status.Image.Digest)
	}
	return out, nil
}

// specPlan is an action that changes a resource's settings.
func specPlan(spec any) (reconcile.ActionPlan, error) {
	raw, err := json.Marshal(spec)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	return reconcile.ActionPlan{Spec: raw}, nil
}

// takesSnapshots reports whether an update takes a snapshot of the data
// first, which it does while the backups module is there to take one.
func (m *Module) takesSnapshots() bool {
	svc := m.services()
	return svc != nil && capabilities.Snapshots.Available(svc.Capabilities)
}

// snapshotBefore are the steps that snapshot a resource's data before an
// update, when the backups module is there to take them.
func (m *Module) snapshotBefore(ctx context.Context, rd store.Reader, r *store.Resource, reason string) ([]agent.Step, error) {
	svc := m.services()
	if svc == nil {
		return nil, nil
	}
	snaps, err := capabilities.Snapshots.Get(svc.Capabilities)
	if err != nil {
		return nil, nil
	}
	return snaps.Before(ctx, rd, capabilities.SnapshotRequest{Resource: r, Reason: reason})
}

// volumeStates says where an app's volumes are, from the container's
// mounts.
func volumeStates(volumes []AppVolume, mounts []system.ContainerMount) []VolumeState {
	var out []VolumeState
	for _, v := range volumes {
		if v.Type == VolumeTmpfs {
			continue
		}
		for _, mnt := range mounts {
			if mnt.Target != v.Path {
				continue
			}
			name := v.Name
			if v.Type != VolumeData {
				name = v.Path
			}
			out = append(out, VolumeState{Name: name, Path: mnt.Source, Folder: v.Folder})
		}
	}
	return out
}

// webState says where an app's web interface is: on the server's loopback
// address, and through the edge when it is published there.
func (m *Module) webState(ctx context.Context, owner store.ID, w *AppWeb, mode string) *WebState {
	if w == nil {
		return nil
	}
	ws := &WebState{}
	port := w.LocalPort
	if mode == NetworkHost {
		port = w.Port
	}
	if port != 0 {
		scheme := w.Scheme
		if scheme == "" {
			scheme = "http"
		}
		ws.Local = fmt.Sprintf("%s://127.0.0.1:%d%s", scheme, port, w.Path)
	}
	if w.Publish {
		m.published(ctx, ws, owner, "web", w.Path)
	}
	return ws
}

// published fills in where the edge serves a publication of an owner, with
// the path its pages start at, or why it doesn't, in words the screens
// translate.
func (m *Module) published(ctx context.Context, ws *WebState, owner store.ID, name, start string) {
	svc := m.services()
	if svc == nil {
		return
	}
	note := func(err error) {
		e := i18n.From(err)
		ws.Note, ws.NoteCode, ws.NoteParams = e.Message, e.Code, e.Params
	}
	edge, err := capabilities.Edge.Get(svc.Capabilities)
	if err != nil {
		note(err)
		return
	}
	pubs, err := edge.Publications(ctx, svc.Store, owner)
	if err != nil {
		note(err)
		return
	}
	for _, p := range pubs {
		if p.Name != name {
			continue
		}
		if p.Port != 0 {
			ws.Port, ws.Path = p.Port, start
		} else {
			ws.URL = "https://" + p.Host + start
		}
		return
	}
	// The background work publishes it again, as after the panel's state
	// was restored from a backup, which keeps no publications.
	note(ErrNotPublished.New())
}

// stackReconciler runs the services of a stack.
type stackReconciler struct{ m *Module }

// stackVarsWithSecrets are a stack's variables with its secret ones, and
// the name of a secret one the secret holds no value for.
func stackVarsWithSecrets(ctx context.Context, req reconcile.Request, s StackSpec) (map[string]string, string, error) {
	vars := map[string]string{}
	for k, v := range s.Env {
		vars[k] = v
	}
	text, err := secretOf(ctx, req, s.SecretEnv)
	if err != nil {
		return nil, "", err
	}
	secret := parseSecretEnv(text)
	for k, v := range secret {
		vars[k] = v
	}
	return vars, unsetSecret(req, s.SecretEnvNames, secret), nil
}

// unsetSecret names a secret variable the secret holds no value for, so
// a change that names one without setting it is refused rather than run
// with the variable empty. Without the secrets nothing can be told.
func unsetSecret(req reconcile.Request, names []string, values map[string]string) string {
	if req.Secrets == nil {
		return ""
	}
	for _, n := range names {
		if _, ok := values[n]; !ok {
			return n
		}
	}
	return ""
}

func (r *stackReconciler) Plan(ctx context.Context, obj *store.Object[StackSpec, StackStatus], req reconcile.Request) (reconcile.Plan, error) {
	rd := req.Read
	eng, err := engineOf(ctx, rd, obj.Scope)
	if err != nil {
		return reconcile.Plan{}, err
	}
	vars, unset, err := stackVarsWithSecrets(ctx, req, obj.Spec)
	if err != nil {
		return reconcile.Plan{}, err
	}
	p, perr := ParseCompose([]byte(obj.Spec.Compose), vars)
	if obj.Deleted() {
		return r.planDelete(ctx, obj, rd, ranIn(obj.Status.Engine, eng), p)
	}
	if unset != "" {
		return reconcile.Plan{}, ErrSecretUnset.New("name", unset)
	}
	if perr != nil {
		return reconcile.Plan{}, ErrComposeInvalid.New("reason", perr.Error())
	}
	settings, err := engineSettings(ctx, rd)
	if err != nil {
		return reconcile.Plan{}, err
	}
	var plan reconcile.Plan
	install, err := installSteps(ctx, rd, eng)
	if err != nil {
		return reconcile.Plan{}, err
	}
	plan.Steps = append(plan.Steps, install...)
	setup, effects, err := r.m.engineSetupEffects(ctx, rd, eng, settings)
	if err != nil {
		return reconcile.Plan{}, err
	}
	plan.Steps = append(plan.Steps, EnsureEngine.Titled("Start "+engineName(eng), setup))
	plan.Effects = append(plan.Effects, effects...)
	parent := ""
	for _, n := range p.Networks {
		if n.Driver != "bridge" && n.External == "" && n.Options["parent"] == "" {
			if parent, err = r.m.lanParent(ctx, rd, obj.ID, ""); err != nil {
				return reconcile.Plan{}, err
			}
			break
		}
	}
	containers, nets, vols, err := stackContainers(obj.ID, obj.Spec, p, eng, vars, parent)
	if err != nil {
		return reconcile.Plan{}, err
	}
	for _, n := range p.Networks {
		if n.External == "" {
			continue
		}
		if n.External == defaultNetworkName {
			spec := defaultNetworkSpec(eng, settings.Spec)
			plan.Steps = append(plan.Steps, EnsureNetwork.Titled("Make the default network", NetworkInput{Engine: eng, Name: spec.Name, Network: spec}))
			continue
		}
		scope := obj.Scope
		owned, err := listAll(ctx, rd, NetworkKind, store.Query{Scope: &scope})
		if err != nil {
			return reconcile.Plan{}, err
		}
		for _, net := range owned {
			if net.Spec.Name == n.External && !net.Deleted() {
				step, _, err := r.m.networkStep(ctx, rd, net, eng)
				if err != nil {
					return reconcile.Plan{}, err
				}
				plan.Steps = append(plan.Steps, step)
			}
		}
	}
	for _, n := range nets {
		plan.Steps = append(plan.Steps, EnsureNetwork.Titled("Make the network "+n.Name, NetworkInput{Engine: eng, Name: n.Name, Network: n}))
	}
	// What services read from files next to the compose file: their env
	// files, read when their containers are made, and the files of their
	// secrets and configs, which are mounted as they are.
	envFiles := map[string][]EnvFile{}
	files := map[string]bool{}
	// Secrets and configs the stack has the contents of are written to
	// files of its directory, which the services mount as the others.
	written := map[string]string{}
	for _, svc := range p.Services {
		name := obj.Spec.Name + "-" + svc.Name
		for _, f := range svc.EnvFiles {
			if f.IsStackVariables() {
				envFiles[name] = append(envFiles[name], EnvFile{Vars: vars})
				continue
			}
			envFiles[name] = append(envFiles[name], EnvFile{Path: path.Join(obj.Spec.DataDir, f.Path), Required: f.Required})
		}
		for _, m := range svc.Mounts {
			if m.File {
				files[path.Join(obj.Spec.DataDir, m.Source)] = true
			}
			if m.File && m.Content != nil {
				written[path.Join(obj.Spec.DataDir, m.Source)] = *m.Content
			}
		}
	}
	var dirs []string
	for _, v := range vols {
		dirs = append(dirs, v.Path)
	}
	for f := range written {
		if !slices.Contains(dirs, path.Dir(f)) {
			dirs = append(dirs, path.Dir(f))
		}
	}
	for _, c := range containers {
		for _, mnt := range c.Mounts {
			if mnt.Type == "bind" && under(mnt.Source, obj.Spec.DataDir) && !files[mnt.Source] && !slices.Contains(dirs, mnt.Source) {
				dirs = append(dirs, mnt.Source)
			}
		}
	}
	slices.Sort(dirs)
	plan.Steps = append(plan.Steps, dataDirSteps(eng, settings.Spec, obj.Spec.DataDir, dirs)...)
	plan.Steps = append(plan.Steps, writtenFileSteps(eng, written)...)
	auth, err := registryAuth(ctx, req, obj.Spec.Registry)
	if err != nil {
		return reconcile.Plan{}, err
	}
	answersDNS := slices.ContainsFunc(containers, func(c system.ContainerSpec) bool { return takesDNSPort(c.Ports) })
	if answersDNS {
		plan.Steps = append(plan.Steps, takeDNSPort(obj.Spec.Name))
	}
	waits, err := r.m.awaitsData(ctx, rd, obj.ID)
	if err != nil {
		return reconcile.Plan{}, err
	}
	wanted := map[string]bool{}
	for _, c := range containers {
		if err := rootAllows(req.Facts, eng, c); err != nil {
			return reconcile.Plan{}, err
		}
		in := EnsureContainerInput{
			Auth: authFor(c.Image, auth), Engine: eng, Name: c.Name, Spec: c, Running: !obj.Spec.Stopped, Waits: waits && !obj.Spec.Stopped,
			Pull: obj.Spec.Refresh != obj.Status.Refresh, WaitSeconds: waitSeconds,
		}
		if f := envFiles[c.Name]; len(f) > 0 {
			in.EnvFiles, in.EnvRoot = f, obj.Spec.DataDir
		}
		plan.Steps = append(plan.Steps, EnsureContainer.Titled(containerStep(c.Name, in.Running, in.Waits), in))
		wanted[c.Name] = true
	}
	// Services and networks the compose file no longer has go.
	for _, svc := range obj.Status.Services {
		name := obj.Spec.Name + "-" + svc.Name
		if !wanted[name] {
			plan.Steps = append(plan.Steps, RemoveContainer.Titled("Remove "+name, ContainerInput{Engine: eng, Name: name}))
		}
	}
	if !answersDNS {
		give, err := giveDNSPortBack(ctx, rd, obj.ID, serviceContainers(obj.Status.Services)...)
		if err != nil {
			return reconcile.Plan{}, err
		}
		plan.Steps = append(plan.Steps, give...)
	}
	for _, name := range obj.Status.Networks {
		if !slices.ContainsFunc(nets, func(n system.ContainerNetworkSpec) bool { return n.Name == name }) {
			plan.Steps = append(plan.Steps, RemoveNetwork.Titled("Remove the network "+name, RemoveNetworkInput{Engine: eng, Name: name, IfUnused: true}))
		}
	}
	// After an update, what the services ran stays to roll back to.
	if obj.Spec.Refresh != obj.Status.Refresh && len(obj.Status.Services) > 0 {
		var ran []string
		for _, svc := range obj.Status.Services {
			if svc.Image.Digest != "" {
				ran = append(ran, svc.Image.Digest)
			}
		}
		prune, err := pruneAfter(ctx, rd, obj.Scope, eng, settings.Spec, ran)
		if err != nil {
			return reconcile.Plan{}, err
		}
		plan.Steps = append(plan.Steps, prune...)
	}
	return plan, nil
}

// moved reports whether an app goes to another image than the one it ran:
// an update, another tag, or a digest it is pinned to.
func moved(ran ImageState, image, digest string, pull bool) bool {
	if ran.Digest == "" {
		return false
	}
	if pull || digest != "" && digest != ran.Digest {
		return true
	}
	want, err := system.ParseImageRef(image)
	if err != nil {
		return false
	}
	was, err := system.ParseImageRef(ran.Reference)
	return err == nil && want.Tagged() != was.Tagged()
}

// pruneAfter is the step that removes the images an update leaves that
// nothing uses, keeping those the owner's apps and stacks keep to roll
// back to and the ones given, unless the engine's settings keep them all.
func pruneAfter(ctx context.Context, rd store.Reader, scope store.Scope, eng system.EngineRef, settings EngineSpec, also []string) ([]agent.Step, error) {
	if settings.KeepUnusedImages {
		return nil, nil
	}
	keep, err := keptImages(ctx, rd, scope)
	if err != nil {
		return nil, err
	}
	keep = append(keep, also...)
	slices.Sort(keep)
	return []agent.Step{PruneImages.Titled("Remove the images nothing uses", PruneInput{Engine: eng, Keep: slices.Compact(keep)})}, nil
}

// dnsPort is where DNS servers answer.
const dnsPort = 53

// takesDNSPort reports whether a container answers on port 53 of every
// address of the server, where systemd-resolved has it on two of them.
func takesDNSPort(ports []system.PortBinding) bool {
	return slices.ContainsFunc(ports, func(p system.PortBinding) bool { return p.HostPort == dnsPort && everyAddress(p.HostIP) })
}

// takeDNSPort is the step that lets an app or a stack have port 53.
func takeDNSPort(name string) agent.Step {
	return agent.TakeDNSPort.Titled("Let "+name+" answer on port 53", agent.DNSPortInput{For: agent.DNSPortContainers, Taken: true})
}

// giveDNSPortBack is the step that gives port 53 back to systemd-resolved
// when the containers an app or a stack ran had it, and no other app or
// stack answers there.
func giveDNSPortBack(ctx context.Context, rd store.Reader, self store.ID, ran ...*ContainerState) ([]agent.Step, error) {
	if !slices.ContainsFunc(ran, func(c *ContainerState) bool { return c != nil && takesDNSPort(c.Ports) }) {
		return nil, nil
	}
	used, err := allUsedPorts(ctx, rd, self)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(used, func(p usedPort) bool { return p.port == dnsPort && everyAddress(p.address) }) {
		return nil, nil
	}
	return []agent.Step{agent.TakeDNSPort.Titled("Give port 53 back to the server's own resolver", agent.DNSPortInput{For: agent.DNSPortContainers})}, nil
}

// serviceContainers are the containers a stack's services ran in.
func serviceContainers(services []ServiceState) []*ContainerState {
	out := make([]*ContainerState, len(services))
	for i, s := range services {
		out[i] = s.Container
	}
	return out
}

func (r *stackReconciler) planDelete(ctx context.Context, obj *store.Object[StackSpec, StackStatus], rd store.Reader, eng system.EngineRef, p *Project) (reconcile.Plan, error) {
	names := map[string]bool{}
	for _, svc := range obj.Status.Services {
		names[obj.Spec.Name+"-"+svc.Name] = true
	}
	networks := map[string]bool{}
	for _, n := range obj.Status.Networks {
		networks[n] = true
	}
	if p != nil {
		for _, svc := range p.Services {
			names[obj.Spec.Name+"-"+svc.Name] = true
		}
		for _, n := range p.Networks {
			if n.External == "" {
				networks[stackNetworkName(obj.Spec.Name, n)] = true
			}
		}
	}
	var steps []agent.Step
	for _, name := range sortedKeys(names) {
		steps = append(steps, RemoveContainer.Titled("Remove "+name, ContainerInput{Engine: eng, Name: name}))
	}
	give, err := giveDNSPortBack(ctx, rd, obj.ID, serviceContainers(obj.Status.Services)...)
	if err != nil {
		return reconcile.Plan{}, err
	}
	steps = append(steps, give...)
	for _, name := range sortedKeys(networks) {
		steps = append(steps, RemoveNetwork.Titled("Remove the network "+name, RemoveNetworkInput{Engine: eng, Name: name, IfUnused: true}))
	}
	if obj.Spec.DataDir != "" && removableDataDir(ctx, rd, obj.Scope, obj.ID, obj.Spec.DataDir) {
		steps = append(steps, agent.RemovePath.Titled("Remove the data of "+obj.Spec.Name, agent.RemovePathInput{Path: obj.Spec.DataDir, Recursive: true}))
	}
	return reconcile.Plan{Steps: append(steps, teardownSteps(ctx, rd, obj.Scope, eng, obj.Spec.DataDir)...)}, nil
}

func (r *stackReconciler) Apply(ctx context.Context, obj *store.Object[StackSpec, StackStatus], plan reconcile.Plan, ex reconcile.Executor) (StackStatus, error) {
	st := obj.Status
	now := time.Now().UTC()
	results, err := runPlan(ctx, obj.Generation, plan, ex, &st.Status, now)
	if obj.Deleted() {
		return st, err
	}
	var services []ServiceState
	outs := outputsOf[ContainerResult](results, EnsureContainer.Name())
	waits := false
	var engine system.EngineRef
	i := 0
	for _, s := range plan.Steps {
		switch s.Op {
		case EnsureContainer.Name():
			in, _ := inputOf[EnsureContainerInput](s)
			engine, waits = in.Engine, waits || in.Waits
			svc := in.Spec.Labels[system.LabelService]
			prev := ServiceState{Name: svc}
			for _, old := range obj.Status.Services {
				if old.Name == svc {
					prev = old
				}
			}
			if i < len(outs) {
				cr := outs[i]
				prev.Container = containerState(cr.Container)
				prev.Image = trackImage(prev.Image, in.Spec.Image, digestsOf(cr), cr.Image.ID, obj.Spec.Updates.KeepImages, obj.Spec.Refresh, now)
				if remadeBy(cr) {
					r.m.health.remade(in.Engine, in.Spec.Name)
				}
			}
			prev.Update = r.m.updates.state(obj.ID, svc, checkedImage(prev.Image.Reference), prev.Image.known(), prev.Update)
			services = append(services, prev)
			i++
		}
	}
	st.Engine = engineLabel(engine)
	if err != nil {
		if len(services) > 0 {
			st.Services = mergeServices(obj.Status.Services, services)
		}
		return st, err
	}
	st.Services = services
	st.Refresh = obj.Spec.Refresh
	st.Networks = nil
	st.Volumes = nil
	for _, s := range plan.Steps {
		switch s.Op {
		case EnsureNetwork.Name():
			in, _ := inputOf[NetworkInput](s)
			if in.Name != defaultNetworkName && in.Network.Labels[system.LabelOwner] == string(obj.ID) {
				st.Networks = append(st.Networks, in.Name)
			}
		case agent.EnsureDir.Name():
			in, _ := inputOf[agent.EnsureDirInput](s)
			if rel, ok := strings.CutPrefix(in.Path, obj.Spec.DataDir+"/volumes/"); ok && !strings.Contains(rel, "/") {
				st.Volumes = append(st.Volumes, VolumeState{Name: rel, Path: in.Path})
			}
		}
	}
	p, perr := ParseCompose([]byte(obj.Spec.Compose), stackVars(obj.Spec))
	if perr == nil {
		st.Warnings = p.Warnings
	}
	st.Web = nil
	for _, w := range obj.Spec.Web {
		aw := &AppWeb{Port: w.Port, Path: w.Path, Scheme: w.Scheme, Publish: w.Publish, LocalPort: webPort(p, w)}
		ws := r.m.stackWebState(ctx, obj.ID, w.Service, aw)
		st.Web = append(st.Web, *ws)
	}
	var containers []*ContainerState
	var names []string
	loops := map[string]*restartLoop{}
	for _, s := range st.Services {
		containers = append(containers, s.Container)
		if s.Container != nil {
			names = append(names, s.Container.Name)
			loops[s.Container.Name] = r.m.health.restartLoopOf(engine, s.Container.Name, obj.Status.Status)
		}
	}
	degradeRestarting(&st.Status, !obj.Spec.Stopped, loops, names...)
	degradeUnhealthy(&st.Status, !obj.Spec.Stopped, containers...)
	if waits {
		sayWaits(&st.Status, obj.Spec.Name, containers...)
	}
	return st, nil
}

// mergeServices keeps what the status said of services a failed apply
// didn't get to.
func mergeServices(old, now []ServiceState) []ServiceState {
	out := slices.Clone(now)
	for _, o := range old {
		if !slices.ContainsFunc(out, func(s ServiceState) bool { return s.Name == o.Name }) {
			out = append(out, o)
		}
	}
	return out
}

// stackWebState says where a service's web interface is.
func (m *Module) stackWebState(ctx context.Context, owner store.ID, service string, w *AppWeb) *WebState {
	ws := &WebState{}
	if w.LocalPort != 0 {
		scheme := w.Scheme
		if scheme == "" {
			scheme = "http"
		}
		ws.Local = fmt.Sprintf("%s://127.0.0.1:%d%s", scheme, w.LocalPort, w.Path)
	}
	if w.Publish {
		m.published(ctx, ws, owner, publicationName(service), w.Path)
	}
	return ws
}

// publicationName names the publication of a stack's service.
func publicationName(service string) string {
	return strings.ToLower(strings.NewReplacer("_", "-", ".", "-").Replace(service))
}

// PlanAction implements reconcile.ActionPlanner.
func (r *stackReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := StackKind.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	spec := obj.Spec
	switch req.Action {
	case "start", "stop":
		spec.Stopped = req.Action == "stop"
		return specPlan(spec)
	case "restart":
		eng, err := engineOf(ctx, req.Read, obj.Scope)
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		if spec.Stopped {
			return reconcile.ActionPlan{}, ErrNotRunning.New("name", spec.Name)
		}
		if err := r.m.mayStart(ctx, req.Read, obj.ID, spec.Name); err != nil {
			return reconcile.ActionPlan{}, err
		}
		var steps []agent.Step
		for _, svc := range obj.Status.Services {
			name := spec.Name + "-" + svc.Name
			steps = append(steps, ControlContainer.Titled("Restart "+name, ControlInput{Engine: eng, Name: name, Verb: "restart"}))
		}
		return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: steps}}, nil
	case "apply_update":
		steps, err := r.m.snapshotBefore(ctx, req.Read, req.Resource, "Before updating the stack "+spec.Name+r.m.updates.target(obj.ID, "*", ""))
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		spec.Digests = nil
		spec.Refresh++
		plan, err := specPlan(spec)
		plan.Plan.Steps = steps
		return plan, err
	case "roll_back":
		var in RollbackInput
		if len(req.Input) > 0 {
			if err := json.Unmarshal(req.Input, &in); err != nil {
				return reconcile.ActionPlan{}, i18n.ErrBadRequest.Wrap(err, "reason", err.Error())
			}
		}
		digests := map[string]string{}
		for k, v := range spec.Digests {
			digests[k] = v
		}
		moved := false
		for _, svc := range obj.Status.Services {
			if in.Service != "" && svc.Name != in.Service {
				continue
			}
			target := ""
			switch {
			case in.Digest != "" && in.Service != "":
				target = in.Digest
			case len(svc.Image.Previous) > 0:
				target = svc.Image.Previous[0]
			}
			if target != "" {
				digests[svc.Name], moved = target, true
			}
		}
		if in.Service != "" && !slices.ContainsFunc(obj.Status.Services, func(s ServiceState) bool { return s.Name == in.Service }) {
			return reconcile.ActionPlan{}, ErrServiceUnknown.New("stack", spec.Name, "service", in.Service)
		}
		if !moved {
			return reconcile.ActionPlan{}, ErrNoPreviousImage.New("name", spec.Name)
		}
		spec.Digests = digests
		return specPlan(spec)
	}
	return reconcile.ActionPlan{}, fmt.Errorf("containers: a stack has no action %q", req.Action)
}

// ApplyAction implements reconcile.ActionApplier.
func (r *stackReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	if req.Action != "apply_update" {
		return nil, nil
	}
	obj, err := StackKind.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	out := UpdateOutput{Images: []string{}}
	for _, svc := range obj.Status.Services {
		if svc.Image.Digest != "" {
			out.Images = append(out.Images, svc.Image.Reference+"@"+svc.Image.Digest)
		}
	}
	return out, nil
}

// networkReconciler makes container networks.
type networkReconciler struct{ m *Module }

func (r *networkReconciler) Plan(ctx context.Context, obj *store.Object[NetworkSpec, NetworkStatus], req reconcile.Request) (reconcile.Plan, error) {
	rd := req.Read
	eng, err := engineOf(ctx, rd, obj.Scope)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if obj.Deleted() {
		return reconcile.Plan{Steps: []agent.Step{
			RemoveNetwork.Titled("Remove the network "+obj.Spec.Name, RemoveNetworkInput{Engine: ranIn(obj.Status.Engine, eng), Name: obj.Spec.Name, IfUnused: true}),
		}}, nil
	}
	settings, err := engineSettings(ctx, rd)
	if err != nil {
		return reconcile.Plan{}, err
	}
	var plan reconcile.Plan
	install, err := installSteps(ctx, rd, eng)
	if err != nil {
		return reconcile.Plan{}, err
	}
	plan.Steps = append(plan.Steps, install...)
	setup, effects, err := r.m.engineSetupEffects(ctx, rd, eng, settings)
	if err != nil {
		return reconcile.Plan{}, err
	}
	plan.Steps = append(plan.Steps, EnsureEngine.Titled("Start "+engineName(eng), setup))
	plan.Effects = append(plan.Effects, effects...)
	step, _, err := r.m.networkStep(ctx, rd, obj, eng)
	if err != nil {
		return reconcile.Plan{}, err
	}
	plan.Steps = append(plan.Steps, step)
	return plan, nil
}

func (r *networkReconciler) Apply(ctx context.Context, obj *store.Object[NetworkSpec, NetworkStatus], plan reconcile.Plan, ex reconcile.Executor) (NetworkStatus, error) {
	st := obj.Status
	_, err := runPlan(ctx, obj.Generation, plan, ex, &st.Status, time.Now().UTC())
	if obj.Deleted() || err != nil {
		return st, err
	}
	for _, s := range plan.Steps {
		if s.Op == EnsureNetwork.Name() {
			in, _ := inputOf[NetworkInput](s)
			st.Engine, st.Parent, st.Subnets = engineLabel(in.Engine), in.Network.Options["parent"], in.Network.Subnets
			if res, err := ex.Run(ctx, []agent.Step{InspectNetwork.Step(RemoveNetworkInput{Engine: in.Engine, Name: in.Name})}); err == nil && len(res) == 1 {
				var info NetworkOutput
				if json.Unmarshal(res[0].Output, &info) == nil && info.Network.Name != "" {
					st.ID, st.Containers = info.Network.ID, info.Network.Containers
					if len(info.Network.Subnets) > 0 {
						st.Subnets = info.Network.Subnets
					}
				}
			}
		}
	}
	return st, nil
}

// engineReconciler applies the server's engine settings.
type engineReconciler struct{ m *Module }

// serverInUse reports whether the server's engine runs anything of
// Racksail's.
func serverInUse(ctx context.Context, rd store.Reader) (bool, error) {
	server := store.ServerScope()
	for _, kind := range []string{AppKind.Name(), StackKind.Name(), NetworkKind.Name()} {
		page, err := rd.List(ctx, store.Query{Kind: kind, Scope: &server, Limit: 1})
		if err != nil {
			return false, err
		}
		if len(page.Items) > 0 {
			return true, nil
		}
	}
	return false, nil
}

func (r *engineReconciler) Plan(ctx context.Context, obj *store.Object[EngineSpec, EngineStatus], req reconcile.Request) (reconcile.Plan, error) {
	rd := req.Read
	used, err := serverInUse(ctx, rd)
	if err != nil || !used {
		return reconcile.Plan{}, err
	}
	settings := *obj
	if obj.Deleted() {
		settings.Spec = EngineSpec{Runtime: obj.Spec.Runtime}
	}
	applyEngineDefaults(&settings.Spec)
	eng := system.EngineRef{Runtime: settings.Spec.Runtime}
	install, err := installSteps(ctx, rd, eng)
	if err != nil {
		return reconcile.Plan{}, err
	}
	setup, effects, err := r.m.engineSetupEffects(ctx, rd, eng, &settings)
	if err != nil {
		return reconcile.Plan{}, err
	}
	return reconcile.Plan{Steps: append(install, EnsureEngine.Titled("Apply the settings of "+engineName(eng), setup)), Effects: effects}, nil
}

func (r *engineReconciler) Apply(ctx context.Context, obj *store.Object[EngineSpec, EngineStatus], plan reconcile.Plan, ex reconcile.Executor) (EngineStatus, error) {
	st := obj.Status
	_, err := runPlan(ctx, obj.Generation, plan, ex, &st.Status, time.Now().UTC())
	if obj.Deleted() || err != nil {
		return st, err
	}
	spec := obj.Spec
	applyEngineDefaults(&spec)
	st.Runtime, st.DataPath = spec.Runtime, spec.DataPath
	if res, err := ex.Run(ctx, []agent.Step{EngineInfo.Step(EngineInput{Engine: system.EngineRef{Runtime: spec.Runtime}})}); err == nil && len(res) == 1 {
		var info EngineInfoOutput
		if json.Unmarshal(res[0].Output, &info) == nil {
			st.Running, st.Version, st.Containers, st.Images = info.Running, info.Info.Version, info.Info.Containers, info.Info.Images
		}
	}
	return st, nil
}

// PlanAction implements reconcile.ActionPlanner.
func (r *engineReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	if req.Action != "prune" {
		return reconcile.ActionPlan{}, fmt.Errorf("containers: the engine has no action %q", req.Action)
	}
	obj, err := EngineKind.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	spec := obj.Spec
	applyEngineDefaults(&spec)
	keep, err := keptImages(ctx, req.Read, store.ServerScope())
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	eng := system.EngineRef{Runtime: spec.Runtime}
	return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{
		PruneImages.Titled("Remove the images no app uses", PruneInput{Engine: eng, Keep: keep}),
	}}}, nil
}

// keptImages are the images an owner's apps and stacks keep to roll back
// to.
func keptImages(ctx context.Context, rd store.Reader, scope store.Scope) ([]string, error) {
	var keep []string
	apps, err := listAll(ctx, rd, AppKind, store.Query{Scope: &scope})
	if err != nil {
		return nil, err
	}
	for _, a := range apps {
		keep = append(keep, a.Status.Image.Previous...)
		if a.Spec.Digest != "" {
			keep = append(keep, a.Spec.Digest)
		}
	}
	stacks, err := listAll(ctx, rd, StackKind, store.Query{Scope: &scope})
	if err != nil {
		return nil, err
	}
	for _, s := range stacks {
		for _, svc := range s.Status.Services {
			keep = append(keep, svc.Image.Previous...)
		}
		for _, d := range s.Spec.Digests {
			keep = append(keep, d)
		}
	}
	slices.Sort(keep)
	return slices.Compact(keep), nil
}
