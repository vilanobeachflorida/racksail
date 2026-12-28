package containers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Capabilities implements modules.CapabilityProvider: what runs, for
// monitoring, and apps in the portable account archive.
func (m *Module) Capabilities(svc *modules.Services) []capabilities.Provision {
	m.setServices(svc)
	return []capabilities.Provision{
		capabilities.Monitoring.Provide(&monitoringTargets{m: m}),
		capabilities.Archive.Provide(&appArchive{m: m}),
	}
}

// parseEngine reads an engine back from how statuses name it.
func parseEngine(label string) (system.EngineRef, bool) {
	runtime, user, _ := strings.Cut(label, ":")
	e := system.EngineRef{Runtime: runtime, User: user}
	return e, e.Validate() == nil
}

// scopeUnits are the systemd scopes the server's engines run containers
// in, which monitoring reads their use from; an account's rootless
// containers are its user's.
func scopeUnits(e system.EngineRef, ids ...string) []string {
	if e.Rootless() {
		return nil
	}
	prefix := "docker-"
	if e.Runtime == system.RuntimePodman {
		prefix = "libpod-"
	}
	var out []string
	for _, id := range ids {
		if id != "" {
			out = append(out, prefix+id+".scope")
		}
	}
	return out
}

// webCheck is the check of a web interface on the server's loopback.
func webCheck(name string, port uint16, scheme, health, fallback string) reconcile.HealthCheck {
	p := health
	if p == "" {
		p = fallback
	}
	if p == "" {
		p = "/"
	}
	if scheme == "" {
		scheme = "http"
	}
	return reconcile.HealthCheck{Name: name, Type: reconcile.CheckHTTP, Target: fmt.Sprintf("%s://127.0.0.1:%d%s", scheme, port, p), Expect: "", Timeout: 10 * time.Second}
}

type monitoringTargets struct{ m *Module }

// Targets implements capabilities.MonitoringTargets.
func (t *monitoringTargets) Targets(ctx context.Context, rd store.Reader) ([]capabilities.MonitoringTarget, error) {
	var out []capabilities.MonitoringTarget
	// What waits for a restore to put its files back answers once they are.
	var awaiting map[store.ID]bool
	if svc := t.m.services(); svc != nil {
		var err error
		if awaiting, err = capabilities.AllAwaiting(ctx, svc.Capabilities, rd); err != nil {
			return nil, err
		}
	}
	apps, err := listAll(ctx, rd, AppKind, store.Query{})
	if err != nil {
		return nil, err
	}
	serverEngine := false
	for _, a := range apps {
		if a.Deleted() || a.Spec.Stopped {
			continue
		}
		e, _ := parseEngine(a.Status.Engine)
		target := capabilities.MonitoringTarget{Name: a.Spec.Name, Resource: a.ID, Kind: AppKind.Name(), Scope: a.Scope}
		if c := a.Status.Container; c != nil {
			target.Units = scopeUnits(e, c.ID)
		}
		if w := a.Spec.Web; w != nil && !awaiting[a.ID] {
			port := w.LocalPort
			if a.Spec.Network.Mode == NetworkHost {
				port = w.Port
			}
			if port != 0 {
				target.Checks = append(target.Checks, webCheck(a.Spec.Name+" web interface", port, w.Scheme, w.HealthPath, w.Path))
			}
		}
		if a.Spec.Network.Mode == NetworkCustom {
			target.DependsOn = append(target.DependsOn, a.Spec.Network.Network)
		}
		serverEngine = serverEngine || a.Scope.Level == store.ScopeServer
		out = append(out, target)
	}
	stacks, err := listAll(ctx, rd, StackKind, store.Query{})
	if err != nil {
		return nil, err
	}
	for _, s := range stacks {
		if s.Deleted() || s.Spec.Stopped {
			continue
		}
		e, _ := parseEngine(s.Status.Engine)
		target := capabilities.MonitoringTarget{Name: s.Spec.Name, Resource: s.ID, Kind: StackKind.Name(), Scope: s.Scope}
		for _, svc := range s.Status.Services {
			if svc.Container != nil {
				target.Units = append(target.Units, scopeUnits(e, svc.Container.ID)...)
			}
		}
		p, _ := ParseCompose([]byte(s.Spec.Compose), stackVars(s.Spec))
		for _, w := range s.Spec.Web {
			if port := webPort(p, w); port != 0 && !awaiting[s.ID] {
				target.Checks = append(target.Checks, webCheck(s.Spec.Name+" "+w.Service+" web interface", port, w.Scheme, w.HealthPath, w.Path))
			}
		}
		serverEngine = serverEngine || s.Scope.Level == store.ScopeServer
		out = append(out, target)
	}
	if serverEngine {
		eng, err := engineSettings(ctx, rd)
		if err != nil {
			return nil, err
		}
		_, service := engineUnits(eng.Spec.Runtime)
		out = append(out, capabilities.MonitoringTarget{
			Name: runtimeName(eng.Spec.Runtime), Scope: store.ServerScope(), Units: []string{service},
			Checks: []reconcile.HealthCheck{{Name: runtimeName(eng.Spec.Runtime), Type: reconcile.CheckUnit, Target: service}},
		})
	}
	return out, nil
}

