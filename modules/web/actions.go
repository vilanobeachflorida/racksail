package web

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The actions of sites: deploying, rolling back, restarting, suspending,
// the page cache, tools, scheduled jobs, domains and staging.

// programsOf says how the programs commands name run for a site, without
// the paths that depend on where they run.
func programsOf(c *siteConfig) map[string][]string {
	out := map[string][]string{}
	php := c.phpProgram()
	tool := func(name, file string) string {
		if t := c.Tools[name]; t != nil {
			return path.Join(t.Dir, file)
		}
		info, _ := runtimeInfo(name)
		return path.Join(runtimeDir(name, info.defaultLine().Version), file)
	}
	out["php"] = []string{php}
	out["composer"] = []string{php, tool(RuntimeComposer, "composer.phar")}
	out["wp"] = []string{php, tool(RuntimeWPCLI, "wp-cli.phar")}
	out["artisan"] = []string{php}
	out["uv"] = []string{tool(RuntimeUV, "uv")}
	if rt := c.Runtime; rt != nil {
		switch rt.Name {
		case RuntimeNode:
			for _, p := range []string{"node", "npm", "npx"} {
				out[p] = []string{path.Join(rt.Dir, "bin", p)}
			}
		case RuntimeBun:
			out["bun"] = []string{path.Join(rt.Dir, "bun")}
			out["bunx"] = []string{path.Join(rt.Dir, "bun"), "x"}
		case RuntimeDeno:
			out["deno"] = []string{path.Join(rt.Dir, "deno")}
		case RuntimePython:
			out["python"] = []string{pythonOf(rt)}
			out["python3"] = out["python"]
		case RuntimeRuby:
			for _, p := range []string{"bundle", "gem", "rake"} {
				if rt.Build != "" {
					out[p] = []string{path.Join(rt.Dir, "bin", p)}
				} else {
					out[p] = []string{"/usr/bin/" + p}
				}
			}
			out["ruby"] = []string{"/usr/bin/ruby3.3"}
			if rt.Build != "" {
				out["ruby"] = []string{path.Join(rt.Dir, "bin", "ruby")}
			}
		}
	}
	return out
}

// sandboxRun is how a site's builds, hooks and tools run.
func sandboxRun(c *siteConfig, spec SiteSpec) SandboxRun {
	run := SandboxRun{
		Site: c.siteDir(), EnvFile: c.envFilePath(),
		Env:      map[string]string{"PATH": c.Env["PATH"], "HOME": c.Env["HOME"], "TMPDIR": c.Env["TMPDIR"], "CI": "1"},
		MemoryMB: spec.Build.MemoryMB, CPUPercent: spec.Build.CPUPercent, Timeout: time.Duration(spec.Build.TimeoutMinutes) * time.Minute,
		Legacy: c.Legacy, JIT: c.allowsWriteExecute(),
	}
	if c.Runtime != nil && strings.HasPrefix(c.Runtime.Dir, system.RuntimesDir+"/") {
		run.ReadOnly = append(run.ReadOnly, c.Runtime.Dir)
	}
	for _, t := range slices.Sorted(mapsKeys(c.Tools)) {
		if dir := c.Tools[t].Dir; strings.HasPrefix(dir, system.RuntimesDir+"/") {
			run.ReadOnly = append(run.ReadOnly, dir)
		}
	}
	return run
}

func mapsKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// parseCommands splits a list of commands.
func parseCommands(lines []string) ([][]string, error) {
	var out [][]string
	for _, l := range lines {
		words, err := checkCommand(l)
		if err != nil {
			return nil, fmt.Errorf("%q: %w", l, err)
		}
		out = append(out, words)
	}
	return out, nil
}

// nextRelease is the ID the next release of a site gets.
func nextRelease(st SiteStatus, spec SiteSpec) string {
	n := releaseNumber(spec.Release)
	for _, r := range st.Releases {
		n = max(n, releaseNumber(r.ID))
	}
	n = max(n, releaseNumber(st.Release))
	return "r" + strconv.Itoa(n+1)
}

