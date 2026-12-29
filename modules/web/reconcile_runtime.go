package web

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// runtimeReconciler installs runtimes and tools the first time a site needs
// them, keeps their patch releases current and removes them once no site
// needs them.
type runtimeReconciler struct{ m *Module }

var _ reconcile.Notifier = (*runtimeReconciler)(nil)

func (r *runtimeReconciler) Kind() string { return Runtime.Name() }

// Installing runs package managers, which take one change at a time.
func (r *runtimeReconciler) Concurrency() int { return 1 }

// Notify has the sites on a runtime that moved to a new patch release
// reconciled again, which restarts them on it, once the runtime's status
// says so: their reconcile reads the release there, and one that read it
// before would go on naming the release before until the resync.
func (r *runtimeReconciler) Notify(_ context.Context, before *store.Resource, _ json.RawMessage) []reconcile.Dependent {
	sites, ok := r.m.restarts.LoadAndDelete(before.ID)
	if !ok {
		return nil
	}
	var out []reconcile.Dependent
	for _, id := range sites.([]store.ID) {
		out = append(out, reconcile.Dependent{ID: id, Reason: "its runtime moved to a new patch release"})
	}
	return out
}

// patchOf is the patch release a runtime installs: the one it pins, or
// else the newest of Racksail's pin and, for Node.js, the release
// nodejs.org offers that sites may move to.
func patchOf(spec RuntimeSpec, st RuntimeStatusFull) string {
	if spec.Patch != "" {
		return spec.Patch
	}
	info, _ := runtimeInfo(spec.Name)
	line, _ := info.line(spec.Version)
	if spec.Name == RuntimeNode && strings.HasPrefix(st.Latest, spec.Version+".") && comparePatch(st.Latest, line.Patch) > 0 {
		return st.Latest
	}
	return line.Patch
}

// packagesOf are the Debian packages of a runtime.
func packagesOf(spec RuntimeSpec) []string {
	switch spec.Name {
	case RuntimePHP:
		pkgs := phpPackages(spec.Version)
		for _, ext := range spec.Extensions {
			pkgs = append(pkgs, phpExtensionPackage(spec.Version, ext))
		}
		return pkgs
	}
	return slices.Clone(debianPackages[spec.Name])
}

// runtimeInPlace reports whether a runtime or tool is installed on the
// server an agent runs on: its packages, or the directory its version
// points at, at spec's patch when it names one. When another patch is
// there, it says which.
func runtimeInPlace(ctx context.Context, client agent.Client, spec RuntimeSpec) (bool, string, error) {
	info, ok := runtimeInfo(spec.Name)
	if !ok {
		return false, "", fmt.Errorf("unknown runtime %s", spec.Name)
	}
	at := runtimeDir(spec.Name, spec.Version)
	switch info.Source {
	case "apt":
		pkgs := packagesOf(spec)
		q, err := agent.QueryPackages.Call(ctx, client, agent.QueryPackagesInput{Names: pkgs, InstalledOnly: true}, agent.CallOptions{})
		if err != nil {
			return false, "", err
		}
		for _, name := range pkgs {
			if !slices.ContainsFunc(q.Installed, func(p system.Package) bool { return p.Name == name }) {
				return false, "", nil
			}
		}
		return true, "", nil
	case "uv":
		at = path.Join(at, "current")
	}
	st, err := agent.StatPath.Call(ctx, client, agent.PathInput{Path: at}, agent.CallOptions{})
	if err != nil || !st.Exists {
		return false, "", err
	}
	if spec.Patch != "" && st.Info.IsSymlink() && st.Info.Target != spec.Patch {
		return false, st.Info.Target, nil
	}
	return true, "", nil
}

// QuietUnitsInput names units packages start that Racksail keeps stopped.
type QuietUnitsInput struct {
	Units []string `json:"units" doc:"The units"`
}

// Validate allows only the services of PHP and Apache's packages.
func (in QuietUnitsInput) Validate() error {
	for _, u := range in.Units {
		ok := u == "apache2.service" || u == "apache-htcacheclean.service" ||
			strings.HasPrefix(u, "php") && strings.HasSuffix(u, "-fpm.service") && system.ValidUnitName(u)
		if !ok {
			return fmt.Errorf("%q isn't a service Racksail keeps stopped", u)
		}
	}
	return nil
}

