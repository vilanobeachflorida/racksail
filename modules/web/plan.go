package web

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A site's account's hosting plan, which the hosting module says through
// hosting.plans, decides which features its sites may turn on and how far
// apart what they run is kept. A change is held only to what it turns on:
// what a site had before its account moved to a smaller plan keeps
// working until someone turns it off. Without the hosting module, or for
// an account without hosting, no plan holds a site back.

// ErrPlanIsolation is what a site hears when it would run something on
// the server itself while its account's plan keeps what it runs in
// containers or in a system container or VM.
var ErrPlanIsolation = i18n.Define("web.plan_isolation", http.StatusUnprocessableEntity,
	"The account's plan, {plan}, keeps what its sites run {isolation, select, container {in containers} other {in a system container or VM}}, "+
		"so {what, select, stack {a site of this stack} build {building on the server} hooks {deploy hooks} schedules {scheduled jobs} other {{what}}} can't run on the server itself. "+
		"Serve static files, or {isolation, select, container {run a container image or send requests to an Incus instance} other {send requests to an Incus instance}}.")

// planUse is something a site's spec uses that a plan decides on, and the
// field that asks for it.
type planUse struct {
	name, path string
}

// siteFeatures lists the plan features a site's spec uses.
func siteFeatures(s SiteSpec) []planUse {
	var out []planUse
	add := func(feature, path string) { out = append(out, planUse{feature, path}) }
	if s.AlwaysOn {
		add(capabilities.FeatureAlwaysOn, "spec.alwaysOn")
	}
	if s.Source.Type == SourceGit {
		add(capabilities.FeatureGitDeploy, "spec.source.type")
	}
	if s.Staging != nil {
		add(capabilities.FeatureStaging, "spec.staging")
	}
	if slices.ContainsFunc(s.Schedules, func(j Schedule) bool { return !j.Disabled }) {
		add(capabilities.FeatureCron, "spec.schedules")
	}
	if s.Runtime.Build != "" {
		add(capabilities.FeatureCustomRuntimes, "spec.runtime.build")
	}
	if s.Runtime.Builder {
		add(capabilities.FeatureCustomRuntimes, "spec.runtime.builder")
	}
	if stackOf(s) == StackContainer {
		add(capabilities.FeatureContainers, "spec.stack")
	}
	if s.Rules.WAF == "detect" || s.Rules.WAF == "block" {
		add(capabilities.FeatureWAF, "spec.rules.waf")
	}
	if s.Rules.Cache != nil && s.Rules.Cache.Enabled {
		add(capabilities.FeaturePageCache, "spec.rules.cache.enabled")
	}
	return out
}

// outsideIsolation lists what of a site's spec runs on the server itself,
// in the account's sandbox, which a plan that keeps the account in
// containers, or in a system container or VM, doesn't allow: a stack of
// sandboxed services, building on the server, deploy hooks and scheduled
// jobs. Static files, which the edge serves without running anything of
// the account's, a container image under container isolation, and an
// Incus instance under either stay within it.
func outsideIsolation(s SiteSpec, level capabilities.PlanIsolation) []planUse {
	if !level.AtLeast(capabilities.IsolationContainer) {
		return nil
	}
	var out []planUse
	switch stack := stackOf(s); {
	case stack == StackIncus, stack == StackContainer && !level.AtLeast(capabilities.IsolationVM):
	case stack == StackStatic:
		if buildsOnServer(s.Framework) {
			out = append(out, planUse{"build", "spec.framework"})
		}
	default:
		out = append(out, planUse{"stack", "spec.stack"})
	}
	if len(s.Build.Commands) > 0 {
		out = append(out, planUse{"build", "spec.build.commands"})
	}
	if len(s.Hooks.Before) > 0 || len(s.Hooks.After) > 0 {
		out = append(out, planUse{"hooks", "spec.hooks"})
	}
	if len(s.Schedules) > 0 {
		out = append(out, planUse{"schedules", "spec.schedules"})
	}
	return out
}

// buildsOnServer reports whether a static site's framework builds it on
// the server, as one detected from the site's files may.
func buildsOnServer(framework string) bool {
	if framework == "auto" {
		return true
	}
	p, ok := presetByID(framework)
	return ok && (p.Runtime != "" || len(p.Tools) > 0 || p.build != nil || len(p.Build) > 0 || len(p.Before) > 0 || len(p.After) > 0)
}

// added lists what now uses that before didn't.
func added(now, before []planUse) []planUse {
	var out []planUse
	for _, u := range now {
		if !slices.ContainsFunc(before, func(b planUse) bool { return b.name == u.name }) {
			out = append(out, u)
		}
	}
	return out
}

// checkPlan refuses a site change that turns on what the site's account's
// plan doesn't include, or runs something outside the isolation the plan
// keeps the account in.
func (m *Module) checkPlan(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Kind != Site.Name() || ch.Op == changeset.OpDelete || ch.Scope.Level != store.ScopeAccount || len(ch.After) == 0 {
		return nil
	}
	plans, err := capabilities.Plans.Get(m.caps())
	if err != nil {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	var after, before SiteSpec
	if err := json.Unmarshal(ch.After, &after); err != nil {
		return err
	}
	if len(ch.Before) > 0 {
		if err := json.Unmarshal(ch.Before, &before); err != nil {
			return err
		}
	}
	plan, has, err := plans.Plan(ctx, rd, ch.Scope.ID)
	if err != nil || !has {
		return err
	}
	var refusals []*i18n.Error
	var fields []i18n.FieldError
	refuse := func(err *i18n.Error, path string) {
		refusals = append(refusals, err)
		fields = append(fields, err.At(path))
	}
	for _, u := range added(siteFeatures(after), siteFeatures(before)) {
		if !plan.Has(u.name) {
			refuse(plan.NotInPlan(u.name), u.path)
		}
	}
	for _, u := range added(outsideIsolation(after, plan.Isolation), outsideIsolation(before, plan.Isolation)) {
		refuse(ErrPlanIsolation.New("plan", plan.Name, "isolation", string(plan.Isolation), "what", u.name), u.path)
	}
	if len(refusals) == 0 {
		return nil
	}
	// The first refusal says what is wrong where no form marks fields, as
	// for a staging copy made with a button, and forms mark every field.
	first := refusals[0]
	first.Fields = fields
	return first
}