// serviceUnits are the services that run a site, split into those that
// reload and those that restart.
func serviceUnits(c *siteConfig, units []string) (restart, reload []string) {
	for _, u := range units {
		role := roleOf(c.Base, u)
		switch {
		case !strings.HasSuffix(u, ".service"), role == roleProxy, role == roleJob:
		case (c.Stack == StackPHP || c.Stack == StackApache) && u == c.Base+".service":
			reload = append(reload, u)
		default:
			restart = append(restart, u)
		}
	}
	return restart, reload
}

// PlanAction implements reconcile.ActionPlanner.
func (r *siteReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Site.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	switch req.Action {
	case actionSuspend:
		var in SuspendInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		spec := obj.Spec
		spec.Suspended = &Suspension{Reason: in.Reason, Message: in.Message}
		return specPlan(spec)
	case actionUnsuspend:
		spec := obj.Spec
		spec.Suspended = nil
		return specPlan(spec)
	case actionPurgeCache, actionVerifyDomains, actionRun:
		// These do their work in the panel once applied.
		var in RunInput
		if req.Action == actionRun {
			if err := decodeInput(req.Input, &in); err != nil {
				return reconcile.ActionPlan{}, err
			}
			if err := r.m.mayRun(ctx, req.Read, obj.ID, obj.Spec.Name); err != nil {
				return reconcile.ActionPlan{}, err
			}
		}
		return reconcile.ActionPlan{}, nil
	}
	if err := r.m.mayRun(ctx, req.Read, obj.ID, obj.Spec.Name); err != nil {
		return reconcile.ActionPlan{}, err
	}
	c, _, err := r.config(ctx, obj, req.Request)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	if c.Runtime.waiting() {
		// What these run, run on the runtime the builder hasn't made yet.
		return reconcile.ActionPlan{}, ErrBuildWaiting.New("site", obj.Spec.Name, "runtime", runtimeTitle(c.Runtime))
	}
	site := c.siteDir()
	switch req.Action {
	case actionDeploy:
		var in DeployInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		return r.planDeploy(ctx, obj, req.Request, c, in)
	case actionRollback:
		var in RollbackInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		if in.Release == "" {
			in.Release = previousRelease(obj.Status.Releases, obj.Status.Release)
		}
		if in.Release == "" || !slices.ContainsFunc(obj.Status.Releases, func(rel Release) bool { return rel.ID == in.Release && rel.Ready }) {
			return reconcile.ActionPlan{}, ErrNoRelease.New("site", obj.Spec.Name, "release", in.Release)
		}
		restart, reload := serviceUnits(c, obj.Status.Units)
		spec := obj.Spec
		spec.Release = in.Release
		plan, err := specPlan(spec)
		plan.Plan.Steps = []agent.Step{
			SwitchRelease.Titled("Make release "+in.Release+" live", SwitchInput{Site: site, Release: in.Release}),
			RestartRolling.Step(RestartInput{Units: restart, Reload: reload}),
		}
		return plan, err
	case actionRestart:
		restart, reload := serviceUnits(c, obj.Status.Units)
		// A restart restarts PHP too, rather than reloading it.
		return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{RestartRolling.Step(RestartInput{Units: append(restart, reload...)})}}}, nil
	case actionRunSchedule:
		var in RunScheduleInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		if !slices.ContainsFunc(c.Jobs, func(j jobConfig) bool { return j.Name == in.Name }) {
			return reconcile.ActionPlan{}, fmt.Errorf("%s has no scheduled job %s", obj.Spec.Name, in.Name)
		}
		return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{agent.StartUnit.Titled("Run "+in.Name, agent.UnitInput{Name: c.Base + "-job-" + in.Name + ".service"})}}}, nil
	case actionPush, actionRefresh:
		var in PushInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		return r.planTransfer(ctx, obj, req.Request, c, in, req.Action == actionPush)
	}
	return reconcile.ActionPlan{}, fmt.Errorf("sites have no action %s", req.Action)
}

// specPlan is an action that only changes the settings.
func specPlan(spec SiteSpec) (reconcile.ActionPlan, error) {
	b, err := json.Marshal(spec)
	return reconcile.ActionPlan{Spec: b}, err
}

func decodeInput(raw json.RawMessage, v any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return json.Unmarshal(raw, v)
}

