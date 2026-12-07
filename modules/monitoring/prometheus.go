package monitoring

import (
	"context"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// The Prometheus endpoint answers with the latest value of every metric,
// in the text format Prometheus scrapes: the module's own, named
// racksail_<metric>_<unit>, every module's as they report them, and how
// the module itself does.

// promFamily is one metric with its samples.
type promFamily struct {
	Name    string
	Help    string
	Type    string
	Samples []promSample
}

type promSample struct {
	Labels map[string]string
	Value  float64
}

// promName is a metric's Prometheus name: racksail_, its name, and its
// unit unless the name already ends with it, as system.memory.percent does.
func promName(info MetricInfo) string {
	name := "racksail_" + strings.ReplaceAll(info.Name, ".", "_")
	suffix := ""
	switch info.Unit {
	case UnitPercent:
		suffix = "_percent"
	case UnitBytes:
		suffix = "_bytes"
	case UnitBytesSec:
		suffix = "_bytes_per_second"
	case UnitPerSec:
		suffix = "_per_second"
	case UnitMillis:
		suffix = "_milliseconds"
	case UnitSeconds:
		suffix = "_seconds"
	}
	if strings.HasSuffix(name, suffix) {
		return name
	}
	return name + suffix
}

// targetLabel names what a metric's series are about.
func targetLabel(of string) string {
	switch of {
	case OfDisk:
		return "device"
	case OfMount:
		return "mount"
	case OfInterface:
		return "interface"
	case OfCheck:
		return "check"
	}
	return "target"
}

// families gathers every metric for the endpoint and the export.
func (m *Module) families(ctx context.Context) []promFamily {
	byName := map[string]*promFamily{}
	family := func(name, help, typ string) *promFamily {
		f, ok := byName[name]
		if !ok {
			f = &promFamily{Name: name, Help: help, Type: typ}
			byName[name] = f
		}
		return f
	}
	for key, v := range m.col.current() {
		info, ok := metricInfo(key.Name)
		if !ok || moduleMetric.MatchString(key.Name) {
			continue
		}
		labels := parseLabels(key.Labels)
		if labels == nil {
			labels = map[string]string{}
		}
		if key.Target != "" {
			labels[targetLabel(info.Of)] = key.Target
		}
		if v.Scope.Level != "" && v.Scope.Level != "server" {
			labels["owner"] = v.Scope.String()
		}
		f := family(promName(info), info.Description, "gauge")
		f.Samples = append(f.Samples, promSample{Labels: labels, Value: v.Value})
	}
	for _, s := range m.col.moduleMetrics() {
		typ := "gauge"
		if s.Counter {
			typ = "counter"
		}
		labels := maps.Clone(s.Labels)
		if labels == nil {
			labels = map[string]string{}
		}
		if s.Resource != "" {
			labels["resource"] = string(s.Resource)
		}
		f := family(s.Name, s.Help, typ)
		f.Samples = append(f.Samples, promSample{Labels: labels, Value: s.Value})
	}
	for _, f := range m.ownFamilies(ctx) {
		cur := family(f.Name, f.Help, f.Type)
		cur.Samples = append(cur.Samples, f.Samples...)
	}
	out := make([]promFamily, 0, len(byName))
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		f := byName[name]
		sort.SliceStable(f.Samples, func(i, j int) bool { return labelKey(f.Samples[i].Labels) < labelKey(f.Samples[j].Labels) })
		out = append(out, *f)
	}
	return out
}

func labelKey(labels map[string]string) string { return labelString(labels) }