// Collect implements capabilities.MonitoringTargets: what each container
// uses, how many run, and which apps have an update waiting.
func (t *monitoringTargets) Collect(ctx context.Context) ([]capabilities.MetricSample, error) {
	m := t.m
	svc, err := m.serviceSet()
	if err != nil {
		return nil, nil
	}
	engines, err := placedEngines(ctx, svc.store)
	if err != nil {
		return nil, err
	}
	var out []capabilities.MetricSample
	for _, p := range engines {
		e := p.EngineRef
		// The engines of a server of the cluster that can't be reached
		// now are measured once it can.
		client, err := svc.agentOn(ctx, p.Server)
		if err != nil {
			continue
		}
		list, err := InspectContainers.Call(ctx, client, InspectInput{Engine: e}, agent.CallOptions{})
		if err != nil && p.Server != "" {
			continue
		}
		if err != nil {
			return nil, err
		}
		running := 0
		var names []string
		owners := map[string]store.ID{}
		for _, c := range list.Containers {
			owner := store.ID(c.Labels[system.LabelOwner])
			if !owner.Valid() {
				continue
			}
			owners[c.Name] = owner
			out = append(out, capabilities.MetricSample{
				Name: "racksail_containers_restarts", Help: "How often the engine started a container again since it was created.",
				Labels: map[string]string{"container": c.Name}, Value: float64(c.RestartCount), Resource: owner,
			})
			if c.State == "running" {
				running++
				names = append(names, c.Name)
			}
		}
		out = append(out, capabilities.MetricSample{
			Name: "racksail_containers_running", Help: "How many containers an engine runs.", Labels: map[string]string{"engine": e.String()}, Value: float64(running),
		})
		for len(names) > 0 {
			batch := names[:min(64, len(names))]
			names = names[len(batch):]
			stats, err := ContainerStats.Call(ctx, client, StatsInput{Engine: e, Names: batch}, agent.CallOptions{})
			if err != nil && p.Server != "" {
				break
			}
			if err != nil {
				return nil, err
			}
			for _, name := range batch {
				s, ok := stats.Stats[name]
				if !ok {
					continue
				}
				labels := map[string]string{"container": name}
				out = append(out,
					capabilities.MetricSample{Name: "racksail_containers_cpu_percent", Help: "CPU a container uses, as a percentage of one CPU.", Labels: labels, Value: s.CPUPercent, Resource: owners[name]},
					capabilities.MetricSample{Name: "racksail_containers_memory_bytes", Help: "Memory a container uses.", Labels: labels, Value: float64(s.MemoryBytes), Resource: owners[name]},
					capabilities.MetricSample{Name: "racksail_containers_network_receive_bytes", Help: "Bytes a container received.", Counter: true, Labels: labels, Value: float64(s.NetRxBytes), Resource: owners[name]},
					capabilities.MetricSample{Name: "racksail_containers_network_transmit_bytes", Help: "Bytes a container sent.", Counter: true, Labels: labels, Value: float64(s.NetTxBytes), Resource: owners[name]},
				)
			}
		}
	}
	apps, err := listAll(ctx, svc.store, AppKind, store.Query{})
	if err != nil {
		return nil, err
	}
	for _, a := range apps {
		if a.Deleted() {
			continue
		}
		v := 0.0
		if m.updates.state(a.ID, "", checkedImage(a.Spec.Image), a.Status.Image.known(), a.Status.Update).Available {
			v = 1
		}
		out = append(out, capabilities.MetricSample{
			Name: "racksail_containers_update_available", Help: "Whether a newer image of an app's image is out.",
			Labels: map[string]string{"app": a.Spec.Name}, Value: v, Resource: a.ID,
		})
	}
	return out, nil
}

// Backups implements modules.BackupProvider: an app's and a stack's data
// are their data directories, but for what a stack writes from its
// variables, kept consistent by pausing their containers while a snapshot
// is taken.
func (m *Module) Backups() []modules.Backup {
	return []modules.Backup{
		{
			Kind: AppKind.Name(),
			Paths: func(ctx context.Context, r *store.Resource) ([]string, error) {
				obj, err := AppKind.Decode(r)
				if err != nil {
					return nil, err
				}
				var out []string
				for _, v := range obj.Spec.Volumes {
					if v.Type == VolumeData && !v.Exclude {
						out = append(out, path.Join(obj.Spec.DataDir, v.Name))
					}
				}
				return out, nil
			},
			Quiesce: func(ctx context.Context, r *store.Resource) ([]agent.Step, error) { return appControl(r, "pause") },
			Resume:  func(ctx context.Context, r *store.Resource) ([]agent.Step, error) { return appControl(r, "unpause") },
			Stop:    func(ctx context.Context, r *store.Resource) ([]agent.Step, error) { return appControl(r, "stop") },
			Start:   func(ctx context.Context, r *store.Resource) ([]agent.Step, error) { return appControl(r, "start") },
			Uses:    func(ctx context.Context, r *store.Resource) ([]string, error) { return appUses(r) },
			Reads:   func(ctx context.Context, r *store.Resource) ([]string, error) { return appReads(r) },
			Needs: func(ctx context.Context, r *store.Resource) ([]store.ID, error) {
				obj, err := AppKind.Decode(r)
				if err != nil || obj.Spec.Database == nil || obj.Spec.Database.ID == "" {
					return nil, err
				}
				return []store.ID{obj.Spec.Database.ID}, nil
			},
		},
		{
			Kind: StackKind.Name(),
			Paths: func(ctx context.Context, r *store.Resource) ([]string, error) {
				obj, err := StackKind.Decode(r)
				if err != nil {
					return nil, err
				}
				if obj.Spec.DataDir == "" {
					return nil, nil
				}
				return []string{obj.Spec.DataDir}, nil
			},
			// The secrets and configs it writes from its variables, which
			// the panel keeps and writes again whenever it is applied.
			Exclude: []string{generatedDir},
			Quiesce: func(ctx context.Context, r *store.Resource) ([]agent.Step, error) { return stackControl(r, "pause") },
			Resume:  func(ctx context.Context, r *store.Resource) ([]agent.Step, error) { return stackControl(r, "unpause") },
			// Services stop before those they depend on, and start after them.
			Stop: func(ctx context.Context, r *store.Resource) ([]agent.Step, error) {
				steps, err := stackControl(r, "stop")
				slices.Reverse(steps)
				return steps, err
			},
			Start: func(ctx context.Context, r *store.Resource) ([]agent.Step, error) { return stackControl(r, "start") },
			Uses:  func(ctx context.Context, r *store.Resource) ([]string, error) { return stackUses(r) },
			Reads: func(ctx context.Context, r *store.Resource) ([]string, error) { return stackReads(r) },
		},
	}
}

