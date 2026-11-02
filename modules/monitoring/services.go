package monitoring

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The services view lists what runs: Racksail's own services and every
// module's, each with the state of its units, how its health checks go,
// what it uses now and what it depends on.

// Service states.
const (
	ServiceOK       = "ok"
	ServiceDegraded = "degraded"
	ServiceDown     = "down"
	ServiceStopped  = "stopped"
	ServiceSleeping = "sleeping"
	ServiceUnknown  = "unknown"
)

// ServiceUnit is a unit of a service as systemd reports it.
type ServiceUnit struct {
	Name        string     `json:"name" doc:"The unit" example:"racksail-site-shop.service"`
	ActiveState string     `json:"activeState" doc:"active, inactive, failed, activating, deactivating or reloading"`
	SubState    string     `json:"subState,omitempty" doc:"What systemd says it is doing, such as running or listening"`
	Restarts    int        `json:"restarts,omitempty" doc:"How many times systemd restarted it"`
	Since       *time.Time `json:"since,omitempty" doc:"When it last became active"`
}

// ServiceCheck is how one of a service's health checks goes.
type ServiceCheck struct {
	Name      string     `json:"name" doc:"What the check confirms"`
	Type      string     `json:"type" doc:"How it checks: http, tcp, tls, dns or unit"`
	Target    string     `json:"target" doc:"What it checks"`
	State     string     `json:"state" enum:"up,down,unknown" doc:"up, down, or unknown until it first runs"`
	LatencyMS float64    `json:"latencyMs,omitempty" doc:"How long the last answer took, in milliseconds"`
	LastRun   *time.Time `json:"lastRun,omitempty" doc:"When it last ran"`
	Error     string     `json:"error,omitempty" doc:"Why the last run failed, in English"`
	// Problem, Expect and Detail say why for screens.
	Problem string `json:"problem,omitempty" enum:",timeout,unresolved,not_public,no_public_address,refused,status,text,certificate_expiring,certificate_untrusted,tls,address,unit_state,redirects,other" doc:"Why the last run failed, for screens to put in their own words"`
	Expect  string `json:"expect,omitempty" doc:"What passes, such as a status code or a unit's state"`
	Detail  string `json:"detail,omitempty" doc:"What the last run found, such as the status code or the unit's state"`
}

// Service is something that runs.
type Service struct {
	Key       string         `json:"key" doc:"What the service's metrics are about: its resource's ID, or its unit or slice"`
	Name      string         `json:"name" doc:"What it is"`
	Module    string         `json:"module" doc:"The module that runs it; core for Racksail's own"`
	Resource  store.ID       `json:"resource,omitempty" doc:"The resource it runs for"`
	Kind      string         `json:"kind,omitempty" doc:"The resource's kind"`
	Scope     store.Scope    `json:"scope" doc:"Who it belongs to"`
	State     string         `json:"state" enum:"ok,degraded,down,stopped,sleeping,unknown" doc:"ok, degraded when part of it fails, down, stopped, sleeping until a request wakes it, or unknown"`
	Units     []ServiceUnit  `json:"units" doc:"Its systemd units"`
	Checks    []ServiceCheck `json:"checks" doc:"Its health checks"`
	DependsOn []store.ID     `json:"dependsOn,omitempty" doc:"The resources it needs working"`
	CPU       *float64       `json:"cpu,omitempty" doc:"The CPU it took over the last minute, in percent of one CPU"`
	Memory    *float64       `json:"memory,omitempty" doc:"The memory it uses, in bytes"`
}