// QuietUnits stops and disables the services packages start on their own,
// since every site runs its own PHP and every account its own Apache.
// Units that aren't installed are left alone.
var QuietUnits = agent.Register(agent.Def[QuietUnitsInput, agent.Result]{
	Name:        "web.QuietUnits",
	Summary:     "Keep packages' own services stopped",
	Description: "Stops and disables the system-wide PHP-FPM and Apache services their packages start, when they are installed.",
	Effects: func(in QuietUnitsInput) []system.Effect {
		var out []system.Effect
		for _, u := range in.Units {
			out = append(out, system.Effect{Type: system.EffectService, Action: "disable", Target: u})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in QuietUnitsInput) (agent.Result, error) {
		units := env.System.Units
		var effects []system.Effect
		for _, u := range in.Units {
			st, err := units.Status(ctx, u)
			if err != nil || st.LoadState == "not-found" {
				continue
			}
			if st.Active() {
				effects = append(effects, system.Effect{Type: system.EffectService, Action: "stop", Target: u})
				if !env.Check {
					if err := units.Stop(ctx, u); err != nil {
						return agent.Result{}, err
					}
				}
			}
			if st.UnitFileState == "enabled" {
				effects = append(effects, system.Effect{Type: system.EffectService, Action: "disable", Target: u})
				if !env.Check {
					if err := units.Disable(ctx, u); err != nil {
						return agent.Result{}, err
					}
				}
			}
		}
		if len(effects) == 0 {
			return agent.Unchanged(), nil
		}
		return agent.Changed(effects...), nil
	},
})

// Plan implements reconcile.Reconciler.
func (r *runtimeReconciler) Plan(ctx context.Context, req reconcile.Request) (reconcile.Plan, error) {
	obj, err := Runtime.Decode(req.Resource)
	if err != nil {
		return reconcile.Plan{}, err
	}
	spec := obj.Spec
	info, ok := runtimeInfo(spec.Name)
	if !ok {
		return reconcile.Plan{}, fmt.Errorf("unknown runtime %s", spec.Name)
	}
	if obj.Deleted() {
		return r.planRemove(ctx, obj, req, info)
	}
	steps, err := runtimeInstallSteps(spec, obj.Status, req.Facts.Arch)
	if err != nil {
		return reconcile.Plan{}, err
	}
	// A line that follows its vendor looks for new patch releases once it
	// is installed; one that pins a patch stays on it.
	if spec.Name == RuntimeNode && spec.Patch == "" && obj.Status.Installed && nodeCheckDue(obj.Status, time.Now()) {
		steps = append(steps, NodeReleases.Titled("Look for new releases of "+info.Title+" "+spec.Version, NodeReleasesInput{Line: spec.Version}))
	}
	return reconcile.Plan{Steps: steps}, nil
}

// runtimeInstallSteps install a runtime, or check it is in place. Each
// step does nothing when its part is there already, so a site that needs
// a runtime before the runtime's own reconcile has run plans them too.
func runtimeInstallSteps(spec RuntimeSpec, st RuntimeStatusFull, arch string) ([]agent.Step, error) {
	info, ok := runtimeInfo(spec.Name)
	if !ok {
		return nil, fmt.Errorf("unknown runtime %s", spec.Name)
	}
	if spec.Build != "" {
		return []agent.Step{CheckBundle.Step(BundleInput{Build: spec.Build})}, nil
	}
	if arch == "" {
		arch = "amd64"
	}
	var steps []agent.Step
	switch info.Source {
	case "apt":
		pkgs := packagesOf(spec)
		if spec.Name == RuntimePHP {
			steps = append(steps, agent.EnsureAptSource.Step(agent.SourceInput{Name: surySource().Name}))
		}
		if !st.Installed || !sameStrings(st.Packages, pkgs) {
			steps = append(steps, agent.UpdatePackageIndex.Step(agent.Empty{}))
		}
		steps = append(steps, agent.InstallPackages.Titled("Install "+info.Title+" "+spec.Version, agent.InstallPackagesInput{Packages: packageRequests(pkgs)}))
		if quiet := systemUnits(spec.Name, spec.Version); len(quiet) > 0 {
			steps = append(steps, QuietUnits.Step(QuietUnitsInput{Units: quiet}))
		}
	case "archive":
		patch := patchOf(spec, st)
		archive, err := archiveFor(spec.Name, patch, arch)
		if err != nil {
			return nil, err
		}
		steps = append(steps,
			agent.InstallArchive.Titled("Install "+info.Title+" "+patch, agent.InstallArchiveInput{Archive: archive}),
			agent.EnsureSymlink.Titled("Point "+info.Title+" "+spec.Version+" at "+patch, agent.EnsureSymlinkInput{Path: runtimeDir(spec.Name, spec.Version), Target: patch}),
		)
		if old := st.Patch; old != "" && old != patch {
			steps = append(steps, agent.RemovePath.Titled("Remove "+info.Title+" "+old, agent.RemovePathInput{Path: runtimeDir(spec.Name, old), Recursive: true}))
		}
	case "uv":
		uvLine := runtimesUV()
		archive, err := archiveFor(RuntimeUV, uvLine.Patch, arch)
		if err != nil {
			return nil, err
		}
		steps = append(steps,
			agent.InstallArchive.Titled("Install uv "+uvLine.Patch, agent.InstallArchiveInput{Archive: archive}),
			agent.EnsureSymlink.Step(agent.EnsureSymlinkInput{Path: runtimeDir(RuntimeUV, uvLine.Version), Target: uvLine.Patch}),
			InstallPython.Titled("Install Python "+spec.Version, InstallPythonInput{UV: path.Join(runtimeDir(RuntimeUV, uvLine.Patch), "uv"), Line: spec.Version}),
		)
	case "file":
		patch := patchOf(spec, st)
		f, ok := pinnedFiles[spec.Name][patch]
		if !ok {
			return nil, fmt.Errorf("%s %s isn't available", info.Title, patch)
		}
		steps = append(steps,
			agent.InstallArchive.Titled("Install "+info.Title+" "+patch, agent.InstallArchiveInput{Archive: system.Archive{
				URL: f.url, SHA256: f.sha256, Size: f.size, Format: system.FormatFile, File: f.name, Dest: runtimeDir(spec.Name, patch),
			}}),
			agent.EnsureSymlink.Step(agent.EnsureSymlinkInput{Path: runtimeDir(spec.Name, spec.Version), Target: patch}),
		)
		if old := st.Patch; old != "" && old != patch {
			steps = append(steps, agent.RemovePath.Step(agent.RemovePathInput{Path: runtimeDir(spec.Name, old), Recursive: true}))
		}
	}
	return steps, nil
}

// runtimesUV is the uv line Python is installed with.
func runtimesUV() Line {
	info, _ := runtimeInfo(RuntimeUV)
	return info.defaultLine()
}

func sameStrings(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// planRemove uninstalls a runtime no site needs any more, leaving what
// other runtimes share: the PHP repository while another PHP line uses it,
// and uv while a Python line does.
func (r *runtimeReconciler) planRemove(ctx context.Context, obj *store.Object[RuntimeSpec, RuntimeStatusFull], req reconcile.Request, info RuntimeInfo) (reconcile.Plan, error) {
	spec := obj.Spec
	if spec.Build != "" {
		// The builder keeps its bundles.
		return reconcile.Plan{}, nil
	}
	others, _, err := Runtime.List(ctx, req.Read, store.Query{Kind: Runtime.Name(), Limit: store.MaxLimit})
	if err != nil {
		return reconcile.Plan{}, err
	}
	otherOf := func(name string) bool {
		return slices.ContainsFunc(others, func(o *store.Object[RuntimeSpec, RuntimeStatusFull]) bool {
			return o.ID != obj.ID && !o.Deleted() && o.Spec.Name == name && o.Spec.Build == ""
		})
	}
	var steps []agent.Step
	switch info.Source {
	case "apt":
		// The repository goes first: apt does nothing at all while one that
		// the server's own sources have too keeps it from reading them.
		if spec.Name == RuntimePHP && !otherOf(RuntimePHP) {
			steps = append(steps, agent.RemoveAptSource.Step(agent.SourceInput{Name: surySource().Name}))
		}
		if pkgs := packagesOf(spec); len(pkgs) > 0 {
			steps = append(steps, agent.RemovePackages.Titled("Remove "+info.Title+" "+spec.Version, agent.RemovePackagesInput{Names: pkgs, Purge: true}))
		}
	case "archive", "file":
		patch := obj.Status.Patch
		if patch == "" {
			patch = patchOf(spec, obj.Status)
		}
		steps = append(steps,
			agent.RemovePath.Step(agent.RemovePathInput{Path: runtimeDir(spec.Name, spec.Version)}),
			agent.RemovePath.Titled("Remove "+info.Title+" "+patch, agent.RemovePathInput{Path: runtimeDir(spec.Name, patch), Recursive: true}),
		)
	case "uv":
		steps = append(steps, agent.RemovePath.Titled("Remove Python "+spec.Version, agent.RemovePathInput{Path: runtimeDir(RuntimePython, spec.Version), Recursive: true}))
		if !otherOf(RuntimePython) && !otherOf(RuntimeUV) {
			uv := runtimesUV()
			steps = append(steps,
				agent.RemovePath.Step(agent.RemovePathInput{Path: runtimeDir(RuntimeUV, uv.Version)}),
				agent.RemovePath.Step(agent.RemovePathInput{Path: runtimeDir(RuntimeUV, uv.Patch), Recursive: true}),
			)
		}
	}
	if info.Source != "apt" {
		prune := []string{path.Join(runtimesDir, spec.Name)}
		if info.Source == "uv" {
			prune = append(prune, path.Join(runtimesDir, RuntimeUV))
		}
		steps = append(steps, PruneEmpty.Step(EmptyDirsInput{Paths: prune}))
	}
	return reconcile.Plan{Steps: steps}, nil
}

// Apply implements reconcile.Reconciler.
func (r *runtimeReconciler) Apply(ctx context.Context, req reconcile.Request, plan reconcile.Plan, ex reconcile.Executor) (any, error) {
	obj, err := Runtime.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	st := obj.Status
	now := time.Now()
	results, runErr := ex.Run(ctx, plan.Steps)
	if obj.Deleted() {
		if runErr == nil {
			r.removeElsewhere(ctx, obj, plan.Steps)
		}
		err := reconcile.ApplySteps(ctx, obj.Generation, reconcile.Plan{}, failedRun{runErr}, &st.Status, now)
		return st, err
	}
	info, _ := runtimeInfo(obj.Spec.Name)
	line, _ := info.line(obj.Spec.Version)
	st.EOL, st.Legacy = line.EOL, line.Legacy(now)
	previous := st.Patch
	// What the plan installed, worked out from the status it was planned
	// with, before what this apply learns of new releases.
	installed := patchOf(obj.Spec, obj.Status)
	if runErr == nil {
		switch {
		case obj.Spec.Build != "":
			for _, res := range results {
				var b BundleState
				if res.Step.Op == CheckBundle.Name() && json.Unmarshal(res.Output, &b) == nil {
					st.Path, st.Installed = b.Path, b.Ready
					if !b.Ready {
						runErr = ErrBundleMissing.New("build", obj.Spec.Build)
					}
				}
			}
		case info.Source == "apt":
			st.Packages, st.Path, st.Installed = packagesOf(obj.Spec), "/usr", true
		case info.Source == "uv":
			for _, res := range results {
				var p PythonInstall
				if res.Step.Op == InstallPython.Name() && json.Unmarshal(res.Output, &p) == nil && p.Patch != "" {
					st.Patch = p.Patch
				}
			}
			st.Path, st.Installed = runtimeDir(RuntimePython, obj.Spec.Version), true
		default:
			st.Patch, st.Path, st.Installed = installed, runtimeDir(obj.Spec.Name, obj.Spec.Version), true
		}
		if st.Installed && st.InstalledAt == nil {
			t := now.UTC()
			st.InstalledAt = &t
		}
		learnReleases(&st, results, now)
	}
	err = reconcile.ApplySteps(ctx, obj.Generation, reconcile.Plan{}, failedRun{runErr}, &st.Status, now)
	if err != nil {
		return st, err
	}
	if previous != "" && previous != st.Patch {
		// Notify has the sites reconciled once this status is stored.
		sites := r.sitesOn(ctx, req.Read, obj.Spec)
		r.m.restarts.Store(obj.ID, sites)
		r.m.publish(ctx, eventRuntimeUpdated, events.Event{Subject: obj.ID, Kind: Runtime.Name(), Scope: obj.Scope,
			Message: info.Title + " " + obj.Spec.Version + " moved from " + previous + " to " + st.Patch + "."},
			RuntimeUpdated{Runtime: obj.Spec.Name, Version: obj.Spec.Version, From: previous, To: st.Patch, Sites: len(sites)})
	}
	if next := patchOf(obj.Spec, st); st.Installed && st.Patch != "" && next != st.Patch {
		// A newer release is there to move to; the next reconcile installs it.
		r.m.svc().Modules.Enqueue(obj.ID, info.Title+" "+next+" is out")
	}
	return st, nil
}

// removeElsewhere takes a runtime no site needs any more off the other
// servers of the cluster, where their sites installed it, as steps took it
// off the panel's own server: for a runtime kept in a directory per patch
// release, with the release a server's line still leads to when that is
// an older one. A server that doesn't answer keeps it.
func (r *runtimeReconciler) removeElsewhere(ctx context.Context, obj *store.Object[RuntimeSpec, RuntimeStatusFull], steps []agent.Step) {
	svc := r.m.svc()
	if svc == nil || svc.Capabilities == nil || len(steps) == 0 {
		return
	}
	info, _ := runtimeInfo(obj.Spec.Name)
	for _, server := range edgeServers(ctx, svc) {
		if server.ID == "" {
			continue
		}
		if !server.Online {
			r.m.log().Warn("leaving a runtime no site needs on a server that doesn't answer", "runtime", obj.ID, "server", server.Name)
			continue
		}
		client, err := r.m.agentOf(ctx, svc, server.ID)
		if err != nil {
			r.m.log().Warn("removing a runtime no site needs from another server", "runtime", obj.ID, "server", server.Name, "error", err)
			continue
		}
		run := steps
		if info.Source == "archive" || info.Source == "file" {
			spec := obj.Spec
			if spec.Patch = obj.Status.Patch; spec.Patch == "" {
				spec.Patch = patchOf(obj.Spec, obj.Status)
			}
			if in, old, err := runtimeInPlace(ctx, client, spec); err == nil && !in && old != "" && path.Base(old) == old && old != "." && old != ".." {
				run = append([]agent.Step{agent.RemovePath.Titled("Remove "+info.Title+" "+old, agent.RemovePathInput{Path: runtimeDir(spec.Name, old), Recursive: true})}, steps...)
			}
		}
		if _, err := agent.Execute(ctx, client, run, agent.CallOptions{Owner: obj.ID}, nil); err != nil {
			r.m.log().Warn("removing a runtime no site needs from another server", "runtime", obj.ID, "server", server.Name, "error", err)
		}
	}
}

// learnReleases records what the vendor's list of releases said.
func learnReleases(st *RuntimeStatusFull, results []agent.StepResult, now time.Time) {
	for _, res := range results {
		if res.Step.Op != NodeReleases.Name() {
			continue
		}
		var list NodeReleaseList
		if json.Unmarshal(res.Output, &list) != nil {
			continue
		}
		t := now.UTC()
		st.CheckedAt, st.CheckError = &t, list.Error
		if p := eligiblePatch(list.Releases, now); p != "" && (st.Latest == "" || comparePatch(p, st.Latest) > 0) {
			st.Latest = p
		}
	}
}

// sitesOn lists the sites on a runtime, which restart on its new patch
// release once reconciled again.
func (r *runtimeReconciler) sitesOn(ctx context.Context, rd store.Reader, spec RuntimeSpec) []store.ID {
	var out []store.ID
	q := store.Query{Kind: Site.Name(), Limit: store.MaxLimit}
	for {
		page, err := rd.List(ctx, q)
		if err != nil {
			return out
		}
		for _, res := range page.Items {
			s, err := Site.Decode(res)
			if err != nil || s.Deleted() {
				continue
			}
			if runtimeNameOf(s.Spec) == spec.Name && s.Spec.Runtime.Version == spec.Version && s.Spec.Runtime.Build == spec.Build && !buildsRuntime(s.Spec) {
				out = append(out, s.ID)
			}
		}
		if page.Next == "" {
			return out
		}
		q.Cursor = page.Next
	}
}

// packageRequests asks for packages at whatever version their source
// pins.
func packageRequests(names []string) []system.PackageRequest {
	out := make([]system.PackageRequest, len(names))
	for i, n := range names {
		out[i] = system.PackageRequest{Name: n}
	}
	return out
}