// planDeploy plans a deploy: the new release's files, its build, the hooks,
// the switch and the restart, then pruning old releases.
func (r *siteReconciler) planDeploy(ctx context.Context, obj *store.Object[SiteSpec, SiteStatus], req reconcile.Request, c *siteConfig, in DeployInput) (reconcile.ActionPlan, error) {
	steps, id, err := r.deploySteps(ctx, obj, req, c, in, true)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	spec := obj.Spec
	spec.Release = id
	plan, err := specPlan(spec)
	plan.Plan.Steps = steps
	return plan, err
}

// deploySteps are the steps of a deploy and the release they make. A
// deploy a site's own reconcile plans leaves restarting to the reconcile.
func (r *siteReconciler) deploySteps(ctx context.Context, obj *store.Object[SiteSpec, SiteStatus], req reconcile.Request, c *siteConfig, in DeployInput, restartUnits bool) ([]agent.Step, string, error) {
	spec := obj.Spec
	if spec.Source.Type == SourceDirect || spec.Source.Type == "" {
		return nil, "", ErrNotDeployable.New("site", spec.Name)
	}
	site := c.siteDir()
	id := nextRelease(obj.Status, spec)
	rel := releaseDir(c.Dir, id)
	fetch, source, ref, err := r.releaseSource(ctx, req, obj, c, site, id, rel, in)
	if err != nil {
		return nil, "", err
	}
	steps := append([]agent.Step{ClearRelease.Step(ClearReleaseInput{Site: site, Release: id})}, fetch...)
	message := in.Message
	if source == "archive" && message == "" && spec.Source.Archive != nil {
		message = path.Base(spec.Source.Archive.URL)
	}
	shared := slices.Clone(spec.Shared)
	if c.Preset != nil {
		shared = mergeStrings(c.Preset.Shared, shared)
	}
	if len(shared) > 0 {
		steps = append(steps, LinkShared.Step(LinkSharedInput{Site: site, Release: id, Paths: shared}))
	}
	build, err := parseCommands(spec.Build.Commands)
	if err != nil {
		return nil, "", err
	}
	run := sandboxRun(c, spec)
	root, _ := cleanRelative(strings.TrimPrefix(strings.TrimPrefix(c.Root, c.Live), "/"))
	programs := programsOf(c)
	log := "deploy-" + id + ".log"
	framework := spec.Framework
	steps = append(steps, Build.Titled("Build release "+id, BuildInput{
		Run: run, Release: id, Commands: build, Framework: framework, Programs: programs, Root: root, Log: log, What: "build",
	}))
	before, after := spec.Hooks.Before, spec.Hooks.After
	if c.Preset != nil && len(before) == 0 && len(after) == 0 {
		before, after = c.Preset.Before, c.Preset.After
	}
	if len(before) > 0 {
		cmds, err := parseCommands(before)
		if err != nil {
			return nil, "", err
		}
		steps = append(steps, Build.Titled("Run the hooks before release "+id+" goes live", BuildInput{
			Run: run, Release: id, Commands: cmds, Programs: programs, Root: root, Log: log, What: "before",
		}))
	}
	// Whatever the release's files came from, and whatever its build and
	// hooks added, they are read before the release is marked complete,
	// so one holding a known web shell never goes live.
	checks, err := r.m.releaseChecks(ctx, req.Read, capabilities.ReleaseCheckRequest{
		Resource: obj.ID, Name: spec.Name, Account: obj.Scope.ID, Dir: accountRelative(c.Account, rel), Release: id,
	})
	if err != nil {
		return nil, "", err
	}
	steps = append(steps, checks...)
	steps = append(steps,
		FinishRelease.Step(FinishReleaseInput{Site: site, Release: id, Source: source, Ref: ref, Message: message, Framework: c.Framework}),
		SwitchRelease.Titled("Make release "+id+" live", SwitchInput{Site: site, Release: id}),
	)
	if restart, reload := serviceUnits(c, obj.Status.Units); restartUnits && len(restart)+len(reload) > 0 {
		steps = append(steps, RestartRolling.Step(RestartInput{Units: restart, Reload: reload}))
	}
	if len(after) > 0 {
		cmds, err := parseCommands(after)
		if err != nil {
			return nil, "", err
		}
		steps = append(steps, Build.Titled("Run the hooks after release "+id+" went live", BuildInput{
			Run: run, Release: id, Commands: cmds, Programs: programs, Root: root, Log: log, What: "after",
		}))
	}
	protect := []string{id}
	if obj.Status.Release != "" {
		protect = append(protect, obj.Status.Release)
	}
	steps = append(steps, PruneReleases.Step(PruneInput{Site: site, Keep: c.Keep, Protect: protect}))
	return steps, id, nil
}

