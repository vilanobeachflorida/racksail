package builder

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/builder/oci"
)

// CacheSpec is how the builder keeps builds and where it gets them.
type CacheSpec struct {
	// KeepUnusedDays is how long a build no recipe uses stays, so going
	// back to it doesn't build it again.
	KeepUnusedDays int `json:"keepUnusedDays" minimum:"0" maximum:"3650" doc:"How many days a build no recipe uses stays in the cache; 0 removes it at the next cleanup"`
	// KeepRootsDays is how long a build root no build used stays.
	KeepRootsDays int `json:"keepRootsDays" minimum:"0" maximum:"3650" doc:"How many days a build root no build used stays"`
	// MaxSizeGB caps the cache; unused builds go first, the least
	// recently used first.
	MaxSizeGB int `json:"maxSizeGB,omitempty" minimum:"0" maximum:"100000" doc:"The most the cache may hold, in GB; unused builds go first when it has more. 0 for no limit"`
	// LocalOnly compiles every recipe here rather than downloading
	// prebuilt bundles.
	LocalOnly bool `json:"localOnly,omitempty" doc:"Compile every build on this server, never downloading prebuilt bundles"`
	// Registry is where prebuilt bundles come from: Racksail's, or a mirror
	// of it. Bundles must be signed by Racksail's builds workflow either
	// way.
	Registry string `json:"registry,omitempty" maxLength:"255" doc:"The OCI repository prebuilt bundles come from, such as a mirror of Racksail's; their signatures are checked against Racksail's builds workflow wherever they come from"`
	// BuildJobs and BuildMemoryMB bound local builds.
	BuildJobs     int `json:"buildJobs,omitempty" minimum:"0" maximum:"64" doc:"How many compile jobs a build runs at once; 0 uses half the server's processors"`
	BuildMemoryMB int `json:"buildMemoryMB,omitempty" minimum:"0" maximum:"262144" doc:"The most memory a build may use, in MB; 0 for 2048"`
	BuildMinutes  int `json:"buildMinutes,omitempty" minimum:"0" maximum:"1440" doc:"How long a build may take before it is stopped, in minutes; 0 for 240"`
	// BuildsAtOnce bounds the builds compiling here at once, which leaves
	// the panel's job queue room for everything else; the rest wait, the
	// accounts that have builds waiting taking turns.
	BuildsAtOnce int `json:"buildsAtOnce,omitempty" minimum:"0" maximum:"2" doc:"How many builds compile on this server at once; 0 for one. The others wait their turn, each account with builds waiting in turn"`

	// given says the spec was read from settings someone wrote, in which
	// a zero is what they asked for.
	given bool
}

// UnmarshalJSON reads settings, giving the fields they leave out their
// defaults: a cache made with only some settings, such as localOnly,
// keeps unused builds and roots their default days rather than none.
func (s *CacheSpec) UnmarshalJSON(data []byte) error {
	type plain CacheSpec
	p := plain(DefaultCacheSpec())
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*s = CacheSpec(p)
	s.given = true
	return nil
}

// CacheStatus is what the build cache holds.
type CacheStatus struct {
	store.Status
	Bundles     []CachedBundle `json:"bundles,omitempty" doc:"The builds in the cache"`
	Roots       []CachedRoot   `json:"roots,omitempty" doc:"The build roots"`
	Sources     []CachedSource `json:"sources,omitempty" doc:"The downloaded sources"`
	Leftovers   []string       `json:"leftovers,omitempty" doc:"What builds and downloads that stopped halfway left"`
	Bytes       int64          `json:"bytes,omitempty" doc:"What the builds, their packed copies and the sources take, in bytes"`
	Checked     time.Time      `json:"checked,omitzero" doc:"When what the cache holds was last read"`
	LastCleanup time.Time      `json:"lastCleanup,omitzero" doc:"When a cleanup last removed something"`
	Freed       int64          `json:"freed,omitempty" doc:"What the last cleanup that removed something freed, in bytes"`
}

// CleanInput asks for a cleanup now.
type CleanInput struct {
	All bool `json:"all,omitempty" doc:"Remove every build and build root nothing uses now, however recently they were used"`
}

// CleanOutput is what a cleanup did.
type CleanOutput struct {
	Removed []string `json:"removed,omitempty" doc:"What was removed"`
	Freed   int64    `json:"freed" doc:"What was freed, in bytes"`
}

