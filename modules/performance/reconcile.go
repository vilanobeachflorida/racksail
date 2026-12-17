package performance

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The module's kinds are settings and records: what they change on the
// machine is done by the kinds of the modules they tune, through change
// sets, and by the agent operations their actions run. Their reconcilers
// keep their status and plan their actions.

// profileReconciler keeps a profile's status; what it asks for is read by
// each round.
type profileReconciler struct{ m *Module }

func (r *profileReconciler) Plan(ctx context.Context, obj *profileObj, req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (r *profileReconciler) Apply(ctx context.Context, obj *profileObj, plan reconcile.Plan, ex reconcile.Executor) (ProfileStatus, error) {
	st := obj.Status
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.m.now())
	return st, err
}

// MergeStatus implements reconcile.StatusMerger. A profile's reconcile
// owns only the fields every status has; rounds record when they measured
// its target, how many suggestions they found and when auto-tune acted,
// which can be while the profile is reconciled, and what they recorded
// stays.
func (r *profileReconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	var got ProfileStatus
	if err := json.Unmarshal(applied, &got); err != nil {
		return nil, false, err
	}
	cur, err := Profile.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	st := cur.Status
	st.Status = got.Status
	out, err := json.Marshal(st)
	return out, false, err
}

// presetReconciler says how a preset took on its site: what the site has
// of what it asks for, and what the account held back.
type presetReconciler struct{ m *Module }

func (r *presetReconciler) Plan(ctx context.Context, obj *presetObj, req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (r *presetReconciler) Apply(ctx context.Context, obj *presetObj, plan reconcile.Plan, ex reconcile.Executor) (PresetStatus, error) {
	st := obj.Status
	if err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.m.now()); err != nil || obj.Deleted() {
		return st, err
	}
	svc := r.m.services()
	if svc == nil {
		return st, nil
	}
	s, err := readSite(ctx, svc.Store, obj.Spec.Site)
	if err != nil {
		return st, nil
	}
	sites, err := accountPHPSites(ctx, svc.Store, s.res.Scope)
	if err != nil {
		return st, err
	}
	asked := presetWants(obj.Spec, s.php())
	_, held := presetSettings(s, sites, obj.Spec, r.m.planOf(ctx, svc.Store, s.res.Scope), r.m.currentDefaults(ctx))
	doc, err := decodeDoc(s.res.Spec)
	if err != nil {
		return st, err
	}
	st.Applied, st.HeldBack = map[string]json.RawMessage{}, nil
	heldSet := map[string]bool{}
	for _, h := range held {
		heldSet[h] = true
	}
	for path, want := range asked {
		have := rawOf(getPath(doc, path))
		if sameValue(have, want) || heldSet[path] && have != nil {
			st.Applied[path] = have
		}
		if !sameValue(have, want) && !heldSet[path] && !(strings.HasPrefix(path, "rules.cache.") && heldSet["rules.cache"]) {
			heldSet[path] = true
		}
	}
	for h := range heldSet {
		st.HeldBack = append(st.HeldBack, h)
	}
	sortStrings(st.HeldBack)
	if len(st.Applied) == 0 {
		st.Applied = nil
	}
	return st, nil
}

// comparisonReconciler starts a comparison's window when the change is in
// place, records what became of it, and plans its actions.
type comparisonReconciler struct{ m *Module }

func (r *comparisonReconciler) Plan(ctx context.Context, obj *comparisonObj, req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (r *comparisonReconciler) Apply(ctx context.Context, obj *comparisonObj, plan reconcile.Plan, ex reconcile.Executor) (ComparisonStatus, error) {
	st := obj.Status
	if err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.m.now()); err != nil || obj.Deleted() {
		return st, err
	}
	now := r.m.now()
	if st.Started == nil {
		ends := now.Add(obj.Spec.window())
		st.Started, st.Ends, st.Verdict = &now, &ends, VerdictMeasuring
	}
	switch {
	case obj.Spec.RolledBack != nil:
		if st.RolledBackAt == nil {
			st.RolledBackAt = &now
		}
		st.RolledBackBy = obj.Spec.RolledBack.By
	case st.RolledBackAt != nil:
		// The rollback was undone, which put the change back.
		st.RolledBackAt, st.RolledBackBy = nil, ""
	}
	if obj.Spec.RolledBack != nil || obj.Spec.Kept {
		st.Waiting = false
	}
	return st, nil
}