// releaseSource plans where a new release's files come from.
func (r *siteReconciler) releaseSource(ctx context.Context, req reconcile.Request, obj *store.Object[SiteSpec, SiteStatus], c *siteConfig, site SiteDir, id, rel string, in DeployInput) ([]agent.Step, string, string, error) {
	spec := obj.Spec
	switch {
	case in.From != "":
		from, err := Site.Get(ctx, req.Read, in.From)
		if err != nil {
			return nil, "", "", err
		}
		if from.Scope != obj.Scope || from.ID == obj.ID {
			return nil, "", "", fmt.Errorf("deploys copy from another site of the same account")
		}
		if err := r.m.mayRun(ctx, req.Read, from.ID, from.Spec.Name); err != nil {
			return nil, "", "", err
		}
		src := path.Join(siteDirOf(c.Account, from.Spec.Name), "current")
		if from.Spec.Source.Type == SourceDirect || from.Spec.Source.Type == "" {
			src = path.Join(siteDirOf(c.Account, from.Spec.Name), "files")
		}
		return []agent.Step{CopyTree.Titled("Copy the files of "+from.Spec.Name, CopyTreeInput{Account: c.Account, From: src, To: rel})}, "site", from.Spec.Name, nil
	case in.Rebuild:
		if obj.Status.Release == "" {
			return nil, "", "", ErrNothingDeployed.New()
		}
		return []agent.Step{CopyTree.Titled("Copy the live release", CopyTreeInput{Account: c.Account, From: releaseDir(c.Dir, obj.Status.Release), To: rel})}, "rebuild", obj.Status.Release, nil
	case in.Upload != "":
		format, err := uploadFormat(in.Upload)
		if err != nil {
			return nil, "", "", err
		}
		return []agent.Step{agent.ExtractArchive.Titled("Unpack the upload", agent.ExtractArchiveInput{
			Root: c.Dir, Archive: path.Join(".racksail", "uploads", in.Upload), Dest: path.Join("releases", id),
			Format: format, Owner: system.Owner{User: c.Account, Group: c.Account},
		})}, "upload", in.Upload, nil
	case spec.Source.Type == SourceGit:
		ref := in.Ref
		if ref == "" {
			ref = spec.Source.Git.Branch
		}
		return []agent.Step{Checkout.Titled("Fetch "+ref, CheckoutInput{
			Site: site, Release: id, URL: spec.Source.Git.URL, Ref: ref, Path: spec.Source.Git.Path, Key: spec.Source.Git.DeployKey != "",
		})}, "git", ref, nil
	case spec.Source.Type == SourceArchive && spec.Source.Archive != nil:
		a := *spec.Source.Archive
		return []agent.Step{FetchRelease.Titled("Fetch "+path.Base(a.URL), FetchReleaseInput{
			Site: site, Archive: a, Dest: path.Join("releases", id),
		})}, "archive", a.SHA256, nil
	}
	return nil, "", "", fmt.Errorf("name the upload to deploy")
}

// uploadFormat is the format of an upload, from its name.
func uploadFormat(name string) (system.ArchiveFormat, error) {
	switch {
	case !uploadPattern.MatchString(name):
		return "", fmt.Errorf("upload %q", name)
	case strings.HasSuffix(name, ".zip"):
		return system.ArchiveFormat("zip"), nil
	case strings.HasSuffix(name, ".tar.gz"):
		return system.ArchiveFormat("tar.gz"), nil
	}
	return "", fmt.Errorf("upload %q", name)
}