// appUses are the directories whose files an app has open: its own, and
// those of the server, its shares included, that it writes to. What it only
// reads there, such as films, it opens again.
func appUses(r *store.Resource) ([]string, error) {
	obj, err := AppKind.Decode(r)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, v := range obj.Spec.Volumes {
		if v.Type == VolumeData {
			out = append(out, path.Join(obj.Spec.DataDir, v.Name))
		}
	}
	return append(out, appMounts(obj, false)...), nil
}

// appReads are the directories of the server whose files an app only reads.
func appReads(r *store.Resource) ([]string, error) {
	obj, err := AppKind.Decode(r)
	if err != nil {
		return nil, err
	}
	return appMounts(obj, true), nil
}

// appMounts are the shares and other directories of the server an app is given
// to read, or to write to as well.
func appMounts(obj *store.Object[AppSpec, AppStatus], readOnly bool) []string {
	var out []string
	for _, v := range obj.Spec.Volumes {
		if v.Type != VolumeShare && v.Type != VolumeHost || v.ReadOnly != readOnly {
			continue
		}
		for _, st := range obj.Status.Volumes {
			if st.Name == v.Path && hostPath(st.Path) {
				out = append(out, st.Path)
			}
		}
	}
	return out
}

// stackUses are the directories whose files a stack's services have open.
func stackUses(r *store.Resource) ([]string, error) {
	obj, err := StackKind.Decode(r)
	if err != nil {
		return nil, err
	}
	var out []string
	if obj.Spec.DataDir != "" {
		out = append(out, obj.Spec.DataDir)
	}
	return append(out, stackMounts(obj, false)...), nil
}

// stackReads are the directories of the server whose files a stack's services
// only read.
func stackReads(r *store.Resource) ([]string, error) {
	obj, err := StackKind.Decode(r)
	if err != nil {
		return nil, err
	}
	return stackMounts(obj, true), nil
}

// stackMounts are the directories of the server beyond its own that a stack's
// services are given to read, or to write to as well.
func stackMounts(obj *store.Object[StackSpec, StackStatus], readOnly bool) []string {
	// Nothing runs of a compose file that can't be read.
	mounts, _ := stackHostMounts(obj.Spec)
	var out []string
	for _, m := range mounts {
		if m.written != readOnly {
			out = append(out, m.path)
		}
	}
	return out
}

// appControl pauses or unpauses an app's container around a snapshot, or
// stops and starts it around a restore. A container the person stopped
// stays so.
func appControl(r *store.Resource, verb string) ([]agent.Step, error) {
	obj, err := AppKind.Decode(r)
	if err != nil {
		return nil, err
	}
	e, ok := parseEngine(obj.Status.Engine)
	if !ok || obj.Spec.Stopped {
		return nil, nil
	}
	return []agent.Step{ControlContainer.Titled(strings.ToUpper(verb[:1])+verb[1:]+" "+obj.Spec.Name, ControlInput{Engine: e, Name: obj.Spec.Name, Verb: verb})}, nil
}

// stackControl does with a stack's containers what appControl does with an
// app's.
func stackControl(r *store.Resource, verb string) ([]agent.Step, error) {
	obj, err := StackKind.Decode(r)
	if err != nil {
		return nil, err
	}
	e, ok := parseEngine(obj.Status.Engine)
	if !ok || obj.Spec.Stopped {
		return nil, nil
	}
	var steps []agent.Step
	for _, svc := range obj.Status.Services {
		name := obj.Spec.Name + "-" + svc.Name
		steps = append(steps, ControlContainer.Titled(strings.ToUpper(verb[:1])+verb[1:]+" "+name, ControlInput{Engine: e, Name: name, Verb: verb}))
	}
	return steps, nil
}

// InboxSources implements modules.InboxProvider: apps and stacks with a
// newer image waiting.
func (m *Module) InboxSources(svc *modules.Services) []inbox.Registration {
	m.setServices(svc)
	return []inbox.Registration{{Name: "updates", Owner: "containers", Source: inbox.SourceFunc(func(ctx context.Context, q inbox.Query) ([]inbox.Item, error) {
		return m.updateItems(ctx)
	})}}
}