// MergeStatus implements reconcile.StatusMerger. A comparison's reconcile
// starts its window and records its rollback; rounds record its verdict
// and that a change that measured worse waits for a person, which can be
// while the comparison is reconciled, and what they recorded stays. The
// wait ends once the change is rolled back or kept, as Apply has it.
func (r *comparisonReconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	var st ComparisonStatus
	if err := json.Unmarshal(applied, &st); err != nil {
		return nil, false, err
	}
	cur, err := Comparison.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	if cur.Status.Decided != nil {
		st.Verdict, st.Results, st.Decided = cur.Status.Verdict, cur.Status.Results, cur.Status.Decided
	}
	st.Waiting = cur.Status.Waiting && cur.Spec.RolledBack == nil && !cur.Spec.Kept
	out, err := json.Marshal(st)
	return out, false, err
}

// PlanAction implements reconcile.ActionPlanner: rolling back marks the
// comparison, and the module's hook at the action's plan point adds what
// puts the target back; keeping marks the change as kept.
func (r *comparisonReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Comparison.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	spec := obj.Spec
	if spec.RolledBack != nil {
		return reconcile.ActionPlan{}, ErrRolledBack.New()
	}
	switch req.Action {
	case "roll_back":
		var in RollBackInput
		if len(req.Input) > 0 {
			if err := json.Unmarshal(req.Input, &in); err != nil {
				return reconcile.ActionPlan{}, i18n.ErrBadRequest.Wrap(err, "reason", err.Error())
			}
		}
		spec.RolledBack = &RolledBack{Reason: strings.TrimSpace(in.Reason), By: rollerOf(ctx)}
	case "keep":
		switch {
		case obj.Status.Decided == nil:
			return reconcile.ActionPlan{}, ErrNotMeasured.New()
		case obj.Status.Verdict != VerdictWorse:
			return reconcile.ActionPlan{}, ErrNotWorse.New()
		}
		spec.Kept = true
	default:
		return reconcile.ActionPlan{}, i18n.ErrUnknownName.New("what", "action", "name", req.Action)
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	return reconcile.ActionPlan{Spec: raw}, nil
}

// rollerOf names who rolls a change back: the person, or Racksail when it
// does so on its own.
func rollerOf(ctx context.Context) string {
	a, ok := auth.ActorFrom(ctx)
	if !ok || a.Type == auth.ActorSystem {
		return "Racksail"
	}
	return a.Name
}

// ApplyAction implements reconcile.ActionApplier: rolling back answers
// with what it put back, as the target is now.
func (r *comparisonReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	if req.Action != "roll_back" {
		return nil, nil
	}
	obj, err := Comparison.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	var out RollBackOutput
	doc := map[string]any{}
	if t, err := req.Read.Get(ctx, obj.Spec.Target); err == nil && !t.Deleted() {
		if doc, err = decodeDoc(t.Spec); err != nil {
			return nil, err
		}
	}
	for _, c := range obj.Spec.Changes {
		if sameValue(rawOf(getPath(doc, c.Path)), c.Before) {
			out.Restored = append(out.Restored, c.Path)
		} else {
			out.Kept = append(out.Kept, c.Path)
		}
	}
	for _, id := range obj.Spec.Resources {
		if res, err := req.Read.Get(ctx, id); store.ErrNotFound.Is(err) || err == nil && res.Deleted() {
			out.Removed = append(out.Removed, id)
		}
	}
	return out, nil
}

// capacityReconciler plans a capacity test's runs and records them.
type capacityReconciler struct{ m *Module }

func (r *capacityReconciler) Plan(ctx context.Context, obj *capacityObj, req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (r *capacityReconciler) Apply(ctx context.Context, obj *capacityObj, plan reconcile.Plan, ex reconcile.Executor) (CapacityTestStatus, error) {
	st := obj.Status
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.m.now())
	return st, err
}

// MergeStatus implements reconcile.StatusMerger. A capacity test's
// reconcile owns only the fields every status has; a run records what it
// found once it ends, which can be while the test is reconciled, and what
// it recorded stays.
func (r *capacityReconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	var got CapacityTestStatus
	if err := json.Unmarshal(applied, &got); err != nil {
		return nil, false, err
	}
	cur, err := CapacityTest.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	st := cur.Status
	st.Status = got.Status
	out, err := json.Marshal(st)
	return out, false, err
}

// loadTest is what a capacity test runs: the page, the edge's address on
// this machine and the ramp.
func (r *capacityReconciler) loadTest(ctx context.Context, rd store.Reader, obj *capacityObj) (LoadTestInput, error) {
	s, err := readSite(ctx, rd, obj.Spec.Site)
	if err != nil {
		return LoadTestInput{}, err
	}
	if s.res.Scope != obj.Scope || s.account == "" {
		return LoadTestInput{}, ErrOtherAccount.New("what", s.name())
	}
	host := obj.Spec.Host
	if host == "" {
		host = mainHost(s)
	}
	if host == "" {
		return LoadTestInput{}, ErrNotServed.New("site", s.name())
	}
	if !servedAt(s, host) {
		return LoadTestInput{}, ErrNoHost.New("site", s.name(), "host", host)
	}
	addr, err := r.m.edgeHTTPS(ctx)
	if err != nil {
		return LoadTestInput{}, err
	}
	page := obj.Spec.Path
	if page == "" {
		page = "/"
	}
	u := url.URL{Scheme: "https", Host: host, Path: page}
	return LoadTestInput{
		Version: ohaRelease.Version, Account: s.account, URL: u.String(), Address: addr,
		Steps:       rampOf(orDefault(obj.Spec.MaxConcurrency, defaultMaxConcurrency), orDefault(obj.Spec.Steps, defaultSteps)),
		StepSeconds: max(orDefault(obj.Spec.StepSeconds, defaultStepSeconds), minStepSeconds),
		LatencyMS:   orDefault(obj.Spec.LatencyMS, defaultLatencyMS), ErrorPercent: orDefault(obj.Spec.ErrorPercent, defaultErrorPercent),
	}, nil
}

// mainHost is the name a test loads a site at when it names none: its
// main domain when the edge serves it, or its temporary address.
func mainHost(s *site) string {
	if n := s.name(); n != s.spec.Name && servedAt(s, n) {
		return n
	}
	if s.status.URL != "" {
		if u, err := url.Parse(s.status.URL); err == nil && u.Hostname() != "" {
			return u.Hostname()
		}
	}
	if len(s.status.Hosts) > 0 && !strings.HasPrefix(s.status.Hosts[0], "*.") {
		return s.status.Hosts[0]
	}
	return ""
}

// servedAt says the edge serves a site at a name.
func servedAt(s *site, host string) bool {
	for _, h := range s.status.Hosts {
		if strings.EqualFold(h, host) {
			return true
		}
	}
	if s.status.URL != "" {
		if u, err := url.Parse(s.status.URL); err == nil && strings.EqualFold(u.Hostname(), host) {
			return true
		}
	}
	return false
}

// PlanAction implements reconcile.ActionPlanner: a run installs the load
// generator the first time, and says what it will send where.
func (r *capacityReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := CapacityTest.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	if req.Action != "run" {
		return reconcile.ActionPlan{}, i18n.ErrUnknownName.New("what", "action", "name", req.Action)
	}
	in, err := r.loadTest(ctx, req.Read, obj)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	seconds := len(in.Steps) * in.StepSeconds
	return reconcile.ActionPlan{Plan: reconcile.Plan{
		Steps: []agent.Step{InstallLoadTester.Titled("Install oha "+ohaRelease.Version, LoadTesterInput{Version: ohaRelease.Version})},
		Effects: []system.Effect{{
			Type: system.EffectProcess, Action: "run", Target: in.URL,
			Detail: fmt.Sprintf("up to %d requests at once, for about %d seconds", in.Steps[len(in.Steps)-1], seconds),
		}},
	}}, nil
}

// ApplyAction implements reconcile.ActionApplier: it runs the test once the
// load generator is installed, and records what it found.
func (r *capacityReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	obj, err := CapacityTest.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	svc := r.m.services()
	if svc == nil || svc.Agent == nil {
		return nil, nil
	}
	in, err := r.loadTest(ctx, req.Read, obj)
	if err != nil {
		return nil, err
	}
	// The test loads the edge of the server the site runs on, where its
	// load generator is installed.
	client, err := r.m.agentOn(ctx, obj.Server)
	if err != nil {
		return nil, err
	}
	started := r.m.now()
	res, err := RunLoadTest.Call(ctx, client, in, agent.CallOptions{Owner: obj.ID})
	if err != nil {
		r.recordRunFailure(ctx, obj.ID, err)
		return nil, err
	}
	run := CapacityRun{Started: started, Finished: r.m.now(), URL: in.URL, Steps: res.Steps, LimitedBy: res.LimitedBy, Tool: res.Tool}
	run.CapacityRPS, run.CapacityConcurrency = capacityOf(res.Steps, in.LatencyMS, in.ErrorPercent)
	summary := CapacitySummary{Finished: run.Finished, CapacityRPS: run.CapacityRPS, CapacityConcurrency: run.CapacityConcurrency, LimitedBy: run.LimitedBy}
	for _, s := range res.Steps {
		if s.Concurrency == run.CapacityConcurrency {
			summary.P95MS = s.P95MS
		}
	}
	if err := r.m.updateStatus(ctx, obj.ID, func(res *store.Resource) error {
		o, err := CapacityTest.Decode(res)
		if err != nil {
			return err
		}
		o.Status.Last = &run
		o.Status.History = append([]CapacitySummary{summary}, o.Status.History...)
		if len(o.Status.History) > maxHistory {
			o.Status.History = o.Status.History[:maxHistory]
		}
		o.Status.Message, o.Status.Code, o.Status.Params = "", "", nil
		return encodeStatus(res, o.Status)
	}); err != nil {
		return nil, err
	}
	return run, nil
}

// recordRunFailure keeps why a run failed in the test's status.
func (r *capacityReconciler) recordRunFailure(ctx context.Context, id store.ID, cause error) {
	e := i18n.From(cause)
	if err := r.m.updateStatus(ctx, id, func(res *store.Resource) error {
		o, err := CapacityTest.Decode(res)
		if err != nil {
			return err
		}
		o.Status.Message, o.Status.Code, o.Status.Params = e.Message, e.Code, e.Params
		return encodeStatus(res, o.Status)
	}); err != nil {
		r.m.log().Warn("recording a capacity test that failed", "test", id, "error", err)
	}
}

// objectCacheReconciler says where a site reaches its object cache. The
// databases module runs the cache server itself.
type objectCacheReconciler struct{ m *Module }

func (r *objectCacheReconciler) Plan(ctx context.Context, obj *objectCacheObj, req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (r *objectCacheReconciler) Apply(ctx context.Context, obj *objectCacheObj, plan reconcile.Plan, ex reconcile.Executor) (ObjectCacheStatus, error) {
	st := obj.Status
	if err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.m.now()); err != nil || obj.Deleted() {
		return st, err
	}
	svc := r.m.services()
	if svc == nil || obj.Spec.Server == "" {
		return st, nil
	}
	provider, err := capabilities.Databases.Get(svc.Capabilities)
	if err != nil {
		// The databases module is off: the cache's server waits for it.
		e := i18n.From(err)
		st.Phase, st.Message, st.Code, st.Params = store.PhaseDegraded, e.Message, e.Code, e.Params
		return st, nil
	}
	conn, err := provider.Connection(ctx, svc.Store, obj.Spec.Server)
	if err != nil {
		// The site can't be told where a server it can't reach is; the
		// next reconcile looks again.
		e := i18n.From(err)
		st.Phase, st.Message, st.Code, st.Params, st.Socket = store.PhaseDegraded, e.Message, e.Code, e.Params, ""
		return st, nil
	}
	st.Socket = conn.Socket
	if st.Socket == "" && conn.Host != "" {
		st.Socket = conn.Host + ":" + strconv.Itoa(conn.Port)
	}
	return st, nil
}

// imagesReconciler keeps an image optimization's schedule and plans and
// records its runs.
type imagesReconciler struct{ m *Module }

func (r *imagesReconciler) Plan(ctx context.Context, obj *imagesObj, req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (r *imagesReconciler) Apply(ctx context.Context, obj *imagesObj, plan reconcile.Plan, ex reconcile.Executor) (ImageOptimizationStatus, error) {
	st := obj.Status
	if err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.m.now()); err != nil || obj.Deleted() {
		return st, err
	}
	r.schedule(&st, obj.Spec.every())
	return st, nil
}

// schedule keeps when an image optimization runs next on its schedule:
// never without one, and at most a period from now.
func (r *imagesReconciler) schedule(st *ImageOptimizationStatus, every time.Duration) {
	switch {
	case every == 0:
		st.NextRun = nil
	case st.NextRun == nil || st.NextRun.After(r.m.now().Add(every)):
		next := r.m.now().Add(every)
		st.NextRun = &next
	}
}

// MergeStatus implements reconcile.StatusMerger. An image optimization's
// reconcile owns the fields every status has and keeps its schedule; a run
// records what it saved, where the next one starts and when it is due,
// which can be while the optimization is reconciled, and what it recorded
// stays, kept to the schedule as Apply keeps it.
func (r *imagesReconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	var got ImageOptimizationStatus
	if err := json.Unmarshal(applied, &got); err != nil {
		return nil, false, err
	}
	cur, err := ImageOptimization.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	st := cur.Status
	st.Status = got.Status
	if got.Phase != store.PhaseFailed && !cur.Deleted() {
		r.schedule(&st, cur.Spec.every())
	}
	out, err := json.Marshal(st)
	return out, false, err
}

// imagesInput is what a run of image optimization does.
func (r *imagesReconciler) imagesInput(ctx context.Context, rd store.Reader, obj *imagesObj) (ImagesInput, error) {
	s, err := readSite(ctx, rd, obj.Spec.Site)
	if err != nil {
		return ImagesInput{}, err
	}
	if s.res.Scope != obj.Scope || s.account == "" {
		return ImagesInput{}, ErrOtherAccount.New("what", s.name())
	}
	in := ImagesInput{
		Account: s.account, Site: s.spec.Name, Paths: imageFolders(s.direct(), s.app(), obj.Spec.Paths),
		Lossy: obj.Spec.Lossy, Quality: obj.Spec.Quality, WebP: obj.Spec.WebP, MaxFiles: maxImagesPerRun,
	}
	if obj.Status.Since != nil {
		in.Since = *obj.Status.Since
	}
	return in, in.Validate()
}

// PlanAction implements reconcile.ActionPlanner: a run installs the tools
// the first time, and says which folders it goes through.
func (r *imagesReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := ImageOptimization.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	if req.Action != "run" {
		return reconcile.ActionPlan{}, i18n.ErrUnknownName.New("what", "action", "name", req.Action)
	}
	in, err := r.imagesInput(ctx, req.Read, obj)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	steps, err := modules.InstallSteps(ctx, req.Read, r.m.Manifest(), imageToolsUpstream, modules.Install{})
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	if obj.Spec.Lossy {
		// Lossy recompression changes the images for good, so the site's
		// files are snapshotted first where the backups module keeps
		// snapshots; without it the run goes ahead, as its preview says.
		before, err := r.snapshotFirst(ctx, req.Read, obj)
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		steps = append(before, steps...)
	}
	var effects []system.Effect
	for _, p := range in.Paths {
		effects = append(effects, system.Effect{Type: system.EffectFile, Action: "optimize", Target: siteDirOf(in.Account, in.Site) + "/" + p,
			Detail: "JPEG and PNG images changed since the last run"})
	}
	return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: steps, Effects: effects}}, nil
}

