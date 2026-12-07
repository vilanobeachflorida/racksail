package security

import (
	"context"
	"encoding/json"
	"sort"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The module's events beyond those of its kinds, and its hook point.
const (
	EventFindingCreated   = "security.finding.created"
	EventQuarantined      = "security.file.quarantined"
	EventReleased         = "security.file.released"
	EventPurged           = "security.file.purged"
	EventIntegrityChanged = "security.integrity.changed"
	EventDeployRefused    = "security.deploy.refused"
	EventRunFinished      = "security.run.finished"
	PointRunAfter         = "security.run.after"
)

// each calls fn with every resource of a kind the query lists, a page at a
// time, until fn returns false.
func each[S, T any](ctx context.Context, rd store.Reader, kind *store.KindOf[S, T], q store.Query, fn func(*store.Object[S, T]) bool) error {
	q.Limit = store.MaxLimit
	for {
		objs, next, err := kind.List(ctx, rd, q)
		if err != nil {
			return err
		}
		for _, o := range objs {
			if !fn(o) {
				return nil
			}
		}
		if next == "" {
			return nil
		}
		q.Cursor = next
	}
}

// eachScan calls fn with every scan that isn't being deleted, until fn
// returns false.
func eachScan(ctx context.Context, rd store.Reader, fn func(*store.Object[ScanSpec, ScanStatus]) bool) error {
	return each(ctx, rd, Scan, store.Query{}, func(s *store.Object[ScanSpec, ScanStatus]) bool {
		return s.Deleted() || fn(s)
	})
}

// RunAfter is what security.run.after's observe hooks are given.
type RunAfter struct {
	Run      Run       `json:"run" doc:"The run that ended"`
	Findings []Finding `json:"findings" doc:"What it found, each file once"`
}

// DeployRefusal is what security.deploy.refused says.
type DeployRefusal struct {
	Site store.ID `json:"site" doc:"The site, or the preview of one, whose new files were refused"`
	// Release is the release a plan built that was kept from going live.
	Release string `json:"release,omitempty" doc:"The release a deploy, push, refresh or an app's install or upgrade built and kept from going live, when it was one"`
	File    string `json:"file" doc:"The file that holds a web shell"`
	Rule    string `json:"rule" doc:"The rule that matched"`
	Title   string `json:"title" doc:"What the rule finds"`
	// Finding can be marked as safe when the rule is wrong about the file.
	Finding string `json:"finding,omitempty" doc:"The finding of the file, which can be marked as safe when the rule is wrong about it"`
	// RolledBack says the files went live and the release was rolled back,
	// as one no check read before it went live is once it is checked.
	RolledBack bool `json:"rolledBack,omitempty" doc:"Whether the files went live first and the site was rolled back to its previous release"`
	// Live says the files went live and stay, on a site edited in place or
	// one with no release to go back to.
	Live bool `json:"live,omitempty" doc:"Whether the files went live and stay, since the site has no release to go back to"`
}

// Events implements modules.EventProvider.
func (m *Module) Events() []events.Type {
	return []events.Type{
		{Name: EventFindingCreated, Description: "A scan found a web shell or malware in an account's files.", Severity: events.SeverityWarning, Data: Finding{}},
		{Name: EventQuarantined, Description: "A file was moved out of an account's files into quarantine.", Severity: events.SeverityNotice, Data: QuarantinedFile{}},
		{Name: EventReleased, Description: "A quarantined file was put back into an account's files.", Severity: events.SeverityNotice, Data: QuarantinedFile{}},
		{Name: EventPurged, Description: "A quarantined file was deleted for good.", Severity: events.SeverityNotice, Data: QuarantinedFile{}},
		{Name: EventIntegrityChanged, Description: "System files changed, appeared or went since integrity monitoring's baseline.", Severity: events.SeverityWarning, Data: CheckSummary{}},
		{Name: EventRunFinished, Description: "A run of a scan finished, whatever it found, so what it found and resolved can be shown.", Severity: events.SeverityInfo, Data: Run{}},
		{Name: EventDeployRefused, Description: "A site's new files were refused, or rolled back once live, because they hold a known web shell; or were found live with nothing to go back to.", Severity: events.SeverityWarning, Data: DeployRefusal{}},
	}
}

// publish publishes one of the module's events, logging what it couldn't.
func (m *Module) publish(ctx context.Context, e events.Event, data any) {
	svc := m.services()
	if svc == nil || svc.Events == nil {
		return
	}
	if data != nil {
		if raw, err := json.Marshal(data); err == nil {
			e.Data = raw
		}
	}
	if err := svc.Events.Publish(ctx, e); err != nil {
		m.log().Warn("publishing an event", "type", e.Type, "error", err)
	}
}

// counters are the module's own metrics since the panel started.
type counters struct {
	mu     sync.Mutex
	values map[string]float64
}

func (c *counters) add(name string, v float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.values == nil {
		c.values = map[string]float64{}
	}
	c.values[name] += v
}

func (c *counters) set(name string, v float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.values == nil {
		c.values = map[string]float64{}
	}
	c.values[name] = v
}

func (c *counters) get(name string) float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.values[name]
}

// monitor tells monitoring what the module runs and counts.
type monitor struct{ m *Module }