// planTransfer plans pushing a staging site to production, or refreshing it
// from production: production gets a snapshot first, the files become a
// new live release of the site receiving them, and the database is dumped
// and loaded into the other, its addresses rewritten for WordPress.
func (r *siteReconciler) planTransfer(ctx context.Context, obj *store.Object[SiteSpec, SiteStatus], req reconcile.Request, c *siteConfig, in PushInput, push bool) (reconcile.ActionPlan, error) {
	if obj.Spec.Staging == nil {
		return reconcile.ActionPlan{}, ErrNotStaging.New("site", obj.Spec.Name)
	}
	prod, err := r.productionToCopy(ctx, req.Read, obj)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	pc, _, err := r.config(ctx, prod, req)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	from, to, fromObj, toObj := c, pc, obj, prod
	if !push {
		from, to, fromObj, toObj = pc, c, prod, obj
	}
	var steps []agent.Step
	if push {
		if snaps, err := capabilities.Snapshots.Get(r.m.caps()); err == nil {
			res, _ := Site.Encode(prod)
			s, err := snaps.Before(ctx, req.Read, capabilities.SnapshotRequest{Resource: res, Reason: "Before pushing " + obj.Spec.Name})
			if err != nil {
				return reconcile.ActionPlan{}, err
			}
			steps = append(steps, s...)
		}
	}
	if in.Files {
		files, err := r.copyFiles(ctx, req.Read, from, to, toObj)
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		steps = append(steps, files...)
	}
	if in.Database {
		db, err := r.copyDatabase(ctx, req, fromObj, toObj, from, to, push)
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		steps = append(steps, db...)
	}
	if !push && in.Files && c.Source != SourceDirect {
		// The staging copy runs production's files from now on, as it
		// would a release it deployed; a push does the same for
		// production in its hook (pushedRelease).
		spec := obj.Spec
		spec.Release = nextRelease(obj.Status, obj.Spec)
		plan, err := specPlan(spec)
		plan.Plan.Steps = steps
		return plan, err
	}
	return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: steps}}, nil
}

// copyFiles makes one site's live files a new live release of another,
// read before the release is marked complete.
func (r *siteReconciler) copyFiles(ctx context.Context, rd store.Reader, from, to *siteConfig, toObj *store.Object[SiteSpec, SiteStatus]) ([]agent.Step, error) {
	var steps []agent.Step
	if to.Source == SourceDirect {
		// A site edited in place has no releases; its files are replaced.
		steps = append(steps, CopyTree.Titled("Copy the files of "+from.Name, CopyTreeInput{Account: to.Account, From: from.Live, To: to.Live, Replace: true}))
	} else {
		id := nextRelease(toObj.Status, toObj.Spec)
		site := SiteDir{Account: to.Account, Name: to.Name}
		rel := releaseDir(to.Dir, id)
		checks, err := r.m.releaseChecks(ctx, rd, capabilities.ReleaseCheckRequest{
			Resource: toObj.ID, Name: to.Name, Account: toObj.Scope.ID, Dir: accountRelative(to.Account, rel), Release: id,
		})
		if err != nil {
			return nil, err
		}
		steps = append(steps,
			ClearRelease.Step(ClearReleaseInput{Site: site, Release: id}),
			CopyTree.Titled("Copy the files of "+from.Name, CopyTreeInput{Account: to.Account, From: from.Live, To: rel}),
		)
		steps = append(steps, checks...)
		steps = append(steps,
			FinishRelease.Step(FinishReleaseInput{Site: site, Release: id, Source: "site", Ref: from.Name, Framework: to.Framework}),
			SwitchRelease.Titled("Make release "+id+" of "+to.Name+" live", SwitchInput{Site: site, Release: id}),
		)
	}
	restart, reload := serviceUnits(to, toObj.Status.Units)
	if len(restart)+len(reload) > 0 {
		steps = append(steps, RestartRolling.Step(RestartInput{Units: restart, Reload: reload}))
	}
	return steps, nil
}

// productionToCopy is the production site of a staging copy whose files and
// data are copied to it or from it, which they aren't while it waits for its
// own.
func (r *siteReconciler) productionToCopy(ctx context.Context, rd store.Reader, obj *store.Object[SiteSpec, SiteStatus]) (*store.Object[SiteSpec, SiteStatus], error) {
	prod, err := productionOf(ctx, rd, obj)
	if err != nil {
		return nil, err
	}
	return prod, r.m.mayRun(ctx, rd, prod.ID, prod.Spec.Name)
}

