package web

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A preview runs one branch of a site in a directory of its own below the
// site's, with only its web process, at an address of its own. It gets the
// site's settings and rules, but not its database, which a branch's code
// shouldn't change, and it always sleeps when idle.

// previewIdle is how long an idle preview waits before it sleeps.
const previewIdle = 5 * time.Minute

// previewKeep is how many releases a preview keeps.
const previewKeep = 2

// Preview ports come from a range of their own.
const (
	previewPortFirst = 46000
	previewPortLast  = 55999
)

// previewConfig is a preview's configuration, derived from its site's.
func previewConfig(parent *siteConfig, p *store.Object[PreviewSpec, PreviewStatus], in siteInputs) *siteConfig {
	c := *parent
	slug := previewSlug(p.Spec.Branch)
	c.ID = p.ID
	c.Sub = "previews/" + slug
	c.Dir = path.Join(parent.Dir, c.Sub)
	c.Base = parent.Base + "-pv-" + slug
	c.Stem = parent.Stem + "-pv-" + slug
	c.ConfigDir = configDirOf(p.ID)
	c.Live = path.Join(c.Dir, "current")
	c.Root = path.Join(c.Live, strings.TrimPrefix(strings.TrimPrefix(parent.Root, parent.Live), "/"))
	c.Env = maps.Clone(parent.Env)
	for k := range in.Database {
		delete(c.Env, k)
	}
	c.Env["HOME"], c.Env["TMPDIR"] = path.Join(c.Dir, ".home"), path.Join(c.Dir, "tmp")
	c.Processes = nil
	for _, proc := range parent.Processes {
		if proc.Type == ProcessWeb {
			proc.Instances = 1
			c.Processes = append(c.Processes, proc)
		}
	}
	c.Jobs = nil
	c.Temp = temporaryHost(slug+"--"+parent.Name+"-"+parent.Account, in.FQDN, in.Address)
	c.Primary = c.Temp
	c.Hosts = hostSets{ServeAsk: []string{c.Temp}}
	c.AlwaysOn, c.Idle = false, previewIdle
	c.Port = p.Spec.Port
	c.Release = p.Status.Release
	c.Keep = previewKeep
	c.Suspended = false
	return &c
}

// previewReconciler deploys a preview's branch and keeps it running.
type previewReconciler struct {
	site *siteReconciler
}

func (r *previewReconciler) Kind() string { return Preview.Name() }

// Concurrency keeps builds of previews from crowding out sites'.
func (r *previewReconciler) Concurrency() int { return 2 }

// config resolves a preview with its site.
func (r *previewReconciler) config(ctx context.Context, p *store.Object[PreviewSpec, PreviewStatus], req reconcile.Request) (*siteConfig, *store.Object[SiteSpec, SiteStatus], error) {
	site, err := Site.Get(ctx, req.Read, p.Spec.Site)
	if err != nil {
		return nil, nil, fmt.Errorf("the preview's site: %w", err)
	}
	parent, in, err := r.site.config(ctx, site, req)
	if err != nil {
		return nil, nil, err
	}
	return previewConfig(parent, p, in), site, nil
}

// Plan implements reconcile.Reconciler.
func (r *previewReconciler) Plan(ctx context.Context, req reconcile.Request) (reconcile.Plan, error) {
	p, err := Preview.Decode(req.Resource)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if p.Deleted() {
		return r.planDelete(ctx, p, req)
	}
	c, site, err := r.config(ctx, p, req)
	if err != nil {
		return reconcile.Plan{}, err
	}
	steps, err := r.planRun(ctx, req.Read, c, p)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if p.Spec.Commit == "" && p.Status.Release == "" || p.Spec.Commit != "" && p.Spec.Commit != p.Status.Commit {
		deploy, err := r.planDeploy(ctx, req.Read, c, site, p)
		if err != nil {
			return reconcile.Plan{}, err
		}
		steps = append(steps, deploy...)
	}
	steps = append(steps, ListReleases.Step(ListReleasesInput{Site: c.siteDir()}))
	return reconcile.Plan{Steps: steps}, nil
}