func (m *Module) updateItems(ctx context.Context) ([]inbox.Item, error) {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return nil, nil
	}
	var out []inbox.Item
	apps, err := listAll(ctx, svc.Store, AppKind, store.Query{})
	if err != nil {
		return nil, err
	}
	// Updating takes a snapshot of the data first only while the backups
	// module is there to take it.
	snapshot, message := "no", "Update the app to run it."
	if m.takesSnapshots() {
		snapshot, message = "yes", "Update the app to run it; a snapshot of its data is taken first."
	}
	for _, a := range apps {
		if a.Deleted() {
			continue
		}
		u := m.updates.state(a.ID, "", checkedImage(a.Spec.Image), a.Status.Image.known(), a.Status.Update)
		if !u.Available {
			continue
		}
		meta := a.Meta
		out = append(out, inbox.Item{
			ID: "containers:update:" + string(a.ID), Category: inbox.CategoryUpdate, Severity: events.SeverityInfo,
			Code: "update_available", Params: map[string]string{"name": a.Spec.Name, "image": a.Spec.Image, "snapshot": snapshot},
			Title: "An update for " + a.Spec.Name + " is out", Message: "A newer image of " + a.Spec.Image + " is out. " + message,
			Time: checkedAt(u), Subject: a.ID, Kind: AppKind.Name(), Scope: a.Scope, Version: u.Latest,
			Actions: []inbox.Action{{Type: inbox.ActionOpenResource, Title: "Open", Target: string(a.ID)}},
			Access:  inbox.Access{Resource: &meta},
		})
	}
	stacks, err := listAll(ctx, svc.Store, StackKind, store.Query{})
	if err != nil {
		return nil, err
	}
	for _, s := range stacks {
		if s.Deleted() {
			continue
		}
		var waiting []string
		var latest []string
		var when time.Time
		for _, state := range s.Status.Services {
			u := m.updates.state(s.ID, state.Name, checkedImage(state.Image.Reference), state.Image.known(), state.Update)
			if u.Available {
				waiting = append(waiting, state.Name)
				latest = append(latest, u.Latest)
				if t := checkedAt(u); t.After(when) {
					when = t
				}
			}
		}
		if len(waiting) == 0 {
			continue
		}
		sort.Strings(waiting)
		meta := s.Meta
		out = append(out, inbox.Item{
			ID: "containers:update:" + string(s.ID), Category: inbox.CategoryUpdate, Severity: events.SeverityInfo,
			Code: "stack_update_available", Params: map[string]string{"name": s.Spec.Name, "services": strings.Join(waiting, ", ")},
			Title: "Updates for the stack " + s.Spec.Name + " are out", Message: "Newer images of " + strings.Join(waiting, ", ") + " are out.",
			Time: when, Subject: s.ID, Kind: StackKind.Name(), Scope: s.Scope, Version: strings.Join(latest, ","),
			Actions: []inbox.Action{{Type: inbox.ActionOpenResource, Title: "Open", Target: string(s.ID)}},
			Access:  inbox.Access{Resource: &meta},
		})
	}
	return out, nil
}

func checkedAt(u UpdateState) time.Time {
	if u.CheckedAt != nil {
		return *u.CheckedAt
	}
	return time.Time{}
}

// appArchive puts apps and stacks in the portable account archive and
// takes them back, and takes in apps other servers described, such as an
// Unraid server's.
type appArchive struct{ m *Module }

// Kinds implements capabilities.AccountArchive.
func (a *appArchive) Kinds() []string { return []string{AppKind.Name(), StackKind.Name()} }

// Types implements capabilities.AccountArchive.
func (a *appArchive) Types() []capabilities.ItemType {
	return []capabilities.ItemType{capabilities.ItemApp}
}

// dataName names a volume's data in an archive.
func dataName(volume string) string {
	n := strings.Trim(nameCleaner.ReplaceAllString(strings.ToLower(volume), "-"), "-")
	if n == "" || n[0] < 'a' || n[0] > 'z' {
		n = "v-" + n
	}
	if len(n) > 60 {
		n = n[:60]
	}
	return n
}

// sharedRoot is the deepest directory two paths are both in.
func sharedRoot(a, b string) string {
	pa, pb := strings.Split(strings.Trim(a, "/"), "/"), strings.Split(strings.Trim(b, "/"), "/")
	var out []string
	for i := 0; i < len(pa) && i < len(pb) && pa[i] == pb[i]; i++ {
		out = append(out, pa[i])
	}
	return "/" + strings.Join(out, "/")
}

// relTo is p relative to root.
func relTo(root, p string) string {
	if p == root {
		return "."
	}
	return strings.TrimPrefix(p, root+"/")
}

// archiveRoot is the directory both an owner's data and an archive are in,
// which packing and unpacking work inside.
func archiveRoot(data, dir string) (string, error) {
	root := sharedRoot(data, dir)
	if root != "/srv/racksail" && !under(root, "/srv/racksail") && !under(root, system.DataDisksDir) {
		return "", fmt.Errorf("%s and %s are on different disks; the archive has to be made where the app's data is", data, dir)
	}
	return root, nil
}

// Export implements capabilities.AccountArchive.
func (a *appArchive) Export(ctx context.Context, rd store.Reader, r *store.Resource, dir string) (capabilities.ArchiveExport, error) {
	switch r.Kind {
	case AppKind.Name():
		obj, err := AppKind.Decode(r)
		if err != nil {
			return capabilities.ArchiveExport{}, err
		}
		return a.exportApp(ctx, rd, obj, dir)
	case StackKind.Name():
		obj, err := StackKind.Decode(r)
		if err != nil {
			return capabilities.ArchiveExport{}, err
		}
		return a.exportStack(ctx, obj, dir)
	}
	return capabilities.ArchiveExport{}, fmt.Errorf("containers: %s isn't an app or a stack", r.ID)
}

// packSteps pack a directory into the archive.
func packSteps(source, dir, rel string, exclude ...string) ([]agent.Step, error) {
	root, err := archiveRoot(source, dir)
	if err != nil {
		return nil, err
	}
	dest := path.Join(dir, rel)
	return []agent.Step{
		agent.EnsureDir.Titled("Make "+path.Dir(dest), agent.EnsureDirInput{Path: path.Dir(dest), Mode: 0o700, Parents: true}),
		agent.CreateArchive.Titled("Pack "+source, agent.CreateArchiveInput{Root: root, Source: relTo(root, source), Dest: relTo(root, dest), Format: system.ArchiveFormat("tar.zst"), Mode: 0o600, Exclude: exclude}),
	}, nil
}

// shareKey is the key of the item the archive keeps a share volume's share
// as, which the export of the module that keeps shares gives it, whether
// that module is on or off, as the archive takes what modules kept either
// way. Without one, as for a share that is gone, the app's item leaves the
// volume out rather than name an item the archive doesn't have.
func (a *appArchive) shareKey(ctx context.Context, rd store.Reader, share store.ID, dir string) (string, bool) {
	svc := a.m.services()
	if svc == nil || rd == nil || !share.Valid() {
		return "", false
	}
	r, err := rd.Get(ctx, share)
	if err != nil || r.Kind != shareKind || r.Deleted() {
		return "", false
	}
	for _, p := range capabilities.Archive.Every(svc.Capabilities) {
		if !slices.Contains(p.Impl.Kinds(), r.Kind) {
			continue
		}
		out, err := p.Impl.Export(ctx, rd, r, dir)
		if err != nil {
			return "", false
		}
		for _, it := range out.Items {
			if it.Resource == share && it.Type == capabilities.ItemShare {
				return it.Key, true
			}
		}
	}
	return "", false
}

