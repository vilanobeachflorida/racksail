package performance

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

func init() {
	Profile.WithValidator(validateProfile)
	Preset.WithValidator(validatePreset)
	Comparison.WithValidator(validateComparison)
	CapacityTest.WithValidator(validateCapacityTest)
	ObjectCache.WithValidator(validateObjectCache)
	ImageOptimization.WithValidator(validateImages)
}

// fieldErrors gathers what is wrong with a spec, by field.
type fieldErrors []i18n.FieldError

func (f *fieldErrors) add(path string, d *i18n.Def, params ...any) {
	*f = append(*f, i18n.Field(path, d, params...))
}

func (f *fieldErrors) bad(path, reason string) { f.add(path, i18n.ErrBadValue, "reason", reason) }

func (f fieldErrors) err() error {
	if len(f) == 0 {
		return nil
	}
	slices.SortStableFunc(f, func(a, b i18n.FieldError) int { return strings.Compare(a.Path, b.Path) })
	return i18n.Invalid(f...)
}

// immutable refuses a change of a field that can't change once set.
func (f *fieldErrors) immutable(path string, changed bool) {
	if changed {
		f.add(path, i18n.ErrImmutable)
	}
}

// targetOf reads what a resource of the module is about, as the change set
// leaves it, and holds it to the resource's own owner: a site or a server
// of another account is reported as such, never read.
func targetOf(ctx context.Context, id store.ID, scope store.Scope, field string, kinds ...string) (*store.Resource, error) {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil, nil
	}
	r, err := rd.Get(ctx, id)
	if store.ErrNotFound.Is(err) || err == nil && r.Deleted() {
		return nil, i18n.Invalid(i18n.Field(field, store.ErrNotFound, "what", string(id)))
	}
	if err != nil {
		return nil, err
	}
	if !slices.Contains(kinds, r.Kind) {
		return nil, i18n.Invalid(ErrNotTarget.New("what", string(id)).At(field))
	}
	if r.Scope != scope {
		return nil, i18n.Invalid(ErrOtherAccount.New("what", string(id)).At(field))
	}
	return r, nil
}

func validateProfile(ctx context.Context, obj, old *profileObj) error {
	s := obj.Spec
	var f fieldErrors
	if s.Target == "" {
		f.add("spec.target", i18n.ErrRequired)
	}
	if old != nil {
		f.immutable("spec.target", old.Spec.Target != s.Target)
	}
	for i, id := range s.Ignore {
		if _, ok := ruleByID(id); !ok {
			f = append(f, ErrUnknownRule.New("rule", id).At(fmt.Sprintf("spec.ignore[%d]", i)))
		}
	}
	for i, id := range s.AutoTune.Rules {
		r, ok := ruleByID(id)
		switch {
		case !ok:
			f = append(f, ErrUnknownRule.New("rule", id).At(fmt.Sprintf("spec.autoTune.rules[%d]", i)))
		case !r.AutoTune:
			f.bad(fmt.Sprintf("spec.autoTune.rules[%d]", i), "auto-tune can't apply what "+id+" suggests on its own")
		}
	}
	if err := f.err(); err != nil {
		return err
	}
	r, err := targetOf(ctx, s.Target, obj.Scope, "spec.target", kindSite, kindServer)
	if err != nil || r == nil {
		return err
	}
	// Auto-tune changes the target's settings on its own, as Racksail
	// within the target's account, so only someone who may change them can
	// turn it on or let it change more. Turning it off or narrowing it is
	// for anyone who may change the profile.
	var was *ProfileSpec
	if old != nil {
		was = &old.Spec
	}
	if s.widensAutoTune(was, r.Kind) && !mayChange(ctx, r) {
		return i18n.Invalid(ErrAutoTuneDenied.New("target", targetName(r)).At("spec.autoTune"))
	}
	return nil
}

func validatePreset(ctx context.Context, obj, old *presetObj) error {
	s := obj.Spec
	var f fieldErrors
	if s.Site == "" {
		f.add("spec.site", i18n.ErrRequired)
	}
	if old != nil {
		f.immutable("spec.site", old.Spec.Site != s.Site)
	}
	checkPageCache(&f, "spec.pageCache", s.PageCache)
	if err := f.err(); err != nil {
		return err
	}
	r, err := targetOf(ctx, s.Site, obj.Scope, "spec.site", kindSite)
	if err != nil || r == nil {
		return err
	}
	site := &site{res: r}
	if err := decodeJSON(r.Spec, &site.spec); err != nil {
		return err
	}
	if !site.php() {
		return i18n.Invalid(ErrNotPHP.New("site", site.name(), "what", "PHP settings for "+appTitle(s.App)).At("spec.site"))
	}
	return nil
}