// Cache is builder.cache.
var Cache = store.Define[CacheSpec, CacheStatus](store.KindInfo{
	Name: "builder.cache", Prefix: "bcch", Scope: store.ScopeServer, Singleton: true,
	Title: "Build cache", Plural: "caches",
	Description: "How the builder keeps builds: how long builds and build roots nothing uses stay, how large the cache may grow, where " +
		"prebuilt bundles come from, and the limits of builds compiled here. Without it the builder keeps unused builds 14 days and " +
		"build roots 30.",
	Actions: []store.Action{{
		Name: "clean", Title: "Clean up", ChangeTitle: "Clean up a build cache", Summary: "Remove builds nothing uses",
		Description: "Removes the builds no recipe uses and the build roots and downloaded sources no build used, whose days are up, or with all every one of them now, " +
			"leaving alone what a running build uses and the builds services run from. They are downloaded or built again when a recipe needs them. " +
			"The preview lists what the cache held when it was last read.",
		Risk: store.RiskMedium, Input: CleanInput{}, Output: CleanOutput{}, Past: "cleaned",
	}},
	Risks: store.Risks{Delete: store.RiskLow},
	UI: store.UIHints{
		Icon: "database",
		Fields: map[string]store.FieldHint{"registry": {Advanced: true, Placeholder: DefaultRegistry}, "buildJobs": {Advanced: true}, "buildMemoryMB": {Advanced: true},
			"buildMinutes": {Advanced: true}, "buildsAtOnce": {Advanced: true}},
		Hidden: true,
	},
	Backup: store.Backup{Exclude: true, Reason: "The cache holds builds, which are made again from their recipes; its settings are in the store."},
}).WithDefaults(func(_ context.Context, obj *store.Object[CacheSpec, CacheStatus]) error {
	// A cache made without settings at all keeps the defaults.
	if obj.Spec == (CacheSpec{}) {
		obj.Spec = DefaultCacheSpec()
	}
	return nil
}).WithValidator(func(_ context.Context, obj, _ *store.Object[CacheSpec, CacheStatus]) error {
	if r := obj.Spec.Registry; r != "" {
		if _, err := oci.ParseRepository(r); err != nil {
			return i18n.Invalid(i18n.Field("spec.registry", i18n.ErrBadValue, "reason", "give a repository such as "+DefaultRegistry))
		}
	}
	return nil
})

// DefaultCacheSpec is how the builder keeps builds without settings.
func DefaultCacheSpec() CacheSpec {
	return CacheSpec{KeepUnusedDays: 14, KeepRootsDays: 30}
}

// registry is where prebuilt bundles come from, or empty for none.
func (s CacheSpec) registry() string {
	if s.LocalOnly {
		return ""
	}
	if s.Registry != "" {
		return s.Registry
	}
	return DefaultRegistry
}

// slots is how many builds compile at once.
func (s CacheSpec) slots() int {
	if s.BuildsAtOnce <= 0 {
		return 1
	}
	return min(s.BuildsAtOnce, 2)
}

// buildLimits returns the limits of a local build on a server with cpus
// processors.
func (s CacheSpec) buildLimits(cpus int) (jobs, memoryMB, minutes int) {
	jobs, memoryMB, minutes = s.BuildJobs, s.BuildMemoryMB, s.BuildMinutes
	if jobs <= 0 {
		jobs = max(1, cpus/2)
	}
	if memoryMB <= 0 {
		memoryMB = defaultBuildMemoryMB
	}
	if minutes <= 0 {
		minutes = 240
	}
	return jobs, memoryMB, minutes
}

// cacheSettings reads the cache's settings, or the defaults while there
// are none.
func cacheSettings(ctx context.Context, rd store.Reader) (CacheSpec, *store.Object[CacheSpec, CacheStatus], error) {
	page, err := rd.List(ctx, store.Query{Kind: Cache.Name(), Limit: 1})
	if err != nil {
		return CacheSpec{}, nil, err
	}
	for _, r := range page.Items {
		if r.Deleted() {
			continue
		}
		obj, err := Cache.Decode(r)
		if err != nil {
			return CacheSpec{}, nil, err
		}
		return obj.Spec, obj, nil
	}
	return DefaultCacheSpec(), nil, nil
}