func (a *appArchive) secretOf(ctx context.Context, ref string) string {
	svc := a.m.services()
	if ref == "" || svc == nil || svc.Secrets == nil {
		return ""
	}
	v, err := svc.Secrets.Get(ctx, secrets.Ref(ref))
	if err != nil {
		return ""
	}
	return string(v)
}

func (a *appArchive) exportApp(ctx context.Context, rd store.Reader, obj *store.Object[AppSpec, AppStatus], dir string) (capabilities.ArchiveExport, error) {
	s := obj.Spec
	key := "app:" + s.Name
	item := capabilities.ArchiveItem{Type: capabilities.ItemApp, Key: key, Title: s.Name, Resource: obj.ID, App: &capabilities.AppItem{
		Name: s.Name, Image: s.Image, Env: s.Env,
	}}
	switch s.Network.Mode {
	case NetworkHost, NetworkNone:
		item.App.Network = s.Network.Mode
	case NetworkCustom:
		item.App.Network = "network"
	default:
		item.App.Network = "bridge"
	}
	for _, p := range s.Ports {
		// An item has no addresses, so a port published on two of them is
		// one there.
		if !slices.ContainsFunc(item.App.Ports, func(q capabilities.AppPort) bool { return p.Host != 0 && q.Host == p.Host && q.Protocol == p.Protocol }) {
			item.App.Ports = append(item.App.Ports, capabilities.AppPort{Host: p.Host, Container: p.Container, Protocol: p.Protocol})
		}
	}
	if s.Web != nil {
		item.App.WebPort = s.Web.Port
	}
	var out capabilities.ArchiveExport
	for _, v := range s.Volumes {
		switch v.Type {
		case VolumeData:
			if v.Exclude {
				continue
			}
			name := dataName(v.Name)
			rel := "data/containers/" + s.Name + "/" + name + ".tar.zst"
			item.Data = append(item.Data, capabilities.ItemData{Name: name, Type: capabilities.ContentAppData, Format: capabilities.FormatTar})
			item.App.Volumes = append(item.App.Volumes, capabilities.AppVolume{Data: name, Path: v.Path, ReadOnly: v.ReadOnly})
			out.Contents = append(out.Contents, capabilities.ArchiveContent{Type: capabilities.ContentAppData, Resource: obj.ID, Item: key, Name: name, Path: rel, Format: capabilities.FormatTar})
			steps, err := packSteps(path.Join(s.DataDir, v.Name), dir, rel)
			if err != nil {
				return capabilities.ArchiveExport{}, err
			}
			out.Steps = append(out.Steps, steps...)
		case VolumeShare:
			if key, ok := a.shareKey(ctx, rd, v.Share, dir); ok {
				item.App.Volumes = append(item.App.Volumes, capabilities.AppVolume{Share: key, Folder: v.Folder, Path: v.Path, ReadOnly: v.ReadOnly})
			}
		}
	}
	if value := a.secretOf(ctx, s.SecretEnv); value != "" {
		out.Secrets = append(out.Secrets, capabilities.ArchiveSecret{Item: key, Name: "spec.secretEnv", Value: value})
	}
	if s.Registry != nil {
		if value := a.secretOf(ctx, s.Registry.Password); value != "" {
			out.Secrets = append(out.Secrets, capabilities.ArchiveSecret{Item: key, Name: "spec.registry.password", Value: value})
		}
	}
	out.Items = []capabilities.ArchiveItem{item}
	return out, nil
}

func (a *appArchive) exportStack(ctx context.Context, obj *store.Object[StackSpec, StackStatus], dir string) (capabilities.ArchiveExport, error) {
	s := obj.Spec
	key := "app:" + s.Name
	// The item names the image of the stack's first service, for those
	// who list the archive. A stack that builds it has none, and neither has
	// a compose file that doesn't parse.
	var image string
	if p, err := ParseCompose([]byte(s.Compose), stackVars(s)); err == nil && len(p.Services) > 0 && capabilities.ValidImage(p.Services[0].Image) {
		image = p.Services[0].Image
	}
	item := capabilities.ArchiveItem{Type: capabilities.ItemApp, Key: key, Title: s.Name, Resource: obj.ID, App: &capabilities.AppItem{Name: s.Name, Image: image}}
	var out capabilities.ArchiveExport
	if s.DataDir != "" {
		rel := "data/containers/" + s.Name + "/files.tar.zst"
		item.Data = []capabilities.ItemData{{Name: "files", Type: capabilities.ContentAppData, Format: capabilities.FormatTar}}
		out.Contents = append(out.Contents, capabilities.ArchiveContent{Type: capabilities.ContentAppData, Resource: obj.ID, Item: key, Name: "files", Path: rel, Format: capabilities.FormatTar})
		// The secrets and configs the stack writes from its variables are
		// written again whenever it is applied, and stay out of the archive.
		steps, err := packSteps(s.DataDir, dir, rel, "/"+generatedDir)
		if err != nil {
			return capabilities.ArchiveExport{}, err
		}
		out.Steps = steps
	}
	if value := a.secretOf(ctx, s.SecretEnv); value != "" {
		out.Secrets = append(out.Secrets, capabilities.ArchiveSecret{Item: key, Name: "spec.secretEnv", Value: value})
	}
	if s.Registry != nil {
		if value := a.secretOf(ctx, s.Registry.Password); value != "" {
			out.Secrets = append(out.Secrets, capabilities.ArchiveSecret{Item: key, Name: "spec.registry.password", Value: value})
		}
	}
	out.Items = []capabilities.ArchiveItem{item}
	return out, nil
}