// servicesOf lists the services the actor may see.
func (m *Module) servicesOf(ctx context.Context) ([]Service, error) {
	svc := m.services()
	if svc == nil {
		return nil, errNoServices
	}
	targets := m.col.lastTargets()
	if len(targets) == 0 {
		targets = m.watchedTargets(ctx)
	}
	var visible []watched
	for _, t := range targets {
		// Accounts' slices are measured, not run: they show with their
		// accounts rather than as services.
		if len(t.Units) == 0 && len(t.Checks) == 0 {
			continue
		}
		if m.mayRead(ctx, t.Scope, t.Resource, t.Kind) {
			visible = append(visible, t)
		}
	}
	states := map[string]ServiceUnit{}
	var names []string
	for _, t := range visible {
		names = append(names, t.Units...)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	for i := 0; i < len(names) && svc.Agent != nil; i += 500 {
		list, err := agent.ListUnits.Call(ctx, svc.Agent, agent.ListUnitsInput{Patterns: names[i:min(i+500, len(names))]}, agent.CallOptions{})
		if err != nil {
			return nil, err
		}
		for _, u := range list.Units {
			su := ServiceUnit{Name: u.Name, ActiveState: u.ActiveState, SubState: u.SubState, Restarts: u.Restarts}
			if !u.ActiveSince.IsZero() {
				since := u.ActiveSince
				su.Since = &since
			}
			states[u.Name] = su
		}
	}
	latest := m.col.current()
	out := make([]Service, 0, len(visible))
	for _, t := range visible {
		s := Service{
			Key: t.Key, Name: t.Name, Module: t.Module, Resource: t.Resource, Kind: t.Kind, Scope: t.Scope,
			Units: []ServiceUnit{}, Checks: []ServiceCheck{}, DependsOn: t.DependsOn,
		}
		for _, u := range t.Units {
			st, ok := states[u]
			if !ok {
				st = ServiceUnit{Name: u, ActiveState: "inactive", SubState: "dead"}
			}
			s.Units = append(s.Units, st)
		}
		for _, hc := range t.Checks {
			c := ServiceCheck{Name: hc.Name, Type: hc.Type, Target: hc.Target, Expect: hc.Expect, State: StateUnknown}
			if st, ok := m.checks.stateOf(serviceCheckID(t.Key, hc.Name)); ok {
				c.State, c.LatencyMS, c.Error = st.State, st.Last.LatencyMS, st.Last.Error
				c.Problem, c.Detail = st.Last.Problem, st.Last.Detail
				last := st.Last.At
				c.LastRun = &last
			}
			s.Checks = append(s.Checks, c)
		}
		if v, ok := latest[seriesKey{Name: MetricResCPU, Target: t.Key}]; ok {
			cpu := v.Value
			s.CPU = &cpu
		}
		if v, ok := latest[seriesKey{Name: MetricResMemory, Target: t.Key}]; ok {
			mem := v.Value
			s.Memory = &mem
		}
		s.State = serviceState(s)
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b Service) int {
		if c := strings.Compare(a.Module, b.Module); c != 0 {
			if a.Module == "core" {
				return -1
			}
			if b.Module == "core" {
				return 1
			}
			return c
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return out, nil
}

// serviceState sums up a service from its units and checks.
func serviceState(s Service) string {
	down, up := 0, 0
	for _, c := range s.Checks {
		switch c.State {
		case StateDown:
			down++
		case StateUp:
			up++
		}
	}
	active, failed, listening, services := 0, 0, 0, 0
	for _, u := range s.Units {
		isService := strings.HasSuffix(u.Name, ".service")
		if isService {
			services++
		}
		switch u.ActiveState {
		case "active", "reloading", "activating":
			if isService {
				active++
			} else {
				listening++
			}
		case "failed":
			failed++
		}
	}
	switch {
	case down > 0 && up == 0:
		return ServiceDown
	case down > 0 || (failed > 0 && active > 0):
		return ServiceDegraded
	case failed > 0:
		return ServiceDown
	case services > 0 && active == 0 && listening > 0:
		return ServiceSleeping
	case len(s.Units) > 0 && active == 0 && listening == 0:
		return ServiceStopped
	case len(s.Units) == 0 && up == 0:
		return ServiceUnknown
	}
	return ServiceOK
}

// mayRead reports whether the signed-in actor may see what a target,
// series or warning is about: a resource by its read permission, an
// account's own things by the account's, and the server's own by
// monitoring.server.read. It records nothing; operations refuse with
// their own checks.
func (m *Module) mayRead(ctx context.Context, scope store.Scope, resource store.ID, kind string) bool {
	svc := m.services()
	actor, err := api.Actor(ctx)
	if err != nil || svc == nil || svc.Authorizer == nil {
		return false
	}
	if resource != "" && kind != "" {
		return svc.Authorizer.Authorize(ctx, actor, api.ReadPermission(kind), auth.Target{Scope: scope, Object: resource}) == nil
	}
	if scope.Level == store.ScopeServer || scope.Level == "" {
		return svc.Authorizer.Authorize(ctx, actor, PermServerRead, auth.Target{Scope: store.ServerScope()}) == nil
	}
	return svc.Authorizer.Authorize(ctx, actor, api.ReadPermission("core.account"), auth.Target{Scope: scope, Object: scope.ID}) == nil
}

// mayReadResource reports whether the actor may see what is about a
// resource, looking up its kind.
func (m *Module) mayReadResource(ctx context.Context, scope store.Scope, resource store.ID) bool {
	if resource == "" {
		return m.mayRead(ctx, scope, "", "")
	}
	svc := m.services()
	r, err := svc.Store.Get(ctx, resource)
	if err != nil {
		return false
	}
	return m.mayRead(ctx, r.Scope, r.ID, r.Kind)
}
