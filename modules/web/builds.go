package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A site whose runtime the builder makes (runtime.builder) runs on a
// builder.recipe made for it through builder.runtimes: of its version,
// and for PHP with the extensions every PHP site gets and those it asks
// for. The site's hook asks for the recipe in the change that changes the
// site and lets it go with the site; its units run the runtime from the
// recipe's link, which the builder moves to each new build once it is
// ready, restarting the site's services and moving it back when one of
// them doesn't start on it. Until the first build is in place the site's
// services are set up but not started; the builder starts them as it
// switches, and has the site reconciled again.

// Errors of sites whose runtime the builder makes: what needs the runtime
// before the first build is in place, and what the site says meanwhile.
var (
	ErrBuildWaiting = i18n.Define("web.build_waiting", http.StatusConflict, "{site} waits for the first build of {runtime} the builder makes for it. Try again once the build is in place.")
	ErrBuildPending = i18n.Define("web.build_pending", http.StatusConflict, "The builder is making the site's {runtime}; the site starts once its first build is in place.")
)

// Title names the runtime and its version, such as PHP 8.4.
func (rt RuntimeStatus) Title() string {
	info, _ := runtimeInfo(rt.Name)
	return info.Title + " " + rt.Version
}

// usualPHPExtensions are the extensions every PHP site gets, which a PHP
// the builder makes has too, where its version has them.
var usualPHPExtensions = []string{"bcmath", "curl", "gd", "intl", "mbstring", "mysqli", "opcache", "pdo_mysql", "pdo_pgsql", "pgsql", "zip"}

// maxBuildRestarts and maxBuildChecks are the most a recipe restarts and
// checks.
const (
	maxBuildRestarts = 16
	maxBuildChecks   = 8
)

// buildsRuntime reports whether the builder makes a site's runtime.
func buildsRuntime(spec SiteSpec) bool {
	return spec.Runtime.Builder && runtimeNameOf(spec) != ""
}

// siteRuntimeRef identifies the runtime a site runs on among those its
// reconcile resolves.
func siteRuntimeRef(spec SiteSpec) string {
	name := runtimeNameOf(spec)
	if spec.Runtime.Builder {
		return name + "/builder"
	}
	return runtimeRef(name, spec.Runtime.Version, spec.Runtime.Build)
}

var majorOnly = lazyregexp.New(`^[0-9]+$`)

// offeredVersion is what the builder offers of a version a site names: the
// release it names, or the newest of a line. A Node.js line, such as 24,
// is the builder's newest line of that major version.
func offeredVersion(offers []capabilities.RuntimeOffer, runtime, version string) (capabilities.RuntimeVersion, bool) {
	var best capabilities.RuntimeVersion
	found := false
	for _, o := range offers {
		if o.Runtime != runtime {
			continue
		}
		for _, v := range o.Versions {
			switch {
			case v.Version == version:
				return v, true
			case v.Line == version && v.Latest,
				majorOnly.MatchString(version) && strings.HasPrefix(v.Version, version+".") && (!found || newerVersion(v.Version, best.Version)):
				best, found = v, true
			}
		}
	}
	return best, found
}

// newerVersion reports whether a is a later release than b.
func newerVersion(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) && i < len(pb); i++ {
		var x, y int
		_, _ = fmt.Sscanf(pa[i], "%d", &x)
		_, _ = fmt.Sscanf(pb[i], "%d", &y)
		if x != y {
			return x > y
		}
	}
	return len(pa) > len(pb)
}

// buildRecipe is the recipe of a site's runtime: its version, a Node.js
// major line as the builder's newest line of it, and for PHP the usual
// extensions its version has with those the site asks for.
func buildRecipe(offers []capabilities.RuntimeOffer, spec SiteSpec) capabilities.RuntimeRecipe {
	name := runtimeNameOf(spec)
	r := capabilities.RuntimeRecipe{Runtime: name, Version: spec.Runtime.Version}
	offered, ok := offeredVersion(offers, name, spec.Runtime.Version)
	if ok && majorOnly.MatchString(spec.Runtime.Version) {
		r.Version = offered.Line
	}
	if name != RuntimePHP {
		return r
	}
	exts := slices.Clone(spec.PHP.Extensions)
	if ok {
		for _, e := range usualPHPExtensions {
			if slices.ContainsFunc(offered.Extensions, func(o capabilities.RuntimeOption) bool { return o.Name == e && o.Available }) {
				exts = append(exts, e)
			}
		}
	}
	slices.Sort(exts)
	for _, e := range slices.Compact(exts) {
		r.Extensions = append(r.Extensions, capabilities.RuntimeExtension{Name: e})
	}
	return r
}