// snapshotFirst returns the steps that snapshot a site's files before a
// lossy run, named after the images the run looks at, so a preview and its
// apply ask for the same snapshot.
func (r *imagesReconciler) snapshotFirst(ctx context.Context, rd store.Reader, obj *imagesObj) ([]agent.Step, error) {
	svc := r.m.services()
	if svc == nil {
		return nil, nil
	}
	snaps, err := capabilities.Snapshots.Get(svc.Capabilities)
	if err != nil {
		return nil, nil
	}
	site, err := rd.Get(ctx, obj.Spec.Site)
	if err != nil {
		return nil, err
	}
	reason := "Before optimizing its images with lossy recompression"
	if obj.Status.Since != nil {
		reason += ", those changed since " + obj.Status.Since.Format(time.RFC3339)
	}
	return snaps.Before(ctx, rd, capabilities.SnapshotRequest{Resource: site, Reason: reason})
}

// ApplyAction implements reconcile.ActionApplier: it runs the tools once
// they are installed, and records what the run saved.
func (r *imagesReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	obj, err := ImageOptimization.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	svc := r.m.services()
	if svc == nil || svc.Agent == nil {
		return nil, nil
	}
	in, err := r.imagesInput(ctx, req.Read, obj)
	if err != nil {
		return nil, err
	}
	client, err := r.m.agentOn(ctx, obj.Server)
	if err != nil {
		return nil, err
	}
	run, err := OptimizeImages.Call(ctx, client, in, agent.CallOptions{Owner: obj.ID})
	if err != nil {
		if store.ErrNotFound.Is(err) || i18n.From(err).Code == "core.not_found" {
			return nil, ErrNoSiteFiles.New("site", in.Account+"/"+in.Site)
		}
		return nil, err
	}
	now := r.m.now()
	if err := r.m.updateStatus(ctx, obj.ID, func(res *store.Resource) error {
		o, err := ImageOptimization.Decode(res)
		if err != nil {
			return err
		}
		o.Status.Last = &run
		o.Status.Runs++
		o.Status.SavedBytes += max(0, run.BytesBefore-run.BytesAfter)
		// Images left for the next run are looked at again from the same
		// time; the rest from when this run started.
		if !run.More {
			started := run.Started
			o.Status.Since = &started
		}
		if every := o.Spec.every(); every > 0 {
			next := now.Add(every)
			if run.More {
				next = now.Add(time.Hour)
			}
			o.Status.NextRun = &next
		}
		return encodeStatus(res, o.Status)
	}); err != nil {
		return nil, err
	}
	return run, nil
}