// ownFamilies are how the module itself does: its rounds, what it found
// and what fires.
func (m *Module) ownFamilies(ctx context.Context) []promFamily {
	st := m.col.statistics()
	m.ingest.mu.Lock()
	ing := m.ingest.stats
	m.ingest.mu.Unlock()
	checksDown, servicesDown := m.checks.downCount()
	out := []promFamily{
		{Name: "racksail_monitoring_rounds_total", Help: "Rounds that recorded every metric", Type: "counter", Samples: []promSample{{Value: float64(st.Rounds)}}},
		{Name: "racksail_monitoring_round_failures_total", Help: "Rounds that couldn't record every metric", Type: "counter", Samples: []promSample{{Value: float64(st.Failures)}}},
		{Name: "racksail_monitoring_round_seconds", Help: "How long the last round took", Type: "gauge", Samples: []promSample{{Value: st.Duration.Seconds()}}},
		{Name: "racksail_monitoring_series", Help: "Series the last round wrote", Type: "gauge", Samples: []promSample{{Value: float64(st.Series)}}},
		{Name: "racksail_monitoring_access_entries_total", Help: "Access log entries read from the edge", Type: "counter", Samples: []promSample{{Value: float64(ing.Entries)}}},
		{Name: "racksail_monitoring_checks_down", Help: "Checks that are down", Type: "gauge", Samples: []promSample{{Value: float64(checksDown)}}},
		{Name: "racksail_monitoring_services_down", Help: "Services whose health checks fail", Type: "gauge", Samples: []promSample{{Value: float64(servicesDown)}}},
	}
	if !st.LastAt.IsZero() {
		out = append(out, promFamily{Name: "racksail_monitoring_last_round_timestamp_seconds", Help: "When the last round ran, in seconds since 1970", Type: "gauge",
			Samples: []promSample{{Value: float64(st.LastAt.Unix())}}})
	}
	ds, err := m.store(ctx)
	if err != nil {
		return out
	}
	if list, err := activeWarnings(ctx, ds.db); err == nil {
		counts := map[string]float64{}
		for _, k := range WarningKinds {
			counts[k] = 0
		}
		for _, w := range list {
			counts[w.Kind]++
		}
		f := promFamily{Name: "racksail_monitoring_warnings", Help: "Early warnings that hold, by kind", Type: "gauge"}
		for _, k := range WarningKinds {
			f.Samples = append(f.Samples, promSample{Labels: map[string]string{"kind": k}, Value: counts[k]})
		}
		out = append(out, f)
	}
	if updates, err := listUpdates(ctx, ds.db); err == nil {
		var sec, all float64
		for _, u := range updates {
			all++
			if u.Security {
				sec++
			}
		}
		out = append(out, promFamily{Name: "racksail_monitoring_updates_pending", Help: "Package updates waiting, by whether they are security updates", Type: "gauge",
			Samples: []promSample{{Labels: map[string]string{"security": "true"}, Value: sec}, {Labels: map[string]string{"security": "false"}, Value: all - sec}}})
	}
	if vulns, err := listVulnerabilities(ctx, ds.db); err == nil {
		out = append(out, promFamily{Name: "racksail_monitoring_vulnerabilities", Help: "Known vulnerabilities in the runtimes sites use", Type: "gauge",
			Samples: []promSample{{Value: float64(len(vulns))}}})
	}
	return out
}

// writePrometheus writes families in the Prometheus text format.
func writePrometheus(w io.Writer, families []promFamily) error {
	for _, f := range families {
		if _, err := fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", f.Name, escapeHelp(f.Help), f.Name, f.Type); err != nil {
			return err
		}
		for _, s := range f.Samples {
			if _, err := fmt.Fprintf(w, "%s%s %s\n", f.Name, promLabels(s.Labels), promValue(s.Value)); err != nil {
				return err
			}
		}
	}
	return nil
}

func promLabels(labels map[string]string) string {
	if len(labels) == 0 {
		return ""
	}
	parts := make([]string, 0, len(labels))
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		parts = append(parts, k+`="`+escapeLabel(labels[k])+`"`)
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func escapeLabel(v string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(v)
}

func escapeHelp(v string) string {
	return strings.NewReplacer(`\`, `\\`, "\n", `\n`).Replace(v)
}

func promValue(v float64) string {
	switch {
	case math.IsNaN(v):
		return "NaN"
	case math.IsInf(v, 1):
		return "+Inf"
	case math.IsInf(v, -1):
		return "-Inf"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}