// unpackStep puts a volume's data from an archive in place: a tar is
// unpacked into the volume, a directory a migration copied is moved there,
// and data taken in place stays where it is.
func unpackStep(d capabilities.ImportData, dest string, owner system.Owner) (agent.Step, error) {
	if d.Unpacked {
		return MoveData.Titled("Move "+d.Path+" to "+dest, MoveDataInput{From: d.Path, To: dest}), nil
	}
	root, err := archiveRoot(d.Path, dest)
	if err != nil {
		return agent.Step{}, err
	}
	return agent.ExtractArchive.Titled("Unpack "+path.Base(d.Path)+" into "+dest, agent.ExtractArchiveInput{
		Root: root, Archive: relTo(root, d.Path), Dest: relTo(root, dest), Format: system.FormatOf(d.Path), Owner: owner, Merge: true,
	}), nil
}

// Import implements capabilities.AccountArchive.
func (a *appArchive) Import(ctx context.Context, rd store.Reader, req capabilities.ArchiveImport) (capabilities.ArchivePlan, error) {
	if err := req.Validate(); err != nil {
		return capabilities.ArchivePlan{}, err
	}
	plan := capabilities.ArchivePlan{IDs: map[string]store.ID{}}
	owner := system.Owner{}
	if req.Scope.Level == store.ScopeAccount {
		slug, err := accountSlug(ctx, rd, req.Scope)
		if err != nil {
			return capabilities.ArchivePlan{}, err
		}
		owner = system.Owner{User: slug, Group: slug}
	}
	nets := newImportNetworks()
	for _, it := range req.Items {
		if it.Type != capabilities.ItemApp || it.App == nil {
			continue
		}
		var err error
		if res, ok := req.Resources[it.Resource]; ok && res.Kind == StackKind.Name() {
			err = a.importStack(ctx, rd, req, it, res, owner, &plan)
		} else {
			err = a.importApp(ctx, rd, req, it, owner, &plan, nets)
		}
		if err != nil {
			if errors.Is(err, errSkip) {
				continue
			}
			return capabilities.ArchivePlan{}, err
		}
	}
	return plan, nil
}

// accountPortReason says why an account's import leaves out an app that
// publishes a port accounts can't.
func accountPortReason(port uint16) string {
	return fmt.Sprintf("it publishes port %d, and an account's apps publish ports from %d to %d", port, firstAccountPort, lastAccountPort)
}

// errSkip marks an item an import leaves out, with why in the plan.
var errSkip = errors.New("skipped")

// importedShares points the share volumes of an app's settings, as a
// Racksail archive keeps them, at the shares imported for the items its
// app item names them by, since the shares it mounted had other IDs where
// it came from. It says why when one of them wasn't imported.
func importedShares(spec *AppSpec, app *capabilities.AppItem, ids map[string]store.ID) (string, bool) {
	for i, v := range spec.Volumes {
		if v.Type != VolumeShare {
			continue
		}
		key := ""
		for _, iv := range app.Volumes {
			if iv.Path == v.Path && iv.Share != "" {
				key = iv.Share
			}
		}
		id, ok := ids[key]
		if key == "" || !ok {
			return "it mounts a share at " + v.Path + ", which isn't imported", false
		}
		spec.Volumes[i].Share = id
	}
	return "", true
}