// checkPageCache holds a preset's page cache to what the edge takes, by
// asking the edge's own rules about each setting: a site given what the
// edge refuses would be refused with it.
func checkPageCache(f *fieldErrors, path string, pc PresetPageCache) {
	takes := func(c edge.CacheRule) bool {
		if c.TTL == 0 {
			c.TTL = time.Minute
		}
		return (&edge.Rules{Cache: &c}).Validate() == nil
	}
	if !takes(edge.CacheRule{TTL: time.Duration(pc.TTLSeconds) * time.Second}) {
		f.bad(path+".ttlSeconds", "keep pages for at most a week")
	}
	for i, p := range pc.Exclude {
		if !takes(edge.CacheRule{Exclude: []string{p}}) {
			f.bad(fmt.Sprintf("%s.exclude[%d]", path, i), "use a path that starts with /, without a query, which the edge matches pages by")
		}
	}
	for i, c := range pc.BypassCookies {
		if !takes(edge.CacheRule{BypassCookies: []string{c}}) {
			f.bad(fmt.Sprintf("%s.bypassCookies[%d]", path, i), "use the start of a cookie's name")
		}
	}
}

func validateComparison(ctx context.Context, obj, old *comparisonObj) error {
	s := obj.Spec
	var f fieldErrors
	if s.Target == "" {
		f.add("spec.target", i18n.ErrRequired)
	}
	for i, c := range s.Changes {
		if !settingPathPattern.MatchString(c.Path) {
			f.bad(fmt.Sprintf("spec.changes[%d].path", i), "use a setting's path in the target's settings, such as php.workers")
		}
	}
	for i, name := range s.Metrics {
		if _, ok := metricInfo[name]; !ok {
			f.bad(fmt.Sprintf("spec.metrics[%d]", i), "there is no measurement called "+name)
		}
	}
	if s.Rule != "" {
		if _, ok := ruleByID(s.Rule); !ok && s.Rule != "page-cache" && s.Rule != "object-cache" {
			f = append(f, ErrUnknownRule.New("rule", s.Rule).At("spec.rule"))
		}
	}
	if old != nil {
		o := old.Spec
		f.immutable("spec.target", o.Target != s.Target)
		f.immutable("spec.source", o.Source != s.Source)
		f.immutable("spec.rule", o.Rule != s.Rule)
		f.immutable("spec.changes", !sameValue(mustJSON(o.Changes), mustJSON(s.Changes)))
		f.immutable("spec.resources", !slices.Equal(o.Resources, s.Resources))
		f.immutable("spec.madeBy", !sameMaker(o.MadeBy, s.MadeBy))
		f.immutable("spec.params", !maps.Equal(o.Params, s.Params))
		// What a rollback says can't be rewritten; undoing the rollback,
		// which puts the change back, clears it.
		f.immutable("spec.rolledBack", o.RolledBack != nil && s.RolledBack != nil && *s.RolledBack != *o.RolledBack)
	}
	if err := f.err(); err != nil {
		return err
	}
	if old != nil {
		// The target may be gone since; the record of what changed stays.
		return nil
	}
	r, err := targetOf(ctx, s.Target, obj.Scope, "spec.target", kindSite, kindServer)
	if err != nil {
		return err
	}
	// Rolling the change back puts back what the comparison says the
	// target had, so only someone who may change the target records it.
	if r != nil && len(s.Changes) > 0 && !mayChange(ctx, r) {
		return i18n.Invalid(ErrNotChangeable.New("target", targetName(r)).At("spec.changes"))
	}
	return checkResources(ctx, obj)
}

// mayChange says the actor behind a change may change a resource's
// settings. What Racksail checks with no actor, it does on its own.
func mayChange(ctx context.Context, r *store.Resource) bool {
	actor, ok := auth.ActorFrom(ctx)
	if !ok {
		return true
	}
	az, ok := auth.AuthorizerFrom(ctx)
	if !ok {
		return true
	}
	return az.Authorize(ctx, actor, auth.KindPermission(r.Kind, "update"), auth.Target{Scope: r.Scope, Object: r.ID}) == nil
}

// targetName is how messages name a site or a database server.
func targetName(r *store.Resource) string {
	if r.Kind == kindSite {
		s := &site{res: r}
		if decodeJSON(r.Spec, &s.spec) == nil && s.name() != "" {
			return s.name()
		}
	}
	var spec struct {
		Name string `json:"name"`
	}
	if decodeJSON(r.Spec, &spec) == nil && spec.Name != "" {
		return spec.Name
	}
	return string(r.ID)
}