// planRun plans what keeps the preview running: its directories, its
// configuration and its web process.
func (r *previewReconciler) planRun(ctx context.Context, rd store.Reader, c *siteConfig, p *store.Object[PreviewSpec, PreviewStatus]) ([]agent.Step, error) {
	out, _, err := r.site.m.render(ctx, c)
	if err != nil {
		return nil, err
	}
	owner := system.Owner{User: c.Account, Group: c.Account}
	steps := []agent.Step{agent.EnsureDir.Titled("Make the preview's directory", agent.EnsureDirInput{Path: c.Dir, Mode: 0o750, Owner: owner, Parents: true})}
	for _, d := range []string{"releases", "shared", "logs", "tmp", ".home"} {
		steps = append(steps, agent.EnsureDir.Step(agent.EnsureDirInput{Path: path.Join(c.Dir, d), Mode: 0o750, Owner: owner}))
	}
	steps = append(steps, agent.EnsureDir.Step(agent.EnsureDirInput{Path: c.ConfigDir, Mode: 0o750, Owner: system.Owner{Group: c.Account}, Parents: true}))
	for _, f := range out.Files {
		if f.Path == c.envFilePath() {
			steps = append(steps, WriteSecretFile.Titled("Write the preview's environment", SecretFileInput{Path: f.Path, Content: f.Content}))
			continue
		}
		steps = append(steps, agent.WriteFile.Step(agent.WriteFileInput{Path: f.Path, Content: f.Content, Mode: agent.Mode(f.Mode), Owner: system.Owner{Group: f.Group}}))
	}
	if readsFiles(c) {
		access, err := r.site.m.edgeAccess(ctx, rd, c.siteDir())
		if err != nil {
			return nil, err
		}
		steps = append(steps, access...)
	}
	units := slices.Sorted(maps.Keys(out.Units))
	for _, name := range units {
		steps = append(steps, agent.EnsureUnit.Step(agent.EnsureUnitInput{Name: name, Content: out.Units[name]}))
	}
	for _, u := range p.Status.Units {
		if !slices.Contains(units, u) {
			steps = append(steps, agent.RemoveUnit.Step(agent.UnitInput{Name: u}))
		}
	}
	if len(out.Enable) > 0 {
		steps = append(steps, agent.EnableUnits.Step(agent.UnitsInput{Names: out.Enable}))
	}
	for _, u := range out.Start {
		steps = append(steps, agent.StartUnit.Step(agent.UnitInput{Name: u}))
	}
	return steps, nil
}

// planDeploy plans fetching, building, checking and switching to the
// branch's commit.
func (r *previewReconciler) planDeploy(ctx context.Context, rd store.Reader, c *siteConfig, site *store.Object[SiteSpec, SiteStatus], p *store.Object[PreviewSpec, PreviewStatus]) ([]agent.Step, error) {
	id := "r1"
	for _, rel := range p.Status.Releases {
		if n := releaseNumber(rel.ID); n >= releaseNumber(id) {
			id = fmt.Sprintf("r%d", n+1)
		}
	}
	ref := p.Spec.Commit
	if ref == "" {
		ref = p.Spec.Branch
	}
	sd := c.siteDir()
	steps := []agent.Step{
		ClearRelease.Step(ClearReleaseInput{Site: sd, Release: id}),
		Checkout.Titled("Fetch "+p.Spec.Branch, CheckoutInput{
			Site: sd, Release: id, URL: site.Spec.Source.Git.URL, Ref: ref, Path: site.Spec.Source.Git.Path, Key: site.Spec.Source.Git.DeployKey != "",
		}),
	}
	shared := slices.Clone(site.Spec.Shared)
	if c.Preset != nil {
		shared = mergeStrings(c.Preset.Shared, shared)
	}
	if len(shared) > 0 {
		steps = append(steps, LinkShared.Step(LinkSharedInput{Site: sd, Release: id, Paths: shared}))
	}
	build, err := parseCommands(site.Spec.Build.Commands)
	if err != nil {
		return nil, err
	}
	run := sandboxRun(c, site.Spec)
	root, _ := cleanRelative(strings.TrimPrefix(strings.TrimPrefix(c.Root, c.Live), "/"))
	steps = append(steps,
		Build.Titled("Build "+p.Spec.Branch, BuildInput{Run: run, Release: id, Commands: build, Framework: site.Spec.Framework, Programs: programsOf(c), Root: root, Log: "deploy-" + id + ".log", What: "build"}),
	)
	// A preview is served at an address of its own, so its release is read
	// before it is marked complete, as a site's is.
	checks, err := r.site.m.releaseChecks(ctx, rd, capabilities.ReleaseCheckRequest{
		Resource: p.ID, Name: site.Spec.Name + " (" + p.Spec.Branch + ")", Account: p.Scope.ID, Dir: accountRelative(c.Account, releaseDir(c.Dir, id)), Release: id,
	})
	if err != nil {
		return nil, err
	}
	steps = append(steps, checks...)
	steps = append(steps,
		FinishRelease.Step(FinishReleaseInput{Site: sd, Release: id, Source: "git", Ref: p.Spec.Branch, Framework: c.Framework}),
		SwitchRelease.Titled("Make the preview's release "+id+" live", SwitchInput{Site: sd, Release: id}),
	)
	restart, reload := serviceUnits(c, p.Status.Units)
	if len(restart)+len(reload) > 0 {
		steps = append(steps, RestartRolling.Step(RestartInput{Units: restart, Reload: reload}))
	}
	steps = append(steps, PruneReleases.Step(PruneInput{Site: sd, Keep: previewKeep, Protect: []string{id}}))
	return steps, nil
}