func (a *appArchive) importApp(ctx context.Context, rd store.Reader, req capabilities.ArchiveImport, it capabilities.ArchiveItem, owner system.Owner, plan *capabilities.ArchivePlan, nets *importNetworks) error {
	var spec AppSpec
	fromTemplate := false
	if res, ok := req.Resources[it.Resource]; ok && res.Kind == AppKind.Name() {
		if err := json.Unmarshal(res.Spec, &spec); err != nil {
			return err
		}
		if reason, ok := importedShares(&spec, it.App, req.IDs); !ok {
			plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: reason})
			return errSkip
		}
	} else if imported, ok := templateOf(it.App); ok {
		// The source's own template says more than the item's fields:
		// devices, privileges, extra parameters, labels and networks.
		s, reason, err := nets.templateSpec(ctx, rd, req, it, imported)
		if err != nil {
			return err
		}
		if reason != "" {
			plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: reason})
			return errSkip
		}
		spec, fromTemplate = s, true
	} else {
		app := it.App
		if app.Image == "" {
			plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: "it doesn't say which container image it runs"})
			return errSkip
		}
		spec = AppSpec{Name: appName(app.Name), Image: app.Image, Env: app.Env, Source: "Imported from " + req.Source.Product}
		switch app.Network {
		case "host":
			spec.Network.Mode = NetworkHost
			spec.AcceptRisks = []string{RiskHostNetwork}
		case "none":
			spec.Network.Mode = NetworkNone
		default:
			spec.Network.Mode = NetworkBridge
		}
		for _, p := range app.Ports {
			proto := p.Protocol
			if proto == "" {
				proto = "tcp"
			}
			spec.Ports = append(spec.Ports, AppPort{Host: p.Host, Container: p.Container, Protocol: proto})
		}
		for _, v := range app.Volumes {
			switch {
			case v.Data != "":
				spec.Volumes = append(spec.Volumes, AppVolume{Type: VolumeData, Name: dataName(v.Data), Path: v.Path, ReadOnly: v.ReadOnly})
			case v.Share != "":
				id, ok := req.IDs[v.Share]
				if !ok {
					plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: "it mounts the share " + v.Share + ", which isn't imported"})
					return errSkip
				}
				spec.Volumes = append(spec.Volumes, AppVolume{Type: VolumeShare, Share: id, Folder: v.Folder, Path: v.Path, ReadOnly: v.ReadOnly})
			}
		}
		if app.WebPort != 0 && spec.Network.Mode != NetworkNone {
			spec.Web = &AppWeb{Port: app.WebPort, Scheme: "http"}
		}
	}
	risky := slices.ContainsFunc(spec.CapAdd, func(c string) bool { return slices.Contains(riskyCapabilities, strings.TrimPrefix(c, "CAP_")) })
	if req.Scope.Level == store.ScopeAccount && (spec.Network.Mode == NetworkHost || spec.Privileged || spec.DockerSocket || spec.GPU || len(spec.Devices) > 0 || risky) {
		plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: "it needs privileges only the server's own apps have"})
		return errSkip
	}
	if req.Scope.Level == store.ScopeAccount && slices.ContainsFunc(spec.Volumes, func(v AppVolume) bool { return v.Type == VolumeShare }) {
		plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: "it mounts a file share, which only the server's own apps can"})
		return errSkip
	}
	if req.Scope.Level == store.ScopeAccount {
		for _, p := range spec.Ports {
			if !accountPort(p.Host) {
				plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: accountPortReason(p.Host)})
				return errSkip
			}
		}
	}
	if spec.Network.Mode == NetworkCustom && !fromTemplate {
		// Networks don't travel with apps; the app joins the default one.
		spec.Network = AppNetwork{Mode: NetworkBridge}
	}
	if req.Scope.Level == store.ScopeAccount && spec.Network.Mode == NetworkCustom {
		// An account's apps join no network a migration made for the
		// server's.
		spec.Network = AppNetwork{Mode: NetworkBridge}
	}
	dir, err := defaultDataDir(ctx, rd, req.Scope, spec.Name)
	if err != nil {
		return err
	}
	spec.DataDir = dir
	if spec.Web != nil {
		spec.Web.LocalPort = 0
	}
	spec.SecretEnv, spec.Digest, spec.Refresh = "", "", 0
	if spec.Registry != nil {
		spec.Registry.Password = ""
	}
	if spec.Database != nil {
		// The database is made anew where the app goes; its data travels
		// with the databases module's part of the archive.
		spec.Database.ID = ""
	}
	var notes []capabilities.ItemNote
	if spec.Volumes, notes, err = a.foldersThere(ctx, req, it, spec); err != nil {
		return err
	}
	id := store.NewID(AppKind.Info().Prefix)
	change := changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), ID: id, Scope: req.Scope, Secrets: map[string]string{}}
	if v, ok := req.Secret(it.Key, "spec.secretEnv"); ok {
		change.Secrets["secretEnv"] = v
	}
	if v, ok := req.Secret(it.Key, "spec.registry.password"); ok && spec.Registry != nil {
		change.Secrets["registry.password"] = v
	}
	if len(change.Secrets) == 0 {
		change.Secrets = nil
	}
	var steps []agent.Step
	for i, v := range spec.Volumes {
		if v.Type != VolumeData {
			continue
		}
		dest := path.Join(spec.DataDir, v.Name)
		d, ok := req.DataOf(it.Key, v.Name)
		if !ok {
			for _, iv := range it.App.Volumes {
				if iv.Path == v.Path && iv.Data != "" {
					d, ok = req.DataOf(it.Key, iv.Data)
				}
			}
		}
		if !ok {
			continue
		}
		if d.InPlace {
			// Data on disks that became this server's stays where it is,
			// on a pool that is read-only until someone makes it writable
			// once the migration finishes, so the app waits stopped until
			// then rather than fail to write its own data.
			spec.Volumes[i] = AppVolume{Type: VolumeHost, Path: v.Path, Source: d.Path, ReadOnly: v.ReadOnly}
			spec.Stopped = true
			continue
		}
		step, err := unpackStep(d, dest, owner)
		if err != nil {
			return err
		}
		steps = append(steps, step)
	}
	if fromTemplate {
		// Templates of another product's server may clash with this one's
		// apps, or with each other, as two templates of one app do; such
		// an app is left out rather than stop the whole import.
		reason, err := nets.clash(ctx, rd, req.Scope, id, spec)
		if err != nil {
			return err
		}
		if reason != "" {
			plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: reason})
			return errSkip
		}
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	change.Spec = raw
	nets.planned(plan, it.Key, id, req.Scope, spec)
	plan.Changes = append(plan.Changes, change)
	plan.Steps = append(plan.Steps, steps...)
	plan.Notes = append(plan.Notes, notes...)
	plan.IDs[it.Key] = id
	return nil
}

// foldersThere leaves out the volumes of an app that mount a folder of a
// share taken in place where the share has no such folder, with a note of
// each: an Unraid server shows a share's files on every disk and pool
// together, and only those of one place come over with it. The disks may
// be read-only, so the folder can't be made there, and without it the
// app's container couldn't either. A folder of a share whose files are
// copied comes with them.
func (a *appArchive) foldersThere(ctx context.Context, req capabilities.ArchiveImport, it capabilities.ArchiveItem, spec AppSpec) ([]AppVolume, []capabilities.ItemNote, error) {
	var out []AppVolume
	var notes []capabilities.ItemNote
	for _, v := range spec.Volumes {
		iv, found := volumeAt(it.App.Volumes, v.Path)
		files, ok := req.DataOf(iv.Share, "files")
		svc := a.m.services()
		if v.Type != VolumeShare || v.Folder == "" || !found || !ok || !files.InPlace || svc == nil || svc.Agent == nil {
			out = append(out, v)
			continue
		}
		folder := path.Join(files.Path, v.Folder)
		info, err := agent.StatPath.Call(ctx, svc.Agent, agent.PathInput{Path: folder}, agent.CallOptions{})
		// What is there by way of a link isn't in the share, and no
		// container mounts it.
		link := errors.Is(err, agent.ErrInvalidInput)
		if err != nil && !link {
			return nil, nil, err
		}
		if !link && info.Exists && (info.Info.IsDir() || info.Info.Mode.IsRegular()) {
			out = append(out, v)
			continue
		}
		notes = append(notes, capabilities.ItemNote{Key: it.Key, Code: "app_folder_missing", Params: map[string]string{"app": spec.Name, "folder": folder, "path": v.Path},
			Message: fmt.Sprintf("%s mounts %s at %s, and there is no such folder, so it comes over without it; choose a folder for %s on its page", spec.Name, folder, v.Path, v.Path)})
	}
	return out, notes, nil
}

