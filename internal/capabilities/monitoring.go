package capabilities

import (
	"context"
	"fmt"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Monitoring is monitoring.targets: what a module gives monitoring to
// watch, for the resources it runs and its own services. Every module with
// something that runs provides it; the monitoring module records their
// CPU, memory, I/O and pressure, runs their health checks, keeps their own
// metrics and lists them as services with what they depend on. The
// module-wide checks of the panel's health report stay with
// modules.HealthProvider.
var Monitoring = Define[MonitoringTargets](Info{
	Name: "monitoring.targets", Title: "Monitoring targets", Many: true,
	Description: "Lists what a module runs, with its units, slices, health checks and metrics, for monitoring to record and watch.",
})

// MonitoringTargets is what one module gives monitoring.
type MonitoringTargets interface {
	// Targets lists what runs for the module now.
	Targets(ctx context.Context, rd store.Reader) ([]MonitoringTarget, error)
	// Collect returns the current values of the module's own metrics, such
	// as a mail queue's length or a database server's connections.
	Collect(ctx context.Context) ([]MetricSample, error)
}

// MonitoringTarget is something that runs: a site, an app, a VM, or one of
// the module's own services.
type MonitoringTarget struct {
	// Name says what it is, such as "example.com" or "MariaDB 11.4".
	Name string `json:"name" doc:"What the target is" example:"example.com"`
	// Resource is what the target runs for; empty for a module's own
	// services.
	Resource store.ID    `json:"resource,omitempty" doc:"The resource the target runs for; left out for a module's own services"`
	Kind     string      `json:"kind,omitempty" doc:"The resource's kind"`
	Scope    store.Scope `json:"scope" doc:"Who may see the target: who the resource belongs to, or the server for a module's own services"`
	// Units are the systemd units that run it, and Slice a slice whose
	// usage is all its own, such as an app's.
	Units []string `json:"units,omitempty" doc:"The systemd units that run it"`
	Slice string   `json:"slice,omitempty" doc:"A systemd slice whose usage is all its own"`
	// Checks say whether it works, as visitors or clients would see it.
	Checks []reconcile.HealthCheck `json:"checks,omitempty" doc:"The checks that say whether it works"`
	// DependsOn are the resources it needs working, such as a site's
	// database, for the services view.
	DependsOn []store.ID `json:"dependsOn,omitempty" doc:"The resources it needs working"`
}

// MetricSample is one value of a module's own metric.
type MetricSample struct {
	// Name is the metric's name in the Prometheus format, starting with
	// racksail_ and the module's id, such as racksail_mail_queue_messages.
	Name string `json:"name" doc:"The metric's name, as Prometheus writes it" example:"racksail_mail_queue_messages"`
	Help string `json:"help" doc:"What the metric measures"`
	// Counter says the value only grows; otherwise it goes up and down.
	Counter bool `json:"counter,omitempty" doc:"Whether the value only grows"`
	// Labels tell apart the samples of one metric, such as a queue's name.
	Labels map[string]string `json:"labels,omitempty" doc:"What tells the metric's samples apart"`
	Value  float64           `json:"value" doc:"The value now"`
	// Resource is what the sample is about, for whom may see it.
	Resource store.ID `json:"resource,omitempty" doc:"The resource the sample is about"`
}

var (
	metricNamePattern  = lazyregexp.New(`^racksail_[a-z][a-z0-9_]*$`)
	metricLabelPattern = lazyregexp.New(`^[a-z_][a-z0-9_]*$`)
)

// Validate checks a sample's name and labels.
func (s MetricSample) Validate() error {
	if !metricNamePattern.MatchString(s.Name) {
		return fmt.Errorf("metric name %q must start with racksail_ and use lowercase letters, digits and underscores", s.Name)
	}
	for k := range s.Labels {
		if !metricLabelPattern.MatchString(k) {
			return fmt.Errorf("metric %s: label name %q", s.Name, k)
		}
	}
	return nil
}