// planDelete removes the preview's units, configuration and files.
func (r *previewReconciler) planDelete(ctx context.Context, p *store.Object[PreviewSpec, PreviewStatus], req reconcile.Request) (reconcile.Plan, error) {
	var steps []agent.Step
	for _, u := range p.Status.Units {
		steps = append(steps, agent.RemoveUnit.Step(agent.UnitInput{Name: u}))
	}
	steps = append(steps, agent.RemovePath.Step(agent.RemovePathInput{Path: configDirOf(p.ID), Recursive: true}))
	if p.Status.Dir != "" {
		steps = append(steps, agent.RemovePath.Titled("Remove the preview's files", agent.RemovePathInput{Path: p.Status.Dir, Recursive: true}))
	}
	steps = append(steps, PruneEmpty.Step(EmptyDirsInput{Paths: []string{generatedDir}}))
	return reconcile.Plan{Steps: steps}, nil
}

// Apply implements reconcile.Reconciler.
func (r *previewReconciler) Apply(ctx context.Context, req reconcile.Request, plan reconcile.Plan, ex reconcile.Executor) (any, error) {
	p, err := Preview.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	st := p.Status
	now := time.Now()
	results, runErr := ex.Run(ctx, plan.Steps)
	if p.Deleted() {
		if runErr == nil {
			r.site.dropRoutes(ctx, p.Server, p.ID)
		}
		return st, reconcile.ApplySteps(ctx, p.Generation, reconcile.Plan{}, failedRun{runErr}, &st.Status, now)
	}
	if runErr == nil {
		for _, res := range results {
			switch res.Step.Op {
			case Checkout.Name():
				var c Commit
				if json.Unmarshal(res.Output, &c) == nil && c.Commit != "" {
					st.Commit = c.Commit
					t := now.UTC()
					st.Deployed = &t
				}
			case ListReleases.Name():
				var list ReleaseList
				if json.Unmarshal(res.Output, &list) == nil {
					st.Releases, st.Release = list.Releases, list.Live
				}
			}
		}
		c, _, err := r.config(ctx, p, req)
		if err != nil {
			runErr = err
		} else {
			c.Release = st.Release
			out, _, err := r.site.m.render(ctx, c)
			if err == nil {
				err = r.site.setRoutes(ctx, p.Server, p.ID, out.Routes)
			}
			runErr = err
			st.URL, st.Dir = "https://"+c.Temp, c.Dir
			if out != nil {
				st.Units = slices.Sorted(maps.Keys(out.Units))
			}
		}
	}
	return st, reconcile.ApplySteps(ctx, p.Generation, reconcile.Plan{}, failedRun{runErr}, &st.Status, now)
}

// PlanAction implements reconcile.ActionPlanner: redeploying fetches the
// branch again.
func (r *previewReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	p, err := Preview.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	if req.Action != actionDeploy {
		return reconcile.ActionPlan{}, fmt.Errorf("previews have no action %s", req.Action)
	}
	c, site, err := r.config(ctx, p, req.Request)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	head := *p
	head.Spec.Commit = ""
	steps, err := r.planDeploy(ctx, req.Read, c, site, &head)
	return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: steps}}, err
}

// defaultPreview gives a new preview its port, which stays when new
// settings leave it out.
func defaultPreview(ctx context.Context, obj *store.Object[PreviewSpec, PreviewStatus]) error {
	if was, ok := store.Previous(ctx, obj); ok && obj.Spec.Port == 0 {
		obj.Spec.Port = was.Port
	}
	if obj.Spec.Port != 0 {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		obj.Spec.Port = previewPortFirst
		return nil
	}
	used, err := usedPorts(ctx, rd, previewKind, obj.ID)
	if err != nil {
		return err
	}
	for port := previewPortFirst; port <= previewPortLast; port++ {
		if !used[port] {
			obj.Spec.Port = port
			return nil
		}
	}
	return fmt.Errorf("every port for previews is taken")
}