// productionOf is the production site of a staging copy, which has to be
// of the copy's own account: its files and data are copied both ways.
func productionOf(ctx context.Context, rd store.Reader, obj *store.Object[SiteSpec, SiteStatus]) (*store.Object[SiteSpec, SiteStatus], error) {
	prod, err := Site.Get(ctx, rd, obj.Spec.Staging.Of)
	if err != nil {
		return nil, err
	}
	if prod.Scope != obj.Scope {
		return nil, ErrStagingElsewhere.New("site", string(prod.ID))
	}
	return prod, nil
}

// copyDatabase has the databases module copy one site's database into the
// other's, then rewrites the address WordPress keeps in it. Both databases
// are their sites' account's.
func (r *siteReconciler) copyDatabase(ctx context.Context, req reconcile.Request, fromObj, toObj *store.Object[SiteSpec, SiteStatus], from, to *siteConfig, push bool) ([]agent.Step, error) {
	if fromObj.Spec.Database == "" || toObj.Spec.Database == "" {
		return nil, ErrNoDatabase.New("site", fromObj.Spec.Name)
	}
	for _, s := range []*store.Object[SiteSpec, SiteStatus]{fromObj, toObj} {
		if err := ownDatabase(ctx, req.Read, s, s.Spec.Database); err != nil {
			return nil, err
		}
	}
	provider, err := capabilities.Databases.Get(r.m.caps())
	if err != nil {
		return nil, err
	}
	copies, ok := provider.(capabilities.DatabaseCopies)
	if !ok {
		return nil, fmt.Errorf("the databases module can't copy a database into another")
	}
	steps, err := copies.CopySteps(ctx, req.Read, fromObj.Spec.Database, toObj.Spec.Database)
	if err != nil {
		return nil, err
	}
	if to.Framework == "wordpress" && from.Primary != to.Primary {
		run := sandboxRun(to, toObj.Spec)
		programs := programsOf(to)
		for _, scheme := range []string{"https://", "http://"} {
			run.Argv = append(slices.Clone(programs["wp"]), "--path="+to.Root, "search-replace", scheme+from.Primary, "https://"+to.Primary,
				"--all-tables", "--skip-columns=guid", "--report-changed-only")
			run.Dir = "current"
			steps = append(steps, RunTool.Titled("Rewrite "+scheme+from.Primary+" in the database", run))
		}
	}
	return steps, nil
}

// planClone fills a new staging site from its production site.
func (r *siteReconciler) planClone(ctx context.Context, obj *store.Object[SiteSpec, SiteStatus], req reconcile.Request, c *siteConfig, _ bool) ([]agent.Step, error) {
	prod, err := r.productionToCopy(ctx, req.Read, obj)
	if err != nil {
		return nil, err
	}
	pc, _, err := r.config(ctx, prod, req)
	if err != nil {
		return nil, err
	}
	var steps []agent.Step
	if obj.Spec.Source.Type != SourceDirect {
		files, err := r.copyFiles(ctx, req.Read, pc, c, obj)
		if err != nil {
			return nil, err
		}
		steps = append(steps, files...)
	} else {
		steps = append(steps, CopyTree.Titled("Copy the files of "+pc.Name, CopyTreeInput{Account: c.Account, From: pc.Live, To: c.Live, Merge: true}))
	}
	if prod.Spec.Database != "" && obj.Spec.Database != "" {
		db, err := r.copyDatabase(ctx, req, prod, obj, pc, c, false)
		if err != nil {
			return nil, err
		}
		steps = append(steps, db...)
	}
	return steps, nil
}