// checkResources holds what a comparison removes when its change is
// rolled back to what a change of the module makes for its target: the
// target's own object cache or app preset, in the comparison's scope.
// Rolling back has no more access than whoever made the change, and even
// so a comparison names nothing else.
func checkResources(ctx context.Context, obj *comparisonObj) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	var f fieldErrors
	for i, id := range obj.Spec.Resources {
		path := fmt.Sprintf("spec.resources[%d]", i)
		r, err := rd.Get(ctx, id)
		switch {
		case store.ErrNotFound.Is(err) || err == nil && r.Deleted():
			f = append(f, i18n.Field(path, store.ErrNotFound, "what", string(id)))
		case err != nil:
			return err
		case !removable(r, obj):
			f = append(f, ErrNotRemovable.New("what", string(id), "target", string(obj.Spec.Target)).At(path))
		}
	}
	return f.err()
}

// removable says rolling back a comparison's change may remove a resource
// it lists: an object cache or an app preset of the comparison's target,
// in the comparison's own scope.
func removable(r *store.Resource, cmp *comparisonObj) bool {
	if r.Scope != cmp.Scope || r.Kind != ObjectCache.Name() && r.Kind != Preset.Name() {
		return false
	}
	var spec struct {
		Site store.ID `json:"site"`
	}
	return decodeJSON(r.Spec, &spec) == nil && spec.Site != "" && spec.Site == cmp.Spec.Target
}

func validateCapacityTest(ctx context.Context, obj, old *capacityObj) error {
	s := obj.Spec
	var f fieldErrors
	if s.Site == "" {
		f.add("spec.site", i18n.ErrRequired)
	}
	if old != nil {
		f.immutable("spec.site", old.Spec.Site != s.Site)
	}
	if s.Host != "" && !loadHostPattern.MatchString(s.Host) {
		f.bad("spec.host", "use one of the names the site is served at, such as www.example.com")
	}
	if s.StepSeconds > 0 && s.StepSeconds < minStepSeconds {
		f.bad("spec.stepSeconds", fmt.Sprintf("a step lasts at least %d seconds", minStepSeconds))
	}
	if err := f.err(); err != nil {
		return err
	}
	r, err := targetOf(ctx, s.Site, obj.Scope, "spec.site", kindSite)
	if err != nil || r == nil || s.Host == "" {
		return err
	}
	site, err := siteOfSpec(r)
	if err != nil {
		return err
	}
	if !servedAt(site, s.Host) {
		return i18n.Invalid(ErrNoHost.New("site", site.name(), "host", s.Host).At("spec.host"))
	}
	return nil
}

func validateObjectCache(ctx context.Context, obj, old *objectCacheObj) error {
	s := obj.Spec
	var f fieldErrors
	if s.Site == "" {
		f.add("spec.site", i18n.ErrRequired)
	}
	if old != nil {
		f.immutable("spec.site", old.Spec.Site != s.Site)
		f.immutable("spec.engine", old.Spec.engine() != s.engine())
		f.immutable("spec.server", old.Spec.Server != "" && old.Spec.Server != s.Server)
	}
	if err := f.err(); err != nil {
		return err
	}
	_, err := targetOf(ctx, s.Site, obj.Scope, "spec.site", kindSite)
	return err
}

func validateImages(ctx context.Context, obj, old *imagesObj) error {
	s := obj.Spec
	var f fieldErrors
	if s.Site == "" {
		f.add("spec.site", i18n.ErrRequired)
	}
	if old != nil {
		f.immutable("spec.site", old.Spec.Site != s.Site)
	}
	for i, p := range s.Paths {
		if _, err := cleanSitePath(p); err != nil {
			f.bad(fmt.Sprintf("spec.paths[%d]", i), "use a folder of the site's files, such as wp-content/uploads")
		}
	}
	if s.Quality < 0 || s.Quality > 100 {
		f.bad("spec.quality", "use a quality from 1 to 100")
	}
	if err := f.err(); err != nil {
		return err
	}
	_, err := targetOf(ctx, s.Site, obj.Scope, "spec.site", kindSite)
	return err
}

// siteOfSpec reads a site's settings and status, without its account.
func siteOfSpec(r *store.Resource) (*site, error) {
	s := &site{res: r}
	if err := decodeJSON(r.Spec, &s.spec); err != nil {
		return nil, err
	}
	_ = decodeJSON(r.Status, &s.status)
	return s, nil
}