// Targets implements capabilities.MonitoringTargets: ClamAV's signature
// updater while a scan looks for malware.
func (t *monitor) Targets(ctx context.Context, rd store.Reader) ([]capabilities.MonitoringTarget, error) {
	if rd == nil {
		return nil, nil
	}
	malware, err := malwareElsewhere(ctx, rd, "")
	if err != nil || !malware {
		return nil, err
	}
	return []capabilities.MonitoringTarget{{
		Name: "ClamAV signature updates", Scope: store.ServerScope(), Units: []string{freshclamUnit},
		Checks: []reconcile.HealthCheck{{Name: "freshclam", Type: reconcile.CheckUnit, Target: freshclamUnit}},
	}}, nil
}

// Collect implements capabilities.MonitoringTargets.
func (t *monitor) Collect(ctx context.Context) ([]capabilities.MetricSample, error) {
	m := t.m
	var out []capabilities.MetricSample
	rec := m.records()
	if counts, err := rec.countBy(ctx, recordQuery{Kind: recFinding, All: true, States: []string{StateOpen}}, "severity"); err == nil {
		bySeverity := map[string]float64{string(SeverityCritical): 0, string(SeverityHigh): 0, string(SeverityMedium): 0}
		for sev, n := range counts {
			bySeverity[sev] += float64(n)
		}
		keys := make([]string, 0, len(bySeverity))
		for k := range bySeverity {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			out = append(out, capabilities.MetricSample{Name: "racksail_security_findings_open", Help: "Findings nobody has dealt with yet, by severity.", Labels: map[string]string{"severity": k}, Value: bySeverity[k]})
		}
	}
	if n, err := rec.count(ctx, recordQuery{Kind: recQuarantine, All: true}); err == nil {
		out = append(out, capabilities.MetricSample{Name: "racksail_security_quarantined_files", Help: "Files the quarantine holds.", Value: float64(n)})
	}
	for _, outcome := range []string{"ok", "found", "failed"} {
		out = append(out, capabilities.MetricSample{Name: "racksail_security_runs_total", Help: "Runs of scans since the panel started, by how they ended.", Counter: true, Labels: map[string]string{"outcome": outcome}, Value: m.counts.get("runs_" + outcome)})
	}
	out = append(out,
		capabilities.MetricSample{Name: "racksail_security_found_total", Help: "Files scans found something in since the panel started.", Counter: true, Value: m.counts.get("found")},
		capabilities.MetricSample{Name: "racksail_security_deploys_refused_total", Help: "Deploys refused for holding a known web shell since the panel started.", Counter: true, Value: m.counts.get("deploys_refused")},
		capabilities.MetricSample{Name: "racksail_security_integrity_changes", Help: "System files that differed from the baseline at the last check.", Value: m.counts.get("integrity_changes")},
	)
	return out, nil
}

// HealthChecks implements modules.HealthProvider: ClamAV's signature
// updater runs while a scan looks for malware, and integrity monitoring's
// last check finished.
func (m *Module) HealthChecks() []modules.HealthCheck {
	return []modules.HealthCheck{
		{Name: "clamav", Check: func(ctx context.Context, svc *modules.Services) error {
			if svc == nil || svc.Store == nil || svc.Agent == nil {
				return nil
			}
			if malware, err := malwareElsewhere(ctx, svc.Store, ""); err != nil || !malware {
				return err
			}
			info, err := ClamAVInfo.Call(ctx, svc.Agent, ClamInfoInput{}, agent.CallOptions{})
			if err != nil {
				return err
			}
			if !info.Installed {
				return ErrClamAVMissing.New()
			}
			if info.Updater != "active" {
				return ErrClamAVUpdater.New("state", info.Updater)
			}
			return nil
		}},
		{Name: "integrity", Check: func(ctx context.Context, svc *modules.Services) error {
			if svc == nil || svc.Store == nil {
				return nil
			}
			objs, _, err := Integrity.List(ctx, svc.Store, store.Query{Limit: 1})
			if err != nil || len(objs) == 0 || objs[0].Status.Last == nil || !objs[0].Status.Last.Failed {
				return err
			}
			return ErrCheckFailed.New("reason", objs[0].Status.Last.Message)
		}},
	}
}

// Hints implements modules.HintProvider.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{Kind: Scan.Name(), Description: "Scans read accounts' files for PHP web shells and, with ClamAV once an admin allows it, malware. They run on a schedule and on uploads, and report findings in the attention inbox.",
			Examples: []string{"Scan every account for web shells each night", "Scan acme's sites for malware and quarantine what you find", "Is anything wrong in the files of example.com?"}},
		{Kind: Scan.Name(), Action: "run", Description: "Starts a scan now as a job.", Examples: []string{"Scan nightly now", "Run the security scan of acme"}},
		{Kind: Integrity.Name(), Description: "File integrity monitoring watches system folders such as /etc and /usr/bin against a baseline of hashes, permissions and owners.",
			Examples: []string{"Watch the system files for changes", "Which system files changed since the baseline?"}},
		{Kind: Integrity.Name(), Action: "accept", Description: "Records the files as they are now as the new baseline, after an expected change such as a package upgrade.",
			Examples: []string{"Accept the changes from today's upgrade"}},
	}
}