// inUse lists the recipe hashes recipes use: what they ask for, the build
// in use and the one before, kept to go back to.
func inUse(ctx context.Context, rd store.Reader) ([]string, error) {
	var out []string
	q := store.Query{Kind: Recipe.Name(), Limit: store.MaxLimit}
	for {
		page, err := rd.List(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, r := range page.Items {
			if r.Deleted() {
				continue
			}
			obj, err := Recipe.Decode(r)
			if err != nil {
				return nil, err
			}
			out = append(out, obj.Spec.Hash())
			for _, ref := range []*BuildRef{obj.Status.Active, obj.Status.Previous} {
				if ref != nil && ValidHash(ref.Hash) {
					out = append(out, ref.Hash)
				}
			}
		}
		if page.Next == "" {
			break
		}
		q.Cursor = page.Next
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// cleanupInput is what a cleanup with the settings keeps.
func cleanupInput(spec CacheSpec, keep []string, all bool) CacheInput {
	return CacheInput{Keep: keep, KeepUnusedDays: spec.KeepUnusedDays, KeepRootsDays: spec.KeepRootsDays, MaxBytes: int64(spec.MaxSizeGB) << 30, All: all}
}

// cacheReconciler cleans the cache up as new settings say when they are
// applied, and otherwise reads what the cache holds into its status, as
// every resync and every action of the cache does: the module cleans up on
// its own every hour, and the clean action when asked.
type cacheReconciler struct{ m *Module }

func (r cacheReconciler) Plan(ctx context.Context, obj *store.Object[CacheSpec, CacheStatus], req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() {
		return reconcile.Plan{}, nil
	}
	keep, err := inUse(ctx, req.Read)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if obj.Status.ObservedGeneration < obj.Generation {
		return reconcile.Plan{Steps: []agent.Step{CleanCache.Titled("Clean up the build cache", cleanupInput(obj.Spec, keep, false))}}, nil
	}
	return reconcile.Plan{Steps: []agent.Step{CacheInventory.Titled("Read what the build cache holds", CacheInput{Keep: keep})}}, nil
}

func (r cacheReconciler) Apply(ctx context.Context, obj *store.Object[CacheSpec, CacheStatus], plan reconcile.Plan, ex reconcile.Executor) (CacheStatus, error) {
	st := obj.Status
	results, err := ex.Run(ctx, plan.Steps)
	now := time.Now().UTC()
	st.ObservedGeneration = obj.Generation
	if err != nil {
		e := i18n.From(err)
		st.Phase, st.Message, st.Code, st.Params = store.PhaseFailed, e.Message, e.Code, e.Params
		st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "ApplyFailed", Message: e.Message, Code: e.Code, Params: e.Params, ObservedGeneration: obj.Generation}, now)
		return st, err
	}
	for _, res := range results {
		var out CacheOutput
		if (res.Step.Op == CleanCache.Name() || res.Step.Op == CacheInventory.Name()) && json.Unmarshal(res.Output, &out) == nil {
			r.record(ctx, &st, out, now)
		}
	}
	st.Phase, st.Message, st.Code, st.Params = store.PhaseReady, "", "", nil
	st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionTrue, Reason: "Applied", ObservedGeneration: obj.Generation}, now)
	return st, nil
}

// record keeps what a cleanup left in the cache's status, and tells the
// timeline what it removed.
func (r cacheReconciler) record(ctx context.Context, st *CacheStatus, out CacheOutput, now time.Time) {
	removed := map[string]bool{}
	for _, p := range out.Removed {
		removed[p] = true
	}
	st.Bundles, st.Roots, st.Sources, st.Leftovers = nil, nil, nil, nil
	for _, b := range out.Bundles {
		if !removed[b.Path] {
			st.Bundles = append(st.Bundles, b)
		}
	}
	for _, root := range out.Roots {
		if !removed[rootDir(root.Name)] {
			st.Roots = append(st.Roots, root)
		}
	}
	for _, s := range out.Sources {
		if !removed[sourcePath(s.SHA256)] {
			st.Sources = append(st.Sources, s)
		}
	}
	for _, l := range out.Leftovers {
		if !removed[l] {
			st.Leftovers = append(st.Leftovers, l)
		}
	}
	st.Bytes = max(0, out.Bytes-out.Freed)
	st.Checked = now
	if len(out.Removed) > 0 {
		st.LastCleanup, st.Freed = now, out.Freed
		r.m.cleaned(ctx, out)
	}
}

// PlanAction says what cleaning up removes, from what the cache held when
// its status last read it; the cleanup itself runs once the change set is
// applied, and its output says what it removed.
func (r cacheReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	if req.Action != "clean" {
		return reconcile.ActionPlan{}, fmt.Errorf("builder: there is no action called %q", req.Action)
	}
	in, err := cleanInput(req.Input)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	obj, err := Cache.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	keep, err := inUse(ctx, req.Read)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	held := CacheOutput{Bundles: obj.Status.Bundles, Roots: obj.Status.Roots, Sources: obj.Status.Sources, Leftovers: obj.Status.Leftovers, Bytes: obj.Status.Bytes}
	now := obj.Status.Checked
	if now.IsZero() {
		now = time.Now()
	}
	_, _, effects := planCleanup(held, cleanupInput(obj.Spec, keep, in.All), now).effects()
	return reconcile.ActionPlan{Plan: reconcile.Plan{Effects: effects}}, nil
}

func cleanInput(raw json.RawMessage) (CleanInput, error) {
	var in CleanInput
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return in, i18n.ErrBadRequest.Wrap(err, "reason", err.Error())
		}
	}
	return in, nil
}

// ApplyAction cleans the cache up, records what it holds now in its
// status, tells the timeline, and returns what it removed.
func (r cacheReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	if req.Action != "clean" {
		return nil, fmt.Errorf("builder: there is no action called %q", req.Action)
	}
	in, err := cleanInput(req.Input)
	if err != nil {
		return nil, err
	}
	out, err := r.m.Clean(ctx, in.All)
	if err != nil {
		return nil, err
	}
	return CleanOutput{Removed: out.Removed, Freed: out.Freed}, nil
}