// ApplyAction implements reconcile.ActionApplier for the actions that work
// in the panel.
func (r *siteReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	obj, err := Site.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	switch req.Action {
	case actionPurgeCache:
		var in PurgeInput
		if err := decodeInput(req.Input, &in); err != nil {
			return nil, err
		}
		router, err := r.m.edgeOf(ctx, obj.Server)
		if err != nil {
			return nil, err
		}
		purger, ok := router.(edge.CachePurger)
		if !ok {
			return PurgeOutput{}, nil
		}
		n, err := purger.PurgeCache(ctx, obj.ID, in.Paths)
		return PurgeOutput{Purged: n}, err
	case actionVerifyDomains:
		domains := r.verifyDomains(ctx, obj, req.Request, obj.Status.Domains, time.Now(), true)
		// The reconcile that follows records what was just found rather
		// than asking the world again.
		r.m.verifyNow.Store(obj.ID, domains)
		r.m.svc().Modules.Enqueue(obj.ID, "domains checked")
		return VerifyOutput{Domains: domains}, nil
	case actionRun:
		var in RunInput
		if err := decodeInput(req.Input, &in); err != nil {
			return nil, err
		}
		return r.runTool(ctx, obj, req.Request, in)
	case actionPush:
		// Production's state follows from what the push changed.
		r.m.svc().Modules.Enqueue(obj.Spec.Staging.Of, "staging pushed")
	}
	return nil, nil
}

// toolPrograms are the tools people may run, by the stacks that have them.
var toolPrograms = map[string][]Stack{
	"wp": {StackPHP, StackApache}, "composer": {StackPHP, StackApache}, "php": {StackPHP, StackApache},
	"artisan": {StackPHP, StackApache}, "console": {StackPHP, StackApache}, "drush": {StackPHP, StackApache},
	"npm": {StackNode, StackStatic}, "npx": {StackNode, StackStatic}, "node": {StackNode, StackStatic},
	"python": {StackPython}, "uv": {StackPython}, "bundle": {StackRuby, StackStatic}, "rails": {StackRuby},
}

// runTool runs a tool in the live release, in the site's sandbox.
func (r *siteReconciler) runTool(ctx context.Context, obj *store.Object[SiteSpec, SiteStatus], req reconcile.Request, in RunInput) (RunOutput, error) {
	c, _, err := r.config(ctx, obj, req)
	if err != nil {
		return RunOutput{}, err
	}
	if !slices.Contains(toolPrograms[in.Tool], c.Stack) {
		return RunOutput{}, ErrToolUnavailable.New("tool", in.Tool, "site", obj.Spec.Name)
	}
	if c.Runtime.waiting() {
		return RunOutput{}, ErrBuildWaiting.New("site", obj.Spec.Name, "runtime", runtimeTitle(c.Runtime))
	}
	programs := programsOf(c)
	var argv []string
	switch in.Tool {
	case "console":
		argv = append(slices.Clone(programs["php"]), path.Join(c.Live, "bin", "console"))
	case "drush":
		// A shell script since 13.3, which PHP would print instead of running.
		argv = []string{path.Join(c.Live, "vendor", "bin", "drush")}
	case "rails":
		argv = []string{path.Join(c.Live, "bin", "rails")}
	case "artisan":
		argv = append(slices.Clone(programs["php"]), path.Join(c.Live, "artisan"))
	case "wp":
		argv = append(slices.Clone(programs["wp"]), "--path="+c.Root)
	default:
		p, ok := programs[in.Tool]
		if !ok {
			return RunOutput{}, ErrToolUnavailable.New("tool", in.Tool, "site", obj.Spec.Name)
		}
		argv = slices.Clone(p)
	}
	run := sandboxRun(c, obj.Spec)
	run.Argv = append(argv, in.Args...)
	run.Dir = strings.TrimPrefix(strings.TrimPrefix(c.Live, c.Dir), "/")
	run.Timeout = 30 * time.Minute
	// The site's files are on the server it runs on.
	client, err := r.m.agentOf(ctx, r.m.svc(), obj.Server)
	if err != nil {
		return RunOutput{}, err
	}
	res, err := RunTool.Call(ctx, client, run, agent.CallOptions{Owner: obj.ID})
	if err != nil {
		return RunOutput{}, err
	}
	return RunOutput(res), nil
}

// previousRelease is the newest complete release older than the live one.
func previousRelease(releases []Release, live string) string {
	best := ""
	for _, r := range releases {
		n := releaseNumber(r.ID)
		if r.Ready && n < releaseNumber(live) && n > releaseNumber(best) {
			best = r.ID
		}
	}
	return best
}