func (a *appArchive) importStack(ctx context.Context, rd store.Reader, req capabilities.ArchiveImport, it capabilities.ArchiveItem, res capabilities.ArchivedResource, owner system.Owner, plan *capabilities.ArchivePlan) error {
	var spec StackSpec
	if err := json.Unmarshal(res.Spec, &spec); err != nil {
		return err
	}
	if p, err := ParseCompose([]byte(spec.Compose), stackVars(spec)); err == nil && req.Scope.Level == store.ScopeAccount {
		for _, svc := range p.Services {
			for _, pt := range svc.Ports {
				if !accountPort(pt.Host) {
					plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: accountPortReason(pt.Host)})
					return errSkip
				}
			}
		}
	}
	dir, err := defaultDataDir(ctx, rd, req.Scope, spec.Name)
	if err != nil {
		return err
	}
	spec.DataDir, spec.SecretEnv, spec.Digests, spec.Refresh = dir, "", nil, 0
	for i := range spec.Web {
		spec.Web[i].LocalPort = 0
	}
	if spec.Registry != nil {
		spec.Registry.Password = ""
	}
	id := store.NewID(StackKind.Info().Prefix)
	change := changeset.Change{Op: changeset.OpCreate, Kind: StackKind.Name(), ID: id, Scope: req.Scope, Secrets: map[string]string{}}
	if v, ok := req.Secret(it.Key, "spec.secretEnv"); ok {
		change.Secrets["secretEnv"] = v
	}
	if v, ok := req.Secret(it.Key, "spec.registry.password"); ok && spec.Registry != nil {
		change.Secrets["registry.password"] = v
	}
	if len(change.Secrets) == 0 {
		change.Secrets = nil
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	change.Spec = raw
	plan.Changes = append(plan.Changes, change)
	plan.IDs[it.Key] = id
	if d, ok := req.DataOf(it.Key, "files"); ok && !d.InPlace {
		step, err := unpackStep(d, spec.DataDir, owner)
		if err != nil {
			return err
		}
		plan.Steps = append(plan.Steps, step)
	}
	return nil
}

// MoveDataInput moves a directory a migration copied into an app's data.
type MoveDataInput struct {
	From string `json:"from" doc:"The directory the migration copied"`
	To   string `json:"to" doc:"The app's volume it becomes"`
}

// Validate implements agent.Input.
func (in MoveDataInput) Validate() error {
	for _, p := range []string{in.From, in.To} {
		if !path.IsAbs(p) || path.Clean(p) != p || !(under(p, "/srv/racksail") || under(p, system.DataDisksDir)) {
			return fmt.Errorf("%s isn't a directory below /srv/racksail or a data disk", p)
		}
		if reservedAgentPath(p) || under(p, system.RunDir) {
			return fmt.Errorf("%s is Racksail's own", p)
		}
	}
	return nil
}

// dataRoot is the directory a path of app data is reached beneath: a data
// disk's mount point, or Racksail's own directory.
func dataRoot(p string) string {
	if under(p, system.DataDisksDir) {
		return system.DataDisksDir
	}
	return "/srv/racksail"
}

// MoveData moves a directory into place, on the same file system.
var MoveData = agent.Register(agent.Def[MoveDataInput, agent.Result]{
	Name:        "containers.MoveData",
	Summary:     "Move copied data into an app's volume",
	Description: "Moves a directory a migration copied into the volume of the app it belongs to; both have to be on one file system. A volume that already has data is left as it is.",
	Effects: func(in MoveDataInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "move", Target: in.To, Detail: "from " + in.From}}
	},
	Run: func(ctx context.Context, env *agent.Env, in MoveDataInput) (agent.Result, error) {
		// Accounts own directories below the root, so the move follows no
		// link of theirs on the way.
		root := dataRoot(in.To)
		if dataRoot(in.From) != root {
			return agent.Result{}, fmt.Errorf("%s and %s have to be on one file system: %w", in.From, in.To, system.ErrInvalid)
		}
		files := env.System.Files.Beneath(root)
		if entries, err := files.ReadDir(ctx, in.To); err == nil && len(entries) > 0 {
			return agent.Unchanged(), nil
		}
		if _, err := files.Stat(ctx, in.From); err != nil {
			return agent.Result{}, err
		}
		effect := system.Effect{Type: system.EffectFile, Action: "move", Target: in.To, Detail: "from " + in.From}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if _, err := files.Stat(ctx, in.To); err == nil {
			if err := files.Remove(ctx, in.To); err != nil {
				return agent.Result{}, err
			}
		} else if parent := path.Dir(in.To); parent != "" {
			if _, err := files.Stat(ctx, parent); errors.Is(err, system.ErrNotFound) {
				if err := files.Mkdir(ctx, parent, 0o755, system.Owner{}); err != nil {
					return agent.Result{}, err
				}
			}
		}
		if err := files.Rename(ctx, in.From, in.To); err != nil {
			return agent.Result{}, fmt.Errorf("moving %s to %s, which have to be on one file system: %w", in.From, in.To, err)
		}
		return agent.Changed(effect), nil
	},
})
