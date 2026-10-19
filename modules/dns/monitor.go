package dns

import (
	"context"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// monitor is monitoring.targets for DNS: Knot DNS and the local resolver
// while the server serves zones, and the module's own counters.
type monitor struct{ m *Module }

var _ capabilities.MonitoringTargets = (*monitor)(nil)

// Targets implements capabilities.MonitoringTargets.
func (t *monitor) Targets(ctx context.Context, rd store.Reader) ([]capabilities.MonitoringTarget, error) {
	serving, err := t.m.serving(ctx, rd, "")
	if err != nil || !serving {
		return nil, err
	}
	out := []capabilities.MonitoringTarget{{
		Name: "Knot DNS", Scope: store.ServerScope(), Units: []string{knotUnit},
		Checks: []reconcile.HealthCheck{{Name: "Knot DNS runs", Type: reconcile.CheckUnit, Target: knotUnit}},
	}}
	settings, err := settingsOf(ctx, rd)
	if err != nil {
		return nil, err
	}
	if !settings.Resolver.Disabled {
		out = append(out, capabilities.MonitoringTarget{
			Name: "Unbound", Scope: store.ServerScope(), Units: []string{unboundUnit},
			Checks: []reconcile.HealthCheck{{Name: "The local resolver runs", Type: reconcile.CheckUnit, Target: unboundUnit}},
		})
	}
	return out, nil
}

// Collect implements capabilities.MonitoringTargets: how many zones and
// records the server keeps, how many are signed or wait for a DS record,
// and the queries Knot DNS answered.
func (t *monitor) Collect(ctx context.Context) ([]capabilities.MetricSample, error) {
	svc := t.m.services()
	if svc == nil || svc.Store == nil {
		return nil, nil
	}
	zones, err := allZones(ctx, svc.Store)
	if err != nil {
		return nil, err
	}
	var signed, waiting, external float64
	for _, z := range zones {
		switch {
		case z.Spec.mode() == ModeExternal:
			external++
		case z.Status.DNSSEC != nil && z.Status.DNSSEC.Signed:
			signed++
			if z.Status.DNSSEC.Waiting {
				waiting++
			}
		}
	}
	recs, err := listAll(ctx, svc.Store, store.Query{Kind: Record.Name()})
	if err != nil {
		return nil, err
	}
	out := []capabilities.MetricSample{
		{Name: "racksail_dns_zones", Help: "Zones the server keeps", Value: float64(len(zones))},
		{Name: "racksail_dns_zones_external", Help: "Zones an outside DNS service serves", Value: external},
		{Name: "racksail_dns_zones_signed", Help: "Zones served with DNSSEC signatures", Value: signed},
		{Name: "racksail_dns_ds_waiting", Help: "Zones whose new key-signing key waits for its DS record at the parent", Value: waiting},
		{Name: "racksail_dns_records", Help: "Records in the zones, besides those Racksail keeps itself", Value: float64(len(recs))},
	}
	if svc.Agent == nil {
		return out, nil
	}
	stats, err := Stats.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil || !stats.Running {
		return out, nil
	}
	for name, v := range stats.Values {
		metric, label, ok := statsMetric(name)
		if !ok {
			continue
		}
		s := capabilities.MetricSample{Name: metric.name, Help: metric.help, Counter: metric.counter, Value: v}
		if label != "" {
			s.Labels = map[string]string{metric.label: label}
		}
		out = append(out, s)
	}
	return out, nil
}

type statsDef struct {
	name, help, label string
	counter           bool
}

// statsMetrics are the Knot DNS counters the module reports, by the name
// knotc stats gives them.
var statsMetrics = map[string]statsDef{
	"mod-stats.server-operation": {name: "racksail_dns_operations_total", help: "Requests Knot DNS answered, by operation", label: "operation", counter: true},
	"mod-stats.request-protocol": {name: "racksail_dns_requests_total", help: "Requests Knot DNS received, by protocol", label: "protocol", counter: true},
	"mod-stats.response-code":    {name: "racksail_dns_responses_total", help: "Responses Knot DNS sent, by response code", label: "code", counter: true},
	"server.zone-count":          {name: "racksail_dns_served_zones", help: "Zones Knot DNS serves"},
}

// statsMetric names a knotc stats counter, such as
// mod-stats.request-protocol[udp4].
func statsMetric(name string) (statsDef, string, bool) {
	base, label, _ := strings.Cut(name, "[")
	def, ok := statsMetrics[base]
	return def, strings.TrimSuffix(label, "]"), ok
}