// updateStatus changes a resource's status with what fn makes of it.
// Status writes don't change the resource's revision, so they never
// conflict with changes of its settings.
func (m *Module) updateStatus(ctx context.Context, id store.ID, fn func(*store.Resource) error) error {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return nil
	}
	err := svc.Store.Write(ctx, store.WriteMeta{Actor: "system:performance"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, id)
		if err != nil {
			return err
		}
		if err := fn(r); err != nil {
			return err
		}
		return tx.UpdateStatus(ctx, id, r.Status)
	})
	if store.ErrNotFound.Is(err) {
		return nil
	}
	return err
}

// encodeStatus writes a typed status back into a resource.
func encodeStatus(r *store.Resource, status any) error {
	raw, err := json.Marshal(status)
	if err != nil {
		return err
	}
	r.Status = raw
	return nil
}

// merged is a reconciler as the runner sees it, whose status m merges into
// the one stored, keeping the actions of the reconciler it wraps.
func merged(rec reconcile.Reconciler, m reconcile.StatusMerger) reconcile.Reconciler {
	ap, planner := rec.(reconcile.ActionPlanner)
	aa, applier := rec.(reconcile.ActionApplier)
	if planner && applier {
		return mergingActions{merging: merging{Reconciler: rec, m: m}, ap: ap, aa: aa}
	}
	return merging{Reconciler: rec, m: m}
}

type merging struct {
	reconcile.Reconciler
	m reconcile.StatusMerger
}

func (r merging) MergeStatus(ctx context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	return r.m.MergeStatus(ctx, stored, applied)
}

func (r merging) Concurrency() int {
	if l, ok := r.Reconciler.(reconcile.Limiter); ok {
		return l.Concurrency()
	}
	return 0
}

type mergingActions struct {
	merging
	ap reconcile.ActionPlanner
	aa reconcile.ActionApplier
}

func (r mergingActions) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	return r.ap.PlanAction(ctx, req)
}

func (r mergingActions) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	return r.aa.ApplyAction(ctx, req)
}
