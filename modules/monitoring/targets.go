package monitoring

import (
	"context"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// What the module watches: Racksail's own services, every account's slice,
// and what every module that is on says it runs, through
// monitoring.targets.

// watched is something the module watches.
type watched struct {
	capabilities.MonitoringTarget
	// Key is what its series are about: the resource's ID, or the unit or
	// slice of a module's own service.
	Key string
	// Module is the module that runs it; core for Racksail's own.
	Module string
}

// platformUnits are Racksail's own services.
var platformUnits = []struct{ unit, name string }{
	{"racksail-panel.service", "Racksail panel"},
	{"racksail-agent.service", "Racksail agent"},
	{"racksail-edge.service", "Racksail edge"},
}

// targetKey is what a target's series are about.
func targetKey(t capabilities.MonitoringTarget) string {
	switch {
	case t.Resource != "":
		return string(t.Resource)
	case t.Slice != "":
		return "slice:" + t.Slice
	case len(t.Units) > 0:
		return "unit:" + t.Units[0]
	}
	return "name:" + t.Name
}

// watchedTargets lists what the module watches now. A module whose
// targets can't be read is left out this time.
func (m *Module) watchedTargets(ctx context.Context) []watched {
	svc := m.services()
	if svc == nil {
		return nil
	}
	var out []watched
	for _, p := range platformUnits {
		t := capabilities.MonitoringTarget{Name: p.name, Scope: store.ServerScope(), Units: []string{p.unit}}
		out = append(out, watched{MonitoringTarget: t, Key: targetKey(t), Module: "core"})
	}
	if slugs, err := m.accounts(ctx); err == nil {
		for _, a := range slugs {
			t := capabilities.MonitoringTarget{
				Name: a.Spec.Name, Resource: a.ID, Kind: account.Kind.Name(), Scope: store.AccountScope(a.ID),
				Slice: system.AccountSlice(a.Spec.Slug),
			}
			out = append(out, watched{MonitoringTarget: t, Key: targetKey(t), Module: "core"})
		}
	}
	if svc.Capabilities != nil {
		for _, p := range capabilities.Monitoring.All(svc.Capabilities) {
			targets, err := p.Impl.Targets(ctx, svc.Store)
			if err != nil {
				if svc.Log != nil {
					svc.Log.Warn("reading what a module runs", "module", p.Module, "error", err)
				}
				continue
			}
			for _, t := range targets {
				if t.Scope.Level == "" {
					t.Scope = store.ServerScope()
				}
				out = append(out, watched{MonitoringTarget: t, Key: targetKey(t), Module: p.Module})
			}
		}
	}
	// One entry per key: a later module's description of the same thing
	// adds its units and checks.
	byKey := map[string]int{}
	var merged []watched
	for _, w := range out {
		if i, ok := byKey[w.Key]; ok {
			cur := &merged[i]
			for _, u := range w.Units {
				if !slices.Contains(cur.Units, u) {
					cur.Units = append(cur.Units, u)
				}
			}
			cur.Checks = append(cur.Checks, w.Checks...)
			cur.DependsOn = append(cur.DependsOn, w.DependsOn...)
			continue
		}
		byKey[w.Key] = len(merged)
		merged = append(merged, w)
	}
	return merged
}

// accounts lists the accounts, which have slices of their own.
func (m *Module) accounts(ctx context.Context) ([]*store.Object[account.AccountSpec, account.AccountStatus], error) {
	svc := m.services()
	if svc == nil {
		return nil, errNoServices
	}
	var out []*store.Object[account.AccountSpec, account.AccountStatus]
	q := store.Query{Limit: store.MaxLimit}
	for {
		page, next, err := account.Kind.List(ctx, svc.Store, q)
		if err != nil {
			return nil, err
		}
		for _, a := range page {
			if !a.Deleted() {
				out = append(out, a)
			}
		}
		if next == "" {
			return out, nil
		}
		q.Cursor = next
	}
}

// measuredUnits are the units and slices whose control groups are read for
// a target: its slice, which holds everything of it, or else its services.
func measuredUnits(t capabilities.MonitoringTarget) []string {
	if t.Slice != "" {
		return []string{t.Slice}
	}
	var out []string
	for _, u := range t.Units {
		if strings.HasSuffix(u, ".service") || strings.HasSuffix(u, ".scope") || strings.HasSuffix(u, ".slice") {
			out = append(out, u)
		}
	}
	return out
}