// buildUses are the site's services that run on its runtime, which restart
// on each new build, and the checks that confirm the ones that keep
// running started: the web process's copies, or PHP, and the workers. A
// sleeping site's service starts on the restart and stops again when
// nothing needs it, so its start alone says it runs on the build.
func buildUses(c *siteConfig) ([]string, []reconcile.HealthCheck) {
	var restart []string
	var checks []reconcile.HealthCheck
	add := func(unit string, stays bool) {
		if len(restart) >= maxBuildRestarts || slices.Contains(restart, unit) {
			return
		}
		restart = append(restart, unit)
		if stays && len(checks) < maxBuildChecks {
			checks = append(checks, reconcile.HealthCheck{Name: strings.TrimSuffix(unit, ".service"), Type: reconcile.CheckUnit, Target: unit})
		}
	}
	if c.Stack == StackPHP || c.Stack == StackApache {
		add(c.Base+".service", c.Stack == StackPHP && c.AlwaysOn)
	}
	for _, p := range c.Processes {
		if p.Type == ProcessWeb {
			for i := 0; i < p.Instances; i++ {
				add(c.unitName(p, i)+".service", c.AlwaysOn)
			}
		}
	}
	for _, p := range c.Processes {
		if p.Type != ProcessWeb {
			for i := 0; i < p.Instances; i++ {
				add(c.unitName(p, i)+".service", true)
			}
		}
	}
	return restart, checks
}

// buildRequest is what a site asks the builder for.
func (m *Module) buildRequest(ctx context.Context, rd store.Reader, builds capabilities.RuntimeBuilds, id store.ID, scope store.Scope, spec SiteSpec, st SiteStatus) (capabilities.RuntimeRequest, error) {
	offers, err := builds.Offers(ctx)
	if err != nil {
		return capabilities.RuntimeRequest{}, err
	}
	acct, err := account.Kind.Get(ctx, rd, scope.ID)
	if err != nil {
		return capabilities.RuntimeRequest{}, fmt.Errorf("the site's account: %w", err)
	}
	c, err := resolveSite(id, spec, st, siteInputs{Account: acct.Spec.Slug, Runtimes: map[string]*resolvedRuntime{}, Now: time.Now()})
	if err != nil {
		return capabilities.RuntimeRequest{}, err
	}
	restart, checks := buildUses(c)
	return capabilities.RuntimeRequest{
		Owner: capabilities.Owner{ID: id, Kind: Site.Name(), Scope: scope}, Name: runtimeNameOf(spec),
		Recipe: buildRecipe(offers, spec), Restart: restart, Checks: checks,
	}, nil
}

// siteBuild returns the changes that give a changed site the build its
// runtime runs on, when the builder makes it, and that let go of the one
// it ran on when it no longer does.
func (m *Module) siteBuild(ctx context.Context, rd store.Reader, rc changeset.ResourceChange, spec SiteSpec) ([]changeset.Change, error) {
	var before SiteSpec
	had := false
	if rc.Op == changeset.OpUpdate && json.Unmarshal(rc.Before, &before) == nil {
		had = buildsRuntime(before)
	}
	wants := buildsRuntime(spec)
	if !wants && !had {
		return nil, nil
	}
	builds, err := capabilities.Runtimes.Get(m.caps())
	if err != nil {
		if buildKey(spec) == buildKey(before) {
			// The builder is off and the site asks for what it has; it
			// keeps running from the build meanwhile.
			return nil, nil
		}
		return nil, i18n.Invalid(i18n.From(err).At("spec.runtime.builder"))
	}
	owner := capabilities.Owner{ID: rc.ID, Kind: Site.Name(), Scope: rc.Scope}
	var out []changeset.Change
	if had && (!wants || runtimeNameOf(before) != runtimeNameOf(spec)) {
		released, err := builds.Release(ctx, rd, owner)
		if err != nil {
			return nil, err
		}
		out = append(out, released...)
		if !wants {
			return out, nil
		}
	}
	var st SiteStatus
	if cur, err := Site.Get(ctx, rd, rc.ID); err == nil {
		st = cur.Status
	}
	req, err := m.buildRequest(ctx, rd, builds, rc.ID, rc.Scope, spec, st)
	if err != nil {
		return nil, err
	}
	plan, err := builds.Ensure(ctx, rd, req)
	if err != nil {
		return nil, buildFields(err, spec)
	}
	return append(out, plan.Changes...), nil
}

// buildKey is what of a site's settings the build the builder makes for
// it comes from.
func buildKey(spec SiteSpec) string {
	if !buildsRuntime(spec) {
		return ""
	}
	key := runtimeNameOf(spec) + " " + spec.Runtime.Version
	if runtimeNameOf(spec) == RuntimePHP {
		exts := slices.Clone(spec.PHP.Extensions)
		slices.Sort(exts)
		key += " " + strings.Join(slices.Compact(exts), ",")
	}
	return key
}

