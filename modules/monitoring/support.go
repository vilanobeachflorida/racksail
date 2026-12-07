package monitoring

import (
	"context"
	"fmt"
	"path"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Backups implements modules.BackupProvider. The checks and alert rules
// are settings the store keeps, and the metrics and figures the module
// counts live in the panel's database, which is backed up with the panel's
// state, all but the salts of the visitor hashes. Its files are the sites'
// access log archive: the settings resource, which the module makes the
// first time it runs, holds all of it, and a site's analytics the site's
// own days, with a dump of the site's figures that a restore loads back.
// The agent backs them up from where a server keeps them (machineState).
// racksail dev's panel keeps its archive under its data directory instead,
// off the simulated server, so a backup there holds none of it.
func (m *Module) Backups() []modules.Backup {
	archive := func() string {
		svc := m.services()
		if svc == nil || svc.Config.Paths.State == "" {
			return ""
		}
		return path.Join(machineState, "access")
	}
	return []modules.Backup{
		{
			Kind: Settings.Name(),
			Paths: func(ctx context.Context, r *store.Resource) ([]string, error) {
				if dir := archive(); dir != "" {
					return []string{dir}, nil
				}
				return nil, nil
			},
		},
		{
			Kind: SiteAnalytics.Name(),
			Paths: func(ctx context.Context, r *store.Resource) ([]string, error) {
				obj, err := SiteAnalytics.Decode(r)
				if err != nil {
					return nil, err
				}
				dir := archive()
				if dir == "" || !obj.Spec.Site.Valid() {
					return nil, nil
				}
				return []string{path.Join(dir, string(obj.Spec.Site))}, nil
			},
			Dump: func(ctx context.Context, r *store.Resource, dir string) ([]agent.Step, error) {
				obj, err := SiteAnalytics.Decode(r)
				if err != nil {
					return nil, err
				}
				return m.dumpSteps(ctx, obj.Spec.Site, dir)
			},
			Restore: func(ctx context.Context, r *store.Resource, dir string) ([]agent.Step, error) {
				obj, err := SiteAnalytics.Decode(r)
				if err != nil {
					return nil, err
				}
				return nil, m.restoreFigures(ctx, obj.Spec.Site, dir)
			},
		},
	}
}

// HealthChecks implements modules.HealthProvider: metrics are being
// recorded, and the module's tables answer.
func (m *Module) HealthChecks() []modules.HealthCheck {
	return []modules.HealthCheck{
		{Name: "metrics", Check: func(ctx context.Context, svc *modules.Services) error {
			if !m.running() {
				return nil
			}
			st := m.col.statistics()
			if st.LastAt.IsZero() {
				return nil
			}
			if age := m.now().Sub(st.LastAt); age > 5*time.Minute {
				return fmt.Errorf("no metrics were recorded for %s: %s", roughDuration(age), st.LastErr)
			}
			if st.LastErr != "" {
				return fmt.Errorf("the last round of metrics failed: %s", st.LastErr)
			}
			return nil
		}},
		{Name: "storage", Check: func(ctx context.Context, svc *modules.Services) error {
			ds, err := m.store(ctx)
			if err != nil {
				return err
			}
			var n int
			return ds.db.Reader().QueryRowContext(ctx, `SELECT count(*) FROM monitoring_cursors`).Scan(&n)
		}},
	}
}

// Hints implements modules.HintProvider.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{Kind: Check.Name(), Description: "Health checks the panel runs on a schedule: a page with the status and text it should have, a port, a TLS certificate and its expiry, a DNS name or a systemd unit.",
			Examples: []string{"Check that https://example.com/checkout answers 200 every minute", "Warn me two weeks before shop.example.com's certificate expires"}},
		{Kind: Check.Name(), Action: ActionRun, Description: "Runs a check once now and says what it found, without changing its state.",
			Examples: []string{"Is the checkout check passing right now?"}},
		{Kind: AlertRule.Name(), Description: "Alerts: a metric above or below a threshold for some minutes, a check or service down, an early warning, events of some types, or security updates waiting. They reach people and notification channels by their own settings, and the channels the rule names.",
			Examples: []string{"Alert me when the root disk is more than 90% full for 10 minutes", "Send failed backups to the ops channel", "Tell me when a site keeps answering with server errors"}},
		{Kind: AlertRule.Name(), Action: ActionTest, Description: "Sends the rule's channels a test of its alert.",
			Examples: []string{"Send a test of the disk alert"}},
		{Kind: Settings.Name(), Description: "How long metrics, journals and access logs are kept, whether visitors are counted, which early warnings and security checks run, and an OpenTelemetry collector to send metrics to.",
			Examples: []string{"Keep access logs for 90 days", "Stop counting visits from 203.0.113.0/24", "Send metrics to my OpenTelemetry collector"}},
		{Description: "Monitoring reads metrics, logs, the access log archive, site analytics and bots, alerts, early warnings and the server's security through its own operations, such as getMonitoringOverview, queryMonitoringMetrics, readMonitoringLogs, getMonitoringSiteReport and getMonitoringSecurity.",
			Examples: []string{"Why was the server slow at 3 this morning?", "Which pages of example.com are visited most?", "How much of example.com's traffic is AI crawlers?", "Block AI crawlers on example.com"}},
	}
}