// checkBuilder refuses a change of what a site asks the builder for while
// the builder is off: only the builder makes the build, or lets go of it.
// Other changes go through, and the site keeps running from the build it
// has meanwhile.
func (m *Module) checkBuilder(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Kind != Site.Name() || ch.Op == changeset.OpDelete {
		return nil
	}
	var after, before SiteSpec
	if err := json.Unmarshal(ch.After, &after); err != nil {
		return nil
	}
	if len(ch.Before) > 0 {
		_ = json.Unmarshal(ch.Before, &before)
	}
	if buildKey(after) == buildKey(before) {
		return nil
	}
	if _, err := capabilities.Runtimes.Get(m.caps()); err != nil {
		return i18n.Invalid(i18n.From(err).At("spec.runtime.builder"))
	}
	return nil
}

// releaseBuilds returns the deletes of the builds made for sites that
// go.
func (m *Module) releaseBuilds(ctx context.Context, rd store.Reader, rc changeset.ResourceChange) ([]changeset.Change, error) {
	builds, err := capabilities.Runtimes.Get(m.caps())
	if err != nil {
		return nil, nil
	}
	scope := rc.Scope
	if scope.Level == "" {
		if cur, err := rd.Get(ctx, rc.ID); err == nil {
			scope = cur.Scope
		}
	}
	return builds.Release(ctx, rd, capabilities.Owner{ID: rc.ID, Kind: Site.Name(), Scope: scope})
}

// buildFields says what the builder refused of a site's build at the
// site's own settings: its version, or the extensions it asks for.
func buildFields(err error, spec SiteSpec) error {
	e := i18n.From(err)
	if !i18n.ErrInvalid.Is(err) || len(e.Fields) == 0 {
		return err
	}
	fields := make([]i18n.FieldError, 0, len(e.Fields))
	for _, f := range e.Fields {
		switch {
		case f.Path == "spec.version":
			f.Path = "spec.runtime.version"
		case strings.HasPrefix(f.Path, "spec.extensions"):
			f.Path = "spec.php.extensions"
			if name, ok := f.Params["extension"].(string); ok {
				if i := slices.Index(spec.PHP.Extensions, name); i >= 0 {
					f.Path = fmt.Sprintf("spec.php.extensions[%d]", i)
				}
			}
		default:
			f.Path = "spec.runtime.builder"
		}
		fields = append(fields, f)
	}
	return i18n.Invalid(fields...)
}

// builtRuntime is the runtime of a site the builder makes it for, as its
// units run it: from the link of the recipe made for it, whose build the
// builder installs; Active is empty until the first is in place.
func (m *Module) builtRuntime(ctx context.Context, rd store.Reader, obj *store.Object[SiteSpec, SiteStatus]) (*resolvedRuntime, error) {
	builds, err := capabilities.Runtimes.Get(m.caps())
	if err != nil {
		// With the builder off, its links and builds stay, and the site
		// runs from the one it had.
		if st := obj.Status.Runtime; st != nil && st.Recipe != "" && st.Path != "" {
			info, _ := runtimeInfo(st.Name)
			return &resolvedRuntime{
				Name: st.Name, Version: obj.Spec.Runtime.Version, Patch: st.Patch, Dir: st.Path,
				Bin: []string{path.Join(st.Path, "bin"), path.Join(st.Path, "sbin")}, JIT: info.compiles(true), Legacy: obj.Status.Legacy,
				Build: st.Build, Recipe: st.Recipe, Active: st.Active,
			}, nil
		}
		return nil, err
	}
	req, err := m.buildRequest(ctx, rd, builds, obj.ID, obj.Scope, obj.Spec, obj.Status)
	if err != nil {
		return nil, err
	}
	plan, err := builds.Ensure(ctx, rd, req)
	if err != nil {
		return nil, err
	}
	if plan.Path == "" {
		return nil, fmt.Errorf("the builder has no recipe for %s yet", obj.Spec.Name)
	}
	name := runtimeNameOf(obj.Spec)
	info, _ := runtimeInfo(name)
	rt := &resolvedRuntime{
		Name: name, Version: obj.Spec.Runtime.Version, Dir: plan.Path, Bin: []string{path.Join(plan.Path, "bin"), path.Join(plan.Path, "sbin")},
		JIT: info.compiles(true), Build: plan.Hash, Recipe: plan.Recipe, Active: plan.Active,
	}
	if offers, err := builds.Offers(ctx); err == nil {
		if v, ok := offeredVersion(offers, name, req.Recipe.Version); ok {
			rt.Patch, rt.Legacy = v.Version, v.EndOfLife
		}
	}
	return rt, nil
}
